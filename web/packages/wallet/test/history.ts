import { walletValues } from "@lpmm/contracts/wallet";
import type { Output } from "../src/api";

export type Row = Output<"readTransactions">["items"][number];
export type Order = Output<"readWithdrawal">;
type Status = keyof typeof walletValues.withdrawalStatuses;

const ended = "2026-12-24T04:00:00.000Z";
const at = (minutes: number) => new Date(Date.UTC(2026, 11, 24, 0, minutes)).toISOString();

/** Of 10.00 USD with a fee of 2.00: paid, charged, back to the balance, sent back by the bank. */
const parts: Readonly<Record<Status, readonly [string, string, string, string]>> = {
  FROZEN_EVALUATING: ["0", "0", "0", "0"],
  PENDING_REVIEW: ["0", "0", "0", "0"],
  PENDING_PAYOUT: ["0", "0", "0", "0"],
  DISPATCHING: ["0", "0", "0", "0"],
  SENT_PROCESSING: ["0", "0", "0", "0"],
  PARTIAL_SETTLED: ["3.00", "1.00", "0", "0"],
  UNKNOWN_RECONCILING: ["0", "0", "0", "0"],
  COMPLETED: ["8.00", "2.00", "0", "0"],
  BOUNCED_RECORDED: ["8.00", "2.00", "0", "8.00"],
  REJECTED_REFUNDED: ["0", "0", "10.00", "0"],
  FAILED_REFUNDED: ["0", "0", "10.00", "0"],
  PARTIAL_REFUNDED: ["3.00", "1.00", "6.00", "0"],
};
const reasons: Partial<Record<Status, string>> = {
  REJECTED_REFUNDED: "REVIEW_REJECTED",
  FAILED_REFUNDED: "BANK_REJECTED",
  BOUNCED_RECORDED: "RETURNED_TO_SENDER",
};
/** One withdrawal in every state that the contract knows, the newest last. */
export const orders: readonly Order[] = (Object.keys(parts) as Status[]).map((status, n) => {
  const [settledAmount, chargedFeeAmount, refundedAmount, returnedAmount] = parts[status];
  const displayStatus = walletValues.withdrawalStatuses[status];
  return {
    withdrawalId: `W${n + 1}`,
    clientWithdrawalId: `cw-${n + 1}`,
    currency: "USD",
    rail: "USD_ABA",
    displayTarget: "****6789",
    requestedAmount: "10.00",
    feeAmount: "2.00",
    netAmount: "8.00",
    settledAmount,
    chargedFeeAmount,
    refundedAmount,
    returnedAmount,
    displayStatus,
    detailStatus: status,
    createdAt: at(n),
    ...(displayStatus === "PROCESSING" ? {} : { completedAt: ended }),
    ...(reasons[status] ? { failureReasonCode: reasons[status] } : {}),
  };
});

/** The projection that the contract describes, written out once more. */
export function recordOf(order: Order): Row {
  const { withdrawalId, clientWithdrawalId: _, currency, displayTarget: __, ...rest } = order;
  const { netAmount: ___, settledAmount, chargeBearer: ____, ...same } = rest;
  return {
    transactionId: withdrawalId,
    transactionType: "WITHDRAWAL",
    ...same,
    requestedCurrency: currency,
    feeCurrency: currency,
    ...(/[1-9]/.test(settledAmount)
      ? { actualAmount: settledAmount, actualCurrency: currency }
      : {}),
  };
}

function deposit(n: number, detailStatus: string, change: Partial<Row> = {}): Row {
  const table: Readonly<Record<string, string>> = walletValues.depositStatuses;
  const displayStatus = `${table[detailStatus]}`;
  return {
    transactionId: `D${n}`,
    transactionType: "DEPOSIT",
    requestedAmount: "100.00",
    requestedCurrency: "USD",
    feeAmount: "0.00",
    feeCurrency: "USD",
    createdAt: at(60 + n),
    displayStatus,
    detailStatus,
    rail: "USD_SWIFT",
    returnedAmount: "0.00",
    ...(displayStatus === "PROCESSING" ? {} : { completedAt: ended }),
    ...change,
  };
}
export const deposits: readonly Row[] = [
  deposit(1, "OBSERVED"),
  deposit(2, "CONFIRMING"),
  deposit(3, "KYT_PENDING"),
  deposit(4, "COMPLIANCE_HOLD", { feeAmount: "2.00", returnedAmount: "28.00" }),
  deposit(5, "RETURNING"),
  deposit(6, "AVAILABLE", { actualAmount: "100.00", actualCurrency: "USD" }),
  deposit(7, "RETURNED", {
    feeAmount: "2.00",
    returnedAmount: "98.00",
    failureReasonCode: "DEPOSIT_RETURNED",
  }),
  deposit(8, "REVERSED", { failureReasonCode: "DEPOSIT_REVERSED" }),
];

const conversion = {
  transactionType: "CONVERT",
  displayStatus: "COMPLETED",
  detailStatus: "FILLED",
  rail: "INTERNAL",
  completedAt: ended,
};
export const conversions: readonly Row[] = [
  {
    ...conversion,
    transactionId: "C1",
    requestedAmount: "1000.00",
    requestedCurrency: "USD",
    actualAmount: "998.003992",
    actualCurrency: "USDT",
    feeAmount: "0.000000",
    feeCurrency: "USDT",
    createdAt: at(120),
    rate: "1.002",
  },
  {
    ...conversion,
    transactionId: "C2",
    requestedAmount: "200.000000",
    requestedCurrency: "USDT",
    actualAmount: "199.40",
    actualCurrency: "USD",
    feeAmount: "0.40",
    feeCurrency: "USD",
    createdAt: at(121),
    rate: "0.999",
  },
];

/** Newest first, as the server sorts it. */
export const everyRow: readonly Row[] = [
  ...orders.map(recordOf),
  ...deposits,
  ...conversions,
].reverse();

/** What the export of the server would look like, with a heading in the language asked for. */
export const fileOf = (rows: readonly Row[], heading: string) =>
  `\u{feff}${[heading, ...rows.map((row) => row.transactionId)].map((text) => `"${text}"\r\n`).join("")}`;
