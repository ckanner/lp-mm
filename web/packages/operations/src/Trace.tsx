import { grouped } from "@lpmm/ui/Amount";
import { businessTime, useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { type ReactNode, useCallback, useId, useMemo, useRef, useState } from "react";
import type { PanelContext } from "./Console";
import {
  contains,
  hasTraceDetail,
  type Leg,
  type QueryGateway,
  type TraceReport,
  useSnapshot,
  validTraceReference,
} from "./queries";
import "./queries.css";

const labels = { SPOT: "现货", FX: "外汇", ANCHOR: "锚定折算" };
const status = {
  OPEN: "执行中",
  UNVERIFIED: "回报待核实",
  FILLED: "完整成交",
  CANCELLED: "已终止（拒绝或撤余）",
};
const result = { MATCHED: "相符", DIFFERENCE: "有差异", UNVERIFIED: "待核查" };
type Props = {
  gateway: QueryGateway;
  initial: string;
  externalOnly?: boolean | "FX";
  visit: PanelContext["visit"];
  links?: (report: TraceReport) => ReactNode;
};
export function Trace({ gateway, initial, visit, externalOnly = false, ...options }: Props) {
  const help = useId();
  const [byOrder, setByOrder] = useState(externalOnly);
  const [reference, setReference] = useState(initial);
  const [field, setField] = useState(initial);
  const invalid = !validTraceReference(field);
  return (
    <section className="ops-trace" aria-label="订单穿透">
      <form
        onSubmit={(event) => {
          event.preventDefault();
          if (!invalid) {
            setByOrder(false);
            setReference(field);
          }
        }}
      >
        <label>
          订单、交易腿、外单、成交或凭证编号
          <input
            type="search"
            aria-invalid={!!field && invalid}
            aria-describedby={help}
            value={field}
            onChange={(event) => {
              setByOrder(false);
              setField(event.target.value);
              setReference("");
            }}
          />
        </label>
        <button className="ops-primary" type="submit" disabled={invalid}>
          查询链路
        </button>
        <p id={help} className={field && invalid ? "ops-hint" : "ops-muted"}>
          {byOrder && "当前仅按外单号核对。点击“查询链路”可按所有编号类型查找，包括同名成交。"}
          也可按分录编号查询。最多 128 个字符，首位须为英文字母或数字，其余还可用 _ . / :
          -，不含空格。
        </p>
      </form>
      {reference && !invalid ? (
        <Projection
          key={JSON.stringify([reference, byOrder])}
          reference={reference}
          externalOnly={byOrder}
          gateway={gateway}
          visit={visit}
          {...options}
        />
      ) : (
        <p className="ops-muted">请输入授权范围内的完整编号。</p>
      )}
    </section>
  );
}
function Projection({
  gateway,
  reference,
  externalOnly,
  visit,
  links,
}: Omit<Props, "initial"> & { reference: string }) {
  const read = useCallback(
    async (signal: AbortSignal) => {
      const report = await gateway.trace(reference, signal);
      // An external link names an order, never a same-key fill. The board
      // also pins its original order kind until an explicit manual search.
      if (externalOnly)
        return report?.legs.some(
          (leg) =>
            (externalOnly !== "FX" || leg.type === "FX") &&
            leg.external.some((order) => order.id === reference),
        )
          ? report
          : undefined;
      return report && contains(report, reference) ? report : undefined;
    },
    [gateway, reference, externalOnly],
  );
  const { refresh, snapshot, loading, issue, stale } = useSnapshot(read);
  return (
    <>
      <div className="ops-heading">
        <h2>关联编号　{reference}</h2>
        <button type="button" className="ops-secondary" onClick={refresh}>
          刷新链路
        </button>
      </div>
      {loading && <p role="status">正在查询原始流水…</p>}
      {issue && (
        <p className="ops-notice" data-warn="true" role="status">
          {issue}
        </p>
      )}
      {issue && !snapshot && (
        <button type="button" className="ops-secondary" onClick={() => visit("risk")}>
          返回敞口
        </button>
      )}
      {snapshot && (
        <>
          {stale && (
            <p role="alert" className="ops-notice" data-warn="true">
              仅供历史核对，操作前请刷新。
            </p>
          )}
          <Order
            report={snapshot}
            visit={visit}
            reference={reference}
            externalOnly={!!externalOnly}
          />
          {externalOnly !== "FX" && links?.(snapshot)}
        </>
      )}
    </>
  );
}
function Order({
  report,
  visit,
  reference,
  externalOnly,
}: {
  externalOnly: boolean;
  report: TraceReport;
  visit: PanelContext["visit"];
  reference: string;
}) {
  const { at } = useBusinessTime();
  const [base, counter] = report.pair.split("/");
  const journey = useRef<HTMLDivElement>(null);
  const match = useMemo(
    () => externalOnly || hasTraceDetail(report, reference),
    [externalOnly, report, reference],
  );
  const identify = (id: string, external = false) => {
    if (external !== externalOnly) return id;
    return id === reference ? <mark className="ops-match">{id}</mark> : id;
  };
  return (
    <>
      <p className="ops-source">
        最后可信时点　{at(report.asOf)}　·　修订 {report.revision}
      </p>
      {report.legs.some((leg) => leg.external.length > 0) && (
        <p className="ops-notice">
          外单按交易腿对应的持仓版本关联。多笔客户订单可能合并对冲，外单金额和分录按整笔对冲显示。未决部分继续保留占用。
        </p>
      )}
      {match && (
        <button
          type="button"
          className="ops-secondary"
          onClick={() =>
            journey.current?.querySelector(".ops-match")?.scrollIntoView({ block: "center" })
          }
        >
          定位首个匹配项
        </button>
      )}
      <div className="ops-journey" ref={journey}>
        <div className="ops-detail">
          <div className="ops-heading">
            <h2>客户订单　{report.orderId}</h2>
            <span>{report.party}</span>
          </div>
          <p className="ops-value">
            <span>
              {report.pair}　·　{report.side === "BUY" ? "买入" : "卖出"}
            </span>
            <strong>
              {grouped(report.amount)} {counter}
            </strong>
          </p>
          <Facts
            values={[
              ["报价编号", report.quoteId],
              ["数量", `${grouped(report.quantity)} ${base}`],
              ["单价", `${grouped(report.price)} ${counter}`],
              ["成交时间", at(report.filledAt)],
              ["履约单", report.obligationId],
            ]}
          />
          {report.legs.map((leg) => (
            <LegView key={leg.id} leg={leg} identify={identify} />
          ))}
          <button type="button" className="ops-secondary" onClick={() => visit("risk")}>
            返回敞口
          </button>
        </div>
        <div className="ops-detail">
          <h2>分录与凭证</h2>
          {report.entries.length === 0 && <p>尚无可见的入账分录</p>}
          {report.entries.map((entry) => (
            <details key={entry.id} className="ops-journal">
              <summary>
                <span>
                  {identify(entry.id)}　·　{entry.source}
                </span>
                <strong>
                  {grouped(entry.amount)} {entry.asset}
                </strong>
              </summary>
              <Facts
                values={[
                  ["借方", entry.debit],
                  ["贷方", entry.credit],
                  ["同币借贷各", `${grouped(entry.amount)} ${entry.asset}`],
                ]}
              />
            </details>
          ))}
          <h3>关联凭证索引</h3>
          {report.evidence.length === 0 && <p>尚无可见的关联凭证</p>}
          {report.evidence.map((item) => (
            <p className="ops-evidence" key={item.id}>
              <span>
                {identify(item.id)}　·　{item.source}
              </span>
              <b>
                {grouped(item.amount)} {item.asset}
              </b>
            </p>
          ))}
          <Comparison batch={report.batch} />
        </div>
      </div>
    </>
  );
}
function LegView({
  leg,
  identify,
}: {
  leg: Leg;
  identify: (id: string, external?: boolean) => ReactNode;
}) {
  const { at } = useBusinessTime();
  const [base, counter] = leg.pair.split("/");
  return (
    <section className="ops-leg" aria-label={`交易腿 ${leg.id}`}>
      <div className="ops-heading">
        <h3>
          {labels[leg.type]}　·　{leg.pair}
        </h3>
        <span>{leg.id}</span>
      </div>
      <p>
        {grouped(leg.quantity)} {base}　×　{grouped(leg.price)} {counter}
      </p>
      {leg.type === "ANCHOR" ? (
        <p className="ops-muted">仅用于估值，没有实际换汇委托。</p>
      ) : leg.external.length === 0 ? (
        <p>尚无可见的关联外单</p>
      ) : (
        leg.external.map((order) => (
          <div key={order.id} className="ops-external">
            <div className="ops-heading">
              <strong>
                净仓外单　{identify(order.id, true)}　·　{order.venue}
              </strong>
              <b>{status[order.state]}</b>
            </div>
            <Facts
              values={[
                [
                  order.side === "BUY" ? "委托买入" : "委托卖出",
                  `${grouped(order.requested)} ${base}`,
                ],
                ["已确认", `${grouped(order.confirmed)} ${base}`],
                [leg.type === "FX" ? "未决占用" : "仍占用", `${grouped(order.held)} ${base}`],
                ["最后事件", at(order.lastEvent)],
              ]}
            />
            {order.fills.map((fill) => (
              <p key={fill.fillId} className="ops-fill">
                <strong>{identify(fill.fillId)}</strong>　{grouped(fill.quantity)} {base}　×　
                {grouped(fill.price)} {counter}
                <br />
                {at(fill.at)}
                {leg.type === "FX" && fill.proof && /^FIX-[0-9]+$/.test(fill.proof) && (
                  <span className="ops-muted">
                    <br />
                    本机回报索引 {fill.proof}，不能代替经纪商原始凭证。
                  </span>
                )}
              </p>
            ))}
          </div>
        ))
      )}
    </section>
  );
}
function Comparison({ batch }: { batch: TraceReport["batch"] }) {
  if (!batch) return <p className="ops-muted">尚无可见的关联对账批次。</p>;
  return (
    <section className="ops-comparison">
      <div className="ops-heading">
        <h3>对账批次　{batch.id}</h3>
        <span>{batch.entity}</span>
      </div>
      <p className="ops-muted">
        截止 {businessTime(batch.zone).at(batch.asOf)}　·　来源游标 {batch.cursor}
      </p>
      {batch.checks.map((item) => (
        <details key={item.code} data-verified={item.state === "MATCHED"}>
          <summary>
            <span>
              {item.code}　·　{item.label}
            </span>
            <b>{result[item.state]}</b>
          </summary>
          <p>{item.reason}</p>
        </details>
      ))}
    </section>
  );
}
