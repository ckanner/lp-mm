import type { Currency, MessageKey, Rail, TransactionType } from "@lpmm/contracts/wallet";
import { type FormEvent, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import type { Output } from "./api";
import { DateField, dateIn } from "./DateField";
import { Export } from "./Export";
import { Press, Problem, useReturn, type Visit } from "./Form";
import { Copied, Fact, Missing } from "./Funds";
import { formatMoney, formatTime } from "./format";
import {
  type Chosen,
  choices,
  everything,
  feeOf,
  filterOf,
  flawOf,
  paidOf,
  pickedOf,
  type Row,
  returnedOf,
  rowOf,
  stateOf,
  zoneOf,
} from "./history";
import { type Issue, issueOf } from "./issue";
import { Load } from "./Load";
import type { Own } from "./Settings";
import { useText } from "./text";
import { Result } from "./Withdraw";

const lists = [
  ["type", "csv.type", "transactionType"],
  ["status", "csv.status", "displayStatus"],
  ["currency", "transactions.currency", undefined],
] as const;

/** Nothing is asked for until the customer says so. */
function Filter({ visit, apply }: { visit: Visit; apply: (chosen: Chosen) => void }) {
  const { t } = useText();
  const { desk, work } = visit;
  const id = useId();
  const form = useRef<HTMLFormElement>(null);
  const [open, show] = useState(false);
  const [flaw, tell] = useState<ReturnType<typeof flawOf>>();
  useReturn(desk, work.view, form);
  const wrong = (name: "from" | "to") => flaw?.[0] === name && t(flaw[1]);
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const { currentTarget } = event;
    const value = (name: string) =>
      (currentTarget.elements.namedItem(name) as HTMLSelectElement).value;
    const chosen = {
      type: value("type"),
      status: value("status"),
      currency: value("currency"),
      from: dateIn(currentTarget, "from"),
      to: dateIn(currentTarget, "to"),
    };
    const found = flawOf(chosen, false);
    tell(found);
    if (found) return (currentTarget.elements.namedItem(found[0]) as HTMLInputElement).focus();
    apply(chosen);
  }
  return (
    <>
      <button
        type="button"
        className="wallet-plain history-fold"
        aria-expanded={open}
        aria-controls={id}
        onClick={() => show(!open)}
      >
        {t("transactions.filter")}
      </button>
      <form ref={form} id={id} className="history-form" onSubmit={submit} noValidate>
        {lists.map(([name, label, text]) => (
          <div key={name} className="wallet-field">
            <label htmlFor={`${id}-${name}`}>{t(label)}</label>
            <select
              id={`${id}-${name}`}
              name={name}
              defaultValue={desk.draft(work.view, name)}
              onInput={({ currentTarget }) => desk.type(work.view, name, currentTarget.value, true)}
            >
              <option value="">{t("transactions.all")}</option>
              {choices[name].map((value) => (
                <option key={value} value={value}>
                  {text ? t(`${text}.${value}` as "displayStatus.FAILED") : value}
                </option>
              ))}
            </select>
          </div>
        ))}
        <DateField visit={visit} name="from" text="transactions.from" wrong={wrong("from")} />
        <DateField visit={visit} name="to" text="transactions.to" wrong={wrong("to")} />
        <div className="kyc-actions">
          <button type="submit" className="wallet-action">
            {t("transactions.apply")}
          </button>
          <button
            type="button"
            className="wallet-plain"
            onClick={({ currentTarget }) => {
              for (const name of Object.keys(everything)) {
                desk.type(work.view, name, "");
                const all = currentTarget.form?.elements;
                (all?.namedItem(name) as HTMLInputElement).value = "";
              }
              tell(undefined);
              apply(everything);
            }}
          >
            {t("transactions.clear")}
          </button>
        </div>
      </form>
    </>
  );
}

type List = Readonly<{
  items: readonly Row[];
  next: string;
  /** When the first page was read. */
  readAt: string;
  /** The first row that came last. */
  fresh: number;
  busy: boolean;
  /** The list had to begin anew. */
  anew: boolean;
  issue?: Issue | undefined;
}>;
const blank: List = { items: [], next: "", readAt: "", fresh: 0, busy: true, anew: false };

/** Reads page after page. The answer to an earlier question never counts. */
function useList({ desk }: Visit, session: Own["session"], chosen: Chosen, round: number) {
  const [list, put] = useState(blank);
  const turn = useRef(0);
  async function read(cursor?: string, anew = false) {
    turn.current += 1;
    const mine = turn.current;
    put((now) => (cursor ? { ...now, busy: true, issue: undefined } : { ...blank, anew }));
    const asked = { ...filterOf(chosen, zoneOf()), ...(cursor ? { cursor } : {}) };
    let page: Output<"readTransactions">;
    try {
      page = await desk.call("readTransactions", asked, session);
    } catch (error) {
      if (mine !== turn.current) return;
      const issue = issueOf(error);
      const code = issue.kind === "refused" && issue.code;
      if (code === "UNAUTHENTICATED" && desk.doubt(session.csrf)) return;
      // The place in the list is no longer good. Never go on from another one in silence.
      if (cursor && code === "INVALID_REQUEST") return read(undefined, true);
      return put((now) => ({ ...now, busy: false, issue }));
    }
    if (mine !== turn.current) return;
    const readAt = new Date(desk.now()).toISOString();
    put(({ items, readAt: first, anew }) => ({
      items: [...items, ...page.items],
      next: page.nextCursor,
      readAt: first || readAt,
      fresh: items.length,
      busy: false,
      anew,
    }));
  }
  // biome-ignore lint/correctness/useExhaustiveDependencies: every other question starts anew.
  useEffect(() => {
    read();
    return () => {
      turn.current += 1;
    };
  }, [desk, session, chosen, round]);
  return { list, more: () => read(list.next) };
}

const columns = [
  "csv.type",
  "csv.requestedAmount",
  "csv.actualAmount",
  "withdraw.fee",
  "transactions.time",
  "csv.status",
] as const;

/** A narrow screen has no headings above the columns. */
function Cell({ name, children }: { name: MessageKey; children: string }) {
  const { t } = useText();
  return (
    <td>
      <span className="history-label">{t(name)}</span>
      {children}
    </td>
  );
}

function Line({ row, open }: { row: Row; open: () => void }) {
  const { locale, t } = useText();
  const type = t(`transactionType.${row.transactionType as TransactionType}`);
  const asked = formatMoney(row.requestedAmount, row.requestedCurrency as Currency);
  const time = formatTime(row.createdAt, locale);
  return (
    <tr>
      <th scope="row">
        {type}
        <small className="history-rail">{t(`rail.${row.rail as Rail}`)}</small>
      </th>
      <Cell name="csv.requestedAmount">{asked}</Cell>
      <Cell name="csv.actualAmount">{paidOf(row)}</Cell>
      <Cell name="withdraw.fee">{feeOf(row, t)}</Cell>
      <Cell name="transactions.time">{time}</Cell>
      <td className="history-state">{t(stateOf(row))}</td>
      <td className="history-open">
        <button
          type="button"
          className="wallet-plain"
          aria-label={`${t("action.details")} ${type} ${asked} ${time}`}
          onClick={open}
        >
          {t("action.details")}
        </button>
      </td>
    </tr>
  );
}

const utc = "UTC";

function Record({ row, order }: { row: Row; order?: Output<"readWithdrawal"> | undefined }) {
  const { locale, t } = useText();
  const { completedAt, createdAt, failureReasonCode, rate } = row;
  const returned = returnedOf(row);
  return (
    <>
      <p className="wallet-total">
        <strong>{t(stateOf(row))}</strong>
        <span>{t(`detailStatus.${row.detailStatus as "COMPLETED"}`)}</span>
      </p>
      <dl className="facts">
        {failureReasonCode && (
          <Fact name="withdraw.reason">
            {t(`failureReason.${failureReasonCode as "BANK_REJECTED"}`)}
          </Fact>
        )}
        <Fact name="csv.requestedAmount">
          {formatMoney(row.requestedAmount, row.requestedCurrency as Currency)}
        </Fact>
        <Fact name="csv.actualAmount">{paidOf(row)}</Fact>
        <Fact name="withdraw.fee">{feeOf(row, t)}</Fact>
        {returned && <Fact name="transactions.returned">{returned}</Fact>}
        {rate && <Fact name="csv.rate">{rate}</Fact>}
        <Fact name="csv.rail">{t(`rail.${row.rail as Rail}`)}</Fact>
        {order && <Fact name="withdraw.target">{order.displayTarget}</Fact>}
        <Fact name="csv.createdLocal">{formatTime(createdAt, locale)}</Fact>
        <Fact name="csv.createdUtc">{formatTime(createdAt, locale, utc)}</Fact>
        {completedAt && (
          <>
            <Fact name="csv.completedLocal">{formatTime(completedAt, locale)}</Fact>
            <Fact name="csv.completedUtc">{formatTime(completedAt, locale, utc)}</Fact>
          </>
        )}
        <Copied name="csv.transactionId" value={row.transactionId} />
      </dl>
      {order && <Result order={order} />}
    </>
  );
}

/** What the list knows is there at once, also when the latest cannot be read. */
function Detail({ visit, row, closed }: { visit: Visit; row: Row; closed: () => void }) {
  const { t } = useText();
  const id = useId();
  const dialog = useRef<HTMLDialogElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  const { transactionId, transactionType } = row;
  const known = <Record row={row} />;
  useLayoutEffect(() => {
    if (!dialog.current?.open) dialog.current?.showModal();
    heading.current?.focus();
  }, []);
  const lost = (
    <>
      {known}
      <Missing />
    </>
  );
  return (
    <dialog ref={dialog} className="history-detail" aria-labelledby={id} onClose={closed}>
      <h2 ref={heading} id={id} tabIndex={-1}>
        {t("transactions.detail", {
          type: t(`transactionType.${transactionType as TransactionType}`),
        })}
      </h2>
      {transactionType === "WITHDRAWAL" ? (
        <Load
          visit={visit}
          name="readWithdrawal"
          by={{ withdrawalId: transactionId }}
          fits={(order) => order.withdrawalId === transactionId}
          meanwhile={known}
        >
          {(order) => (order ? <Record row={rowOf(order)} order={order} /> : lost)}
        </Load>
      ) : (
        <Load
          visit={visit}
          name="readTransaction"
          by={{ transactionId }}
          fits={(latest) => latest.transactionId === transactionId}
          meanwhile={known}
        >
          {(latest) => (latest ? <Record row={latest} /> : lost)}
        </Load>
      )}
      <button type="button" className="wallet-action" onClick={() => dialog.current?.close()}>
        {t("transactions.close")}
      </button>
    </dialog>
  );
}

function Table({ list, open }: { list: List; open: (row: Row) => void }) {
  const { t } = useText();
  const body = useRef<HTMLTableSectionElement>(null);
  const { items, fresh } = list;
  useEffect(() => {
    // The customer who asked for more goes on with the first of them.
    const { activeElement } = document;
    if (fresh && (activeElement === document.body || activeElement?.matches(".history-more")))
      body.current?.rows[fresh]?.querySelector("button")?.focus();
  }, [fresh]);
  return (
    <table className="history">
      <thead>
        <tr>
          {columns.map((name) => (
            <th key={name} scope="col">
              {t(name)}
            </th>
          ))}
          <td />
        </tr>
      </thead>
      <tbody ref={body}>
        {items.map((row) => (
          <Line key={row.transactionId} row={row} open={() => open(row)} />
        ))}
      </tbody>
    </table>
  );
}

const applied = "applied";

export function Transactions({ visit, session }: Own) {
  const { locale, t } = useText();
  const { desk, work } = visit;
  // It lasts while the page is only covered, and never leaves the memory.
  const [{ chosen, round }, ask] = useState(() => {
    const before = desk.draft(work.view, applied);
    return { chosen: before ? (JSON.parse(before) as Chosen) : everything, round: 0 };
  });
  const [opened, open] = useState<Row>();
  const { list, more } = useList(visit, session, chosen, round);
  const { items, next, readAt, busy, anew, issue } = list;
  const filtered = Object.values(chosen).some(Boolean);
  const days = (["from", "to"] as const).flatMap((name) =>
    chosen[name] ? [`${t(`transactions.${name}`)} ${chosen[name]}`] : [],
  );
  let said = "";
  if (busy) said = t("form.loading");
  else if (items.length)
    said = t("transactions.shown", { count: `${items.length}`, time: formatTime(readAt, locale) });
  else if (!issue) said = t(filtered ? "transactions.noMatch" : "transactions.empty");
  return (
    <>
      <Filter
        visit={visit}
        apply={(chosen) => {
          desk.type(work.view, applied, JSON.stringify(chosen), true);
          ask({ chosen, round: round + 1 });
        }}
      />
      {filtered && (
        <p className="history-applied">
          {t("transactions.applied", { picked: [...pickedOf(chosen, t), ...days].join(", ") })}
        </p>
      )}
      <Export visit={visit} session={session} chosen={chosen} />
      {anew && <p className="notice">{t("transactions.anew")}</p>}
      <div className="history-news">
        <p role="status">{said}</p>
        <button
          type="button"
          className="wallet-plain"
          onClick={() => ask({ chosen, round: round + 1 })}
        >
          {t("assets.refresh")}
        </button>
      </div>
      {chosen.status === "COMPLETED" && <p>{t("transactions.completedHint")}</p>}
      {items.length > 0 && <Table list={list} open={open} />}
      <Problem visit={{ ...visit, work: { ...work, issue } }} unknown="problem.UNAVAILABLE" />
      {next && (
        <Press
          type="button"
          className="wallet-plain history-more"
          blocked={busy}
          onClick={() => {
            if (!busy) more();
          }}
        >
          {t("recipients.more")}
        </Press>
      )}
      {opened && <Detail visit={visit} row={opened} closed={() => open(undefined)} />}
    </>
  );
}
