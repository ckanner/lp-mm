import { brand } from "@lpmm/contracts/wallet";
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { Navigation, PageBody } from "./Pages";
import { allowed, hrefOf, resolve, useHash } from "./route";
import { createSession, type Gateway, type SessionState, type SessionStore } from "./session";
import { locales, TextProvider, useText } from "./text";
import "@lpmm/ui/theme.css";
import "./wallet.css";

function Languages() {
  const { locale, choose, t } = useText();
  return (
    <fieldset className="wallet-languages">
      <legend className="visually-hidden">{t("shell.language")}</legend>
      {locales.map((name) => (
        <button
          key={name}
          type="button"
          lang={name}
          aria-pressed={name === locale}
          onClick={() => choose(name)}
        >
          {t(`locale.${name}`)}
        </button>
      ))}
    </fieldset>
  );
}

function Failure({
  state,
  store,
}: {
  state: SessionState & { kind: "failed" };
  store: SessionStore;
}) {
  const { t } = useText();
  const unknown = state.during === "signOut";
  return (
    <div className="empty">
      <p role="alert">{t(unknown ? "shell.signOutUnknownHint" : `problem.${state.code}`)}</p>
      <button type="button" className="wallet-action" onClick={store.check}>
        {t(unknown ? "shell.checkSession" : "shell.retry")}
      </button>
    </div>
  );
}

function Shell({
  store,
  state,
  sample,
}: {
  store: SessionStore;
  state: SessionState;
  sample: boolean;
}) {
  const { t } = useText();
  const hash = useHash();
  const main = useRef<HTMLElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  const shown = useRef<string>(undefined);
  const session = state.kind === "ready" ? state.session : undefined;
  const settled = state.kind === "ready" || state.kind === "guest";
  const page = settled ? resolve(hash, session) : undefined;
  const view = page ?? state.kind;
  let title = t("shell.checking");
  if (page) title = t(`page.${page}`);
  else if (state.kind === "failed")
    title = t(state.during === "signOut" ? "shell.signOutUnknown" : "shell.unavailable");

  useEffect(() => {
    document.title = `${title} · ${brand.name}`;
  }, [title]);
  useEffect(() => {
    // Keep the address honest after the guard chose another page.
    if (page && page !== "missing" && window.location.hash !== hrefOf(page))
      window.history.replaceState(null, "", hrefOf(page));
  }, [page]);
  useEffect(() => {
    // Announce a new view, but leave focus alone on the first one.
    if (view !== "checking" && shown.current && shown.current !== view) heading.current?.focus();
    if (view !== "checking" || shown.current) shown.current = view;
  }, [view]);

  return (
    <>
      <button type="button" className="wallet-skip" onClick={() => main.current?.focus()}>
        {t("shell.skip")}
      </button>
      <header className="masthead">
        <div className="shell bar">
          <a className="brand" href="#/">
            <i aria-hidden="true" />
            {brand.name}
          </a>
          <Languages />
          {session && (
            <button type="button" className="wallet-exit" onClick={store.signOut}>
              {t("action.signOut")}
            </button>
          )}
        </div>
      </header>
      {settled && <Navigation open={allowed(session)} current={view} />}
      <main ref={main} tabIndex={-1} className="shell wallet-main">
        {sample && <p className="notice">{t("shell.sample")}</p>}
        {state.kind === "checking" && <p role="status">{t("shell.checking")}</p>}
        <section className="panel" hidden={state.kind === "checking"}>
          <h1 ref={heading} tabIndex={-1}>
            {title}
          </h1>
          {state.kind === "guest" && state.ended && (
            <p role="alert">{t("problem.UNAUTHENTICATED")}</p>
          )}
          {state.kind === "failed" && <Failure state={state} store={store} />}
          {page && (
            <PageBody
              // Another account or changed credentials never inherit a view.
              key={session && `${session.uid}:${session.identityRevision}`}
              page={page}
              {...(session ? { session } : {})}
            />
          )}
        </section>
      </main>
    </>
  );
}

export function WalletApp({ gateway, sample = false }: { gateway: Gateway; sample?: boolean }) {
  const [store] = useState(() => createSession(gateway));
  const state = useSyncExternalStore(store.subscribe, store.read);
  const account =
    state.kind === "ready"
      ? state.session.locale
      : state.kind === "checking"
        ? state.locale
        : undefined;
  return (
    <TextProvider {...(account ? { account } : {})}>
      <Shell store={store} state={state} sample={sample} />
    </TextProvider>
  );
}
