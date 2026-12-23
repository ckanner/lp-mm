import sample from "./fixtures/operations.json" with { type: "json" };
import { fxTrace } from "./traceFX";

// The original deadline predates sending. Neither depends on the latest alert.
export function positionRisk(order = "H-8002", alert = "") {
  return {
    ...sample.risk,
    halted: false,
    differences: [],
    alerts: alert
      ? [
          {
            id: "AL-9",
            source: "EUR/USD",
            text: "待核实",
            since: "2026-12-12T12:59:03.000Z",
            reference: alert,
          },
        ]
      : [],
    positions: [
      {
        pair: "EUR/USD",
        net: "600",
        pending: "600",
        side: "SELL",
        sendable: "0",
        band: "500",
        limit: "50000",
        averagePrice: "1.119",
        realized: "0",
        unrealized: "0",
        reason: "UNVERIFIED",
        externalOrderId: order,
        dueAt: "2026-12-12T12:59:00.000Z",
        since: "2026-12-12T12:59:01.000Z",
      },
    ],
    balances: [
      {
        asset: "EUR",
        net: "600",
        bank: null,
        venue: null,
        broker: "-400",
        margin: null,
        custody: null,
        client: "1000",
      },
    ],
  };
}
export const positionTrace = { ...fxTrace(true), entries: [] };

// The same chain contains both an FX order and a spot fill named H-8002.
export function bothKeys() {
  const report = structuredClone(positionTrace);
  const spot = report.legs.find((leg) => leg.type === "SPOT")?.external[0]?.fills[0];
  if (!spot) throw new Error("缺少现货成交样本");
  for (const item of report.evidence) if (item.source === spot.fillId) item.source = "H-8002";
  spot.fillId = "H-8002";
  return report;
}

// A different customer's spot fill happens to have the same key as an
// unrelated risk order. The generic trace endpoint can legitimately find it.
export const sameKeyTrace = {
  ...sample.trace,
  batch: null,
  legs: sample.trace.legs.map((leg) => ({
    ...leg,
    external: leg.external.map((order) => ({
      ...order,
      fills: order.fills.map((fill) => ({ ...fill, fillId: "H-8002" })),
    })),
  })),
  entries: [],
  evidence: [{ id: "V-418", source: "H-8002", asset: "BTC", amount: "0.04" }],
};
