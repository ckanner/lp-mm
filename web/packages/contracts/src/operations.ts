// The console uses the Go JSON DTOs. Every field is checked, including nullable
// facts. A missing value is different from a known zero or an explicit null.
import {
  amount,
  asset,
  blank,
  boolean,
  checkRegistryAudit,
  choice,
  count,
  id,
  list,
  nullable,
  object,
  optional,
  pair,
  positive,
  privateNumber,
  reason,
  ref,
  requireShape,
  scale,
  signed,
  text,
  timestamp,
  timestampMicros,
  version,
} from "./opsFields";

export { type Decoder, read, ref, requireShape } from "./opsFields";

const section = choice("parties", "settings", "prices", "risk", "pairs", "positions");
const kind = choice(
  "RATING",
  "NEAR_LIMIT",
  "VENUE_ENABLED",
  "QUOTE_TEMPLATE",
  "CREDIT_LIMIT",
  "DEPOSIT_LIMIT",
  "SINGLE_LIMIT",
  "DAILY_LIMIT",
  "PAIR_BPS",
  "PAIR_ENABLED",
  "LONG_LIMIT",
  "SHORT_LIMIT",
  "QUANTITY_THRESHOLD",
  "POSITION",
);
const mode = choice("CREDIT", "DEPOSIT");
const snapshot = { asOf: timestamp, revision: version };
function zone(value: unknown) {
  const name = text(value);
  requireShape(
    /^(?:UTC|[A-Z][a-zA-Z_]+(?:\/[A-Za-z][A-Za-z0-9_+-]*){1,2})$/.test(name) && name.length <= 64,
  );
  // A batch keeps its original time zone even if the current business
  // calendar has changed or this user can only read reconciliations.
  new Intl.DateTimeFormat("en-GB", { timeZone: name });
  return name;
}
export const businessContext = object({ ...snapshot, entity: id, zone });
const clock = { ...snapshot, serverTime: timestamp, expiresAt: timestamp };
export const audit = object({
  section: id,
  operationId: id,
  resourceId: id,
  kind: id,
  oldValue: text,
  newValue: text,
  currency: text,
  version,
  actor: id,
  effectiveAt: timestamp,
  reason,
});
function resourceKey(value: unknown) {
  const key = id(value);
  requireShape(/^[A-Z_]+-[0-9a-f]{24}$/.test(key));
  return key;
}
const resource = object({
  resourceId: resourceKey,
  section,
  kind,
  version,
  displayName: text,
  value: text,
  currency: text,
  partyId: blank(id),
  pair: blank((value) =>
    typeof value === "string" && value.includes("/") ? pair(value) : asset(value),
  ),
  used: blank(signed),
  mode: blank(mode),
  enabled: boolean,
  scale,
  editable: boolean,
  reason: text,
  minimum: blank(amount),
  maximum: blank(amount),
  options: list(text),
});
export const catalogue = object({
  ...snapshot,
  items: list(resource),
  audit: list(audit),
  nextCursor: text,
});

const check = object({ code: id, state: choice("MATCH", "ALERT", "EMPTY"), count });
const summary = {
  id,
  owner: text,
  entity: id,
  asOf: timestamp,
  zone,
  checks: list(check),
  findingCount: count,
};
const cursor = object({ venue: text, account: text, cursor: text });
const note = object({ operationId: id, proof: ref, actor: id, at: timestamp, reason });
function reconSymbol(value: unknown) {
  const name = text(value);
  return name.includes("/") ? pair(name) : asset(name);
}
const finding = object({
  id,
  batch: id,
  code: id,
  asset: blank(reconSymbol),
  source: text,
  reference: text,
  expected: text,
  observed: text,
  difference: nullable(signed),
  reason: text,
  version,
  proof: blank(ref),
  owner: text,
  state: choice("OPEN", "RECHECK"),
  notes: list(note),
});
const report = { ...summary, cursors: list(cursor), findings: list(finding) };
export const batch = object({ ...report, nextCursor: optional(text) });
const traceBatch = object({ ...report, summaryOnly: optional(boolean) });
export const batches = object({ asOf: timestamp, items: list(object(summary)), nextCursor: text });

const direction = choice("IN", "OUT");
const cashFields = {
  account: ref,
  party: id,
  statement: ref,
  line: ref,
  proof: ref,
  asset,
  amount: positive,
  direction,
  purpose: choice("RECEIPT", "DEPOSIT", "DELIVERY"),
  at: timestamp,
};
const evidence = object({
  id,
  entity: id,
  scale,
  related: blank(id),
  correction: blank(ref),
  ...cashFields,
});
const entryFields = { id, asset, amount: positive, debit: text, credit: text, source: ref };
export const journal = object({
  ...entryFields,
  operationId: id,
  actor: id,
  reason,
  at: timestamp,
  proof: ref,
  version,
  reverses: blank(id),
});
export const cashPage = object({
  ...snapshot,
  sources: list(evidence),
  journal: list(journal),
  nextCursor: text,
});

const depositFields = object({
  count,
  items: optional(
    list(object({ journal: id, asset, amount: positive, paid: amount, frozen: amount })),
  ),
  nextCursor: optional(text),
  verified: nullable(amount),
  principal: amount,
  multiple: amount,
  withdrawal: nullable(amount),
  offset: nullable(amount),
  proof: blank(ref),
});
function deposit(value: unknown) {
  const row = depositFields(value);
  const missing = row.verified === null;
  requireShape(
    (row.withdrawal === null) === missing &&
      (row.offset === null) === missing &&
      (!missing || row.count !== "0"),
  );
  return row;
}
const metrics = object({
  limit: amount,
  line: amount,
  used: amount,
  available: amount,
  gap: amount,
  daily: amount,
  status: choice("READY", "MISSING", "FROZEN", "LIMIT", "NEAR", "GAP"),
  deposit: optional(deposit),
});
const policy = { policyVersion: version, cashVersion: version };
export const capacity = object({
  party: id,
  ...policy,
  asOf: timestamp,
  mode,
  asset,
  capacity: metrics,
});
const side = object({ asset, requested: amount, settled: amount, open: amount, scale });
const source = {
  id,
  direction,
  asset,
  proof: ref,
  journal: blank(id),
  correction: blank(ref),
  amount: positive,
  remaining: amount,
  maximum: amount,
  scale,
};
// Current reads require the verified purpose. Old receipts can only
// describe what was persisted at the time of the allocation.
const liveSource = object({ ...source, account: ref, purpose: cashFields.purpose });
const savedSource = object({
  ...source,
  account: optional(ref),
  purpose: optional(cashFields.purpose),
});
function validSource<T extends ReturnType<typeof savedSource>>(row: T) {
  requireShape(
    row.purpose === undefined || (row.purpose === "DELIVERY") === (row.direction === "OUT"),
  );
  return row;
}
const assignment = { operationId: id, source: id, journal: id, amount: positive };
const reviewReason = optional(choice("OVERDUE", "EARLY_DELIVERY", "REVERSED", "DISPUTED"));
function checkReview<
  T extends { state: string; dueAt: string | undefined; reviewReason: string | undefined },
>(row: T) {
  // Earlier receipts can omit both. A new REVIEW always states why it is held.
  requireShape(
    (row.reviewReason !== undefined) === (row.state === "REVIEW" && row.dueAt !== undefined),
  );
  return row;
}
const terms = {
  dueAt: timestampMicros,
  reviewReason,
  id,
  party: id,
  usageId: id,
  reserve: amount,
  version,
  ...policy,
  state: choice("RECEIVABLE", "PARTIAL", "DELIVERY", "DELIVERING", "CLOSED", "REVIEW"),
  asOf: timestamp,
  incoming: side,
  outgoing: side,
  sources: list((value) => validSource(liveSource(value))),
  allocations: list(object(assignment)),
  nextCursor: text,
};
const liveTerms = object(terms);
export const obligation = (value: unknown) => checkReview(liveTerms(value));

const tradeSide = choice("BUY", "SELL");
const legPosition = object({
  pair,
  net: signed,
  band: nullable(amount),
  pending: amount,
  side: tradeSide,
  sendable: nullable(amount),
  averagePrice: amount,
  unrealized: nullable(signed),
  realized: signed,
  limit: nullable(amount),
  reason: choice("UNVERIFIED", "WAITING", "DUE", "OVER_BAND", "SETTLED"),
  since: nullable(timestamp),
  dueAt: nullable(timestamp),
  externalOrderId: blank(id),
});
const aggregate = object({
  asset,
  exposure: nullable(amount),
  limit: nullable(amount),
  combined: nullable(amount),
});
const balance = object({
  asset,
  net: nullable(signed),
  bank: nullable(signed),
  venue: nullable(signed),
  broker: nullable(signed),
  margin: nullable(signed),
  custody: nullable(signed),
  client: nullable(signed),
});
const currencyRows = list(balance);
function riskBalances(value: unknown) {
  const rows = currencyRows(value);
  requireShape(new Set(rows.map((row) => row.asset)).size === rows.length);
  return rows;
}
const alert = object({
  id,
  source: text,
  text,
  since: timestamp,
  observedOnly: optional(boolean),
  reference: id,
});
const difference = object({
  asset: reconSymbol,
  source: text,
  difference: nullable(signed),
  reason: text,
});
const riskFrame = object({
  ...clock,
  aggregate,
  positions: list(legPosition),
  balances: riskBalances,
  source: text,
  halted: boolean,
  alerts: list(alert),
  differences: list(difference),
  differenceSummary: optional(object({ batch: id, findingCount: count })),
});
export function risk(value: unknown) {
  const report = riskFrame(value);
  // A snapshot-only warning has no independently recorded onset.
  requireShape(report.alerts.every((row) => !row.observedOnly || row.since === report.asOf));
  return report;
}
const fill = object({
  fillId: ref,
  quantity: positive,
  price: positive,
  at: timestamp,
  proof: blank(ref),
});
const execution = {
  revision: version,
  venue: text,
  side: tradeSide,
  requested: positive,
  confirmed: amount,
  held: amount,
  state: choice("UNVERIFIED", "OPEN", "FILLED", "CANCELLED"),
  lastEvent: nullable(timestamp),
  fills: list(fill),
};
const external = object({ id, ...execution });
const leg = object({
  id,
  type: choice("SPOT", "FX", "ANCHOR"),
  pair,
  quantity: positive,
  price: positive,
  external: list(external),
});
const voucher = object({ id: ref, source: ref, asset, amount: positive });
const tracePage = object({
  snapshot: text,
  offset: rowCount,
  take: rowCount,
  total: rowCount,
  orderCount: rowCount,
  fillCount: rowCount,
  entryCount: rowCount,
  evidenceCount: rowCount,
  nextCursor: text,
});
const traceReport = object({
  ...clock,
  orderId: id,
  quoteId: id,
  party: id,
  side: tradeSide,
  quantity: positive,
  price: positive,
  amount: positive,
  pair,
  filledAt: timestamp,
  obligationId: id,
  legs: list(leg),
  entries: list(object(entryFields)),
  evidence: list(voucher),
  batch: nullable(traceBatch),
  page: optional(tracePage),
});
export function trace(input: unknown) {
  const row = traceReport(input);
  if (!row.page) return row;
  const {
    snapshot,
    offset,
    take,
    total,
    orderCount,
    fillCount,
    entryCount,
    evidenceCount,
    nextCursor,
  } = row.page;
  const end = offset + take;
  requireShape(/^[0-9a-f]{64}$/.test(snapshot));
  requireShape(take >= 1 && take <= 400 && end <= total);
  if (end === total) requireShape(nextCursor === "");
  else {
    const cursor = /^T\.F1\.([1-9]\d{0,9})\.[0-9a-f]{64}$/.exec(nextCursor);
    requireShape(cursor !== null && cursor[1] === String(end));
  }
  requireShape(row.legs.length > 0 && row.asOf <= row.serverTime && row.expiresAt > row.asOf);
  requireShape(
    !row.batch ||
      (row.batch.summaryOnly === true && !row.batch.findings.length && !row.batch.cursors.length),
  );
  // Order headers cost one slot only when they have no fills. A split
  // order can repeat its header but never adds a second slot for it.
  const ordersEnd = total - entryCount - evidenceCount;
  const emptyOrders = ordersEnd - fillCount;
  requireShape(emptyOrders >= 0 && orderCount <= ordersEnd);
  requireShape(fillCount ? emptyOrders < orderCount : emptyOrders === orderCount);
  const slots = (from: number, until: number) =>
    Math.max(0, Math.min(end, until) - Math.max(offset, from));
  let weight = 0;
  for (const leg of row.legs)
    for (const item of leg.external) weight += Math.max(1, item.fills.length);
  requireShape(weight === slots(0, ordersEnd));
  requireShape(row.entries.length === slots(ordersEnd, ordersEnd + entryCount));
  requireShape(row.evidence.length === slots(ordersEnd + entryCount, total));
  return row;
}
function rowCount(input: unknown) {
  requireShape(
    typeof input === "number" &&
      Number.isSafeInteger(input) &&
      input >= 0 &&
      input <= 2_147_483_647,
  );
  return input;
}
const reviewPage = object({
  source: choice("LIVE", "RECEIPT"),
  snapshot: text,
  offset: rowCount,
  take: rowCount,
  bookedCount: rowCount,
  previewCount: rowCount,
  nextCursor: text,
});
type Page = ReturnType<typeof reviewPage>;
function checkSlice(
  page: Page | undefined,
  source: Page["source"],
  booked: number,
  observed: number | undefined,
) {
  if (!page) return;
  const { offset, take, bookedCount, previewCount, nextCursor } = page;
  const end = offset + take,
    count = Math.max(bookedCount, previewCount);
  requireShape(page.source === source && /^[0-9a-f]{64}$/.test(page.snapshot));
  requireShape(take >= 1 && take <= 50 && end <= count);
  const expected = (total: number) => Math.max(0, Math.min(take, total - offset));
  requireShape(booked === expected(bookedCount));
  requireShape(observed === undefined ? previewCount === 0 : observed === expected(previewCount));
  if (end === count) requireShape(nextCursor === "");
  else {
    const cursor = /^([LR])\.F1\.([1-9]\d{0,9})\.[0-9a-f]{64}$/.exec(nextCursor);
    requireShape(cursor !== null && cursor[1] === source[0] && cursor[2] === String(end));
  }
}
const reviewFields = {
  asOf: timestamp,
  page: optional(reviewPage),
  ...execution,
  externalId: id,
  account: ref,
  pair,
  released: amount,
  sendable: nullable(amount),
  checkedAt: nullable(timestamp),
  proof: blank(ref),
  reason: text,
};

// The proof importer serializes normalized decimals. An accepted order with
// no fills is distinct from the absence of any independently checked proof.
function normalized(input: unknown) {
  const n = amount(input);
  requireShape(!/\..*0$/.test(n));
  return n;
}
function quantity(input: unknown) {
  const value = normalized(input);
  requireShape(value !== "0");
  return value;
}
const observedFill = object({
  comparison: choice("NEW", "SAME", "DIFFERENT"),
  fillId: ref,
  quantity,
  price: quantity,
  fee: normalized,
  feeAsset: blank(asset),
  at: timestamp,
});
const preview = object({
  remoteId: ref,
  status: choice("ACCEPTED", "PARTIAL", "FILLED", "CANCELED", "REJECTED"),
  filled: normalized,
  at: timestamp,
  fills: list(observedFill),
});
// Present once a hedge ended short and nothing about that end is still open.
// Late fills can complete an order after its end. That end is confirmed too.
const ending = choice("CANCELED", "REJECTED", "FILLED");
const resumption = object({ status: choice("REQUIRED", "CONFIRMED"), terminal: ending });
const currentReview = object({
  ...reviewFields,
  clientId: ref,
  preview: nullable(preview),
  resume: optional(resumption),
});
function readCurrentReview(input: unknown, source: Page["source"]) {
  const row = currentReview(input);
  checkSlice(row.page, source, row.fills.length, row.preview?.fills.length);
  if (row.resume)
    requireShape(row.state === (row.resume.terminal === "FILLED" ? "FILLED" : "CANCELLED"));
  const verified = row.proof !== "";
  requireShape(verified === (row.preview !== null) && verified === (row.checkedAt !== null));
  if (row.preview)
    for (const entry of row.preview.fills)
      requireShape((entry.fee === "0") === (entry.feeAsset === ""));
  return row;
}

export function reviewCase(input: unknown) {
  return readCurrentReview(input, "LIVE");
}

// An immutable old receipt can be looked up. It cannot populate a live review.
const archivedReview = object(reviewFields);
function receiptReview(
  input: unknown,
): ReturnType<typeof reviewCase> | ReturnType<typeof archivedReview> {
  requireShape(input !== null && typeof input === "object");
  if (Object.hasOwn(input, "clientId") || Object.hasOwn(input, "preview"))
    return readCurrentReview(input, "RECEIPT");
  const row = archivedReview(input);
  checkSlice(row.page, "RECEIPT", row.fills.length, undefined);
  return row;
}

const instruction = { operationId: id, reason };
const versioned = { ...instruction, expectedVersion: version };
const customer = {
  party: id,
  principal: id,
  role: choice("customer", "platform-reader"),
  enabled: boolean,
};
export const users = object({
  asOf: timestamp,
  items: list(object({ ...customer, locked: boolean, version })),
  nextCursor: text,
});
const employee = {
  principal: id,
  role: choice("operator", "ops-reader", "dealer"),
  enabled: boolean,
};
export const staffMember = object({
  ...employee,
  locked: boolean,
  version,
  tradingLead: boolean,
  editable: boolean,
});
export const staff = object({ asOf: timestamp, nextCursor: text, items: list(staffMember) });
export const staffChange = object({ ...versioned, ...employee, unlock: boolean });
export const auditResource =
  /^(?:[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}|[A-Za-z0-9][A-Za-z0-9_./:-]{0,127}:[A-Z][A-Z0-9]{1,11})$/;
export function resourceRef(value: unknown) {
  const key = text(value);
  requireShape(auditResource.test(key));
  return key;
}
export const tradeSubject = /^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$/;
export const tradeAction = /^(?:QUOTE_ADJUSTED|REJECT_[A-Z][A-Z0-9_]{0,63})$/;
function tradingSubject(value: unknown) {
  const name = text(value);
  requireShape(tradeSubject.test(name));
  return name;
}
function tradingID(prefix: "T" | "Q") {
  return (value: unknown) => {
    const key = id(value);
    requireShape(
      key.startsWith(prefix) &&
        /^[1-9][0-9]{0,18}$/.test(key.slice(1)) &&
        BigInt(key.slice(1)) < 9223372036854775807n,
    );
    return key;
  };
}
function quoteDecimal(value: unknown) {
  const n = positive(value);
  requireShape(!n.includes(".") || !n.endsWith("0"));
  return n;
}
function tradingReason(value: unknown) {
  // Historical platform overrides use a 512-byte limit. Preserve the exact
  // recorded text including format controls, made visible in the audit view.
  requireShape(
    typeof value === "string" &&
      /\P{White_Space}/u.test(value) &&
      !/\p{Cc}/u.test(value) &&
      new TextEncoder().encode(value).length <= 512,
  );
  return value;
}
const logFields = {
  operationId: blank(id),
  actor: blank(id),
  at: timestamp,
  address: reason,
  section: id,
  kind: id,
  resourceId: blank(resourceRef),
  result: choice("SUCCESS", "DENIED", "FAILED", "EXECUTION_MISMATCH", "VERIFY"),
  reason: text,
  oldValue: text,
  newValue: text,
};
const regularLog = object(logFields);
const quoteID = tradingID("Q");
const tradeLog = object({
  ...logFields,
  section: choice("trading"),
  actor: tradingSubject,
  resourceId: id,
  kind: text,
  reason: tradingReason,
  operationId: choice(""),
  address: choice("UNKNOWN"),
  oldValue: choice(""),
  newValue: choice(""),
  trade: object({
    eventId: tradingID("T"),
    party: tradingSubject,
    subject: tradingSubject,
    channel: choice("CUSTOMER", "TRADER"),
    adjustment: optional(
      object({
        parentId: quoteID,
        pair,
        side: choice("BUY", "SELL"),
        quantity: quoteDecimal,
        priorPrice: quoteDecimal,
        price: quoteDecimal,
      }),
    ),
  }),
});
function logEntry(value: unknown): ReturnType<typeof regularLog> | TradingLogEntry {
  if (!value || typeof value !== "object" || !Object.hasOwn(value, "trade")) {
    const row = regularLog(value);
    requireShape(row.section !== "trading");
    checkRegistryAudit(row);
    return row;
  }
  const row = tradeLog(value),
    change = row.trade.adjustment;
  if (change) {
    requireShape(
      row.trade.channel === "TRADER" && row.kind === "QUOTE_ADJUSTED" && row.result === "SUCCESS",
    );
    requireShape(quoteID(row.resourceId) !== change.parentId);
    requireShape(!privateNumber.test(row.reason));
    const [base, counter] = change.pair.split("/");
    requireShape(base !== counter);
  } else {
    requireShape(
      row.result === "DENIED" && tradeAction.test(row.kind) && row.kind === `REJECT_${row.reason}`,
    );
  }
  return row;
}
export type TradingLogEntry = ReturnType<typeof tradeLog>;
export const auditLog = object({ asOf: timestamp, nextCursor: text, items: list(logEntry) });
export const userChange = object({ ...versioned, ...customer, unlock: boolean });
export const change = object({ ...versioned, resourceId: resourceKey, value: text });
export const cashEvent = object({ ...cashFields, ...instruction, eventId: id });
export const reversal = object({ ...versioned, journalId: id, proof: ref });
export const followup = object({ ...versioned, findingId: id, proof: ref });
export const review = object({ ...versioned, proof: ref });
export const hedgeResume = object({ ...versioned, terminal: ending, filled: amount });
export const allocation = object({ ...versioned, ...assignment, ...policy, obligationId: id });
const receipt = { operationId: id, revision: version, status: choice("APPLIED"), audit };
export const changed = object(receipt);
export const userChanged = object(receipt);
export const ruleChanged = object({ ...receipt, notice: optional(choice("BAND_TIGHTENED")) });
export const posted = object({ ...receipt, journal });
export const followed = object({ ...receipt, finding });
export const reviewed = object({
  ...receipt,
  status: choice("APPLIED", "ACK", "DUPLICATE", "VERIFY", "EXECUTION_MISMATCH"),
  current: receiptReview,
});
const savedTerms = object({
  ...terms,
  dueAt: optional(timestampMicros),
  // A pre-account receipt may only be used to verify the original operation.
  sources: list((value) => validSource(savedSource(value))),
  allocationOnly: optional(boolean),
});
export const allocated = object({
  ...receipt,
  current: (value: unknown) => checkReview(savedTerms(value)),
});
export const issue = object({
  code: id,
  requestId: id,
  currentVersion: optional(blank(version)),
  operationId: optional(id),
});

export const health = object({
  ...snapshot,
  entity: id,
  items: list(
    object({
      id,
      name: reason,
      kind: choice(
        "PROCESS",
        "DATABASE",
        "CEX_MARKET",
        "CEX_TRADE",
        "FIX",
        "RECONCILIATION",
        "SWEEP",
        "ALERT",
        "KYC",
      ),
      state: choice("ONLINE", "OFFLINE", "UNKNOWN", "TIMEOUT", "DISCONNECTED"),
      summary: reason,
      lastHealthyAt: blank(timestamp),
      impact: reason,
      diagnostics: list(
        object({ label: choice("code", "latencyMs", "lagMs", "ageMs", "attempts"), value: text }),
      ),
    }),
  ),
});
