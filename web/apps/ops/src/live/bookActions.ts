import * as w from "@lpmm/contracts/books";
import { label } from "@lpmm/contracts/movements";
import { changed, read, requireShape, reversal } from "@lpmm/contracts/operations";
import { cashPattern } from "@lpmm/contracts/reconboard";
import { validID } from "@lpmm/contracts/session";
import type { Access } from "@lpmm/session/identity";
import { bookAccess, canReverse, checkJournal, type Filters } from "./books";
import { exact } from "./Items";
import { customer } from "./movements";

export type Correction = {
  kind: "correct";
  row: w.Journal;
  input: { reason: string; proof: string };
};
export type ExportCommand = {
  kind: "export";
  filter: Filters;
  snapshot: string;
  zone: string;
  asOf: string;
};
export type Download = { name: string; blob: Blob };
export function correctionPermission(access: Access) {
  return canReverse(access) && access.profile.grants.includes("REGISTRY_READ");
}
export function eligible(access: Access, row: w.Journal) {
  return correctionPermission(access) && row.reversible;
}
export function prepareCorrection(access: Access, operationId: string, command: Correction) {
  const row = w.journal(command.row);
  checkJournal(row, access);
  requireShape(eligible(access, row) && label(command.input.proof) && label(command.input.reason));
  const request = reversal({
    ...command.input,
    operationId,
    journalId: row.id,
    expectedVersion: row.version,
  });
  return {
    page: "journals",
    path: "/reversals",
    read: "CASH_READ",
    grant: "CASH_REVERSE",
    body: JSON.stringify(request),
  } as const;
}
export function verifyCorrection(body: string, command?: Correction) {
  const result = read(w.movementReceipt, body);
  checkCorrection(result, command);
  return result;
}

// Both entry points use the same receipt. A receipt for a customer always
// carries its counter-entry. A treasury correction never carries one.
export function checkCorrection(
  result: ReturnType<typeof w.movementReceipt>,
  command?: Correction,
) {
  const { journal, current, audit } = result;
  requireShape(label(audit.reason));
  requireShape(audit.kind === "CASH_REVERSE" && audit.section === "cash" && audit.version === "2");
  requireShape(cashPattern.test(audit.resourceId));
  if (command)
    requireShape(audit.resourceId === command.row.id && audit.reason === command.input.reason);
  if (current) {
    requireShape(
      current.status === "REVERSED" &&
        current.reverses === audit.resourceId &&
        current.journalId !== current.reverses &&
        current.journalId.startsWith("J-CASH-"),
    );
    requireShape(audit.oldValue === "POSTED" && audit.newValue === "REVERSED");
    requireShape(!!journal === customer(current.kind));
    if (command) requireShape(current.kind === command.row.kind);
    if (journal) requireShape(current.journalId === journal.id);
  } else requireShape(!!journal && audit.oldValue === journal.amount && audit.newValue === "0");
  if (journal) {
    requireShape(
      label(journal.proof) &&
        journal.reason === audit.reason &&
        journal.asset === audit.currency &&
        journal.version === "1" &&
        cashPattern.test(journal.id) &&
        validID(journal.source) &&
        !!journal.debit.trim() &&
        !!journal.credit.trim() &&
        journal.debit !== journal.credit &&
        journal.operationId === result.operationId &&
        journal.actor === audit.actor &&
        journal.reverses === audit.resourceId &&
        journal.id !== journal.reverses,
    );
    if (command) {
      requireShape(journal.proof === command.input.proof && customer(command.row.kind));
      const entries = command.row.entries;
      const value = exact(journal.amount, 18);
      // The original debit becomes the credit of this correction. Neither the
      // order of the lines nor trailing decimal zeroes change the amount.
      requireShape(
        entries.length === 2 &&
          entries.every((entry) => entry.currency === journal.asset) &&
          entries.some(
            (entry) =>
              entry.side === "D" &&
              entry.ledgerKey === journal.credit &&
              exact(entry.amount, 18) === value,
          ) &&
          entries.some(
            (entry) =>
              entry.side === "C" &&
              entry.ledgerKey === journal.debit &&
              entry.amount.startsWith("-") &&
              exact(entry.amount.slice(1), 18) === value,
          ),
      );
    }
  }
}
export function prepareExport(access: Access, operationId: string, command: ExportCommand) {
  requireShape(bookAccess(access, "BALANCE_READ"));
  const input = w.exportCommand({ ...command.filter, snapshot: command.snapshot, operationId });
  const fields = Object.keys(command.filter);
  const allowed = {
    balances: ["category"],
    settlement: ["party", "venue"],
    fees: ["from", "until", "venue"],
  };
  requireShape(fields.every((k) => ["tab", "currency", ...allowed[input.tab]].includes(k)));
  requireShape(
    !(input.party && input.venue) && (!input.from || !input.until || input.from < input.until),
  );
  return {
    page: "balances",
    path: "/balances/export",
    read: "BALANCE_READ",
    grant: "BALANCE_EXPORT",
    body: JSON.stringify(input),
  } as const;
}
export function verifyExport(body: string, command?: ExportCommand) {
  const { receipt, download } = command
    ? w.readExport(body)
    : { receipt: read(changed, body), download: undefined };
  const { audit } = receipt;
  requireShape(
    audit.section === "balances" && audit.kind === "BALANCE_EXPORT" && audit.version === "1",
  );
  requireShape(
    ["balances", "settlement", "fees"].includes(audit.resourceId) &&
      /^[a-f0-9]{64}$/.test(audit.newValue),
  );
  if (command) requireShape(command.filter.tab === audit.resourceId);
  if (download)
    requireShape(
      download.filename === `lp-mm-${audit.resourceId}.csv` && download.sha256 === audit.newValue,
    );
  return { ...receipt, download };
}

const prefix =
  "entity,asOf,zone,tab,kind,ledgerKey,category,party,venue,currency,amount,day,openIn,openOut,unallocated,oldestAt,ageDays,limitAsset,limit,used,utilizationPct,shadowRelease,shadowState";
function checkFile(content: string, file: w.FilePart, command: ExportCommand, entity: string) {
  // All 23 projected fields belong to a restricted scalar vocabulary. No field
  // may contain a comma, quote, formula prefix without a text guard, or newline.
  const lines = content.split("\r\n");
  requireShape(lines.pop() === "" && lines.shift() === prefix && file.rows === lines.length);
  for (const line of lines) {
    const cells = line.split(",");
    requireShape(
      cells.length === 23 && cells.every((value) => !value || /^'[^"\p{Cc}\p{Cf}]+$/u.test(value)),
    );
    requireShape(
      cells[0] === `'${entity}` &&
        cells[1] === `'${command.asOf}` &&
        cells[2] === `'${command.zone}` &&
        cells[3] === `'${command.filter.tab}`,
    );
    for (const [key, index] of [
      ["category", 6],
      ["party", 7],
      ["venue", 8],
      ["currency", 9],
    ] as const)
      requireShape(!command.filter[key] || cells[index] === `'${command.filter[key]}`);
  }
}
export async function materialize(
  file: w.FilePart,
  command: ExportCommand,
  entity: string,
): Promise<Download> {
  const raw = atob(file.data);
  requireShape(raw.length <= 8 * 1024 * 1024 && btoa(raw) === file.data);
  const bytes = Uint8Array.from(raw, (c) => c.charCodeAt(0));
  requireShape(bytes[0] === 239 && bytes[1] === 187 && bytes[2] === 191);
  const digest = await crypto.subtle.digest("SHA-256", bytes);
  const hash = Array.from(new Uint8Array(digest), (n) => n.toString(16).padStart(2, "0")).join("");
  requireShape(hash === file.sha256);
  checkFile(new TextDecoder("utf-8", { fatal: true }).decode(bytes), file, command, entity);
  return { name: file.filename, blob: new Blob([bytes], { type: file.contentType }) };
}
export function downloadOnce(file: Download) {
  const url = URL.createObjectURL(file.blob);
  try {
    const link = document.createElement("a");
    link.download = file.name;
    link.href = url;
    link.click();
  } finally {
    URL.revokeObjectURL(url);
  }
}
