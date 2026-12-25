import { type Currency, compareAmounts, converts, type ProblemCode } from "@lpmm/contracts/wallet";
import { type Clock, calibrate, clockStart, secondsLeft } from "@lpmm/ui/Clock";
import { type Gateway, type Output, refusalOf, type Session, WalletFailure } from "./api";
import { createIntent, type Entry, keeps, placeOf as place } from "./intent";
import { QuoteLost, Unsent } from "./issue";

export type Quote = Output<"quoteConversion">;
export type Order = Output<"submitConversion">;
/** What the customer wants to give. */
export type Plan = Readonly<{ from: Currency; amount: string }>;
/** A quote, and by the clocks of this device how long it is good for. */
export type Offer = Readonly<{ quote: Quote; clock: Clock; seconds: number }>;
/**
 * "earlier": it is the conversion of a quote before, so the last one was not carried out.
 * "unlike": it is that of the last quote, but not as it was agreed to.
 */
export type Verdict = "earlier" | "unlike";
export type Converting = Readonly<{
  /** The number of a request before. What became of it is looked up first. */
  before?: string | undefined;
  order?: Order | undefined;
  verdict?: Verdict | undefined;
  plan?: Plan | undefined;
  offer?: Offer | undefined;
  /** Why the last quote is gone. Its figures are gone with it. */
  ended?: "late" | "changed" | undefined;
  /**
   * What became of the last confirmation. "unclear": the answer was lost. "stuck": the server
   * has an order under the number, but does not find it.
   */
  doubt?: "unclear" | "stuck" | undefined;
  /** Something may still be on its way under the number. That nothing is found is no proof. */
  open?: boolean;
}>;
/** What went wrong, if anything, and whether nobody looks any more. */
export type News = Readonly<{ error?: unknown; over: boolean }>;

const kind = "conversion";
export const placeOf = (uid: string) => place(kind, uid);
export const other = { USD: "USDT", USDT: "USD" } as const;
// How long the page looks for an order without the customer, in all.
const patience = 120000;
// Between two looks at the terms while a quote is shown.
const pause = 500;

/** After these the quote may be as good as before. */
const harmless: readonly (ProblemCode | undefined)[] = [
  undefined,
  "UNAVAILABLE",
  "RATE_LIMITED",
  "UNAUTHENTICATED",
];
const endings: Partial<Record<ProblemCode, Converting["ended"]>> = {
  QUOTE_EXPIRED: "late",
  QUOTE_INVALIDATED: "changed",
};

/** The terms for giving that currency. Two of them would contradict each other. */
export function termsOf(directions: Output<"readConvertTerms">["directions"], from: string) {
  const rows = directions.filter((row) => row.fromCurrency === from);
  return rows.length === 1 ? rows[0] : undefined;
}
/** Whether the order is what the customer has agreed to. */
function isOf(order: Order, quote: Quote) {
  const paid = quote.fromCurrency as Currency;
  const got = quote.toCurrency as Currency;
  return (
    order.fromCurrency === paid &&
    order.toCurrency === got &&
    compareAmounts(order.fromAmount, quote.fromAmount, paid) === 0 &&
    compareAmounts(order.toAmount, quote.toAmount, got) === 0 &&
    compareAmounts(order.feeAmount, quote.feeAmount, got) === 0 &&
    converts(order)
  );
}
function judge(order: Order, quote: Quote | undefined): Verdict | undefined {
  if (!quote) return undefined;
  if (order.quoteId !== quote.quoteId) return "earlier";
  return isOf(order, quote) ? undefined : "unlike";
}

export type Conversion = Readonly<{
  read: () => Converting;
  subscribe: (listener: () => void) => () => void;
  /** Hears the other tabs for as long as this page lives. */
  listen: () => () => void;
  /** Belongs to one customer. Somebody else, or nobody, starts from nothing. */
  own: (uid: string | undefined) => void;
  /** Drops everything but the number, which stays until its order is found. */
  clear: () => void;
  keeps: () => boolean;
  /** The order of a request before is not there. The customer goes on with its number. */
  resume: () => void;
  /** Another amount or direction. A quote for the one before is of no use, even a late one. */
  edit: () => void;
  /** Looks for the order of a lost confirmation first. Once that is there, no quote is asked. */
  quote: (plan: Plan, session: Session) => Promise<void>;
  /** The time is up. */
  expire: () => void;
  /**
   * Reads the terms for as long as the quote is shown, and drops it when they are others. A
   * failure drops nothing: the server decides on the order.
   */
  watch: (session: Session, offer: Offer, tell: (error: unknown) => void) => () => void;
  /** Sends nothing when the time is up. */
  submit: (session: Session) => Promise<"done" | "late" | Verdict>;
  /**
   * Looks for the order under the number, ever more rarely, and after two minutes only when
   * the customer asks.
   */
  follow: (session: Session, tell: (news: News) => void, asked: boolean) => () => void;
  /** Only an order that was found makes way for another number. */
  next: (order: Order) => void;
}>;

/** Nothing about a quote or an amount is ever on disk, only the number of the intent. */
export function createConversion(gateway: Gateway): Conversion {
  let state: Converting = {};
  let customer: string | undefined;
  // Whatever was under way for somebody else, or was given up, has no say any more.
  let life = {};
  // The quote that is being asked for. An answer to any other one is dropped.
  let asking = {};
  let entry: Entry<Quote> | undefined;
  let budget = { left: patience };
  const listeners = new Set<() => void>();
  const isOpen = () => entry !== undefined && (entry.tried.length > 0 || !entry.mine);
  function publish(next: Converting) {
    state = { ...state, ...next, open: isOpen() };
    for (const listener of listeners) listener();
  }
  const keyOf = () => placeOf(`${customer}`);
  const { kept, claim, alone, queued } = createIntent<Quote>(keyOf, "convert.storage");
  function clear() {
    life = {};
    asking = {};
    budget = { left: patience };
    state = {};
    publish({ before: customer && kept() });
  }
  async function lookup(clientOrderId: string, session: Session) {
    return checked(
      await gateway.call("lookupConversion", { clientOrderId }, session),
      clientOrderId,
    );
  }
  function checked(order: Order, id: string) {
    if (order.clientOrderId !== id) throw new TypeError("unexpected order");
    return order;
  }
  function show(order: Order, verdict: Verdict | undefined) {
    asking = {};
    publish({
      order,
      verdict,
      before: undefined,
      offer: undefined,
      ended: undefined,
      doubt: undefined,
    });
  }
  async function find(session: Session) {
    const turn = life;
    const order = await lookup(`${state.before ?? entry?.id}`, session);
    if (turn === life) show(order, judge(order, entry?.tried.at(-1)));
  }
  /** There is an order, or may be, and no telling which. That is no refusal. */
  const missing = () => new Error("lookup");
  /** A limit in another currency says nothing about this amount. */
  const fitting = (from: string) => (error: unknown) => {
    const refusal = refusalOf(error);
    throw refusal?.limit && refusal.limit.currency !== from
      ? new WalletFailure(refusal.code, refusal.retryAt, refusal.fields)
      : error;
  };
  /** Not before the server allows it. */
  const waitOf = (error: unknown, least: number) =>
    Math.max(Date.parse(refusalOf(error)?.retryAt ?? "") - gateway.now() || 0, least);
  async function ask(plan: Plan, session: Session) {
    const turn = {};
    asking = turn;
    publish({ plan, offer: undefined });
    const { from, amount } = plan;
    if (isOpen()) {
      const found = await find(session).then(
        () => true,
        (error) => {
          if (refusalOf(error)?.code !== "NOT_FOUND") throw error;
          return false;
        },
      );
      if (found || turn !== asking) return;
    }
    const started = clockStart();
    const request = { fromCurrency: from, toCurrency: other[from], fromAmount: amount };
    const quote = await gateway.call("quoteConversion", request, session).catch(fitting(from));
    if (turn !== asking) return;
    // The customer agrees to what is shown. It has to be about what was asked, and to add up.
    if (
      quote.fromCurrency !== from ||
      compareAmounts(quote.fromAmount, amount, from) !== 0 ||
      !converts(quote)
    )
      throw new TypeError("unexpected quote");
    const clock = calibrate(started, quote);
    const seconds = secondsLeft(clock);
    publish({
      doubt: undefined,
      ...(seconds > 0
        ? { offer: { quote, clock, seconds }, ended: undefined }
        : { offer: undefined, ended: "late" }),
    });
  }
  return {
    read: () => state,
    subscribe(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    listen() {
      const hear = ({ key }: StorageEvent) => {
        // What this tab has sent itself, or shows already, it does not look up anew.
        if (!queued() && key === keyOf() && !entry && !state.order) publish({ before: kept() });
      };
      window.addEventListener("storage", hear);
      return () => window.removeEventListener("storage", hear);
    },
    own(uid) {
      if (uid === customer) return;
      customer = uid;
      entry = undefined;
      clear();
    },
    clear,
    keeps: () => keeps(kind),
    resume() {
      const id = kept();
      if (id && id !== entry?.id) entry = { id, mine: false, tried: [] };
      publish({ before: undefined });
    },
    edit() {
      asking = {};
      publish({ offer: undefined, ended: undefined, doubt: undefined });
    },
    quote: (plan, session) =>
      ask(plan, session).catch((error) => {
        throw refusalOf(error) ? error : new QuoteLost((error as Error).message, { cause: error });
      }),
    expire: () => publish({ offer: undefined, ended: "late" }),
    watch(session, offer, tell) {
      let live = true;
      let timer = setTimeout(look, pause);
      const { fromCurrency, termsRevision } = offer.quote;
      async function look() {
        let wait = pause;
        try {
          const { directions } = await gateway.call("readConvertTerms", {}, session);
          if (!live) return;
          const row = termsOf(directions, fromCurrency);
          if (!row?.open || row.termsRevision !== termsRevision)
            return publish({ offer: undefined, ended: "changed" });
        } catch (error) {
          if (!live) return;
          tell(error);
          wait = waitOf(error, pause);
        }
        timer = setTimeout(look, wait);
      }
      return () => {
        live = false;
        clearTimeout(timer);
      };
    },
    async submit(session) {
      const turn = life;
      const { quote, clock } = state.offer as Offer;
      budget = { left: patience };
      return alone(async () => {
        // The customer has left while another tab was sending. Nothing went out here.
        if (turn !== life) throw new Unsent("form.queued");
        const held = kept();
        if (entry && held && held !== entry.id) {
          // Another tab has found the order of this number, and has gone on to the next. This
          // quote was never sent under it.
          const order = await lookup(entry.id, session).catch((error) => {
            throw refusalOf(error)?.code === "NOT_FOUND" ? missing() : error;
          });
          if (turn === life) show(order, "earlier");
          return "earlier";
        }
        // Not what was on the screen: the time that is left now.
        if (secondsLeft(clock) === 0) {
          publish({ offer: undefined, ended: "late" });
          return "late";
        }
        const sending = claim(entry);
        entry = sending;
        const { id, tried } = sending;
        let order: Order | undefined;
        try {
          const request = { clientOrderId: id, quoteId: quote.quoteId };
          order = checked(
            await gateway
              .call("submitConversion", request, session)
              .catch(fitting(quote.fromCurrency)),
            id,
          );
        } catch (error) {
          const code = refusalOf(error)?.code;
          const conflict = code === "CONFLICT";
          if (!code) tried.push(quote);
          // A refusal is only about this request. One before it, whose answer was lost or is not
          // known any more, may have its order all the same. A limit says nothing at all.
          let vague = conflict || isOpen();
          if (vague || code === "RATE_LIMITED")
            order = await lookup(id, session).catch((failure) => {
              if (refusalOf(failure)?.code !== "NOT_FOUND") vague = true;
              return undefined;
            });
          if (vague && !order && tried.at(-1) !== quote) tried.push(quote);
          // Nobody is there to see the order. All that can be said is that it is not over.
          if (turn !== life) throw vague ? missing() : error;
          if (!order) {
            publish({
              doubt: conflict ? "stuck" : vague ? "unclear" : undefined,
              ...(harmless.includes(code)
                ? {}
                : { offer: undefined, ended: code && endings[code] }),
            });
            throw conflict ? missing() : error;
          }
        }
        const verdict = judge(order, quote);
        if (turn === life) show(order, verdict);
        return verdict ?? "done";
      });
    },
    follow(session, tell, asked) {
      let live = true;
      let timer: ReturnType<typeof setTimeout> | undefined;
      let delay = 1000;
      if (asked) budget = { left: patience };
      const mine = budget;
      const end = performance.now() + mine.left;
      async function look() {
        try {
          await find(session);
        } catch (error) {
          if (live) later(error);
        }
      }
      function later(error?: unknown) {
        const wait = waitOf(error, delay);
        const over = performance.now() + wait > end;
        tell({ error, over });
        if (over) return;
        timer = setTimeout(look, wait);
        delay = Math.min(delay * 2, 8000);
      }
      if (asked || state.before) look();
      else later();
      return () => {
        live = false;
        clearTimeout(timer);
        mine.left = end - performance.now();
      };
    },
    next({ clientOrderId }) {
      if (kept() === clientOrderId) localStorage.removeItem(keyOf());
      entry = undefined;
      publish({ order: undefined, verdict: undefined, before: kept() });
    },
  };
}
