import type { MessageKey } from "@lpmm/contracts/wallet";
import type { Attachment } from "./api";
import type { Issue } from "./issue";

// Everything that this page infers because the contract does not say it yet:
// whether an application may be sent in again, whether bank accounts can be
// opened, whether a document still waits for the scanner, and why a document
// cannot be stored. Replace it here once the contract names them.

/** Whether the customer may change the application. The server decides again. */
export const isEditable = (status: string) =>
  status === "UNSUBMITTED" || status.startsWith("REJECTED_");

/** A status that opens other pages than this one. */
export const isSettled = (status: string) => status === "ACTIVE" || status === "SUSPENDED";

const notes: Readonly<Record<string, MessageKey>> = {
  APPROVED_INTERNAL: "kyc.next.APPROVED_INTERNAL",
  APPROVED_KYC_VENDOR: "kyc.next.APPROVED_KYC_VENDOR",
};
export const noteOf = (status: string): MessageKey | undefined => notes[status];

export const isWaiting = ({ scanStatus }: Attachment) => scanStatus === "QUARANTINED";
export const isHarmful = ({ scanStatus }: Attachment) => scanStatus === "REJECTED";

/** No document store and no free place answer alike. Neither promises a later success. */
export const isClosed = (issue: Issue) => issue.kind === "refused" && issue.code === "UNAVAILABLE";
