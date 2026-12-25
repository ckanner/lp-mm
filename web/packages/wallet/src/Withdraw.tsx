import {
  amountUnits,
  type Currency,
  type MessageKey,
  type Rail,
  walletValues,
} from "@lpmm/contracts/wallet";
import { useEffect, useState, useSyncExternalStore } from "react";
import { isEmail, type Output, refusalOf } from "./api";
import { Form, Press, Problem, useHeading, type Visit } from "./Form";
import { Fact, only } from "./Funds";
import { code, type Field, fundProof } from "./fields";
import { formatMoney, formatTime } from "./format";
import { queues } from "./intent";
import { Mail } from "./Mail";
import { Facts, Needs, Rows } from "./Recipients";
import { fieldsOf, railField, wantedOf } from "./recipient";
import type { Own } from "./Settings";
import { useText } from "./text";
import {
  currencyOf,
  type News,
  type Offer,
  type Order,
  type Saved,
  type Sent,
  type Withdrawing,
} from "./withdrawal";

const amounts = { USD: "withdraw.amountUsd", USDT: "withdraw.amountUsdt" } as const;
const saving = "yes";
const keepField = {
  name: "keep",
  label: "withdraw.keep",
  kind: "choice",
  auto: "off",
  options: [
    ["no", "withdraw.keepNo"],
    [saving, "withdraw.keepYes"],
  ],
} as const satisfies Field;
const bearerField = {
  name: "bearer",
  label: "withdraw.bearer",
  kind: "choice",
  auto: "off",
  options: walletValues.chargeBearers.map((name) => [name, `chargeBearer.${name}`] as const),
} as const satisfies Field;
const contact = {
  name: "contact",
  label: "withdraw.email",
  hint: "withdraw.emailHint",
  kind: "text",
  auto: "email",
  clean: (typed) => typed.trim(),
  fits: isEmail,
  wrong: "form.emailInvalid",
} as const satisfies Field;

export function amountOf(currency: Currency): Field {
  return {
    name: "amount",
    label: amounts[currency],
    hint: "withdraw.amountHint",
    kind: "text",
    auto: "off",
    mode: "decimal",
    clean: (typed) => typed.trim(),
    // The limits, the fee and the balance are for the server to judge.
    fits(text) {
      try {
        return amountUnits(text, currency) > 0n;
      } catch {
        return false;
      }
    },
    wrong: "withdraw.amountInvalid",
  };
}

function Target({ saved }: { saved: Saved }) {
  const { t } = useText();
  return (
    <dl className="facts">
      <Fact name="recipients.label">{saved.label}</Fact>
      <Fact name="recipients.rail">{t(`rail.${saved.rail as Rail}`)}</Fact>
      {saved.holderName && <Fact name="wire.holder">{saved.holderName}</Fact>}
      {saved.bankName && <Fact name="wire.bank">{saved.bankName}</Fact>}
      <Fact name="withdraw.target">{saved.displayTarget}</Fact>
    </dl>
  );
}

/**
 * What a request before may have come to, for as long as nobody knows. It keeps its own
 * news, so that whatever else the server refuses stays on the page beside it.
 */
function Doubt({ visit, session, doubt }: Own & { doubt: "unclear" | "stuck" }) {
  const { desk, busy } = visit;
  const { t } = useText();
  const [news, tell] = useState<MessageKey>();
  const looking = news === "form.loading";
  async function look() {
    if (busy || looking) return;
    tell("form.loading");
    try {
      await desk.withdrawal.find(session);
    } catch (error) {
      tell("withdraw.missed");
      if (refusalOf(error)?.code === "UNAUTHENTICATED") desk.doubt(session.csrf);
    }
  }
  return (
    <>
      <p>{t(doubt === "stuck" ? "withdraw.stuck" : "withdraw.unclear")}</p>
      {news && <p role="status">{t(news)}</p>}
      <div className="kyc-actions">
        <Press type="button" className="wallet-plain" blocked={busy || looking} onClick={look}>
          {t("action.checkOrder")}
        </Press>
      </div>
    </>
  );
}

/**
 * What the customer has in these currencies. It only informs: the server judges the amount,
 * and nothing waits for this.
 */
export function Balance({ visit, session, of }: Own & { of: readonly Currency[] }) {
  const { desk } = visit;
  const { t } = useText();
  const [items, show] = useState<Output<"readAssets">["items"]>();
  useEffect(() => {
    let live = true;
    desk.call("readAssets", {}, session).then(
      (overview) => {
        if (live) show(overview.items);
      },
      (error) => {
        if (!live) return;
        show([]);
        if (refusalOf(error)?.code === "UNAUTHENTICATED") desk.doubt(session.csrf);
      },
    );
    return () => {
      live = false;
    };
  }, [desk, session]);
  const none = t(items ? "assets.none" : "form.loading");
  return (
    <dl className="facts">
      {of.map((currency) => {
        const row = only((items ?? []).filter((item) => item.currency === currency));
        return (
          <Fact key={currency} name="withdraw.available">
            {row ? formatMoney(row.available, currency) : none}
          </Fact>
        );
      })}
    </dl>
  );
}

function Available({ currency, ...own }: Own & { currency: Currency }) {
  const { t } = useText();
  return (
    <>
      <Balance {...own} of={[currency]} />
      <p>{t("withdraw.availableHint")}</p>
    </>
  );
}

function Fill({ visit, session, to }: Own & { to: Saved | "new" }) {
  const { desk, work, busy } = visit;
  const { t } = useText();
  const [, redraw] = useState(0);
  const saved = to === "new" ? undefined : to;
  const rail = (saved?.rail ?? desk.draft(work.view, railField.name)) as Rail | "";
  const keep = !saved && desk.draft(work.view, keepField.name) === saving;
  const [label, ...target] = !saved && rail ? fieldsOf(rail) : [];
  const fields: readonly Field[] = [
    { ...railField, when: !saved },
    ...target,
    { ...bearerField, when: rail === "USD_SWIFT" },
    ...(rail ? [amountOf(currencyOf(rail))] : []),
    contact,
    { ...keepField, when: !saved },
    ...(label ? [{ ...label, when: keep }] : []),
  ];
  return (
    <>
      {saved && <Target saved={saved} />}
      {rail && <Available visit={visit} session={session} currency={currencyOf(rail)} />}
      <Form
        visit={visit}
        fields={fields}
        onEdit={(name) => {
          if (name === railField.name || name === keepField.name) redraw((count) => count + 1);
        }}
        action="withdraw.preview"
        unknown="withdraw.previewUnknown"
        send={async (values) => {
          const { amount, bearer, contact: email } = values as Record<string, string>;
          await desk.withdrawal.preview(
            {
              rail: rail as Rail,
              amount: `${amount}`,
              bearer: `${bearer}`,
              email: `${email}`,
              to: saved ? { saved } : { wanted: wantedOf(rail as Rail, values), keep },
            },
            session,
          );
          return "same";
        }}
      />
      <Press
        type="button"
        className="wallet-plain"
        blocked={busy}
        onClick={() => {
          if (busy) return;
          desk.restart();
          desk.withdrawal.choose(undefined);
        }}
      >
        {t("withdraw.other")}
      </Press>
    </>
  );
}

const notices = {
  sent: "notice.withdrawalSent",
  found: "notice.withdrawalFound",
  earlier: "notice.withdrawalEarlier",
  unlike: "notice.withdrawalUnlike",
} as const satisfies Record<Sent, MessageKey>;

/** The terms are those of the server. The customer agrees to exactly what is shown. */
function Terms({ offer: { plan, terms } }: { offer: Offer }) {
  const { t } = useText();
  const { to } = plan;
  const money = (value: string) => formatMoney(value, currencyOf(plan.rail));
  return (
    <>
      {"saved" in to ? <Target saved={to.saved} /> : <Facts wanted={to.wanted} />}
      <dl className="facts">
        {plan.bearer && (
          <Fact name="withdraw.bearer">{t(`chargeBearer.${plan.bearer as "SHA" | "OUR"}`)}</Fact>
        )}
        <Fact name="withdraw.requested">{money(terms.requestedAmount)}</Fact>
        <Fact name="withdraw.fee">{money(terms.feeAmount)}</Fact>
        <Fact name="withdraw.net">{money(terms.netAmount)}</Fact>
        <Fact name="withdraw.limits">
          {t("withdraw.range", { min: money(terms.minimum), max: money(terms.maximum) })}
        </Fact>
        <Fact name="withdraw.revision">{terms.feeRevision}</Fact>
        <Fact name="withdraw.email">{plan.email}</Fact>
      </dl>
    </>
  );
}

function Confirm({ visit, session, offer }: Own & { offer: Offer }) {
  const { t } = useText();
  const { desk, work, busy } = visit;
  const { recipient, withdrawal } = desk;
  const { token, wanted: mailed } = useSyncExternalStore(recipient.subscribe, recipient.read);
  const { to } = offer.plan;
  const wanted = "wanted" in to && to.keep ? to.wanted : undefined;
  const same = wanted && JSON.stringify(mailed?.request) === JSON.stringify(wanted.request);
  const { issue } = work;
  const refused = issue?.kind === "refused" ? issue.code : undefined;
  return (
    <>
      {wanted && !(same && token) ? (
        <>
          <p>{t("withdraw.mail")}</p>
          <Mail
            visit={visit}
            email={session.email}
            text="recipients.sent"
            first="recipients.send"
            request={() => recipient.mail(wanted, session)}
          />
        </>
      ) : (
        <Form
          visit={visit}
          fields={[fundProof, code]}
          action="withdraw.submit"
          unknown="withdraw.unknown"
          send={async (values, _, finish) => {
            try {
              const outcome = await withdrawal.submit(
                { fundPassword: values.fund, otp: values.code, mailToken: token },
                session,
              );
              finish(notices[outcome], "withdraw");
              return "same";
            } catch (error) {
              // The link is of no use any more. Another letter has to be sent.
              if (refusalOf(error)?.code === "TOKEN_INVALID") recipient.edit();
              throw error;
            }
          }}
        >
          {refused === "BENEFICIARY_EXISTS" && <p>{t("withdraw.existsHint")}</p>}
        </Form>
      )}
      <div className="kyc-actions">
        <Press
          type="button"
          className="wallet-plain"
          blocked={busy}
          onClick={() => {
            if (busy) return;
            // The fields come back as they were. The secrets do not.
            for (const { name } of [fundProof, code]) desk.type(work.view, name, "");
            desk.forget();
            withdrawal.edit();
          }}
        >
          {t("action.change")}
        </Press>
      </div>
    </>
  );
}

const parts = [
  ["withdraw.settled", "settledAmount"],
  ["withdraw.charged", "chargedFeeAmount"],
  ["withdraw.refunded", "refundedAmount"],
] as const satisfies readonly (readonly [MessageKey, keyof Order])[];

/** Every amount and state comes from the server. Nothing is added up here. */
export function Result({ order }: { order: Order }) {
  const { t } = useText();
  const currency = currencyOf(order.rail);
  const some = (value: string) => amountUnits(value, currency, true) > 0n;
  const { returnedAmount } = order;
  if (!parts.some(([, part]) => some(order[part]))) return null;
  return (
    <section className="wallet-result" aria-labelledby="withdraw-result">
      <h3 id="withdraw-result">{t("withdraw.result")}</h3>
      <dl className="facts">
        {parts.map(([name, part]) => (
          <Fact key={part} name={name}>
            {formatMoney(order[part], currency)}
          </Fact>
        ))}
      </dl>
      <p>{t(order.displayStatus === "PROCESSING" ? "withdraw.rest" : "withdraw.sum")}</p>
      {some(returnedAmount) && (
        <>
          <dl className="facts">
            <Fact name="withdraw.returned">{formatMoney(returnedAmount, currency)}</Fact>
          </dl>
          <p>{t("withdraw.returnedHint")}</p>
        </>
      )}
    </section>
  );
}

/** Keeps reading the order while it is on this page. Nothing is sent again by itself. */
function useFollow({ desk }: Visit, session: Own["session"], id: string) {
  const { withdrawal } = desk;
  const [round, again] = useState(0);
  const [news, tell] = useState<News>();
  // biome-ignore lint/correctness/useExhaustiveDependencies: another order starts anew.
  useEffect(
    () =>
      withdrawal.follow(
        session,
        (next) => {
          tell(next);
          if (refusalOf(next.error)?.code === "UNAUTHENTICATED") desk.doubt(session.csrf);
        },
        round > 0,
      ),
    [desk, withdrawal, session, id, round],
  );
  const look = () => {
    tell(undefined);
    again(round + 1);
  };
  return { failed: news?.error !== undefined, over: news?.over, look };
}

function Progress({
  visit,
  session,
  order,
  offer,
  unlike,
}: Own & { order: Order; offer: Offer | undefined; unlike: boolean | undefined }) {
  const { locale, t } = useText();
  const { desk } = visit;
  const { withdrawal } = desk;
  const { withdrawalId, createdAt, completedAt, chargeBearer, failureReasonCode } = order;
  const { failed, over, look } = useFollow(visit, session, withdrawalId);
  const money = (value: string) => formatMoney(value, currencyOf(order.rail));
  const status = order.displayStatus as "PROCESSING" | "COMPLETED" | "FAILED";
  return (
    <>
      <div role="status">
        <p className="wallet-total">
          <strong>{t(`displayStatus.${status}`)}</strong>
          <span>{t(`detailStatus.${order.detailStatus as "COMPLETED"}`)}</span>
        </p>
        {status === "PROCESSING" && <p>{t(over ? "withdraw.paused" : "withdraw.pending")}</p>}
        {failed && <p>{t("withdraw.stale")}</p>}
      </div>
      <dl className="facts">
        {failureReasonCode && (
          <Fact name="withdraw.reason">
            {t(`failureReason.${failureReasonCode as "BANK_REJECTED"}`)}
          </Fact>
        )}
        <Fact name="withdraw.requested">{money(order.requestedAmount)}</Fact>
        <Fact name="withdraw.fee">{money(order.feeAmount)}</Fact>
        {status === "PROCESSING" && <Fact name="withdraw.net">{money(order.netAmount)}</Fact>}
        <Fact name="recipients.rail">{t(`rail.${order.rail as Rail}`)}</Fact>
        <Fact name="withdraw.target">{order.displayTarget}</Fact>
        {chargeBearer && (
          <Fact name="withdraw.bearer">{t(`chargeBearer.${chargeBearer as "SHA" | "OUR"}`)}</Fact>
        )}
        <Fact name="withdraw.createdAt">{formatTime(createdAt, locale)}</Fact>
        {completedAt && <Fact name="withdraw.completedAt">{formatTime(completedAt, locale)}</Fact>}
        <Fact name="withdraw.number">{withdrawalId}</Fact>
      </dl>
      <Result order={order} />
      {offer && <p className="notice">{t("withdraw.earlier")}</p>}
      {unlike && (
        <p className="notice">
          {t(status === "PROCESSING" ? "withdraw.unlike" : "withdraw.unlikeEnded")}
        </p>
      )}
      <div className="kyc-actions">
        <button type="button" className="wallet-plain" onClick={look}>
          {t("withdraw.refresh")}
        </button>
        {offer && (
          <button
            type="button"
            className="wallet-plain"
            onClick={() => {
              desk.restart();
              withdrawal.choose(undefined);
            }}
          >
            {t("withdraw.discard")}
          </button>
        )}
        {!(unlike && status === "PROCESSING") && (
          <button
            type="button"
            className="wallet-plain"
            onClick={() => {
              if (!offer) desk.restart();
              withdrawal.next(order);
            }}
          >
            {t(offer ? "withdraw.goOn" : "withdraw.another")}
          </button>
        )}
      </div>
    </>
  );
}

/** Looks up what became of a request before. */
function Before({ visit, session, before }: Own & { before: string }) {
  const { t } = useText();
  const { failed, over, look } = useFollow(visit, session, before);
  return (
    <>
      {failed ? (
        <div role="alert">
          <p>{t("withdraw.notFound")}</p>
          {over && <p>{t("withdraw.lookupOver")}</p>}
        </div>
      ) : (
        <p role="status">{t("form.loading")}</p>
      )}
      <div className="kyc-actions">
        <button type="button" className="wallet-action" onClick={look}>
          {t("recipients.lookup")}
        </button>
        {failed && (
          <button type="button" className="wallet-plain" onClick={visit.desk.withdrawal.resume}>
            {t("withdraw.resume")}
          </button>
        )}
      </div>
    </>
  );
}

function Choose({ visit, session }: Own) {
  const { t } = useText();
  const { desk, work } = visit;
  const choose = (to: Saved | "new") => {
    desk.restart();
    desk.type(work.view, contact.name, session.email);
    desk.withdrawal.choose(to);
  };
  return (
    <>
      <Rows visit={visit} pick={choose} />
      <button type="button" className="wallet-action" onClick={() => choose("new")}>
        {t("withdraw.new")}
      </button>
    </>
  );
}

const titles = {
  order: "withdraw.order",
  before: "withdraw.before",
  confirm: "withdraw.confirm",
  fill: "withdraw.fill",
  choose: "withdraw.choose",
} as const;
function stepOf({ order, before, offer, to }: Withdrawing) {
  if (order) return "order";
  if (before) return "before";
  if (offer) return "confirm";
  return to ? "fill" : "choose";
}

export function Withdraw({ visit, session }: Own) {
  const { t } = useText();
  const { withdrawal } = visit.desk;
  const state = useSyncExternalStore(withdrawal.subscribe, withdrawal.read);
  const [keeps] = useState(withdrawal.keeps);
  const { order, before, offer, to, doubt, unlike } = state;
  const step = stepOf(state);
  // The form goes away when there is nothing left to submit, and the focus with it.
  const heading = useHeading(`${step} ${doubt}`);
  return (
    <>
      <h2 ref={heading} tabIndex={-1}>
        {t(titles[step])}
      </h2>
      {order && (
        <Progress
          key={order.withdrawalId}
          visit={visit}
          session={session}
          order={order}
          offer={offer}
          unlike={unlike}
        />
      )}
      {step === "before" && (
        <Before key={before} visit={visit} session={session} before={`${before}`} />
      )}
      {step !== "order" && step !== "before" && (
        <Needs visit={visit} session={session}>
          {!keeps && <p className="notice">{t(queues() ? "withdraw.storage" : "form.locks")}</p>}
          {keeps && step === "choose" && <Choose visit={visit} session={session} />}
          {step === "fill" && to && <Fill visit={visit} session={session} to={to} />}
          {step === "confirm" && offer && <Terms offer={offer} />}
          {step === "confirm" && offer && doubt !== "stuck" && (
            <Confirm visit={visit} session={session} offer={offer} />
          )}
          {doubt === "stuck" && <Problem visit={visit} unknown="withdraw.unknown" />}
        </Needs>
      )}
      {doubt && step !== "order" && step !== "before" && (
        <Doubt key={doubt} visit={visit} session={session} doubt={doubt} />
      )}
    </>
  );
}
