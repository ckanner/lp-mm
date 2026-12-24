import type { MessageKey, ProblemCode } from "@lpmm/contracts/wallet";
import {
  type CallName,
  type Gateway,
  type Input,
  type Output,
  refusalOf,
  type Session,
} from "./api";
import type { Links } from "./links";
import { type Page, replacePage } from "./route";
import type { Outcome, SessionStore } from "./session";

/** Why the last submission of a page did not go through. */
export type Issue = Readonly<
  | { kind: "refused"; code: ProblemCode; until?: number }
  // The server may have accepted it. It is never sent again on its own.
  | { kind: "unknown" }
  | { kind: "offline" }
>;

/** What a page has achieved so far. It ends with the page. */
export type Work = Readonly<{
  view: string;
  issue?: Issue | undefined;
  /** The address of the last letter, and from when another one may be asked for. */
  sent?: Readonly<{ email: string; resendAt: string; again: boolean }>;
  /** The server wants the code of an authenticator as well. */
  otp?: boolean;
  /** Holds the secret of a new authenticator until it is confirmed. */
  enrollment?: Output<"enrollTotp"> | undefined;
}>;
type Progress = Partial<Omit<Work, "view" | "issue">>;

type Place = Page | "missing";
/** News `of` one page. It waits for another page, and then stays `on` that one. */
type Notice = Readonly<{ text: MessageKey; of: Place; on?: Place }>;
export type DeskState = Readonly<{ busy: boolean; work: Work; notice?: Notice | undefined }>;

/** Reports success, and moves on unless the customer has gone elsewhere. */
type Finish = (text: MessageKey, next?: Page) => void;
export type Task = (put: (progress: Progress) => void, finish: Finish) => Promise<Outcome>;

export type Desk = Readonly<{
  now: () => number;
  read: () => DeskState;
  subscribe: (listener: () => void) => () => void;
  /** Leaving a page or changing the customer drops everything typed before. */
  enter: (page: Place, view: string) => void;
  draft: (view: string, field: string) => string;
  type: (view: string, field: string, value: string) => void;
  /** Runs one write of this browser tab at a time. */
  submit: (task: Task) => Promise<void>;
  /** Drops everything typed and achieved on this page. */
  restart: () => void;
  /** Another address was typed. What the server said about the last one is over. */
  forget: () => void;
  call: <N extends CallName>(name: N, input: Input<N>, session?: Session) => Promise<Output<N>>;
  links: Links;
  check: () => Promise<void>;
  /** Asks once whether a session still stands. False: it was asked before. */
  doubt: (csrf: string | undefined) => boolean;
  signOut: () => void;
}>;

export function issueOf(error: unknown): Issue {
  // A lost answer, a broken one and a named unknown outcome are the same.
  const refusal = refusalOf(error);
  if (!refusal) return { kind: "unknown" };
  const { code, retryAt } = refusal;
  return { kind: "refused", code, ...(retryAt ? { until: Date.parse(retryAt) } : {}) };
}

/** The unfinished work of this tab. Typed secrets stay here, in memory only. */
export function createDesk(gateway: Gateway, store: SessionStore, links: Links): Desk {
  let state: DeskState = { busy: false, work: { view: "" } };
  let current: Place = "missing";
  let doubted: string | undefined;
  const drafts = new Map<string, string>();
  const listeners = new Set<() => void>();
  function publish(next: Partial<DeskState>) {
    state = { ...state, ...next };
    for (const listener of listeners) listener();
  }
  function leave(view: string) {
    drafts.clear();
    publish({ work: { view } });
  }
  function check() {
    publish({ work: { ...state.work, issue: undefined } });
    return store.check();
  }
  return {
    now: gateway.now,
    call: gateway.call,
    links,
    check,
    doubt(csrf) {
      if (csrf === doubted) return false;
      doubted = csrf;
      check();
      return true;
    },
    read: () => state,
    subscribe(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    enter(page, view) {
      if (view !== state.work.view) leave(view);
      current = page;
      const { notice } = state;
      if (!notice || page === (notice.on ?? notice.of)) return;
      publish({ notice: notice.on ? undefined : { ...notice, on: page } });
    },
    draft: (view, field) => drafts.get(`${view} ${field}`) ?? "",
    type: (view, field, value) => {
      drafts.set(`${view} ${field}`, value);
    },
    async submit(task) {
      if (state.busy) return;
      const { view } = state.work;
      const of = current;
      const asking = store.read();
      const letter = links.read();
      const put = (progress: Partial<Work>) => {
        // A late answer never lands on another page.
        if (view === state.work.view) publish({ work: { ...state.work, ...progress } });
      };
      const finish: Finish = (text, next) => {
        publish({ notice: { text, of } });
        // A page that was left does not call the customer back.
        if (next && view === state.work.view) replacePage(next);
      };
      if (!navigator.onLine) return put({ issue: { kind: "offline" } });
      publish({ busy: true, notice: undefined });
      put({ issue: undefined });
      try {
        await store.write(() => task(put, finish));
      } catch (error) {
        const issue = issueOf(error);
        const code = issue.kind === "refused" && issue.code;
        const otp = code === "OTP_REQUIRED";
        // Not the customer of this letter, or not signed in any more. Either
        // way the letter is still good.
        if (code === "UNAUTHENTICATED" && asking.kind === "ready" && letter)
          links.refuse(letter.id, asking.session.csrf);
        put({ issue, ...(otp ? { otp } : {}) });
        if (view !== state.work.view)
          publish({ notice: { text: code ? "notice.refused" : "form.unknown", of, on: current } });
      } finally {
        publish({ busy: false });
      }
    },
    restart: () => leave(state.work.view),
    forget() {
      const { view, issue } = state.work;
      // A limit may belong to this network, whatever the address.
      const kept = issue?.kind !== "refused" || issue.code === "RATE_LIMITED";
      publish({ work: { view, issue: kept ? issue : undefined } });
    },
    signOut() {
      leave("");
      store.signOut();
    },
  };
}
