import { grouped, units } from "@lpmm/ui/Amount";
import { Facts } from "@lpmm/ui/Desk";
import { useLayoutEffect, useState } from "react";
import type { PanelContext } from "./Console";
import { validReason } from "./configuration";
import { utc } from "./queries";
import {
  type AllocationResult,
  allowed,
  type Capacity,
  type Obligation,
  type SettlementGateway,
  type Source,
} from "./settlement";
import { Progress, useOperation } from "./useOperation";
import "./settlement.css";

const status = {
  READY: "尚有新增空间",
  MISSING: "评级缺失 · 暂停新增",
  FROZEN: "机构受限 · 暂停新增",
  NEAR: "达到临近线 · 暂停新增",
  LIMIT: "达到硬上限 · 暂停新增",
  GAP: "额度缺口 · 暂停新增",
};
const states = {
  RECEIVABLE: "待收",
  PARTIAL: "部分已收",
  DELIVERY: "待交付",
  DELIVERING: "部分交付",
  CLOSED: "已结清",
  REVIEW: "冲回待核查",
};
const cash = (amount: string, asset = "USD") => `${grouped(amount)} ${asset}`;
export function CapacityView({ data, asset = "USD" }: { data: Capacity; asset?: string }) {
  const { deposit } = data;
  const missing = data.status === "MISSING";
  return (
    <section className="capacity-view" aria-label="机构交易能力">
      <div className="ops-heading">
        <h3>机构交易能力</h3>
        <strong data-stop={data.status !== "READY"}>{status[data.status]}</strong>
      </div>
      <div className="capacity-values">
        <div>
          <span>有效上限 · {asset}</span>
          <strong>{missing ? "未配置" : grouped(data.limit)}</strong>
        </div>
        <div>
          <span>未结占用 · {asset}</span>
          <strong>{grouped(data.used)}</strong>
        </div>
        <div>
          <span>额度缺口 · {asset}</span>
          <strong data-stop={data.status === "GAP"}>
            {missing ? "待核定" : grouped(data.gap)}
          </strong>
        </div>
      </div>
      {deposit && (
        <>
          {deposit.verified !== null && deposit.withdrawal !== null && deposit.offset !== null ? (
            <Facts
              values={[
                ["核实预存折算合计", cash(deposit.verified, asset)],
                ["提款冻结", cash(deposit.withdrawal, asset)],
                ["已抵付", cash(deposit.offset, asset)],
              ]}
            />
          ) : (
            <p className="live-note" role="status">
              折算分项超出可表示范围。合格本金仍按原币逐笔核定，请按凭证复核冻结与抵付。
            </p>
          )}
          <Facts
            values={[
              deposit.count === undefined
                ? ["入账凭证", deposit.proof || "尚未核实"]
                : ["未冲正预存", `${deposit.count} 笔`],
              ["合格本金", cash(deposit.principal, asset)],
              ["评级倍率", deposit.multiple ? `${deposit.multiple} 倍` : "未配置"],
            ]}
          />
        </>
      )}
      <Facts
        values={[
          ["临近线", missing ? "待核定" : cash(data.line, asset)],
          ["距临近线可新增", cash(data.available, asset)],
          ["当日成交累计", cash(data.daily, asset)],
        ]}
      />
      <p className="ops-muted">可新增量仅反映机构额度。实际收付以核实流水为准。</p>
    </section>
  );
}
type Props = {
  party: string;
  context: PanelContext;
  gateway: SettlementGateway;
};
export function SettlementPanel({ party, context, gateway }: Props) {
  const [book, show] = useState(() => gateway.current(party));
  const [notice, report] = useState("");
  const [warning, warn] = useState(false);
  const [selected, choose] = useState<Source>();
  const [amount, enter] = useState("");
  const [reason, write] = useState("");
  const [ready, confirm] = useState(false);
  const { obligation: order } = book;
  function reset() {
    choose(undefined);
    enter("");
    write("");
    confirm(false);
  }
  const operation = useOperation<AllocationResult>(
    (id) => gateway.lookup(id),
    ({ operationId, result }) => {
      reset();
      warn(true);
      if (result.status === "denied") {
        context.revoke();
        report("授权已失效，已停止分配。");
        return;
      }
      if (result.status === "invalid") {
        report("凭证、机构或金额不符，分配未生效。");
        return;
      }
      const next = result.current;
      if (
        next.party !== party ||
        next.obligation?.id !== order?.id ||
        BigInt(next.version) < BigInt(book.version) ||
        BigInt(next.cashVersion) < BigInt(book.cashVersion) ||
        BigInt(next.policyVersion) < BigInt(book.policyVersion)
      ) {
        report("主体、履约单或版本不匹配，保留原记录。请按原操作号核查。");
        return;
      }
      show(next);
      if (result.status === "saved") {
        context.record(result.audit);
        warn(false);
        report(`分配已记录。操作号 ${operationId}`);
      } else report("凭证或履约版本已变化，未分配。请按最新状态复核。");
    },
  );
  const { hold } = context;
  useLayoutEffect(() => {
    hold(operation.locked);
    return () => hold(false);
  }, [hold, operation.locked]);
  return (
    <div className="settlement-panel">
      <CapacityView data={book.capacity} />
      {order && (
        <>
          <section className="obligation" aria-label="履约明细">
            <div className="ops-heading">
              <h3>履约单 {order.id}</h3>
              <span>
                版本 {book.version} · {states[order.state]}
              </span>
            </div>
            <Facts
              values={[
                ["原始占用", `${order.usageId} · ${cash(order.reserve)}`],
                [
                  "应收 / 已收",
                  `${grouped(order.incoming.requested)} / ${cash(order.incoming.settled, order.incoming.asset)}`,
                ],
                ["未收", cash(order.incoming.open, order.incoming.asset)],
                [
                  "应付 / 已交",
                  `${grouped(order.outgoing.requested)} / ${cash(order.outgoing.settled, order.outgoing.asset)}`,
                ],
                ["未交", cash(order.outgoing.open, order.outgoing.asset)],
              ]}
            />
            <p className="ops-notice" data-warn={order.state !== "CLOSED"}>
              {order.state === "CLOSED"
                ? "收付已核销，仅释放本单原占用一次。"
                : order.state === "REVIEW"
                  ? "凭证已冲回，保留已发生的收付，恢复未结占用并冻结新增。"
                  : "双边证据及分配尚未齐全，保留整笔原占用。"}
            </p>
            <button
              type="button"
              className="ops-secondary"
              disabled={operation.locked}
              onClick={() => context.visit("positions", order.id)}
            >
              查看履约单 {order.id}
            </button>
          </section>
          <section className="sources" aria-label="履约收付凭证">
            <h3>收付凭证</h3>
            {order.sources.map((row) => (
              <SourceLine
                key={row.id}
                row={row}
                order={order}
                context={context}
                choosing={!!selected}
                choose={() => {
                  reset();
                  choose(row);
                  report("");
                }}
              />
            ))}
          </section>
          {notice && (
            <p role="status" className="ops-notice" data-warn={warning}>
              {notice}
            </p>
          )}
          <Progress operation={operation} />
          {selected && (
            <div className="ops-edit">
              <h3>
                {selected.direction === "IN" ? "分配来款" : "分配已交付凭证"} · {selected.id}
              </h3>
              {ready ? (
                <Facts
                  values={[
                    ["履约单 / 凭证", `${order.id} / ${selected.journal}`],
                    ["本次分配", cash(amount, selected.asset)],
                    ["分配原因", reason.trim()],
                  ]}
                />
              ) : (
                <>
                  <label>
                    本次分配金额 · {selected.asset}
                    <input
                      type="text"
                      inputMode="decimal"
                      maxLength={40}
                      autoComplete="off"
                      value={amount}
                      onChange={(e) => enter(e.target.value)}
                    />
                  </label>
                  <span className="ops-hint">
                    {amount && !allowed(selected, amount) ? "金额或精度超出范围。" : ""}本次最多{" "}
                    {cash(selected.maximum, selected.asset)}
                  </span>
                  <label>
                    分配原因
                    <textarea
                      maxLength={120}
                      value={reason}
                      onChange={(e) => write(e.target.value)}
                    />
                  </label>
                </>
              )}
              <div className="ops-actions">
                <button
                  className="ops-secondary"
                  type="button"
                  disabled={operation.locked}
                  onClick={reset}
                >
                  取消分配
                </button>
                {ready ? (
                  <button
                    type="button"
                    className="ops-primary"
                    disabled={operation.locked}
                    onClick={() =>
                      operation.submit((operationId) =>
                        gateway.save({
                          operationId,
                          source: selected.id,
                          journal: selected.journal,
                          amount,
                          reason: reason.trim(),
                          obligationId: order.id,
                          expectedVersion: book.version,
                          cashVersion: book.cashVersion,
                          policyVersion: book.policyVersion,
                        }),
                      )
                    }
                  >
                    确认分配
                  </button>
                ) : (
                  <button
                    type="button"
                    className="ops-primary"
                    disabled={!allowed(selected, amount) || !validReason(reason)}
                    onClick={() => confirm(true)}
                  >
                    核对分配
                  </button>
                )}
              </div>
            </div>
          )}
        </>
      )}
      <p className="ops-muted">
        资金版本 {book.cashVersion}　·　{utc(book.asOf)}
      </p>
    </div>
  );
}
function SourceLine({
  row,
  order,
  context,
  choose,
  choosing,
}: {
  row: Source;
  order: Obligation;
  context: PanelContext;
  choose: () => void;
  choosing: boolean;
}) {
  const permitted =
    context.can("SETTLEMENT_ALLOCATE") &&
    order.state !== "REVIEW" &&
    !!units(row.maximum, row.scale);
  return (
    <article className="source-line">
      <div className="ops-heading">
        <strong>
          {row.id} · {row.direction === "IN" ? "收" : "交"} {cash(row.amount, row.asset)}
        </strong>
        <span>{row.correction ? `已冲回 ${row.correction}` : row.journal || "尚未登记"}</span>
      </div>
      <p className="ops-muted">
        证据 {row.proof}　·　
        {row.journal && !row.correction ? `未分配 ${cash(row.remaining, row.asset)}` : "不可分配"}
      </p>
      {order.allocations
        .filter((a) => a.source === row.id)
        .map((a) => (
          <p className="ops-muted" key={a.operationId}>
            分配记录 {cash(a.amount, row.asset)}　·　{a.operationId}
          </p>
        ))}
      <div className="ops-actions">
        <button
          type="button"
          className="ops-secondary"
          disabled={context.locked}
          onClick={() => context.visit("positions", row.id)}
        >
          查看流水 {row.id}
        </button>
        {permitted && (
          <button type="button" className="ops-primary" disabled={choosing} onClick={choose}>
            分配 {row.id}
          </button>
        )}
      </div>
    </article>
  );
}
