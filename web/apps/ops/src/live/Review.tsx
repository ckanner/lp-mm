import * as wire from "@lpmm/contracts/operations";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useState } from "react";
import { distinct, exact, money, ReadTime } from "./Items";
import type { Desk } from "./navigation";
import { Confirm, Lookup, Remote } from "./Remote";
import { writable } from "./transactions";

type Case = ReturnType<typeof wire.reviewCase>;
const phase = {
  OPEN: "执行中",
  UNVERIFIED: "未确认，保留原占用",
  FILLED: "完整成交",
  CANCELLED: "撤余已确认",
};
export function checkCase(row: Case, id: string) {
  wire.requireShape(row.externalId === id);
  distinct(row.fills.map((fill) => fill.fillId));
  const requested = exact(row.requested, 18),
    confirmed = exact(row.confirmed, 18);
  wire.requireShape(confirmed + exact(row.held, 18) + exact(row.released, 18) === requested);
  if (row.state === "UNVERIFIED" || exact(row.held, 18) > 0n)
    wire.requireShape(row.sendable === null || exact(row.sendable, 18) === 0n);
}
export function Review({ desk }: { desk: Desk }) {
  return (
    <Lookup label="外单号" initial={desk.target}>
      {(id) => (
        <Remote
          access={desk.access}
          path={`/external-orders/${id}/review`}
          decode={wire.reviewCase}
          check={(data) => checkCase(data, id)}
        >
          {(data) => <ReviewPanel desk={desk} item={data} />}
        </Remote>
      )}
    </Lookup>
  );
}
function ReviewPanel({ desk, item }: { desk: Desk; item: Case }) {
  const { at } = useBusinessTime();
  const [proof, edit] = useState("");
  const [base, counter] = item.pair.split("/") as [string, string];
  const pending = item.state === "UNVERIFIED";
  return (
    <div className="live-columns">
      <section className="ops-detail" aria-label="外单核查详情">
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
        {pending && item.proof && writable(desk.access, "EXTERNAL_READ", "EXTERNAL_REVIEW") && (
          <Confirm
            title="凭据核查"
            canSubmit={proof === item.proof}
            facts={[
              ["原外单", item.externalId],
              ["版本", item.revision],
              ["仍在途", money(item.held, base)],
              ["原凭据", item.proof],
            ]}
            commit={(reason, operationId) =>
              desk.submit(
                {
                  kind: "review",
                  externalId: item.externalId,
                  input: { expectedVersion: item.revision, proof, reason },
                },
                operationId,
              )
            }
          >
            <p className="ops-muted">
              请核实证据 {item.proof}。仅提交原单的证据引用，不能手工修改成交量或解除占用。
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
      <section className="ops-detail" aria-label="已确认成交明细">
        <div className="ops-heading">
          <h2>已确认成交明细</h2>
          <span>{item.fills.length} 笔</span>
        </div>
        {item.fills.length === 0 && <p className="ops-muted">暂无可核实的逐笔成交。</p>}
        {item.fills.map((fill) => (
          <div key={fill.fillId} className="live-note">
            <strong>{fill.fillId}</strong>
            <Facts
              values={[
                ["数量", money(fill.quantity, base)],
                ["单价", money(fill.price, counter)],
                ["成交时点", at(fill.at)],
                ["凭据", fill.proof || "未知"],
              ]}
            />
          </div>
        ))}
      </section>
    </div>
  );
}
