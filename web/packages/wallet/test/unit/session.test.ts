import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { createSession, type Gateway, type Session, WalletFailure } from "../../src/session";
import { account } from "../sample";

class Channel {
  static open: Channel[] = [];
  onmessage: (() => void) | null = null;
  constructor() {
    Channel.open.push(this);
  }
  postMessage() {
    for (const peer of Channel.open) if (peer !== this) peer.onmessage?.();
  }
  close() {
    Channel.open = Channel.open.filter((peer) => peer !== this);
  }
}

let hidden = false;
beforeEach(() => {
  Channel.open = [];
  hidden = false;
  vi.stubGlobal("BroadcastChannel", Channel);
  vi.spyOn(document, "hidden", "get").mockImplementation(() => hidden);
});
const stops: (() => void)[] = [];
afterEach(() => {
  for (const stop of stops.splice(0)) stop();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

function open(overrides: Partial<Gateway> = {}) {
  const gateway = {
    read: vi.fn<Gateway["read"]>(async () => account),
    signOut: vi.fn<Gateway["signOut"]>(async () => {}),
    ...overrides,
  };
  const store = createSession(gateway);
  stops.push(store.subscribe(() => {}));
  return { gateway, store };
}
const settle = () => new Promise((resolve) => setTimeout(resolve));
function look(state: "hidden" | "visible") {
  hidden = state === "hidden";
  document.dispatchEvent(new Event("visibilitychange"));
}

test("启动时核对一次，多个订阅共用同一会话，全部退订后停止", async () => {
  const { gateway, store } = open();
  const second = vi.fn();
  const stop = store.subscribe(second);
  expect(store.read()).toEqual({ kind: "checking" });
  await settle();
  expect(gateway.read).toHaveBeenCalledOnce();
  expect(second).toHaveBeenCalledOnce();
  expect(store.read()).toEqual({ kind: "ready", session: account, stale: false });
  stop();
  expect(store.read().kind).toBe("ready");
  stops.pop()?.();
  expect(store.read()).toEqual({ kind: "checking" });
  expect(Channel.open).toHaveLength(0);
});

test("未登录与会话失效分开说明，失败保留服务端代码", async () => {
  const read = vi
    .fn<Gateway["read"]>()
    .mockResolvedValueOnce(null)
    .mockRejectedValueOnce(new WalletFailure("RATE_LIMITED"))
    .mockRejectedValueOnce(new TypeError("offline"))
    .mockResolvedValueOnce(account)
    .mockResolvedValueOnce(null);
  const { store } = open({ read });
  await settle();
  expect(store.read()).toEqual({ kind: "guest", ended: false });
  await store.check();
  expect(store.read()).toEqual({ kind: "failed", during: "check", code: "RATE_LIMITED" });
  await store.check();
  expect(store.read()).toEqual({ kind: "failed", during: "check", code: "UNAVAILABLE" });
  await store.check();
  await store.check();
  expect(read.mock.calls[4]?.[1]).toBe(account);
  expect(store.read()).toEqual({ kind: "guest", ended: true });
});

test("退出先清空本页，成功后其他标签页立即清空并重新核对", async () => {
  let signedIn = true;
  const read = async () => (signedIn ? account : null);
  let done = () => {};
  const signOut = vi.fn(
    () =>
      new Promise<void>((resolve) => {
        done = () => {
          signedIn = false;
          resolve();
        };
      }),
  );
  const { store } = open({ read, signOut });
  const { store: other } = open({ read });
  await settle();
  const leaving = store.signOut();
  expect(store.read()).toEqual({ kind: "checking" });
  await store.signOut();
  expect(other.read().kind).toBe("ready");
  done();
  await leaving;
  expect(store.read()).toEqual({ kind: "guest", ended: false });
  await settle();
  expect(other.read()).toEqual({ kind: "guest", ended: true });
  expect(signOut).toHaveBeenCalledOnce();
});

test("退出结果未知时只核对会话，不重发退出", async () => {
  const signOut = vi.fn<Gateway["signOut"]>().mockRejectedValue(new TypeError("offline"));
  const { store } = open({ signOut });
  await settle();
  await store.signOut();
  expect(store.read()).toEqual({ kind: "failed", during: "signOut", code: "UNAVAILABLE" });
  await store.check();
  expect(store.read().kind).toBe("ready");
  expect(signOut).toHaveBeenCalledOnce();
});

test("切到后台即遮住，回到前台确认后才显示，未登录时不查", async () => {
  const read = vi.fn<Gateway["read"]>(async () => account);
  const { store } = open({ read });
  await settle();
  look("hidden");
  expect(store.read()).toMatchObject({ kind: "ready", stale: true });
  await settle();
  expect(read).toHaveBeenCalledOnce();
  look("visible");
  expect(store.read()).toMatchObject({ kind: "ready", stale: true });
  await settle();
  expect(store.read()).toMatchObject({ kind: "ready", stale: false });
  read.mockResolvedValueOnce(null);
  look("visible");
  await settle();
  expect(store.read()).toEqual({ kind: "guest", ended: true });
  look("visible");
  expect(read).toHaveBeenCalledTimes(3);
});

test("从浏览器缓存恢复的页面重新核对", async () => {
  const { gateway, store } = open();
  await settle();
  const event = new Event("pageshow") as PageTransitionEvent;
  window.dispatchEvent(event);
  expect(store.read()).toMatchObject({ stale: false });
  Object.assign(event, { persisted: true });
  window.dispatchEvent(event);
  expect(store.read()).toMatchObject({ stale: true });
  await settle();
  expect(gateway.read).toHaveBeenCalledTimes(2);
});

test("较早的核对结果迟到时丢弃", async () => {
  const replies: ((session: Session | null) => void)[] = [];
  const { store } = open({ read: () => new Promise((resolve) => replies.push(resolve)) });
  const second = store.check();
  replies[1]?.(null);
  await second;
  replies[0]?.(account);
  await settle();
  expect(store.read()).toEqual({ kind: "guest", ended: false });
});

test("到期时刻清空，长会话分段计时，已过期的响应不显示", async () => {
  vi.useFakeTimers();
  const expiresAt = new Date(Date.now() + 90000).toISOString();
  const { store } = open({ read: async () => ({ ...account, expiresAt }) });
  await vi.advanceTimersByTimeAsync(89999);
  expect(store.read().kind).toBe("ready");
  await vi.advanceTimersByTimeAsync(1);
  expect(store.read()).toEqual({ kind: "guest", ended: true });
  await store.check();
  expect(store.read()).toEqual({ kind: "guest", ended: true });
});

test("浏览器禁用标签页通信时仍可使用", async () => {
  vi.stubGlobal("BroadcastChannel", undefined);
  const { store } = open();
  await settle();
  await store.signOut();
  expect(store.read()).toEqual({ kind: "guest", ended: false });
});
