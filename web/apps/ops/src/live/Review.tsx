import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useEffect, useMemo, useState } from "react";
import { exact, money, ReadTime } from "./Items";
import type { Desk } from "./navigation";
import { Confirm, Lookup } from "./Remote";
import { matchReview, ReviewDetails, summary } from "./ReviewDetails";
import { reviewAmounts } from "./reviewAmounts";
import { type Case, ReviewReadIssue, reviewReader } from "./reviewPages";

import { authorized, writable } from "./transactions";

export { checkCase } from "./reviewPages";

const phase = {
  OPEN: "执行中",
  UNVERIFIED: "未确认，保留原占用",
  FILLED: "完整成交",
  CANCELLED: "撤余已确认",
};
export function Review({ desk }: { desk: Desk }) {
  return (
    <Lookup label="外单号" initial={desk.target}>
      {(id) => <Load desk={desk} id={id} />}
    </Lookup>
  );
}

function Load({ desk, id }: { desk: Desk; id: string }) {
  const [value, show] = useState<Case | string>("正在读取外单…");
  const [failure, fail] = useState("");
  const { access } = desk;
  useEffect(() => {
    if (failure) return;
    const controller = new AbortController();
    const { signal } = controller;
    async function read() {
      try {
        if (!authorized(access, "EXTERNAL_READ")) throw Error("授权已失效");
        const result = await reviewReader(access, signal, show).live(id);
        show(result);
      } catch (error) {
        if (!signal.aborted)
          fail(
            error instanceof ReviewReadIssue
              ? error.message
              : "外单信息不完整，请核对权限、编号和连接。",
          );
      }
    }
    read();
    return () => controller.abort();
  }, [access, id, failure]);
  if (failure)
    return (
      <aside className="ops-notice live-read" data-warn="true" role="alert">
        {failure}
        <button
          className="ops-secondary"
          type="button"
          onClick={() => {
            show("正在重读外单…");
            fail("");
          }}
        >
          重读外单
        </button>
      </aside>
    );
  if (typeof value === "string") return <p role="status">正在核对完整记录。{value}</p>;
  return <ReviewPanel desk={desk} item={value} />;
}
function ReviewPanel({ desk, item }: { desk: Desk; item: Case }) {
  const { at } = useBusinessTime();
  const [proof, edit] = useState("");
  const [base, counter] = item.pair.split("/") as [string, string];
  const report = useMemo(() => matchReview(item), [item]);
  const amounts = useMemo(() => reviewAmounts(report), [report]);
  const pending = item.state === "UNVERIFIED";
  const canCheck = pending || (item.state === "OPEN" && exact(item.held, 18) > 0n);
  return (
    <section
      className="ops-detail external-review"
      aria-label="外单核查详情"
      data-review-conflict={item.preview && amounts.conflict}
    >
      <div className="ops-heading">
        <h2>
          {item.externalId}　·　{item.pair}
        </h2>
        <span>版本 {item.revision}</span>
      </div>
      <ReadTime label="外单核查快照" asOf={item.asOf} />
      <p className="ops-value">
        <span>{item.side === "BUY" ? "已发买入" : "已发卖出"}</span>
        <strong>{money(item.requested, base)}</strong>
      </p>
      <Facts
        values={[
          ["场所原号", item.clientId],
          ["场所 / 账户", `${item.venue} / ${item.account}`],
          ["已确认成交", money(item.confirmed, base)],
          ["仍在途", money(item.held, base)],
          ["已释放", money(item.released, base)],
          ["当前可新增", item.sendable === null ? "未知" : money(item.sendable, base)],
          ["最后事件", item.lastEvent ? at(item.lastEvent) : "未知"],
          ["最近查证", item.checkedAt ? at(item.checkedAt) : "未知"],
        ]}
      />
      <p className="ops-notice" data-warn={pending}>
        {phase[item.state]}。{item.reason}
      </p>
      <ReviewDetails report={report} />
      {canCheck && item.preview && writable(desk.access, "EXTERNAL_READ", "EXTERNAL_REVIEW") && (
        <Confirm
          title="凭据核查"
          canSubmit={proof === item.proof}
          facts={[
            ["原外单", item.externalId],
            ["版本", item.revision],
            ["场所", item.venue],
            ["账户", item.account],
            ["交易对", item.pair],
            [
              "方向",
              item.side === "BUY"
                ? `买入 ${base}，支付 ${counter}`
                : `卖出 ${base}，收取 ${counter}`,
            ],
            ["场所原号", item.clientId],
            ...summary(item.preview, base),
            ["已入账成交", money(item.confirmed, base)],
            ["仍在途", money(item.held, base)],
            ...amounts.facts,
            ["原凭据", item.proof],
          ]}
          commit={(reason, operationId) =>
            desk.submit(
              {
                kind: "review",
                externalId: item.externalId,
                clientId: item.clientId,
                input: { expectedVersion: item.revision, proof, reason },
              },
              operationId,
            )
          }
        >
          <p className="ops-muted">
            请核对凭据 {item.proof} 与逐笔成交。提交后由系统比对原单，出现冲突时转入异常核查。
          </p>
          <label>
            场所凭据编号
            <input
              maxLength={128}
              autoComplete="off"
              value={proof}
              onChange={(event) => edit(event.currentTarget.value)}
            />
          </label>
        </Confirm>
      )}
    </section>
  );
}
