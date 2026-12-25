import { brand, type MessageKey, type Rail } from "@lpmm/contracts/wallet";
import { type ReactNode, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { type Output, refusalOf, type Session } from "./api";
import { Act, Form, Press, Problem, useHeading, type Visit } from "./Form";
import { Missing } from "./Funds";
import { code, type Field, fundProof } from "./fields";
import { formatTime } from "./format";
import { Load } from "./Load";
import { Mail } from "./Mail";
import { type Added, type Adding, fieldsOf, railField, type Wanted, wantedOf } from "./recipient";
import { hrefOf, type Page } from "./route";
import type { Own } from "./Settings";
import { useText } from "./text";

type Saved = Output<"readBeneficiaries">["items"][number];
/** Takes one of the list, to send funds to. */
type Pick = (item: Saved) => void;

const support = `mailto:${brand.supportEmail}`;
const closed: readonly string[] = ["SECURITY_COOLDOWN", "OUTSTANDING_DUE"];

/** The end of a pause after a security change, while it lasts. */
export function Cooldown({ visit, session }: Own) {
  const { locale, t } = useText();
  const until = cooling(visit, session);
  return (
    until && <p className="notice">{t("account.cooldown", { time: formatTime(until, locale) })}</p>
  );
}
const cooling = ({ desk }: Visit, { cooldownUntil }: Session) =>
  cooldownUntil && Date.parse(cooldownUntil) > desk.now() ? cooldownUntil : undefined;

/**
 * What has to be done before funds can be sent anywhere. Nothing is offered while the
 * server would refuse it again and again.
 */
export function Needs({ visit, session, children }: Own & { children: ReactNode }) {
  const { t } = useText();
  const { issue } = visit.work;
  if (issue?.kind === "refused" && closed.includes(issue.code))
    return (
      <>
        <Problem visit={visit} />
        {issue.code === "OUTSTANDING_DUE" && (
          <p>
            <a className="wallet-plain" href={support}>
              {t("withdraw.support")}
            </a>
          </p>
        )}
      </>
    );
  if (cooling(visit, session)) return <Cooldown visit={visit} session={session} />;
  const needs: (readonly [Page, MessageKey, MessageKey])[] = [];
  if (!session.fundPasswordSet)
    needs.push(["fundPassword", "problem.FUND_PASSWORD_REQUIRED", "action.set"]);
  if (!session.totpEnabled) needs.push(["authenticator", "problem.TOTP_REQUIRED", "action.bind"]);
  if (!needs.length) return children;
  return (
    <ul className="wallet-rows">
      {needs.map(([page, reason, action]) => (
        <li key={page}>
          <span>{t(reason)}</span>
          <a
            className="wallet-plain"
            href={hrefOf(page)}
            aria-label={`${t(action)} ${t(`page.${page}`)}`}
          >
            {t(action)}
          </a>
        </li>
      ))}
    </ul>
  );
}

function Row({
  visit,
  item,
  reread,
  pick,
}: {
  visit: Visit;
  item: Saved;
  /** The list may have changed. Without it, the list is only there to be read. */
  reread?: (() => void) | undefined;
  pick?: Pick | undefined;
}) {
  const { locale, t } = useText();
  const { desk, busy, session } = visit;
  const [sure, ask] = useState(false);
  const { label, rail, displayTarget, holderName, bankName, verified, createdAt } = item;
  const { beneficiaryId } = item;
  return (
    <li>
      <div className="wallet-saved">
        <strong>{label}</strong>
        <span>
          {t(`rail.${rail as Rail}`)} · {displayTarget}
        </span>
        {(holderName || bankName) && (
          <small>{[holderName, bankName].filter(Boolean).join(" · ")}</small>
        )}
        <small>
          {t("recipients.addedAt", { time: formatTime(createdAt, locale) })}
          {!verified && ` · ${t("recipients.unverified")}`}
        </small>
        {sure && <p role="status">{t("recipients.deleteHint")}</p>}
      </div>
      {pick && (
        <button
          type="button"
          className="wallet-plain"
          aria-label={`${t("withdraw.pick")} ${label}`}
          onClick={() => pick(item)}
        >
          {t("withdraw.pick")}
        </button>
      )}
      {reread && (
        <div className="kyc-actions">
          <Press
            type="button"
            className="wallet-plain"
            blocked={busy}
            aria-label={`${t(sure ? "recipients.delete" : "action.delete")} ${label}`}
            onClick={() => {
              if (busy) return;
              if (!sure) return ask(true);
              desk.submit(async (_, finish) => {
                try {
                  await desk.call("deleteBeneficiary", { beneficiaryId }, session);
                } catch (error) {
                  const refusal = refusalOf(error);
                  if (!refusal) reread();
                  // Gone already, which is what was asked for.
                  if (refusal?.code !== "NOT_FOUND") throw error;
                }
                finish("notice.recipientDeleted", "recipients");
                reread();
                return "same";
              });
            }}
          >
            {t(sure ? "recipients.delete" : "action.delete")}
          </Press>
          {sure && (
            <button
              type="button"
              className="wallet-plain"
              onClick={(event) => {
                // This button goes away.
                event.currentTarget.parentElement?.querySelector("button")?.focus();
                ask(false);
              }}
            >
              {t("action.cancel")}
            </button>
          )}
        </div>
      )}
    </li>
  );
}

/** One page of the list, and below it the next one. */
export function Rows({
  visit,
  cursor,
  reread,
  pick,
}: {
  visit: Visit;
  cursor?: string;
  reread?: (() => void) | undefined;
  pick?: Pick | undefined;
}) {
  return (
    <Load visit={visit} name="readBeneficiaries" by={cursor ? { cursor } : {}}>
      {(page) =>
        page ? (
          <Listed
            visit={visit}
            items={page.items}
            next={page.nextCursor}
            further={cursor !== undefined}
            reread={reread}
            pick={pick}
          />
        ) : (
          <Missing />
        )
      }
    </Load>
  );
}

function Listed({
  visit,
  items,
  next,
  further,
  reread,
  pick,
}: {
  visit: Visit;
  items: readonly Saved[];
  next: string;
  further: boolean;
  reread?: (() => void) | undefined;
  pick?: Pick | undefined;
}) {
  const { t } = useText();
  const [more, show] = useState(false);
  const list = useRef<HTMLUListElement>(null);
  useEffect(() => {
    // The button that asked for this page is gone.
    if (further && document.activeElement === document.body) list.current?.focus();
  }, [further]);
  if (!items.length && !further) return <p>{t("recipients.empty")}</p>;
  return (
    <>
      <ul ref={list} tabIndex={-1} className="wallet-rows">
        {items.map((item) => (
          <Row key={item.beneficiaryId} visit={visit} item={item} reread={reread} pick={pick} />
        ))}
      </ul>
      {next && !more && (
        <button type="button" className="wallet-plain" onClick={() => show(true)}>
          {t("recipients.more")}
        </button>
      )}
      {next && more && <Rows visit={visit} cursor={next} reread={reread} pick={pick} />}
    </>
  );
}

/** What the customer has typed in, to compare it with the letter. */
export function Facts({ wanted }: { wanted: Wanted }) {
  const { t } = useText();
  return (
    <dl className="facts">
      <div>
        <dt>{t("recipients.rail")}</dt>
        <dd>{t(`rail.${wanted.rail}`)}</dd>
      </div>
      {fieldsOf(wanted.rail).map(
        ({ name, label }) =>
          wanted.values[name] && (
            <div key={name}>
              <dt>{t(label)}</dt>
              <dd>{wanted.values[name]}</dd>
            </div>
          ),
      )}
    </dl>
  );
}

type StepProps = Own & { adding: Adding };

/** The fields of the target, which follow the rail that is chosen among them. */
function useTarget(visit: Visit) {
  const { desk, work } = visit;
  const [, redraw] = useState(0);
  const rail = desk.draft(work.view, railField.name) as Rail | "";
  return {
    rail,
    fields: [railField, ...(rail ? fieldsOf(rail) : [])] as readonly Field[],
    onEdit: (name: string) => {
      if (name === railField.name) redraw((count) => count + 1);
    },
  };
}

function Target({ visit, session }: Own) {
  const { t } = useText();
  const { recipient } = visit.desk;
  const { rail, fields, onEdit } = useTarget(visit);
  return (
    <>
      <p>{t("recipients.formHint")}</p>
      <Form
        visit={visit}
        fields={fields}
        onEdit={onEdit}
        action="recipients.send"
        unknown="sent.unknown"
        send={async (values, put) => {
          const { resendAt } = await recipient.mail(wantedOf(rail as Rail, values), session);
          put({ sent: { email: session.email, resendAt, again: false } });
          return "same";
        }}
      />
    </>
  );
}

function Letter({ visit, session, wanted }: Own & { wanted: Wanted }) {
  const { t } = useText();
  const { issue } = visit.work;
  return (
    <>
      <Facts wanted={wanted} />
      {issue?.kind === "refused" && issue.code === "TOKEN_INVALID" && (
        <p>{t("recipients.tokenHint")}</p>
      )}
      <Mail
        visit={visit}
        email={session.email}
        text="recipients.sent"
        first="recipients.send"
        request={() => visit.desk.recipient.mail(wanted, session)}
      />
    </>
  );
}

const notices = {
  added: "notice.recipientAdded",
  found: "notice.recipientFound",
  gone: "notice.recipientGone",
  earlier: "notice.recipientEarlier",
} as const satisfies Record<Added, MessageKey>;

/** The mailbox is confirmed. Another tab may not know the target, so it is asked for. */
function Complete({ visit, session, adding }: StepProps) {
  const { t } = useText();
  const { recipient } = visit.desk;
  const { wanted } = adding;
  const { rail, fields, onEdit } = useTarget(visit);
  return (
    <>
      {wanted ? <Facts wanted={wanted} /> : <p>{t("recipients.again")}</p>}
      <Form
        visit={visit}
        fields={[...(wanted ? [] : fields), fundProof, code]}
        onEdit={onEdit}
        action="action.add"
        unknown={adding.stuck ? "recipients.stuck" : "recipients.unknown"}
        send={async (values, _, finish) => {
          const outcome = await recipient.add(
            wanted ?? wantedOf(rail as Rail, values),
            { fundPassword: `${values.fund}`, otp: `${values.code}` },
            session,
          );
          finish(notices[outcome], "recipients");
          return "same";
        }}
      />
      {adding.stuck && (
        <Act
          visit={visit}
          plain
          action="recipients.lookup"
          run={async (_, finish) => {
            finish(notices[await recipient.find(session)], "recipients");
            return "same";
          }}
        />
      )}
    </>
  );
}

function stepOf({ open, wanted, token }: Adding) {
  if (!open) return "list";
  if (token) return "complete";
  return wanted ? "letter" : "target";
}
const titles = {
  list: "recipients.saved",
  target: "recipients.new",
  letter: "sent.title",
  complete: "recipients.confirm",
} as const;

export function Recipients({ visit, session }: Own) {
  const { t } = useText();
  const { desk, busy, letter, work } = visit;
  const { recipient } = desk;
  const adding = useSyncExternalStore(recipient.subscribe, recipient.read);
  const [round, again] = useState(0);
  const step = stepOf(adding);
  const heading = useHeading(`${step} ${round}`);
  useEffect(() => {
    if (!letter) return;
    recipient.receive(letter.token);
    desk.links.drop(letter.id);
  }, [desk, recipient, letter]);
  if (letter || adding.asking) return <p role="status">{t("form.loading")}</p>;
  const { wanted } = adding;
  return (
    <>
      {adding.compare && (
        <section aria-labelledby="recipients-saved">
          <h2 id="recipients-saved">{t("recipients.saved")}</h2>
          <Rows visit={visit} />
        </section>
      )}
      <h2 ref={heading} tabIndex={-1}>
        {t(titles[step])}
      </h2>
      {step === "list" ? (
        <>
          <Problem visit={visit} unknown="recipients.deleteUnknown" />
          <Rows key={round} visit={visit} reread={() => again((count) => count + 1)} />
        </>
      ) : null}
      <Needs visit={visit} session={session}>
        {step === "list" && (
          <Press
            type="button"
            className="wallet-action"
            blocked={busy}
            onClick={() => {
              if (busy) return;
              desk.restart();
              recipient.open();
            }}
          >
            {t("recipients.new")}
          </Press>
        )}
        {step === "target" && <Target visit={visit} session={session} />}
        {step === "letter" && wanted && <Letter visit={visit} session={session} wanted={wanted} />}
        {step === "complete" && <Complete visit={visit} session={session} adding={adding} />}
      </Needs>
      {step !== "list" && (
        <div className="kyc-actions">
          {wanted && (
            <Press
              type="button"
              className="wallet-plain"
              blocked={busy}
              onClick={() => {
                if (busy) return;
                desk.restart();
                desk.type(work.view, railField.name, wanted.rail);
                for (const [name, value] of Object.entries(wanted.values))
                  desk.type(work.view, name, value);
                recipient.edit();
              }}
            >
              {t("action.change")}
            </Press>
          )}
          <Press
            type="button"
            className="wallet-plain"
            blocked={busy}
            onClick={() => {
              if (busy) return;
              desk.restart();
              recipient.clear();
            }}
          >
            {t("action.cancel")}
          </Press>
        </div>
      )}
    </>
  );
}
