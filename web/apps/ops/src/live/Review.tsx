import * as wire from "@lpmm/contracts/operations";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useState } from "react";
import { distinct, exact, money, ReadTime } from "./Items";
import type { Desk } from "./navigation";
import { Confirm, Lookup, Remote } from "./Remote";
import { writable } from "./transactions";

type Case = ReturnType<typeof wire.reviewCase>;
type Preview = NonNullable<Case["preview"]>;
const status = {
  ACCEPTED: "场所已受理",
  PARTIAL: "部分成交",
  FILLED: "完整成交",
  CANCELED: "场所已撤余",
  REJECTED: "场所拒绝",
};
const phase = {
  OPEN: "执行中",
  UNVERIFIED: "未确认，保留原占用",
  FILLED: "完整成交",
  CANCELLED: "撤余已确认",
};
export function checkCase(row: Case, id: string) {
  wire.requireShape(row.externalId === id);
  const requested = exact(row.requested, 18),
    confirmed = exact(row.confirmed, 18);
  wire.requireShape(confirmed + exact(row.held, 18) + exact(row.released, 18) === requested);
  verifyTotal(row.fills, confirmed);
  if (row.preview) {
    const snapshot = row.preview;
    const filled = exact(snapshot.filled, 18);
    verifyTotal(snapshot.fills, filled);
    const posted = new Set(row.fills.map((f) => f.fillId));
    for (const f of snapshot.fills)
      wire.requireShape((f.comparison !== "NEW") === posted.has(f.fillId));
    // Check each source independently. Contradictions between a valid source
    // and the posted history must remain visible to the operator.
    switch (snapshot.status) {
      case "ACCEPTED":
      case "REJECTED":
        wire.requireShape(filled === 0n);
        break;
      case "FILLED":
        wire.requireShape(filled === requested);
        break;
      case "CANCELED":
        wire.requireShape(filled < requested);
        break;
      case "PARTIAL":
        wire.requireShape(filled > 0n && filled < requested);
        break;
    }
  }
  if (row.state === "UNVERIFIED" || exact(row.held, 18) > 0n)
    wire.requireShape(row.sendable === null || exact(row.sendable, 18) === 0n);
}
function verifyTotal(fills: readonly { fillId: string; quantity: string }[], total: bigint) {
  distinct(fills.map((fill) => fill.fillId));
  wire.requireShape(fills.reduce((n, fill) => n + exact(fill.quantity, 18), 0n) === total);
}

function summary(preview: Preview, base: string) {
  return [
    ["场所订单号", preview.remoteId],
    ["场所状态", status[preview.status]],
    ["场所累计成交", money(preview.filled, base)],
  ] as const;
}

type Match = "尚无同号入账" | "已入账同号，原始明细一致" | "同号成交不一致";
function compare(fill: Preview["fills"][number], posted: Case["fills"][number] | undefined): Match {
  if (!posted) return "尚无同号入账";
  if (
    fill.comparison === "DIFFERENT" ||
    exact(posted.quantity, 18) !== exact(fill.quantity, 18) ||
    exact(posted.price, 18) !== exact(fill.price, 18) ||
    posted.at !== fill.at
  )
    return "同号成交不一致";
  return "已入账同号，原始明细一致";
}

function Observation({
  item,
  preview,
  base,
  counter,
}: {
  item: Case;
  preview: Preview;
  base: string;
  counter: string;
}) {
  const { at } = useBusinessTime();
  const known = new Map(item.fills.map((f) => [f.fillId, f]));
  const observed = new Set(preview.fills.map((f) => f.fillId));
  const missing = item.fills.filter((f) => !observed.has(f.fillId));
  return (
    <section className="review-observed" aria-label="待核查成交明细">
      <div className="ops-heading">
        <h3>待核查成交明细</h3>
        <span>{preview.fills.length} 笔</span>
      </div>
      <p className="ops-muted">
        本次回报待核实，尚未入账。场所累计成交包含已入账的同号成交，核实时只计算一次。
      </p>
      <Facts
        values={[...summary(preview, base), ["凭据", item.proof], ["回报时点", at(preview.at)]]}
      />
      {missing.length > 0 && (
        <p className="ops-notice" data-warn="true">
          本次回报缺少已入账成交 {missing.map((f) => f.fillId).join("、")}，请逐笔核实。
        </p>
      )}
      {preview.fills.length === 0 && <p className="ops-muted">场所未返回逐笔成交。</p>}
      {preview.fills.map((fill) => {
        const match = compare(fill, known.get(fill.fillId));
        return (
          <div className="live-note" key={fill.fillId}>
            <strong>{fill.fillId}</strong>
            <p className="review-match" data-warn={match === "同号成交不一致"}>
              {match}
            </p>
            <Facts
              values={[
                ["数量", money(fill.quantity, base)],
                ["单价", money(fill.price, counter)],
                ["手续费", money(fill.fee, fill.feeAsset)],
                ["成交时点", at(fill.at)],
              ]}
            />
          </div>
        );
      })}
    </section>
  );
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
  const canCheck = pending || (item.state === "OPEN" && exact(item.held, 18) > 0n);
  return (
    <section className="ops-detail external-review" aria-label="外单核查详情">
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
      <div className="live-columns review-columns">
        {item.preview && (
          <Observation item={item} preview={item.preview} base={base} counter={counter} />
        )}
        <section className="review-posted" aria-label="已确认成交明细">
          <div className="ops-heading">
            <h3>已确认成交明细</h3>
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
      {canCheck && item.preview && writable(desk.access, "EXTERNAL_READ", "EXTERNAL_REVIEW") && (
        <Confirm
          title="凭据核查"
          canSubmit={proof === item.proof}
          facts={[
            ["原外单", item.externalId],
            ["场所原号", item.clientId],
            ...summary(item.preview, base),
            ["版本", item.revision],
            ["仍在途", money(item.held, base)],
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
