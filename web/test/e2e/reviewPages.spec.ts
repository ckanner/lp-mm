import { expect, test } from "@playwright/test";
import {
  afterReview,
  archive,
  externalId,
  externalScope,
  largeOrder,
  part,
  required,
  reviewPath,
  reviewReason,
} from "../reviewPages";
import { openConsole } from "./consoleJourney";

test("外单卖出 · 390 · 分币种核查原始手续费，返回修改没有任何写入", async ({ page }) => {
  const order = { ...largeOrder(0, 3), side: "SELL" };
  const fills = required(order.preview).fills;
  Object.assign(required(fills[0]), { fee: "0.00001", feeAsset: "USDT" });
  Object.assign(required(fills[1]), { fee: "0.00000001", feeAsset: "BTC" });
  Object.assign(required(fills[2]), { fee: "0.00002", feeAsset: "USDT" });
  const { button, errors, checkpoint } = await openConsole(
    page,
    390,
    externalScope,
    (request, url) => {
      if (request.method() === "GET" && url.pathname === `/ops/v1${reviewPath}` && !url.search)
        return { json: order };
      return undefined;
    },
  );
  await page.getByLabel("外单号", { exact: true }).fill(externalId);
  await button("查询外单号").press("Enter");
  await page.getByLabel("场所凭据编号").fill(order.proof);
  await page.getByLabel("操作原因").fill(reviewReason);
  await button("复核凭据核查").press("Enter");
  const live = page.getByRole("region", { name: "外单核查详情" });
  const panel = live.locator(".ops-edit");
  await expect(live).toHaveAttribute("data-review-conflict", "true");
  await expect(panel).toContainText("卖出 BTC，收取 USDT");
  await expect(panel).toContainText("手续费币种冲突，仅核实原始回报。");
  await expect(panel).toContainText("3 笔 · 0.00003 BTC");
  await expect(panel).toContainText("2.1 USDT");
  await expect(panel).toContainText("0.00003 USDT、0.00000001 BTC");
  await expect(button("确认凭据核查")).toBeEnabled();
  await checkpoint("review-fee-conflict");
  await button("返回修改").press("Enter");
  await expect(page.getByLabel("场所凭据编号")).toHaveValue(order.proof);
  expect(errors).toEqual([]);
});

for (const width of [390, 1280]) {
  for (const conflict of [false, true]) {
    test(`大件外单 · ${width} · ${conflict ? "尾笔差异隔离并查原回执" : "部分成交回执逐页核对"}`, async ({
      page,
    }) => {
      test.setTimeout(65000);
      const total = conflict ? 275 : 999;
      const before = largeOrder(conflict ? total : 111, total, conflict ? total - 1 : -1);
      if (conflict) {
        const observed = required(before.preview?.fills.at(-1));
        observed.price = "70000";
        observed.fee = "0.00001";
        observed.feeAsset = "BTC";
      } else {
        // One fee belongs to an already booked ID. The two new fees cross
        // both HTTP pages and display groups.
        for (const [index, fee] of [
          [0, "0.0003"],
          [111, "0.00001"],
          [998, "0.00003"],
        ] as const)
          Object.assign(required(before.preview?.fills[index]), { fee, feeAsset: "USDT" });
      }
      const saved = afterReview(before);
      const latest = { ...saved, revision: "5" };
      const cursor = (source: "L" | "R", offset: number) =>
        offset ? `${source}.F1.${offset}.${"c".repeat(64)}` : null;
      const resets: number[] = [];
      let submitId = "",
        reads = 0,
        receiptReads = 0,
        posted = 0,
        loaded = false;
      let old = conflict,
        damaged = conflict;
      const expected = (url: URL, source: "L" | "R", offset: number) => {
        expect(url.searchParams.get("cursor")).toBe(cursor(source, offset));
        expect([...url.searchParams.keys()]).toEqual(offset ? ["cursor"] : []);
      };
      const { button, checkpoint, errors } = await openConsole(
        page,
        width,
        externalScope,
        (req, url) => {
          const path = url.pathname.slice(7);
          if (path === reviewPath && req.method() === "GET") {
            if (!url.search) {
              reads = 0;
              resets.push(posted);
            }
            expected(url, "L", reads);
            if (old && reads === 50) {
              old = false;
              return { status: 409, json: { requestId: "R-1", code: "VERSION_CONFLICT" } };
            }
            const packet = part(posted ? latest : before, reads);
            reads += packet.page.take;
            if (!posted && !packet.page.nextCursor) loaded = true;
            return { json: packet };
          }
          if (path === reviewPath && req.method() === "POST") {
            expect(loaded).toBe(true);
            expect(++posted).toBe(1);
            const body = req.postDataJSON();
            expect(body).toEqual({
              operationId: expect.stringMatching(/^[a-f0-9-]{36}$/),
              reason: reviewReason,
              expectedVersion: before.revision,
              proof: before.proof,
            });
            submitId = body.operationId;
            if (conflict)
              return {
                status: 409,
                json: { code: "EXECUTION_MISMATCH", requestId: "R-2", currentVersion: "4" },
              };
            receiptReads = 50;
            return { json: archive(saved, 0, submitId, "finance") };
          }
          if (submitId && req.method() === "GET" && path === `/operations/${submitId}`) {
            if (!url.search) receiptReads = 0;
            expected(url, "R", receiptReads);
            const record = archive(saved, receiptReads, submitId, "finance");
            if (conflict) record.status = "EXECUTION_MISMATCH";
            if (damaged && receiptReads === 50) {
              record.current.page.snapshot = "b".repeat(64);
              damaged = false;
            }
            receiptReads += record.current.page.take;
            return { json: record };
          }
          return undefined;
        },
      );
      const enter = (name: string | RegExp) => button(name).press("Enter");
      const type = (name: string, value: string) =>
        page.getByRole("textbox", { name, exact: true }).fill(value);
      const live = page.getByRole("region", { name: "外单核查详情" });
      await type("外单号", externalId);
      await enter("查询外单号");
      if (conflict) {
        await expect(page.getByRole("alert")).toContainText("外单或查证凭据已变化");
        await expect(button("复核凭据核查")).toHaveCount(0);
        await enter("重读外单");
      }
      await expect(live).toBeVisible();
      expect(reads).toBe(total);
      const jump = live.getByRole("spinbutton", { name: "跳至组号" });
      await jump.fill("2");
      await jump.press("Enter");
      await expect(live).toContainText("第 2 /");
      await expect(live.locator(".live-note")).toHaveCount(20);
      await expect(live.locator(".review-observed .live-note").first()).toContainText("已入账同号");
      if (conflict) {
        await enter(/定位首笔同号差异/);
        await expect(live).toContainText("同号成交不一致");
        const focused = live.locator(".review-observed .live-note").last();
        await expect(focused).toBeFocused();
        await expect(focused).toBeInViewport();
        await expect(live.locator(".review-original")).toContainText("原入账单价");
        await expect(live.locator(".review-observed")).toContainText("0.00001 BTC");
      } else {
        await enter("末组");
        await expect(live).toContainText("已入账成交已在前组列完");
      }
      await expect(live.locator(".review-observed")).toContainText(
        required(required(before.preview).fills.at(-1)).fillId,
      );
      await type("场所凭据编号", before.proof);
      await type("操作原因", reviewReason);
      await enter("复核凭据核查");
      await expect(button("确认凭据核查")).toBeEnabled();
      const confirmation = live.locator(".ops-edit");
      await expect(live).toHaveAttribute("data-review-conflict", String(conflict));
      const fact = (label: string) =>
        confirmation
          .locator("dl.facts > div")
          .filter({ has: page.getByText(label, { exact: true }) })
          .locator("dd");
      await expect(fact("场所")).toHaveText("SPOT-A");
      await expect(fact("账户")).toHaveText("A-01");
      await expect(fact("交易对")).toHaveText("BTC/USDT");
      await expect(fact("方向")).toHaveText("买入 BTC，支付 USDT");
      await expect(fact("已入账成交")).toHaveText(conflict ? "0.00275 BTC" : "0.00111 BTC");
      await expect(fact("场所累计成交")).toHaveText(conflict ? "0.00275 BTC" : "0.00999 BTC");
      await expect(fact("核查提示")).toHaveText(
        conflict ? "同号成交明细冲突，仅核实凭据。" : "仅计新成交，以核查回执为准。",
      );
      await expect(fact("待核新增成交")).toHaveText(conflict ? "未知" : "888 笔 · 0.00888 BTC");
      await expect(fact("新增计价金额（不含费）")).toHaveText(conflict ? "未知" : "621.6 USDT");
      await expect(fact("新增手续费")).toHaveText(conflict ? "未知" : "0.00004 USDT");
      await expect(confirmation.locator("input,select,textarea,[contenteditable]")).toHaveCount(0);
      expect(posted).toBe(0);
      const label = conflict ? "conflict" : "partial";
      await checkpoint(`review-${label}-last`);
      await enter("确认凭据核查");
      if (conflict) {
        await expect(page.getByText(/请查询原操作核对隔离回执/)).toBeVisible();
        await page.reload();
        await enter("查询原操作");
        await expect(button("查询原操作")).toBeVisible();
        expect(damaged).toBe(false);
        await expect(page.getByText(/已记录核查冲突/)).toHaveCount(0);
        await expect(page.getByText(/查看原核查回执/)).toHaveCount(0);
        await enter("查询原操作");
      }
      await expect(page.getByRole("status").filter({ hasText: submitId })).toContainText(
        conflict ? "已记录核查冲突" : "已核实操作回执",
      );
      await expect(live).toContainText("版本 5");
      expect(receiptReads).toBe(total);
      expect(await page.evaluate(() => sessionStorage.length)).toBe(0);
      await page.getByText(/查看原核查回执/).press("Enter");
      const receipt = page.locator(".review-archive");
      await expect(receipt).toContainText("版本 4");
      await expect(receipt).toContainText(conflict ? "EXECUTION_MISMATCH" : "APPLIED");
      await expect(receipt.locator(".live-note").first()).toContainText(
        conflict ? "P-01" : before.proof,
      );
      await receipt.getByRole("button", { name: "末组" }).press("Enter");
      await expect(receipt.locator(".live-note").last()).toContainText("P-01");
      await expect(receipt).toContainText(required(saved.fills.at(-1)).fillId);
      await expect(receipt.locator("input:not([type=number]),textarea")).toHaveCount(0);
      expect(await page.locator(".live-note").count()).toBeLessThanOrEqual(20);
      expect(reads).toBe(total);
      expect(posted).toBe(1);
      expect(resets).toEqual(conflict ? [0, 0, 1] : [0, 1]);
      expect(errors).toEqual([]);
      await checkpoint(`review-${label}-archive`);
    });
  }
}
