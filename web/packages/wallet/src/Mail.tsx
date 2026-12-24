import type { MessageKey } from "@lpmm/contracts/wallet";
import { type ReactNode, useEffect, useRef } from "react";
import { Act, Problem, type Visit } from "./Form";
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
  request,
}: {
  visit: Visit;
  email: string;
  text: MessageKey;
  first: MessageKey;
  request: () => Promise<Readonly<{ resendAt: string }>>;
}) {
  const { t } = useText();
  const { sent } = visit.work;
  return (
    <>
      {sent && <p>{t(text, { email })}</p>}
      <p role="status">{sent?.again && t("sent.again")}</p>
      <Problem visit={visit} unknown="sent.unknown" />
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
