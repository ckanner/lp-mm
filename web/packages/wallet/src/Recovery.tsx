import type { RecoveryKind, RecoveryStatusName } from "@lpmm/contracts/wallet";
import type { Output } from "./api";
import { Form } from "./Form";
import { fund, proof } from "./fields";
import { formatTime } from "./format";
import { Load } from "./Load";
import { Mail } from "./Mail";
import type { Own } from "./Settings";
import { useText } from "./text";

function Status({ request }: { request: Output<"readRecovery"> }) {
  const { locale, t } = useText();
  const { kind, status, submittedAt, decidedAt } = request;
  return (
    <>
      <h2>{t("recovery.request")}</h2>
      <dl className="facts">
        <div>
          <dt>{t("recovery.kind")}</dt>
          <dd>{t(`recoveryKind.${kind as RecoveryKind}`)}</dd>
        </div>
        <div>
          <dt>{t("recovery.state")}</dt>
          <dd>{t(`recoveryStatus.${status as RecoveryStatusName}`)}</dd>
        </div>
        <div>
          <dt>{t("recovery.submittedAt")}</dt>
          <dd>{formatTime(submittedAt, locale)}</dd>
        </div>
        {decidedAt && (
          <div>
            <dt>{t("recovery.decidedAt")}</dt>
            <dd>{formatTime(decidedAt, locale)}</dd>
          </div>
        )}
      </dl>
    </>
  );
}

/** The person kept the authenticator, and with it a full session. */
function LostFund({ visit, session, show }: Own & { show: (r: Output<"readRecovery">) => void }) {
  const { t } = useText();
  const { desk, token, work } = visit;
  if (!session.fundPasswordSet) return <p>{t("recovery.noFund")}</p>;
  if (!token)
    return (
      <>
        <p>{t("recovery.fundHint")}</p>
        <Mail
          visit={visit}
          email={session.email}
          text="recovery.sent"
          first="recovery.send"
          request={() => desk.call("sendRecoveryMail", {}, session)}
        />
      </>
    );
  return (
    <>
      <p>{t("recovery.fundHint")}</p>
      <Form
        visit={visit}
        fields={[proof, ...fund]}
        action="recovery.submit"
        send={async ({ password, next }) => {
          const request = await desk.call(
            "startRecovery",
            {
              kind: "LOST_FUND_PASSWORD",
              loginPassword: password,
              mailToken: token,
              newFundPassword: next,
            },
            session,
          );
          for (const { name } of [proof, ...fund]) desk.type(work.view, name, "");
          show(request);
          desk.links.drop();
          return "same";
        }}
      />
    </>
  );
}

export function Recovery({ visit, session }: Own) {
  const { t } = useText();
  const full = session.scope === "FULL";
  return (
    <Load visit={visit} name="readRecovery">
      {(request, show) => (
        <>
          {request && <Status request={request} />}
          {request?.status !== "PENDING_REVIEW" && full && (
            <LostFund visit={visit} session={session} show={show} />
          )}
          {(!full || session.totpEnabled) && (
            <div className="notice">
              <h2>{t("recoveryKind.LOST_TOTP")}</h2>
              <p>{t("shell.notOpen")}</p>
              <p>{t("recovery.totpClosed")}</p>
            </div>
          )}
        </>
      )}
    </Load>
  );
}
