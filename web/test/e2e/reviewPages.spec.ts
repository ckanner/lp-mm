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
