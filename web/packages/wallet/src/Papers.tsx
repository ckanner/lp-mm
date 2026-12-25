import type { KycPaper } from "@lpmm/contracts/kyc";
import { kycFields, type ScanStatus } from "@lpmm/contracts/wallet";
import type { Session } from "./api";
import { type ApplicationState, isHarmful, isWaiting, paperName } from "./application";
import { Press, Problem, useLeft, type Visit, Wait } from "./Form";
import { formatTime } from "./format";
import { hintOf, labelOf, textAt } from "./labels";
import { useText } from "./text";

const mega = 1 << 20;
const sizeOf = (bytes: number) =>
  bytes < mega ? `${Math.ceil(bytes / 1024)} KB` : `${(bytes / mega).toFixed(1)} MB`;

export type Desk = Readonly<{
  visit: Visit;
  session: Session;
  state: ApplicationState;
  /** Something else has to end, or to be decided, first. */
  blocked: boolean;
}>;

/** Sending the same file once more cannot help. */
const final = new Set<string>([
  "ATTACHMENT_INVALID",
  "ATTACHMENT_TOO_LARGE",
  "CONFLICT",
  "UPLOADS_CLOSED",
]);

/** One document: what it is for, where it is, and what can be done about it. */
function Paper({ visit, session, state, blocked, slot, ownerId, must, extra }: PaperProps) {
  const { locale, t } = useText();
  const { application } = visit.desk;
  const place = (row: { slot: string; ownerId: string }) =>
    row.slot === slot && row.ownerId === ownerId;
  const paper = state.papers.find(place);
  const upload = state.uploads.find(place);
  const sending = upload?.state === "sending";
  const name = paperName(slot, ownerId);
  const label = extra ? labelOf(t, state, name) : textAt(t, `kyc.slot.${slot}`);
  const hint = hintOf(t, `kyc.slot.${slot}`, must);
  const issue = upload?.issue;
  const refused = issue?.kind === "refused" ? issue : undefined;
  const again = !refused || !final.has(refused.code);
  // The time is that of the server only when nothing has gone wrong there. The draft
  // before the file may be refused as well, and that has no time at all.
  const full = refused?.code === "UNAVAILABLE" && refused.until !== undefined && !upload?.faults;
  const said = full ? "kyc.paper.busy" : refused?.code === "UPLOADS_CLOSED" && "kyc.paper.closed";
  const left = useLeft(visit.desk, refused?.until);
  let now = t("kyc.paper.missing");
  if (upload) now = t(`kyc.paper.${upload.state}`);
  else if (paper) now = t(`scanStatus.${paper.scanStatus as ScanStatus}`);
  const frozen = state.conflict !== undefined || state.outdated;
  return (
    <li className="kyc-paper">
      <div>
        <strong>{label}</strong>
        {hint && <small>{hint}</small>}
        <span role="status">{now}</span>
        {paper && (
          <small>
            {sizeOf(paper.size)} · {formatTime(paper.uploadedAt, locale)}
          </small>
        )}
        {paper && isHarmful(paper) && !upload && (
          <p className="wallet-wrong">{t("kyc.paper.harmful")}</p>
        )}
        {!paper && !upload && state.flaws.includes(name) && (
          <p className="wallet-wrong">{t("kyc.paper.required")}</p>
        )}
        {issue &&
          (said ? (
            <p role="alert">{t(said)}</p>
          ) : (
            <Problem
              visit={{ ...visit, work: { view: visit.work.view, issue } }}
              unknown="kyc.paper.unknown"
            />
          ))}
        {refused?.until !== undefined && <Wait left={left} />}
      </div>
      <div className="kyc-actions">
        {upload?.state === "failed" && again && (
          <Press
            type="button"
            className="wallet-plain"
            blocked={frozen || left > 0}
            aria-label={`${t("kyc.paper.retry")} ${label}`}
            onClick={() => {
              if (!frozen && left === 0) application.retry(upload);
            }}
          >
            {t("kyc.paper.retry")}
          </Press>
        )}
        {upload?.state === "failed" && (
          <button
            type="button"
            className="wallet-plain"
            aria-label={`${t("kyc.paper.discard")} ${label}`}
            onClick={(event) => {
              // This button goes away with the file.
              event.currentTarget.parentElement?.querySelector<HTMLElement>("[name]")?.focus();
              application.discard(upload);
            }}
          >
            {t("kyc.paper.discard")}
          </button>
        )}
        {!extra && (
          <Press
            type="button"
            name={name}
            className="wallet-plain"
            blocked={frozen || sending}
            aria-label={`${t(paper ? "kyc.paper.replace" : "kyc.paper.choose")} ${label}`}
            onClick={() => {
              if (!frozen && !sending) application.pick(slot, ownerId);
            }}
          >
            {t(paper ? "kyc.paper.replace" : "kyc.paper.choose")}
          </Press>
        )}
        {paper && (
          <Press
            type="button"
            name={extra ? name : undefined}
            className="wallet-plain"
            blocked={blocked}
            aria-label={`${t("kyc.paper.remove")} ${label}`}
            onClick={() => {
              if (!blocked) visit.desk.submit(() => application.remove(paper, session));
            }}
          >
            {t("kyc.paper.remove")}
          </Press>
        )}
      </div>
    </li>
  );
}
type PaperProps = Desk &
  Readonly<{ slot: string; ownerId: string; must: boolean; extra?: boolean }>;

/** The documents of the applicant or of one owner, as the matrix asks for them. */
export function Papers({
  rows,
  ownerId,
  ...desk
}: Desk & { rows: readonly KycPaper[]; ownerId: string }) {
  return (
    <ul className="kyc-papers">
      {rows.map(({ slot, must }) => (
        <Paper key={slot} {...desk} slot={slot} ownerId={ownerId} must={must} />
      ))}
    </ul>
  );
}

/** Documents that no question asks for any more. The customer decides, not the page. */
export function Extras({ known, ...desk }: Desk & { known: ReadonlySet<string> }) {
  const { t } = useText();
  const { state } = desk;
  const rows = state.papers.filter(({ slot, ownerId }) => !known.has(paperName(slot, ownerId)));
  if (!rows.length) return null;
  return (
    <div className="notice kyc-extra">
      <h3>{t("kyc.papers.extra")}</h3>
      <p>{t("kyc.papers.extraHint")}</p>
      <ul className="kyc-papers">
        {rows.map(({ attachmentId, slot, ownerId }) => (
          <Paper key={attachmentId} {...desk} slot={slot} ownerId={ownerId} must extra />
        ))}
      </ul>
    </div>
  );
}

export function PapersIntro({ visit, session, state, blocked }: Desk) {
  const { t } = useText();
  const { desk } = visit;
  return (
    <>
      <p>{t("kyc.papers.hint", { size: String(kycFields.upload.maxBytes / mega) })}</p>
      {state.papers.some(isWaiting) && (
        <Press
          type="button"
          className="wallet-plain"
          blocked={blocked}
          onClick={() => {
            if (!blocked) desk.submit(() => desk.application.refresh(session));
          }}
        >
          {t("kyc.scan.refresh")}
        </Press>
      )}
    </>
  );
}
