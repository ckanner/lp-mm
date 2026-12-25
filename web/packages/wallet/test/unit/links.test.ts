import { afterEach, expect, test, vi } from "vitest";
import { createLinks } from "../../src/links";
import { account, token } from "../sample";

let life = new AbortController();
afterEach(() => {
  life.abort();
  life = new AbortController();
});
function visit(hash: string) {
  window.history.replaceState(null, "", hash);
  window.dispatchEvent(new Event("hashchange"));
}

test("各种链接读入内存，令牌同一步从地址栏抹去，不进存储", () => {
  for (const [path, page] of [
    ["verify-email", "verifyEmail"],
    ["reset-password", "resetPassword"],
    ["change-email", "changeEmail"],
    ["recovery", "recovery"],
    ["recipients", "recipients"],
  ] as const) {
    window.history.replaceState(null, "", `/app?a=1#/${path}?token=${token}`);
    const before = window.history.length;
    const links = createLinks(life.signal);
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
    expect(createLinks(life.signal).read(), hash).toBeUndefined();
    expect(window.location.hash).toBe(hash.split("?")[0]);
  }
});

test("同一标签页打开新链接时替换旧的，其他监听者看到的已是干净地址", () => {
  window.history.replaceState(null, "", "/app#/sign-in");
  const seen: string[] = [];
  const look = () => seen.push(window.location.hash);
  const links = createLinks(life.signal);
  window.addEventListener("hashchange", look);
  const changed = vi.fn();
  const stop = links.subscribe(changed);
  visit(`#/verify-email?token=${token}`);
  expect(links.read()).toEqual({ id: 1, page: "verifyEmail", token });
  links.refuse(1, account.csrf);
  expect(links.read()).toEqual({ id: 1, page: "verifyEmail", token, refused: account.csrf });
  visit(`#/change-email?token=${"U".repeat(43)}`);
  expect(links.read()).toEqual({ id: 2, page: "changeEmail", token: "U".repeat(43) });
  // Late news of the first letter does not touch the second one.
  links.refuse(1, account.csrf);
  links.drop(1);
  expect(links.read()).toEqual({ id: 2, page: "changeEmail", token: "U".repeat(43) });
  links.drop(2);
  expect(links.read()).toBeUndefined();
  links.refuse(2, account.csrf);
  expect(links.read()).toBeUndefined();
  expect(changed).toHaveBeenCalledTimes(4);
  expect(seen).toEqual(["#/verify-email", "#/change-email"]);
  window.removeEventListener("hashchange", look);
  stop();
  visit(`#/recovery?token=${token}`);
  expect(links.read()?.id).toBe(3);
  expect(changed).toHaveBeenCalledTimes(4);
});

// Last, because this one listens for as long as the page lives.
test("不给期限时一直监听", () => {
  window.history.replaceState(null, "", "/app#/sign-in");
  const links = createLinks();
  visit(`#/verify-email?token=${token}`);
  expect(links.read()?.token).toBe(token);
});
