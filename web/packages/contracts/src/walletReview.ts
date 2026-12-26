export { readSized } from "./opsFields";

import {
  amount,
  blank,
  boolean,
  choice,
  count,
  id,
  list,
  nullable,
  object,
  optional,
  reason,
  requireShape,
  text,
  timestamp,
  version,
} from "./opsFields";

// What a customer or a colleague has typed. It can have several lines, and it is only
// ever shown as text.
function prose(value: unknown) {
  requireShape(typeof value === "string" && value.length <= 8192);
  return value;
}
function word(value: unknown) {
  const checked = text(value);
  requireShape(/^[A-Z][A-Z0-9_]{0,63}$/.test(checked));
  return checked;
}
function mark(value: unknown) {
  const checked = text(value);
  requireShape(/^[a-z][a-zA-Z0-9]{0,39}$/.test(checked));
  return checked;
}
function group(value: unknown) {
  const checked = text(value);
  requireShape(/^[A-Z]{1,40}$/.test(checked));
  return checked;
}
function distinct(keys: readonly string[]) {
  requireShape(new Set(keys).size === keys.length);
}

const kycStatus = choice(
  "UNSUBMITTED",
  "PENDING_INTERNAL",
  "APPROVED_INTERNAL",
  "REJECTED_INTERNAL",
  "PENDING_KYC_VENDOR",
  "APPROVED_KYC_VENDOR",
  "REJECTED_KYC_VENDOR",
  "PENDING_VA_PROVIDER",
  "REJECTED_VA_PROVIDER",
  "VA_OPENED",
  "ALLOCATING_ADDRESSES",
  "PROVISIONING_REVIEW",
  "ACTIVE",
  "SUSPENDED",
  "CLOSED",
  "RENEWED",
);
export type KycStatus = ReturnType<typeof kycStatus>;
const applicant = choice("INDIVIDUAL", "BUSINESS");
const statusGroup = choice("UNSUBMITTED", "PENDING", "APPROVED", "REJECTED", "OTHER");
export type StatusGroup = ReturnType<typeof statusGroup>;
const content = choice("SHOWN", "NONE", "LOCKED", "UNREADABLE", "UNKNOWN");
export type Content = ReturnType<typeof content>;

const customer = object({
  uid: id,
  applicationId: blank(id),
  version: blank(version),
  kind: blank(applicant),
  name: prose,
  content,
  country: prose,
  email: prose,
  balance: nullable(amount),
  status: kycStatus,
  group: statusGroup,
  registeredAt: timestamp,
});
export type WalletCustomer = ReturnType<typeof customer>;
export function walletCustomers(value: unknown) {
  const page = object({ asOf: timestamp, items: list(customer), nextCursor: text })(value);
  distinct(page.items.map((row) => row.uid));
  // Whoever has not submitted anything has nothing that could be opened. A draft already
  // has its number and its kind.
  for (const row of page.items)
    requireShape(
      (row.version === "") === (row.content === "NONE") &&
        (row.version === "") === (row.status === "UNSUBMITTED") &&
        (row.applicationId !== "" || (row.version === "" && row.kind === "")),
    );
  return page;
}

const field = object({
  field: mark,
  tier: choice("BASIC", "PII", "SENSITIVE"),
  section: blank(group),
  value: prose,
});
export type WalletField = ReturnType<typeof field>;
const owner = object({
  ownerId: id,
  principal: boolean,
  controls: boolean,
  percent: text,
  fields: list(field),
});
export type WalletOwner = ReturnType<typeof owner>;
const paper = object({
  attachmentId: id,
  slot: mark,
  ownerId: blank(id),
  mediaType: text,
  sizeBytes: count,
  state: choice("QUARANTINED", "CLEAN", "REJECTED", "PURGED"),
  uploadedAt: timestamp,
  scannedAt: nullable(timestamp),
  purgedAt: nullable(timestamp),
});
export type WalletPaper = ReturnType<typeof paper>;
const event = object({
  revision: version,
  at: timestamp,
  actor: text,
  source: choice("CUSTOMER", "OPERATOR", "KYC_VENDOR", "VA_PROVIDER", "SYSTEM"),
  from: kycStatus,
  to: kycStatus,
  reasonCode: text,
  reference: text,
  customerReason: prose,
  hasNote: boolean,
  pairId: text,
  checklistVersion: blank(version),
  checklist: list(mark),
});
export type WalletEvent = ReturnType<typeof event>;
const pairAction = choice("RESUME", "RELEASE");
const review = object({
  pairId: text,
  action: pairAction,
  state: choice("PENDING", "APPROVED", "REJECTED", "EXPIRED"),
  revision: version,
  proposedBy: text,
  proposedAt: timestamp,
  dueAt: timestamp,
  reasonCode: text,
  reference: text,
  decidedBy: text,
  decidedAt: nullable(timestamp),
  decisionCode: text,
  decisionReference: text,
});
export type WalletPair = ReturnType<typeof review>;
const step = object({
  step: text,
  status: choice("PENDING", "SENDING", "UNKNOWN", "DONE", "FAILED"),
  attempts: count,
  applicant: text,
  errorCode: text,
  sentAt: nullable(timestamp),
  nextAt: nullable(timestamp),
});
const decided = choice("APPROVE", "REJECT", "SUSPEND", "RESUME", "CLOSE", "RETRY", "RELEASE");
export type WalletAction = ReturnType<typeof decided>;
const preview = choice("READY", "UNAVAILABLE");
const application = object({
  asOf: timestamp,
  uid: id,
  applicationId: id,
  version,
  latestVersion: version,
  schemaVersion: version,
  kind: applicant,
  purpose: choice("OPENING", "RENEWAL"),
  status: kycStatus,
  group: statusGroup,
  revision: version,
  submittedAt: timestamp,
  statusAt: timestamp,
  registeredAt: timestamp,
  email: prose,
  userStatus: text,
  accountStatus: blank(choice("PROVISIONING", "ACTIVE", "SUSPENDED")),
  finalRefusal: boolean,
  released: boolean,
  content,
  fields: list(field),
  owners: list(owner),
  papers: list(paper),
  events: list(event),
  reviews: list(review),
  steps: list(step),
  channel: object({
    status: choice("ONLINE", "DEGRADED", "DISCONNECTED", "UNKNOWN"),
    code: text,
    lastCheckAt: nullable(timestamp),
  }),
  actions: list(decided),
  /** The provider contradicts itself, so nobody can resume. */
  disputed: boolean,
  checklist: object({
    version,
    confirmed: boolean,
    items: list(object({ checkId: mark, text: reason })),
  }),
  preview,
  unseen: list(id),
});
export type WalletApplication = ReturnType<typeof application>;
export function walletApplication(value: unknown) {
  const row = application(value);
  const papers = row.papers.map((item) => item.attachmentId);
  distinct(papers);
  distinct(row.owners.map((item) => item.ownerId));
  distinct(row.events.map((item) => item.revision));
  distinct(row.reviews.map((item) => item.pairId));
  distinct(row.actions);
  distinct(row.checklist.items.map((item) => item.checkId));
  // Without the content nobody may have been offered a decision that needs it.
  requireShape(
    row.content === "SHOWN" ||
      (!row.fields.length &&
        !row.owners.length &&
        !row.actions.some((name) => /^(?:APPROVE|REJECT|RESUME|RELEASE)$/.test(name))),
  );
  requireShape(!row.disputed || !row.actions.includes("RESUME"));
  requireShape(row.unseen.every((name) => papers.includes(name)));
  requireShape(!row.actions.includes("APPROVE") || (row.preview === "READY" && !row.unseen.length));
  // The reasons of the first person reach the second one only after the decision.
  requireShape(
    row.reviews.every((item) => item.state !== "PENDING" || !(item.reasonCode + item.reference)),
  );
  return row;
}

const recoveryKind = choice("LOST_TOTP", "LOST_FUND_PASSWORD");
export type RecoveryKind = ReturnType<typeof recoveryKind>;
const recoveryStatus = choice("PENDING_REVIEW", "APPROVED", "REJECTED", "EXPIRED", "SUPERSEDED");
export type RecoveryStatus = ReturnType<typeof recoveryStatus>;
const recoveryItem = object({
  recoveryId: id,
  uid: id,
  email: prose,
  kind: recoveryKind,
  status: recoveryStatus,
  agreed: boolean,
  submittedAt: timestamp,
  dueAt: timestamp,
  decidedAt: nullable(timestamp),
});
export type WalletRecoveryItem = ReturnType<typeof recoveryItem>;
export function walletRecoveries(value: unknown) {
  const page = object({ asOf: timestamp, items: list(recoveryItem), nextCursor: text })(value);
  distinct(page.items.map((row) => row.recoveryId));
  return page;
}
const consent = choice("AGREE", "REFUSE");
export type Consent = ReturnType<typeof consent>;
const recovery = object({
  asOf: timestamp,
  recoveryId: id,
  uid: id,
  email: prose,
  userStatus: text,
  kind: recoveryKind,
  status: recoveryStatus,
  /** How far the agreement has got. A decision names the one that its person has seen. */
  revision: version,
  submittedAt: timestamp,
  dueAt: timestamp,
  papers: list(paper),
  applicationId: blank(id),
  version: blank(version),
  applicationStatus: blank(kycStatus),
  enrolled: list(paper),
  agreedBy: text,
  agreedAt: nullable(timestamp),
  agreedReason: prose,
  agreementLapsed: boolean,
  // An expiry is decided by "system:expired".
  decidedBy: text,
  decidedAt: nullable(timestamp),
  reason: prose,
  actions: list(consent),
  blocked: blank(
    choice(
      "CONFLICT",
      "SAME_PERSON",
      "ATTACHMENT_NOT_READY",
      "NO_ENROLLED_DOCUMENT",
      "DOCUMENTS_NOT_VIEWED",
      "PREVIEW_UNAVAILABLE",
    ),
  ),
  preview,
  unseen: list(id),
});
export type WalletRecovery = ReturnType<typeof recovery>;
export function walletRecovery(value: unknown) {
  const row = recovery(value);
  const papers = [...row.papers, ...row.enrolled].map((item) => item.attachmentId);
  distinct(papers);
  distinct(row.actions);
  requireShape(row.unseen.every((name) => papers.includes(name)));
  requireShape(!row.actions.includes("AGREE") || (row.blocked === "" && !row.unseen.length));
  // Who agreed first is known, but not why, until somebody has decided.
  requireShape(row.status !== "PENDING_REVIEW" || (!row.agreedReason && !row.reason));
  return row;
}

const decision = object({
  operationId: id,
  version,
  expectedVersion: version,
  action: decided,
  consent: blank(consent),
  pairId: blank(id),
  reasonCode: blank(word),
  reference: id,
  customerReason: prose,
  note: prose,
  checklistVersion: blank(version),
  checklist: list(mark),
});
export type WalletDecision = ReturnType<typeof decision>;
/** The same rules as on the server. What breaks them never leaves the page. */
export function walletDecision(value: unknown) {
  const row = decision(value);
  const approves = row.action === "APPROVE";
  const paired = pairs(row.action);
  requireShape(approves === !row.reasonCode && row.reasonCode.length <= 48);
  requireShape(row.reasonCode !== "ATTACHMENTS_NOT_VIEWED");
  requireShape(
    approves
      ? !!row.checklistVersion && row.checklist.length > 0
      : !row.checklistVersion && !row.checklist.length,
  );
  distinct(row.checklist);
  requireShape((row.action === "REJECT") === !!row.customerReason.trim());
  requireShape(row.action === "REJECT" || !row.customerReason);
  requireShape([...row.customerReason].length <= 500 && [...row.note].length <= 2000);
  requireShape(!paired || !!row.note.trim());
  requireShape(!row.pairId === !row.consent && (paired || !row.pairId));
  requireShape(!row.pairId || row.pairId !== row.operationId);
  return row;
}
/** Whether two people decide about it. */
export function pairs(action: string) {
  return action === "RESUME" || action === "RELEASE";
}
export function recoveryDecision(value: unknown) {
  const row = object({ operationId: id, expectedVersion: version, consent, reason: prose })(value);
  requireShape(!!row.reason.trim() && [...row.reason].length <= 500);
  return row;
}

export const fieldView = object({
  operationId: id,
  applicationId: id,
  version,
  ownerId: blank(id),
  section: group,
  reference: id,
});
export function paperView(value: unknown) {
  const row = object({
    operationId: id,
    applicationId: blank(id),
    version: blank(version),
    recoveryId: blank(id),
    attachmentId: id,
    page: version,
    reference: id,
  })(value);
  requireShape(!row.applicationId === !row.version && !row.applicationId !== !row.recoveryId);
  return row;
}

const receipt = object({
  operationId: id,
  revision: version,
  status: choice(
    "APPLIED",
    "SECOND_REVIEW_AWAITED",
    "SECOND_REVIEW_REFUSED",
    "SECOND_REVIEW_EXPIRED",
  ),
  audit: object({
    section: choice("wallet"),
    operationId: id,
    resourceId: id,
    kind: text,
    oldValue: text,
    newValue: text,
    currency: choice(""),
    // A recovery has no versions.
    version: blank(version),
    actor: id,
    effectiveAt: timestamp,
    reason,
  }),
});
export type WalletReceipt = ReturnType<typeof receipt>;
export function walletReceipt(value: unknown) {
  const row = receipt(value);
  requireShape(row.operationId === row.audit.operationId);
  requireShape(
    /^WALLET_(?:KYC_(?:APPROVE|REJECT|SUSPEND|RESUME|CLOSE|RETRY|RELEASE)|RECOVERY_(?:AGREE|REFUSE)|VIEW_(?:FIELDS|PAPER))$/.test(
      row.audit.kind,
    ),
  );
  return row;
}
/** A number that was used before gives its receipt again, and no content. */
export const fieldLook = object({
  receipt: walletReceipt,
  disclosure: optional(
    object({
      section: group,
      ownerId: blank(id),
      fields: list(object({ field: text, value: prose })),
      expiresAt: timestamp,
    }),
  ),
});
export type PlainFields = NonNullable<ReturnType<typeof fieldLook>["disclosure"]>["fields"];

/** What the headers say about a picture. */
export function paperPage(value: unknown) {
  const row = object({ pages: version, plain: choice("true", "false"), expiresAt: timestamp })(
    value,
  );
  requireShape(row.pages.length <= 4);
  return { pages: Number(row.pages), plain: row.plain === "true" };
}
