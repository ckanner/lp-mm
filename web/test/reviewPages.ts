import sample from "./fixtures/operations.json" with { type: "json" };

export const externalId = sample.reviewCase.externalId;
export const reviewPath = `/external-orders/${externalId}/review`;
export const externalScope = [
  "OPS_ALL_PARTIES",
  "OPS_ALL_ACCOUNTS",
  "EXTERNAL_READ",
  "EXTERNAL_REVIEW",
];
export const reviewReason = "核对完整的场所记录及未决部分";
export const time = "2026-12-12T13:01:00.000Z";
export const later = "2026-12-12T13:01:00.100Z";

export function required<T>(value: T | undefined | null): T {
  if (value == null) throw Error("缺少本轮外单样例");
  return value;
}

// One synthetic fill is one unit at scale 5. The order is 10,000 units.
// Retain different orders on the posted and external streams, so a per-page
// zip would misclassify genuinely matching trades.
const quantity = (units: number) =>
  units ? `0.${String(units).padStart(5, "0").replace(/0+$/, "")}` : "0";
function fill(index: number) {
  return {
    fillId: `E-${String(index + 1).padStart(4, "0")}-${"X".repeat(52)}`,
    quantity: "0.00001",
    price: "70000",
    at: "2026-12-12T12:59:00.000Z",
  };
}
export function largeOrder(booked: number, observed: number | null, conflict = -1) {
  const { reviewCase: sampleCase } = sample;
  const confirmed = quantity(booked);
  const preview =
    observed === null
      ? null
      : {
          ...sampleCase.preview,
          status: observed ? "PARTIAL" : "ACCEPTED",
          filled: quantity(observed),
          fills: Array.from({ length: observed }, (_, i) => ({
            ...fill(i),
            comparison: i >= booked ? "NEW" : i === conflict ? "DIFFERENT" : "SAME",
            price: i === conflict ? "69999" : "70000",
            fee: "0",
            feeAsset: "",
          })),
        };
  return {
    ...sampleCase,
    confirmed,
    held: quantity(10000 - booked),
    requested: "0.1",
    released: "0",
    asOf: time,
    state: preview ? "UNVERIFIED" : "OPEN",
    revision: preview ? "3" : "4",
    proof: preview ? sampleCase.proof : "",
    checkedAt: preview ? sampleCase.checkedAt : null,
    preview,
    fills: Array.from({ length: booked }, (_, i) => ({ ...fill(booked - 1 - i), proof: "P-01" })),
  };
}
type Order = ReturnType<typeof largeOrder>;
// Previously posted trades keep their first proof. A quarantined report
// contributes no additional fills, even if its cumulative quantity grows.
export function afterReview(before: Order) {
  const incoming = required(before.preview).fills;
  const conflict = incoming.some((f) => f.comparison === "DIFFERENT");
  const booked = new Map(before.fills.map((f) => [f.fillId, f.proof]));
  const row = largeOrder(conflict ? booked.size : incoming.length, null);
  row.fills.forEach((f) => {
    f.proof = booked.get(f.fillId) ?? before.proof;
  });
  row.reason = conflict ? "FILL_CONFLICT" : "CONFIRMED";
  if (conflict) row.state = "UNVERIFIED";
  return row;
}
export function part(row: Order, offset: number, source: "LIVE" | "RECEIPT" = "LIVE", width = 50) {
  const bookedCount = row.fills.length,
    previewCount = row.preview?.fills.length ?? 0;
  const count = Math.max(bookedCount, previewCount);
  const take = Math.min(width, count - offset);
  const end = offset + take;
  const nextCursor = end === count ? "" : `${source[0]}.F1.${end}.${"c".repeat(64)}`;
  return {
    ...row,
    fills: row.fills.slice(offset, end),
    preview: row.preview && { ...row.preview, fills: row.preview.fills.slice(offset, end) },
    page: { source, snapshot: "a".repeat(64), offset, take, bookedCount, previewCount, nextCursor },
  };
}
export function archive(row: Order, offset: number, operationId: string, actor = "OP-1") {
  return {
    ...sample.reviewed,
    operationId,
    status: "APPLIED",
    audit: {
      ...sample.reviewed.audit,
      version: row.revision,
      actor,
      operationId,
      reason: reviewReason,
      newValue: row.state,
    },
    current: part(row, offset, "RECEIPT"),
  };
}
