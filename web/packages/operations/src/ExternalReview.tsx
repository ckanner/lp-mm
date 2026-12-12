import { Facts } from "@lpmm/ui/Desk";
import { useLayoutEffect, useState } from "react";
import type { PanelContext } from "./Console";
import { validReason } from "./configuration";
import { utc } from "./queries";
import { type ReviewGateway, type ReviewResult, summary } from "./review";
import { Progress, useOperation } from "./useOperation";
import "./review.css";

const labels = {
  UNVERIFIED: "待核查",
  FILLED: "全部成交",
  CANCELLED: "余量已撤",
  OPEN: "场所处理中",
};
const messages = {
  invalid: "凭据与原单不符或明细不全，未写入。请复核场所原始回报。",
  conflict: "核查期间收到新回报，已取回最新版本。本次操作未写入。",
  duplicate: "同一成交或凭据已核实，本次未重复入账。",
  denied: "核查权限已失效，已停止写入。",
};
type Props = { context: PanelContext; gateway: ReviewGateway };
export function Review({ context, gateway }: Props) {
  const [item, show] = useState(() => gateway.current());
  const [warning, warn] = useState(false);
  const [notice, report] = useState("");
  const [proof, choose] = useState("");
  const [reason, write] = useState("");
  const [ready, confirm] = useState(false);
  const [loading, setLoading] = useState(false);
  const { external: order, asset } = item;
  const choice = gateway.proofs.find((row) => row.proof === proof);
  function reset() {
    confirm(false);
    choose("");
    write("");
  }
  const operation = useOperation<ReviewResult>(
    (id) => gateway.lookup(id),
    ({ operationId, result }) => {
      reset();
      warn(result.status !== "saved");
      if (result.status === "denied") {
        context.revoke();
        report(messages.denied);
        return;
      }
      const next = result.current.external;
      if (next.id !== order.id || BigInt(next.revision) < BigInt(order.revision)) {
        warn(true);
        report("外单或版本不匹配，保留原状态。请按原单重新核查。");
        return;
      }
      show(result.current);
      if (result.status === "saved") {
        context.record(result.audit);
        report(`凭据已记录。操作号 ${operationId}`);
      } else report(messages[result.status]);
    },
  );
  const { hold } = context;
  useLayoutEffect(() => {
    hold(operation.locked);
    return () => hold(false);
  }, [hold, operation.locked]);
  async function inspect() {
    setLoading(true);
    warn(true);
    reset();
    report("");
    try {
      const next = await gateway.inspect(order.id);
      if (!next) report("原单暂未查到，继续保留占用。");
      else if (
        next.external.id !== order.id ||
        BigInt(next.external.revision) < BigInt(order.revision)
      )
        report("原单未更新，保留最后可信证据。");
      else {
        show(next);
        warn(false);
        report("已按原单更新最近查证时间。");
      }
    } catch {
      report("查证中断，请稍后按原单查询。原占用不变。");
    } finally {
      setLoading(false);
    }
  }
  const pending = order.state === "UNVERIFIED";
  const disabled = loading || operation.locked;
  return (
    <>
      <section className="review-order ops-detail" aria-label="外单核查详情">
        <div className="ops-heading">
          <h2>
            {order.id}　{item.pair} · {order.side === "BUY" ? "买入" : "卖出"}
          </h2>
          <span>
            {order.venue}　/　{item.account}　·　版本 {order.revision}
          </span>
        </div>
        <div className="review-numbers">
          <div>
            <span>已发 · {asset}</span>
            <strong>{order.requested}</strong>
          </div>
          <div>
            <span>已确认成交</span>
            <strong>{order.confirmed}</strong>
          </div>
          <div data-held={pending}>
            <span>仍在途</span>
            <strong>{order.held}</strong>
          </div>
          <div>
            <span>当前可新增</span>
            <strong>{item.sendable}</strong>
          </div>
        </div>
        <div className="ops-heading">
          <div>
            <strong>
              {labels[order.state]}　·　已释放 {item.released} {asset}
            </strong>
            <p>最近查证　{utc(item.checkedAt)}</p>
          </div>
          <button type="button" className="ops-secondary" disabled={disabled} onClick={inspect}>
            {loading ? "查证中…" : "查询场所原单"}
          </button>
        </div>
      </section>
      <div className="review-grid">
        <section className="ops-detail" aria-label="外单证据时间线">
          <div className="ops-heading">
            <h3>已核实证据</h3>
            <span>共 {item.evidence.length} 条</span>
          </div>
          <ol className="review-events">
            {item.evidence.toReversed().map((row) => (
              <li key={row.proof}>
                <strong>{summary(row, asset)}</strong>
                <span>
                  {row.proof}　·　{utc(row.at)}
                </span>
              </li>
            ))}
          </ol>
          <p className="ops-muted">最后回报　{utc(order.lastEvent)}</p>
        </section>
        <section className="ops-detail" aria-label="场所凭据复核">
          <h3>场所凭据复核</h3>
          {pending ? (
            <p className="ops-notice" data-warn="true">
              {item.pendingCancel
                ? `撤单确认累计 ${item.pendingCancel} ${asset}，仍缺逐笔明细。`
                : "场所回报中断，未确认部分仍可能成交。"}
              保留占用，只查原单。
            </p>
          ) : (
            <p className="ops-notice">终态已核实，按最新仓位重算。未发出新单。</p>
          )}
          {notice && (
            <p className="ops-notice" data-warn={warning} role="status">
              {notice}
            </p>
          )}
          <Progress operation={operation} />
          {pending && context.can("EXTERNAL_REVIEW") && (
            <div className="ops-edit">
              {ready && choice ? (
                <>
                  <Facts
                    values={[
                      ["核查原单", `${order.id} · 版本 ${order.revision}`],
                      ["已验证凭据", choice.proof],
                      ["核查事实", summary(choice, asset)],
                      ["核查原因", reason.trim()],
                    ]}
                  />
                  <div className="ops-actions">
                    <button
                      type="button"
                      className="ops-secondary"
                      disabled={disabled}
                      onClick={() => confirm(false)}
                    >
                      返回修改
                    </button>
                    <button
                      type="button"
                      className="ops-primary"
                      disabled={disabled}
                      onClick={() => {
                        report("");
                        operation.submit((operationId) =>
                          gateway.save({
                            operationId,
                            externalId: order.id,
                            expectedVersion: order.revision,
                            proof: choice.proof,
                            reason: reason.trim(),
                          }),
                        );
                      }}
                    >
                      确认提交凭据
                    </button>
                  </div>
                </>
              ) : (
                <>
                  <label>
                    已验证凭据编号
                    <input
                      type="text"
                      autoComplete="off"
                      maxLength={64}
                      value={proof}
                      disabled={disabled}
                      onChange={(event) => choose(event.target.value.trim())}
                    />
                  </label>
                  {proof && (
                    <span className="ops-hint">
                      {choice ? summary(choice, asset) : "未找到该外单的已验证凭据。"}
                    </span>
                  )}
                  <label>
                    核查原因
                    <textarea
                      maxLength={120}
                      disabled={disabled}
                      value={reason}
                      onChange={(event) => write(event.target.value)}
                    />
                  </label>
                  <div className="ops-actions">
                    <button
                      type="button"
                      className="ops-primary"
                      disabled={disabled || !choice || !validReason(reason)}
                      onClick={() => confirm(true)}
                    >
                      核对凭据
                    </button>
                  </div>
                </>
              )}
            </div>
          )}
        </section>
      </div>
    </>
  );
}
