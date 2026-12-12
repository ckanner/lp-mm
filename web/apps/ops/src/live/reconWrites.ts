import { changed, read, requireShape } from "@lpmm/contracts/operations";
import * as w from "@lpmm/contracts/reconboard";
import type { Access } from "@lpmm/session/identity";
import { acceptsPosting, boardAccess, checkLine, compact, validBank } from "./reconChecks";

type RecordOf = { proof: string; reason: string };
export type ReconAction = { page: w.Page; row: w.Line } & (
  | { kind: "observe"; input: RecordOf & { amount: string } }
  | { kind: "explain"; input: RecordOf & { journalId?: string } }
);
export function bankable(row: w.Line) {
  return row.code === "RECON-09" && row.field === "BALANCE" && !!row.account;
}
export function explainable(row: w.Line) {
  return row.severity === "RED" && !row.verification;
}
export function reconAction(access: Access, operationId: string, action: ReconAction) {
  const { page, row, input } = action;
  const { batch, asOf, day } = w.page(page);
  requireShape(
    boardAccess(access) && page.entity === access.profile.organization && page.items.includes(row),
  );
  checkLine(page, row);
  const shared = { operationId, batch, expectedVersion: row.version };
  const dispatch = { page: "reconboard", read: "RECON_READ" } as const;
  if (action.kind === "observe") {
    requireShape(bankable(row) && validBank(action.input.amount, row.asset));
    const body = w.bank({
      ...shared,
      ...input,
      day,
      asOf,
      account: row.account,
      asset: row.asset,
      amount: compact(action.input.amount),
    });
    return {
      ...dispatch,
      path: `/reconciliations/${batch}/banks`,
      grant: "RECON_BANK",
      body: JSON.stringify(body),
    };
  }
  requireShape(explainable(row) && (action.input.journalId === undefined || acceptsPosting(row)));
  const body = w.verify({ ...shared, ...input, findingId: row.id });
  return {
    ...dispatch,
    path: `/reconciliations/${batch}/verifications`,
    grant: "RECON_VERIFY",
    body: JSON.stringify(body),
  };
}
export function verifyRecon(body: string, action?: ReconAction) {
  const result = read(changed, body),
    { audit } = result;
  w.note(audit.reason);
  requireShape(audit.section === "reconciliations" && w.issuePattern.test(audit.resourceId));
  if (action)
    requireShape(
      audit.reason === action.input.reason &&
        audit.resourceId === action.row.id &&
        audit.currency === action.row.asset,
    );
  if (audit.kind === "RECON_BANK") {
    requireShape(
      audit.resourceId.startsWith("K-") &&
        validBank(audit.newValue, audit.currency) &&
        (!audit.oldValue || validBank(audit.oldValue, audit.currency)),
    );
    if (action)
      requireShape(
        action.kind === "observe" &&
          audit.version === String(BigInt(action.row.version) + 1n) &&
          audit.newValue === compact(action.input.amount) &&
          audit.oldValue === action.row.observed,
      );
  } else {
    requireShape(
      audit.kind === "RECON_VERIFY" && audit.oldValue === "OPEN" && audit.newValue === "VERIFIED",
    );
    if (action) requireShape(action.kind === "explain" && audit.version === action.row.version);
  }
  return result;
}
