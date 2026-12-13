import {
  type auditLog,
  auditResource,
  requireShape,
  tradeAction,
  tradeSubject,
} from "@lpmm/contracts/operations";
import { validID } from "@lpmm/contracts/session";
import { type Clock, toUTC } from "./filterTime";
import type { PageMark } from "./Remote";

export type Scope = "operations" | "configuration" | "trading";
export type Filters = {
  actor: string;
  party?: string;
  action: string;
  resourceId: string;
  from: string;
  until: string;
};
const sections = new Set([
  "parties",
  "settings",
  "prices",
  "risk",
  "pairs",
  "positions",
  "dictionaries",
  "externals",
  "accounts",
  "recipients",
  "controls",
  "venues",
  "registry",
  "beneficiaries",
]);
export function auditQuery(scope: Scope, form: Filters, clock: Clock) {
  const query: Record<string, string> = { scope };
  for (const field of ["actor", "action", "resourceId", "party"] as const) {
    const value = form[field]?.trim();
    if (!value) continue;
    if (scope === "trading") {
      if (
        field === "actor" || field === "party"
          ? !tradeSubject.test(value)
          : field === "action"
            ? !tradeAction.test(value)
            : !validID(value)
      )
        return;
    } else if (
      field === "party" ||
      !(field === "resourceId" ? auditResource.test(value) : validID(value))
    )
      return;
    query[field] = value;
  }
  for (const field of ["from", "until"] as const) {
    if (!form[field]) continue;
    const stamp = toUTC(clock, form[field]);
    if (!stamp) return;
    query[field] = stamp;
  }
  if (query.from && query.until && query.from >= query.until) return;
  return query;
}
export function checkAudit(data: ReturnType<typeof auditLog>, query: Record<string, string>) {
  let previous = data.asOf;
  for (const row of data.items) {
    requireShape(row.at <= previous);
    previous = row.at;
    requireShape("trade" in row === (query.scope === "trading"));
    requireShape(!query.party || ("trade" in row && row.trade.party === query.party));
    if (query.scope === "configuration")
      requireShape(
        sections.has(row.section) &&
          row.kind !== "BANK_REVEAL" &&
          row.result === "SUCCESS" &&
          !!row.operationId &&
          !!row.actor &&
          !!row.resourceId &&
          !!row.reason.trim(),
      );
    requireShape(!query.actor || row.actor === query.actor);
    requireShape(!query.action || row.kind === query.action);
    requireShape(
      !query.resourceId ||
        row.resourceId === query.resourceId ||
        ("trade" in row && row.trade.adjustment?.parentId === query.resourceId),
    );
    requireShape(!query.from || row.at >= query.from);
    requireShape(!query.until || row.at < query.until);
  }
}
// Time is a non-strict boundary. Several commands can have the same millisecond.
// Trade attempts have distinct event IDs, even for identical refusals.
// In the operations view repeated attempts (including anonymous ones) are distinct.
export function auditMark(
  data: ReturnType<typeof auditLog>,
  scope: Scope,
  history: readonly PageMark<string>[],
): PageMark<string> {
  const first = data.items[0],
    prior = history.at(-1);
  requireShape(!!first || !data.nextCursor);
  if (prior && first) {
    const boundary = prior.groups?.get("oldest");
    requireShape(!!boundary && first.at <= boundary);
  }
  const ids =
    scope === "configuration"
      ? data.items.map((row) => JSON.stringify([row.actor, row.operationId, row.resourceId]))
      : data.items.flatMap((row) => ("trade" in row ? [row.trade.eventId] : []));
  requireShape(new Set(ids).size === ids.length);
  return {
    snapshot: data.asOf,
    ids,
    groups: new Map([["oldest", data.items.at(-1)?.at ?? data.asOf]]),
  };
}
