import { expect, type Page, test } from "@playwright/test";
import { brand } from "../../packages/contracts/src/wallet";
import type { Input } from "../../packages/wallet/src/api";
import { buttonTab } from "./buttonTab";
import { open, type Reader, start, stored } from "./walletPage";
import { Refusal, type WalletServer } from "./walletServer";

async function quote(on: Reader, amount = "100") {
  await on.field("convert.amountUsd").fill(amount);
  await on.press("action.getQuote");
  await on.step("convert.confirm");
}
const figure = (on: Reader, text: string) =>
  expect(on.main.getByText(text, { exact: true })).toBeVisible();
/** The next confirmation is lost on the way there, or on the way back. */
const lose = (server: WalletServer, done: boolean) =>
  server.next.set("submitConversion", (input) => {
    if (done) server.bank.handlers.submitConversion(input as Input<"submitConversion">);
    return "drop";
  });
/** The device goes on for a while. The page has not asked the server again. */
const wait = (page: Page, seconds: number) => page.clock.fastForward(seconds * 1000);

for (const width of [375, 1440])
  for (const locale of ["zh-CN", "en-US"] as const) {
    test(`兑换 · ${width} px · ${locale} · 询价、到期后重新询价、确认与回执`, async ({
      context,
      page,
    }) => {
      test.setTimeout(120000);
      await page.clock.install();
      const server = await start(context);
      const { funds } = server.bank;
      const on = await open(page, "convert", locale, width);
      await on.step("convert.fill");
      await on.see("convert.range", { min: "10.00 USD", max: "1,000.00 USD" });
      await figure(on, "1,250.50 USD");
      await on.field("convert.amountUsd").fill("1000.01");
      await on.press("action.getQuote");
      await on.alarm("form.aboveMaximum", { limit: "1,000.00 USD" });
      await on.inspect("wallet-convert-fill");
      await quote(on);
      for (const text of ["100.00 USD", "99.600798 USDT", "0.199601 USDT"]) await figure(on, text);
      await on.see("convert.promise");
      await on.see("convert.spread");
      await on.inspect("wallet-convert-quote");
      await wait(page, 16);
      await on.step("convert.late");
      await expect(on.main.getByText("99.600798 USDT")).toHaveCount(0);
      await on.inspect("wallet-convert-late");
      expect(server.sent("quoteConversion")).toBe(2);
      expect(server.sent("submitConversion")).toBe(0);

      await on.press("convert.again");
      await on.step("convert.confirm");
      funds.shake("USD");
      await on.step("convert.changed");
      await on.inspect("wallet-convert-changed");
      await on.press("convert.again");
      await on.step("convert.confirm");
      await on.press("convert.submit");
      await on.step("convert.order");
      await on.notice("notice.conversionDone");
      await figure(on, "99.600798 USDT");
      await figure(on, "1,150.50 USD");
      await on.inspect("wallet-convert-order");
      expect(funds.conversions).toHaveLength(1);
      expect(await stored(page)).not.toMatch(/99\.6|1\.002|100/);
      await on.main.getByRole("link", { name: on.t("page.transactions") }).click();
      await expect(page).toHaveURL(/#\/transactions$/);
      expect(server.outside).toEqual([]);
    });
  }

test("兑换 · 断线后刷新：先查原编号，不自动重发，继续时沿用编号，只有一笔", async ({
  context,
  page,
}) => {
  const server = await start(context);
  const { funds } = server.bank;
  const on = await open(page, "convert", "zh-CN", 375);
  await quote(on);
  lose(server, false);
  await on.press("convert.submit");
  await on.step("convert.unclear");
  await on.inspect("wallet-convert-unclear");
  const kept = await stored(page);
  await page.reload();
  await on.step("convert.before");
  await on.alarm("convert.notFound", { supportEmail: brand.supportEmail });
  await on.inspect("wallet-convert-before");
  expect(server.sent("submitConversion")).toBe(1);
  await on.press("convert.resume");
  await on.see("convert.open");
  await quote(on, "60");
  lose(server, true);
  await on.press("convert.submit");
  // It was made, and only the answer was lost.
  await on.step("convert.order");
  await figure(on, "60.00 USD");
  expect(await stored(page)).toBe(kept);
  await page.reload();
  await on.step("convert.order");
  expect(funds.conversions).toHaveLength(1);
  await on.press("convert.another");
  await on.step("convert.fill");
  await expect(on.field("convert.amountUsd")).toHaveValue("");
});

test("兑换 · 两个标签页各持一张报价同时确认，只成交一笔，后到的看到原单", async ({
  context,
  page,
}) => {
  const server = await start(context);
  const { funds } = server.bank;
  const on = await open(page, "convert");
  const other = await context.newPage();
  const beside = await open(other, "convert");
  await quote(on, "100");
  await quote(beside, "60");
  // Closer together than two hands could do it. The one that hears of the other in time shows
  // that order instead, and its button is gone.
  const buttons = [on, beside].map((one) =>
    one.button(on.t("convert.submit")).evaluateHandle((node) => node as HTMLElement),
  );
  await Promise.all(
    (await Promise.all(buttons)).map((button) => button.evaluate((node) => node.click())),
  );
  for (const one of [on, beside]) await one.step("convert.order");
  expect(funds.conversions).toHaveLength(1);
  const paid = `${funds.conversions[0]?.fromAmount} USD`;
  for (const one of [on, beside]) await figure(one, paid);
  // No tab says that both were made.
  const told = [page, other].map((one) => one.getByText(on.t("convert.earlier"), { exact: true }));
  const counts = await Promise.all(told.map((one) => one.count()));
  expect(counts.filter((count) => count === 0).length).toBeGreaterThan(0);
});

test("兑换 · 只用键盘：选方向、询价、确认，焦点跟到标题，下一个可操作的就是确认", async ({
  browserName,
  context,
  page,
}) => {
  const server = await start(context);
  const on = await open(page, "convert");
  await on.see("convert.range", { min: "10.00 USD", max: "1,000.00 USD" });
  await on.main.getByRole("radio", { name: on.t("convert.buy") }).focus();
  await page.keyboard.press("ArrowDown");
  await on.see("convert.range", { min: "10.000000 USDT", max: "1,000.000000 USDT" });
  await expect(on.main.getByRole("radio", { name: on.t("convert.sell") })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(on.field("convert.amountUsdt")).toBeFocused();
  await page.keyboard.type("50");
  // Held down, it asks once and confirms nothing.
  for (let press = 0; press < 3; press += 1) await page.keyboard.press("Enter");
  await expect(
    on.main.getByRole("heading", { level: 2, name: on.t("convert.confirm") }),
  ).toBeFocused();
  await page.keyboard.press("Enter");
  expect(server.sent("submitConversion")).toBe(0);
  await page.keyboard.press(buttonTab(browserName));
  await expect(on.button(on.t("convert.submit"))).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(
    on.main.getByRole("heading", { level: 2, name: on.t("convert.order") }),
  ).toBeFocused();
  await figure(on, "49.80 USD");
  expect(server.sent("quoteConversion")).toBe(1);
  expect(server.bank.funds.conversions).toHaveLength(1);
});

test("兑换 · 双击的第二下落到确认上不算确认，确认处双击只发一次", async ({ context, page }) => {
  const server = await start(context);
  const on = await open(page, "convert");
  const press = async (name: "action.getQuote" | "convert.submit", clickCount: number) => {
    const box = await on.button(on.t(name)).boundingBox();
    if (!box) throw new Error("no button");
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    await page.mouse.down({ clickCount });
    await page.mouse.up({ clickCount });
  };
  await on.field("convert.amountUsd").fill("100");
  await press("action.getQuote", 1);
  await on.step("convert.confirm");
  await press("convert.submit", 2);
  await page.waitForTimeout(300);
  await on.step("convert.confirm");
  expect(server.sent("submitConversion")).toBe(0);
  await on.button(on.t("convert.submit")).dblclick();
  await on.step("convert.order");
  expect(server.sent("submitConversion")).toBe(1);
});

test("兑换 · 停兑、数量不足与待核对款项各有说明，另一个方向不受影响", async ({ context, page }) => {
  const server = await start(context);
  const { funds } = server.bank;
  funds.shake("USD", false);
  const on = await open(page, "convert", "en-US", 375);
  await on.see("convert.closed");
  await on.inspect("wallet-convert-closed");
  await on.main.getByRole("radio", { name: on.t("convert.sell") }).check();
  await on.field("convert.amountUsdt").fill("900");
  await on.press("action.getQuote");
  await on.alarm("problem.CONVERT_LIMIT");
  server.next.set("quoteConversion", () => {
    throw new Refusal("RATE_LIMITED", 30);
  });
  await on.field("convert.amountUsdt").fill("50");
  await on.press("action.getQuote");
  await expect(on.main.getByRole("alert").first()).toBeVisible();
  await on.inspect("wallet-convert-limited");
  await page.reload();
  funds.due = true;
  await on.main.getByRole("radio", { name: on.t("convert.sell") }).check();
  await on.field("convert.amountUsdt").fill("50");
  await on.press("action.getQuote");
  await on.alarm("convert.due");
  await on.inspect("wallet-convert-due");
  expect(server.outside).toEqual([]);
});

test("兑换与提现 · 浏览器没有锁时都不提供，写明原因，什么都没有发出", async ({ context, page }) => {
  await context.addInitScript(() => {
    Reflect.deleteProperty(Navigator.prototype, "locks");
  });
  const server = await start(context);
  const on = await open(page, "convert", "zh-CN", 375);
  await on.see("form.locks");
  await expect(on.main.getByRole("radio")).toHaveCount(0);
  await expect(on.button(on.t("action.getQuote"))).toHaveCount(0);
  await on.inspect("wallet-convert-locks");
  const beside = await open(await context.newPage(), "withdraw", "zh-CN", 375);
  await beside.see("form.locks");
  await expect(beside.button(on.t("withdraw.new"))).toHaveCount(0);
  for (const name of ["quoteConversion", "submitConversion", "submitWithdrawal"] as const)
    expect(server.sent(name)).toBe(0);
});
