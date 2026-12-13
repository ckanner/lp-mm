import { requireShape } from "@lpmm/contracts/operations";
import * as w from "@lpmm/contracts/reconboard";
import { assetPattern } from "@lpmm/contracts/registry";
import type { Access } from "@lpmm/session/identity";
import { units } from "@lpmm/ui/Amount";
import { businessTime } from "@lpmm/ui/BusinessTime";
import { distinct, exact } from "./Items";
import { fiat, whole } from "./registry";

export type Filter = { view: "layer" | "currency" | "issues"; layer?: w.Layer; asset?: string };
export type Cut = { batch: string; entity: string; zone?: string; asOf?: string; owner?: string };
export function boardAccess(access: Access) {
  const { grants } = access.profile;
  return whole(access) && grants.includes("OPS_CONTEXT") && grants.includes("RECON_READ");
}
// The original UTC instant remains the command key. Display the batch's own
// business zone even when the current operator works in another zone.
export function batchTime(zone: string, stamp: string) {
  const local = businessTime(zone).at(stamp);
  return `${local.slice(0, 23)}${stamp.slice(23, 26)} ${zone}`;
}
export function validBank(value: string, asset: string) {
  return fiat.has(asset) && validBalance(value, asset === "JPY" ? 0 : 2);
}
function validBalance(value: string, scale: number) {
  const n = units(value.replace(/^-/, ""), scale);
  return n !== undefined && !(value.startsWith("-") && n === 0n);
}
export function compact(value: string) {
  return value.includes(".") ? value.replace(/0+$/, "").replace(/\.$/, "") : value;
}
function signedUnits(value: string) {
  const n = exact(value.replace(/^-/, ""), 18);
  return value.startsWith("-") ? -n : n;
}
const dimensions = ["count", "differences", "missing", "unexplained"] as const;
type Tally = Record<(typeof dimensions)[number], bigint>;
function total(items: readonly w.Summary[]) {
  const result = { count: 0n, differences: 0n, missing: 0n, unexplained: 0n };
  for (const row of items) for (const key of dimensions) result[key] += BigInt(row[key]);
  return result;
}
function state(stats: Tally): w.Summary["state"] {
  if (stats.differences) return "DIFFERENCE";
  if (stats.missing) return "UNKNOWN";
  return stats.count ? "MATCH" : "EMPTY";
}
function counts(page: w.Page) {
  const codes = Object.keys(w.checks) as w.Code[];
  requireShape(page.checks.length === codes.length && page.layers.length === w.layers.length);
  for (const [index, row] of page.checks.entries()) {
    requireShape(row.code !== "" && row.code === codes[index] && row.layer === w.checks[row.code]);
    const t = total([row]);
    requireShape(
      t.count >= t.differences + t.missing &&
        t.differences >= t.unexplained &&
        state(t) === row.state,
    );
  }
  for (const [index, row] of page.layers.entries()) {
    requireShape(!row.code && row.layer === w.layers[index]);
    const sums = total(page.checks.filter((r) => r.layer === row.layer));
    requireShape(dimensions.every((k) => row[k] === String(sums[k])) && state(sums) === row.state);
  }
  const all = total(page.layers);
  requireShape(page.state === state(all));
  const { count, missing } = total(page.checks.filter((r) => r.code === "RECON-09"));
  if (page.bankScope === "CAPTURED") requireShape(count > 0n);
  else if (page.bankScope === "NO_ENABLED_BANKS") requireShape(!count);
  else requireShape(count === 1n && missing === 1n);
  return all;
}
function bankRow(page: w.Page, row: w.Line) {
  if (page.bankScope !== "CAPTURED") {
    requireShape(
      row.field === "SCOPE" && row.reason === page.bankScope && !row.account && !row.asset,
    );
  } else {
    if (row.field === "MAPPING") {
      requireShape(row.reason === "UNMAPPED" && row.version === "0");
      if (!row.account) {
        // A live external account can lack an active ledger. Its balance
        // is unknown and its currency may come from a prior binding.
        requireShape(!row.expected && !!row.venue && !!row.reference);
      } else {
        // A historical unbound ledger can hold a non-fiat asset. Its
        // balance is evidence, never an editable bank observation.
        requireShape(assetPattern.test(row.asset) && validBalance(row.expected, 18));
      }
    } else {
      requireShape(row.field === "BALANCE" && row.reason !== "UNMAPPED");
      requireShape(validBank(row.expected, row.asset) && !!row.account);
    }
  }
  if (row.version === "0") {
    requireShape(
      row.state === "UNKNOWN" && !row.recordedBy && !row.recordedAt && !row.proof && !row.observed,
    );
  } else {
    requireShape(
      row.field === "BALANCE" &&
        validBank(row.observed, row.asset) &&
        row.recordedAt >= page.asOf &&
        !!row.recordedBy &&
        !!row.proof &&
        row.difference !== null,
    );
  }
}
export function acceptsPosting(row: w.Line) {
  return (
    row.layer === "EXTERNAL" &&
    row.difference !== null &&
    !(row.code === "RECON-03" && row.field === "FROZEN")
  );
}
const unknown = ["MISSING_EXTERNAL", "UNCONFIRMED", "NO_SNAPSHOT", "UNMAPPED"];
// Earlier cuts compare the currency total and carry no desk. A new
// per-desk row must agree on the ledger key and retain the instrument.
export function tradingDesk(row: w.Line) {
  if (row.code !== "RECON-05" || !row.account) return;
  requireShape(
    row.field === "TRADING" &&
      !row.venue &&
      row.reference === row.account &&
      row.asset.includes("/") &&
      row.reason === "DIFFERENCE" &&
      row.difference !== null,
  );
  return { ledgerKey: row.account, currency: row.asset.slice(0, row.asset.indexOf("/")) };
}

export function checkLine(page: w.Page, row: w.Line) {
  tradingDesk(row);
  requireShape(row.layer === w.checks[row.code] && !!row.field);
  const bank = row.code === "RECON-09",
    prefix = bank ? "K" : row.reason ? "D" : "M";
  const head = `${prefix}-${page.batch.slice(2)}-`;
  const suffix = row.id.slice(head.length);
  const placeholder = bank && row.field === "MAPPING" && !row.account;
  requireShape(
    row.id.startsWith(head) &&
      (row.field === "SCOPE"
        ? suffix === "0"
        : placeholder
          ? /^-[1-9]\d{0,18}$/.test(suffix)
          : /^[1-9]\d{0,18}$/.test(suffix)),
  );
  if (bank) bankRow(page, row);
  else requireShape(row.version !== "0" && !row.recordedAt && !row.recordedBy && !row.proof);
  requireShape((row.tolerance !== "") === (row.layer === "EXTERNAL"));
  if (w.orderIdentifier(row)) {
    requireShape(!!row.expected || !!row.observed);
    const reason = !row.expected
      ? "MISSING_INTERNAL"
      : !row.observed
        ? "MISSING_EXTERNAL"
        : row.expected === row.observed
          ? ""
          : "DIFFERENCE";
    requireShape(row.reason === reason);
  }
  if (row.verification)
    requireShape(
      row.severity === "RED" &&
        row.verification.at >= page.asOf &&
        (!row.verification.journalId || acceptsPosting(row)),
    );
  const unavailable = unknown.includes(row.reason),
    allowed = row.reason === "TOLERATED";
  if (unavailable) {
    requireShape(row.state === "UNKNOWN" && row.severity === "YELLOW" && row.difference === null);
    return;
  }
  if (!row.reason || allowed) requireShape(row.state === "MATCH" && row.severity === "NONE");
  else requireShape(row.state === "DIFFERENCE" && row.severity === "RED");
  if (!row.reason) requireShape(row.expected === row.observed);
  if (row.reason === "MISSING_INTERNAL") requireShape(!row.expected && !!row.observed);
  if (row.difference !== null) {
    const delta = signedUnits(row.difference);
    requireShape(delta === signedUnits(row.observed) - signedUnits(row.expected));
    const magnitude = delta < 0n ? -delta : delta;
    if (allowed || row.reason === "COMBINED_DIFFERENCE") {
      requireShape(row.tolerance !== "" && magnitude > 0n && magnitude <= exact(row.tolerance, 18));
      if (!allowed) requireShape(row.code === "RECON-03");
    } else if (row.reason) requireShape(magnitude > exact(row.tolerance || "0", 18));
  } else requireShape(!allowed && row.reason !== "COMBINED_DIFFERENCE");
}
function order(row: w.Line, view: Filter["view"]) {
  const priority = view === "issues" ? row.severity : "";
  const rank = w.layers.indexOf(row.layer);
  const key = view === "currency" ? [row.asset, rank] : [rank, row.asset];
  return [priority, ...key, row.code, row.id].join("\0");
}
export function checkBoard(page: w.Page, cut: Cut, filter: Filter, initial = true) {
  requireShape(page.entity === cut.entity && page.batch === cut.batch);
  if (cut.asOf)
    requireShape(
      page.zone === cut.zone &&
        page.owner === cut.owner &&
        Date.parse(page.asOf) === Date.parse(cut.asOf),
    );
  requireShape(
    /^(?:UTC|[A-Z][a-zA-Z_]+(?:\/[A-Za-z][A-Za-z0-9_+-]*){1,2})$/.test(page.zone) &&
      page.zone.length <= 64,
  );
  const clock = businessTime(page.zone);
  requireShape(clock.at(page.asOf).slice(0, 10) === page.day);
  const totals = counts(page);
  distinct(page.items.map((r) => r.id));
  let prior = "";
  for (const row of page.items) {
    requireShape(
      (!filter.asset || filter.asset === row.asset) &&
        (!filter.layer || filter.layer === row.layer),
    );
    if (filter.view === "issues") requireShape(row.severity !== "NONE");
    checkLine(page, row);
    const key = order(row, filter.view);
    requireShape(key > prior);
    prior = key;
  }
  for (const check of page.checks) {
    const rows = page.items.filter((r) => r.code === check.code);
    const red = rows.filter((r) => r.severity === "RED");
    const open = red.filter((r) => !r.verification);
    const yellow = rows.filter((r) => r.severity === "YELLOW");
    requireShape(
      BigInt(open.length) <= BigInt(check.unexplained) &&
        BigInt(red.length - open.length) <= BigInt(check.differences) - BigInt(check.unexplained),
    );
    requireShape(
      BigInt(yellow.length) <= BigInt(check.missing) &&
        BigInt(rows.length - red.length - yellow.length) <=
          BigInt(check.count) - BigInt(check.differences) - BigInt(check.missing),
    );
  }
  if (initial && !filter.asset) {
    const scope = filter.layer
      ? total(page.layers.filter((l) => l.layer === filter.layer))
      : totals;
    const size = filter.view === "issues" ? scope.differences + scope.missing : scope.count;
    requireShape(
      page.nextCursor
        ? BigInt(page.items.length) < size && page.items.length > 0
        : BigInt(page.items.length) === size,
    );
  }
  return JSON.stringify([page.asOf, page.zone, page.owner, page.bankScope, page.checks]);
}
