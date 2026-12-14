import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useContext, useEffect, useState } from "react";
import type { Desk } from "./navigation";
import { maySet, type Rule } from "./policy";
import { Confirm, PendingWrite } from "./Remote";
import { type ReviewFact, selectionFacts } from "./selectionFacts";

type Props = { desk: Desk; row: Rule; facts: ReviewFact[]; permitted: boolean };

export function PairSetup({ desk, row, facts, permitted }: Props) {
  const [value, pick] = useState("");
  const clock = useBusinessTime();
  const choice = row.detail?.options.find((option) => option.value === value);
  const until = choice && "setup" in choice ? choice.setup.until : "";
  const pending = useContext(PendingWrite);
  const [expired, invalidate] = useState(false);
  // Close an open confirmation on expiry. The click handler and the command
  // builder check again because a background tab can delay timer callbacks.
  useEffect(() => {
    if (!until) return;
    let timer: number;
    function check() {
      const remaining = Date.parse(until) - Date.now();
      if (remaining <= 0) invalidate(true);
      else timer = window.setTimeout(check, Math.min(remaining, 60000));
    }
    check();
    return () => window.clearTimeout(timer);
  }, [until]);
  const scope: ReviewFact[] = [["法人", desk.access.profile.organization], ...facts];
  const details = selectionFacts("组合", choice, clock, row.pair);
  const overview = <Facts values={scope} />;
  const review = (
    <>
      <label>
        获批组合
        <select value={value} onChange={(event) => pick(event.currentTarget.value)}>
          <option value="" disabled>
            选择要核对的组合
          </option>
          {row.options.map((item) => (
            <option key={item} value={item}>
              {item}
            </option>
          ))}
        </select>
      </label>
      {choice && <Facts values={details} />}
    </>
  );
  return (
    <section className="ops-detail policy-detail policy-setup" aria-label="法币币对首配核对">
      <p className="ops-notice" data-warn="true">
        {row.description}
      </p>
      {expired ? (
        <p role="alert">组合已失效，请重新读取并核对批准时效和权限。</p>
      ) : permitted && !pending ? (
        <Confirm
          overview={overview}
          title="币对首配"
          canSubmit={maySet(desk.access, row, value)}
          evidenceScope={value}
          facts={[...scope, ["获批组合", value], ...details]}
          commit={(reason, operationId) => {
            if (!maySet(desk.access, row, value)) {
              invalidate(true);
              return;
            }
            desk.submit({ kind: "rule", row, input: { value, reason } }, operationId);
          }}
        >
          {review}
          <p className="ops-muted">
            请核对全部主体和路线。仅建立首版配置，法币仍关闭。开通须另行授权并核实 PAIR-07。
          </p>
        </Confirm>
      ) : (
        <>
          {overview}
          <p className="ops-muted">当前首配仅可查阅，请核实账户、额度、负责人权限及待处理申请。</p>
          {review}
        </>
      )}
    </section>
  );
}
