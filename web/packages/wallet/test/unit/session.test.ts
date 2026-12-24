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
  expect(store.read()).toEqual({ kind: "ready", session: account });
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
  expect(store.read()).toEqual({ kind: "checking", locale: account.locale });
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
  // Only the language survives. Nothing personal is left to render.
  expect(store.read()).toEqual({ kind: "checking", locale: account.locale });
  await settle();
  expect(read).toHaveBeenCalledOnce();
  look("visible");
  expect(store.read()).toEqual({ kind: "checking", locale: account.locale });
  await settle();
  expect(read.mock.calls[1]?.[1]).toBe(account);
  expect(store.read()).toEqual({ kind: "ready", session: account });
  read.mockResolvedValueOnce(null);
  look("visible");
  await settle();
  expect(store.read()).toEqual({ kind: "guest", ended: true });
  look("visible");
  expect(read).toHaveBeenCalledTimes(3);
});

// Every read is answered by hand, so a reply can meet a page in any state.
function replying() {
  const calls: { signal: AbortSignal; current?: Session; reply: (s: Session | null) => void }[] =
    [];
  const read: Gateway["read"] = (signal, current) =>
    new Promise((reply) => calls.push({ signal, reply, ...(current ? { current } : {}) }));
  return { calls, read };
}

test("首次核对期间切到后台，中止请求，迟到的响应不显示", async () => {
  const { calls, read } = replying();
  const { store } = open({ read });
  look("hidden");
  expect(calls[0]?.signal.aborted).toBe(true);
  calls[0]?.reply(account);
  await settle();
  expect(store.read()).toEqual({ kind: "checking" });
  expect(calls).toHaveLength(1);
  look("visible");
  look("visible");
  expect(calls).toHaveLength(2);
  calls[1]?.reply(account);
  await settle();
  expect(store.read()).toEqual({ kind: "ready", session: account });
});

test("回到前台核对时又切走，中止请求，响应到达时仍在后台则不显示", async () => {
  const { calls, read } = replying();
  const { store } = open({ read });
  const covered = { kind: "checking", locale: account.locale };
  calls[0]?.reply(account);
  await settle();
  look("hidden");
  look("visible");
  look("hidden");
  expect(calls[1]?.signal.aborted).toBe(true);
  calls[1]?.reply(account);
  await settle();
  expect(store.read()).toEqual(covered);
  look("visible");
  // The browser reports the change only after this answer.
  hidden = true;
  calls[2]?.reply(account);
  await settle();
  expect(calls[2]?.signal.aborted).toBe(false);
  expect(store.read()).toEqual(covered);
  look("visible");
  expect(calls[3]?.current).toBe(account);
  calls[3]?.reply(null);
  await settle();
  expect(store.read()).toEqual({ kind: "guest", ended: true });
});

test("后台打开或收到其他标签页通知时只清空，回到前台再核对", async () => {
  hidden = true;
  const { gateway, store } = open();
  await settle();
  expect(gateway.read).not.toHaveBeenCalled();
  look("visible");
  await settle();
  expect(store.read().kind).toBe("ready");
  // A notice clears the page at once, before the server has answered.
  Channel.open[0]?.onmessage?.();
  expect(store.read()).toEqual({ kind: "checking", locale: account.locale });
  await settle();
  expect(store.read().kind).toBe("ready");
  expect(gateway.read).toHaveBeenCalledTimes(2);
  hidden = true;
  Channel.open[0]?.onmessage?.();
  await settle();
  expect(store.read()).toEqual({ kind: "checking", locale: account.locale });
  expect(gateway.read).toHaveBeenCalledTimes(2);
});

test("退出途中切换前后台或收到通知，不中止也不重发退出", async () => {
  let done = () => {};
  let leaving: AbortSignal | undefined;
  const signOut = vi.fn<Gateway["signOut"]>((signal) => {
    leaving = signal;
    return new Promise((resolve) => {
      done = resolve;
    });
  });
  const { gateway, store } = open({ signOut });
  await settle();
  const result = store.signOut();
  look("hidden");
  look("visible");
  Channel.open[0]?.onmessage?.();
  look("hidden");
  expect(leaving?.aborted).toBe(false);
  done();
  await result;
  expect(store.read()).toEqual({ kind: "guest", ended: false });
  expect(signOut).toHaveBeenCalledOnce();
  expect(gateway.read).toHaveBeenCalledOnce();
});

test("从浏览器缓存恢复的页面重新核对", async () => {
  const { gateway, store } = open();
  await settle();
  const event = new Event("pageshow") as PageTransitionEvent;
  window.dispatchEvent(event);
  expect(store.read().kind).toBe("ready");
  Object.assign(event, { persisted: true });
  window.dispatchEvent(event);
  expect(store.read().kind).toBe("checking");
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
