import { expect, test } from "@playwright/test";
import { observe, reading, withoutDetails } from "../healthSample";
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

for (const width of widths) {
  test(`BG14 · OB13 · ${width} px · 连接断开、重新检测、无权诊断与失败恢复`, async ({ page }) => {
    const readings: string[] = [];
    let state: "ONLINE" | "OFFLINE" | "TIMEOUT" = "ONLINE",
      detail = true,
      outage = false;
    let fault: "replay" | "missing" | undefined;
    const { button, profile, errors, checkpoint } = await openConsole(
      page,
      width,
      ["HEALTH_READ", "HEALTH_DETAIL"],
      (req, url) => {
        if (req.method() !== "GET" || url.pathname !== "/ops/v1/health" || url.search)
          return undefined;
        readings.push(state);
        if (outage) return { status: 503, json: { requestId: "failed", code: "UNAVAILABLE" } };
        const snapshot = reading((fault === "replay" ? 3 : readings.length) * 1000);
        const row = observe(
          snapshot,
          "binance-trade",
          state,
          { ONLINE: "接口有响应", OFFLINE: "服务离线", TIMEOUT: "检测超时" }[state],
          state === "TIMEOUT" ? "ONLINE" : state,
        );
        if (state === "TIMEOUT") row.diagnostics.push({ label: "lagMs", value: "230" });
        row.diagnostics.push({ label: "latencyMs", value: "72" });
        observe(snapshot, "bitstamp-market", "ONLINE", "已响应");
        if (state === "OFFLINE")
          observe(snapshot, "sweep", "UNKNOWN", "发现待处理事项，需人工核查");
        if (state === "TIMEOUT") {
          const stale = observe(snapshot, "kraken-market", "TIMEOUT", "检测超时", "DISCONNECTED");
          stale.diagnostics.push({ label: "lagMs", value: "1000" });
        } else {
          observe(snapshot, "kraken-market", "DISCONNECTED", "连接已断开");
        }
        if (fault === "missing") snapshot.items.pop();
        return { json: detail ? snapshot : withoutDetails(snapshot) };
      },
    );
    const target = page.getByRole("article", { name: "币安交易接口" });
    const kraken = page.getByRole("article", { name: "Kraken 行情" });
    const scan = page.getByRole("note");
    const recheck = button("重新检测");
    await expect(target.getByText("在线", { exact: true })).toBeVisible();
    state = "OFFLINE";
    await expect(target.getByText("在线", { exact: true })).toBeVisible();
    await expect(page.getByRole("article")).toHaveCount(13);
    await expect(page.getByText("暂无正常记录")).toHaveCount(6);
    await expect(page.getByText(/行情和交易接口分别检测/)).toBeVisible();
    await expect(page.getByRole("article", { name: "币安行情" })).toContainText("未知");
    await expect(page.getByRole("article", { name: "Bitstamp 行情" })).toContainText("在线");
    await expect(page.getByRole("article", { name: "Bitstamp 交易接口" })).toContainText("未知");
    await expect(kraken.getByText("已断开", { exact: true })).toBeVisible();
    await expect(kraken.locator("time")).toHaveAttribute("datetime", "2026-12-12T12:30:00.000Z");
    await expect(scan).toHaveCount(0);
    await expect(page.getByText("查看诊断明细")).toHaveCount(13);
    expect(readings).toEqual(["ONLINE"]);
    await recheck.press("Enter");
    await expect(target.getByText("离线", { exact: true })).toBeVisible();
    await expect(scan).toContainText("兜底扫描状态需核实");
    await expect(scan).toContainText("发现待处理事项，需人工核查");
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
    await expect(scan).toHaveCount(0);
    for (const issue of ["replay", "missing"] as const) {
      fault = issue;
      await recheck.press("Enter");
      await expect(page.getByRole("alert")).toBeVisible();
      await expect(page.getByRole("article")).toHaveCount(0);
    }
    fault = undefined;
    outage = true;
    await recheck.press("Enter");
    await expect(page.getByRole("alert")).toBeVisible();
    await expect(target).toHaveCount(0);
    outage = false;
    state = "TIMEOUT";
    await recheck.press("Enter");
    await expect(target.getByText("超时", { exact: true })).toBeVisible();
    await target.locator("summary").press("Enter");
    await expect(target.getByText(/上次采样已过期/)).toBeVisible();
    await expect(target.getByText("ONLINE", { exact: true })).toBeVisible();
    await expect(target.getByText("在线", { exact: true })).toHaveCount(0);
    detail = false;
    profile.grants = profile.grants.filter((value) => value !== "HEALTH_DETAIL");
    profile.principal = "viewer";
    profile.role = "ops-reader";
    await page.reload();
    await expect(target.getByText("超时", { exact: true })).toBeVisible();
    await expect(kraken.getByText("超时", { exact: true })).toBeVisible();
    await expect(kraken.locator("time")).toHaveAttribute("datetime", "2026-12-12T12:30:00.000Z");
    await expect(page.getByText("查看诊断明细")).toHaveCount(0);
    await expect(page.getByRole("article")).toHaveCount(13);
    expect(readings).toEqual([
      "ONLINE",
      "OFFLINE",
      "ONLINE",
      "ONLINE",
      "ONLINE",
      "ONLINE",
      "TIMEOUT",
      "TIMEOUT",
    ]);
    expect(errors).toEqual([]);
  });
}
