import { afterEach, expect, test, vi } from "vitest";
import { createLinks, type Links } from "../../src/links";
import { account, token } from "../sample";

const stops: (() => void)[] = [];
afterEach(() => {
  for (const stop of stops.splice(0)) stop();
});
function follow(links: Links) {
  const listener = vi.fn();
  stops.push(links.subscribe(listener));
  return listener;
}
function visit(hash: string) {
  window.history.replaceState(null, "", hash);
  window.dispatchEvent(new Event("hashchange"));
}

test("四种链接读入内存，令牌同一步从地址栏抹去，不进存储", () => {
  for (const [path, page] of [
    ["verify-email", "verifyEmail"],
    ["reset-password", "resetPassword"],
    ["change-email", "changeEmail"],
    ["recovery", "recovery"],
  ] as const) {
    window.history.replaceState(null, "", `/app?a=1#/${path}?token=${token}`);
    const before = window.history.length;
    const links = createLinks();
    expect(links.read()).toEqual({ id: 1, page, token });
    expect(window.location.href.endsWith(`/app?a=1#/${path}`)).toBe(true);
    expect(window.history.length).toBe(before);
    expect(JSON.stringify({ ...localStorage, ...sessionStorage })).not.toContain(token);
  }
});

test("其他页面、残缺或不合契约的令牌不采用，查询参数一律抹去", () => {
  for (const hash of [
    `#/assets?token=${token}`,
    `#/admin?token=${token}`,
    "#/verify-email?token=",
    "#/verify-email?token=short",
    "#/verify-email?code=1",
    "#/verify-email",
  ]) {
    window.history.replaceState(null, "", `/app${hash}`);
    expect(createLinks().read(), hash).toBeUndefined();
    expect(window.location.hash).toBe(hash.split("?")[0]);
  }
});

test("同一标签页打开新链接时替换旧的，其他监听者看到的已是干净地址", () => {
  window.history.replaceState(null, "", "/app#/sign-in");
  const seen: string[] = [];
  const look = () => seen.push(window.location.hash);
  window.addEventListener("hashchange", look);
  const links = createLinks();
  const changed = follow(links);
  follow(links);
  visit(`#/verify-email?token=${token}`);
  expect(links.read()).toEqual({ id: 1, page: "verifyEmail", token });
  links.refuse(account.csrf);
  expect(links.read()).toEqual({ id: 1, page: "verifyEmail", token, refused: account.csrf });
  visit(`#/change-email?token=${"U".repeat(43)}`);
  expect(links.read()).toEqual({ id: 2, page: "changeEmail", token: "U".repeat(43) });
  links.drop();
  expect(links.read()).toBeUndefined();
  links.refuse(account.csrf);
  expect(links.read()).toBeUndefined();
  expect(changed).toHaveBeenCalledTimes(4);
  expect(seen).toEqual(["#/verify-email", "#/change-email"]);
  window.removeEventListener("hashchange", look);
  // Listening goes on until the last one has left.
  stops.shift()?.();
  visit(`#/recovery?token=${token}`);
  expect(links.read()?.id).toBe(3);
  stops.shift()?.();
  visit(`#/recovery?token=${token}`);
  expect(links.read()?.id).toBe(3);
});
