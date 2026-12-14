import { expect, test } from "@playwright/test";
import { grants } from "../anchorExamples";
import checkup from "../fixtures/checkup.json" with { type: "json" };
import base from "../fixtures/operations.json" with { type: "json" };
import sample from "../fixtures/pair-setup.json" with { type: "json" };
import { item } from "../policyExamples";
import { openConsole } from "./consoleJourney";

const { page: pageData, receipt, change, history } = sample;
const { resourceId: id, value, reason } = change;
function first<T>(rows: T[]) {
  const row = rows[0];
  if (!row) throw Error("缺少首配样例");
  return row;
}
const source = first(pageData.items),
  other = item("PAIR_ENABLED");
const original = first(source.detail.options);
const prior = {
  ...source,
  detail: {
    ...source.detail,
    fingerprint: "a".repeat(64),
    options: [
      {
        ...original,
        setup: {
          ...original.setup,
          subjects: original.setup.subjects.map((row) =>
            row.subject === "dealer" ? { ...row, pairBps: "17" } : row,
          ),
        },
      },
    ],
  },
};
const list = "?section=pairs&limit=50";
const one = `?section=pairs&id=${id}&limit=50`;
const direct = `?id=${id}&limit=50`;
for (const width of [390, 1280]) {
  test(`BG05/07 · ${width} px · 获批首配核对全部主体，同名变更重审，未知查原号，记录不授予开通`, async ({
    page,
  }) => {
    test.setTimeout(60000);
    const writes: string[] = [],
      queries: string[] = [];
    let confirmed = false,
      lookups = 0;
    const { profile, button, checkpoint, errors } = await openConsole(
      page,
      width,
      [...grants, "AUDIT_READ", "RULE_MANAGE", id],
      (request, url) => {
        const path = url.pathname.slice(7),
          q = url.search;
        if (request.method() === "GET") {
          if (path === "/catalogue") return { json: { ...base.catalogue, items: [] } };
          queries.push(path + q);
          if (path === "/checkup" && q === "?limit=50") return { json: checkup };
          if (path === "/rules") {
            if (q === list)
              return {
                json: {
                  ...pageData,
                  items: confirmed ? [other] : [other, { ...source, detail: undefined }],
                },
              };
            if (q === one && !writes.length) return { json: { ...pageData, items: [prior] } };
            if (q === direct && writes.length === 1) return { json: pageData };
            return undefined;
          }
          const operationId = writes[1];
          if (!operationId) return undefined;
          const audit = { ...receipt.audit, operationId };
          if (path === `/operations/${operationId}` && !q) {
            ++lookups;
            confirmed = true;
            return { json: { ...receipt, operationId, audit } };
          }
          if (path === "/audit-log" && q === "?scope=configuration&limit=50") {
            const { actor, kind, section, resourceId, oldValue, newValue, effectiveAt: at } = audit;
            return {
              json: {
                asOf: at,
                nextCursor: "",
                items: [
                  {
                    actor,
                    kind,
                    section,
                    resourceId,
                    oldValue,
                    newValue,
                    reason,
                    at,
                    operationId,
                    address: "本地",
                    result: "SUCCESS",
                  },
                ],
              },
            };
          }
          if (
            path === "/rule-history" &&
            q === `?operationId=${operationId}&actor=installer&resourceId=${id}`
          )
            return { json: { ...history, audit } };
          return undefined;
        }
        if (request.method() !== "POST" || path !== "/rules" || q) return undefined;
        const body = request.postDataJSON(),
          operationId = body.operationId;
        expect(operationId).toMatch(/^[a-f0-9-]{36}$/);
        expect(body).toEqual({
          ...change,
          operationId,
          detailFingerprint: writes.length ? change.detailFingerprint : prior.detail.fingerprint,
        });
        writes.push(operationId);
        return writes.length === 1
          ? { status: 409, json: { code: "VERSION_CONFLICT", operationId, requestId: "changed-1" } }
          : { status: 503, json: { code: "RESULT_UNKNOWN", operationId, requestId: "unknown-1" } };
      },
    );
    const press = (name: string | RegExp) => button(name).press("Enter");
    const choose = page.getByRole("combobox", { name: "获批组合" });
    const note = page.getByRole("textbox", { name: "操作原因", exact: true });
    const open = async () => {
      await press("配置向导");
      await press("新开法币");
      await press("核对获批首配");
      await expect(page.getByLabel("配置类别")).toHaveValue("pairs");
      await expect(page.getByRole("article")).toHaveCount(1);
      await press(/法币币对首配.*客户 client.*BTC\/EUR/);
      await expect(choose).toHaveValue("");
      await choose.press("l");
      await expect(choose).toHaveValue(value);
    };
    await page.clock.setFixedTime(new Date("2026-12-13T22:43:55.120Z"));
    profile.expiresAt = "2026-12-13T22:53:55.120Z";
    profile.role = "ops-reader";
    await page.reload();
    await open();
    await expect(page.getByText("dealer", { exact: true })).toBeVisible();
    await expect(page.getByText(/当前首配仅可查阅/)).toBeVisible();
    await expect(note).toHaveCount(0);
    await expect(button("确认币对首配")).toHaveCount(0);
    expect(writes).toEqual([]);
    await press("返回配置向导");
    await expect(button("新开法币")).toHaveAttribute("aria-pressed", "true");

    profile.role = "operator";
    profile.tradingLead = true;
    profile.principal = "installer";
    await page.reload();
    await open();
    await expect(page.getByText(/币对 17 基点/)).toBeVisible();
    await expect(button("复核币对首配")).toBeDisabled();
    await note.fill(reason);
    await press("复核币对首配");
    expect(writes).toEqual([]);
    await press("确认币对首配");
    await expect(page.getByText(/版本已变化，未保存/)).toBeVisible();
    await press(/法币币对首配.*客户 client/);
    await expect(note).toHaveValue("");
    await expect(choose).toHaveValue("");
    await choose.press("l");
    await expect(page.getByText(/币对 17 基点/)).toHaveCount(0);
    await note.fill(reason);
    await press("复核币对首配");
    const region = page.getByRole("region", { name: "法币币对首配核对" });
    await expect(region.getByText(/全部主体策略，法人法币开关仍关闭/)).toBeVisible();
    await expect(region.getByText("EUR/USD · 除以汇率")).toBeVisible();
    await expect(region.getByText("client", { exact: true })).toBeVisible();
    await expect(region.getByText("dealer", { exact: true })).toBeVisible();
    await expect(region.getByText(/币对 14 基点/)).toBeVisible();
    await expect(region.getByText(/客户场所点差 10 基点/)).toBeVisible();
    await expect(region.getByText(/数量至 .* BTC/)).toHaveCount(6);
    await expect(region.getByText(/2026-12-14 07:43:53\.994243 Asia\/Hong_Kong/)).toBeVisible();
    await expect(region.getByText("申请编号")).toBeVisible();
    expect(writes).toHaveLength(1);
    await checkpoint("BG05-setup-confirm");
    await press("确认币对首配");
    await expect(page.getByText("操作结果待核实")).toBeVisible();
    expect(writes).toHaveLength(2);
    expect(writes[0]).not.toEqual(writes[1]);
    const issued = writes[1];
    await expect(page.getByText(`原操作号　${issued}`)).toBeVisible();
    expect(lookups).toBe(0);
    await press("查询原操作");
    await expect(page.getByText(/配置版本 2，首配时法人法币仍关闭/)).toBeVisible();
    await expect(page.getByRole("article")).toHaveCount(1);
    await expect(button(/法币币对首配/)).toHaveCount(0);
    expect(lookups).toBe(1);
    await press("配置变更记录");
    await page.locator("summary").filter({ hasText: "RULE_MANAGE" }).press("Enter");
    await press(/查看当时参数 · 法币币对首配/);
    const past = page.getByRole("region", { name: "变更时参数" });
    await expect(past.getByText("0 → 1")).toBeVisible();
    await expect(past.getByText("改前 · 未配置")).toBeVisible();
    await expect(past.getByText("改后 · local-set")).toBeVisible();
    await expect(past.getByText(/币对 14 基点/)).toBeVisible();
    await expect(past.getByText(/币对 17 基点/)).toHaveCount(0);
    await expect(past.getByText(change.detailFingerprint)).toBeVisible();
    await expect(note).toHaveCount(0);
    await checkpoint("BG05-setup-history");
    expect(queries).toEqual([
      "/checkup?limit=50",
      `/rules${list}`,
      `/rules${one}`,
      "/checkup?limit=50",
      "/checkup?limit=50",
      `/rules${list}`,
      `/rules${one}`,
      `/rules${direct}`,
      `/operations/${issued}`,
      `/rules${list}`,
      "/audit-log?scope=configuration&limit=50",
      `/rule-history?operationId=${issued}&actor=installer&resourceId=${id}`,
    ]);
    expect(writes).toHaveLength(2);
    expect(errors).toEqual([]);
  });
}
