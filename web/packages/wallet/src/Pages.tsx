import type { KycStatus } from "@lpmm/contracts/wallet";
import { formatTime } from "./format";
import { hrefOf, type Page } from "./route";
import type { Session } from "./session";
import { useText } from "./text";

function Account({ session }: { session: Session }) {
  const { locale, t } = useText();
  const { cooldownUntil } = session;
  return (
    <>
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
      {cooldownUntil && Date.parse(cooldownUntil) > Date.now() && (
        <p className="notice">
          {t("account.cooldown", { time: formatTime(cooldownUntil, locale) })}
        </p>
      )}
    </>
  );
}

// Why the visitor landed here instead of the page they asked for.
const reasons = {
  verifyEmail: "page.verifyEmail.hint",
  onboarding: "page.onboarding.hint",
  recovery: "page.recovery.hint",
  suspended: "page.suspended.hint",
} as const;

export function PageBody({ page, session }: { page: Page | "missing"; session?: Session }) {
  const { t } = useText();
  if (page === "missing")
    return (
      <div className="empty">
        <p>{t("page.missing.hint")}</p>
        <a className="wallet-action" href="#/">
          {t("shell.home")}
        </a>
      </div>
    );
  return (
    <>
      {session && page in reasons && (
        <p className="wallet-reason">
          {t(reasons[page as keyof typeof reasons], { email: session.email })}
        </p>
      )}
      {session && page === "account" && <Account session={session} />}
      {page !== "suspended" && (
        <div className="empty">
          <h2>{t("shell.notOpen")}</h2>
          <p>{t(page === "account" ? "account.notOpenHint" : "shell.notOpenHint")}</p>
        </div>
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
