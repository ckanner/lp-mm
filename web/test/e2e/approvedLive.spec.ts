import { expect, test } from "@playwright/test";
import base from "../fixtures/operations.json" with { type: "json" };
import sample from "../fixtures/rule-details.json" with { type: "json" };
import { applied, grants, reason } from "../policyExamples";
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

function first<T>(rows: T[]) {
  const row = rows[0];
  if (!row) throw new Error("缺少规则样例");
  return row;
}

const template = first(sample.QUOTE_TEMPLATE.items);
const rating = first(sample.RATING.items);
const hours = first(sample.SCHEDULE.items);
const replacement = { value: "small", tiers: [{ through: "0.03", extraBps: "17" }] };
const second = "b".repeat(64);
const list = [template, rating, hours];
const asOf = sample.SCHEDULE.asOf;

for (const width of widths) {
  test(`BG05 · ${width} · 批准项明细、同名替换冲突和原号查回`, async ({ page }) => {
    test.setTimeout(60000);
    const writes: string[] = [],
      lookups: string[] = [];
    let changed = false,
      confirmed = false;
    const { button, profile, checkpoint, errors } = await openConsole(
      page,
      width,
      [...grants, ...list.map((row) => row.resourceId)],
      (request, url) => {
        const path = url.pathname.slice(7);
        if (request.method() === "GET") {
          if (path === "/catalogue") return { json: { ...base.catalogue, items: [] } };
          if (path === "/rules") {
            const id = url.searchParams.get("id");
            const current = list.map((row) => {
              if (row !== template || !changed) return row;
              return {
                ...template,
                value: confirmed ? replacement.value : template.value,
                version: confirmed ? "2" : template.version,
                detail: {
                  current: confirmed ? replacement : template.detail.current,
                  options: [replacement],
                  fingerprint: confirmed ? "c".repeat(64) : second,
                },
              };
            });
            const items = id
              ? current.filter((row) => row.resourceId === id)
              : current.map((row) => ({ ...row, detail: undefined }));
            if (id) lookups.push(id);
            return { json: { ...sample.QUOTE_TEMPLATE, asOf, items } };
          }
          if (writes.length === 2 && path === `/operations/${writes[1]}`) {
            const ok = applied("rule", first(writes.slice(1)), "finance");
            confirmed = true;
            return {
              json: {
                ...ok,
                audit: {
                  ...ok.audit,
                  resourceId: template.resourceId,
                  oldValue: template.value,
                  newValue: replacement.value,
                  currency: template.unit,
                },
              },
            };
          }
          return undefined;
        }
        if (request.method() !== "POST" || path !== "/rules") return undefined;
        const body = request.postDataJSON();
        const operationId = body.operationId;
        expect(operationId).toMatch(/^[a-f0-9-]{36}$/);
        expect(body).toEqual({
          operationId,
          expectedVersion: template.version,
          resourceId: template.resourceId,
          oldValue: template.value,
          value: replacement.value,
          reason,
          detailFingerprint: changed ? second : template.detail.fingerprint,
        });
        writes.push(operationId);
        if (!changed) {
          changed = true;
          return { status: 409, json: { code: "VERSION_CONFLICT", operationId, requestId: "r-1" } };
        }
        return { status: 503, json: { code: "RESULT_UNKNOWN", operationId, requestId: "r-2" } };
      },
    );
    const press = (name: string | RegExp) => button(name).press("Enter");
    const pick = (value: string) =>
      page.getByRole("combobox", { name: "新值" }).selectOption(value);
    const note = page.getByRole("textbox", { name: "操作原因", exact: true });
    const original = "数量至 0.4 BTC · 附加 2.5 基点";
    const old = "数量至 0.02 BTC · 附加 1 基点";
    const next = "数量至 0.03 BTC · 附加 17 基点";
    await press("开关和参数");
    await press(/客户评级/);
    await expect(page.getByText("4 倍")).toBeVisible();
    await expect(page.getByText(/当前参数只可查阅/)).toBeVisible();
    await expect(note).toHaveCount(0);
    profile.tradingLead = true;
    await page.reload();
    await press("开关和参数");
    await press(/客户评级/);
    await pick("B");
    await expect(page.getByText("1.5 倍")).toBeVisible();
    await press(/场所开放与暂停时段/);
    await pick("pause");
    await expect(page.getByText("17 档")).toBeVisible();
    await expect(
      page.getByText(
        /08:00:00\.000123 Asia\/Hong_Kong \(GMT\+08:00\) 至 .*08:00:00\.000456 Asia\/Hong_Kong \(GMT\+08:00\)/,
      ),
    ).toBeVisible();
    await checkpoint("BG05-hours");
    await press(/报价数量档模板/);
    await expect(page.getByText(original)).toBeVisible();
    await pick("small");
    await note.fill(reason);
    await press("复核参数变更");
    await expect(page.getByText(old)).toBeVisible();
    await expect(page.getByText(original)).toHaveCount(1);
    await checkpoint("BG05-template");
    expect(lookups).toEqual([
      rating.resourceId,
      rating.resourceId,
      hours.resourceId,
      template.resourceId,
    ]);
    await press("确认参数变更");
    await expect(page.getByText(/版本已变化/)).toBeVisible();
    await press(/报价数量档模板/);
    await expect(note).toHaveValue("");
    await pick("small");
    await expect(page.getByText(old)).toHaveCount(0);
    await expect(page.getByText(next)).toBeVisible();
    await note.fill(reason);
    await press("复核参数变更");
    await press("确认参数变更");
    await expect(button("查询原操作")).toBeVisible();
    await page.reload();
    await press("查询原操作");
    await expect(page.getByText(/已核实操作回执/)).toBeVisible();
    await press(/报价数量档模板/);
    await expect(page.getByText(next)).toBeVisible();
    await expect(page.getByRole("option", { name: "small" })).toBeDisabled();
    expect(confirmed).toBe(true);
    expect(writes).toHaveLength(2);
    expect(new Set(writes).size).toBe(2);
    expect(errors).toEqual([]);
  });
}
