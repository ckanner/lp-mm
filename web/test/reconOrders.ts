import raw from "./fixtures/reconboard.json" with { type: "json" };
import { bothKeys } from "./positionTrace";
import { batches, brief, selected } from "./reconExamples";

export const originalBatch = {
  ...batches,
  items: [
    {
      ...brief,
      asOf: `${raw.full.asOf.slice(0, 23)}Z`,
      findingCount: "1",
      checks: [{ code: "RECON-02", state: "ALERT", count: "1" }],
    },
  ],
};

// The original B-1 view has already been read when a newer B-2 becomes
// visible. Opening the current chain must not change the return target.
export const currentClock = {
  asOf: "2026-12-13T00:00:01.000Z",
  serverTime: "2026-12-13T00:00:01.000Z",
  expiresAt: "2026-12-13T00:01:01.000Z",
};
export function currentFxOrder() {
  return {
    ...bothKeys(),
    ...currentClock,
    batch: {
      ...brief,
      id: "B-2",
      asOf: "2026-12-13T00:00:00.500Z",
      checks: [{ code: "RECON-02", state: "MATCH", count: "12" }],
      cursors: [],
      findings: [],
      summaryOnly: true,
    },
  };
}

// The same spot order read after its fee discrepancy was reported.
const posted = {
  fillId: "fill-8",
  price: "100",
  quantity: "0.08",
  at: "2026-12-12T19:14:14.238Z",
};
const checkedAt = "2026-12-12T19:15:00.000Z";
export const spotCase = {
  asOf: currentClock.asOf,
  revision: "3",
  externalId: "H-1",
  venue: "alpha",
  account: "demo",
  clientId: "H-1111111111111111111111111111111111",
  pair: "BTC/USDT",
  side: "BUY",
  requested: "0.3",
  confirmed: "0.08",
  held: "0.22",
  released: "0",
  sendable: null,
  state: "UNVERIFIED",
  lastEvent: checkedAt,
  checkedAt,
  proof: "check-8",
  reason: "等待核对场所手续费",
  fills: [{ ...posted, proof: "entry-8" }],
  preview: {
    remoteId: "remote-8",
    status: "PARTIAL",
    filled: "0.08",
    at: checkedAt,
    fills: [{ ...posted, fee: "0.018", feeAsset: "USDT", comparison: "DIFFERENT" }],
  },
};

// Match the original FX execution in traceFX. Resolve the order from
// the server tag, never the venue, symbol or local execution ordinal.
const facts: Record<string, string> = {
  FEE: "0.04",
  FEE_ASSET: "USD",
  ORDER_ID: `H-${"8".repeat(34)}`,
  PRICE: "1.119",
  FILLED: "400",
  SUM: "400",
  REMOTE_ID: "BR-8002",
  SIDE: "SELL",
  STATE: "PARTIAL",
  EXECUTED_US: "1797080343000000",
};
export function fxBoard(query: URLSearchParams, visible = true) {
  const items = raw.full.items.map((row) => {
    if (row.code !== "RECON-02") return row;
    const fill = row.reference === "H1/F1";
    const expected = row.field === "QUANTITY" ? (fill ? "400" : "1000") : facts[row.field];
    if (!expected) throw new Error(row.field);
    return {
      ...row,
      venue: row.venue && "BROKER",
      account: row.account && "broker-account",
      asset: "EUR/USD",
      orderKind: visible ? "FX" : undefined,
      reference: fill ? "H8002/F102" : "H8002",
      expected,
      observed: row.field === "FEE" ? "0.05" : expected,
    };
  });
  return selected({ ...raw.full, items }, query);
}
