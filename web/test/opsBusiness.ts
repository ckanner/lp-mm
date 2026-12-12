import sample from "./fixtures/operations.json" with { type: "json" };
export const wide = ["OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"];
export const business = [
  ...wide,
  "RISK_READ",
  "RECON_READ",
  "EXTERNAL_READ",
  "CASH_READ",
  "SETTLEMENT_READ",
  "CASH_REGISTER",
  "CASH_REVERSE",
  "EXTERNAL_REVIEW",
  "RECON_FOLLOWUP",
  "SETTLEMENT_ALLOCATE",
];
export const unbooked = {
  ...sample.cashPage,
  sources: sample.cashPage.sources.map((row) => ({ ...row, related: "", correction: "" })),
  journal: [],
};
export const reversed = {
  ...sample.cashPage,
  journal: [
    ...sample.cashPage.journal,
    {
      ...sample.posted.journal,
      id: "J-CASH-84",
      reverses: "J-CASH-83",
      operationId: "rev-1",
      proof: "COR-44",
      debit: "UNCLAIMED",
      credit: "BANK-HK",
      version: "2",
    },
  ],
};
export const closedReview = {
  ...sample.reviewCase,
  state: "CANCELLED",
  held: "0",
  released: "0.06",
  checkedAt: sample.risk.asOf,
  sendable: "0",
  lastEvent: null,
  fills: sample.reviewCase.fills.map((item) => ({ ...item, proof: "" })),
};
export const allocatedBook = {
  ...sample.obligation,
  state: "DELIVERY",
  version: "4",
  incoming: { ...sample.obligation.incoming, settled: "7009.00", open: "0" },
  sources: sample.obligation.sources.map((row) => ({ ...row, remaining: "0", maximum: "0" })),
};
export const freshRisk = {
  ...sample.risk,
  positions: sample.risk.positions.map((row) => ({
    ...row,
    reason: "WAITING",
    sendable: "0",
    dueAt: sample.risk.expiresAt,
    externalOrderId: "",
  })),
};
export const scopedTrace = {
  ...sample.trace,
  batch: null,
  entries: [],
  evidence: [],
  legs: sample.trace.legs.map((row) => ({ ...row, external: [] })),
};
