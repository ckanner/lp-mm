import {
  type Credentials,
  decodeSession,
  encodeLogin,
  type Session,
} from "@lpmm/contracts/session";
import { type Area, type Options, RateLimited, type Reply, SignInRequired, send } from "./http";
import { operationsView, platformView } from "./roles";

export type Access = Readonly<{
  profile: Omit<Session, "csrf">;
  request: (path: string, options?: Options) => Promise<Reply>;
}>;
export type Lease = Readonly<{
  access: Access;
  verify: (signal: AbortSignal) => Promise<void>;
  renew: (signal: AbortSignal) => Promise<Lease>;
  logout: (signal: AbortSignal) => Promise<undefined>;
  close: () => void;
}>;
type Authentication = Readonly<{
  area: Area;
  revoked: () => void;
  signal: AbortSignal;
}>;
export function authenticate(auth: Authentication, credentials?: Credentials) {
  return credentials
    ? start(auth, "/session/login", encodeLogin(credentials))
    : start(auth, "/session");
}
async function start(
  auth: Authentication,
  path: string,
  body?: string,
  previous?: Session,
): Promise<Lease> {
  const { area, signal, revoked } = auth;
  const reply = await send(area, path, { signal, ...(body ? { body } : {}) }, previous);
  signal.throwIfAborted();
  if (reply.status === 429) throw new RateLimited();
  if (reply.status !== 200) throw new Error("无法确认会话");
  const user = decodeSession(reply.body);
  const view = area === "platform" ? platformView(user.role) : operationsView(user.role);
  if (view === "denied" || Date.parse(user.expiresAt) <= Date.now()) throw new SignInRequired();
  if (
    previous &&
    (previous.organization !== user.organization || previous.principal !== user.principal)
  )
    throw new SignInRequired();
  const { csrf: _token, ...profile } = user;
  const controller = new AbortController();
  function close() {
    controller.abort();
  }
  function revoke() {
    if (controller.signal.aborted) return;
    close();
    revoked();
  }
  function valid() {
    if (Date.parse(user.expiresAt) <= Date.now()) revoke();
    controller.signal.throwIfAborted();
  }
  async function request(path: string, options: Options = {}) {
    valid();
    if (path === "/session" || path.startsWith("/session/"))
      throw new Error("会话路径仅允许身份管理器调用");
    if (view === "readonly" && options.body !== undefined) throw new Error("当前账户只读");
    if (area === "platform") {
      const globalControl =
        path === "/trader/depth" ||
        /^\/trader\/(?:control|positions|halt|resume)(?:\/|$)/.test(path);
      if (path.startsWith("/trader/") && view !== "dealer")
        throw new Error("当前账户没有交易员权限");
      if (!globalControl && !options.account) throw new Error("需明确选择交易账户");
    }
    const signal = options.signal
      ? AbortSignal.any([controller.signal, options.signal])
      : controller.signal;
    try {
      const result = await send(area, path, { ...options, signal }, user);
      signal.throwIfAborted();
      valid();
      return result;
    } catch (error) {
      if (error instanceof SignInRequired) revoke();
      throw error;
    }
  }
  return {
    access: { profile: Object.freeze(profile), request },
    close,
    async verify(signal) {
      valid();
      const reply = await send(area, "/session", { signal }, user);
      signal.throwIfAborted();
      valid();
      // A successful read may slide the server idle deadline forward.
      // Keep the original shorter local deadline and all other fields pinned.
      if (reply.status !== 200) throw new SignInRequired();
      const fresh = decodeSession(reply.body);
      if (
        Date.parse(fresh.expiresAt) < Date.parse(user.expiresAt) ||
        JSON.stringify({ ...fresh, expiresAt: user.expiresAt }) !== JSON.stringify(user)
      )
        throw new SignInRequired();
    },
    renew(signal) {
      valid();
      return start({ area, signal, revoked }, "/session/renew", "{}", user);
    },
    async logout(signal) {
      const result = await send(area, "/session/logout", { signal, body: "{}" }, user);
      if (result.status !== 204) throw new Error("退出尚未确认");
      close();
      return undefined;
    },
  };
}

export type { Area, Options, Reply } from "./http";
