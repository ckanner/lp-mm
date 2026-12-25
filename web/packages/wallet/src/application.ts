import {
  checkKyc,
  checkKycDraft,
  type KycForm,
  type KycPlan,
  kycOwners,
  planKyc,
  planKycOwner,
} from "@lpmm/contracts/kyc";
import { type ApplicantType, kycFields } from "@lpmm/contracts/wallet";
import type { Attachment, Gateway, Input, Output, Session } from "./api";
import { refusalOf, WalletFailure } from "./api";
import { type Issue, issueOf } from "./issue";

type Values = Readonly<Record<string, string>>;
export type Owner = Readonly<{ ownerId: string; fields: Values }>;
type Answers = Readonly<{ fields: Values; owners: readonly Owner[] }>;
export type Content = Answers & Readonly<{ applicantType: string }>;
export type Draft = Output<"readKycDraft">;

/** One file on its way. It is gone from here once the server has it. */
export type Upload = Readonly<{
  attachmentId: string;
  slot: string;
  ownerId: string;
  file: File;
  state: "waiting" | "sending" | "failed";
  issue?: Issue;
  /** How often in a row the server had nowhere to put it. */
  faults?: number;
}>;

export type ApplicationState = Readonly<{
  type?: ApplicantType | undefined;
  forms: Readonly<Record<ApplicantType, Answers>>;
  /** Grows when other answers replace those on the page. */
  epoch: number;
  /** What the server had last. */
  draft?: Draft | undefined;
  papers: readonly Attachment[];
  uploads: readonly Upload[];
  /** Saved elsewhere while this page has changes of its own. */
  conflict?: Draft | undefined;
  /** What to correct, by the names of the preview. */
  flaws: readonly string[];
  /** Grows whenever there are flaws to look at anew. */
  attempt: number;
  /** Complete, but the scanner has not judged every document. */
  scanning: boolean;
  /** This page is older than the questions of the server. */
  outdated: boolean;
  /** The draft was saved for older questions, so its declaration has to be given anew. */
  renewed: boolean;
  /** Whatever is typed now would be lost with the answer. */
  submitting: boolean;
}>;

const none: Answers = { fields: {}, owners: [] };
const start: ApplicationState = {
  forms: { INDIVIDUAL: none, BUSINESS: none },
  epoch: 0,
  papers: [],
  uploads: [],
  flaws: [],
  attempt: 0,
  scanning: false,
  outdated: false,
  renewed: false,
  submitting: false,
};

/** Answers to these are given for one submission. A saved one is not taken over. */
const isDeclaration = (type: string) => type === "accepted";

function asked({ questions }: KycPlan, values: Values, declared: boolean): Values {
  return Object.fromEntries(
    questions
      .filter(({ type }) => declared || !isDeclaration(type))
      .map(({ id }) => [id, values[id] ?? ""] as const)
      .filter(([, value]) => value !== ""),
  );
}
/** What the current questions ask for, without anything else that was typed. */
function contentOf(type: ApplicantType, { fields, owners }: Answers, declared: boolean): Content {
  return {
    applicantType: type,
    fields: asked(planKyc(type, fields), fields, declared),
    owners: owners.map(({ ownerId, fields }) => ({
      ownerId,
      fields: asked(planKycOwner(fields), fields, declared),
    })),
  };
}
const bare = (draft: Draft) => contentOf(draft.applicantType as ApplicantType, draft, false);

const sorted = (values: Values) => Object.entries(values).sort(([a], [b]) => (a < b ? -1 : 1));
const textOf = ({ applicantType, fields, owners }: Content) =>
  JSON.stringify([
    applicantType,
    sorted(fields),
    owners.map(({ ownerId, fields }) => [ownerId, sorted(fields)]),
  ]);
const hasAnswers = ({ fields, owners }: Answers) =>
  [fields, ...owners.map((owner) => owner.fields)].some((all) => Object.keys(all).length > 0);

export const isWaiting = ({ scanStatus }: Attachment) => scanStatus === "QUARANTINED";
export const isHarmful = ({ scanStatus }: Attachment) => scanStatus === "REJECTED";
const samePlace = (a: Readonly<{ slot: string; ownerId: string }>) => (b: typeof a) =>
  a.slot === b.slot && a.ownerId === b.ownerId;
export const paperName = (slot: string, ownerId: string) =>
  `${ownerId ? `owners.${ownerId}.` : ""}attachments.${slot}`;

/** The places for documents that the current answers ask for. */
export function placesOf(type: ApplicantType, { fields, owners }: Answers): ReadonlySet<string> {
  return new Set([
    ...planKyc(type, fields).papers.map(({ slot }) => paperName(slot, "")),
    ...owners.flatMap((owner) =>
      planKycOwner(owner.fields).papers.map(({ slot }) => paperName(slot, owner.ownerId)),
    ),
  ]);
}

export type Application = ReturnType<typeof createApplication>;

/**
 * The application of the customer of this tab, in memory only. It outlives a look
 * at another page, but not the customer. The preview of the shared matrix says
 * what is missing. The server judges everything again.
 */
export function createApplication(gateway: Gateway, check: () => void) {
  let state = start;
  let customer: string | undefined;
  // The save whose outcome is open. The very same one may be sent again.
  let pending: Input<"saveKycDraft"> | undefined;
  // Sent again only while its answer is missing. Every other attempt is a new one.
  let submission: Input<"submitKyc"> | undefined;
  let unanswered = false;
  let life = new AbortController();
  // A file dialog may outlive the page behind it, and so has to be held here.
  let dialog: HTMLInputElement | undefined;
  // One document at a time is all that the server takes from a customer.
  let moving = false;
  const listeners = new Set<() => void>();

  function publish(next: Partial<ApplicationState>) {
    state = { ...state, ...next };
    for (const listener of listeners) listener();
  }
  const answersOf = () => (state.type ? state.forms[state.type] : none);
  const mine = (declared: boolean) => state.type && contentOf(state.type, answersOf(), declared);
  const today = () => new Date(gateway.now()).toISOString().slice(0, 10);

  function edited(): boolean {
    const content = mine(false);
    if (!content) return false;
    return state.draft ? textOf(content) !== textOf(bare(state.draft)) : hasAnswers(content);
  }
  function review(): string[] {
    const content = mine(true);
    if (!content) return [];
    const documents = state.papers.map(({ slot, ownerId }) =>
      ownerId ? { slot, ownerId } : { slot },
    );
    const harmful = state.papers
      .filter(isHarmful)
      .map(({ slot, ownerId }) => paperName(slot, ownerId));
    return [...new Set([...checkKyc({ ...content, documents }, today()), ...harmful])];
  }
  function flag(flaws: readonly string[]) {
    publish({ flaws, attempt: state.attempt + 1 });
  }
  /** Files for places that nobody asks for any more. One on its way is let through. */
  function wanted(type: ApplicantType, answers: Answers) {
    const places = placesOf(type, answers);
    return state.uploads.filter(
      (row) => row.state === "sending" || places.has(paperName(row.slot, row.ownerId)),
    );
  }
  function put(answers: Answers, papers = state.papers) {
    const { type, forms } = state;
    if (!type) return;
    const uploads = wanted(type, answers);
    publish({ papers, uploads, scanning: false, forms: { ...forms, [type]: answers } });
    if (!state.flaws.length) return;
    // What has been put right is no longer marked. Nothing new is, until asked.
    const left = new Set(review());
    publish({ flaws: state.flaws.filter((name) => left.has(name)) });
  }
  function adopt(found: Draft) {
    pending = undefined;
    const type = found.applicantType as ApplicantType;
    const answers = bare(found);
    publish({
      type,
      forms: { ...start.forms, [type]: answers },
      epoch: state.epoch + 1,
      draft: found,
      papers: found.attachments,
      uploads: wanted(type, answers),
      conflict: undefined,
      flaws: [],
      scanning: false,
    });
  }
  /** Takes in what the server has. Changes on this page are never overwritten. */
  function accept(found: Draft | undefined) {
    // Nothing is saved any more. The answers on this page can be saved again.
    if (!found) return publish({ draft: undefined, papers: [], conflict: undefined });
    if (found.schemaVersion !== kycFields.version) return publish({ outdated: true });
    const { draft } = state;
    const papers = found.attachments;
    if (draft?.applicationId === found.applicationId) {
      const newer = BigInt(found.revision) - BigInt(draft.revision);
      // An answer from before the last save says nothing new.
      if (newer < 0n) return;
      if (newer === 0n) return publish({ papers });
    }
    const content = mine(false);
    const arrived = pending && textOf(pending) === textOf(found);
    if (arrived || (content && textOf(content) === textOf(bare(found)))) {
      pending = undefined;
      return publish({ draft: found, papers, conflict: undefined });
    }
    if (!edited()) return adopt(found);
    pending = undefined;
    publish({ conflict: found });
  }
  async function read(session: Session) {
    const turn = life;
    const found = await gateway.call("readKycDraft", {}, session);
    if (turn === life) accept(found);
  }
  /** Another revision, or another version of the questions. */
  async function catchUp(session: Session) {
    const turn = life;
    try {
      await read(session);
    } catch (error) {
      // Nothing was saved, so it cannot be the revision.
      if (turn !== life || refusalOf(error)?.code !== "NOT_FOUND") throw error;
      publish({ outdated: true });
    }
  }
  const settled = () => !state.conflict && !state.outdated;

  async function transmit(request: Input<"saveKycDraft">, session: Session) {
    pending = request;
    const turn = life;
    try {
      const draft = await gateway.call("saveKycDraft", request, session);
      if (turn !== life) return;
      pending = undefined;
      publish({ draft, papers: draft.attachments });
    } catch (error) {
      const refusal = refusalOf(error);
      if (turn !== life || !refusal) throw error;
      pending = undefined;
      if (refusal.fields.length) flag(refusal.fields);
      if (refusal.code !== "KYC_STALE") throw error;
      await catchUp(session);
    }
  }
  /** Saves what is not saved yet. False: the customer has to decide something first. */
  async function push(session: Session, declared: boolean): Promise<boolean> {
    const { epoch } = state;
    // Somebody else may save, or the customer may type, while a save is under way.
    for (let round = 0; round < 5; round += 1) {
      if (pending) await transmit(pending, session);
      const content = mine(declared);
      if (!content || !settled()) return false;
      const { draft } = state;
      const saved = draft && textOf(declared ? draft : bare(draft));
      // Other answers have come in. They are saved, but nobody has declared them.
      if (saved === textOf(content) || epoch !== state.epoch) return true;
      const wrong = checkKycDraft({ ...content, documents: [] } satisfies KycForm);
      if (wrong.length) {
        flag(wrong);
        return false;
      }
      const baseRevision = draft?.revision ?? "0";
      await transmit({ baseRevision, schemaVersion: kycFields.version, ...content }, session);
    }
    throw new WalletFailure("KYC_STALE");
  }
  /**
   * The draft is unchanged, but was saved for older questions. Only a new save
   * makes it one of today. The customer has declared something about the older
   * ones, so nobody but the customer may declare it again.
   */
  async function renew({ revision }: Draft, session: Session, turn: AbortController) {
    const { forms } = state;
    const type = state.type as ApplicantType;
    const { fields, owners } = forms[type];
    const declarations = planKyc(type, fields).questions.filter((row) => isDeclaration(row.type));
    const kept = Object.entries(fields).filter(
      ([id]) => !declarations.some((row) => row.id === id),
    );
    const answers = { fields: Object.fromEntries(kept), owners };
    // Before the save, whose outcome may stay open.
    publish({ renewed: true, epoch: state.epoch + 1, forms: { ...forms, [type]: answers } });
    const content = contentOf(type, answers, false);
    await transmit(
      { baseRevision: revision, schemaVersion: kycFields.version, ...content },
      session,
    );
    if (turn === life) flag(review());
  }
  const replaceUpload = (attachmentId: string, next?: Upload) =>
    publish({
      uploads: state.uploads.flatMap((row) => {
        if (row.attachmentId !== attachmentId) return [row];
        return next ? [next] : [];
      }),
    });
  function fail(rows: readonly Upload[], issue: Issue) {
    for (const row of rows) replaceUpload(row.attachmentId, { ...row, state: "failed", issue });
    put(answersOf());
  }
  /** Judges a file before a byte of it leaves. */
  function attach(slot: string, ownerId: string, file: File) {
    const { maxBytes, mediaTypes } = kycFields.upload;
    const known = (mediaTypes as readonly string[]).includes(file.type) && file.size > 0;
    const wrong = known ? file.size > maxBytes && "ATTACHMENT_TOO_LARGE" : "ATTACHMENT_INVALID";
    const row = { attachmentId: crypto.randomUUID(), slot, ownerId, file };
    const others = state.uploads.filter((other) => !samePlace(row)(other));
    const next: Upload = wrong
      ? { ...row, state: "failed", issue: { kind: "refused", code: wrong } }
      : { ...row, state: "waiting" };
    publish({ scanning: false, uploads: [...others, next] });
  }
  /** Ends whatever is under way, and forgets every answer. */
  function clear() {
    life.abort();
    life = new AbortController();
    pending = undefined;
    submission = undefined;
    dialog = undefined;
    moving = false;
    const epoch = state.epoch + 1;
    publish({ ...start, epoch, type: undefined, draft: undefined, conflict: undefined });
  }
  async function transfer(row: Upload, session: Session) {
    const { attachmentId, slot, ownerId, file } = row;
    const turn = life;
    moving = true;
    replaceUpload(attachmentId, { ...row, state: "sending" });
    try {
      const purpose = { attachmentId, slot, ...(ownerId ? { ownerId } : {}) };
      const paper = await gateway.upload(purpose, file, session, turn.signal);
      if (turn !== life) return;
      moving = false;
      replaceUpload(attachmentId);
      const others = state.papers.filter((other) => !samePlace(row)(other));
      put(answersOf(), [...others, paper]);
    } catch (error) {
      if (turn !== life) return;
      moving = false;
      const issue = issueOf(error);
      const code = issue.kind === "refused" && issue.code;
      // Without a time of the server nothing is full there, but broken.
      if (issue.kind === "refused" && code === "UNAVAILABLE" && issue.until === undefined) {
        const faults = (row.faults ?? 0) + 1;
        const until = gateway.now() + 5000 * 2 ** Math.min(faults - 1, 6);
        return fail([{ ...row, faults }], { ...issue, until });
      }
      fail([{ ...row, faults: 0 }], issue);
      if (code === "UNAUTHENTICATED") check();
    }
  }

  async function hand(session: Session, turn: AbortController) {
    // By now this page may belong to another customer.
    if (!(await push(session, true)) || turn !== life) return "same" as const;
    // What came in from elsewhere may lack something, first of all the declaration.
    const wrong = review();
    if (wrong.length) {
      flag(wrong);
      return "same" as const;
    }
    const draft = state.draft as Draft;
    const { applicationId, revision } = draft;
    if (submission?.applicationId !== applicationId || submission.revision !== revision) {
      submission = { clientSubmissionId: crypto.randomUUID(), applicationId, revision };
      unanswered = false;
    }
    try {
      await gateway.call("submitKyc", submission, session);
    } catch (error) {
      const refusal = refusalOf(error);
      if (turn !== life) throw error;
      if (!refusal) {
        unanswered = true;
        throw error;
      }
      // Refused before anybody looked for the one whose answer is missing.
      if (!unanswered || !early.has(refusal.code)) submission = undefined;
      const { code, fields } = refusal;
      const older = code === "KYC_STALE";
      if (older) await catchUp(session);
      // It judged the documents. Whether this page can read them again or not,
      // the refusal stands.
      else if (fields.length) await Promise.allSettled([read(session)]);
      if (turn !== life) throw error;
      // A document that is still being checked is nothing to correct.
      if (code === "ATTACHMENT_PENDING") {
        publish({ scanning: true });
        return "same" as const;
      }
      const flaws = older && settled() ? review() : fields;
      if (flaws.length) flag(flaws);
      else if (older && settled() && state.draft === draft) await renew(draft, session, turn);
      // Otherwise the page has to say why nothing happened.
      const said = !settled() || (older && state.flaws.length);
      if (said) return "same" as const;
      throw error;
    }
    // Nothing of it is needed here any more. Every tab reads the progress anew.
    if (turn === life) clear();
    return "changed" as const;
  }

  return {
    read: () => state,
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    today,
    review,
    flag,
    accept,
    attach,
    /** Whether leaving this site would lose something. */
    unsaved: () => edited() || state.uploads.length > 0,
    /** Belongs to one customer. Somebody else, or nobody, starts from nothing. */
    own(uid: string | undefined) {
      if (uid === customer) return;
      customer = uid;
      clear();
    },
    clear,
    /** The answer of a field, by the name that the preview gives to it. */
    value(name: string): string {
      const { fields, owners } = answersOf();
      const [, ownerId, id] = /^owners\.([^.]+)\.(.+)$/.exec(name) ?? [];
      const all = ownerId ? owners.find((owner) => owner.ownerId === ownerId)?.fields : fields;
      return all?.[id ?? name] ?? "";
    },
    write(name: string, value: string) {
      const { fields, owners } = answersOf();
      const [, ownerId, id = ""] = /^owners\.([^.]+)\.(.+)$/.exec(name) ?? [];
      if (!ownerId) return put({ owners, fields: { ...fields, [name]: value } });
      put({
        fields,
        owners: owners.map((owner) =>
          owner.ownerId === ownerId ? { ownerId, fields: { ...owner.fields, [id]: value } } : owner,
        ),
      });
    },
    choose(type: ApplicantType) {
      const { forms } = state;
      const listed = forms[type].owners.length >= kycOwners(type).min;
      const owners = listed ? forms[type].owners : [{ ownerId: crypto.randomUUID(), fields: {} }];
      publish({ type, flaws: [] });
      put({ fields: forms[type].fields, owners });
    },
    addOwner(): string {
      const { fields, owners } = answersOf();
      const ownerId = crypto.randomUUID();
      put({ fields, owners: [...owners, { ownerId, fields: {} }] });
      return ownerId;
    },
    dropOwner(ownerId: string) {
      const { fields, owners } = answersOf();
      put({ fields, owners: owners.filter((owner) => owner.ownerId !== ownerId) });
    },
    /** Goes on with the answers of this page, on top of the revision found. */
    keep() {
      const { conflict } = state;
      if (conflict) publish({ draft: conflict, papers: conflict.attachments, conflict: undefined });
    },
    take() {
      if (state.conflict) adopt(state.conflict);
    },
    /** What this page would send, to compare it with what was saved. */
    content: () => mine(false),

    // The writes below run one at a time, in the lane of the desk.
    async save(session: Session) {
      await push(session, false);
      return "same" as const;
    },
    async refresh(session: Session) {
      publish({ scanning: false });
      await read(session);
      return "same" as const;
    },
    async submit(session: Session) {
      const turn = life;
      publish({ scanning: false, renewed: false, submitting: true });
      try {
        return await hand(session, turn);
      } finally {
        if (turn === life) publish({ submitting: false });
      }
    },
    async remove({ attachmentId }: Attachment, session: Session) {
      try {
        await gateway.call("deleteAttachment", { attachmentId }, session);
      } catch (error) {
        if (refusalOf(error)?.code !== "NOT_FOUND") throw error;
      }
      const papers = state.papers.filter((paper) => paper.attachmentId !== attachmentId);
      put(answersOf(), papers);
      return "same" as const;
    },

    pick(slot: string, ownerId: string) {
      const input = document.createElement("input");
      input.type = "file";
      input.accept = kycFields.upload.mediaTypes.join(",");
      const turn = life;
      input.addEventListener("change", () => {
        const file = input.files?.[0];
        if (file && turn === life) attach(slot, ownerId, file);
      });
      dialog = input;
      dialog.click();
    },
    discard: ({ attachmentId }: Upload) => replaceUpload(attachmentId),
    /** The same file under the same number. The server answers a second time alike. */
    retry(row: Upload) {
      const { issue: _, ...rest } = row;
      replaceUpload(row.attachmentId, { ...rest, state: "waiting" });
    },
    /** Moves the next file on, if nothing else is under way. */
    pump(session: Session, submit: (task: () => Promise<"same">) => void) {
      const { draft, uploads } = state;
      const waiting = uploads.filter((row) => row.state === "waiting");
      const [next] = waiting;
      if (!next || !settled() || moving) return;
      if (!navigator.onLine) return fail(waiting, { kind: "offline" });
      const known =
        draft?.applicantType === state.type &&
        (!next.ownerId || draft?.owners.some((owner) => owner.ownerId === next.ownerId));
      if (known) return void transfer(next, session);
      // The server takes a document only for a draft that has a place for it.
      submit(async () => {
        try {
          if (!(await push(session, false)) && settled()) fail(waiting, wrongForm);
        } catch (error) {
          fail(waiting, issueOf(error));
          throw error;
        }
        return "same";
      });
    },
  };
}
const early = new Set<string>(["UNAUTHENTICATED", "FORBIDDEN", "RATE_LIMITED", "UNAVAILABLE"]);
const wrongForm: Issue = { kind: "refused", code: "INVALID_REQUEST" };
