import { checkup, type Finding, type Report } from "@lpmm/contracts/checkup";
import { read, requireShape } from "@lpmm/contracts/operations";
import type { Access } from "@lpmm/session/identity";
import { distinct } from "./Items";
import { checkupAccess } from "./navigation";
import { fiat, validObjectId } from "./registry";

// A severity, destination and business key form one diagnosis. An incorrect
// destination must not turn a red item into a harmless-looking warning.
const red = {
  ACCOUNT_BINDING: ["externals"],
  ANCHOR_RATE: ["settings", "pairs"],
  FIAT_BANK: ["externals"],
  MISSING_SPREAD: ["prices"],
  TIER_LIMIT: ["prices"],
  NO_ROUTE: ["pairs"],
  BOOK_INVALID: ["pairs"],
  POSITION_LIMIT: ["risk"],
  VENUE_FEE: ["settings"],
} as const;
const yellow = {
  CUSTOMER_LIMIT: ["parties"],
  DEPEG_THRESHOLD: ["settings"],
  NO_RECIPIENT: ["recipients"],
  POSITION_BAND: ["risk"],
  STALE_SPEC: ["settings"],
} as const;
const routes = { ...red, ...yellow } satisfies Record<
  Finding["code"],
  readonly Finding["section"][]
>;
const sequences = {
  VENUE: "dictionaries externals settings pairs checkup settings",
  BANK: "dictionaries externals accounts recipients checkup settings",
  FIAT: "dictionaries externals pairs prices parties risk checkup settings",
  PAIR: "dictionaries externals pairs prices risk checkup settings",
  CUSTOMER: "dictionaries externals parties accounts recipients prices checkup settings",
};
function verify(page: Report) {
  requireShape(page.complete === (page.red === 0));
  requireShape(!page.complete || !!page.settingsRevision);
  requireShape(page.guides.length === Object.keys(sequences).length);
  distinct(page.guides.map((guide) => guide.id));
  for (const guide of page.guides) {
    requireShape(guide.steps.map((step) => step.section).join(" ") === sequences[guide.id]);
  }
  for (const row of page.items) {
    requireShape(/^C-[a-f0-9]{32}$/.test(row.id));
    requireShape(row.revision === page.revision && row.asOf === page.asOf);
    requireShape((row.severity === "RED") === Object.hasOwn(red, row.code));
    requireShape((routes[row.code] as readonly string[]).includes(row.section));
    // A configured venue without any external account has no ID to link to yet.
    requireShape(
      row.code === "ACCOUNT_BINDING"
        ? row.resourceId
          ? validObjectId(row.resourceId)
          : !!row.venue
        : !row.resourceId,
    );
    if (row.code === "ANCHOR_RATE" || row.code === "FIAT_BANK") {
      requireShape(!row.subject && !row.venue && !row.instrument);
      if (row.section === "pairs")
        requireShape(
          !!row.party &&
            !!row.pair &&
            (!row.currency || (fiat.has(row.currency) && row.pair.endsWith(`/${row.currency}`))),
        );
      else
        requireShape(
          !row.party &&
            !row.pair &&
            (row.code === "FIAT_BANK"
              ? !!row.currency && fiat.has(row.currency)
              : row.currency === "USDT"),
        );
    }
    // A missing product for a simulated fiat points to the currency alone,
    // never to an arbitrary customer, leg or a different switch.
    if (row.code === "NO_ROUTE" && row.currency)
      requireShape(
        row.currency === page.simulatedCurrency &&
          !row.party &&
          !row.subject &&
          !row.pair &&
          !row.instrument &&
          !row.venue,
      );
    if (row.code === "BOOK_INVALID")
      requireShape(
        !!row.party &&
          !!row.subject &&
          !!row.pair &&
          !!row.instrument &&
          !!row.venue &&
          !row.currency,
      );
    if (row.section === "recipients" || row.section === "parties") requireShape(!!row.party);
  }
}
export async function inspect(access: Access, signal: AbortSignal, after: string, currency = "") {
  requireShape(checkupAccess(access));
  requireShape(!currency || fiat.has(currency));
  let cursor = "",
    order = "",
    asOf = after;
  const seen = new Set<string>();
  const items: Finding[] = [];
  let snapshot: Report | undefined;
  let redCount = 0;
  do {
    const query = new URLSearchParams({ limit: "50" });
    if (currency) query.set("currency", currency);
    if (cursor) query.set("cursor", cursor);
    const result = await access.request("/checkup", { signal, query });
    signal.throwIfAborted();
    requireShape(result.status === 200);
    const page = read(checkup, result.body);
    verify(page);
    requireShape(page.simulatedCurrency === currency && page.asOf >= asOf);
    if (snapshot)
      requireShape(
        page.revision === snapshot.revision &&
          page.settingsRevision === snapshot.settingsRevision &&
          page.candidates.join() === snapshot.candidates.join() &&
          page.red === snapshot.red &&
          page.yellow === snapshot.yellow,
      );
    asOf = page.asOf;
    snapshot = page;
    for (const row of page.items) {
      const key = row.severity + row.code + row.id;
      requireShape(key > order);
      order = key;
      if (row.severity === "RED") redCount++;
      items.push(row);
    }
    cursor = page.nextCursor;
    requireShape(page.items.length <= 50 && (!cursor || page.items.length > 0));
    requireShape(!seen.has(cursor) && /^[!-~]{0,512}$/.test(cursor));
    seen.add(cursor);
    requireShape(items.length <= page.red + page.yellow);
  } while (cursor);
  requireShape(redCount === snapshot.red && items.length - redCount === snapshot.yellow);
  distinct(items.map((row) => row.id));
  return { ...snapshot, items };
}

export function locationOf(row: Finding) {
  const labels = {
    resourceId: "编号",
    party: "客户",
    subject: "主体",
    pair: "币对",
    venue: "场所",
    instrument: "标的",
    currency: "币种",
  };
  const details = (Object.keys(labels) as (keyof typeof labels)[])
    .filter((key) => row[key])
    .map((key) => `${labels[key]} ${row[key]}`);
  return details.join("　·　") || "法人全局";
}
