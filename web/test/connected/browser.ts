import { expect, type Page, type Response, test } from "@playwright/test";
import { type Fixture, nextCode, type Role } from "./fixture";
import { open } from "./open";

const labels = {
  customer: "客户交易",
  "platform-reader": "客户只读",
  dealer: "交易员",
  operator: "运营操作",
  "ops-reader": "内部只读",
};
export const origins = {
  platform: "https://platform.localhost:5173",
  ops: "https://ops.localhost:5174",
} as const;
const prefixes = { platform: "/v1", ops: "/ops/v1" } as const;
export function button(page: Page, name: string | RegExp) {
  return page.getByRole("button", { name, exact: typeof name === "string" });
}
export function press(page: Page, name: string | RegExp) {
  return button(page, name).press("Enter");
}
export function text(page: Page, name: string, value: string) {
  return page.getByRole("textbox", { name, exact: true }).fill(value);
}
export function select(page: Page, name: string, value: string) {
  return page.getByRole("combobox", { name, exact: true }).selectOption(value);
}
export async function wrap(page: Page, width: number) {
  await page.setViewportSize({ width, height: 900 });
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
}

export async function response(
  page: Page,
  path: string,
  method: "GET" | "POST",
  action: () => Promise<unknown>,
  status = 200,
): Promise<Response> {
  const [result] = await Promise.all([
    page.waitForResponse(
      (reply) => new URL(reply.url()).pathname === path && reply.request().method() === method,
      { timeout: 12000 },
    ),
    action(),
  ]);
  if (result.status() !== status) throw new Error(`HTTP ${result.status()}`);
  expect(await result.headerValue("cache-control")).toBe("no-store");
  return result;
}

// Keep the CSRF value inside the live browser context. A direct refusal is
// independent evidence of the backend guard, even if the UI hides the button.
export async function forbidden(
  page: Page,
  site: keyof typeof origins,
  path: string,
  body: Record<string, unknown> | null,
  account?: string,
  status: 403 | 404 | 422 = 403,
) {
  const result = await page.evaluate(
    async ({ base, endpoint, payload, target, expected }) => {
      const session = await fetch(`${base}/session`, {
        mode: "same-origin",
        redirect: "error",
        cache: "no-store",
      });
      if (!session.ok) return false;
      const { csrf } = await session.json();
      const headers: Record<string, string> = { Accept: "application/json" };
      headers["X-CSRF-Token"] = csrf;
      if (target) headers["X-Account-ID"] = target;
      if (payload) {
        headers["Content-Type"] = "application/json";
      }
      const rejected = await fetch(`${base}${endpoint}`, {
        mode: "same-origin",
        redirect: "error",
        cache: "no-store",
        headers,
        ...(payload ? { method: "POST", body: JSON.stringify(payload) } : {}),
      });
      const row = await rejected.json();
      return (
        rejected.status === expected &&
        typeof row.requestId === "string" &&
        row.requestId.length > 0 &&
        row.requestId === rejected.headers.get("x-request-id") &&
        rejected.headers.get("cache-control") === "no-store" &&
        row.code ===
          ({ 403: "FORBIDDEN", 404: "NOT_FOUND", 422: "LIMIT_EXCEEDED" } as const)[expected] &&
        Object.keys(row).every((key) =>
          ["code", "requestId", "currentVersion", "operationId"].includes(key),
        )
      );
    },
    { base: prefixes[site], endpoint: path, payload: body, target: account, expected: status },
  );
  expect(result).toBe(true);
}
// Re-authenticate through the rendered login screen without navigating away
// from the tab that owns an unresolved customer order reference.
export async function signIn(page: Page, fixture: Fixture, role: Role) {
  const space = role === "operator" || role === "ops-reader" ? "ops" : "platform";
  const origin = origins[space],
    base = prefixes[space];
  const user = fixture.users[role];
  try {
    await page.getByLabel("账号", { exact: true }).fill(user.username);
    await page.getByLabel("密码", { exact: true }).fill(user.password);
    await page.getByLabel("六位动态口令", { exact: true }).fill(await nextCode(user, role));
    const result = await response(page, `${base}/session/login`, "POST", () => press(page, "登录"));
    const identity = await result.json();
    expect(identity.role === role && identity.principal === user.username).toBe(true);
  } catch (error) {
    // Do not expose locator arguments or a partially filled login page.
    await page.goto("about:blank");
    throw new Error(
      error instanceof Error && /^HTTP \d{3}$/.test(error.message)
        ? error.message
        : "测试身份验证失败",
    );
  }
  await expect(page.locator(".access-header")).toContainText(labels[role]);
  const cookies = await page.context().cookies(origin);
  expect(
    cookies.length === 1 &&
      cookies.every(
        (item) =>
          item.name === `__Host-lpmm-${space}` &&
          item.path === "/" &&
          item.secure &&
          item.httpOnly &&
          item.sameSite === "Strict",
      ),
  ).toBe(true);
  const other = space === "platform" ? "ops" : "platform";
  expect((await page.context().cookies(origins[other])).length).toBe(0);
}
type Check = (count: (path: string) => number) => Promise<void>;
export async function journey(page: Page, fixture: Fixture, role: Role, check: Check) {
  const space = role === "operator" || role === "ops-reader" ? "ops" : "platform";
  const origin = origins[space],
    base = prefixes[space];
  let clean = true;
  const writes = new Map<string, number>();
  page.on("pageerror", () => {
    clean = false;
  });
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.origin !== origin || /demo|Sample/.test(url.pathname)) clean = false;
    if (!["xhr", "fetch"].includes(request.resourceType())) return;
    if (!url.pathname.startsWith(`${base}/`)) clean = false;
    if (request.method() === "POST") writes.set(url.pathname, (writes.get(url.pathname) ?? 0) + 1);
  });
  const count = (path: string) => writes.get(`${base}${path}`) ?? 0;
  await test.step("双因子登录与入口隔离", async () => {
    await open(page, `${origin}/app`);
    await signIn(page, fixture, role);
    expect(count("/session/login")).toBe(1);
  });
  await check(count);
  await test.step("注销、清理与跨站检查", async () => {
    await response(page, `${base}/session/logout`, "POST", () => press(page, "退出"), 204);
    await expect(button(page, "登录")).toBeVisible();
    expect((await page.context().cookies(origin)).length).toBe(0);
    expect(await page.evaluate(() => localStorage.length)).toBe(0);
    expect(clean).toBe(true);
  });
}
