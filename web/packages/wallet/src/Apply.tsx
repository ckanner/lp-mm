import { kycOwners, planKyc, planKycOwner } from "@lpmm/contracts/kyc";
import { type ApplicantType, walletValues } from "@lpmm/contracts/wallet";
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { type Draft, placesOf } from "./application";
import { Press, Problem, useReturn } from "./Form";
import { formatTime } from "./format";
import { differences, labelOf } from "./labels";
import { type Desk, Extras, Papers, PapersIntro } from "./Papers";
import { controlAt, flawAt, Question, questionName } from "./Question";
import type { Own } from "./Settings";
import { useText } from "./text";

function Conflict({ visit, theirs }: Pick<Own, "visit"> & { theirs: Draft }) {
  const { locale, t } = useText();
  const { application } = visit.desk;
  const mine = application.content();
  return (
    <div className="notice kyc-conflict" role="alert">
      <h2>{t("kyc.conflict")}</h2>
      <p>{t("kyc.conflict.hint")}</p>
      <table>
        <thead>
          <tr>
            <th scope="col">{t("kyc.conflict.item")}</th>
            <th scope="col">{t("kyc.conflict.mine")}</th>
            <th scope="col">{t("kyc.conflict.theirs")}</th>
          </tr>
        </thead>
        <tbody>
          {mine &&
            differences(t, locale, mine, theirs).map((row) => (
              <tr key={row.name}>
                <th scope="row">{row.label}</th>
                <td>{row.mine}</td>
                <td>{row.theirs}</td>
              </tr>
            ))}
        </tbody>
      </table>
      <div className="kyc-actions">
        <button type="button" className="wallet-action" onClick={application.keep}>
          {t("kyc.conflict.keep")}
        </button>
        <button type="button" className="wallet-plain" onClick={application.take}>
          {t("kyc.conflict.take")}
        </button>
      </div>
    </div>
  );
}

function Person({
  n,
  ownerId,
  fields,
  removed,
  ...desk
}: Desk & {
  n: number;
  ownerId: string;
  fields: Readonly<Record<string, string>>;
  removed: () => void;
}) {
  const { t } = useText();
  const { state, visit } = desk;
  const { application } = visit.desk;
  const [sure, ask] = useState(false);
  const { questions, papers } = planKycOwner(fields);
  const title = t("kyc.owner", { n: String(n) });
  return (
    <fieldset className="kyc-person">
      <legend>{title}</legend>
      <div className="kyc-grid">
        {questions.map((question) => (
          <Question
            key={question.id}
            application={application}
            type="BUSINESS"
            ownerId={ownerId}
            question={question}
            flaw={flawAt(application, questionName(ownerId, question.id))}
            epoch={state.epoch}
            today={application.today()}
          />
        ))}
      </div>
      <Papers {...desk} rows={papers} ownerId={ownerId} />
      <div className="kyc-actions">
        <button
          type="button"
          className="wallet-plain"
          aria-label={`${t(sure ? "kyc.owner.confirm" : "kyc.owner.remove")} ${title}`}
          onClick={() => {
            if (!sure) return ask(true);
            application.dropOwner(ownerId);
            removed();
          }}
        >
          {t(sure ? "kyc.owner.confirm" : "kyc.owner.remove")}
        </button>
        {sure && (
          <button type="button" className="wallet-plain" onClick={() => ask(false)}>
            {t("kyc.owner.stay")}
          </button>
        )}
      </div>
    </fieldset>
  );
}

type Props = Own & Readonly<{ draft?: Draft | undefined; again: boolean }>;

/** Takes in what is saved before it shows anything, not an empty form for a moment. */
export function Apply({ draft, ...rest }: Props) {
  const { application } = rest.visit.desk;
  const [taken, take] = useState(false);
  useLayoutEffect(() => {
    application.accept(draft);
    take(true);
  }, [application, draft]);
  return taken && <Questions {...rest} />;
}

/** The form of an application. What it asks comes from the shared matrix alone. */
function Questions({ visit, session, again }: Omit<Props, "draft">) {
  const { locale, t } = useText();
  const { desk, busy, work } = visit;
  const { application } = desk;
  const state = useSyncExternalStore(application.subscribe, application.read);
  const form = useRef<HTMLFormElement>(null);
  const summary = useRef<HTMLDivElement>(null);
  const details = useRef<HTMLHeadingElement>(null);
  const people = useRef<HTMLHeadingElement>(null);
  const added = useRef<string>(undefined);
  const [held, hold] = useState(false);
  const { type, conflict, attempt, flaws, uploads } = state;

  useReturn(desk, work.view, form);
  const judged = useRef(attempt);
  useEffect(() => {
    if (judged.current !== attempt) summary.current?.focus();
    judged.current = attempt;
  }, [attempt]);
  const asked = useRef(false);
  useEffect(() => {
    // The question which version to keep has taken its buttons along.
    if (asked.current && !conflict) details.current?.focus();
    asked.current = conflict !== undefined;
  }, [conflict]);
  // After every change: the next file, and the first field of somebody new.
  useEffect(() => {
    if (!busy) application.pump(session, desk.submit);
    if (added.current) controlAt(form.current as HTMLFormElement, added.current)?.focus();
    added.current = undefined;
  });

  if (state.outdated)
    return (
      <div className="empty">
        <p role="alert">{t("kyc.outdated")}</p>
        <button type="button" className="wallet-action" onClick={() => window.location.reload()}>
          {t("kyc.reload")}
        </button>
      </div>
    );
  const unlisted = flaws.includes("owners");
  const sending = uploads.some((row) => row.state !== "failed");
  const blocked = busy || sending || conflict !== undefined;
  const answers = type ? state.forms[type] : undefined;
  const plan = type && answers && planKyc(type, answers.fields);
  const limit = type && kycOwners(type).max;
  const owners = answers?.owners ?? [];
  const known = type && answers ? placesOf(type, answers) : new Set<string>();
  const rows = { visit, session, state, blocked };
  const ask = (last: boolean) =>
    type &&
    plan?.questions
      .filter((question) => (question.type === "accepted") === last)
      .map((question) => (
        <Question
          key={`${type}.${question.id}`}
          application={application}
          type={type}
          ownerId=""
          question={question}
          flaw={flawAt(application, question.id)}
          epoch={state.epoch}
          today={application.today()}
        />
      ));
  function send() {
    if (blocked && !sending) return;
    hold(uploads.length > 0);
    if (uploads.length) return;
    const wrong = application.review();
    if (wrong.length) return application.flag(wrong);
    desk.submit(() => application.submit(session));
  }
  return (
    <form ref={form} className="kyc-form" noValidate onSubmit={(event) => event.preventDefault()}>
      {conflict && <Conflict visit={visit} theirs={conflict} />}
      <h2 ref={details} tabIndex={-1}>
        {t("kyc.details")}
      </h2>
      <fieldset className="kyc-lock" disabled={state.submitting}>
        <fieldset className="kyc-type">
          <legend>{t("kyc.type")}</legend>
          <div className="kyc-choices">
            {walletValues.applicantTypes.map((name: ApplicantType) => (
              <label key={name} className="kyc-choice">
                <input
                  type="radio"
                  name="applicantType"
                  checked={type === name}
                  onChange={() => application.choose(name)}
                />
                <span>{t(`applicantType.${name}`)}</span>
              </label>
            ))}
          </div>
        </fieldset>
        {type && state.draft && state.draft.applicantType !== type && (
          <p className="notice">{t("kyc.type.replace")}</p>
        )}
        {state.renewed && (
          <p role="alert" className="notice">
            {t("kyc.renewed")}
          </p>
        )}
        {flaws.length > 0 && (
          // biome-ignore lint/a11y/useSemanticElements: it groups links, not controls.
          <div
            ref={summary}
            role="group"
            tabIndex={-1}
            className="kyc-flaws"
            aria-labelledby="kyc-flaws"
          >
            <h3 id="kyc-flaws">{t("kyc.flaws", { n: String(flaws.length) })}</h3>
            <ul>
              {flaws.map((name) => (
                <li key={name}>
                  <button
                    type="button"
                    className="wallet-plain"
                    onClick={() => {
                      const all = form.current as HTMLFormElement;
                      const extra = all.querySelector<HTMLElement>(".kyc-extra button");
                      (controlAt(all, name) ?? extra)?.focus();
                    }}
                  >
                    {labelOf(t, state, name)}
                  </button>
                </li>
              ))}
            </ul>
          </div>
        )}
        <div className="kyc-grid">{ask(false)}</div>
        {limit !== undefined && limit > 0 && (
          <section aria-labelledby="kyc-owners">
            <h2 id="kyc-owners" ref={people} tabIndex={-1}>
              {t("kyc.owners")}
            </h2>
            <p>{t("kyc.owners.hint", { max: String(limit) })}</p>
            {unlisted && <p className="wallet-wrong">{t("kyc.owners.missing")}</p>}
            {owners.map(({ ownerId, fields }, i) => (
              <Person
                key={ownerId}
                {...rows}
                n={i + 1}
                ownerId={ownerId}
                fields={fields}
                removed={() => people.current?.focus()}
              />
            ))}
            <Press
              type="button"
              name="owners"
              className="wallet-plain"
              blocked={owners.length >= limit}
              onClick={() => {
                if (owners.length >= limit) return;
                const [first] = planKycOwner({}).questions;
                added.current = questionName(application.addOwner(), `${first?.id}`);
              }}
            >
              {t("kyc.owners.add")}
            </Press>
            {owners.length >= limit && <p>{t("kyc.owners.full", { max: String(limit) })}</p>}
          </section>
        )}
        {plan && (
          <section aria-labelledby="kyc-papers">
            <h2 id="kyc-papers">{t("kyc.papers")}</h2>
            <PapersIntro {...rows} />
            <Papers {...rows} rows={plan.papers} ownerId="" />
            <Extras {...rows} known={known} />
          </section>
        )}
      </fieldset>
      {plan && (
        <section aria-labelledby="kyc-confirm">
          <h2 id="kyc-confirm">{t("kyc.confirm")}</h2>
          <fieldset className="kyc-lock" disabled={state.submitting}>
            {ask(true)}
          </fieldset>
          <p role="status">
            {application.unsaved()
              ? t("kyc.unsaved")
              : state.draft && t("kyc.savedAt", { time: formatTime(state.draft.savedAt, locale) })}
          </p>
          <Problem visit={visit} unknown="kyc.unknown" />
          {state.scanning && <p role="alert">{t("kyc.scanning")}</p>}
          {held && uploads.length > 0 && <p role="alert">{t("kyc.uploading")}</p>}
          {visit.sandbox && <p className="notice">{t("kyc.sandbox")}</p>}
          <div className="kyc-actions">
            <Press
              type="button"
              className="wallet-plain"
              blocked={blocked}
              onClick={() => {
                if (!blocked) desk.submit(() => application.save(session));
              }}
            >
              {t("kyc.save")}
            </Press>
            <Press type="button" className="wallet-action" blocked={blocked} onClick={send}>
              {t(busy ? "form.sending" : again ? "kyc.resubmit" : "kyc.submit")}
            </Press>
          </div>
        </section>
      )}
    </form>
  );
}
