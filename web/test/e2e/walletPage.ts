import { AxeBuilder } from "@axe-core/playwright";
import { type BrowserContext, expect, type Page } from "@playwright/test";
import { type Locale, type MessageKey, translate } from "../../packages/contracts/src/wallet";
import { fundPassword } from "../../packages/wallet/test/funds";
import { press } from "./press";
import { origin, WalletServer } from "./walletServer";

/** What the browser cases of a signed-in customer do again and again. */
export function reader(page: Page, locale: Locale, width: number) {
  const t = (key: MessageKey, params = {}) => translate(locale, key, params);
  const main = page.getByRole("main");
  const button = (name: string) => main.getByRole("button", { name, exact: true });
  return {
    t,
    main,
    button,
    press: (key: MessageKey) => press(button(t(key))),
    see: (key: MessageKey, params = {}) =>
      expect(main.getByText(t(key, params), { exact: true }).first()).toBeVisible(),
    notice: (key: MessageKey) =>
      expect(page.getByText(t(key), { exact: true }).first()).toBeVisible(),
    step: (key: MessageKey) =>
      expect(main.getByRole("heading", { level: 2, name: t(key), exact: true })).toBeVisible(),
    alarm: (key: MessageKey, params = {}) =>
      expect(main.getByRole("alert").first()).toHaveText(t(key, params)),
    field: (key: MessageKey) => main.getByLabel(t(key), { exact: true }),
    /** Fits the screen, is readable by assistive technology, and is on record. */
    async inspect(name: string) {
      const wide = () => document.documentElement.scrollWidth <= innerWidth;
      expect(await page.evaluate(wide)).toBe(true);
      const report = await new AxeBuilder({ page })
        .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
        .analyze();
      expect(report.violations.map((v) => v.id)).toEqual([]);
      // A choice is pressed by its label. Firefox lays out in 1/60 px.
      const targets =
        "main button, main a, main select, main .kyc-choice, main .wallet-field > input";
      for (const height of await page
        .locator(targets)
        .filter({ visible: true })
        .evaluateAll((all) => all.map((node) => node.getBoundingClientRect().height)))
        expect(height).toBeGreaterThanOrEqual(44 - 1 / 60);
      await page.screenshot({
        path: `artifacts/browser/${name}-${locale}-${width}.png`,
        fullPage: true,
      });
    },
  };
}
export type Reader = ReturnType<typeof reader>;

export async function start(context: BrowserContext) {
  const server = new WalletServer();
  server.account.fund = fundPassword;
  server.account.totp = true;
  await server.attach(context);
  server.signIn();
  return server;
}
export async function open(page: Page, path: string, locale: Locale = "zh-CN", width = 1440) {
  await page.addInitScript((value) => localStorage.setItem("lpmm:locale:wallet", value), locale);
  await page.setViewportSize({ width, height: 812 });
  await page.goto(`${origin}/app#/${path}`);
  return reader(page, locale, width);
}
/** What a script, an extension or the next user of this browser could read. */
export const readable = (page: Page) =>
  page.evaluate(() =>
    [
      document.documentElement.outerHTML,
      window.location.href,
      JSON.stringify({ ...localStorage, ...sessionStorage, state: window.history.state }),
    ].join(" "),
  );
export const stored = (page: Page) =>
  page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage }));
