export const now = "2026-12-12T13:00:00.000Z";
export const later = "2026-12-12T13:00:10.000Z";
export const stamp = () => ({
  serverTime: new Date().toISOString(),
  expiresAt: new Date(Date.now() + 90000).toISOString(),
});
export const running = {
  commandId: "",
  revision: "6",
  phase: "RUNNING",
  requestedAt: "",
  scope: "ALL",
  required: ["A", "B"],
  nodes: ["A", "B"].map((id) => ({ id, state: "RUNNING", at: "" })),
};
export const halt = (commandId: string, stopped = true) => ({
  ...running,
  commandId,
  requestedAt: now,
  phase: stopped ? "STOPPED" : "STOPPING",
  revision: stopped ? "9" : "8",
  nodes: [
    { id: "A", state: "STOPPED", at: later },
    { id: "B", state: stopped ? "STOPPED" : "PENDING", at: stopped ? later : "" },
  ],
});
export const ladder = (pair = "BTC/USDT") => ({
  pair,
  source: "聚合参考盘",
  serial: "MKT-71",
  ...stamp(),
  manualAllowed: true,
  maxDeviationBps: "8",
  buy: [
    { quantity: "0.10", price: "70065.00", indicative: "70090.00" },
    { quantity: "0.25", price: "70070.00", indicative: "70095.00" },
    { quantity: "0.50", price: "70080.00", indicative: "70105.00" },
  ],
  sell: [
    { quantity: "0.10", price: "70042.00", indicative: "70012.00" },
    { quantity: "0.25", price: "70034.00", indicative: "70011.00" },
    { quantity: "0.50", price: "70030.00", indicative: "70010.00" },
  ],
});
export const position = {
  pair: "BTC/USDT",
  net: "-0.3",
  band: "0.2",
  pending: "0.1",
  side: "BUY",
  sendable: "0.0",
  averagePrice: "70030.00",
  realized: "-2",
  unrealized: "0.5",
  limit: "12",
  reason: "UNVERIFIED",
  externalOrderId: "E-108",
  since: now,
};
export const risk = () => {
  const { serverTime, expiresAt } = stamp();
  return {
    revision: "8",
    asOf: serverTime,
    serverTime,
    expiresAt,
    aggregate: { asset: "USDT", exposure: "25600.00", limit: "5000000.00", combined: "26100.00" },
    positions: [
      { ...position, since: serverTime },
      {
        ...position,
        pair: "ETH/USDT",
        pending: "0",
        reason: "WAITING",
        since: serverTime,
        dueAt: expiresAt,
        externalOrderId: undefined,
      },
    ],
    // 0 + 8 + 0 - 0.06 - 1.24 = 6.70. The broker is deliberately not connected.
    balances: [
      {
        asset: "BTC",
        net: "6.70",
        bank: "0",
        venue: "8",
        margin: "1.24",
        custody: "0",
        client: "-0.06",
      },
    ],
  };
};
