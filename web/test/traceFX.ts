import sample from "./fixtures/operations.json" with { type: "json" };
import { longFill } from "./traceReferences";

// A 48-character broker execution id is namespaced by its UTC day.
// The venue fill can use the full 128-character reference grammar.
export const executionKey = `20261212-${"F.01".padEnd(48, "A")}`;
const at = "2026-12-12T12:59:03.000Z";
const spot = {
  id: "H-7016",
  revision: "3",
  venue: "SPOT-A",
  side: "BUY",
  state: "UNVERIFIED",
  requested: "0.012",
  confirmed: "0.004",
  held: "0.008",
  lastEvent: at,
  fills: [{ fillId: longFill, quantity: "0.004", price: "55945", at, proof: "FIX-81" }],
};
export const spotReview = {
  ...sample.reviewCase,
  requested: spot.requested,
  confirmed: spot.confirmed,
  held: spot.held,
  lastEvent: at,
  fills: spot.fills,
  preview: {
    remoteId: "remote-7016",
    status: "PARTIAL",
    filled: "0.004",
    at,
    fills: [
      {
        fillId: longFill,
        quantity: "0.004",
        price: "55945",
        at,
        fee: "0",
        feeAsset: "",
        comparison: "SAME",
      },
    ],
  },
};
const broker = {
  id: "H-8002",
  revision: "42",
  venue: "BROKER",
  side: "SELL",
  state: "OPEN",
  requested: "1000",
  confirmed: "400",
  held: "600",
  lastEvent: at,
};
const entries = [
  {
    id: "J-101",
    source: "O2088",
    asset: "BTC",
    amount: "0.012",
    debit: "inventory",
    credit: "customer",
  },
  {
    id: "J-101-3",
    source: "O2088",
    asset: "EUR",
    amount: "600",
    debit: "customer",
    credit: "trading",
  },
  {
    id: "J-102",
    source: executionKey,
    asset: "EUR",
    amount: "400",
    debit: "trading",
    credit: "position",
  },
  {
    id: "J-102-3",
    source: executionKey,
    asset: "USD",
    amount: "447.6",
    debit: "position",
    credit: "trading",
  },
  {
    id: "J-102-5",
    source: executionKey,
    asset: "USD",
    amount: "0.04",
    debit: "expense",
    credit: "position",
  },
  {
    id: "J-103",
    source: longFill,
    asset: "BTC",
    amount: "0.004",
    debit: "spot",
    credit: "inventory",
  },
  {
    id: "J-103-3",
    source: longFill,
    asset: "USDT",
    amount: "223.78",
    debit: "inventory",
    credit: "spot",
  },
];
const evidence = [
  { id: "V-102", source: executionKey, asset: "EUR", amount: "400" },
  { id: "V-103", source: longFill, asset: "BTC", amount: "0.004" },
];

export function fxTrace(unresolved = false, proof = "FIX-41") {
  const order = unresolved
    ? { ...broker, revision: "43", state: "UNVERIFIED", lastEvent: "2026-12-12T12:59:55.000Z" }
    : broker;
  return {
    ...sample.trace,
    revision: unresolved ? "5" : "4",
    orderId: "O2088",
    quantity: "0.012",
    pair: "BTC/EUR",
    price: "50000",
    amount: "600",
    legs: [
      {
        id: "L-2088-ANCHOR",
        type: "ANCHOR",
        pair: "USDT/USD",
        quantity: "671.34",
        price: "1",
        external: [],
      },
      {
        id: "L-2088-FX",
        type: "FX",
        pair: "EUR/USD",
        quantity: "600",
        price: "1.119",
        external: [
          {
            ...order,
            fills: [{ fillId: executionKey, quantity: "400", price: "1.119", at, proof }],
          },
        ],
      },
      {
        id: "L-2088-SPOT",
        type: "SPOT",
        pair: "BTC/USDT",
        quantity: "0.012",
        price: "55945",
        external: [spot],
      },
    ],
    entries,
    evidence,
    batch: null,
  };
}
