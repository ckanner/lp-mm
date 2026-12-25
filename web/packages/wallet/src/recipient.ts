import type { MessageKey, Rail } from "@lpmm/contracts/wallet";
import { tidyTarget, walletValues } from "@lpmm/contracts/wallet";
import { type Gateway, type Input, isDestination, isToken, type Output, refusalOf } from "./api";
import type { Field } from "./fields";
import { openChannel, type Session } from "./session";

type Request = Input<"sendBeneficiaryMail">;
/** A payout method as the customer has filled it in. */
export type Wanted = Readonly<{
  rail: Rail;
  /** By the names of the fields. */
  values: Readonly<Record<string, string>>;
  request: Request;
}>;
/** The payout method being added. It lives in the memory of this tab only. */
export type Adding = Readonly<{
  open: boolean;
  /** Whether another tab waits for the token of this one is not known yet. */
  asking: boolean;
  /** The server has a record under the number, but does not find it. */
  stuck: boolean;
  /** A request before has a result. The list tells which one it was. */
  compare: boolean;
  wanted?: Wanted | undefined;
  token?: string | undefined;
}>;

const rails = Object.keys(walletValues.rails) as Rail[];
const bank = { holderName: "0", bankName: "0", accountNumber: "0000" };
const codes = {
  USD_ABA: ["routingNumber", "0".repeat(9)],
  USD_SWIFT: ["swiftCode", "AAAAAAAA"],
} as const;
const isBank = (rail: Rail): rail is keyof typeof codes => rail in codes;

type Values = Readonly<Record<string, string>>;
function requestOf(rail: Rail, label: string, values: Values): Request {
  if (!isBank(rail)) return { label, chain: { network: rail, address: `${values.address}` } };
  const [code] = codes[rail];
  const { holderName, bankName, accountNumber } = { ...bank, ...values };
  return { label, bank: { rail, holderName, bankName, accountNumber, [code]: values[code] } };
}
type Part = Parameters<typeof tidyTarget>[0];

export const railField = {
  name: "rail",
  label: "recipients.rail",
  kind: "choice",
  auto: "off",
  options: rails.map((rail) => [rail, `rail.${rail}`] as const),
} as const satisfies Field;

/**
 * What a rail asks for. The names carry the rail, so nothing typed for one network
 * is ever taken for another. The contract alone decides what fits.
 */
export function fieldsOf(rail: Rail): readonly Field[] {
  const sample: Values = isBank(rail) ? { ...bank, [codes[rail][0]]: codes[rail][1] } : {};
  const field = (part: string, label: MessageKey, kind: Part, wrong: MessageKey): Field => ({
    name: `${rail}.${part}`,
    label,
    kind: "text",
    auto: "off",
    clean: (typed) => tidyTarget(kind, typed),
    fits: (text) => isDestination(requestOf(rail, "0", { ...sample, [part]: text })),
    wrong,
  });
  const own = isBank(rail)
    ? [
        field("holderName", "wire.holder", "name", "form.textInvalid"),
        field("bankName", "wire.bank", "name", "form.textInvalid"),
        field("accountNumber", "wire.account", "account", "recipients.accountInvalid"),
        rail === "USD_ABA"
          ? field("routingNumber", "wire.routing", "routing", "recipients.routingInvalid")
          : field("swiftCode", "wire.swift", "swift", "recipients.swiftInvalid"),
      ]
    : [field("address", "recipients.address", "address", "recipients.addressInvalid")];
  return [
    {
      name: "label",
      label: "recipients.label",
      hint: "recipients.labelHint",
      kind: "text",
      auto: "off",
      clean: (typed) => typed.trim(),
      fits: (text) => isDestination(requestOf("SOL", text, { address: "0".repeat(26) })),
      wrong: "recipients.labelInvalid",
    },
    ...own,
  ];
}

export function wantedOf(rail: Rail, typed: Values): Wanted {
  const values = Object.fromEntries(fieldsOf(rail).map(({ name }) => [name, `${typed[name]}`]));
  const parts = Object.entries(values).map(([name, text]) => [name.split(".").at(-1), text]);
  return { rail, values, request: requestOf(rail, `${values.label}`, Object.fromEntries(parts)) };
}

const partOf = ({ rail, values }: Wanted, part: string) => values[`${rail}.${part}`] ?? "";
/** The account number, or the address. */
export const numberOf = (wanted: Wanted) =>
  partOf(wanted, "accountNumber") || partOf(wanted, "address");
/** Whether a masked target can stand for this number. It ends with the same characters. */
export function endsWith(number: string, displayTarget: string): boolean {
  const tail = /\w+$/.exec(displayTarget)?.[0];
  return tail !== undefined && number.endsWith(tail);
}

/** Whether this is the record of that request, as far as a masked record can show. */
function isOf(saved: Output<"addBeneficiary">, wanted: Wanted) {
  return (
    saved.rail === wanted.rail &&
    saved.label === wanted.values.label &&
    saved.holderName === partOf(wanted, "holderName") &&
    saved.bankName === partOf(wanted, "bankName") &&
    endsWith(numberOf(wanted), saved.displayTarget)
  );
}

export type Recipient = Readonly<{
  read: () => Adding;
  subscribe: (listener: () => void) => () => void;
  /** Hears the other tabs for as long as this page lives. */
  listen: () => () => void;
  /** Belongs to one customer. Somebody else, or nobody, starts from nothing. */
  own: (uid: string | undefined) => void;
  open: () => void;
  clear: () => void;
  /** Back to the fields. Whatever was confirmed is of no use for another target. */
  edit: () => void;
  receive: (token: string) => void;
  mail: (wanted: Wanted, session: Session) => Promise<Readonly<{ resendAt: string }>>;
  add: (
    wanted: Wanted,
    secrets: Readonly<{ fundPassword: string; otp: string }>,
    session: Session,
  ) => Promise<Added>;
  /** Asks again for the record that the server has under the number. */
  find: (session: Session) => Promise<Added>;
}>;
/**
 * New, found again after an answer was lost, or deleted since. "earlier": the number
 * belonged to a request before, and what is on this page has not been sent yet.
 */
export type Added = "added" | "found" | "gone" | "earlier";

type Word = Readonly<{ taken: string } | { id: string; uid: string; token: string }>;
const start: Adding = {
  open: false,
  asking: false,
  stuck: false,
  compare: false,
  wanted: undefined,
  token: undefined,
};

/**
 * The link of the letter opens a new tab, while the form still stands in the one
 * before. The new tab hands its token over there. Both only keep it in memory.
 */
export function createRecipient(gateway: Gateway, handed: () => void): Recipient {
  let state = start;
  let customer: string | undefined;
  // Whatever was under way for somebody else, or was given up, has no say any more.
  let life = {};
  // Kept until something is found under it. No refusal proves that an earlier request
  // was not accepted, so none of them allows a new number.
  let number: string | undefined;
  // What was sent under it without a clear answer. A refused request saved nothing.
  let tried: Wanted[] = [];
  let offer: Readonly<{ id: string; timer: ReturnType<typeof setTimeout> }> | undefined;
  let peers: BroadcastChannel | undefined;
  const listeners = new Set<() => void>();
  function publish(next: Partial<Adding>) {
    state = { ...state, ...next };
    for (const listener of listeners) listener();
  }
  function settle() {
    clearTimeout(offer?.timer);
    offer = undefined;
  }
  function clear() {
    settle();
    life = {};
    publish(start);
  }
  /** The next one takes a new number. */
  function free(id: string) {
    if (number !== id) return;
    number = undefined;
    tried = [];
  }
  function hear({ data }: MessageEvent<Word>) {
    if ("taken" in data) {
      if (offer?.id !== data.taken) return;
      clear();
      handed();
    } else if (state.wanted && data.uid === customer && isToken(data.token)) {
      publish({ token: data.token });
      peers?.postMessage({ taken: data.id } satisfies Word);
    }
  }
  return {
    read: () => state,
    subscribe(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    listen() {
      const channel = openChannel("recipient", hear);
      peers = channel;
      return () => {
        channel?.close();
        peers = undefined;
      };
    },
    own(uid) {
      if (uid === customer) return;
      customer = uid;
      number = undefined;
      tried = [];
      clear();
    },
    open: () => publish({ open: true }),
    clear,
    edit: () => publish({ wanted: undefined, token: undefined }),
    receive(token) {
      settle();
      const asking = !state.wanted && peers !== undefined;
      publish({ open: true, token, asking });
      if (!asking) return;
      const id = crypto.randomUUID();
      const timer = setTimeout(() => {
        // Nobody waits for it. The customer fills in the same target again here.
        offer = undefined;
        publish({ asking: false });
      }, 1000);
      offer = { id, timer };
      peers?.postMessage({ id, uid: `${customer}`, token } satisfies Word);
    },
    async mail(wanted, session) {
      const turn = life;
      const wait = () => {
        // The token of a letter before may be for another target.
        if (turn === life) publish({ wanted, token: undefined });
      };
      try {
        const sent = await gateway.call("sendBeneficiaryMail", wanted.request, session);
        wait();
        return sent;
      } catch (error) {
        // The letter may be on its way all the same.
        if (!refusalOf(error)) wait();
        throw error;
      }
    },
    async add(wanted, { fundPassword, otp }, session) {
      const turn = life;
      number ??= crypto.randomUUID();
      const clientBeneficiaryId = number;
      const request = { ...wanted.request, clientBeneficiaryId, fundPassword, otp };
      const token = `${state.token}`;
      const sent = JSON.stringify(wanted.request);
      const unclear = tried;
      const others = unclear.filter((one) => JSON.stringify(one.request) !== sent);
      publish({ compare: false });
      let saved: Output<"addBeneficiary"> | undefined;
      let code: string | undefined;
      try {
        saved = await gateway.call("addBeneficiary", { ...request, mailToken: token }, session);
      } catch (error) {
        code = refusalOf(error)?.code;
        if (!code) unclear.push(wanted);
        // A refusal is only about this request. One before it, whose answer was lost, may
        // have its record all the same.
        const conflict = code === "CONFLICT";
        if (conflict || unclear.length)
          saved = await gateway
            .call("lookupBeneficiary", { clientBeneficiaryId }, session)
            .catch(() => undefined);
        const found = saved !== undefined;
        if (found) free(clientBeneficiaryId);
        // Nobody is there to see the record. All that can be said is that it is not over.
        if (turn !== life) throw conflict || unclear.length ? new Error("lookup") : error;
        // The record may be that of a request before. It does not show the whole target, so
        // one that fits another request just as well proves nothing about this one.
        const record = saved;
        const done =
          !conflict &&
          unclear.length > others.length &&
          record &&
          isOf(record, wanted) &&
          !others.some((one) => isOf(record, one));
        // What was typed stays for another try, except for a link that is of no use.
        if (!done)
          publish({
            wanted,
            stuck: false,
            compare: saved !== undefined,
            ...(code === "TOKEN_INVALID" ? { token: undefined } : {}),
          });
        if (!saved) {
          if (!conflict) throw error;
          publish({ stuck: true });
          // There is a record, and no telling which. That is no refusal.
          throw new Error("lookup");
        }
        if (!done) return "earlier";
        code = "RESULT_UNKNOWN";
      }
      free(clientBeneficiaryId);
      if (turn === life) clear();
      if (saved.deletedAt) return "gone";
      return code ? "found" : "added";
    },
    async find(session) {
      const turn = life;
      const clientBeneficiaryId = `${number}`;
      try {
        await gateway.call("lookupBeneficiary", { clientBeneficiaryId }, session);
      } catch (error) {
        throw refusalOf(error)?.code === "NOT_FOUND" ? new Error("lookup") : error;
      }
      free(clientBeneficiaryId);
      if (turn === life) publish({ stuck: false, compare: true });
      return "earlier";
    },
  };
}
