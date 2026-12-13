import raw from "./fixtures/reconboard.json" with { type: "json" };
export const grants = [
  "RECON_READ",
  "RECON_BANK",
  "RECON_VERIFY",
  "OPS_ALL_PARTIES",
  "OPS_ALL_ACCOUNTS",
];
export const brief = {
  id: "B-1",
  entity: "issuer",
  zone: raw.missing.zone,
  owner: "finance",
  asOf: `${raw.missing.asOf.slice(0, 23)}Z`,
  checks: [],
  findingCount: "0",
};
export const batches = { asOf: "2026-12-13T00:00:00.000Z", nextCursor: "", items: [brief] };
export const context = { asOf: batches.asOf, zone: "UTC", entity: "issuer", revision: "3" };
export const proof = "bank-evidence",
  reason = "银行对照余额",
  operationId = "req-23";
export const layer = { view: "layer" } as const;
export function bankReceipt(operationId: string, actor = "OP-1", amount = "2") {
  return {
    operationId,
    status: "APPLIED",
    revision: "5",
    audit: {
      section: "reconciliations",
      resourceId: "K-1-1",
      kind: "RECON_BANK",
      oldValue: "",
      newValue: amount,
      currency: "USD",
      version: "1",
      actor,
      effectiveAt: batches.asOf,
      reason,
      operationId,
    },
  };
}
export function explained(operationId: string, actor = "OP-1") {
  const result = bankReceipt(operationId, actor);
  return {
    ...result,
    audit: { ...result.audit, kind: "RECON_VERIFY", oldValue: "OPEN", newValue: "VERIFIED" },
  };
}
type Data = typeof raw.missing | typeof raw.matchedZero | typeof raw.full | typeof raw.verified;
export function selected(data: Data, query: URLSearchParams) {
  const { view, asset, layer, cursor } = Object.fromEntries(query);
  const items = data.items.filter(
    (x) =>
      (!asset || x.asset === asset) &&
      (!layer || x.layer === layer) &&
      (view !== "issues" || x.severity !== "NONE"),
  );
  if (view === "issues") items.sort((a, b) => a.severity.localeCompare(b.severity));
  if (view === "currency")
    items.sort((a, b) => (a.asset < b.asset ? -1 : a.asset > b.asset ? 1 : 0));
  const begin = cursor ? 50 : 0;
  return {
    ...data,
    items: items.slice(begin, begin + 50),
    nextCursor: items.length > 50 && !cursor ? "cursor.50" : "",
  };
}

// Build the companion legacy report for a fully captured board.
export function report(
  summary: Omit<typeof brief, "checks"> & {
    checks: { code: string; state: string; count: string }[];
  },
  board: Data,
) {
  return {
    ...summary,
    cursors: [],
    findings: board.items
      .filter((row) => row.severity === "RED")
      .map((finding) => ({
        id: finding.id,
        batch: summary.id,
        code: finding.code,
        asset: finding.asset,
        source: finding.venue,
        reference: finding.reference,
        expected: finding.expected,
        observed: finding.observed,
        difference: finding.difference,
        reason: finding.reason,
        version: finding.version,
        proof: "",
        owner: summary.owner,
        state: "OPEN",
        notes: [],
      })),
  };
}
