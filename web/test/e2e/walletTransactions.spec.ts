import { readFileSync } from "node:fs";
import { expect, type Page, test } from "@playwright/test";
import { everyRow, fileOf, orders, type Row } from "../../packages/wallet/test/history";
import { buttonTab } from "./buttonTab";
import { open, type Reader, readable, start } from "./walletPage";
import { csvHeaders, Refusal, type WalletServer } from "./walletServer";

test.use({ timezoneId: "America/New_York" });

function fill(server: WalletServer, size = 20) {
  const { funds } = server.bank;
  funds.history = everyRow;
  funds.orders = [...orders];
  funds.size = size;
}
const isFailedDeposit = (row: Row) =>
  row.transactionType === "DEPOSIT" && row.displayStatus === "FAILED";
const lines = (on: Reader) => on.main.locator("tbody tr");
const line = (on: Reader, id: string) =>
  lines(on).nth(everyRow.findIndex((row) => row.transactionId === id));
const details = (on: Reader, id: string) => line(on, id).getByRole("button");
/** What reaches the disk, and under which name. */
async function saved(page: Page, act: () => Promise<void>) {
  const [download] = await Promise.all([page.waitForEvent("download"), act()]);
  return { name: download.suggestedFilename(), text: readFileSync(await download.path(), "utf8") };
}

for (const width of [375, 1440])
  for (const locale of ["zh-CN", "en-US"] as const) {
    test(`交易记录 · ${width} px · ${locale} · 列表、筛选、翻页、详情与导出`, async ({
      context,
      page,
    }) => {
      test.setTimeout(120000);
      const server = await start(context);
      const on = await open(page, "transactions", locale, width);
      await on.see("transactions.empty");
      await on.inspect("wallet-history-empty");
      fill(server);
      await on.press("assets.refresh");
      await expect(lines(on)).toHaveCount(20);
      await expect(line(on, "C1")).toContainText("998.003992 USDT");
      await expect(line(on, "D1")).toContainText("—");
      await expect(line(on, "W12")).toContainText(on.t("transactions.partlyPaid"));
      await expect(line(on, "W12")).not.toContainText(on.t("displayStatus.COMPLETED"));
      await on.press("recipients.more");
      await expect(lines(on)).toHaveCount(everyRow.length);
      await expect(details(on, "W2")).toBeFocused();
      await expect(line(on, "W9")).toContainText(on.t("transactions.bounced"));
      await expect(line(on, "W7")).toContainText(on.t("displayStatus.PROCESSING"));
      await expect(line(on, "W10")).toContainText(on.t("transactions.uncharged"));
      await on.inspect("wallet-history-list");

      await details(on, "W9").click();
      const dialog = page.getByRole("dialog");
      await expect(dialog.getByRole("heading", { level: 2 })).toBeFocused();
      await expect(dialog.getByText("****6789")).toBeVisible();
      await expect(dialog.getByText(on.t("withdraw.returnedHint"))).toBeVisible();
      await expect(dialog.getByText(/ UTC$/)).toHaveCount(2);
      await on.inspect("wallet-history-detail");
      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
      await expect(details(on, "W9")).toBeFocused();

      const fold = on.button(on.t("transactions.filter"));
      if (width === 375) await fold.click();
      else await expect(fold).toBeHidden();
      await on.field("csv.type").selectOption("DEPOSIT");
      await on.field("csv.status").selectOption("FAILED");
      await on.field("transactions.from").fill("2026-12-23");
      await on.field("transactions.to").fill("2026-12-22");
      await on.press("transactions.apply");
      await on.see("transactions.dateOrder");
      await expect(on.field("transactions.to")).toBeFocused();
      await on.inspect("wallet-history-filter");
      await on.field("transactions.to").fill("2026-12-24");
      await on.press("transactions.apply");
      await expect(lines(on)).toHaveCount(2);
      if (width === 375) await fold.click();
      const picked = [
        on.t("transactionType.DEPOSIT"),
        on.t("displayStatus.FAILED"),
        `${on.t("transactions.from")} 2026-12-23`,
        `${on.t("transactions.to")} 2026-12-24`,
      ].join(", ");
      await on.see("transactions.applied", { picked });
      if (width === 375) await expect(on.field("csv.type")).toBeHidden();
      await on.inspect("wallet-history-applied");

      await on.press("action.export");
      await expect(on.main).toContainText(
        on.t("transactions.exportZone", { zone: "America/New_York" }),
      );
      await on.inspect("wallet-history-export");
      const file = await saved(page, () => on.press("transactions.exportStart"));
      const name = "transactions-2026-12-23-2026-12-24.csv";
      expect(file).toEqual({
        name,
        text: fileOf(everyRow.filter(isFailedDeposit), "America/New_York", locale),
      });
      await on.see("transactions.exported", { name });
      expect(await readable(page)).not.toContain("blob:");
      expect(server.outside).toEqual([]);
    });
  }

test("详情里再看最新状态，读不到时列表已有的内容仍在，可重试", async ({ context, page }) => {
  const server = await start(context);
  fill(server);
  const on = await open(page, "transactions");
  server.next.set("readTransaction", () => "drop");
  await details(on, "D6").click();
  await on.alarm("problem.UNAVAILABLE");
  await expect(page.getByRole("dialog")).toContainText("100.00 USD");
  await on.press("shell.retry");
  await expect(page.getByRole("dialog").getByRole("alert")).toHaveCount(0);
  await on.press("transactions.close");
  await expect(details(on, "D6")).toBeFocused();
  expect(server.sent("readTransaction")).toBe(2);
});

test("游标失效后从第一页重来并说明；读取失败不写成没有记录", async ({ context, page }) => {
  const server = await start(context);
  fill(server, 10);
  const on = await open(page, "transactions");
  await expect(lines(on)).toHaveCount(10);
  server.next.set("readTransactions", () => {
    throw new Refusal("INVALID_REQUEST");
  });
  await on.press("recipients.more");
  await on.see("transactions.anew");
  await expect(lines(on)).toHaveCount(10);
  server.next.set("readTransactions", () => "drop");
  await on.press("assets.refresh");
  await on.alarm("problem.UNAVAILABLE");
  await expect(lines(on)).toHaveCount(0);
  await expect(on.main.getByText(on.t("transactions.empty"))).toHaveCount(0);
  await on.press("assets.refresh");
  await expect(lines(on)).toHaveCount(10);
});

test("导出中断、只到一半、摘要缺失、内容不符、超限与退出时都不留下文件", async ({
  context,
  page,
}) => {
  const server = await start(context);
  fill(server);
  const on = await open(page, "transactions");
  await expect(lines(on)).toHaveCount(20);
  const downloads: string[] = [];
  page.on("download", (download) => downloads.push(download.suggestedFilename()));
  await on.press("action.export");
  const html = "\u{feff}<!doctype html><html></html>\r\n";
  for (const answer of [
    (route) => route.abort("connectionreset"),
    // Whole lines, and still not all of them.
    async (route, file) =>
      route.fulfill({
        headers: await csvHeaders(file),
        body: file.slice(0, file.indexOf("\r\n", 2000) + 2),
      }),
    // A site or a proxy that drops the header.
    async (route, file) => {
      const { "Content-Digest": _, ...rest } = await csvHeaders(file);
      await route.fulfill({ headers: rest, body: file });
    },
    async (route) => route.fulfill({ headers: await csvHeaders(html), body: html }),
    async (route, file) =>
      route.fulfill({
        headers: { ...(await csvHeaders(file)), "Content-Type": "text/html" },
        body: file,
      }),
  ] as NonNullable<WalletServer["exporting"]>[]) {
    server.exporting = answer;
    await on.press("transactions.exportStart");
    await on.alarm("transactions.exportFailed");
  }
  server.exporting = async () => {
    throw new Refusal("EXPORT_TOO_LARGE");
  };
  await on.press("transactions.exportStart");
  await on.alarm("problem.EXPORT_TOO_LARGE");
  let release = () => {};
  const held = new Promise<void>((resolve) => {
    release = resolve;
  });
  server.exporting = async (route, file) => {
    await held;
    // The page has given up on it by now.
    await route.fulfill({ headers: await csvHeaders(file), body: file }).catch(() => {});
  };
  await on.press("transactions.exportStart");
  await expect(on.button(on.t("transactions.exporting"))).toBeVisible();
  await page.getByRole("button", { name: on.t("action.signOut") }).click();
  await expect(page.getByRole("heading", { level: 1, name: on.t("page.signIn") })).toBeVisible();
  release();
  await page.waitForTimeout(500);
  expect(downloads).toEqual([]);
});

test("只用键盘完成筛选、查看详情与导出", async ({ context, page, browserName }) => {
  const server = await start(context);
  fill(server);
  const on = await open(page, "transactions");
  await expect(lines(on)).toHaveCount(20);
  const { keyboard } = page;
  const tab = buttonTab(browserName);
  // The native list is a matter of the browser. Everything after it is ours.
  await on.field("csv.type").selectOption("CONVERT");
  await on.button(on.t("transactions.apply")).focus();
  await keyboard.press("Enter");
  await expect(lines(on)).toHaveCount(2);
  await keyboard.press(tab);
  await keyboard.press(tab);
  await expect(on.button(on.t("action.export"))).toBeFocused();
  await keyboard.press(tab);
  await keyboard.press(tab);
  await expect(lines(on).first().getByRole("button")).toBeFocused();
  await keyboard.press("Enter");
  await expect(page.getByRole("dialog").getByRole("heading", { level: 2 })).toBeFocused();
  await expect(page.getByRole("dialog")).toContainText("0.999");
  await keyboard.press("Escape");
  await expect(lines(on).first().getByRole("button")).toBeFocused();
  await on.button(on.t("action.export")).focus();
  await keyboard.press("Enter");
  await on.button(on.t("transactions.exportStart")).focus();
  const file = await saved(page, () => keyboard.press("Enter"));
  expect(file.name).toMatch(/^transactions-\d{4}-\d\d-\d\d-\d{4}-\d\d-\d\d\.csv$/);
});
