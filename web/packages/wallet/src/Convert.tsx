import { brand, type Currency, type MessageKey } from "@lpmm/contracts/wallet";
import { useCountdown } from "@lpmm/ui/Clock";
import { useEffect, useState, useSyncExternalStore } from "react";
import { type Output, refusalOf } from "./api";
import { Announcement, Countdown, summaryOf } from "./Countdown";
import {
  type Converting,
  type News,
  type Offer,
  type Order,
  type Plan,
  type Quote,
  termsOf,
  type Verdict,
} from "./conversion";
import type { Task } from "./desk";
import { Act, Form, Press, Problem, useHeading, type Visit } from "./Form";
import { Fact } from "./Funds";
import { formatMoney, formatTime } from "./format";
import { queues } from "./intent";
import { hrefOf } from "./route";
import type { Own } from "./Settings";
import { useText } from "./text";
import { amountOf, Balance } from "./Withdraw";

const support = `mailto:${brand.supportEmail}`;
const direction = "direction";
const directions = [
  ["USD", "convert.buy"],
  ["USDT", "convert.sell"],
] as const satisfies readonly (readonly [Currency, MessageKey])[];
const amounts = { USD: "convert.amountUsd", USDT: "convert.amountUsdt" } as const;
/** Settled by looking at the session again. */
const recheck: readonly string[] = ["ACCOUNT_SUSPENDED", "KYC_REQUIRED"];
/** The page itself says it better, once. */
const told: readonly string[] = ["QUOTE_EXPIRED", "QUOTE_INVALIDATED"];

const codeOf = ({ issue }: Visit["work"]) => (issue?.kind === "refused" ? issue.code : undefined);

/** The figures are those of the server. None is worked out here. */
function Figures({ row }: { row: Quote | Order }) {
  const { t } = useText();
  const { paid, got } = summaryOf(row);
  return (
    <>
      <Fact name="convert.paid">{paid}</Fact>
      <Fact name="convert.got">{got}</Fact>
      <Fact name="convert.fee">{formatMoney(row.feeAmount, row.feeCurrency as Currency)}</Fact>
      <Fact name="convert.rate">{t("convert.rateValue", { rate: row.rate })}</Fact>
    </>
  );
}

type Terms = Output<"readConvertTerms">;
/** Undefined while it is read, and "failed" when it could not be. */
function useTerms({ desk }: Visit, session: Own["session"], round: number) {
  const [terms, show] = useState<Terms | "failed">();
  // biome-ignore lint/correctness/useExhaustiveDependencies: a new round reads again.
  useEffect(() => {
    let live = true;
    show(undefined);
    desk.call("readConvertTerms", {}, session).then(
      (value) => {
        if (live) show(value);
      },
      (error) => {
        if (!live) return;
        show("failed");
        if (refusalOf(error)?.code === "UNAUTHENTICATED") desk.doubt(session.csrf);
      },
    );
    return () => {
      live = false;
    };
  }, [desk, session, round]);
  return terms;
}

function Fill({ visit, session }: Own) {
  const { desk, work } = visit;
  const { conversion } = desk;
  const { t } = useText();
  const [round, again] = useState(0);
  const [, redraw] = useState(0);
  const terms = useTerms(visit, session, round);
  const from = (desk.draft(work.view, direction) || "USD") as Currency;
  const row = terms && terms !== "failed" ? termsOf(terms.directions, from) : undefined;
  const { minAmount: min, maxAmount: max } = row ?? {};
  /** What was asked or answered before is about something else. */
  function change() {
    desk.forget();
    conversion.edit();
  }
  return (
    <>
      <div className="kyc-form">
        <fieldset className="kyc-type">
          <legend>{t("convert.direction")}</legend>
          <div className="kyc-choices">
            {directions.map(([value, text]) => (
              <label key={value} className="kyc-choice">
                <input
                  type="radio"
                  name={direction}
                  value={value}
                  checked={value === from}
                  onChange={() => {
                    desk.type(work.view, direction, value, true);
                    change();
                    redraw((count) => count + 1);
                  }}
                />
                <span>{t(text)}</span>
              </label>
            ))}
          </div>
        </fieldset>
      </div>
      <Balance key={round} visit={visit} session={session} of={[from]} />
      {min && max && (
        <dl className="facts">
          <Fact name="convert.limits">
            {t("convert.range", { min: formatMoney(min, from), max: formatMoney(max, from) })}
          </Fact>
        </dl>
      )}
      <p role="status">
        {!terms && t("form.loading")}
        {terms && !row && t("convert.termsFailed")}
        {row && !row.open && t("convert.closed")}
      </p>
      {row?.open !== false && (
        <Form
          key={from}
          visit={visit}
          fields={[
            {
              ...amountOf(from),
              name: `amount${from}`,
              label: amounts[from],
              hint: "convert.amountHint",
            },
          ]}
          onEdit={change}
          action="action.getQuote"
          unknown="convert.quoteUnknown"
          send={async (values) => {
            try {
              await conversion.quote({ from, amount: `${values[`amount${from}`]}` }, session);
              return "same";
            } catch (error) {
              if (refusalOf(error)?.code === "CONVERT_UNAVAILABLE") again((count) => count + 1);
              throw error;
            }
          }}
        />
      )}
      <button type="button" className="wallet-plain" onClick={() => again((count) => count + 1)}>
        {t("assets.refresh")}
      </button>
    </>
  );
}

function Change({ visit }: { visit: Visit }) {
  const { t } = useText();
  const { desk, busy } = visit;
  return (
    <Press
      type="button"
      className="wallet-plain"
      blocked={busy}
      onClick={() => {
        if (busy) return;
        desk.forget();
        desk.conversion.edit();
      }}
    >
      {t("action.change")}
    </Press>
  );
}

const notices = {
  done: "notice.conversionDone",
  earlier: "notice.conversionEarlier",
  unlike: "notice.conversionUnlike",
} as const satisfies Record<"done" | Verdict, MessageKey>;

/** One press, one request. The time that is left is looked at again before it leaves. */
function Confirm({ visit, session, action }: Own & { action: MessageKey }) {
  const run: Task = async (_, finish) => {
    const outcome = await visit.desk.conversion.submit(session);
    if (outcome !== "late") finish(notices[outcome], "convert");
    return "same";
  };
  return <Act visit={visit} action={action} run={run} />;
}

function Again({ visit, session, plan, asking }: Own & { plan: Plan; asking?: () => void }) {
  const run: Task = async () => {
    asking?.();
    await visit.desk.conversion.quote(plan, session);
    return "same";
  };
  return <Act visit={visit} action="convert.again" run={run} />;
}

function Quoted({ visit, session, offer, seconds }: Own & { offer: Offer; seconds: number }) {
  const { t } = useText();
  return (
    <>
      <p>{t("convert.summary", summaryOf(offer.quote))}</p>
      {!visit.busy && <Countdown seconds={seconds} />}
      <dl className="facts">
        <Figures row={offer.quote} />
      </dl>
      <p>{t("convert.spread")}</p>
      <p>{t("convert.promise")}</p>
      <Problem visit={visit} unknown="convert.unknown" />
      <div className="kyc-actions">
        <Confirm visit={visit} session={session} action="convert.submit" />
        <Change visit={visit} />
      </div>
    </>
  );
}

/** Looks for the order as long as it is not there, and never sends anything by itself. */
function useSearch({ desk, busy }: Visit, session: Own["session"]) {
  const { conversion } = desk;
  const [round, again] = useState(0);
  const [news, tell] = useState<News>();
  useEffect(() => {
    if (busy) return;
    return conversion.follow(
      session,
      (next) => {
        tell(next);
        if (refusalOf(next.error)?.code === "UNAUTHENTICATED") desk.doubt(session.csrf);
      },
      round > 0,
    );
  }, [desk, conversion, session, round, busy]);
  function look() {
    tell(undefined);
    again(round + 1);
  }
  return { news, asked: round > 0, look };
}

const due = "OUTSTANDING_DUE";
/** No other quote or confirmation would be accepted either. */
function Due() {
  const { t } = useText();
  return (
    <>
      <p role="alert">{t("convert.due")}</p>
      <a className="wallet-plain" href={support}>
        {t("withdraw.support")}
      </a>
    </>
  );
}

function Doubt({
  visit,
  session,
  doubt,
  offer,
  seconds,
  plan,
}: Own &
  Readonly<{
    doubt: "unclear" | "stuck";
    offer: Offer | undefined;
    seconds: number;
    plan: Plan;
  }>) {
  const { t } = useText();
  const { work, busy } = visit;
  // A confirmation without an answer is what this is all about. A quote without one is not.
  const [quoting, start] = useState(false);
  const { news, asked, look } = useSearch(visit, session);
  const unclear = offer ? "convert.unclearHint" : "convert.unclearLate";
  const owes = codeOf(work) === due;
  const missed = asked && (news ? "withdraw.missed" : "form.loading");
  return (
    <>
      <p role="status">{t(doubt === "stuck" ? "convert.stuckHint" : unclear)}</p>
      <p role="status">
        {missed && t(missed)} {news?.over && t("convert.lookupOver")}
      </p>
      <Press type="button" className="wallet-plain" blocked={busy} onClick={look}>
        {t("recipients.lookup")}
      </Press>
      {owes && <Due />}
      {!owes && (quoting || work.issue?.kind !== "unknown") && (
        <Problem visit={visit} unknown="convert.quoteUnknown" />
      )}
      {offer && (
        <>
          {!busy && <Countdown seconds={seconds} />}
          <dl className="facts">
            <Figures row={offer.quote} />
          </dl>
          <Confirm visit={visit} session={session} action="convert.sendAgain" />
        </>
      )}
      {!offer && !owes && doubt === "unclear" && (
        <div className="kyc-actions">
          <Again visit={visit} session={session} plan={plan} asking={() => start(true)} />
          <Change visit={visit} />
        </div>
      )}
    </>
  );
}

/** Looks up what became of a request before. */
function Before({ visit, session }: Own) {
  const { t } = useText();
  const { news, look } = useSearch(visit, session);
  return (
    <>
      {news ? (
        <div role="alert">
          <p>{t("convert.notFound")}</p>
          {news.over && <p>{t("convert.lookupOver")}</p>}
        </div>
      ) : (
        <p role="status">{t("form.loading")}</p>
      )}
      <div className="kyc-actions">
        <button type="button" className="wallet-action" onClick={look}>
          {t("recipients.lookup")}
        </button>
        {news && (
          <button type="button" className="wallet-plain" onClick={visit.desk.conversion.resume}>
            {t("convert.resume")}
          </button>
        )}
      </div>
    </>
  );
}

function Receipt({
  visit,
  session,
  order,
  verdict,
}: Own & { order: Order; verdict: Verdict | undefined }) {
  const { locale, t } = useText();
  const { desk } = visit;
  const of = [order.fromCurrency, order.toCurrency] as Currency[];
  return (
    <>
      <dl className="facts">
        <Figures row={order} />
        <Fact name="convert.filledAt">{formatTime(order.filledAt, locale)}</Fact>
        <Fact name="convert.number">{order.orderId}</Fact>
      </dl>
      {verdict && <p className="notice">{t(`convert.${verdict}`)}</p>}
      <Balance visit={visit} session={session} of={of} />
      <div className="kyc-actions">
        <button
          type="button"
          className="wallet-action"
          onClick={() => {
            // What was not carried out stays filled in for another try.
            if (verdict !== "earlier") desk.restart();
            desk.conversion.next(order);
          }}
        >
          {t("convert.another")}
        </button>
        <a className="wallet-plain" href={hrefOf("transactions")}>
          {t("page.transactions")}
        </a>
      </div>
    </>
  );
}

const titles = {
  order: "convert.order",
  before: "convert.before",
  unclear: "convert.unclear",
  stuck: "convert.stuck",
  confirm: "convert.confirm",
  late: "convert.late",
  changed: "convert.changed",
  fill: "convert.fill",
} as const;
function stepOf({ order, before, doubt, offer, ended }: Converting): keyof typeof titles {
  if (order) return "order";
  if (before) return "before";
  if (doubt) return doubt;
  return offer ? "confirm" : (ended ?? "fill");
}

/** Everything that leads to a new conversion. */
function New({ visit, session, seconds, state }: Own & { seconds: number; state: Converting }) {
  const { t } = useText();
  const { offer, ended, plan, open } = state;
  const code = codeOf(visit.work);
  if (code === due) return <Due />;
  return (
    <>
      {open && <p className="notice">{t("convert.open")}</p>}
      {offer && <Quoted visit={visit} session={session} offer={offer} seconds={seconds} />}
      {!offer && ended && plan && (
        <>
          <p>{t(`convert.${ended}Hint`, { paid: formatMoney(plan.amount, plan.from) })}</p>
          {!told.includes(`${code}`) && <Problem visit={visit} unknown="convert.quoteUnknown" />}
          <div className="kyc-actions">
            <Again visit={visit} session={session} plan={plan} />
            <Change visit={visit} />
          </div>
        </>
      )}
      {!offer && !ended && <Fill visit={visit} session={session} />}
      {recheck.includes(`${code}`) && (
        <button type="button" className="wallet-plain" onClick={visit.desk.check}>
          {t("shell.checkSession")}
        </button>
      )}
    </>
  );
}

export function Convert({ visit, session }: Own) {
  const { t } = useText();
  const { desk, busy } = visit;
  const { conversion } = desk;
  const state = useSyncExternalStore(conversion.subscribe, conversion.read);
  const [keeps] = useState(conversion.keeps);
  const { order, offer, ended, doubt, plan, verdict } = state;
  const step = stepOf(state);
  // The button that had the focus goes with the quote, whatever the step.
  const heading = useHeading(`${step} ${offer !== undefined}`);
  const seconds = useCountdown(offer?.clock) ?? 0;
  const over = offer !== undefined && seconds === 0;
  // What was sent in time is for the server to decide.
  useEffect(() => {
    if (over && !busy) conversion.expire();
  }, [conversion, over, busy]);
  useEffect(() => {
    if (!offer || busy) return;
    return conversion.watch(session, offer, (error) => {
      if (refusalOf(error)?.code === "UNAUTHENTICATED") desk.doubt(session.csrf);
    });
  }, [desk, conversion, session, offer, busy]);
  const quiet = doubt || order;
  return (
    <>
      <h2 ref={heading} tabIndex={-1}>
        {t(titles[step])}
      </h2>
      <Announcement
        offer={quiet ? undefined : offer}
        seconds={seconds}
        ended={quiet ? undefined : ended}
        held={busy}
      />
      {order && <Receipt visit={visit} session={session} order={order} verdict={verdict} />}
      {step === "before" && <Before visit={visit} session={session} />}
      {(step === "unclear" || step === "stuck") && plan && (
        <Doubt
          key={step}
          visit={visit}
          session={session}
          doubt={step}
          offer={offer}
          seconds={seconds}
          plan={plan}
        />
      )}
      {step !== "order" &&
        step !== "before" &&
        !doubt &&
        (keeps ? (
          <New visit={visit} session={session} seconds={seconds} state={state} />
        ) : (
          <p className="notice">{t(queues() ? "convert.storage" : "form.locks")}</p>
        ))}
    </>
  );
}
