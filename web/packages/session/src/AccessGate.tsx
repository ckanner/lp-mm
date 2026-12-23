import { type Credentials, loginIssue } from "@lpmm/contracts/session";
import {
  type FormEvent,
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { type Area, RateLimited, SignInRequired } from "./http";
import { type Access, authenticate, type Lease } from "./identity";
import "./access.css";

const titles = { platform: "交易平台", ops: "内网运营" };
const roles = {
  customer: "客户交易",
  "platform-reader": "客户只读",
  dealer: "交易员",
  operator: "运营操作",
  "ops-reader": "内部只读",
};
type GateState =
  | { kind: "busy"; message: string }
  | { kind: "login" | "unavailable"; message: string }
  | { kind: "ready"; lease: Lease };
const progress = {
  check: "正在核验会话",
  login: "正在验证登录信息",
  renew: "正在续期",
  logout: "正在确认退出",
};
type Task = (signal: AbortSignal) => Promise<Lease | undefined>;
type Action = keyof typeof progress;
function failed(action: Action, error: unknown): GateState {
  if (error instanceof SignInRequired) {
    if (action === "login")
      return { kind: "login", message: "账号、密码或动态口令不正确，请重新输入。" };
    return { kind: "login", message: action === "check" ? "" : "当前会话已结束，请重新登录。" };
  }
  if (error instanceof RateLimited)
    return {
      kind: action === "login" ? "login" : "unavailable",
      message: "请求过于频繁，请稍后再试。",
    };
  return {
    kind: "unavailable",
    message:
      action === "logout"
        ? "退出结果尚未确认。请核对原会话状态。"
        : "无法确认当前会话，请检查连接后重试。",
  };
}
type Props = { area: Area; children?: (access: Access) => ReactNode };
function changes(area: Area, invalidate: () => void) {
  try {
    const channel = new BroadcastChannel(`lpmm:session:${area}`);
    channel.onmessage = invalidate;
    return channel;
  } catch {
    // Browser policy may forbid cross-tab messages. The bound HTTP reads
    // and foreground revalidation still apply independently.
    return undefined;
  }
}
export function AccessGate({ area, children }: Props) {
  const managed = document.querySelector('meta[name="lpmm-test-access"]') !== null;
  const [state, show] = useState<GateState>({ kind: "busy", message: progress.check });
  const active = useRef<Lease | null>(null);
  const peers = useRef<BroadcastChannel | undefined>(undefined);
  const [paused, conceal] = useState(false);
  const pending = useRef<AbortController | null>(null);
  const clear = useCallback(() => {
    pending.current?.abort();
    pending.current = null;
    active.current?.close();
    active.current = null;
  }, []);
  const revoked = useCallback(() => {
    clear();
    show({ kind: "login", message: "会话或授权已失效，请重新登录。" });
  }, [clear]);
  const run = useCallback(async (action: Action, task: Task) => {
    if (pending.current) return;
    const controller = new AbortController();
    pending.current = controller;
    show({ kind: "busy", message: progress[action] });
    try {
      const attempt = task(controller.signal);
      active.current?.close();
      active.current = null;
      const lease = await attempt;
      if (controller.signal.aborted) return;
      if (action !== "check") peers.current?.postMessage("changed");
      conceal(false);
      if (lease) {
        active.current = lease;
        show({ kind: "ready", lease });
      } else show({ kind: "login", message: "已安全退出。" });
    } catch (error) {
      if (!controller.signal.aborted) show(failed(action, error));
    } finally {
      if (pending.current === controller) pending.current = null;
    }
  }, []);
  const check = useCallback(
    () => run("check", (signal) => authenticate({ area, signal, revoked })),
    [area, revoked, run],
  );
  useEffect(() => {
    peers.current = changes(area, revoked);
    const onRestore = (event: PageTransitionEvent) => {
      if (event.persisted && !active.current) {
        clear();
        check();
      }
    };
    window.addEventListener("pageshow", onRestore);
    check();
    return () => {
      peers.current?.close();
      peers.current = undefined;
      window.removeEventListener("pageshow", onRestore);
      clear();
    };
  }, [area, check, clear, revoked]);
  useLayoutEffect(() => {
    if (state.kind !== "ready") return;
    const lease = state.lease;
    const expiry = Date.parse(lease.access.profile.expiresAt);
    let validation: AbortController | undefined;
    let timer: number;
    function verify() {
      window.clearTimeout(timer);
      const remaining = expiry - Date.now();
      if (remaining <= 0) revoked();
      else timer = window.setTimeout(verify, Math.min(60000, remaining));
    }
    function foreground() {
      validation?.abort();
      conceal(true);
      if (document.hidden) return;
      const request = new AbortController();
      validation = request;
      lease.verify(request.signal).then(
        () => {
          if (!request.signal.aborted) conceal(false);
        },
        () => {
          if (!request.signal.aborted) revoked();
        },
      );
    }
    function restore(event: PageTransitionEvent) {
      if (event.persisted) foreground();
    }
    verify();
    document.addEventListener("visibilitychange", foreground);
    window.addEventListener("pageshow", restore);
    return () => {
      validation?.abort();
      window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", foreground);
      window.removeEventListener("pageshow", restore);
    };
  }, [state, revoked]);
  if (state.kind === "ready") {
    const { lease } = state;
    const { profile } = lease.access;
    return (
      <>
        {paused && <p role="status">{progress.check}</p>}
        <div hidden={paused}>
          <header className="masthead">
            <div className="access-header">
              <span className="brand">
                <i aria-hidden="true" />
                LP-MM
              </span>
              <span>{titles[area]}</span>
              <span>
                {profile.principal}　·　{roles[profile.role]}
              </span>
              {managed &&
                area === "ops" &&
                profile.principal === "finance" &&
                profile.grants.includes("USER_ADMIN") && (
                  <a className="access-link" href="/access/users">
                    测试用户管理
                  </a>
                )}
              <button type="button" onClick={() => run("renew", lease.renew)}>
                续期
              </button>
              <button type="button" onClick={() => run("logout", lease.logout)}>
                退出
              </button>
            </div>
          </header>
          {children ? (
            children(lease.access)
          ) : (
            <main className="account-home">
              <p>
                {profile.organization}　·　授权版本 {profile.authorizationVersion}
              </p>
              <h1>授权账户</h1>
              <ul>
                {profile.accounts.map((row) => (
                  <li key={row.id}>
                    <strong>{row.name}</strong>
                    <span>
                      {row.id}　·　{row.internal ? "内部账户" : "机构账户"}
                    </span>
                  </li>
                ))}
              </ul>
            </main>
          )}
        </div>
      </>
    );
  }
  return (
    <main className="access-shell">
      <section aria-label="身份验证" className="access-panel">
        <div className="access-brand">
          <span className="brand">
            <i aria-hidden="true" />
            LP-MM
          </span>
          <span>{titles[area]}</span>
        </div>
        <div className="access-body">
          <h1>
            {state.kind === "login" ? "登录" : state.kind === "busy" ? "身份验证" : "连接待确认"}
          </h1>
          {state.message && <p role="status">{state.message}</p>}
          {state.kind === "login" && managed && <a href="/access">重新登录</a>}
          {state.kind === "login" && !managed && (
            <Login
              submit={(credentials) =>
                run("login", (signal) => authenticate({ area, signal, revoked }, credentials))
              }
            />
          )}
          {state.kind === "unavailable" && (
            <button type="button" onClick={check}>
              检查当前会话
            </button>
          )}
        </div>
      </section>
    </main>
  );
}
function Login({ submit }: { submit: (credentials: Credentials) => void }) {
  const [invalid, report] = useState("");
  function login(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const fields = new FormData(form);
    const username = String(fields.get("username")).trim(),
      password = String(fields.get("password")),
      otp = String(fields.get("otp"));
    const issue = loginIssue({ username, password, otp });
    if (issue) {
      report(issue);
      return;
    }
    form.reset();
    submit({ username, password, otp });
  }
  return (
    <form onSubmit={login} noValidate>
      <label>
        账号
        <input type="text" name="username" autoComplete="username" maxLength={128} required />
      </label>
      <label>
        密码
        <input
          type="password"
          name="password"
          autoComplete="current-password"
          maxLength={1024}
          required
        />
      </label>
      <label>
        六位动态口令
        <input
          type="text"
          name="otp"
          inputMode="numeric"
          autoComplete="one-time-code"
          maxLength={6}
          required
        />
      </label>
      {invalid && <p role="alert">{invalid}</p>}
      <button type="submit">登录</button>
    </form>
  );
}
