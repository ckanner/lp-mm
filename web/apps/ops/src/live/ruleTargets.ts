import type { Finding } from "@lpmm/contracts/checkup";
import { type Decoder, read, requireShape } from "@lpmm/contracts/operations";
import * as w from "@lpmm/contracts/policyboard";
import type { Access } from "@lpmm/session/identity";
import { checkPairs, checkRules, policyAccess, type Rule } from "./policy";

type Pair = ReturnType<typeof w.activePairs>["items"][number];
export const anchorTerms = ["ANCHOR_RATE", "DEPEG_LOWER", "DEPEG_UPPER"];
export type Target = {
  code: Finding["code"] | "CHANNEL" | "SOURCE";
  section?: Finding["section"];
  asOf: string;
  settingsRevision?: string | undefined;
  party?: string | undefined;
  subject?: string | undefined;
  pair?: string | undefined;
  venue?: string | undefined;
  instrument?: string | undefined;
  currency?: string | undefined;
};
export function matchesPair(target: Target, row: Pair) {
  return (
    target.party === row.party &&
    target.subject === row.subject &&
    target.pair === row.pair &&
    row.legs.some((leg) => leg.instrument === target.instrument)
  );
}
export function matchesRule(target: Target, row: Rule) {
  const { party, subject, pair, instrument, venue } = target;
  const customer = row.party === party && row.pair === pair;
  const policy = customer && row.subject === subject;
  const unscoped = !(row.party || row.subject || row.pair || row.venue || row.account);
  const global = unscoped && !row.instrument;
  const priced = !!row.venue && !!row.instrument && !!row.account;
  switch (target.code) {
    case "NO_ROUTE":
      // An empty simulated market has no customer or leg to follow. Only
      // approved initial configurations for the quoted fiat can resolve it.
      if (target.currency)
        return row.kind === "PAIR_SETUP" && row.pair.endsWith(`/${target.currency}`);
      return row.kind === "PAIR_ENABLED" && customer && !row.subject;
    case "CHANNEL":
      return row.kind === "VENUE_ENABLED" && policy && row.instrument === instrument && priced;
    case "SOURCE":
      return (
        ["SOURCE_ENABLED", "SCHEDULE"].includes(row.kind) &&
        priced &&
        row.venue === venue &&
        row.instrument === instrument
      );
    case "POSITION_LIMIT":
      return (
        ["LONG_CAP", "SHORT_CAP", "LONG_BAND", "SHORT_BAND"].includes(row.kind) &&
        row.instrument === instrument &&
        !row.party
      );
    case "POSITION_BAND":
      return (
        ["LONG_BAND", "SHORT_BAND"].includes(row.kind) &&
        row.instrument === instrument &&
        !row.party
      );
    case "VENUE_FEE":
      return (
        ["FEE_RATE", "FX_FEE"].includes(row.kind) &&
        priced &&
        row.venue === venue &&
        (!instrument || row.instrument === instrument)
      );
    case "STALE_SPEC":
      return (
        row.kind === "MARKET_TTL" && priced && row.venue === venue && row.instrument === instrument
      );
    case "ANCHOR_RATE":
      if (target.section !== "pairs") return global && row.kind === "ANCHOR_RATE";
      if (target.currency)
        return (
          unscoped &&
          row.kind === "FIAT_ENABLED" &&
          row.instrument === target.currency &&
          row.source === "fiat_versions"
        );
      return global && row.source === "ops_policy_versions" && anchorTerms.includes(row.kind);
    case "DEPEG_THRESHOLD":
      return global && ["DEPEG_LOWER", "DEPEG_UPPER"].includes(row.kind);
    case "MISSING_SPREAD":
      return (
        policy &&
        (row.kind === "CUSTOMER_BPS"
          ? !venue || row.venue === venue
          : ["PAIR_BPS", "GLOBAL_BPS"].includes(row.kind))
      );
    case "TIER_LIMIT":
      return policy && (row.kind === "QUOTE_TEMPLATE" || row.kind.startsWith("TIER_"));
    case "CUSTOMER_LIMIT":
      return row.party === party && ["CREDIT_LIMIT", "DEPOSIT_LIMIT"].includes(row.kind);
    default:
      return false;
  }
}

type Segment<T> = { revision: string; asOf: string; items: readonly T[]; nextCursor: string };
type Options<T> = {
  access: Access;
  signal: AbortSignal;
  target: Target;
  path: string;
  filter: Record<string, string>;
  decode: Decoder<Segment<T>>;
  check: (page: Segment<T>) => void;
  key: (row: T) => string;
  matches: (row: T) => boolean;
};

// Resolve only complete snapshots. A server can shorten any page for its byte budget.
async function collect<T>({
  access,
  signal,
  target,
  path,
  filter,
  decode,
  check,
  key,
  matches,
}: Options<T>) {
  const seen = new Set<string>(),
    cursors = new Set<string>();
  const items: T[] = [];
  let cursor = "",
    revision = "",
    asOf = target.asOf;
  do {
    signal.throwIfAborted();
    requireShape(cursors.size < 40);
    const query = new URLSearchParams({ ...filter, limit: "50" });
    if (cursor) query.set("cursor", cursor);
    const response = await access.request(path, { signal, query });
    signal.throwIfAborted();
    requireShape(response.status === 200);
    const page = read(decode, response.body);
    check(page);
    requireShape(!revision || revision === page.revision);
    requireShape(page.asOf >= asOf);
    revision = page.revision;
    asOf = page.asOf;
    cursor = page.nextCursor;
    requireShape(!cursors.has(cursor) && /^[!-~]{0,512}$/.test(cursor));
    requireShape(page.items.length <= 50 && (!cursor || page.items.length > 0));
    cursors.add(cursor);
    for (const row of page.items) {
      const id = key(row);
      requireShape(!seen.has(id));
      seen.add(id);
      if (matches(row)) items.push(row);
    }
  } while (cursor);
  return { items, revision, asOf };
}
export async function locate(
  access: Access,
  signal: AbortSignal,
  target: Target,
  section: string,
  minimum: string,
) {
  requireShape(policyAccess(access));
  if (!section) {
    requireShape(
      (target.code === "NO_ROUTE" || target.code === "BOOK_INVALID") &&
        access.profile.grants.includes("REGISTRY_READ"),
    );
    const data = await collect<Pair>({
      access,
      signal,
      target,
      path: "/active-pairs",
      filter: {},
      decode: w.activePairs,
      check: checkPairs,
      key: (row) => JSON.stringify([row.party, row.subject, row.pair]),
      matches: (row) => matchesPair(target, row),
    });
    return { page: "activePairs" as const, ...data };
  }
  const filter = { section };
  const data = await collect<Rule>({
    access,
    signal,
    target,
    path: "/rules",
    filter,
    decode: w.rules,
    check: (page) => checkRules(page, filter, minimum, access),
    key: (row) => row.resourceId,
    matches: (row) => matchesRule(target, row),
  });
  // The checkup ties to the signed profile version. Query digests are filter-specific.
  if (target.settingsRevision !== undefined)
    requireShape(data.items.every((row) => row.version === target.settingsRevision));
  if (target.code === "ANCHOR_RATE" && target.section === "pairs")
    requireShape(new Set(data.items.map((row) => row.kind)).size === data.items.length);
  return { page: "rules" as const, ...data };
}
export function verifySelected(
  page: ReturnType<typeof w.rules>,
  row: Rule,
  after: string,
  minimum: string,
  access?: Access,
) {
  checkRules(page, { section: row.section, id: row.resourceId }, minimum, access);
  const selected = page.items[0];
  requireShape(page.asOf >= after && !!selected);
  // Both values went through the same strict contract decoder. Compare every field,
  // including permissions, available choices and business dimensions, before editing.
  for (const key of Object.keys(row) as (keyof Rule)[])
    requireShape(JSON.stringify(selected[key]) === JSON.stringify(row[key]));
  return { ...page, selected };
}
