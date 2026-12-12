import { type auditLog, auditResource, requireShape } from "@lpmm/contracts/operations";
import { validID } from "@lpmm/contracts/session";
import type { businessTime } from "@lpmm/ui/BusinessTime";

type Clock = ReturnType<typeof businessTime>;
export type Scope = "operations" | "configuration";
export type Filters = {
  actor: string;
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
const day = 86400000;

// Resolve the wall clock on both sides of an offset change. A gap has no
// candidate and a repeated minute has two. Never silently pick either side.
export function toUTC(clock: Clock, value: string) {
  if (!/^[1-9]\d{3}-\d{2}-\d{2}T\d{2}:\d{2}$/.test(value)) return;
  const iso = `${value}:00.000Z`;
  const nominal = Date.parse(iso);
  if (!Number.isFinite(nominal) || new Date(nominal).toISOString() !== iso) return;
  const wall = (ms: number) =>
    `${clock.at(new Date(ms).toISOString()).slice(0, 23).replace(" ", "T")}Z`;
  const matches = new Set<string>();
  for (const probe of [nominal - day, nominal, nominal + day]) {
    const delta = Date.parse(wall(probe)) - probe;
    if (!Number.isFinite(delta)) continue;
    const candidate = nominal - delta;
    if (wall(candidate) === iso) matches.add(new Date(candidate).toISOString());
  }
  return matches.size === 1 ? [...matches][0] : undefined;
}

export function auditQuery(scope: Scope, form: Filters, clock: Clock) {
  const query: Record<string, string> = { scope };
  for (const field of ["actor", "action", "resourceId"] as const) {
    const value = form[field].trim();
    if (!value) continue;
    if (!(field === "resourceId" ? auditResource.test(value) : validID(value))) return;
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
    requireShape(!query.resourceId || row.resourceId === query.resourceId);
    requireShape(!query.from || row.at >= query.from);
    requireShape(!query.until || row.at < query.until);
  }
}
