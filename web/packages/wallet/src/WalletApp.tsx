import { brand } from "@lpmm/contracts/wallet";
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { createDesk, type Desk } from "./desk";
import type { Links } from "./links";
import { fields, Navigation, PageBody } from "./Pages";
import { entryOf, hrefOf, menu, resolve, useHash } from "./route";
import {
  createSession,
  type Gateway,
  isGuest,
  type SessionState,
  type SessionStore,
} from "./session";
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
    <div className={state.guest ? "wallet-problem" : "empty"}>
      <p role="alert">{t(unknown ? "shell.signOutUnknownHint" : `problem.${state.code}`)}</p>
      <button
        type="button"
        className={state.guest ? "wallet-plain" : "wallet-action"}
        onClick={store.check}
      >
        {t(unknown ? "shell.checkSession" : "shell.retry")}
      </button>
    </div>
  );
}

function followNetwork(changed: () => void) {
  window.addEventListener("online", changed);
  window.addEventListener("offline", changed);
  return () => {
    window.removeEventListener("online", changed);
    window.removeEventListener("offline", changed);
  };
}
const online = () => navigator.onLine;

function Shell({
  store,
  desk,
  state,
  sample,
  sandbox,
}: {
  store: SessionStore;
  desk: Desk;
  state: SessionState;
  sample: boolean;
  sandbox: boolean;
}) {
  const { t } = useText();
  const hash = useHash();
  const connected = useSyncExternalStore(followNetwork, online);
  const link = useSyncExternalStore(desk.links.subscribe, desk.links.read);
  const { busy, work, notice } = useSyncExternalStore(desk.subscribe, desk.read);
  const { application, recipient, withdrawal, conversion } = desk;
  const unsaved = useSyncExternalStore(application.subscribe, application.unsaved);
  const [warned, warn] = useState(false);
  const main = useRef<HTMLElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  const shown = useRef<Readonly<{ view: string; place: string }>>(undefined);
  const session = state.kind === "ready" ? state.session : undefined;
  // A guest keeps the page, and what is being typed there, while the session is checked.
  const guest = isGuest(state);
  const checking = state.kind === "checking";
  const asking = checking && guest;
  const settled = state.kind === "ready" || guest;
  const page = settled ? resolve(hash, session, link?.page) : undefined;
  const view = page ?? state.kind;
  const letter = link?.page === page ? link : undefined;
  // Another account, changed credentials or another letter never inherit a view.
  const owner = session ? `${session.uid}:${session.identityRevision}` : "guest";
  const csrf = session?.csrf;
  const place = `${page} ${owner} ${letter?.id}`;
  const news = notice && notice.on === page && t(notice.text, { page: t(`page.${notice.of}`) });
  let title = t("shell.checking");
  if (page) title = t(`page.${page}`);
  else if (state.kind === "failed")
    title = t(state.during === "signOut" ? "shell.signOutUnknown" : "shell.unavailable");

  const uid = session?.uid;
  useLayoutEffect(() => {
    // A covered page belongs to the same customer until the check says otherwise.
    if (!settled) return;
    application.own(uid);
    recipient.own(uid);
    withdrawal.own(uid);
    conversion.own(uid);
  }, [application, recipient, withdrawal, conversion, settled, uid]);
  useEffect(() => recipient.listen(), [recipient]);
  useEffect(() => withdrawal.listen(), [withdrawal]);
  useEffect(() => conversion.listen(), [conversion]);
  useEffect(() => {
    if (!unsaved) return warn(false);
    const ask = (event: BeforeUnloadEvent) => event.preventDefault();
    window.addEventListener("beforeunload", ask);
    return () => window.removeEventListener("beforeunload", ask);
  }, [unsaved]);
  useLayoutEffect(() => {
    if (page) desk.enter(page, place, csrf);
  }, [desk, page, place, csrf]);
  useEffect(() => {
    document.title = `${title} · ${brand.name}`;
  }, [title]);
  useEffect(() => {
    // Keep the address honest after the guard chose another page. A query may be
    // the token of a letter whose event is still to come. Leave it to the links.
    // Another tab may have signed in. Until that is known the address stands.
    if (state.kind !== "ready" && state.kind !== "guest") return;
    if (page && page !== "missing" && hash !== hrefOf(page) && !hash.includes("?"))
      window.history.replaceState(null, "", hrefOf(page));
  }, [state.kind, page, hash]);
  useEffect(() => {
    if (!asking) return;
    // The button that asked for the check is gone. Do not lose the focus with it.
    return () => {
      if (document.activeElement === document.body) heading.current?.focus({ preventScroll: true });
    };
  }, [asking]);
  useEffect(() => {
    const before = shown.current;
    if (view === "checking" && !before) return;
    shown.current = { view, place };
    const { activeElement, body } = document;
    const resumed = activeElement?.matches(fields);
    // Announce a new view, but leave focus alone on the first one, and in a field
    // that has just taken it back. The same page made anew, for a renewed session
    // or another letter, has lost the focus only if one of its own fields had it.
    const lost = before?.view === view ? activeElement === body : !resumed;
    if (before && view !== "checking" && lost) heading.current?.focus();
  }, [view, place]);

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
            <button
              type="button"
              className="wallet-exit"
              onClick={() => (unsaved && !warned ? warn(true) : desk.signOut())}
            >
              {t("action.signOut")}
            </button>
          )}
        </div>
      </header>
      {page && <Navigation open={menu(session)} current={entryOf(page)} />}
      <main ref={main} tabIndex={-1} className="shell wallet-main">
        {sample && <p className="notice">{t("shell.sample")}</p>}
        {warned && session && (
          <p role="alert" className="notice">
            {t("shell.signOutUnsaved")}
          </p>
        )}
        {!connected && (
          <p role="status" className="notice">
            {t("shell.offline")}
          </p>
        )}
        {checking && (
          <p role="status" className={guest ? "wallet-checking" : undefined}>
            {t("shell.checking")}
          </p>
        )}
        <section className="panel" hidden={checking && !guest}>
          <h1 ref={heading} tabIndex={-1}>
            {title}
          </h1>
          {news && (
            <p role="status" className="notice wallet-news">
              {news}
            </p>
          )}
          {state.kind === "guest" && state.ended && !news && (
            <p role="alert">{t("problem.UNAUTHENTICATED")}</p>
          )}
          {state.kind === "failed" && <Failure state={state} store={store} />}
          {page && (
            <PageBody
              key={place}
              page={page}
              refused={session !== undefined && letter?.refused === session.csrf}
              visit={{
                desk,
                busy,
                session,
                letter,
                sandbox,
                work: work.view === place ? work : { view: place },
              }}
            />
          )}
        </section>
      </main>
    </>
  );
}

export function WalletApp({
  gateway,
  links,
  sample = false,
  sandbox = true,
}: {
  gateway: Gateway;
  links: Links;
  sample?: boolean;
  /** Tells the customer to use synthetic papers only. Off by an explicit word alone. */
  sandbox?: boolean;
}) {
  const [{ store, desk }] = useState(() => {
    const store = createSession(gateway);
    return { store, desk: createDesk(gateway, store, links) };
  });
  const state = useSyncExternalStore(store.subscribe, store.read);
  const account =
    state.kind === "ready"
      ? state.session.locale
      : state.kind === "checking"
        ? state.locale
        : undefined;
  return (
    <TextProvider {...(account ? { account } : {})}>
      <Shell store={store} desk={desk} state={state} sample={sample} sandbox={sandbox} />
    </TextProvider>
  );
}
