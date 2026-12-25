import type { KycStatus, MessageKey } from "@lpmm/contracts/wallet";
import { type FunctionComponent, useLayoutEffect } from "react";
import type { Session } from "./api";
import { focused, Problem, type Visit } from "./Form";
import { Assets, Deposit } from "./Funds";
import { formatTime } from "./format";
import { ForgotPassword, Register, ResetPassword, SignIn } from "./Guest";
import { Onboarding } from "./Onboarding";
import { Recipients } from "./Recipients";
import { Recovery } from "./Recovery";
import { hrefOf, type Page } from "./route";
import {
  Authenticator,
  ChangeEmail,
  ChangePassword,
  FundPassword,
  type Own,
  VerifyEmail,
} from "./Settings";
import { useText } from "./text";

type Row = Readonly<{
  label: MessageKey;
  state: MessageKey;
  links: readonly (readonly [Page, MessageKey])[];
}>;

function rowsOf(session: Session): readonly Row[] {
  const { emailVerified, fundPasswordSet, totpEnabled, kycStatus } = session;
  const active = kycStatus === "ACTIVE";
  const guarded = (row: Row): Row =>
    emailVerified ? row : { ...row, state: "account.needEmail", links: [] };
  return [
    {
      label: "account.email",
      state: emailVerified ? "account.verified" : "account.unverified",
      links: [
        ...(emailVerified ? [] : [["verifyEmail", "action.verifyNow"] as const]),
        ["changeEmail", "action.change"],
      ],
    },
    {
      label: "account.loginPassword",
      state: "account.set",
      links: [["changePassword", "action.change"]],
    },
    guarded({
      label: "page.fundPassword",
      state: fundPasswordSet ? "account.set" : "account.unset",
      links: [["fundPassword", fundPasswordSet ? "action.change" : "action.set"]],
    }),
    guarded({
      label: "page.authenticator",
      state: totpEnabled ? "account.bound" : "account.unbound",
      links: [["authenticator", totpEnabled ? "action.replace" : "action.bind"]],
    }),
    guarded({
      label: "account.recipients",
      state: active ? "account.recipientsHint" : "account.needActive",
      links: active ? [["recipients", "action.manage"]] : [],
    }),
  ];
}

function Account({ visit, session }: Own) {
  const { locale, t } = useText();
  const { cooldownUntil } = session;
  return (
    <>
      {cooldownUntil && Date.parse(cooldownUntil) > visit.desk.now() && (
        <p className="notice">
          {t("account.cooldown", { time: formatTime(cooldownUntil, locale) })}
        </p>
      )}
      <dl className="facts">
        <div>
          <dt>{t("account.email")}</dt>
          <dd>{session.email}</dd>
        </div>
        <div>
          <dt>{t("account.uid")}</dt>
          <dd>{session.uid}</dd>
        </div>
        <div>
          <dt>{t("account.registeredAt")}</dt>
          <dd>{formatTime(session.registeredAt, locale)}</dd>
        </div>
        <div>
          <dt>{t("account.kycStatus")}</dt>
          <dd>{t(`kycStatus.${session.kycStatus as KycStatus}`)}</dd>
        </div>
      </dl>
      <h2>{t("account.security")}</h2>
      <ul className="wallet-rows">
        {rowsOf(session).map(({ label, state, links }) => (
          <li key={label}>
            <strong>{t(label)}</strong>
            <span>{t(state)}</span>
            {links.map(([page, action]) => (
              <a
                key={page}
                className="wallet-plain"
                href={hrefOf(page)}
                aria-label={`${t(action)} ${t(label)}`}
              >
                {t(action)}
              </a>
            ))}
          </li>
        ))}
      </ul>
    </>
  );
}

function NotOpen() {
  const { t } = useText();
  return (
    <div className="empty">
      <h2>{t("shell.notOpen")}</h2>
      <p>{t("shell.notOpenHint")}</p>
    </div>
  );
}

/** What somebody types in or chooses from. */
export const fields = "input, select, textarea";

/** The letter belongs to another customer, who may still use it. */
function Refused({ visit }: { visit: Visit }) {
  const { t } = useText();
  return (
    <>
      <p role="alert">{t("link.other")}</p>
      <button type="button" className="wallet-action" onClick={visit.desk.signOut}>
        {t("link.switch")}
      </button>
    </>
  );
}

const guests: Partial<Record<Page, FunctionComponent<{ visit: Visit }>>> = {
  signIn: SignIn,
  register: Register,
  forgotPassword: ForgotPassword,
  resetPassword: ResetPassword,
};
const customers: Partial<Record<Page, FunctionComponent<Own>>> = {
  verifyEmail: VerifyEmail,
  onboarding: Onboarding,
  account: Account,
  changePassword: ChangePassword,
  changeEmail: ChangeEmail,
  fundPassword: FundPassword,
  authenticator: Authenticator,
  recovery: Recovery,
  assets: Assets,
  deposit: Deposit,
  recipients: Recipients,
};

/** Why the visitor landed here instead of the page they asked for. */
function reasonOf(page: Page, session: Session): MessageKey | undefined {
  if (page === "onboarding" || page === "suspended") return `page.${page}.hint`;
  if (page === "recovery" && session.scope !== "FULL") return "page.recovery.hint";
  return page === "verifyEmail" && !session.emailVerified ? "page.verifyEmail.hint" : undefined;
}

function Content({ page, visit }: { page: Page; visit: Visit }) {
  const { session } = visit;
  const Guest = guests[page];
  if (Guest) return <Guest visit={visit} />;
  const Customer = customers[page];
  if (Customer && session) return <Customer visit={visit} session={session} />;
  return page === "suspended" ? null : <NotOpen />;
}

export function PageBody({
  page,
  visit,
  refused,
}: {
  page: Page | "missing";
  visit: Visit;
  refused: boolean;
}) {
  const { t } = useText();
  const { desk, session, letter, work } = visit;
  const { view } = work;
  useLayoutEffect(
    () => () => {
      // Covered or left. The desk forgets it with everything else of a page left.
      const field = document.activeElement;
      desk.type(view, focused, field?.matches(fields) ? (field as HTMLInputElement).name : "");
    },
    [desk, view],
  );
  if (page === "missing")
    return (
      <div className="empty">
        <p>{t("page.missing.hint")}</p>
        <a className="wallet-action" href="#/">
          {t("shell.home")}
        </a>
      </div>
    );
  const reason = session && reasonOf(page, session);
  const spent = letter && work.issue?.kind === "refused" && work.issue.code === "TOKEN_INVALID";
  return (
    <>
      {reason && <p className="wallet-reason">{t(reason, { email: `${session?.email}` })}</p>}
      {refused && <Refused visit={visit} />}
      {spent && <Problem visit={visit} />}
      {!refused && !spent && <Content page={page} visit={visit} />}
      {letter && (
        <button type="button" className="wallet-plain" onClick={() => desk.links.drop(letter.id)}>
          {t(spent ? "action.back" : "link.later")}
        </button>
      )}
    </>
  );
}

export function Navigation({ open, current }: { open: readonly Page[]; current: string }) {
  const { t } = useText();
  if (open.length < 2) return null;
  return (
    <nav className="wallet-nav shell" aria-label={t("shell.navigation")}>
      {open.map((page) => (
        <a key={page} href={hrefOf(page)} aria-current={page === current ? "page" : undefined}>
          {t(`page.${page}`)}
        </a>
      ))}
    </nav>
  );
}
