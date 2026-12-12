import { expect, test } from "@playwright/test";
import { button, journey, press, response, text, wrap } from "./browser";
import { loadFixture } from "./fixture";

test("外单核查", async ({ page }) => {
  const external = process.env.LPMM_REVIEW_ID;
  if (!external || !/^H-[1-9]\d*$/.test(external)) throw new Error("未提供本轮已发出的外单");
  const path = `/external-orders/${external}/review`;
  await journey(page, loadFixture(), "operator", async (count) => {
    await test.step("独立凭据核对外单，未成交部分仍在途", async () => {
      await press(page, "外单核查");
      await text(page, "外单号", external);
      const before = await response(page, `/ops/v1${path}`, "GET", () => press(page, "查询外单号"));
      const row = await before.json();
      expect(row).toMatchObject({
        externalId: external,
        state: "UNVERIFIED",
        asOf: expect.stringMatching(/T\d{2}:\d{2}:\d{2}\.\d{3}Z$/),
        proof: "verified-partial",
        confirmed: "0",
        held: "0.2",
        fills: [],
      });
      await text(page, "场所凭据编号", "unrelated");
      await expect(button(page, "复核凭据核查")).toBeDisabled();
      await text(page, "操作原因", "联调核对独立场所回报");
      await text(page, "场所凭据编号", row.proof);
      await press(page, "复核凭据核查");
      const action = await response(page, `/ops/v1${path}`, "POST", () =>
        press(page, "确认凭据核查"),
      );
      const intent = action.request().postDataJSON();
      expect(intent).toEqual({
        operationId: expect.any(String),
        proof: row.proof,
        expectedVersion: row.revision,
        reason: "联调核对独立场所回报",
      });
      const receipt = await action.json();
      expect(receipt.operationId).toBe(intent.operationId);
      expect(Date.parse(receipt.current.asOf)).toBeGreaterThanOrEqual(Date.parse(row.asOf));
      expect(receipt.current).toMatchObject({
        externalId: external,
        confirmed: "0.08",
        held: "0.12",
        released: "0",
        fills: [{ proof: "verified-partial" }],
      });
      await expect(page.getByText(/已核实操作回执/)).toBeVisible();
      await expect(page.getByRole("region", { name: "外单核查详情" })).toContainText(/0\.120* BTC/);
      await expect(button(page, "复核凭据核查")).toHaveCount(0);
      expect(count(path)).toBe(1);
      await wrap(page, 390);
    });
  });
});
