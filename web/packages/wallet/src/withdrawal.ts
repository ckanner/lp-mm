import {
  type Currency,
  compareAmounts,
  keccak,
  type Rail,
  walletValues,
} from "@lpmm/contracts/wallet";
import {
  type Gateway,
  type Input,
  type Output,
  refusalOf,
  type Session,
  WalletFailure,
} from "./api";
import { endsWith, numberOf, type Wanted } from "./recipient";

export type Order = Output<"submitWithdrawal">;
export type Terms = Output<"previewWithdrawal">;
export type Saved = Output<"readBeneficiaries">["items"][number];
/** A withdrawal as the customer has filled it in. */
export type Plan = Readonly<{
  rail: Rail;
  amount: string;
  /** Who pays the banks on the way. Empty unless the rail asks for it. */
  bearer: string;
  email: string;
  to: Readonly<{ saved: Saved } | { wanted: Wanted; keep: boolean }>;
}>;
/** Filled in, with the terms that the server gave for it. */
export type Offer = Readonly<{ plan: Plan; terms: Terms }>;
/**
 * "found": the answer was lost or a refusal, and the order is certainly this one.
 * "earlier": it may be that of a request before, so what is on this page may not have been
 * accepted. "unlike": the server has accepted this one, but not as it was agreed to.
 */
export type Sent = "sent" | "found" | "earlier" | "unlike";
export type Withdrawing = Readonly<{
  /** The number of a request before. What became of it is looked up first. */
  before?: string | undefined;
  order?: Order | undefined;
  /** Where the money goes: a saved payout method, or one to be filled in. */
  to?: Saved | "new" | undefined;
  offer?: Offer | undefined;
  /**
   * "unclear": an answer was lost, and that request may still be on its way. "stuck": the
   * server has an order under the number, but does not find it.
   */
  doubt?: "unclear" | "stuck" | undefined;
  /** The order is not what the customer agreed to. Nothing else is sent from here. */
  unlike?: boolean | undefined;
}>;

export const currencyOf = (rail: string): Currency => walletValues.rails[rail as Rail];
const same = (left: string, right: string, rail: Rail) =>
  compareAmounts(left, right, currencyOf(rail)) === 0;

/** Where the number of a customer is kept. Who that is cannot be read there. */
export function placeOf(uid: string): string {
  const digest = keccak(uid).slice(0, 2);
  return `lpmm:withdrawal:wallet:${digest.map((part) => part.toString(16).padStart(16, "0")).join("")}`;
}

/** Everything but the number, the secrets and the token, like the digest of the server. */
function contentOf({ plan: { amount, bearer, email, to }, terms: { feeRevision } }: Offer) {
  const saving = "wanted" in to && to.keep;
  const { label, ...target } =
    "wanted" in to ? to.wanted.request : { label: "", beneficiaryId: to.saved.beneficiaryId };
  return {
    amount,
    feeRevision,
    ...target,
    saveBeneficiary: saving,
    contactEmail: email,
    ...(saving ? { label } : {}),
    ...(bearer ? { chargeBearer: bearer } : {}),
  };
}

/** Whether this is the order of that request, as far as an order can show. */
function isOf(order: Order, { plan: { rail, to }, terms }: Offer) {
  return (
    order.rail === rail &&
    same(order.requestedAmount, terms.requestedAmount, rail) &&
    same(order.feeAmount, terms.feeAmount, rail) &&
    order.chargeBearer === terms.chargeBearer &&
    endsWith("wanted" in to ? numberOf(to.wanted) : to.saved.displayTarget, order.displayTarget)
  );
}

export type Withdrawal = Readonly<{
  read: () => Withdrawing;
  subscribe: (listener: () => void) => () => void;
  /** Hears the other tabs for as long as this page lives. */
  listen: () => () => void;
  /** Belongs to one customer. Somebody else, or nobody, starts from nothing. */
  own: (uid: string | undefined) => void;
  /** Drops what was filled in. The number stays until its order is found. */
  clear: () => void;
  /** Whether this browser remembers a number. Without that, nothing may be sent. */
  keeps: () => boolean;
  /** The order of a request before is not there. The customer goes on with its number. */
  resume: () => void;
  choose: (to: Saved | "new" | undefined) => void;
  /** Back to the fields. */
  edit: () => void;
  preview: (plan: Plan, session: Session) => Promise<void>;
  submit: (
    secrets: Readonly<{ fundPassword: string; otp: string; mailToken?: string | undefined }>,
    session: Session,
  ) => Promise<Sent>;
  /** Looks again for the order under the number. */
  find: (session: Session) => Promise<void>;
  /** Only an order that was found, in whatever state, makes way for another number. */
  next: (order: Order) => void;
  /**
   * Reads the order again for as long as it is under way or not there yet, ever more rarely.
   * An order that is not there yet, or that the customer has asked for, is read at once.
   * Without the customer it ends after ten minutes in all, so that it does not keep a
   * session alive that nobody uses. A page in the background is covered, and follows nothing.
   */
  follow: (session: Session, tell: (news: News) => void, asked: boolean) => () => void;
}>;
/** What went wrong, if anything, and whether the order is open but not read again. */
export type News = Readonly<{ error?: unknown; over: boolean }>;
const patience = 600000;

/**
 * One intent has one number. It is on disk before the request leaves, and nothing else
 * is: no amount, no target, no secret. So a reload, another tab or the next sign-in of
 * the same customer finds the order again, and a second one cannot come about.
 */
export function createWithdrawal(gateway: Gateway): Withdrawal {
  let state: Withdrawing = {};
  let customer: string | undefined;
  // Whatever was under way for somebody else, or was given up, has no say any more.
  let life = {};
  // The number this tab has sent, whether it made it, and what went out under it without
  // a clear answer. After a reload that is not known any more, and then an order that is
  // found is never taken for the last request.
  // "limited": a limit was the answer, and no lookup has told since whether another tab has
  // an order under the number.
  let entry: { id: string; mine: boolean; tried: Offer[]; limited?: boolean } | undefined;
  // The number of the order that the server has accepted otherwise than agreed to.
  let odd: string | undefined;
  // How much longer the page may ask by itself. Only something that the customer does
  // brings a new one.
  let budget = { left: patience };
  const listeners = new Set<() => void>();
  function publish(next: Withdrawing) {
    state = { ...state, ...next };
    for (const listener of listeners) listener();
  }
  const keyOf = () => placeOf(`${customer}`);
  function kept(): string | undefined {
    try {
      const id = localStorage.getItem(keyOf()) ?? "";
      return /^[0-9a-f-]{36}$/.test(id) ? id : undefined;
    } catch {
      return undefined;
    }
  }
  function claim() {
    const id = kept() ?? entry?.id;
    if (!entry || entry.id !== id)
      entry = { id: id ?? crypto.randomUUID(), mine: id === undefined, tried: [] };
    // It throws when the number would not be there after a reload. Nothing is sent then.
    localStorage.setItem(keyOf(), entry.id);
    return entry;
  }
  function clear() {
    life = {};
    budget = { left: patience };
    state = {};
    const before = customer && kept();
    publish({ before, unlike: (before && before === odd) || undefined });
  }
  function checked(order: Order, id: string) {
    if (order.clientWithdrawalId !== id) throw new TypeError("unexpected order");
    return order;
  }
  const lookup = async (clientWithdrawalId: string, session: Session) =>
    checked(
      await gateway.call("lookupWithdrawal", { clientWithdrawalId }, session),
      clientWithdrawalId,
    );
  async function ask(plan: Plan, session: Session): Promise<Offer> {
    const { rail, amount, bearer } = plan;
    const request = { rail, amount, ...(bearer ? { chargeBearer: bearer } : {}) };
    const terms = await gateway.call("previewWithdrawal", request, session).catch(fitting(rail));
    const { chargeBearer = "" } = terms;
    // The customer agrees to what is shown. It has to be about what was asked.
    if (
      terms.rail !== rail ||
      !same(terms.requestedAmount, amount, rail) ||
      chargeBearer !== bearer
    )
      throw new TypeError("unexpected terms");
    return { plan, terms };
  }
  /** A limit in another currency says nothing about this amount. */
  const fitting = (rail: Rail) => (error: unknown) => {
    const refusal = refusalOf(error);
    throw refusal?.limit && refusal.limit.currency !== currencyOf(rail)
      ? new WalletFailure(refusal.code, refusal.retryAt, refusal.fields)
      : error;
  };
  /** Something may still be on its way under the number. That nothing is found is no proof. */
  const isVague = ({ mine, tried }: { mine: boolean; tried: Offer[] }) => tried.length > 0 || !mine;
  // There is an order, and no telling which. That is no refusal.
  const missing = () => new Error("lookup");
  async function find(session: Session) {
    const turn = life;
    try {
      const order = await lookup(`${entry?.id}`, session);
      if (turn === life) publish({ order, doubt: undefined });
    } catch (error) {
      if (refusalOf(error)?.code !== "NOT_FOUND") throw error;
      if (turn !== life || !entry?.limited || isVague(entry)) throw missing();
      // Nothing from here was without an answer, so this one settles it.
      entry.limited = false;
      publish({ doubt: undefined });
    }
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
        if (key === keyOf() && !entry && !state.order) publish({ before: kept() });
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
    keeps() {
      const key = "lpmm:withdrawal:check";
      try {
        localStorage.setItem(key, "1");
        localStorage.removeItem(key);
        return true;
      } catch {
        return false;
      }
    },
    resume: () => publish({ before: undefined }),
    choose: (to) => publish({ to, offer: undefined }),
    edit: () => publish({ offer: undefined }),
    async preview(plan, session) {
      const turn = life;
      const offer = await ask(plan, session);
      if (turn === life) publish({ offer });
    },
    async submit({ mailToken, ...secrets }, session) {
      const turn = life;
      budget = { left: patience };
      const offer = state.offer as Offer;
      const held = kept();
      if (entry && held && held !== entry.id) {
        // Another tab has found the order of this number, and has gone on to the next.
        await find(session);
        return "earlier";
      }
      const sending = claim();
      const { id, mine, tried } = sending;
      const content = contentOf(offer);
      const sent = JSON.stringify(content);
      const isSame = (one: Offer) => JSON.stringify(contentOf(one)) === sent;
      const request = {
        ...content,
        ...(content.saveBeneficiary ? { mailToken } : {}),
        ...secrets,
        clientWithdrawalId: id,
      } as Input<"submitWithdrawal">;
      let order: Order | undefined;
      let outcome: Sent = "sent";
      try {
        order = checked(
          await gateway.call("submitWithdrawal", request, session).catch(fitting(offer.plan.rail)),
          id,
        );
        if (!isOf(order, offer)) {
          outcome = "unlike";
          odd = id;
          // The customer may have left, and be looking at this very order by now.
          if (state.before === id || state.order?.clientWithdrawalId === id)
            publish({ unlike: true });
        }
      } catch (error) {
        const code = refusalOf(error)?.code;
        if (!code) tried.push(offer);
        const conflict = code === "CONFLICT";
        // A refusal is only about this request. One before it, whose answer was lost or is
        // not known any more, may have its order all the same.
        const vague = conflict || isVague(sending);
        // Another tab shares the number. This answer alone may hide the order of that one.
        if (code === "RATE_LIMITED") sending.limited = true;
        if (vague || sending.limited)
          order = await lookup(id, session).catch((failure) => {
            if (refusalOf(failure)?.code === "NOT_FOUND") sending.limited = false;
            return undefined;
          });
        const open = vague || sending.limited;
        // The customer has to see the new fee, and to agree to it with new secrets.
        const renewed =
          code === "FEE_CHANGED" && !order
            ? await ask(offer.plan, session).catch(() => undefined)
            : offer;
        // Nobody is there to see the order. All that can be said is that it is not over.
        if (turn !== life) throw open ? missing() : error;
        if (!order) {
          const doubt = conflict ? "stuck" : open ? "unclear" : undefined;
          publish({ offer: renewed, doubt });
          throw conflict ? missing() : error;
        }
        const found = order;
        const own =
          mine &&
          !conflict &&
          tried.some(isSame) &&
          isOf(found, offer) &&
          !tried.some((one) => !isSame(one) && isOf(found, one));
        outcome = own ? "found" : "earlier";
      }
      if (turn === life)
        publish({
          order,
          doubt: undefined,
          unlike: outcome === "unlike",
          // What may not have been accepted stays for another try.
          ...(outcome === "earlier" ? {} : { offer: undefined, to: undefined }),
        });
      return outcome;
    },
    find,
    next({ clientWithdrawalId }) {
      if (kept() === clientWithdrawalId) localStorage.removeItem(keyOf());
      entry = undefined;
      publish({ order: undefined, before: kept(), unlike: undefined });
    },
    follow(session, tell, asked) {
      let live = true;
      let timer: ReturnType<typeof setTimeout> | undefined;
      let delay = 5000;
      if (asked) budget = { left: patience };
      const mine = budget;
      const end = performance.now() + mine.left;
      async function read() {
        const { before, order } = state;
        if (!order) return lookup(`${before}`, session);
        const { withdrawalId } = order;
        const next = await gateway.call("readWithdrawal", { withdrawalId }, session);
        if (next.withdrawalId !== withdrawalId) throw new TypeError("unexpected order");
        return next;
      }
      async function look() {
        let error: unknown;
        try {
          const order = await read();
          if (live) publish({ order, before: undefined });
        } catch (failure) {
          error = failure;
        }
        if (live) later(error);
      }
      function later(error?: unknown) {
        const open = state.before !== undefined || state.order?.displayStatus === "PROCESSING";
        const over = open && performance.now() + delay > end;
        tell({ error, over });
        if (!open || over) return;
        timer = setTimeout(look, delay);
        delay = Math.min(delay * 2, 60000);
      }
      if (asked || state.before) look();
      else later();
      return () => {
        live = false;
        clearTimeout(timer);
        mine.left = end - performance.now();
      };
    },
  };
}
