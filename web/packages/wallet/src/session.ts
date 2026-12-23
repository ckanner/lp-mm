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
  | { kind: "checking" }
  | { kind: "guest"; ended: boolean }
  | { kind: "failed"; during: "check" | "signOut"; code: ProblemCode }
  // A stale session stays mounted but hidden until the server confirms it.
  | { kind: "ready"; session: Session; stale: boolean }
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
  let pending: AbortController | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let peers: BroadcastChannel | undefined;
  const listeners = new Set<() => void>();

  function publish(next: SessionState) {
    state = next;
    clearTimeout(timer);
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
    pending?.abort();
    const controller = new AbortController();
    pending = controller;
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
    if (!controller.signal.aborted) publish(next);
  }
  const verify = (current?: Session) =>
    run("check", async (signal) => {
      const session = await gateway.read(signal, current);
      return session
        ? { kind: "ready", session, stale: false }
        : { kind: "guest", ended: current !== undefined };
    });
  function check() {
    const current = state.kind === "ready" ? state.session : undefined;
    publish({ kind: "checking" });
    return verify(current);
  }
  async function signOut() {
    if (state.kind !== "ready") return;
    const { session } = state;
    // Clear this view before the request leaves.
    publish({ kind: "checking" });
    await run("signOut", async (signal) => {
      await gateway.signOut(signal, session);
      peers?.postMessage("changed");
      return { kind: "guest", ended: false };
    });
  }
  function conceal() {
    if (state.kind !== "ready") return;
    const { session } = state;
    publish({ kind: "ready", session, stale: true });
    if (!document.hidden) verify(session);
  }
  function restore(event: PageTransitionEvent) {
    if (event.persisted) conceal();
  }
  function start() {
    peers = openChannel(check);
    document.addEventListener("visibilitychange", conceal);
    window.addEventListener("pageshow", restore);
    check();
  }
  function stop() {
    pending?.abort();
    clearTimeout(timer);
    peers?.close();
    document.removeEventListener("visibilitychange", conceal);
    window.removeEventListener("pageshow", restore);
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
