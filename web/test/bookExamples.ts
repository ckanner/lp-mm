import { createHash } from "node:crypto";
import data from "./fixtures/books.json" with { type: "json" };
export const grants = [
  "JOURNAL_READ",
  "BALANCE_READ",
  "BALANCE_EXPORT",
  "CASH_READ",
  "CASH_REVERSE",
  "REGISTRY_READ",
  "OPS_ALL_PARTIES",
  "OPS_ALL_ACCOUNTS",
];
export const context = {
  entity: "issuer",
  zone: data.journals.zone,
  asOf: data.journals.asOf,
  revision: "2",
};
export const operationId = "books-030",
  reason = "原银行流水更正",
  proof = "corrected-2";
const first = data.journals.items.find((row) => row.reversible);
if (!first) throw Error("没有可冲正样例");
export const cash = first;
export const reversal = {
  operationId,
  revision: "92",
  status: "APPLIED",
  audit: {
    section: "cash",
    operationId,
    resourceId: cash.id,
    kind: "CASH_REVERSE",
    oldValue: "POSTED",
    newValue: "REVERSED",
    currency: "USD",
    version: "2",
    actor: "OP-1",
    effectiveAt: context.asOf,
    reason,
  },
  current: { journalId: "J-CASH-8", reverses: cash.id, kind: cash.kind, status: "REVERSED" },
  journal: {
    id: "J-CASH-8",
    asset: "USD",
    amount: "50",
    debit: "deposit",
    credit: "cash",
    source: "source",
    operationId,
    actor: "OP-1",
    reason,
    at: context.asOf,
    proof,
    version: "1",
    reverses: cash.id,
  },
};
export const corrected = {
  ...cash,
  status: "REVERSED",
  version: "2",
  reversible: false,
  reversedBy: "J-CASH-8",
  blockedReason: "ALREADY_REVERSED",
};

type Tab = "balances" | "settlement" | "fees";
const fields = [
  "kind",
  "ledgerKey",
  "category",
  "party",
  "venue",
  "currency",
  "amount",
  "day",
  "openIn",
  "openOut",
  "unallocated",
  "oldestAt",
  "ageDays",
  "limitAsset",
  "limit",
  "used",
  "utilizationPct",
  "shadowRelease",
  "shadowState",
] as const;
export function csv(tab: Tab) {
  const page = data[tab],
    columns = ["entity", "asOf", "zone", "tab", ...fields];
  const records = page.items.map((row) =>
    [page.entity, page.asOf, page.zone, tab, ...fields.map((k) => row[k])]
      .map((cell) => (cell ? `'${cell}` : ""))
      .join(","),
  );
  return `\uFEFF${columns.join(",")}\r\n${records.join("\r\n")}\r\n`;
}
export function exported(tab: Tab, operationId: string, actor = "OP-1", input = csv(tab)) {
  const meta = data[`${tab}Export` as const],
    sha256 = createHash("sha256").update(input).digest("hex");
  const receipt = {
    operationId,
    revision: "18",
    status: "APPLIED",
    audit: {
      operationId,
      section: "balances",
      kind: "BALANCE_EXPORT",
      resourceId: tab,
      oldValue: "筛选摘要",
      newValue: sha256,
      currency: "",
      version: "1",
      actor,
      effectiveAt: context.asOf,
      reason: "按筛选导出",
    },
  };
  return { receipt, download: { ...meta, sha256, data: Buffer.from(input).toString("base64") } };
}

// A customer was corrected during rebooking. The original and its reversal
// belong to client. Only the new posting belongs to the corrected customer.
export const initialDeposit = {
  ...corrected,
  links: [...corrected.links, { type: "OPERATION", reference: "reg-a", party: "client" }],
};
export const rebooked = {
  ...cash,
  id: "J-CASH-9",
  at: "2026-12-12T18:44:43.110Z",
  reversible: false,
  blockedReason: "FORBIDDEN",
  links: [
    { type: "EVIDENCE", reference: "V-2", party: "new-client" },
    { type: "JOURNAL", reference: cash.id, party: "" },
    { type: "OPERATION", reference: "reg-other", party: "new-client" },
  ],
  entries: cash.entries.map((e) => ({
    ...e,
    ledgerKey: e.category === "MARGIN" ? "deposit-2" : e.ledgerKey,
    amount: e.side === "D" ? "48" : "-48",
  })),
};
export const voided = {
  ...cash,
  id: corrected.reversedBy,
  at: "2026-12-12T18:44:43.062Z",
  kind: "REVERSAL",
  source: "CORRECTION",
  reversible: false,
  blockedReason: "REVERSAL",
  reverses: cash.id,
  entries: cash.entries.map((e) => ({
    ...e,
    side: e.side === "D" ? "C" : "D",
    amount: e.side === "D" ? "-50" : "50",
  })),
};
