import { readFileSync } from "node:fs";
import { checkKyc, type KycForm } from "@lpmm/contracts/kyc";
import { kycFields } from "@lpmm/contracts/wallet";
import type { Attachment, Input, Output } from "../src/api";
import { type Draft, paperName } from "../src/application";
import { WalletFailure } from "../src/session";
import { gatewayOf } from "./sample";

/** Synthetic people and companies of the shared samples. */
export const forms = (
  JSON.parse(readFileSync("../contracts/examples/kyc.json", "utf8")) as {
    forms: Record<"china" | "america" | "elsewhere" | "company", KycForm>;
  }
).forms;

const uuid = (n: number) => `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`;
export const paperOf = (n: number, slot: string, more: Partial<Attachment> = {}): Attachment => ({
  attachmentId: uuid(n),
  slot,
  ownerId: "",
  mediaType: "image/png",
  size: 2048,
  sha256: "a".repeat(64),
  scanStatus: "CLEAN",
  uploadedAt: "2026-12-24T01:00:00.000Z",
  ...more,
});
/** A saved application that lacks nothing but the declaration. */
export function draftOf(name: keyof typeof forms, more: Partial<Draft> = {}): Draft {
  const { applicantType, fields, owners = [], documents } = forms[name];
  const { declaration: _, ...rest } = fields;
  return {
    applicationId: uuid(900),
    revision: "3",
    applicantType,
    schemaVersion: kycFields.version,
    fields: rest,
    owners: owners.map(({ ownerId, fields }) => ({ ownerId, fields: { ...fields } })),
    attachments: documents.map(({ slot, ownerId = "" }, i) => paperOf(i + 1, slot, { ownerId })),
    savedAt: "2026-12-24T02:00:00.000Z",
    ...more,
  };
}
export const stale = () => new WalletFailure("KYC_STALE");

/**
 * Answers like the server: one draft, saved as a whole on top of its last revision.
 * Whoever reads it is told the version of today, but it is submitted under the one
 * that it was saved for.
 */
export function kycServer(draft?: Draft, progress: Partial<Output<"readKyc">> = {}) {
  const server = {
    draft,
    savedFor: draft?.schemaVersion ?? kycFields.version,
    progress: {
      applicationId: uuid(900),
      version: 0,
      applicantType: draft?.applicantType ?? "INDIVIDUAL",
      status: "UNSUBMITTED",
      stages: [],
      canResubmit: false,
      bankingOpen: false,
      ...progress,
    } as Output<"readKyc">,
    submitted: [] as Input<"submitKyc">[],
    /** Another tab, or another device, saves. */
    change(fields: Readonly<Record<string, string>>, more: Partial<Draft> = {}) {
      const last = server.draft ?? draftOf("elsewhere");
      const revision = String(BigInt(last.revision) + 1n);
      server.draft = { ...last, revision, fields: { ...last.fields, ...fields }, ...more };
    },
  };
  function saved(): Draft {
    if (!server.draft) throw new WalletFailure("NOT_FOUND");
    return server.draft;
  }
  const gateway = gatewayOf(null, {
    readKyc: () => server.progress,
    readKycDraft: saved,
    saveKycDraft({ baseRevision, ...content }) {
      if (content.schemaVersion !== (server.draft?.schemaVersion ?? kycFields.version))
        throw stale();
      const { draft } = server;
      const text = ({ applicantType, fields, owners }: Pick<Draft, keyof typeof content>) =>
        JSON.stringify([applicantType, Object.entries(fields).sort(), owners]);
      // The very same change again, after its answer was lost.
      const again =
        draft &&
        BigInt(baseRevision) + 1n === BigInt(draft.revision) &&
        server.savedFor === content.schemaVersion &&
        text(draft) === text(content);
      if (again) return draft;
      if (baseRevision !== (draft?.revision ?? "0")) throw stale();
      server.draft = {
        applicationId: uuid(900),
        attachments: server.draft?.attachments ?? [],
        ...content,
        revision: String(BigInt(baseRevision) + 1n),
        savedAt: "2026-12-24T03:00:00.000Z",
      };
      server.savedFor = content.schemaVersion;
      return server.draft;
    },
    submitKyc(input) {
      const { revision, attachments, schemaVersion, ...form } = saved();
      if (input.revision !== revision || server.savedFor !== schemaVersion) throw stale();
      const documents = attachments.map(({ slot, ownerId }) =>
        ownerId ? { slot, ownerId } : { slot },
      );
      const named = (status: string) =>
        attachments
          .filter((paper) => paper.scanStatus === status)
          .map((paper) => paperName(paper.slot, paper.ownerId));
      const today = new Date().toISOString().slice(0, 10);
      const wrong = [...checkKyc({ ...form, documents }, today), ...named("REJECTED")];
      if (wrong.length) throw new WalletFailure("KYC_INCOMPLETE", undefined, wrong);
      const waiting = named("QUARANTINED");
      if (waiting.length) throw new WalletFailure("ATTACHMENT_PENDING", undefined, waiting);
      server.submitted.push(input);
      server.progress = { ...server.progress, status: "PENDING_INTERNAL", canResubmit: false };
      return server.progress;
    },
    deleteAttachment({ attachmentId }) {
      const { attachments } = saved();
      if (!attachments.some((paper) => paper.attachmentId === attachmentId))
        throw new WalletFailure("NOT_FOUND");
      server.draft = {
        ...saved(),
        attachments: attachments.filter((paper) => paper.attachmentId !== attachmentId),
      };
      return {};
    },
  });
  gateway.upload.mockImplementation(async ({ attachmentId, slot, ownerId = "" }, file) => {
    const paper = paperOf(0, slot, {
      attachmentId,
      ownerId,
      size: file.size,
      mediaType: file.type,
      scanStatus: "QUARANTINED",
    });
    const others = saved().attachments.filter(
      (other) => other.slot !== slot || other.ownerId !== ownerId,
    );
    server.draft = { ...saved(), attachments: [...others, paper] };
    return paper;
  });
  return { server, gateway };
}
export const image = (name = "sample.png", type = "image/png", size = 2048) =>
  new File([new Uint8Array(size)], name, { type });
