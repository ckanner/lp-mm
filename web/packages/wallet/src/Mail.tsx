import type { MessageKey } from "@lpmm/contracts/wallet";
import { type ReactNode, useEffect, useRef } from "react";
import type { Task } from "./desk";
import { Act, Detour, isLimited, long, minuteOf, Problem, type Visit } from "./Form";
import { formatTime } from "./format";
import { useText } from "./text";

/** The next part of a page. The form before it took the focus along. */
export function Step({ title, children }: { title: string; children: ReactNode }) {
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    if (document.activeElement === document.body) heading.current?.focus();
  }, []);
  return (
    <div className="wallet-steps">
      <h2 ref={heading} tabIndex={-1}>
        {title}
      </h2>
      {children}
    </div>
  );
}

/** Asks for a letter, and for another one once the server allows it. */
export function Mail({
  visit,
  email,
  text,
  first,
  limited,
  request,
}: {
  visit: Visit;
  email: string;
  text: MessageKey;
  first: MessageKey;
  /** What to do instead of waiting long for another one. Also offers the detour. */
  limited?: MessageKey;
  request: () => Promise<Readonly<{ resendAt: string }>>;
}) {
  const { locale, t } = useText();
  const { desk, work, busy } = visit;
  const { sent } = work;
  const next = Date.parse(sent?.resendAt ?? "");
  // Usually a minute. It may be half an hour, and then a countdown alone is no answer.
  const far = next - desk.now() > long * 1000;
  const status = useRef<HTMLParagraphElement>(null);
  useEffect(() => {
    // The way around a limit is gone with the limit. Do not lose the focus with it.
    if (sent?.again && !busy && document.activeElement === document.body) status.current?.focus();
  }, [sent, busy]);
  const run: Task = async (put) => {
    const { resendAt } = await request();
    put({ sent: { email, resendAt, again: sent !== undefined } });
    return "same";
  };
  return (
    <>
      {sent && <p>{t(text, { email })}</p>}
      <p ref={status} role="status" tabIndex={-1}>
        {sent?.again && t("sent.again")}
      </p>
      {far && <p>{t("sent.next", { time: formatTime(minuteOf(next), locale) })}</p>}
      <Problem visit={visit} unknown="sent.unknown" />
      {limited && (far || isLimited(work)) && <p>{t(limited)}</p>}
      {limited && <Detour visit={visit} press={() => desk.submit(run, true)} />}
      <Act visit={visit} action={sent ? "action.resend" : first} until={sent?.resendAt} run={run} />
    </>
  );
}
