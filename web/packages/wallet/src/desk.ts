import type { MessageKey } from "@lpmm/contracts/wallet";
import type { CallName, Gateway, Input, Output, Session } from "./api";
import { type Application, createApplication } from "./application";
import { type Conversion, createConversion } from "./conversion";
import { type Issue, issueOf, QuoteLost } from "./issue";
import type { Links } from "./links";
import { createRecipient, type Recipient } from "./recipient";
import { type Page, replacePage } from "./route";
import type { Outcome, SessionStore } from "./session";
import { createWithdrawal, type Withdrawal } from "./withdrawal";

/** What a page has achieved so far. It ends with the page. */
export type Work = Readonly<{
  view: string;
  issue?: Issue | undefined;
  /** The address of the last letter, and from when another one may be asked for. */
  sent?: Readonly<{ email: string; resendAt: string; again: boolean }>;
  /** The server wants the code of an authenticator as well. */
  otp?: boolean;
  /** From when the way around a limit may be tried again. */
  rest?: number;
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
  /**
   * Leaving a page or changing the customer drops everything typed before. When
   * a write of this tab only renewed the session, open fields stay.
   */
  enter: (page: Place, view: string, csrf?: string) => void;
  draft: (view: string, field: string) => string;
  /** Everything counts as a secret unless it is `open`. */
  type: (view: string, field: string, value: string, open?: boolean) => void;
  /** Runs one write of this browser tab at a time. A detour does not heed a limit. */
  submit: (task: Task, detour?: boolean) => Promise<void>;
  /** Drops everything typed and achieved on this page. */
  restart: () => void;
  /** Another address was typed. What the server said about the last one is over. */
  forget: () => void;
  call: <N extends CallName>(name: N, input: Input<N>, session?: Session) => Promise<Output<N>>;
  history: Gateway["history"];
  links: Links;
  application: Application;
  recipient: Recipient;
  withdrawal: Withdrawal;
  conversion: Conversion;
  check: () => Promise<void>;
  /** Asks once whether a session still stands. False: it was asked before. */
  doubt: (csrf: string | undefined) => boolean;
  signOut: () => void;
}>;

/** Whether it still counts for another address. A limit may belong to this network. */
const outlives = (issue: Issue | undefined) =>
  issue?.kind !== "refused" || issue.code === "RATE_LIMITED";

/** The unfinished work of this tab. Typed secrets stay here, in memory only. */
export function createDesk(gateway: Gateway, store: SessionStore, links: Links): Desk {
  let state: DeskState = { busy: false, work: { view: "" } };
  let current: Place = "missing";
  let doubted: string | undefined;
  // The session that the last write of this tab brought for the same customer.
  let renewed: string | undefined;
  // Counts the addresses that were typed over.
  let edits = 0;
  // Of the current view only.
  const drafts = new Map<string, Readonly<{ value: string; open: boolean }>>();
  const listeners = new Set<() => void>();
  function publish(next: Partial<DeskState>) {
    state = { ...state, ...next };
    for (const listener of listeners) listener();
  }
  function leave(view: string, stay = false) {
    renewed = undefined;
    for (const [field, { open }] of drafts) if (!stay || !open) drafts.delete(field);
    publish({ work: { view } });
  }
  function check() {
    publish({ work: { ...state.work, issue: undefined } });
    return store.check();
  }
  const application = createApplication(gateway, check);
  const recipient = createRecipient(gateway, () =>
    publish({ notice: { text: "notice.handedOver", of: "recipients", on: "recipients" } }),
  );
  const withdrawal = createWithdrawal(gateway);
  const conversion = createConversion(gateway);
  return {
    now: gateway.now,
    call: gateway.call,
    history: gateway.history,
    links,
    application,
    recipient,
    withdrawal,
    conversion,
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
    enter(page, view, csrf) {
      if (view !== state.work.view)
        leave(view, page === current && renewed !== undefined && csrf === renewed);
      const left = current;
      current = page;
      if (page !== left) {
        recipient.clear();
        withdrawal.clear();
        conversion.clear();
      }
      const { notice } = state;
      if (!notice && left === "onboarding" && page !== left && application.unsaved())
        publish({ notice: { text: "notice.kycUnsaved", of: left, on: page } });
      if (!notice || page === (notice.on ?? notice.of)) return;
      publish({ notice: notice.on ? undefined : { ...notice, on: page } });
    },
    draft: (view, field) => (view === state.work.view && drafts.get(field)?.value) || "",
    type(view, field, value, open = false) {
      if (view === state.work.view) drafts.set(field, { value, open });
    },
    async submit(task, detour = false) {
      if (state.busy) return;
      const { view, issue: before } = state.work;
      const of = current;
      const asking = store.read();
      const letter = links.read();
      const edited = edits;
      const put = (progress: Partial<Work>) => {
        // A late answer never lands on another page.
        if (view === state.work.view) publish({ work: { ...state.work, ...progress } });
      };
      const finish: Finish = (text, next) => {
        // The page may go on with something else, such as the list it came from.
        const stay = next === of && view === state.work.view;
        publish({ notice: { text, of, ...(stay ? { on: of } : {}) } });
        // A page that was left does not call the customer back.
        if (next && !stay && view === state.work.view) replacePage(next);
      };
      if (!navigator.onLine) {
        // Being offline does not end a wait.
        const waiting = before?.kind === "refused" && (before.until ?? 0) > gateway.now();
        return put({ issue: waiting ? { ...before, offline: true } : { kind: "offline" } });
      }
      publish({ busy: true, notice: undefined });
      put({ issue: undefined });
      try {
        await store.write(async () => {
          const outcome = await task(put, finish);
          if (outcome && typeof outcome === "object" && asking.kind === "ready")
            renewed = outcome.uid === asking.session.uid ? outcome.csrf : undefined;
          return outcome;
        });
      } catch (error) {
        const issue = issueOf(error);
        const code = issue.kind === "refused" && issue.code;
        const otp = code === "OTP_REQUIRED";
        const again = detour && code === "RATE_LIMITED";
        // Not the customer of this letter, or not signed in any more. Either
        // way the letter is still good.
        if (code === "UNAUTHENTICATED" && asking.kind === "ready" && letter)
          links.refuse(letter.id, asking.session.csrf);
        // It is about an address that has been typed over since.
        if (edited === edits || outlives(issue))
          put({
            issue,
            ...(otp ? { otp } : {}),
            ...(again ? { rest: gateway.now() + 30000 } : {}),
          });
        // Nothing depends on a quote that nobody waits for any more.
        if (view !== state.work.view && !(error instanceof QuoteLost)) {
          // The same page again, for another letter: there is nowhere to go back to.
          const refused = of === current ? "notice.notDone" : "notice.refused";
          const unknown = of === "convert" ? "notice.conversionUnknown" : "form.unknown";
          publish({
            notice: { text: issue.kind === "unknown" ? unknown : refused, of, on: current },
          });
        }
      } finally {
        publish({ busy: false });
      }
    },
    restart: () => leave(state.work.view),
    forget() {
      const { view, issue } = state.work;
      edits += 1;
      publish({ work: { view, issue: outlives(issue) ? issue : undefined } });
    },
    signOut() {
      leave("");
      application.clear();
      recipient.clear();
      withdrawal.clear();
      conversion.clear();
      store.signOut();
    },
  };
}
