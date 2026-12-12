import { test } from "@playwright/test";
import { loadFixture } from "./fixture";
import { observer, operator } from "./operations";
import { customer, dealer, type Receipt, reader } from "./platform";

// One clean database per run. No test can pass by using a preselected order ID.
test.describe.configure({ mode: "serial" });
let order: Receipt;
test("客户交易", async ({ page }) => {
  order = await customer(page, loadFixture());
});
test("客户只读", async ({ page }) => reader(page, loadFixture(), order));
test("运营操作", async ({ page }) => operator(page, loadFixture(), order));
test("内部只读", async ({ page }) => observer(page, loadFixture(), order));
test("交易员", async ({ page }) => dealer(page, loadFixture()));
