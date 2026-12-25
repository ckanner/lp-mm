import * as wire from "@lpmm/contracts/operations";
import type { Access } from "@lpmm/session/identity";
import type { Case, ReviewReceipt } from "./reviewPages";

export type ResumeCommand = {
  kind: "hedge-resume";
  externalId: string;
  clientId: string;
  input: Omit<ReturnType<typeof wire.hedgeResume>, "operationId">;
};

// The same authority that lets hedges out again after a halt.
export function canResume({ profile }: Access) {
  return (
    profile.role === "operator" &&
    profile.tradingLead &&
    ["EXTERNAL_READ", "RESUME_SENDING", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"].every((grant) =>
      profile.grants.includes(grant),
    )
  );
}

// What the operator read is what the operator confirms.
export function resumeCommand(item: Case, reason: string): ResumeCommand {
  wire.requireShape(item.resume?.status === "REQUIRED");
  return {
    kind: "hedge-resume",
    externalId: item.externalId,
    clientId: item.clientId,
    input: {
      expectedVersion: item.revision,
      terminal: item.resume.terminal,
      filled: item.confirmed,
      reason,
    },
  };
}

export function verifyResume({ audit, status, current }: ReviewReceipt, command?: ResumeCommand) {
  wire.requireShape("resume" in current && current.resume?.status === "CONFIRMED");
  wire.requireShape(
    status === "APPLIED" &&
      audit.section === "external" &&
      audit.version === current.revision &&
      audit.oldValue === current.resume.terminal &&
      audit.newValue === "RESUMED",
  );
  if (command)
    wire.requireShape(
      current.externalId === command.externalId &&
        current.clientId === command.clientId &&
        current.revision === command.input.expectedVersion &&
        current.resume.terminal === command.input.terminal &&
        current.confirmed === command.input.filled,
    );
}
