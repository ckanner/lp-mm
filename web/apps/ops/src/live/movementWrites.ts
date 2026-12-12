import { movementReceipt } from "@lpmm/contracts/books";
import * as w from "@lpmm/contracts/movements";
import { read, requireShape } from "@lpmm/contracts/operations";
import { cashPattern } from "@lpmm/contracts/reconboard";
import * as registry from "@lpmm/contracts/registry";
import type { Access } from "@lpmm/session/identity";
import { verifyPreview } from "./movementPlan";
import { checked, customer, type Payment, validate } from "./movements";

export type DisclosureRequest = { kind: "payee"; payment: Payment; proof: string };
export type RegistrationRequest = {
  kind: "move";
  payment: Payment;
  plan: w.Preview;
  confirmed: boolean;
};
export function prepareMovement(access: Access, operationId: string, command: RegistrationRequest) {
  const { payment, plan, confirmed } = command;
  const { request } = payment;
  validate(access, payment, "submit");
  verifyPreview(request, plan);
  requireShape(operationId === request.operationId && (!plan.warnings.length || confirmed));
  const body = w.submit({ ...request, snapshot: plan.snapshot });
  return {
    read: "CASH_READ",
    grant: "CASH_REGISTER",
    page: "movements",
    path: "/movements",
    body: JSON.stringify(body),
  } as const;
}
export function prepareDisclosure(access: Access, operationId: string, command: DisclosureRequest) {
  const { payment, proof } = command;
  validate(access, payment, "reveal");
  const { request } = payment;
  const leg = checked(request.legs[0]);
  requireShape(operationId !== request.operationId);
  const body = w.reveal({
    operationId,
    proof,
    reason: request.reason,
    action: "REVEAL",
    target: "RECIPIENT",
    id: leg.recipientId,
    expectedVersion: leg.recipientVersion,
    movementId: request.operationId,
    legId: leg.legId,
    currency: leg.currency,
    amount: leg.amount.slice(1),
    ledgerKey: leg.ledgerKey,
    externalId: leg.externalId,
    externalRevision: leg.externalVersion,
  });
  return {
    read: "BENEFICIARY_READ",
    grant: "BANK_REVEAL",
    page: "payee",
    path: "/bank-reveals",
    body: JSON.stringify(body),
  } as const;
}
export function verifyDisclosure(body: string, command?: DisclosureRequest) {
  const { receipt, disclosure } = command
    ? read(registry.revealed, body)
    : { receipt: read(registry.applied, body), disclosure: undefined };
  const { audit } = receipt;
  requireShape(
    audit.kind === "BANK_REVEAL" &&
      audit.section === "recipients" &&
      audit.oldValue === "MASKED" &&
      audit.newValue === "DISCLOSED_ONCE",
  );
  if (command) {
    const { request, directory } = command.payment;
    const out = checked(request.legs[0]);
    requireShape(
      audit.reason === request.reason &&
        audit.resourceId === out.recipientId &&
        audit.version === out.recipientVersion,
    );
    if (disclosure) {
      const target = directory.recipients.find((x) => x.id === out.recipientId);
      requireShape(
        disclosure.revealId === receipt.operationId &&
          disclosure.number.slice(-4) === target?.bank?.last4 &&
          disclosure.expiresAt > audit.effectiveAt,
      );
    }
  }
  return { ...receipt, disclosure };
}
// Retain only the immutable request, masked payee and expiring authorization.
// Neither the returned number nor the original response survives acknowledgement.
export function approved(payment: Payment, disclosure: registry.Disclosure): Payment {
  const [out, ...rest] = payment.request.legs;
  const request = w.request({
    ...payment.request,
    legs: [{ ...out, revealId: disclosure.revealId }, ...rest],
  });
  return { request, directory: payment.directory, expiresAt: disclosure.expiresAt };
}
export function verifyMovement(body: string, command?: RegistrationRequest) {
  const receipt = read(movementReceipt, body);
  const { operationId, current, journal, audit } = receipt;
  requireShape(
    audit.section === "cash" &&
      audit.kind === "CASH_REGISTER" &&
      audit.resourceId === operationId &&
      audit.version === "1" &&
      registry.safeName(audit.reason),
  );
  requireShape(
    audit.oldValue === "UNPOSTED" &&
      audit.newValue === "POSTED" &&
      !!current &&
      cashPattern.test(current.journalId) &&
      !current.reverses &&
      current.status === "POSTED",
  );
  requireShape(!!journal === customer(current.kind));
  if (journal)
    requireShape(
      journal.id === current.journalId &&
        journal.version === "1" &&
        journal.actor === audit.actor &&
        journal.operationId === operationId &&
        !journal.reverses &&
        journal.reason === audit.reason &&
        journal.asset === audit.currency &&
        journal.source === journal.proof &&
        w.label(journal.proof),
    );
  if (command) {
    const {
      plan,
      payment: { request },
    } = command;
    requireShape(current.kind === request.kind && audit.reason === request.reason);
    const leg = checked(request.legs[0]);
    const currency = plan.entries.every((e) => e.currency === leg.currency) ? leg.currency : "";
    requireShape(audit.currency === currency);
    if (journal) {
      requireShape(journal.amount === leg.amount.replace(/^-/, "") && journal.proof === leg.proof);
      const debit = plan.entries.find((e) => e.side === "D"),
        credit = plan.entries.find((e) => e.side === "C");
      requireShape(journal.debit === debit?.ledgerKey && journal.credit === credit?.ledgerKey);
    }
  }
  return receipt;
}
