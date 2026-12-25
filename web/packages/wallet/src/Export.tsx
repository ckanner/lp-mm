import { walletValues } from "@lpmm/contracts/wallet";
import { type FormEvent, useId, useLayoutEffect, useRef, useState } from "react";
import { DateField, dateIn } from "./DateField";
import { Press, Problem, useLeft, Wait } from "./Form";
import {
  type Chosen,
  dayOf,
  everything,
  filterOf,
  flawOf,
  nameOf,
  save,
  shift,
  startOf,
  zoneOf,
} from "./history";
import { type Issue, issueOf } from "./issue";
import type { Own } from "./Settings";
import { useText } from "./text";

const shown = "exportShown";
const running = "exportRunning";
/** Days that are offered at first. */
const usual = 90;

function Ask({ visit, session, chosen }: Own & { chosen: Chosen }) {
  const { locale, t } = useText();
  const { desk, work } = visit;
  const { view } = work;
  const zone = zoneOf();
  const [flaw, tell] = useState<ReturnType<typeof flawOf>>();
  const [busy, wait] = useState(false);
  const [issue, blame] = useState<Issue>();
  const [saved, name] = useState<string>();
  // Covered or left while the file was on its way. Nothing has been saved then.
  const [stopped, stop] = useState(() => desk.draft(view, running) !== "");
  const request = useRef<AbortController>(undefined);
  const until = issue?.kind === "refused" ? issue.until : undefined;
  const left = useLeft(desk, until);
  const blocked = busy || left > 0;
  // The answer may only reach the customer who asked, on the page that asked.
  useLayoutEffect(() => () => request.current?.abort(), []);
  const today = dayOf(desk.now(), zone);
  const days = `${walletValues.transactionExport.days}`;
  const wrong = (name: "from" | "to") => flaw?.[0] === name && t(flaw[1], { days });
  const picked = [
    chosen.type && t(`transactionType.${chosen.type as "DEPOSIT"}`),
    chosen.status && t(`displayStatus.${chosen.status as "COMPLETED"}`),
    chosen.currency,
  ].filter(Boolean);

  async function send(from: string, to: string) {
    const controller = new AbortController();
    const { signal } = controller;
    request.current = controller;
    desk.type(view, running, "1", true);
    wait(true);
    try {
      const { type, status, currency } = chosen;
      const text = await desk.history(
        {
          ...filterOf({ ...everything, type, status, currency }, zone),
          from: startOf(from, zone),
          to: startOf(shift(to, 1), zone),
          zone,
          locale,
        },
        session,
        signal,
      );
      if (signal.aborted) return;
      save(text, nameOf(from, to));
      name(nameOf(from, to));
    } catch (error) {
      if (signal.aborted) return;
      const next = issueOf(error);
      const lapsed = next.kind === "refused" && next.code === "UNAUTHENTICATED";
      if (lapsed && desk.doubt(session.csrf)) return;
      blame(next);
    }
    desk.type(view, running, "");
    wait(false);
  }
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (blocked) return;
    const { currentTarget } = event;
    const from = dateIn(currentTarget, "exportFrom");
    const to = dateIn(currentTarget, "exportTo");
    const found = flawOf({ from, to }, true);
    tell(found);
    name(undefined);
    blame(undefined);
    stop(false);
    const first = found?.[0] === "from" ? "exportFrom" : "exportTo";
    if (found) (currentTarget.elements.namedItem(first) as HTMLInputElement).focus();
    else send(from, to);
  }
  return (
    <form className="history-form" onSubmit={submit} noValidate>
      <p className="history-wide">
        {t("transactions.exportHint", { days, rows: `${walletValues.transactionExport.rows}` })}
        {picked.length > 0 && ` ${t("transactions.exportPicked", { picked: picked.join(", ") })}`}{" "}
        {t("transactions.exportZone", { zone })}
      </p>
      <DateField
        visit={visit}
        name="exportFrom"
        text="transactions.from"
        initial={chosen.from || shift(today, 1 - usual)}
        wrong={wrong("from")}
      />
      <DateField
        visit={visit}
        name="exportTo"
        text="transactions.to"
        initial={chosen.to || today}
        wrong={wrong("to")}
      />
      <div className="kyc-actions">
        <Press type="submit" className="wallet-action" blocked={blocked}>
          {t(busy ? "transactions.exporting" : "transactions.exportStart")}
        </Press>
      </div>
      <div className="history-wide">
        <Problem
          visit={{ ...visit, work: { ...work, issue } }}
          unknown="transactions.exportFailed"
        />
        {until !== undefined && <Wait left={left} />}
        {stopped && <p role="alert">{t("transactions.exportStopped")}</p>}
        <p role="status">{saved && t("transactions.exported", { name: saved })}</p>
      </div>
    </form>
  );
}

/** The history as a file, for the type, status and currency that the list shows. */
export function Export(props: Own & { chosen: Chosen }) {
  const { t } = useText();
  const { desk, work } = props.visit;
  const id = useId();
  const [open, show] = useState(() => desk.draft(work.view, shown) !== "");
  return (
    <>
      <button
        type="button"
        className="wallet-plain"
        aria-expanded={open}
        aria-controls={id}
        onClick={() => {
          desk.type(work.view, shown, open ? "" : "1", true);
          show(!open);
        }}
      >
        {t("action.export")}
      </button>
      <div id={id}>{open && <Ask {...props} />}</div>
    </>
  );
}
