import { expect, test } from "@playwright/test";
import raw from "../fixtures/reconboard.json" with { type: "json" };
import { wide } from "../opsBusiness";
import { positionRisk, sameKeyTrace } from "../positionTrace";
import { selected } from "../reconExamples";
import { currentClock, currentFxOrder, fxBoard, originalBatch, spotCase } from "../reconOrders";
import { openConsole } from "./consoleJourney";

const batches = "/ops/v1/reconciliations";
const board = `${batches}/B-1/board`;
const trace = "/ops/v1/traces/H-8002";
const detail = /RECON-02.*手续费.*H8002\/F102.*红/;
for (const [width, role] of [
  [390, "ops-reader"],
  [1280, "operator"],
] as const) {
  test(`RCN-05 · ${width} · ${role} · 外汇按外单查当前链路，刷新、未关联与撤权后保留原批次`, async ({
    page,
  }) => {
    const reads: string[] = [];
    let external = true;
    let attempts = 0;
    const { button, profile, errors, checkpoint } = await openConsole(
      page,
      width,
      [...wide, "RECON_READ", "JOURNAL_READ", "RISK_READ", "EXTERNAL_READ", "EXTERNAL_REVIEW"],
      (request, url) => {
        if (request.method() !== "GET") return;
        if (url.pathname === "/ops/v1/risk") return { json: positionRisk() };
        reads.push(url.pathname);
        if (url.pathname === batches) return { json: originalBatch };
        if (url.pathname === board) return { json: fxBoard(url.searchParams, external) };
        if (url.pathname !== trace || url.search) return;
        attempts++;
        if (attempts === 1) return { json: currentFxOrder() };
        if (attempts === 2) return { json: { ...sameKeyTrace, ...currentClock, revision: "6" } };
        return { status: 404, json: { code: "NOT_FOUND", requestId: "no-customer" } };
      },
    );
    await expect(button("分层对账")).toBeVisible();
    if (role === "ops-reader") {
      profile.role = role;
      profile.authorizationVersion = "4";
      await page.reload();
    }
    const press = (name: string | RegExp) => button(name).press("Enter");
    const open = async () => {
      await press("分层对账");
      await press(/B-1/);
      await press(detail);
      await expect(button("查看相关流水")).toBeVisible();
      await expect(button(/查看场所订单/)).toHaveCount(0);
    };
    await open();
    const jump = button("追溯外汇外单 H-8002");
    await jump.press("Enter");
    await expect(page.getByText(/来自分层对账.*B-1.*D-1-1.*当前链路/)).toContainText(
      "原截点请返回批次查看",
    );
    const fx = page.getByRole("region", { name: "交易腿 L-2088-FX" });
    await expect(fx.locator(".ops-heading mark")).toHaveText("H-8002");
    await expect(page.locator(".ops-fill mark")).toHaveCount(0);
    await expect(button(/核查外单/)).toHaveCount(0);
    await expect(page.getByLabel("场所凭据编号")).toHaveCount(0);
    const current = page.getByRole("heading", { name: /对账批次\s+B-2/ });
    await expect(current).toBeVisible();
    await checkpoint("RCN-FX");
    await press("刷新链路");
    await expect(page.getByText(/未找到匹配的授权记录/)).toBeVisible();
    await expect(page.getByText(/O-2088|H-7016|V-418|FIX-41/)).toHaveCount(0);
    await press("返回分层对账");
    await expect(current).toHaveCount(0);
    await expect(button("追溯外汇外单 H-8002")).toHaveCount(0);
    await press(detail);
    await jump.press("Space");
    await expect(page.getByText(/未找到匹配的授权记录/)).toBeVisible();
    await expect(page.getByRole("heading", { name: /客户订单/ })).toHaveCount(0);
    await press("返回分层对账");
    await expect(button(detail)).toBeVisible();
    profile.authorizationVersion = "5";
    profile.grants = profile.grants.filter((grant) => !grant.startsWith("EXTERNAL_"));
    external = false;
    await page.reload();
    await open();
    await expect(jump).toHaveCount(0);
    expect(reads).toEqual([batches, board, trace, trace, board, trace, board, batches, board]);
    expect(errors).toEqual([]);
  });
}

test("RCN-05 · 现货按原序号进入核查，没有风险权限仍可查并返回原批次", async ({ page }) => {
  const reads: string[] = [];
  const review = "/ops/v1/external-orders/H-1/review";
  const { button, errors } = await openConsole(
    page,
    390,
    [...wide, "RECON_READ", "EXTERNAL_READ"],
    (request, url) => {
      if (request.method() !== "GET") return;
      reads.push(url.pathname);
      if (url.pathname === batches) return { json: originalBatch };
      if (url.pathname === board) return { json: selected(raw.full, url.searchParams) };
      if (url.pathname === review && !url.search) return { json: spotCase };
      return;
    },
  );
  const detail = /RECON-02.*手续费.*H1\/F1.*红/;
  await button("分层对账").press("Enter");
  await button(/B-1/).press("Enter");
  await button(detail).press("Enter");
  await expect(button(/追溯外汇外单|订单穿透/)).toHaveCount(0);
  await button("查看场所订单 H-1").press("Enter");
  const order = page.getByRole("region", { name: "外单核查详情" });
  for (const value of [
    "H-1",
    "alpha / demo",
    "H-1111111111111111111111111111111111",
    "remote-8",
    "0.08 BTC",
    "0.22 BTC",
    "0.018 USDT",
    "同号成交不一致",
  ])
    await expect(order).toContainText(value);
  await expect(page.getByLabel("场所凭据编号")).toHaveCount(0);
  await button("返回分层对账").press("Enter");
  await expect(button(detail)).toBeVisible();
  expect(reads).toEqual([batches, board, review, board]);
  expect(errors).toEqual([]);
});
