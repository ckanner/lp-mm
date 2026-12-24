import type { MessageKey } from "@lpmm/contracts/wallet";
import { type ReactNode, useEffect, useRef } from "react";
import type { Work } from "./desk";
import { Act, minuteOf, Problem, type Visit } from "./Form";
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

export const isLimited = ({ issue }: Work) =>
  issue?.kind === "refused" && issue.code === "RATE_LIMITED";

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
  /** What to do instead of waiting long for another one. */
  limited?: MessageKey;
  request: () => Promise<Readonly<{ resendAt: string }>>;
}) {
  const { locale, t } = useText();
  const { desk, work } = visit;
  const { sent } = work;
  const next = Date.parse(sent?.resendAt ?? "");
  // Usually a minute. It may be a day, and then a countdown alone is no answer.
  const far = next - desk.now() > 120000;
  return (
    <>
      {sent && <p>{t(text, { email })}</p>}
      <p role="status">{sent?.again && t("sent.again")}</p>
      {far && <p>{t("sent.next", { time: formatTime(minuteOf(next), locale) })}</p>}
      <Problem visit={visit} unknown="sent.unknown" />
      {limited && (far || isLimited(work)) && <p>{t(limited)}</p>}
      <Act
        visit={visit}
        action={sent ? "action.resend" : first}
        until={sent?.resendAt}
        run={async (put) => {
          const { resendAt } = await request();
          put({ sent: { email, resendAt, again: sent !== undefined } });
          return "same";
        }}
      />
    </>
  );
}
