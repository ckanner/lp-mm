import { type MessageKey, walletValues } from "@lpmm/contracts/wallet";
import { type FormEvent, useId, useLayoutEffect, useRef, useState } from "react";
import { DateField, dateIn } from "./DateField";
import { Press, Problem, useLeft, type Visit, Wait } from "./Form";
import {
  type Chosen,
  dayOf,
  everything,
  filterOf,
  flawOf,
  nameOf,
  pickedOf,
  save,
  shift,
  startOf,
  zoneOf,
} from "./history";
import { type Issue, issueOf } from "./issue";
import type { Own } from "./Settings";
import { useText } from "./text";

const shown = "exportShown";
const halted = "exportHalted";
/** Days that are offered at first. */
const usual = 90;

/** Why an export was given up. Nothing has been saved then. */
const reasons = {
  away: "transactions.exportStopped",
  checked: "transactions.exportChecked",
  folded: "transactions.exportFolded",
  filtered: "transactions.exportFiltered",
} as const satisfies Record<string, MessageKey>;
type Reason = keyof typeof reasons;

/** One export at a time. Whatever ends it early also says why. */
function useOnce({ desk, work }: Visit) {
  const { view } = work;
  const request = useRef<AbortController>(undefined);
  const [busy, wait] = useState(false);
  const [reason, tell] = useState(() => desk.draft(view, halted) as Reason | "");
  // The name of the last file, for as long as the page still shows what is in it.
  const [saved, name] = useState<string>();
  function stop(why: Reason) {
    name(undefined);
    if (!request.current) return;
    request.current.abort();
    finish();
    // The page may be gone for a moment only, and says it when it is back.
    desk.type(view, halted, why, true);
    tell(why);
  }
  function begin(): AbortSignal {
    request.current = new AbortController();
    desk.type(view, halted, "");
    tell("");
    wait(true);
    return request.current.signal;
  }
  function finish() {
    request.current = undefined;
    wait(false);
  }
  return { busy, reason, saved, name, begin, finish, stop };
}

function Ask({
  visit,
  session,
  chosen,
  once,
}: Own & { chosen: Chosen; once: ReturnType<typeof useOnce> }) {
  const { locale, t } = useText();
  const { desk, work } = visit;
  const zone = zoneOf();
  const [flaw, tell] = useState<ReturnType<typeof flawOf>>();
  const [issue, blame] = useState<Issue>();
  const { busy, saved, name } = once;
  const until = issue?.kind === "refused" ? issue.until : undefined;
  const left = useLeft(desk, until);
  const blocked = busy || left > 0;
  const today = dayOf(desk.now(), zone);
  const days = `${walletValues.transactionExport.days}`;
  const wrong = (name: "from" | "to") => flaw?.[0] === name && t(flaw[1], { days });
  const picked = pickedOf(chosen, t);

  async function send(from: string, to: string) {
    const signal = once.begin();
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
    once.finish();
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
        <p role="status">{saved && t("transactions.exported", { name: saved })}</p>
      </div>
    </form>
  );
}

/** The history as a file, for the type, status and currency that the list shows. */
export function Export(props: Own & { chosen: Chosen }) {
  const { t } = useText();
  const { visit, chosen } = props;
  const { desk, work } = visit;
  const id = useId();
  const [open, show] = useState(() => desk.draft(work.view, shown) !== "");
  const once = useOnce(visit);
  const filter = JSON.stringify(chosen);
  const before = useRef(filter);
  useLayoutEffect(() => {
    // The file would not be what the page says it is.
    if (before.current !== filter) once.stop("filtered");
    before.current = filter;
  });
  // The answer may only reach the customer who asked, on the page that asked. A page in
  // front is covered only while the session is looked at again.
  // biome-ignore lint/correctness/useExhaustiveDependencies: only when the page goes away.
  useLayoutEffect(() => () => once.stop(document.hidden ? "away" : "checked"), []);
  return (
    <>
      <button
        type="button"
        className="wallet-plain"
        aria-expanded={open}
        aria-controls={id}
        onClick={() => {
          desk.type(work.view, shown, open ? "" : "1", true);
          once.stop("folded");
          show(!open);
        }}
      >
        {t("action.export")}
      </button>
      <div id={id}>{open && <Ask {...props} once={once} />}</div>
      {once.reason && <p role="alert">{t(reasons[once.reason])}</p>}
    </>
  );
}
