import { type ReactNode, useEffect, useState } from "react";
import type { Input, Output } from "./api";
import { Problem, type Visit } from "./Form";
import { type Issue, issueOf } from "./issue";
import { useText } from "./text";

type Reads =
  | "readEmailChange"
  | "readRecovery"
  | "readKyc"
  | "readKycDraft"
  | "readAssets"
  | "readDepositInstructions"
  | "readBeneficiaries"
  | "readWithdrawal"
  | "readTransaction";
type Found<N extends Reads> = Readonly<{ value?: Output<N>; issue?: Issue }>;

/** Reads one record of the customer, which may not exist, and then shows it. */
export function Load<N extends Reads>({
  visit,
  name,
  by,
  fits,
  meanwhile,
  children,
}: {
  visit: Visit;
  name: N;
  /** Which one, or which page of a list. */
  by?: Input<N> | undefined;
  /** Whether it is the one asked for. Any other counts as none read. */
  fits?: (value: Output<N>) => boolean;
  /** What is known without it. */
  meanwhile?: ReactNode;
  children: (value: Output<N> | undefined, show: (value?: Output<N>) => void) => ReactNode;
}) {
  const { t } = useText();
  const { desk, session } = visit;
  const [found, find] = useState<Found<N>>();
  const [round, again] = useState(0);
  const asked = JSON.stringify(by ?? {});
  // biome-ignore lint/correctness/useExhaustiveDependencies: a new round reads again.
  useEffect(() => {
    let live = true;
    desk.call(name, JSON.parse(asked) as Input<N>, session).then(
      (value) => {
        if (live) find(fits?.(value) === false ? { issue: { kind: "unknown" } } : { value });
      },
      (error) => {
        if (!live) return;
        const issue = issueOf(error);
        const code = issue.kind === "refused" && issue.code;
        // Asked again for the same session it could go on forever.
        if (code === "UNAUTHENTICATED" && desk.doubt(session?.csrf)) return;
        find(code === "NOT_FOUND" ? {} : { issue });
      },
    );
    return () => {
      live = false;
    };
  }, [desk, name, asked, session, round]);

  if (!found)
    return (
      <>
        {meanwhile}
        <p role="status">{t("form.loading")}</p>
      </>
    );
  if (!found.issue) return children(found.value, (value) => find(value ? { value } : {}));
  return (
    <>
      {meanwhile}
      <div className="empty">
        <Problem
          visit={{ ...visit, work: { ...visit.work, issue: found.issue } }}
          unknown="problem.UNAVAILABLE"
        />
        <button
          type="button"
          className="wallet-action"
          onClick={() => {
            find(undefined);
            again(round + 1);
          }}
        >
          {t("shell.retry")}
        </button>
      </div>
    </>
  );
}
