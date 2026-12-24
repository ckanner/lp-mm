import * as wire from "@lpmm/contracts/operations";
import type { Access } from "@lpmm/session/identity";
import { distinct, exact } from "./Items";

export type Case = ReturnType<typeof wire.reviewCase>;
export type ReviewReceipt = ReturnType<typeof wire.reviewed>;
export type ArchivedCase = ReviewReceipt["current"];
export type Progress = (message: string) => void;
type Response = Case | ReviewReceipt;

export function checkCase(row: ArchivedCase, id: string) {
  wire.requireShape(!row.page && row.externalId === id);
  const requested = exact(row.requested, 18),
    confirmed = exact(row.confirmed, 18);
  wire.requireShape(confirmed + exact(row.held, 18) + exact(row.released, 18) === requested);
  verifyTotal(row.fills, confirmed);
  if ("resume" in row && row.resume)
    wire.requireShape(
      exact(row.held, 18) === 0n &&
        (row.resume.terminal === "FILLED") === (exact(row.released, 18) === 0n),
    );
  if ("preview" in row && row.preview) {
    const snapshot = row.preview;
    const filled = exact(snapshot.filled, 18);
    verifyTotal(snapshot.fills, filled);
    const posted = new Set(row.fills.map((f) => f.fillId));
    for (const f of snapshot.fills)
      wire.requireShape((f.comparison !== "NEW") === posted.has(f.fillId));
    // Check each source independently. Contradictions between a valid source
    // and the posted history must remain visible to the operator.
    switch (snapshot.status) {
      case "ACCEPTED":
      case "REJECTED":
        wire.requireShape(filled === 0n);
        break;
      case "FILLED":
        wire.requireShape(filled === requested);
        break;
      case "CANCELED":
        wire.requireShape(filled < requested);
        break;
      case "PARTIAL":
        wire.requireShape(filled > 0n && filled < requested);
        break;
    }
  }
  if (row.state === "UNVERIFIED" || exact(row.held, 18) > 0n)
    wire.requireShape(row.sendable === null || exact(row.sendable, 18) === 0n);
}
function verifyTotal(fills: readonly { fillId: string; quantity: string }[], total: bigint) {
  distinct(fills.map((fill) => fill.fillId));
  wire.requireShape(fills.reduce((n, fill) => n + exact(fill.quantity, 18), 0n) === total);
}

// A request is pinned to this login and authorization revision. A revoked
// read or an aborted component must never release an in-flight operation.
export function reviewReader(access: Access, signal: AbortSignal, progress?: Progress) {
  const scope = JSON.stringify(access.profile);
  function active() {
    signal.throwIfAborted();
    wire.requireShape(
      JSON.stringify(access.profile) === scope && Date.parse(access.profile.expiresAt) > Date.now(),
    );
  }
  async function get<T>(path: string, decode: wire.Decoder<T>, cursor = "") {
    active();
    const query = new URLSearchParams();
    if (cursor) query.set("cursor", cursor);
    const reply = await access.request(path, { signal, query });
    active();
    if (reply.status !== 200)
      checkDelivery(reply.status, wire.read(wire.issue, reply.body).code, true);
    wire.requireShape(reply.status === 200);
    return wire.read(decode, reply.body);
  }
  async function collect<T extends Response>(first: T, path: string, decode: wire.Decoder<T>) {
    active();
    const row = record(first);
    let page = row.page;
    if (!page) return first;
    wire.requireShape(page.offset === 0);
    const key = header(first),
      booked = [...row.fills];
    const preview = observation(row),
      observed = preview ? [...preview.fills] : [];
    let asOf = row.asOf;
    while (page.nextCursor) {
      progress?.(
        `已入账 ${booked.length} / ${page.bookedCount} 笔，待核查 ${observed.length} / ${page.previewCount} 笔`,
      );
      const next = await get(path, decode, page.nextCursor);
      const part = record(next);
      wire.requireShape(part.page !== undefined && part.page.offset === page.offset + page.take);
      wire.requireShape(part.asOf >= asOf && header(next) === key);
      asOf = part.asOf;
      page = part.page;
      booked.push(...part.fills);
      const evidence = observation(part);
      if (evidence) observed.push(...evidence.fills);
    }
    // Validate the assembled object, not a second oversized wire string.
    // The first live timestamp is the start of this observation.
    const { page: _page, ...rest } = row;
    const joined = {
      ...rest,
      fills: booked,
      ...(preview && { preview: { ...preview, fills: observed } }),
    };
    return decode("current" in first ? { ...first, current: joined } : joined);
  }
  return {
    async live(id: string) {
      const path = `/external-orders/${id}/review`;
      const first = await get(path, wire.reviewCase);
      wire.requireShape(first.externalId === id);
      const result = await collect(first, path, wire.reviewCase);
      checkCase(result, id);
      return result;
    },
    async archive(first: ReviewReceipt) {
      const receipt = await collect(first, `/operations/${first.operationId}`, wire.reviewed);
      checkCase(receipt.current, receipt.audit.resourceId);
      return receipt;
    },
  };
}
export class ReviewReadIssue extends Error {}

// Delivery failures can occur after the write has committed. They cannot
// disprove the original intent, even on the first response to a POST.
export function checkDelivery(status: number, code: string, reading: boolean) {
  if (status === 422 && code === "REPORT_TOO_LARGE")
    throw new ReviewReadIssue(
      "单条记录过长，无法完整展示。请联系有权人员按原号人工核查，请勿换号重提。",
    );
  if (reading && status === 409 && code === "VERSION_CONFLICT")
    throw new ReviewReadIssue("外单或查证凭据已变化，请按原号重新读取全部明细。");
}

function record(data: Response) {
  return "current" in data ? data.current : data;
}
export function observation(row: ArchivedCase) {
  return "preview" in row ? row.preview : null;
}

// The same receipt can arrive first as a Go struct and later from JSONB,
// with different property order. Include all immutable fields by name.
function header(data: Response) {
  const row = record(data),
    preview = observation(row);
  const { page, asOf, fills: _fills, ...details } = row;
  wire.requireShape(page !== undefined);
  const fields = {
    ...details,
    preview: preview && { ...preview, fills: undefined },
    source: page.source,
    snapshot: page.snapshot,
    booked: page.bookedCount,
    observed: page.previewCount,
    ...("current" in data && {
      asOf,
      operationId: data.operationId,
      status: data.status,
      receiptRevision: data.revision,
      audit: data.audit,
    }),
  };
  return JSON.stringify(fields, (_, item) =>
    item && typeof item === "object"
      ? Object.fromEntries(
          Object.keys(item)
            .sort()
            .map((key) => [key, item[key]]),
        )
      : item,
  );
}
