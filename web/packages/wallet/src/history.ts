import {
  type Currency,
  compareAmounts,
  type Locale,
  type MessageKey,
  type Rail,
  translate,
  walletValues,
} from "@lpmm/contracts/wallet";
import { type Input, isZone, type Output } from "./api";
import { formatMoney } from "./format";

export type Row = Output<"readTransactions">["items"][number];
type Order = Output<"readWithdrawal">;
type Translate = (key: MessageKey) => string;

/** The zone of this device, or UTC when it names none that the server would take. */
export function zoneOf(): string {
  const { timeZone } = new Intl.DateTimeFormat().resolvedOptions();
  // Browsers say "Etc/Unknown" when the system has no answer.
  return isZone(timeZone) && timeZone !== "Etc/Unknown" ? timeZone : "UTC";
}

const minute = 60000;
const day = 24 * 60 * minute;

/** The calendar day of an instant, such as "2026-12-25". */
export function dayOf(instant: number, zone: string): string {
  const parts = new Intl.DateTimeFormat("en-US", {
    calendar: "gregory",
    numberingSystem: "latn",
    timeZone: zone,
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
  }).formatToParts(instant);
  const part = (type: string) => parts.find((one) => one.type === type)?.value;
  return `${part("year")?.padStart(4, "0")}-${part("month")}-${part("day")}`;
}

/** The same calendar everywhere. No zone has a say in it. */
export const shift = (date: string, days: number) =>
  new Date(Date.parse(date) + days * day).toISOString().slice(0, 10);

/**
 * The instant at which a day begins in a zone. That is not always midnight: where the
 * clocks go forward at midnight, the day begins at one o'clock. So look for it.
 */
export function startOf(date: string, zone: string): string {
  const midnight = Date.parse(date);
  // No zone is more than 14 hours ahead or 12 behind.
  let before = midnight - 15 * 60 * minute;
  let since = midnight + 13 * 60 * minute;
  while (since - before > minute) {
    const middle = before + Math.floor((since - before) / minute / 2) * minute;
    if (dayOf(middle, zone) < date) before = middle;
    else since = middle;
  }
  return new Date(since).toISOString();
}

export const choices = {
  type: walletValues.transactionTypes,
  status: walletValues.displayStatuses,
  currency: Object.keys(walletValues.currencies) as Currency[],
} as const;
/** What to show. An empty text stands for everything. */
export type Chosen = Readonly<Record<keyof typeof choices | "from" | "to", string>>;
export const everything: Chosen = { type: "", status: "", currency: "", from: "", to: "" };

/** Both days are included, whatever their length. */
export function filterOf(chosen: Chosen, zone: string): Input<"readTransactions"> {
  const { type, status, currency, from, to } = chosen;
  return {
    ...(type && { type }),
    ...(status && { status }),
    ...(currency && { currency }),
    ...(from && { from: startOf(from, zone) }),
    ...(to && { to: startOf(shift(to, 1), zone) }),
  };
}

/** The conditions in words, without the days. */
export const pickedOf = ({ type, status, currency }: Chosen, t: Translate): string[] =>
  [
    type && t(`transactionType.${type as "DEPOSIT"}`),
    status && t(`displayStatus.${status as "COMPLETED"}`),
    currency,
  ].filter(Boolean);

/** What is wrong with two days, and with which of them. */
export function flawOf(
  { from, to }: Pick<Chosen, "from" | "to">,
  bounded: boolean,
): readonly ["from" | "to", MessageKey] | undefined {
  // Some browsers let a year have more than four digits.
  for (const name of ["from", "to"] as const) {
    const date = name === "from" ? from : to;
    if (!date && bounded) return [name, "form.required"];
    if (date && !/^\d{4}(?:-\d\d){2}$/.test(date)) return [name, "transactions.dateInvalid"];
  }
  if (!from || !to) return undefined;
  if (from > to) return ["to", "transactions.dateOrder"];
  if (bounded && shift(from, walletValues.transactionExport.days) <= to)
    return ["to", "transactions.tooLong"];
  return undefined;
}

const columns = walletValues.transactionExport.columns;
/**
 * Whether it is the whole table that was asked for: the known headings, and after them only
 * full lines. A quoted cell may hold commas, line breaks and doubled quotes.
 */
export function isTable(text: string, locale: Locale): boolean {
  if (!text.startsWith("\u{feff}")) return false;
  const cell = /"([^"]*(?:""[^"]*)*)"(,|\r\n)/y;
  cell.lastIndex = 1;
  let place = 0;
  let heading = true;
  while (cell.lastIndex < text.length) {
    const found = cell.exec(text);
    if (!found) return false;
    const [, value, end] = found;
    if (heading && value !== translate(locale, `csv.${columns[place] as "type"}`)) return false;
    place += 1;
    if ((end === "\r\n") !== (place === columns.length)) return false;
    if (place < columns.length) continue;
    place = 0;
    heading = false;
  }
  return !heading && place === 0;
}

/** Names nobody: the file may be passed on. */
export const nameOf = (from: string, to: string) => `transactions-${from}-${to}.csv`;

export function save(text: string, name: string) {
  const address = URL.createObjectURL(new Blob([text], { type: "text/csv;charset=utf-8" }));
  const link = document.createElement("a");
  link.href = address;
  link.download = name;
  link.click();
  // The browser still reads it after this.
  setTimeout(() => URL.revokeObjectURL(address), minute);
}

const some = (value: string | undefined, currency: string): value is string =>
  value !== undefined && compareAmounts(value, "0", currency as Currency) > 0;

/** Paid out is not the end of it when the bank has sent the money back, nor always all of it. */
export function stateOf(row: Row): MessageKey {
  const { displayStatus, returnedAmount, actualAmount = "0", requestedCurrency } = row;
  if (row.transactionType !== "WITHDRAWAL" || !some(returnedAmount, requestedCurrency))
    return row.detailStatus === "PARTIAL_REFUNDED"
      ? "transactions.partlyPaid"
      : `displayStatus.${displayStatus as "COMPLETED"}`;
  return compareAmounts(returnedAmount, actualAmount, requestedCurrency as Currency) < 0
    ? "transactions.partlyBounced"
    : "transactions.bounced";
}

export const none = "—";
export const paidOf = ({ actualAmount, actualCurrency }: Row) =>
  actualAmount ? formatMoney(actualAmount, actualCurrency as Currency) : none;

/** The fee of a withdrawal is only consented to until it has ended. */
export function feeOf(row: Row, t: Translate): string {
  const currency = row.feeCurrency as Currency;
  const { chargedFeeAmount } = row;
  if (chargedFeeAmount === undefined) return formatMoney(row.feeAmount, currency);
  if (row.displayStatus === "PROCESSING")
    return `${formatMoney(row.feeAmount, currency)}${t("transactions.expected")}`;
  return some(chargedFeeAmount, currency)
    ? formatMoney(chargedFeeAmount, currency)
    : t("transactions.uncharged");
}

/** What whoever paid it has got back of a deposit. */
export const returnedOf = ({ transactionType, returnedAmount, requestedCurrency }: Row) =>
  transactionType === "DEPOSIT" && some(returnedAmount, requestedCurrency)
    ? formatMoney(returnedAmount, requestedCurrency as Currency)
    : undefined;

/** The history of a withdrawal as its order tells it now. */
export function rowOf(order: Order): Row {
  const currency = walletValues.rails[order.rail as Rail];
  const { completedAt, failureReasonCode } = order;
  return {
    transactionId: order.withdrawalId,
    transactionType: "WITHDRAWAL",
    requestedAmount: order.requestedAmount,
    requestedCurrency: currency,
    ...(some(order.settledAmount, currency)
      ? { actualAmount: order.settledAmount, actualCurrency: currency }
      : {}),
    feeAmount: order.feeAmount,
    feeCurrency: currency,
    createdAt: order.createdAt,
    ...(completedAt ? { completedAt } : {}),
    displayStatus: order.displayStatus,
    detailStatus: order.detailStatus,
    ...(failureReasonCode ? { failureReasonCode } : {}),
    rail: order.rail,
    chargedFeeAmount: order.chargedFeeAmount,
    refundedAmount: order.refundedAmount,
    returnedAmount: order.returnedAmount,
  };
}
