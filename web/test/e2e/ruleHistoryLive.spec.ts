import { expect, test } from "@playwright/test";
import sample from "../fixtures/operations.json" with { type: "json" };
import terms from "../fixtures/rule-history.json" with { type: "json" };
import { wide } from "../opsBusiness";
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

const {
  QUOTE_TEMPLATE: template,
  RATING: rating,
  SCHEDULE: schedule,
  LEGACY_UNAVAILABLE: legacy,
} = terms;
type Record = (typeof terms)[keyof typeof terms];
function historyPage({ audit }: Record, nextCursor = "") {
  const { actor, operationId, section, resourceId, kind, oldValue, newValue, reason, effectiveAt } =
    audit;
  return {
    asOf: schedule.audit.effectiveAt,
    nextCursor,
    items: [
      {
        at: effectiveAt,
        actor,
        operationId,
        section,
        resourceId,
        kind,
        reason,
        oldValue,
        newValue,
        address: "127.0.0.1",
        result: "SUCCESS",
      },
    ],
  };
}
function query({ audit }: Record) {
  const { operationId, actor, resourceId } = audit;
  return new URLSearchParams({ operationId, actor, resourceId }).toString();
}
for (const width of widths) {
  test(`SYS-03 · ${width} px · 配置变更按原号查当时的阶梯、倍率和时段，旧件不借用当前值`, async ({
    page,
  }) => {
    const seen: string[] = [];
    let conflict = true;
    let nextPage = 0;
    const { button, profile, errors, checkpoint } = await openConsole(
      page,
      width,
      [...wide, "AUDIT_READ", "CONFIG_READ"],
      (request, url) => {
        if (request.method() !== "GET") return;
        const path = url.pathname.slice("/ops/v1".length),
          q = url.searchParams;
        if (path === "/catalogue") return { json: { ...sample.catalogue, items: [], audit: [] } };
        if (path === "/audit-log") {
          if (q.get("scope") === "operations") return { json: historyPage(template) };
          if (q.get("scope") !== "configuration") return;
          if (q.has("resourceId")) {
            const target = [schedule, legacy].find(
              (entry) =>
                entry.audit.resourceId === q.get("resourceId") &&
                entry.audit.actor === q.get("actor"),
            );
            return target ? { json: historyPage(target) } : undefined;
          }
          if (!q.has("cursor")) return { json: historyPage(rating, "next-records") };
          expect(q.get("cursor")).toBe("next-records");
          switch (++nextPage) {
            case 1:
              return { json: historyPage(template) };
            case 2:
              return { json: { ...historyPage(template), asOf: "2099-12-12T00:00:00.000Z" } };
            case 3:
              return { json: historyPage(schedule) };
            case 4:
              return { json: historyPage(rating) };
            default:
              return { status: 409, json: { code: "VERSION_CONFLICT", requestId: "recheck" } };
          }
        }
        if (path !== "/rule-history") return;
        const key = q.toString();
        const item = [template, rating, schedule, legacy].find((row) => query(row) === key);
        seen.push(key);
        if (item === rating && conflict) {
          conflict = false;
          return { json: { ...item, audit: { ...item.audit, actor: "different-actor" } } };
        }
        return item ? { json: item } : undefined;
      },
    );
    const open = () => page.locator("summary").press("Enter");
    const reveal = () => button(/查看当时参数/).press("Enter");
    const details = page.getByRole("region", { name: "变更时参数" });
    const expectDetail = async (item: typeof template | typeof rating | typeof schedule) => {
      await expect(details.getByText(item.detail.detailFingerprint)).toBeVisible();
      await expect(
        details.getByText(`${item.detail.boardBefore} → ${item.detail.boardAfter}`).first(),
      ).toBeVisible();
      await expect(details.getByText(/Asia\/Hong_Kong/).first()).toBeVisible();
    };
    await button("操作记录").press("Enter");
    await open();
    await expect(button(/查看当时参数/)).toHaveCount(0);
    await button("配置变更记录").press("Enter");
    await open();
    expect(seen).toEqual([]);
    await reveal();
    await expect(page.getByText(/未取得可核实的记录/)).toBeVisible();
    await expect(details).toHaveCount(0);
    await button("重新查询").press("Enter");
    await expectDetail(rating);
    await expect(
      details.getByText(`${rating.detail.selected.multiplier} 倍`, { exact: true }),
    ).toBeVisible();
    await button("下一页").press("Enter");
    await expect(details).toHaveCount(0);
    await open();
    if (!template.audit.oldValue)
      await expect(page.getByText("自定义阶梯", { exact: true })).toBeVisible();
    await reveal();
    await expectDetail(template);
    await expect(details.getByText(/改前第 1 档/)).toBeVisible();
    await expect(details.getByText(/改后第 1 档/)).toBeVisible();
    await checkpoint("SYS03-ladder");
    await button("上一页").press("Enter");
    await open();
    await expect(details).toHaveCount(0);
    await reveal();
    await expectDetail(rating);
    // A mismatched cut, an out-of-order page, a repeated command and
    // a late commit all require a new first page. Never re-use its old detail.
    for (const fault of ["cut", "order", "duplicate", "commit"]) {
      await button("下一页").press("Enter");
      await expect(page.getByRole("alert")).toHaveText(
        fault === "commit" ? /审计记录已变化/ : /未取得可核实的记录/,
      );
      await expect(details).toHaveCount(0);
      await expect(page.getByRole("region", { name: "历史记录" })).toHaveCount(0);
      await button("重读首页").press("Enter");
      await expect(page.locator("summary")).toBeVisible();
      await expect(details).toHaveCount(0);
    }
    const filter = async (item: Record) => {
      await page.getByLabel("经办人").fill(item.audit.actor);
      await page.getByLabel("资源编号").fill(item.audit.resourceId);
      await expect(details).toHaveCount(0);
      await button("查询记录").press("Enter");
      await open();
      await reveal();
    };
    await filter(schedule);
    await expectDetail(schedule);
    await expect(details.getByText(/暂停优先/).first()).toBeVisible();
    await expect(details.getByText("来源版本")).toHaveCount(0);
    await checkpoint("SYS03-schedule");
    await filter(legacy);
    await expect(page.getByText(/旧记录没有完整的历史快照/)).toContainText("上方时间为申请时间");
    await expect(details).toHaveCount(0);
    await checkpoint("SYS03-unavailable");
    const expected = [rating, rating, template, rating, schedule, legacy].map(query);
    expect(seen).toEqual(expected);
    profile.principal = "history-viewer";
    profile.role = "ops-reader";
    profile.authorizationVersion = "4";
    await page.reload();
    await button("配置变更记录").press("Enter");
    await open();
    await reveal();
    await expectDetail(rating);
    profile.authorizationVersion = "5";
    profile.grants = profile.grants.filter((g) => g !== "CONFIG_READ");
    await page.reload();
    await button("配置变更记录").press("Enter");
    await open();
    await expect(button(/查看当时参数/)).toHaveCount(0);
    await expect(details).toHaveCount(0);
    expect(seen).toEqual([...expected, query(rating)]);
    expect(errors).toEqual([]);
  });
}
