import { Act, Form, isLimited, type Visit } from "./Form";
import { chosen, code, email, otpOf, password, renewed } from "./fields";
import { Mail, Step } from "./Mail";
import { hrefOf } from "./route";
import { useText } from "./text";

export function SignIn({ visit }: { visit: Visit }) {
  const { t } = useText();
  const { desk, work } = visit;
  const { issue, otp = false } = work;
  const letter = desk.links.read();
  return (
    <>
      {letter && letter.page !== "resetPassword" && <p className="notice">{t("link.signIn")}</p>}
      <Form
        visit={visit}
        fields={[email, password, { ...code, when: otp }]}
        action="action.signIn"
        send={({ email, password, code }) =>
          desk.call("signIn", { email, password, ...otpOf(code) })
        }
        onEdit={(name) => {
          if (name !== email.name) return;
          // The code and the lock belong to the account of the address before.
          desk.type(work.view, code.name, "");
          desk.forget();
        }}
      >
        {/* A new password does not give any codes back. */}
        {!otp && issue?.kind === "refused" && issue.code === "ACCOUNT_LOCKED" && (
          <p>{t("signIn.lockedHint")}</p>
        )}
      </Form>
      {otp && (
        <Act
          visit={visit}
          plain
          action="signIn.lost"
          run={() =>
            desk.call("signIn", {
              email: desk.draft(work.view, "email").trim(),
              password: desk.draft(work.view, "password"),
              recovery: true,
            })
          }
        />
      )}
    </>
  );
}

export function Register({ visit }: { visit: Visit }) {
  const { locale, t } = useText();
  const { desk, work } = visit;
  if (work.sent)
    return (
      <Step title={t("sent.title")}>
        <p>{t("sent.register", { email: work.sent.email })}</p>
        <a className="wallet-action" href={hrefOf("signIn")}>
          {t("action.signIn")}
        </a>
      </Step>
    );
  return (
    <Form
      visit={visit}
      fields={[email, ...chosen]}
      action="action.register"
      unknown="sent.unknown"
      send={async ({ email, password }, put) => {
        const { resendAt } = await desk.call("register", { email, password, locale });
        for (const { name } of chosen) desk.type(work.view, name, "");
        put({ sent: { email, resendAt, again: false } });
        return "same";
      }}
    />
  );
}

export function ForgotPassword({ visit }: { visit: Visit }) {
  const { t } = useText();
  const { desk, work } = visit;
  const { sent } = work;
  if (sent)
    return (
      <Step title={t("sent.title")}>
        <Mail
          visit={visit}
          email={sent.email}
          text="sent.forgot"
          first="forgot.send"
          limited="forgot.recentHint"
          request={() => desk.call("forgotPassword", { email: sent.email })}
        />
      </Step>
    );
  return (
    <>
      <p>{t("forgot.hint")}</p>
      <Form
        visit={visit}
        fields={[email]}
        action="forgot.send"
        unknown="sent.unknown"
        detour
        send={async ({ email }, put) => {
          const { resendAt } = await desk.call("forgotPassword", { email });
          put({ sent: { email, resendAt, again: false } });
          return "same";
        }}
      >
        {isLimited(work) && <p>{t("forgot.recentHint")}</p>}
      </Form>
    </>
  );
}

export function ResetPassword({ visit }: { visit: Visit }) {
  const { t } = useText();
  const { desk, letter } = visit;
  if (!letter)
    return (
      <>
        <p>{t("link.missing")}</p>
        <a className="wallet-action" href={hrefOf("forgotPassword")}>
          {t("page.forgotPassword")}
        </a>
      </>
    );
  return (
    <>
      <p>{t("security.signOutAll")}</p>
      <Form
        visit={visit}
        fields={renewed}
        action="action.resetPassword"
        unknown="reset.unknown"
        send={async ({ next }, _, finish) => {
          await desk.call("resetPassword", { token: letter.token, newPassword: next });
          desk.links.drop(letter.id);
          finish("notice.passwordReset", "signIn");
          return "changed";
        }}
      />
    </>
  );
}
