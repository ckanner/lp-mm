import { beforeEach, expect, test, vi } from "vitest";
import { createDesk } from "../../src/desk";
import { issueOf } from "../../src/issue";
import { type Outcome, type SessionStore, WalletFailure } from "../../src/session";
import { account, gatewayOf, linksOf, token } from "../sample";

beforeEach(() => window.history.replaceState(null, "", `/app#/verify-email?token=${token}`));
function open() {
  const store = {
    read: vi.fn<SessionStore["read"]>(() => ({ kind: "ready", session: account })),
    subscribe: () => () => {},
    check: vi.fn(async () => {}),
    signOut: vi.fn(async () => {}),
    write: async (task: () => Promise<Outcome>) => {
      await task();
    },
  };
  const links = linksOf();
  const desk = createDesk(gatewayOf(account), store, links);
  desk.enter("account", "one");
  return { desk, links, store };
}
const refuse = (code: ConstructorParameters<typeof WalletFailure>[0], at?: string) => () =>
  Promise.reject(new WalletFailure(code, at));

test("拒绝保留代码与可重试时刻，断线、坏答复与 RESULT_UNKNOWN 一律是未知", () => {
  expect(issueOf(new WalletFailure("EMAIL_TAKEN"))).toEqual({
    kind: "refused",
    code: "EMAIL_TAKEN",
  });
  const until = Date.parse("2026-12-24T00:15:00.000Z");
  expect(issueOf(new WalletFailure("RATE_LIMITED", "2026-12-24T00:15:00.000Z"))).toEqual({
    kind: "refused",
    code: "RATE_LIMITED",
    until,
  });
  for (const error of [new TypeError("offline"), new WalletFailure("RESULT_UNKNOWN")])
    expect(issueOf(error)).toEqual({ kind: "unknown" });
});

test("换页即清除输入与进度，同一页重新进入时保留", () => {
  const { desk } = open();
  desk.type("one", "password", "secret");
  desk.enter("account", "one");
  expect(desk.draft("one", "password")).toBe("secret");
  desk.enter("convert", "two");
  desk.enter("account", "one");
  expect(desk.draft("one", "password")).toBe("");
  desk.type("one", "password", "secret");
  desk.restart();
  expect(desk.draft("one", "password")).toBe("");
});

test("本页的写请求只换发了会话时，同一页保留非密码字段，其他情形一律清除", async () => {
  const { desk, store } = open();
  const renew = (uid: string) =>
    desk.submit(async () => ({ ...account, uid, csrf: "B", identityRevision: "4" }));
  const fill = (view: string) => {
    desk.type(view, "email", "new@example.test", true);
    desk.type(view, "password", "secret");
  };
  const kept = (view: string) => [desk.draft(view, "email"), desk.draft(view, "password")];
  fill("one");
  await renew(account.uid);
  desk.enter("account", "two", "B");
  expect(kept("two")).toEqual(["new@example.test", ""]);
  // Once. The next change of the view is not of this renewal.
  desk.enter("account", "three", "B");
  expect(kept("three")).toEqual(["", ""]);
  for (const [uid, page, csrf] of [
    ["U0002", "account", "B"],
    [account.uid, "convert", "B"],
    [account.uid, "account", "C"],
    [account.uid, "account", undefined],
  ] as const) {
    desk.enter("account", "from");
    fill("from");
    await renew(uid);
    desk.enter(page, "to", csrf);
    expect(kept("to"), `${uid} ${page} ${csrf}`).toEqual(["", ""]);
  }
  store.read.mockReturnValue({ kind: "guest", ended: false });
  desk.enter("account", "from");
  fill("from");
  await renew(account.uid);
  desk.enter("account", "to", "B");
  expect(kept("to")).toEqual(["", ""]);
});

test("同时只有一个写请求，完成前后都通知订阅者", async () => {
  const { desk } = open();
  const seen: boolean[] = [];
  const stop = desk.subscribe(() => seen.push(desk.read().busy));
  let finish = () => {};
  const first = desk.submit(
    () =>
      new Promise((resolve) => {
        finish = () => resolve("same");
      }),
  );
  const second = vi.fn(async () => "same" as const);
  await desk.submit(second);
  expect(second).not.toHaveBeenCalled();
  finish();
  await first;
  expect([seen[0], seen.at(-1)]).toEqual([true, false]);
  await desk.submit(second);
  expect(second).toHaveBeenCalledOnce();
  const count = seen.length;
  stop();
  desk.restart();
  expect(seen).toHaveLength(count);
});

test("离线时不发送，再次提交与核对都先清掉旧问题", async () => {
  const { desk, store } = open();
  const online = vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
  const task = vi.fn(async () => "same" as const);
  await desk.submit(task);
  expect(task).not.toHaveBeenCalled();
  expect(desk.read()).toMatchObject({ busy: false, work: { issue: { kind: "offline" } } });
  online.mockReturnValue(true);
  await desk.submit(task);
  expect(desk.read().work.issue).toBeUndefined();
  await desk.submit(refuse("CONFLICT"));
  expect(desk.read().work.issue).toMatchObject({ code: "CONFLICT" });
  desk.check();
  expect(desk.read().work.issue).toBeUndefined();
  expect(store.check).toHaveBeenCalledOnce();
});

test("还在等待时离线提交，保留原来的限制，等待已过才只说离线", async () => {
  const { desk } = open();
  const online = vi.spyOn(navigator, "onLine", "get");
  const task = vi.fn(async () => "same" as const);
  const offline = async (code: "RATE_LIMITED" | "CONFLICT", at?: string) => {
    online.mockReturnValue(true);
    await desk.submit(refuse(code, at));
    online.mockReturnValue(false);
    await desk.submit(task);
    return desk.read().work.issue;
  };
  const at = "2099-01-01T00:00:00.000Z";
  const kept = { kind: "refused", code: "RATE_LIMITED", until: Date.parse(at), offline: true };
  expect(await offline("RATE_LIMITED", at)).toEqual(kept);
  expect(await offline("RATE_LIMITED", "2026-01-01T00:00:00.000Z")).toEqual({ kind: "offline" });
  expect(await offline("CONFLICT")).toEqual({ kind: "offline" });
  expect(task).not.toHaveBeenCalled();
});

test("绕过限流的重试再被限流时停用 30 秒，普通提交与其他拒绝不算", async () => {
  const { desk } = open();
  await desk.submit(refuse("RATE_LIMITED"));
  expect(desk.read().work.rest).toBeUndefined();
  await desk.submit(refuse("UNAVAILABLE"), true);
  expect(desk.read().work.rest).toBeUndefined();
  const from = Date.now();
  await desk.submit(refuse("RATE_LIMITED"), true);
  expect(desk.read().work.rest).toBeGreaterThanOrEqual(from + 30000);
  expect(desk.read().work.rest).toBeLessThanOrEqual(Date.now() + 30000);
});

test("离开页面后才到的答复不落在新页面，拒绝与未知结果都另行告知", async () => {
  const { desk } = open();
  await desk.submit(async (put) => {
    desk.enter("convert", "two");
    put({ otp: true });
    throw new WalletFailure("CONFLICT");
  });
  expect(desk.read()).toMatchObject({ busy: false, work: { view: "two" } });
  expect(desk.read().work).toEqual({ view: "two" });
  expect(desk.read().notice).toEqual({ text: "notice.refused", of: "account", on: "convert" });
  await desk.submit(async () => {
    desk.enter("account", "three");
    throw new TypeError("offline");
  });
  expect(desk.read().work).toEqual({ view: "three" });
  // Money may have moved, so this one says where to look.
  expect(desk.read().notice).toMatchObject({ text: "notice.conversionUnknown", on: "account" });
  await desk.submit(async () => {
    desk.enter("assets", "four");
    throw new TypeError("offline");
  });
  expect(desk.read().notice).toMatchObject({ text: "form.unknown", on: "assets" });
});

test("同一页换了链接后才到的拒绝，不说成离开了页面", async () => {
  const { desk } = open();
  await desk.submit(async () => {
    desk.enter("account", "two");
    throw new WalletFailure("TOKEN_INVALID");
  });
  expect(desk.read().notice).toEqual({ text: "notice.notDone", of: "account", on: "account" });
  await desk.submit(async () => {
    desk.enter("account", "three");
    throw new TypeError("offline");
  });
  expect(desk.read().notice?.text).toBe("form.unknown");
});

test("提交途中换了邮箱，迟到的锁定与动态码要求作废，网络限流与未知结果保留", async () => {
  const { desk } = open();
  const late = (error: Error) =>
    desk.submit(async () => {
      desk.forget();
      throw error;
    });
  for (const code of ["ACCOUNT_LOCKED", "OTP_REQUIRED"] as const) {
    await late(new WalletFailure(code, "2099-01-01T00:00:00.000Z"));
    expect(desk.read().work).toEqual({ view: "one" });
  }
  await late(new WalletFailure("RATE_LIMITED"));
  expect(desk.read().work.issue).toMatchObject({ code: "RATE_LIMITED" });
  await late(new TypeError("offline"));
  expect(desk.read().work.issue).toEqual({ kind: "unknown" });
});

test("成功消息只在下一页显示一次，再换页或再提交即消失", async () => {
  const { desk } = open();
  const succeed = () =>
    desk.submit(async (_, finish) => {
      finish("notice.fundPassword");
      return "same";
    });
  await succeed();
  desk.enter("account", "one, renewed");
  expect(desk.read().notice?.on).toBeUndefined();
  desk.enter("convert", "two");
  expect(desk.read().notice?.on).toBe("convert");
  desk.enter("convert", "two, renewed");
  expect(desk.read().notice?.on).toBe("convert");
  desk.enter("account", "three");
  expect(desk.read().notice).toBeUndefined();
  await succeed();
  desk.enter("convert", "four");
  await desk.submit(async () => "same");
  expect(desk.read().notice).toBeUndefined();
});

test("迟到的成功不把客户从别的页面拉走，在当前页面说明", async () => {
  const { desk } = open();
  window.history.replaceState(null, "", "/app#/fund-password");
  const succeed = (leave: boolean) =>
    desk.submit(async (_, finish) => {
      if (leave) desk.enter("changeEmail", "two");
      finish("notice.fundPassword", "account");
      return "same";
    });
  desk.enter("fundPassword", "one, again");
  await succeed(false);
  expect(window.location.hash).toBe("#/account");
  window.history.replaceState(null, "", "/app#/change-email");
  await succeed(true);
  expect(window.location.hash).toBe("#/change-email");
  // The renewed session makes the same page a new view.
  desk.enter("changeEmail", "two, renewed");
  expect(desk.read().notice).toMatchObject({ text: "notice.fundPassword", on: "changeEmail" });
});

test("成功后仍在同一页的，说明就留在这一页，地址不变", async () => {
  const { desk } = open();
  window.history.replaceState(null, "", "/app#/recipients");
  desk.enter("recipients", "two");
  const seen = vi.fn();
  window.addEventListener("hashchange", seen);
  await desk.submit(async (_, finish) => {
    finish("notice.recipientAdded", "recipients");
    return "same";
  });
  window.removeEventListener("hashchange", seen);
  expect(desk.read().notice).toMatchObject({ on: "recipients" });
  expect(seen).not.toHaveBeenCalled();
  desk.enter("account", "three");
  expect(desk.read().notice).toBeUndefined();
});

test("换了邮箱后，上一个邮箱的拒绝与动态码要求作废，网络限流与未知结果保留", async () => {
  const { desk } = open();
  await desk.submit(refuse("OTP_REQUIRED"));
  desk.forget();
  expect(desk.read().work).toEqual({ view: "one" });
  await desk.submit(refuse("ACCOUNT_LOCKED", "2099-01-01T00:00:00.000Z"));
  desk.forget();
  expect(desk.read().work).toEqual({ view: "one" });
  await desk.submit(refuse("RATE_LIMITED", "2099-01-01T00:00:00.000Z"));
  desk.forget();
  expect(desk.read().work.issue).toMatchObject({ code: "RATE_LIMITED" });
  await desk.submit(() => Promise.reject(new TypeError("offline")));
  desk.forget();
  expect(desk.read().work.issue).toEqual({ kind: "unknown" });
});

test("同一会话只核对一次，换了会话可再核对", () => {
  const { desk, store } = open();
  expect(desk.doubt("A")).toBe(true);
  expect(desk.doubt("A")).toBe(false);
  expect(store.check).toHaveBeenCalledOnce();
  expect(desk.doubt("B")).toBe(true);
  expect(store.check).toHaveBeenCalledTimes(2);
});

test("拒绝到达前打开了新链接时，不把新链接记为被拒", async () => {
  const { desk, links } = open();
  await desk.submit(async () => {
    window.history.replaceState(null, "", `/app#/reset-password?token=${token}`);
    window.dispatchEvent(new Event("hashchange"));
    throw new WalletFailure("UNAUTHENTICATED");
  });
  expect(links.read()).toEqual({ id: 2, page: "resetPassword", token });
  links.drop(2);
  await desk.submit(refuse("UNAUTHENTICATED"));
  expect(links.read()).toBeUndefined();
});

test("要求动态码时记下，链接被本会话拒绝时保留令牌", async () => {
  const { desk, links, store } = open();
  await desk.submit(refuse("OTP_REQUIRED"));
  expect(desk.read().work.otp).toBe(true);
  store.read.mockReturnValueOnce({ kind: "guest", ended: false });
  await desk.submit(refuse("UNAUTHENTICATED"));
  expect(links.read()).toEqual({ id: 1, page: "verifyEmail", token });
  await desk.submit(refuse("UNAUTHENTICATED"));
  expect(links.read()).toEqual({ id: 1, page: "verifyEmail", token, refused: account.csrf });
});

test("退出先清除输入", () => {
  const { desk, store } = open();
  desk.type("one", "password", "secret");
  desk.application.choose("INDIVIDUAL");
  desk.application.write("ssn", "secret");
  desk.signOut();
  expect(desk.draft("one", "password")).toBe("");
  // Before the answer, and however the session ends.
  expect(desk.application.read().type).toBeUndefined();
  expect(desk.application.value("ssn")).toBe("");
  expect(store.signOut).toHaveBeenCalledOnce();
});

test("退出登录当场清除正在添加的收款方式，不等服务端答复", () => {
  const { desk } = open();
  desk.recipient.open();
  desk.signOut();
  expect(desk.recipient.read().open).toBe(false);
});
