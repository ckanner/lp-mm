import type { ProblemCode, WalletSession, Wire } from "@lpmm/contracts/wallet";

export type Session = Wire<WalletSession>;

/** A refusal the server named. Its text comes from the shared copy. */
export class WalletFailure extends Error {
  readonly code: ProblemCode;
  constructor(code: ProblemCode) {
    super(code);
    this.code = code;
  }
}

export type Gateway = Readonly<{
  /** Resolves to null when nobody is signed in. */
  read: (signal: AbortSignal, current?: Session) => Promise<Session | null>;
  /** Sent once. A failure leaves the outcome unknown and is never repeated. */
  signOut: (signal: AbortSignal, current: Session) => Promise<void>;
}>;

export type SessionState = Readonly<
  // A covered page keeps only its language. Nothing personal is rendered.
  | { kind: "checking"; locale?: string }
  | { kind: "guest"; ended: boolean }
  | { kind: "failed"; during: "check" | "signOut"; code: ProblemCode }
  | { kind: "ready"; session: Session }
>;

export type SessionStore = Readonly<{
  read: () => SessionState;
  subscribe: (listener: () => void) => () => void;
  check: () => Promise<void>;
  signOut: () => Promise<void>;
}>;

function openChannel(changed: () => void) {
  try {
    const channel = new BroadcastChannel("lpmm:session:wallet");
    channel.onmessage = changed;
    return channel;
  } catch {
    // A browser policy may forbid it. Foreground checks still apply.
    return undefined;
  }
}

/** One session shared by every tab of this browser. */
export function createSession(gateway: Gateway): SessionStore {
  let state: SessionState = { kind: "checking" };
  let pending: Readonly<{ during: "check" | "signOut"; abort: () => void }> | undefined;
  // The last confirmed session of a covered page, for the check that follows.
  let held: Session | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let peers: BroadcastChannel | undefined;
  const listeners = new Set<() => void>();

  function publish(next: SessionState) {
    state = next;
    clearTimeout(timer);
    if (next.kind !== "checking") held = undefined;
    if (next.kind === "ready") expire(next.session);
    for (const listener of listeners) listener();
  }
  function expire(session: Session) {
    const remaining = Date.parse(session.expiresAt) - Date.now();
    if (remaining <= 0) publish({ kind: "guest", ended: true });
    else timer = setTimeout(() => expire(session), Math.min(remaining, 60000));
  }
  async function run(
    during: "check" | "signOut",
    task: (signal: AbortSignal) => Promise<SessionState>,
  ) {
    cancel();
    const controller = new AbortController();
    pending = { during, abort: () => controller.abort() };
    let next: SessionState;
    try {
      next = await task(controller.signal);
    } catch (error) {
      next = {
        kind: "failed",
        during,
        code: error instanceof WalletFailure ? error.code : "UNAVAILABLE",
      };
    }
    if (controller.signal.aborted) return;
    pending = undefined;
    // Nobody looks at this page. Drop the answer and ask again on return.
    if (during === "check" && document.hidden) return;
    publish(next);
  }
  function cancel() {
    pending?.abort();
    pending = undefined;
  }
  function cover() {
    if (state.kind === "ready") held = state.session;
    publish({ kind: "checking", ...(held ? { locale: held.locale } : {}) });
  }
  async function check() {
    // A sign-out reports its own outcome. Never cut it short.
    if (pending?.during === "signOut") return;
    cover();
    cancel();
    if (document.hidden) return;
    const current = held;
    await run("check", async (signal) => {
      const session = await gateway.read(signal, current);
      return session ? { kind: "ready", session } : { kind: "guest", ended: current !== undefined };
    });
  }
  async function signOut() {
    if (state.kind !== "ready") return;
    const { session } = state;
    // Clear this view before the request leaves.
    cover();
    await run("signOut", async (signal) => {
      await gateway.signOut(signal, session);
      peers?.postMessage("changed");
      return { kind: "guest", ended: false };
    });
  }
  // In the background: cover the page and stop asking. In the foreground:
  // ask again before showing anything.
  function look() {
    if (state.kind === "ready" || (state.kind === "checking" && (document.hidden || !pending)))
      check();
  }
  function restore(event: PageTransitionEvent) {
    if (event.persisted) look();
  }
  function start() {
    peers = openChannel(check);
    document.addEventListener("visibilitychange", look);
    window.addEventListener("pageshow", restore);
    check();
  }
  function stop() {
    cancel();
    clearTimeout(timer);
    peers?.close();
    document.removeEventListener("visibilitychange", look);
    window.removeEventListener("pageshow", restore);
    held = undefined;
    state = { kind: "checking" };
  }
  return {
    read: () => state,
    subscribe(listener) {
      listeners.add(listener);
      if (listeners.size === 1) start();
      return () => {
        listeners.delete(listener);
        if (listeners.size === 0) stop();
      };
    },
    check,
    signOut,
  };
}
