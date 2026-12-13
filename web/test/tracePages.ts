import example from "./fixtures/operations.json" with { type: "json" };

export const cursorFor = (next: number) => `T.F1.${next}.${"b".repeat(64)}`;
const { trace } = example;
function required<T>(value: T | undefined) {
  if (value === undefined) throw new Error("缺少演练外单或成交");
  return value;
}
const spot = required(trace.legs[0]);
const order = required(spot.external[0]);
const fill = required(order.fills[0]);
export const execution = (fillId: string) => ({ ...fill, fillId, quantity: "0.02" });
export const firstOrder = { ...order, fills: [execution("E-418")] };
export const continued = { ...order, fills: [execution("E-419")] };
export const noFills = { ...order, id: "H-7017", confirmed: "0", held: "0.10", fills: [] };
export const other = {
  ...order,
  venue: "FX-B",
  id: "H-7018",
  fills: [execution("E-420")],
  confirmed: "0.02",
  held: "0.08",
};

export const summary = { ...trace.batch, summaryOnly: true, cursors: [], findings: [] };
export function windowOf(offset: number, take: number) {
  return {
    snapshot: "a".repeat(64),
    total: 6,
    orderCount: 3,
    fillCount: 3,
    entryCount: 1,
    evidenceCount: 1,
    offset,
    take,
    nextCursor: offset + take < 6 ? cursorFor(offset + take) : "",
  };
}
export function legsOf(orders: (typeof order)[], fx: (typeof order)[] = []) {
  return [
    { ...spot, external: orders },
    { ...spot, id: "L-2088-FX", type: "FX", pair: "USDT/USD", external: fx },
  ];
}
// Windows straddle a partial order, an order without fills, two legs,
// an entry and finally the only voucher. The cursor digest is opaque.
export function tracePages() {
  const head = { ...trace, batch: summary, entries: [], evidence: [] };
  const next = {
    ...head,
    revision: "5",
    asOf: "2026-12-12T13:00:01.000Z",
    serverTime: "2026-12-12T13:00:01.000Z",
    expiresAt: "2026-12-12T13:01:01.000Z",
  };
  return [
    { ...head, legs: legsOf([firstOrder]), page: windowOf(0, 1) },
    { ...next, legs: legsOf([continued, noFills]), page: windowOf(1, 2) },
    {
      ...next,
      revision: "6",
      legs: legsOf([], [other]),
      entries: trace.entries,
      page: windowOf(3, 2),
    },
    { ...next, revision: "7", legs: legsOf([]), evidence: trace.evidence, page: windowOf(5, 1) },
  ] as const;
}
