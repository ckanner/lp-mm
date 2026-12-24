import type { EmailChangeStatus, MessageKey } from "@lpmm/contracts/wallet";
import { Qr } from "@lpmm/ui/Qr";
import { type Output, type Session, WalletFailure } from "./api";
import type { Task } from "./desk";
import { Act, Form, Problem, useLeft, type Visit } from "./Form";
import { code, email, fund, otpOf, proof, renewed } from "./fields";
import { formatLeft, formatTime } from "./format";
import { Load } from "./Load";
import { Mail, Step } from "./Mail";
import { hrefOf } from "./route";
import { useText } from "./text";

/** A page of a signed-in customer. */
export type Own = Readonly<{ visit: Visit; session: Session }>;

/** The link of a letter is used only after a press. */
function Confirm({
  visit,
  text,
  action,
  run,
}: {
  visit: Visit;
  text: MessageKey;
  action: MessageKey;
  run: Task;
}) {
  const { t } = useText();
  return (
    <>
      <p>{t(text)}</p>
      <Problem visit={visit} />
      <Act visit={visit} action={action} run={run} />
    </>
  );
}

export function VerifyEmail({ visit, session }: Own) {
  const { desk, letter } = visit;
  if (letter)
    return (
      <Confirm
        visit={visit}
        text="verify.confirm"
        action="page.verifyEmail"
        run={async (_, finish) => {
          await desk.call("verifyEmail", { token: letter.token }, session);
          desk.links.drop(letter.id);
          finish("notice.emailVerified");
          return "changed";
        }}
      />
    );
  return (
    <Mail
      visit={visit}
      email={session.email}
      text="verify.sent"
      first="action.resend"
      request={() => desk.call("sendVerification", {}, session)}
    />
  );
}

export function ChangePassword({ visit, session }: Own) {
  const { t } = useText();
  const { desk, work } = visit;
  return (
    <>
      <p>{t("security.signOutAll")}</p>
      <Form
        visit={visit}
        fields={[proof, ...renewed, { ...code, when: session.totpEnabled || work.otp === true }]}
        action="page.changePassword"
        send={async ({ password, next, code }, _, finish) => {
          await desk.call(
            "changePassword",
            { currentPassword: password, newPassword: next, ...otpOf(code) },
            session,
          );
          finish("notice.passwordChanged");
          return null;
        }}
      />
    </>
  );
}

function Side({ name, needed, done }: { name: MessageKey; needed: boolean; done: boolean }) {
  const { t } = useText();
  return (
    <div>
      <dt>{t(name)}</dt>
      <dd>{t(needed ? (done ? "email.confirmed" : "email.waiting") : "email.notNeeded")}</dd>
    </div>
  );
}

type Change = Output<"changeEmail">;

function Pending({
  visit,
  session,
  change,
  show,
}: Own & { change: Change; show: (change?: Change) => void }) {
  const { locale, t } = useText();
  return (
    <Step title={t("email.pending", { email: change.newEmail })}>
      <p>{t("email.open", { time: formatTime(change.expiresAt, locale) })}</p>
      <dl className="facts">
        <Side name="email.oldSide" needed={change.oldRequired} done={change.oldConfirmed} />
        <Side name="email.newSide" needed done={change.newConfirmed} />
      </dl>
      <Problem visit={visit} />
      <Act
        visit={visit}
        plain
        action="email.cancel"
        run={async () => {
          try {
            show(await visit.desk.call("cancelEmailChange", {}, session));
          } catch (error) {
            // It is over already, and its address can no longer be shown.
            if (!(error instanceof WalletFailure) || error.code !== "NOT_FOUND") throw error;
            show();
          }
          return "same";
        }}
      />
    </Step>
  );
}

export function ChangeEmail({ visit, session }: Own) {
  const { t } = useText();
  const { desk, letter, work } = visit;
  if (letter)
    return (
      <Confirm
        visit={visit}
        text="email.confirmHint"
        action="email.confirm"
        run={async (_, finish) => {
          const { token } = letter;
          const { status } = await desk.call("confirmEmailChange", { token }, session);
          const done = status === "COMPLETED";
          desk.links.drop(letter.id);
          if (done) finish("notice.emailChanged");
          return done ? null : "same";
        }}
      />
    );
  return (
    <Load visit={visit} name="readEmailChange">
      {(change, show) =>
        change?.status === "PENDING" ? (
          <Pending visit={visit} session={session} change={change} show={show} />
        ) : (
          <>
            {change && (
              <p className="notice">
                {t("email.last", {
                  email: change.newEmail,
                  status: t(`emailChangeStatus.${change.status as EmailChangeStatus}`),
                })}
              </p>
            )}
            <p>{t("email.startHint")}</p>
            <p>{t("security.signOutAll")}</p>
            <Form
              visit={visit}
              fields={[
                { ...email, label: "form.newEmail", auto: "email" },
                proof,
                { ...code, when: session.totpEnabled || work.otp === true },
              ]}
              action="email.start"
              until={change?.resendAt}
              send={async ({ email, password, code }) => {
                const input = { newEmail: email, password, ...otpOf(code) };
                show(await desk.call("changeEmail", input, session));
                // The form may come back, for another change.
                desk.type(work.view, proof.name, "");
                return "same";
              }}
            />
          </>
        )
      }
    </Load>
  );
}

const current = {
  name: "current",
  label: "form.currentFundPassword",
  kind: "secret",
  auto: "off",
} as const;

export function FundPassword({ visit, session }: Own) {
  const { t } = useText();
  const { desk, work } = visit;
  return (
    <>
      <p>{t("security.signOutOthers")}</p>
      <Form
        visit={visit}
        fields={[
          proof,
          { ...current, when: session.fundPasswordSet },
          ...fund,
          { ...code, when: session.totpEnabled || work.otp === true },
        ]}
        action="security.saveFund"
        send={async ({ password, current, next, code }, _, finish) => {
          const renewed = await desk.call(
            "setFundPassword",
            {
              loginPassword: password,
              ...(current ? { currentFundPassword: current } : {}),
              newFundPassword: next,
              ...otpOf(code),
            },
            session,
          );
          finish("notice.fundPassword", "account");
          return renewed;
        }}
      />
      {session.fundPasswordSet && (
        <a className="wallet-plain" href={hrefOf("recovery")}>
          {t("security.forgotFund")}
        </a>
      )}
    </>
  );
}

function Enrollment({ visit, session, pending }: Own & { pending: Output<"enrollTotp"> }) {
  const { t } = useText();
  const { desk } = visit;
  const left = useLeft(desk, Date.parse(pending.expiresAt));
  return (
    <Step title={t("totp.step")}>
      {left > 0 ? (
        <>
          <p>{t("totp.scan")}</p>
          <div className="wallet-qr">
            <Qr value={pending.otpauthUri} title={t("totp.qr")} />
          </div>
          <dl className="facts">
            <div>
              <dt>{t("totp.key")}</dt>
              <dd>
                <code>{pending.secret}</code>
              </dd>
            </div>
          </dl>
          <p role="timer">{t("totp.left", { time: formatLeft(left) })}</p>
          <p>{t("security.signOutOthers")}</p>
          <Form
            visit={visit}
            fields={[code]}
            action="action.bind"
            send={async ({ code }, _, finish) => {
              const input = { enrollmentId: pending.enrollmentId, otp: code };
              const renewed = await desk.call("confirmTotp", input, session);
              finish("notice.authenticator", "account");
              return renewed;
            }}
          />
        </>
      ) : (
        <p role="alert">{t("totp.over")}</p>
      )}
      <button type="button" className="wallet-plain" onClick={desk.restart}>
        {t("totp.restart")}
      </button>
    </Step>
  );
}

export function Authenticator({ visit, session }: Own) {
  const { t } = useText();
  const { desk, work } = visit;
  const { enrollment } = work;
  if (enrollment) return <Enrollment visit={visit} session={session} pending={enrollment} />;
  return (
    <>
      <p>{t(session.totpEnabled ? "totp.replace" : "totp.start")}</p>
      <Form
        visit={visit}
        fields={[proof, { ...code, when: session.totpEnabled || work.otp === true }]}
        action="totp.begin"
        send={async ({ password, code }, put) => {
          const input = { loginPassword: password, ...(code ? { currentOtp: code } : {}) };
          put({ enrollment: await desk.call("enrollTotp", input, session) });
          desk.type(work.view, proof.name, "");
          return "same";
        }}
      />
    </>
  );
}
