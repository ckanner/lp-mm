import sample from "./fixtures/operations.json" with { type: "json" };
import { cursorFor, execution, firstOrder } from "./tracePages";

export const longFill = "X1.-_/..//:".padEnd(128, "a");
export const longVoucher = "V-live:3/".padEnd(128, "v");
// The requested fill is the last of 400. Its matching entry and
// voucher arrive only after that order's final page.
export function referencePages() {
  const leg = sample.trace.legs[0],
    entry = sample.trace.entries[0];
  if (!leg || !entry) throw new Error("缺少穿透交易腿或分录");
  const fills = Array.from({ length: 400 }, (_, i) => ({
    ...execution(i === 399 ? longFill : `E-${i}`),
    quantity: "0.0001",
    proof: i === 399 ? longVoucher : `V-${i}-`.padEnd(100, "P"),
  }));
  return [0, 200, 400].map((offset, n) => {
    const last = offset === 400;
    return {
      ...sample.trace,
      batch: null,
      revision: String(4 + n),
      legs: [
        {
          ...leg,
          external: last ? [] : [{ ...firstOrder, fills: fills.slice(offset, offset + 200) }],
        },
      ],
      entries: last
        ? [{ ...entry, id: "J-85", source: longFill, asset: "BTC", amount: "0.0001" }]
        : [],
      evidence: last ? [{ id: longVoucher, source: longFill, asset: "BTC", amount: "0.0001" }] : [],
      page: {
        snapshot: "c".repeat(64),
        offset,
        take: last ? 2 : 200,
        total: 402,
        orderCount: 1,
        fillCount: 400,
        entryCount: 1,
        evidenceCount: 1,
        nextCursor: last ? "" : cursorFor(offset + 200),
      },
    };
  });
}
