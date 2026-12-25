import type { MessageKey } from "@lpmm/contracts/wallet";
import { clockStart, useCountdown } from "@lpmm/ui/Clock";
import {
  type ComponentProps,
  type FormEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import type { Session } from "./api";
import type { Desk, Task, Work } from "./desk";
import { clean, type Field, flaw } from "./fields";
import { formatLeft, formatMoney, formatTime } from "./format";
import type { Issue } from "./issue";
import type { Link } from "./links";
import { useText } from "./text";

/** Everything a page works with. It is new for every page and customer. */
export type Visit = Readonly<{
  desk: Desk;
  work: Work;
  busy: boolean;
  session?: Session | undefined;
  /** The letter that opened this page. */
  letter?: Link | undefined;
  /** Not a place for the papers of a real person. */
  sandbox?: boolean;
}>;
/** The name under which the desk keeps the field that had the focus. */
export const focused = "focused";

/** Goes on in the same field when the page has been away in the background. */
export function useReturn(desk: Desk, view: string, form: RefObject<HTMLFormElement | null>) {
  useLayoutEffect(() => {
    const name = desk.draft(view, focused);
    desk.type(view, focused, "");
    const used = "a:focus, button:focus, input:focus, select:focus, textarea:focus";
    if (!name || document.querySelector(used)) return;
    // The form itself may be gone by now.
    const all = [...(form.current?.elements ?? [])] as HTMLInputElement[];
    all.find((control) => control.name === name)?.focus();
  }, [desk, view, form]);
}

/** The heading of the current step. It takes the focus that went away with the step before. */
export function useHeading(step: string) {
  const heading = useRef<HTMLHeadingElement>(null);
  const before = useRef(step);
  useEffect(() => {
    if (before.current !== step && document.activeElement === document.body)
      heading.current?.focus();
    before.current = step;
  }, [step]);
  return heading;
}

/** Whole seconds until an instant of the server. This device's clock is not asked. */
export function useLeft(desk: Desk, until: number | undefined): number {
  const clock = useMemo(
    () => (until === undefined ? undefined : { ...clockStart(), lifetime: until - desk.now() }),
    [desk, until],
  );
  return useCountdown(clock) ?? 0;
}

function waitOf({ work }: Visit, until?: string): number | undefined {
  const refused = work.issue?.kind === "refused" ? work.issue.until : undefined;
  const given = until && Date.parse(until);
  return given ? Math.max(given, refused ?? 0) : refused;
}

export function Wait({ left }: { left: number }) {
  const { t } = useText();
  return (
    <p className="wallet-wait">
      <span role="timer">{left > 0 && t("form.wait", { time: formatLeft(left) })}</span>
      <span role="status">{left === 0 && t("form.waitOver")}</span>
    </p>
  );
}

const stale: readonly string[] = ["FORBIDDEN", "CONFLICT", "UNAUTHENTICATED"];

function reasonOf(issue: Issue, session: Session | undefined, unknown: MessageKey): MessageKey {
  if (issue.kind === "unsent") return issue.text;
  if (issue.kind !== "refused") return issue.kind === "offline" ? "form.offline" : unknown;
  if (issue.code === "INVALID_CREDENTIALS" && session) return "security.passwordWrong";
  // It may last a day. Then "later" is not an answer, so name the time.
  if (issue.until && issue.code === "ACCOUNT_LOCKED") return "form.locked";
  if (issue.until && issue.code === "RATE_LIMITED") return "form.limited";
  if (issue.until && issue.code === "SECURITY_COOLDOWN") return "account.cooldown";
  if (issue.limit)
    return issue.code === "AMOUNT_BELOW_MINIMUM" ? "form.belowMinimum" : "form.aboveMaximum";
  return `problem.${issue.code}`;
}

/** Seconds. Beyond this a countdown alone is no answer. */
export const long = 120;

/** The first full minute that is not too early. */
export const minuteOf = (instant: number) =>
  new Date(Math.ceil(instant / 60000) * 60000).toISOString();

export function Problem({ visit, unknown }: { visit: Visit; unknown?: MessageKey | undefined }) {
  const { locale, t } = useText();
  const { desk, session } = visit;
  const { issue } = visit.work;
  if (!issue) return null;
  const until = issue.kind === "refused" && issue.until;
  const time = until ? formatTime(minuteOf(until), locale) : "";
  const broken = issue.kind === "refused" && issue.limit;
  const limit = broken ? formatMoney(broken.amount, broken.currency) : "";
  const doubt = issue.kind === "unknown" && !unknown;
  return (
    <div className="wallet-problem">
      <p role="alert">{t(reasonOf(issue, session, unknown ?? "form.unknown"), { time, limit })}</p>
      {issue.kind === "refused" && issue.offline && <p role="alert">{t("form.offline")}</p>}
      {issue.kind === "unsent" && <p role="alert">{t("form.unsent")}</p>}
      {(doubt || (issue.kind === "refused" && stale.includes(issue.code))) && (
        <button type="button" className="wallet-plain" onClick={desk.check}>
          {t(doubt ? "form.check" : "shell.checkSession")}
        </button>
      )}
    </div>
  );
}

// aria-disabled keeps the focus on the button that was pressed.
export function Press({
  blocked,
  children,
  ...rest
}: ComponentProps<"button"> & { blocked: boolean }) {
  return (
    <button {...rest} aria-disabled={blocked}>
      {children}
    </button>
  );
}

type ActProps = Readonly<{
  visit: Visit;
  action: MessageKey;
  run: Task;
  /** The server accepts it again from this instant on. */
  until?: string | undefined;
  plain?: boolean;
}>;

/** One press, one request. */
export function Act({ visit, action, run, until, plain = false }: ActProps) {
  const { t } = useText();
  const { desk, busy } = visit;
  // A plain action is another way out. A wait for the main one does not bind it.
  const wait = plain ? undefined : waitOf(visit, until);
  const left = useLeft(desk, wait);
  const blocked = busy || left > 0;
  return (
    <>
      {wait !== undefined && <Wait left={left} />}
      <Press
        type="button"
        className={plain ? "wallet-plain" : "wallet-action"}
        blocked={blocked}
        onClick={({ detail }) => {
          // The second half of a double click was meant for what stood here before.
          if (detail > 1) return;
          if (!blocked) desk.submit(run);
        }}
      >
        {t(busy && !plain ? "form.sending" : action)}
      </Press>
    </>
  );
}

export const isLimited = ({ issue }: Work) =>
  issue?.kind === "refused" && issue.code === "RATE_LIMITED";

/**
 * A limit may belong to the network and not to the customer. Somebody who has
 * switched need not wait for it. A short wait, the pause after a letter that was
 * sent, and any other refusal offer no such way. Refused again, it takes a rest.
 */
export function Detour({ visit, press }: { visit: Visit; press: () => Promise<void> | void }) {
  const { t } = useText();
  const { desk, work, busy } = visit;
  const [pressed, keep] = useState(false);
  const left = useLeft(desk, isLimited(work) ? waitOf(visit) : undefined);
  const rest = useLeft(desk, work.rest);
  const blocked = busy || rest > 0;
  // It stays while its own request is under way, and the focus with it.
  if (left <= long && !(pressed && busy)) return null;
  return (
    <>
      <p>{rest > 0 ? t("form.wait", { time: formatLeft(rest) }) : t("forgot.networkHint")}</p>
      <Press
        type="button"
        className="wallet-plain"
        blocked={blocked}
        onClick={async () => {
          if (blocked) return;
          keep(true);
          await press();
          keep(false);
        }}
      >
        {t("forgot.networkRetry")}
      </Press>
    </>
  );
}

const isOpen = ({ kind }: Field) => kind === "email";
const isHidden = ({ kind }: Field) => ["secret", "fresh", "repeat"].includes(kind);

function Entry({
  visit,
  field,
  wrong,
  shown,
  changed,
}: {
  visit: Visit;
  field: Field;
  wrong: MessageKey | undefined;
  shown: boolean;
  changed: () => void;
}) {
  const { t } = useText();
  const id = useId();
  const { desk, work } = visit;
  const { name, kind, hint } = field;
  const secret = isHidden(field);
  const described = [hint && `${id}-hint`, wrong && `${id}-wrong`].filter(Boolean).join(" ");
  const shared = {
    id,
    name,
    autoComplete: field.auto,
    "aria-invalid": wrong !== undefined,
    "aria-describedby": described || undefined,
    // A value prop would copy what is typed into the document. This page
    // comes back after a look at another app, and so does what was typed.
    ref: (control: HTMLInputElement | HTMLSelectElement | null) => {
      if (control && !control.value) control.value = desk.draft(work.view, name);
    },
    onInput: (event: { currentTarget: HTMLInputElement | HTMLSelectElement }) => {
      desk.type(work.view, name, event.currentTarget.value, isOpen(field));
      changed();
    },
    // The customer sees what is going to be sent before it is.
    onBlur: ({ currentTarget }: { currentTarget: HTMLInputElement | HTMLSelectElement }) => {
      if (kind !== "text") return;
      currentTarget.value = clean(field, currentTarget.value);
      desk.type(work.view, name, currentTarget.value);
    },
  };
  return (
    <div className="wallet-field">
      <label htmlFor={id}>{t(field.label)}</label>
      {field.kind === "choice" ? (
        <select {...shared}>
          <option value="">{t("form.choose")}</option>
          {field.options.map(([value, text]) => (
            <option key={value} value={value}>
              {t(text)}
            </option>
          ))}
        </select>
      ) : (
        <input
          {...shared}
          type={secret && !shown ? "password" : kind === "email" ? "email" : "text"}
          inputMode={kind === "code" ? "numeric" : field.mode}
          autoCapitalize="none"
          spellCheck={false}
        />
      )}
      {hint && <small id={`${id}-hint`}>{t(hint)}</small>}
      {wrong && (
        <small id={`${id}-wrong`} className="wallet-wrong">
          {t(wrong)}
        </small>
      )}
    </div>
  );
}

type FormProps<N extends string> = Readonly<{
  visit: Visit;
  fields: readonly Field<N>[];
  action: MessageKey;
  send: (values: Readonly<Record<N, string>>, ...step: Parameters<Task>) => ReturnType<Task>;
  onEdit?: (name: N) => void;
  until?: string | undefined;
  /** What to do when the outcome is open. Without it: check the session. */
  unknown?: MessageKey;
  /** Offers a way around a limit of the network. */
  detour?: boolean;
  children?: ReactNode;
}>;

export function Form<N extends string>(props: FormProps<N>) {
  const { visit, action, send, until, unknown, onEdit, detour, children } = props;
  const fields = props.fields.filter((field) => field.when !== false);
  const { t } = useText();
  const { desk, work, busy, session } = visit;
  const form = useRef<HTMLFormElement>(null);
  const [flaws, setFlaws] = useState<Partial<Record<N, MessageKey>>>({});
  const [shown, show] = useState(false);
  const wait = waitOf(visit, until);
  const left = useLeft(desk, wait);
  const blocked = busy || left > 0;
  const input = (name: N) => form.current?.elements.namedItem(name) as HTMLInputElement;

  const asked = useRef(work.otp);
  useReturn(desk, work.view, form);
  useEffect(() => {
    if (work.otp && !asked.current)
      form.current?.querySelector<HTMLInputElement>("[inputmode=numeric]")?.focus();
    asked.current = work.otp;
  }, [work.otp]);

  function submit(event: FormEvent) {
    event.preventDefault();
    if (blocked) return;
    go();
  }
  function go(around = false) {
    const values = {} as Record<N, string>;
    for (const field of props.fields) values[field.name] = "";
    for (const field of fields) {
      // A password manager may have filled the form without any input event.
      desk.type(work.view, field.name, input(field.name).value, isOpen(field));
      values[field.name] = clean(field, input(field.name).value);
    }
    const found: Partial<Record<N, MessageKey>> = {};
    for (const field of fields) {
      const wrong = flaw(field, (name) => values[name as N] ?? "", session?.email);
      if (wrong) found[field.name] = wrong;
    }
    setFlaws(found);
    const first = fields.find((field) => found[field.name]);
    if (first) return input(first.name).focus();
    for (const field of fields)
      if (field.once) {
        // Good for one use, whatever the answer.
        desk.type(work.view, field.name, "");
        input(field.name).value = "";
      }
    return desk.submit((...step) => send(values, ...step), around);
  }

  return (
    <form ref={form} className="wallet-form" onSubmit={submit} noValidate>
      {fields.map((field) => (
        <Entry
          key={field.name}
          visit={visit}
          field={field}
          wrong={flaws[field.name]}
          shown={shown}
          changed={() => {
            if (flaws[field.name]) setFlaws((all) => ({ ...all, [field.name]: undefined }));
            onEdit?.(field.name);
          }}
        />
      ))}
      {fields.some(isHidden) && (
        <button type="button" className="wallet-plain" onClick={() => show(!shown)}>
          {t(shown ? "form.hide" : "form.show")}
        </button>
      )}
      <Problem visit={visit} unknown={unknown} />
      {children}
      {detour && <Detour visit={visit} press={() => go(true)} />}
      {wait !== undefined && <Wait left={left} />}
      <Press type="submit" className="wallet-action" blocked={blocked}>
        {t(busy ? "form.sending" : action)}
      </Press>
    </form>
  );
}
