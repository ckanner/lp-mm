import type { ProblemCode } from "@lpmm/contracts/wallet";
import { type Gateway, refusalOf, type Session, WalletFailure } from "./api";

export { type Gateway, type Session, WalletFailure } from "./api";

export type SessionState = Readonly<
  // A covered page keeps only its language. Nothing personal is rendered. A guest
  // has nothing to cover, and goes on typing, also after a check that failed.
  | { kind: "checking"; locale?: string; guest?: true }
  | { kind: "guest"; ended: boolean }
  | { kind: "failed"; during: "check" | "signOut"; code: ProblemCode; guest?: true }
  | { kind: "ready"; session: Session }
>;
/** Nobody was signed in when it was last known. The page of a guest stays. */
export const isGuest = (state: SessionState) =>
  state.kind === "guest" || (state.kind !== "ready" && state.guest === true);
const stay = (state: SessionState) => (isGuest(state) ? ({ guest: true } as const) : {});

/**
 * What an accepted write did to the shared cookie: a new session, none any
 * more, a change that only the server can describe, or nothing at all.
 */
export type Outcome = Session | null | "changed" | "same";

export type SessionStore = Readonly<{
  read: () => SessionState;
  subscribe: (listener: () => void) => () => void;
  check: () => Promise<void>;
  signOut: () => Promise<void>;
  /** Runs one write. No check overtakes it, so no older session comes back. */
  write: (task: () => Promise<Outcome>) => Promise<void>;
}>;

/** Reaches the other tabs of this browser. */
export function openChannel(name: string, heard: (event: MessageEvent) => void) {
  try {
    const channel = new BroadcastChannel(`lpmm:${name}:wallet`);
    channel.onmessage = heard;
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
  // Another tab replaced the cookie. The held session no longer fits it.
  let replaced = false;
  let writing: Promise<void> | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let peers: BroadcastChannel | undefined;
  const listeners = new Set<() => void>();

  function publish(next: SessionState) {
    state = next;
    clearTimeout(timer);
    if (next.kind !== "checking") {
      held = undefined;
      replaced = false;
    }
    if (next.kind === "ready") expire(next.session);
    for (const listener of listeners) listener();
  }
  function expire(session: Session) {
    const remaining = Date.parse(session.expiresAt) - gateway.now();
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
        ...stay(state),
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
    publish({ kind: "checking", ...(held ? { locale: held.locale } : {}), ...stay(state) });
  }
  async function check() {
    // A sign-out reports its own outcome. Never cut it short.
    if (pending?.during === "signOut") return;
    cover();
    cancel();
    if (document.hidden) return;
    // A write in flight may replace the session. It asks when it is done.
    if (writing) return;
    const current = held;
    const bound = replaced ? undefined : current;
    await run("check", async (signal) => {
      const session = await gateway.read(signal, bound);
      return session ? { kind: "ready", session } : { kind: "guest", ended: current !== undefined };
    });
  }
  async function signOut() {
    if (state.kind !== "ready") return;
    // Clear this view before the request leaves.
    cover();
    await run("signOut", async (signal) => {
      if (writing) await writing;
      try {
        if (held) await gateway.signOut(signal, held);
      } finally {
        // An open outcome counts as well. Every tab asks the server itself.
        peers?.postMessage("changed");
      }
      return { kind: "guest", ended: false };
    });
  }
  function settle(outcome: Outcome) {
    if (outcome !== "same") peers?.postMessage("changed");
    if (typeof outcome === "string" || replaced) {
      if (outcome !== "same" || state.kind === "checking") check();
    } else if (outcome && (pending || document.hidden)) {
      // The page is leaving or in the background. Keep the new session for
      // what follows, but do not show it.
      state = { kind: "ready", session: outcome };
      cover();
    } else if (pending) held = undefined;
    else publish(outcome ? { kind: "ready", session: outcome } : { kind: "guest", ended: false });
  }
  async function perform(task: () => Promise<Outcome>) {
    let outcome: Outcome = "same";
    let doubt = false;
    try {
      outcome = await task();
    } catch (error) {
      const refusal = refusalOf(error);
      doubt = refusal?.code === "UNAUTHENTICATED";
      // The write may have ended or replaced the session of every tab.
      if (!refusal) peers?.postMessage("changed");
      throw error;
    } finally {
      writing = undefined;
      settle(outcome);
      if (doubt) check();
    }
  }
  function write(task: () => Promise<Outcome>) {
    // Only a guest can send something meanwhile. An answer from before it would be
    // out of date. It asks again when it is done.
    if (pending?.during === "check") cancel();
    const done = perform(task);
    // The caller handles a failure. Whoever waits only needs the end.
    writing = done.catch(() => {});
    return done;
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
    peers = openChannel("session", () => {
      replaced = true;
      check();
    });
    document.addEventListener("visibilitychange", look);
    window.addEventListener("pageshow", restore);
    check();
  }
  function stop() {
    cancel();
    clearTimeout(timer);
    peers?.close();
    peers = undefined;
    document.removeEventListener("visibilitychange", look);
    window.removeEventListener("pageshow", restore);
    held = undefined;
    replaced = false;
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
    write,
  };
}
