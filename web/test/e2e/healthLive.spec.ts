import { expect, test } from "@playwright/test";
import sample from "../fixtures/operations-new.json" with { type: "json" };
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

for (const width of widths) {
  test(`BG14 · OB13 · ${width} px · 连接断开、重新检测、无权诊断与失败恢复`, async ({ page }) => {
    const readings: string[] = [];
    let state: "ONLINE" | "OFFLINE" | "TIMEOUT" = "ONLINE",
      detail = true,
      outage = false;
    const original = sample.health.items[1];
    const { button, profile, errors, checkpoint } = await openConsole(
      page,
      width,
      ["HEALTH_READ", "HEALTH_DETAIL"],
      (req, url) => {
        if (req.method() !== "GET" || url.pathname !== "/ops/v1/health" || url.search)
          return undefined;
        readings.push(state);
        if (outage) return { status: 503, json: { requestId: "failed", code: "UNAVAILABLE" } };
        const asOf = `2026-12-12T12:30:0${readings.length}.000Z`;
        const cards = [
          sample.health.items[0],
          {
            ...original,
            state,
            summary: { ONLINE: "接口有响应", OFFLINE: "服务离线", TIMEOUT: "检测超时" }[state],
            lastHealthyAt: state === "ONLINE" ? asOf : sample.context.asOf,
            diagnostics: [
              { label: "code", value: state },
              { label: "latencyMs", value: "72" },
            ],
          },
          {
            id: "kraken-market",
            name: "Kraken 行情",
            kind: "CEX_MARKET",
            state: "DISCONNECTED",
            summary: "行情连接已中断",
            lastHealthyAt: sample.context.asOf,
            impact: "报价不能使用 Kraken 深度",
            diagnostics: [{ label: "code", value: "DISCONNECTED" }],
          },
          {
            id: "sweep",
            name: "兜底扫描",
            kind: "SWEEP",
            state: "UNKNOWN",
            summary: "尚未取得数据",
            lastHealthyAt: "",
            impact: "超时风险不能自动跟进",
            diagnostics: [],
          },
        ];
        return {
          json: {
            ...sample.health,
            asOf,
            items: detail ? cards : cards.map((row) => ({ ...row, diagnostics: [] })),
          },
        };
      },
    );
    const target = page.getByRole("article", { name: "币安交易接口" });
    const recheck = button("重新检测");
    await expect(target.getByText("在线", { exact: true })).toBeVisible();
    state = "OFFLINE";
    await expect(target.getByText("在线", { exact: true })).toBeVisible();
    await expect(page.getByText("暂无正常记录")).toBeVisible();
    expect(readings).toEqual(["ONLINE"]);
    await recheck.press("Enter");
    await expect(target.getByText("离线", { exact: true })).toBeVisible();
    await expect(target.getByText("无法提交或查询币安委托")).toBeVisible();
    await target.locator("summary").press("Enter");
    await expect(target.getByText("OFFLINE", { exact: true })).toBeVisible();
    await expect(page.getByText("72", { exact: true })).toBeVisible();
    await expect(button(/重启|切换|发送/)).toHaveCount(0);
    await checkpoint("BG14-outage");
    state = "ONLINE";
    await recheck.press("Enter");
    await expect(target.getByText("在线", { exact: true })).toBeVisible();
    await expect(target.getByText("2026-12-12 20:30:03.000 Asia/Hong_Kong")).toBeVisible();
    outage = true;
    await recheck.press("Enter");
    await expect(page.getByRole("alert")).toBeVisible();
    await expect(target).toHaveCount(0);
    outage = false;
    state = "TIMEOUT";
    await recheck.press("Enter");
    await expect(target.getByText("超时", { exact: true })).toBeVisible();
    detail = false;
    profile.grants = profile.grants.filter((value) => value !== "HEALTH_DETAIL");
    profile.principal = "viewer";
    profile.role = "ops-reader";
    await page.reload();
    await expect(target.getByText("超时", { exact: true })).toBeVisible();
    await expect(page.getByText("查看诊断明细")).toHaveCount(0);
    expect(readings).toEqual(["ONLINE", "OFFLINE", "ONLINE", "ONLINE", "TIMEOUT", "TIMEOUT"]);
    expect(errors).toEqual([]);
  });
}
