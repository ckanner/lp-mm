import {
  amountUnits,
  type Currency,
  compareAmounts,
  formatUnits,
  type Locale,
  type ProblemCode,
  type Rail,
  walletValues,
} from "@lpmm/contracts/wallet";
import type { CallName, HistoryRequest, Input, Limit, Output } from "../src/api";
import { fileOf, type Row } from "./history";

type Saved = Output<"addBeneficiary">;
type Target = Input<"sendBeneficiaryMail">;
type Order = Output<"submitWithdrawal">;
type Quote = Output<"quoteConversion">;
type Conversion = Output<"submitConversion">;
type Handlers = { [N in CallName]?: (input: Input<N>) => Output<N> };

/** What a record shows of an account number, as the server does. */
export const tailOf = (number: string) => number.slice(number.length < 8 ? -2 : -4);

export const code = "123456";
export const fundPassword = "fund battery staple";
export const address = "TJRyWwFs9wTFGZg3JbrVriFbNfCug5tDeC";
export const checksummed = "0x52908400098527886E0F7030069857D2E4169EE7";
export const overview: Output<"readAssets"> = {
  items: [
    { currency: "USD", available: "1250.50", frozen: "100.00", held: "7.25" },
    { currency: "USDT", available: "320.123456", frozen: "0.000000", held: "0.000000" },
  ],
  estimatedUsd: "1670.62",
  asOf: "2026-12-24T01:00:00.000Z",
};
export const wire = {
  holderName: "Ada Lovelace",
  bankName: "Example Bank",
  bankAddress: "1 Example Street, New York",
  accountNumber: "9900112233",
  routingNumber: "021000021",
  swiftCode: "EXMPUS33",
  reference: "REF-0001",
};
export const chains = [
  { network: "ERC20", address: checksummed, minimum: "10.000000", confirmations: 12 },
  { network: "TRC20", address, minimum: "1.000000", confirmations: 20 },
  {
    network: "SOL",
    address: "7EqQdEULxWcraVx3mXKFjc84LhCkMGZCkRuDpvcMwJeK",
    minimum: "1.000000",
    confirmations: 32,
  },
];

const joined = (text: string) => text.normalize("NFC").trim().replace(/\s+/g, " ");
/** The normalized target of the contract, with and without holder and bank. */
function keysOf(target: Target) {
  if ("chain" in target) {
    const { network, address } = target.chain;
    const key = JSON.stringify([network, network === "ERC20" ? address.toLowerCase() : address]);
    return { rail: network, key, full: key, holderName: "", bankName: "", number: address };
  }
  const { rail, holderName, bankName, accountNumber, routingNumber, swiftCode } = target.bank;
  const bank = routingNumber ?? swiftCode?.toUpperCase().padEnd(11, "X");
  const names = [joined(holderName), joined(bankName)] as const;
  const key = JSON.stringify([rail, accountNumber, bank]);
  const full = JSON.stringify([key, ...names]);
  return { rail, key, full, holderName: names[0], bankName: names[1], number: accountNumber };
}

/** The first characters of a keyed hash, as far as a page can tell. */
const revisionOf = (from: Currency, change: number) =>
  `${change + 1}${from === "USD" ? "a" : "b"}`.repeat(16).slice(0, 32);
const scaled = (rate: string) => {
  const [whole = "", part = ""] = rate.split(".");
  return BigInt(whole + part.padEnd(12, "0"));
};

const currencyOf = (rail: string): Currency => walletValues.rails[rail as Rail];

/**
 * The payout methods and withdrawals of one customer, by the rules of the contract. Every
 * answer is judged in the order of the server: a replay first, then the account, then the
 * secrets, then the target, the fee, the limits and the balance.
 */
export function fundsServer(refuse: (code: ProblemCode, until?: string, limit?: Limit) => Error) {
  const letters = new Map<string, string>();
  const digests = new Map<string, string>();
  const used = new Set<string>();
  const sent = new Map<string, string>();
  const quotes = new Map<string, Quote>();
  const spent = new Set<string>();
  let conflicts = 0;
  let count = 0;
  const funds = {
    overview,
    instructions: { wire, chains } as Output<"readDepositInstructions">,
    saved: [] as Saved[],
    /** The codes that an authenticator shows. Each is good for one use. */
    codes: [code] as string[],
    once: false,
    /** Rows on one page. */
    size: 20,
    /** The letter that was sent last. */
    token: "",
    orders: [] as Order[],
    /** What the history shows, newest first. */
    history: [] as readonly Row[],
    /** The end of a pause after a security change. */
    cooldown: undefined as string | undefined,
    /** Something is owed and still being checked. */
    due: false,
    halted: false,
    fee: { revision: "4", amount: "2", minimum: "10", maximum: "1000" },
    conversions: [] as Conversion[],
    /** For tests only: no page and no server takes a rate, a fee or a limit from here. */
    convert: {
      open: { USD: true, USDT: true },
      /** Counts what makes the quotes before it worthless. */
      changes: { USD: 0, USDT: 0 },
      minimum: "10",
      maximum: "1000",
      /** More than this is not there to be converted. */
      depth: "800",
      rate: { USD: "1.002", USDT: "0.998" },
      life: 15000,
    },
    /** Another policy, a halt or a price that was lost, whether it is over by now or not. */
    shake(from: "USD" | "USDT", open = true) {
      const { convert } = funds;
      convert.open = { ...convert.open, [from]: open };
      convert.changes = { ...convert.changes, [from]: convert.changes[from] + 1 };
    },
    /** What became of the last order. */
    move(detailStatus: keyof typeof walletValues.withdrawalStatuses, change: Partial<Order> = {}) {
      const order = funds.orders.at(-1) as Order;
      const displayStatus = walletValues.withdrawalStatuses[detailStatus];
      const { completedAt: _, ...open } = order;
      const ended =
        displayStatus === "PROCESSING" ? {} : { completedAt: "2026-12-24T04:00:00.000Z" };
      funds.orders[funds.orders.length - 1] = {
        ...open,
        ...ended,
        detailStatus,
        displayStatus,
        ...change,
      };
    },
    resendAt: () => new Date(Date.now() + 60000).toISOString(),
    /** Accepted before this page was opened. */
    keep(label: string, target: Omit<Target, "label"> | Record<string, unknown>) {
      const { rail, holderName, bankName, number } = keysOf({ label, ...target } as Target);
      const row: Saved = {
        beneficiaryId: `B${++count}`,
        label,
        currency: holderName ? "USD" : "USDT",
        rail,
        holderName,
        bankName,
        displayTarget: `****${tailOf(number)}`,
        verified: false,
        createdAt: "2026-12-24T02:00:00.000Z",
      };
      funds.saved.push(row);
      digests.set(row.beneficiaryId, keysOf({ label, ...target } as Target).key);
      return row;
    },
  };
  const listed = () => funds.saved.filter((row) => row.deletedAt === undefined);
  function admit() {
    if (funds.cooldown) throw refuse("SECURITY_COOLDOWN", funds.cooldown);
  }
  function prove(input: Readonly<{ otp: string; fundPassword: string }>) {
    if (!funds.codes.includes(input.otp) || used.has(input.otp)) throw refuse("OTP_INVALID");
    if (funds.once) used.add(input.otp);
    if (input.fundPassword !== fundPassword) throw refuse("FUND_PASSWORD_INVALID");
  }
  function terms(rail: string, amount: string, chargeBearer?: string) {
    const { fee, due, halted } = funds;
    const currency = currencyOf(rail);
    if (halted) throw refuse("WITHDRAWALS_HALTED");
    if (due) throw refuse("OUTSTANDING_DUE");
    if (compareAmounts(amount, fee.minimum, currency) < 0)
      throw refuse("AMOUNT_BELOW_MINIMUM", undefined, { amount: fee.minimum, currency });
    if (compareAmounts(amount, fee.maximum, currency) > 0)
      throw refuse("AMOUNT_ABOVE_MAXIMUM", undefined, { amount: fee.maximum, currency });
    const units = [amount, fee.amount].map((text) => amountUnits(text, currency, true));
    const [whole, part] = units as [bigint, bigint];
    return {
      rail,
      currency,
      requestedAmount: formatUnits(whole, currency),
      feeAmount: formatUnits(part, currency),
      netAmount: formatUnits(whole - part, currency),
      ...(chargeBearer ? { chargeBearer } : {}),
    };
  }
  const matching = (asked: Input<"readTransactions">) =>
    funds.history.filter((row) => {
      const { type, status, currency, from = "", to = "9" } = asked;
      const { createdAt, requestedCurrency, actualCurrency } = row;
      return (
        (!type || type === row.transactionType) &&
        (!status || status === row.displayStatus) &&
        (!currency || [requestedCurrency, actualCurrency].includes(currency)) &&
        createdAt >= from &&
        createdAt < to
      );
    });
  const quotable = (from: Currency) => {
    if (!funds.convert.open[from]) throw refuse("CONVERT_UNAVAILABLE");
  };
  function pay(row: Conversion) {
    const items = funds.overview.items.map((item) => {
      const { currency, available } = item;
      const units = amountUnits(available, currency as Currency, true);
      const part = (text: string) => amountUnits(text, currency as Currency, true);
      const next =
        currency === row.fromCurrency ? units - part(row.fromAmount) : units + part(row.toAmount);
      return { ...item, available: formatUnits(next, currency as Currency) };
    });
    funds.overview = { ...funds.overview, items };
  }
  /** The export of the server: all of it, or a refusal. */
  function history({ zone, locale, ...asked }: HistoryRequest) {
    const rows = matching(asked);
    if (rows.length > walletValues.transactionExport.rows) throw refuse("EXPORT_TOO_LARGE");
    return fileOf(rows, zone, locale as Locale);
  }
  const handlers = {
    readAssets: () => funds.overview,
    readDepositInstructions: () => funds.instructions,
    readBeneficiaries({ cursor }) {
      const { size } = funds;
      const from = Number(cursor?.slice(4) ?? 0);
      const items = listed().slice(from, from + size);
      return { items, nextCursor: from + size < listed().length ? `next${from + size}` : "" };
    },
    sendBeneficiaryMail(target) {
      funds.token = `letter${++count}`.padEnd(43, "x");
      letters.set(funds.token, keysOf(target).full);
      return { resendAt: funds.resendAt() };
    },
    addBeneficiary(input) {
      const { clientBeneficiaryId, label, mailToken } = input;
      const { key, full } = keysOf(input);
      const before = funds.saved.find((row) => row.clientBeneficiaryId === clientBeneficiaryId);
      if (before) {
        if (digests.get(clientBeneficiaryId) === `${label} ${full}`) return before;
        throw refuse("CONFLICT");
      }
      admit();
      prove(input);
      if (letters.get(mailToken) !== full) throw refuse("TOKEN_INVALID");
      if (listed().some((row) => digests.get(row.beneficiaryId) === key))
        throw refuse("BENEFICIARY_EXISTS");
      letters.delete(mailToken);
      const row = { ...funds.keep(label, input), clientBeneficiaryId };
      funds.saved.splice(-1, 1, row);
      digests.set(clientBeneficiaryId, `${label} ${full}`);
      return row;
    },
    lookupBeneficiary({ clientBeneficiaryId }) {
      const row = funds.saved.find((one) => one.clientBeneficiaryId === clientBeneficiaryId);
      if (!row) throw refuse("NOT_FOUND");
      return row;
    },
    deleteBeneficiary({ beneficiaryId }) {
      const at = funds.saved.findIndex(
        (row) => row.beneficiaryId === beneficiaryId && row.deletedAt === undefined,
      );
      const row = funds.saved[at];
      if (!row) throw refuse("NOT_FOUND");
      funds.saved[at] = { ...row, deletedAt: "2026-12-24T03:00:00.000Z" };
      return {};
    },
    previewWithdrawal({ rail, amount, chargeBearer }) {
      admit();
      const { revision, minimum, maximum } = funds.fee;
      return {
        ...terms(rail, amount, chargeBearer),
        minimum,
        maximum,
        feeRevision: revision,
      };
    },
    submitWithdrawal(input) {
      const { clientWithdrawalId, fundPassword: _, otp: __, mailToken = "", ...content } = input;
      const digest = JSON.stringify(content);
      const before = funds.orders.find((row) => row.clientWithdrawalId === clientWithdrawalId);
      if (before) {
        if (conflicts >= 3) throw refuse("RATE_LIMITED");
        if (sent.get(clientWithdrawalId) === digest) return before;
        conflicts += 1;
        throw refuse("CONFLICT");
      }
      admit();
      prove(input);
      const saved =
        "beneficiaryId" in input
          ? listed().find((row) => row.beneficiaryId === input.beneficiaryId)
          : undefined;
      if ("beneficiaryId" in input && !saved) throw refuse("NOT_FOUND");
      const label = input.label ?? "";
      const wanted = "beneficiaryId" in input ? undefined : ({ ...input, label } as Target);
      const keys = wanted && keysOf(wanted);
      if (input.saveBeneficiary && letters.get(mailToken) !== keys?.full)
        throw refuse("TOKEN_INVALID");
      if (input.feeRevision !== funds.fee.revision) throw refuse("FEE_CHANGED");
      const rail = `${saved?.rail ?? keys?.rail}`;
      const agreed = terms(rail, input.amount, input.chargeBearer);
      if (input.saveBeneficiary && wanted && keys) {
        const same = listed().find((row) => digests.get(row.beneficiaryId) === keys.key);
        if (same && (same.holderName !== keys.holderName || same.bankName !== keys.bankName))
          throw refuse("BENEFICIARY_EXISTS");
        if (!same) funds.keep(label, wanted);
        letters.delete(mailToken);
      }
      const balance = funds.overview.items.find((row) => row.currency === agreed.currency);
      if (
        !balance ||
        compareAmounts(agreed.requestedAmount, balance.available, agreed.currency) > 0
      )
        throw refuse("INSUFFICIENT_BALANCE");
      const zero = formatUnits(0n, agreed.currency);
      const order: Order = {
        withdrawalId: `W${++count}`,
        clientWithdrawalId,
        ...agreed,
        displayTarget: saved?.displayTarget ?? `****${tailOf(keys?.number ?? "")}`,
        settledAmount: zero,
        chargedFeeAmount: zero,
        refundedAmount: zero,
        returnedAmount: zero,
        displayStatus: "PROCESSING",
        detailStatus: "PENDING_REVIEW",
        createdAt: "2026-12-24T03:30:00.000Z",
      };
      const part = (text: string, change: bigint) =>
        formatUnits(amountUnits(text, agreed.currency, true) + change, agreed.currency);
      const frozen = amountUnits(agreed.requestedAmount, agreed.currency);
      const after = {
        ...balance,
        available: part(balance.available, -frozen),
        frozen: part(balance.frozen, frozen),
      };
      const items = funds.overview.items.map((row) => (row === balance ? after : row));
      funds.overview = { ...funds.overview, items };
      funds.orders.push(order);
      sent.set(clientWithdrawalId, digest);
      return order;
    },
    readWithdrawal({ withdrawalId }) {
      const order = funds.orders.find((row) => row.withdrawalId === withdrawalId);
      if (!order) throw refuse("NOT_FOUND");
      return order;
    },
    lookupWithdrawal({ clientWithdrawalId }) {
      const order = funds.orders.find((row) => row.clientWithdrawalId === clientWithdrawalId);
      if (!order) throw refuse("NOT_FOUND");
      return order;
    },
    readConvertTerms() {
      const { open, changes, minimum, maximum } = funds.convert;
      const direction = (from: "USD" | "USDT", to: "USD" | "USDT") => ({
        fromCurrency: from,
        toCurrency: to,
        open: open[from],
        ...(open[from]
          ? {
              minAmount: formatUnits(amountUnits(minimum, from), from),
              maxAmount: formatUnits(amountUnits(maximum, from), from),
            }
          : {}),
        termsRevision: revisionOf(from, changes[from]),
      });
      return { directions: [direction("USD", "USDT"), direction("USDT", "USD")] };
    },
    quoteConversion({ fromCurrency, toCurrency, ...size }) {
      const from = fromCurrency as "USD" | "USDT";
      const to = toCurrency as "USD" | "USDT";
      const { minimum, maximum, depth, rate, life, changes } = funds.convert;
      if (!("fromAmount" in size)) throw refuse("INVALID_REQUEST");
      const { fromAmount } = size;
      quotable(from);
      if (funds.due) throw refuse("OUTSTANDING_DUE");
      if (compareAmounts(fromAmount, minimum, from) < 0)
        throw refuse("AMOUNT_BELOW_MINIMUM", undefined, { amount: minimum, currency: from });
      if (compareAmounts(fromAmount, maximum, from) > 0)
        throw refuse("AMOUNT_ABOVE_MAXIMUM", undefined, { amount: maximum, currency: from });
      if (compareAmounts(fromAmount, depth, from) > 0) throw refuse("CONVERT_LIMIT");
      const paid = amountUnits(fromAmount, from);
      const price = scaled(rate[from]);
      const one = 10n ** 16n;
      const gross = to === "USDT" ? (paid * one) / price : (paid * price) / one;
      // Two in a thousand, rounded up.
      const fee = (gross * 2n + 999n) / 1000n;
      const now = Date.now();
      const quote: Quote = {
        quoteId: `Q${++count}`,
        fromCurrency: from,
        toCurrency: to,
        fromAmount: formatUnits(paid, from),
        toAmount: formatUnits(gross - fee, to),
        rate: rate[from],
        feeAmount: formatUnits(fee, to),
        feeCurrency: to,
        serverTime: new Date(now).toISOString(),
        expiresAt: new Date(now + life).toISOString(),
        termsRevision: revisionOf(from, changes[from]),
      };
      quotes.set(quote.quoteId, quote);
      return quote;
    },
    submitConversion({ clientOrderId, quoteId }) {
      const before = funds.conversions.find((row) => row.clientOrderId === clientOrderId);
      if (before && before.quoteId !== quoteId) throw refuse("CONFLICT");
      if (before) return before;
      const quote = quotes.get(quoteId);
      if (!quote || spent.has(quoteId)) throw refuse("QUOTE_INVALIDATED");
      if (Date.now() >= Date.parse(quote.expiresAt)) throw refuse("QUOTE_EXPIRED");
      const { serverTime: _, expiresAt: __, termsRevision, ...content } = quote;
      const from = quote.fromCurrency as "USD" | "USDT";
      quotable(from);
      if (termsRevision !== revisionOf(from, funds.convert.changes[from]))
        throw refuse("QUOTE_INVALIDATED");
      if (funds.due) throw refuse("OUTSTANDING_DUE");
      const balance = funds.overview.items.find((row) => row.currency === from)?.available ?? "0";
      if (compareAmounts(quote.fromAmount, balance, from) > 0) throw refuse("INSUFFICIENT_BALANCE");
      const order: Conversion = {
        orderId: `C${++count}`,
        clientOrderId,
        ...content,
        filledAt: new Date().toISOString(),
      };
      spent.add(quoteId);
      pay(order);
      funds.conversions.push(order);
      return order;
    },
    lookupConversion({ clientOrderId }) {
      const order = funds.conversions.find((row) => row.clientOrderId === clientOrderId);
      if (!order) throw refuse("NOT_FOUND");
      return order;
    },
    readTransactions({ cursor, ...asked }) {
      // Good for the same filter only.
      const key = btoa(JSON.stringify(asked)).replace(/\W/g, "");
      const [from = "0", by] = cursor?.split("-") ?? [];
      if (cursor && by !== key) throw refuse("INVALID_REQUEST");
      const start = Number(from);
      const end = start + funds.size;
      const rows = matching(asked);
      return {
        items: rows.slice(start, end),
        nextCursor: end < rows.length ? `${end}-${key}` : "",
      };
    },
    readTransaction({ transactionId }) {
      const row = funds.history.find((one) => one.transactionId === transactionId);
      if (!row) throw refuse("NOT_FOUND");
      return row;
    },
  } satisfies Handlers;
  return { funds, handlers, history };
}
