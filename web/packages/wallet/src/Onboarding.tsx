import type { KycStageName, KycStatus, StageStatus } from "@lpmm/contracts/wallet";
import { useEffect, useState } from "react";
import { Apply } from "./Apply";
import type { Output } from "./api";
import { formatTime } from "./format";
import { Load } from "./Load";
import { Step } from "./Mail";
import type { Own } from "./Settings";
import { isEditable, isSettled, noteOf } from "./standing";
import { useText } from "./text";

type Progress = Output<"readKyc">;

function Stages({ progress }: { progress: Progress }) {
  const { locale, t } = useText();
  return (
    <ol className="kyc-stages">
      {progress.stages.map(({ stage, status, decidedAt }) => (
        <li key={stage} data-status={status}>
          <strong>{t(`stage.${stage as KycStageName}`)}</strong>
          <span>{t(`stageStatus.${status as StageStatus}`)}</span>
          {decidedAt && <small>{formatTime(decidedAt, locale)}</small>}
        </li>
      ))}
    </ol>
  );
}

function Standing({
  visit,
  session,
  progress,
  refresh,
}: Own & { progress: Progress | undefined; refresh: () => void }) {
  const { locale, t } = useText();
  const { desk } = visit;
  const status = progress?.status ?? session.kycStatus;
  useEffect(() => {
    // The session is older than the decision. It opens or closes other pages.
    if (isSettled(status) && status !== session.kycStatus) desk.doubt(session.csrf);
  }, [desk, session, status]);
  const editable = isEditable(status);
  useEffect(() => {
    // Sent in from another tab. What is left on this one can change nothing.
    if (!editable) desk.application.clear();
  }, [desk, editable]);
  const rejected = editable && status !== "UNSUBMITTED";
  const note = noteOf(status);
  return (
    <>
      {(!editable || rejected) && (
        <Step title={t("kyc.progress")}>
          <dl className="facts">
            <div>
              <dt>{t("account.kycStatus")}</dt>
              <dd>{t(`kycStatus.${status as KycStatus}`)}</dd>
            </div>
            {progress?.submittedAt && (
              <div>
                <dt>{t("kyc.submittedAt")}</dt>
                <dd>{formatTime(progress.submittedAt, locale)}</dd>
              </div>
            )}
            {rejected && (
              <div>
                <dt>{t("kyc.reason")}</dt>
                <dd>{progress?.rejectionReason ?? t("kyc.reason.none")}</dd>
              </div>
            )}
          </dl>
          {progress && <Stages progress={progress} />}
          {note && <p>{t(note)}</p>}
          {!editable && !isSettled(status) && <p>{t("kyc.locked")}</p>}
          {rejected && <p>{t("kyc.again")}</p>}
          {!editable && (
            <button type="button" className="wallet-plain" onClick={refresh}>
              {t("kyc.refresh")}
            </button>
          )}
        </Step>
      )}
      {editable && (
        <Load visit={visit} name="readKycDraft">
          {(draft) => <Apply visit={visit} session={session} draft={draft} again={rejected} />}
        </Load>
      )}
    </>
  );
}

/** The way to an account: the application, and how far it has come. */
export function Onboarding({ visit, session }: Own) {
  const { t } = useText();
  const [round, again] = useState(0);
  return (
    <>
      {visit.sandbox && <p className="notice kyc-sandbox">{t("kyc.sandbox")}</p>}
      <Load key={round} visit={visit} name="readKyc">
        {(progress) => (
          <Standing
            visit={visit}
            session={session}
            progress={progress}
            refresh={() => again(round + 1)}
          />
        )}
      </Load>
    </>
  );
}
