import { read, requireShape } from "@lpmm/contracts/operations";
import * as wire from "@lpmm/contracts/registry";
import type { Access } from "@lpmm/session/identity";
import { networkAllowed, validAddress } from "./address";
import { distinct } from "./Items";
import { fiat, partyAllowed, validObjectId, validReference, whole } from "./registry";

type Owner = wire.Recipient["ownerKind"];
type Base = { proof: string; reason: string; expectedVersion: string; id: string };
type Add = Base & {
  action: "CREATE";
  ownerKind: Owner;
  currency: string;
  channel: string;
  party?: string;
  bank?: wire.Bank;
  network?: string;
  address?: string;
};
export type RecipientCommand = {
  kind: "recipient";
  input: Add | (Base & { action: "DISABLE" });
  row?: wire.Recipient;
};
export function supported(row: wire.Entry, asset: string) {
  return row.channelType === "BANK" ? fiat.has(asset) : networkAllowed(asset, row.code);
}
export function ownerAllowed(access: Access, kind: Owner, party: string) {
  if (kind === "OWN") return !party && whole(access);
  return wire.codePattern.test(party) && partyAllowed(access, party);
}
type Target = {
  currency: string;
  channel: string;
  network: string | undefined;
  address: string | undefined;
  bank: unknown;
};
function checkTarget(row: Target) {
  if (row.bank)
    requireShape(fiat.has(row.currency) && row.network === undefined && row.address === undefined);
  else
    requireShape(
      row.channel === row.network &&
        !!row.address &&
        validAddress(row.currency, row.network, row.address),
    );
}
export function checkRecipients(
  page: ReturnType<typeof wire.recipients>,
  access: Access,
  filter: Record<string, string>,
) {
  requireShape(page.entity === access.profile.organization);
  distinct(page.items.map((row) => row.id));
  for (const row of page.items) {
    requireShape(validObjectId(row.id) && ownerAllowed(access, row.ownerKind, row.party));
    for (const key of ["id", "party", "ownerKind", "channel", "currency", "status"] as const)
      requireShape(!filter[key] || row[key] === filter[key]);
    checkTarget(row);
  }
}
export function recipientDispatch(access: Access, operationId: string, command: RecipientCommand) {
  const { input, row } = command;
  const payload = { ...input, operationId };
  requireShape(validObjectId(input.id) && validReference(input.proof));
  if (input.action === "CREATE") {
    const target = wire.addRecipient(payload);
    requireShape(access.profile.grants.includes("REGISTRY_READ"));
    requireShape(
      target.expectedVersion === "0" && ownerAllowed(access, target.ownerKind, target.party ?? ""),
    );
    checkTarget(target);
  } else {
    wire.disable(payload);
    requireShape(
      !!row &&
        row.status === "ACTIVE" &&
        row.id === input.id &&
        row.version === input.expectedVersion &&
        ownerAllowed(access, row.ownerKind, row.party),
    );
  }
  return {
    page: "recipients" as const,
    path: "/recipients",
    read: "BENEFICIARY_READ",
    grant: "RECIPIENT_MANAGE",
    body: JSON.stringify(payload),
  };
}
export function verifyRecipient(body: string, command?: RecipientCommand) {
  const result = read(wire.applied, body),
    row = result.audit;
  requireShape(
    row.section === "recipients" &&
      row.kind === "RECIPIENT_MANAGE" &&
      validObjectId(row.resourceId),
  );
  if (command) {
    requireShape(row.resourceId === command.input.id);
    requireShape(BigInt(row.version) === BigInt(command.input.expectedVersion) + 1n);
    requireShape(row.newValue === (command.input.action === "CREATE" ? "ACTIVE" : "DISABLED"));
  }
  return result;
}
