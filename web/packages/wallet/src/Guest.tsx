import { Act, Form, type Visit } from "./Form";
import { chosen, code, email, otpOf, password, renewed } from "./fields";
import { Mail, Step } from "./Mail";
import { hrefOf, replacePage } from "./route";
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
        send={async ({ email }, put) => {
          const { resendAt } = await desk.call("forgotPassword", { email });
          put({ sent: { email, resendAt, again: false } });
          return "same";
        }}
      />
    </>
  );
}

export function ResetPassword({ visit }: { visit: Visit }) {
  const { t } = useText();
  const { desk, token } = visit;
  if (!token)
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
        send={async ({ next }) => {
          await desk.call("resetPassword", { token, newPassword: next });
          desk.announce("notice.passwordReset");
          desk.links.drop();
          replacePage("signIn");
          return "changed";
        }}
      />
    </>
  );
}
