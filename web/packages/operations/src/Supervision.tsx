import { grouped } from "@lpmm/ui/Amount";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Exposure } from "@lpmm/ui/Exposure";
import type { PanelContext } from "./Console";
import { type QueryGateway, useSnapshot } from "./queries";
import "./queries.css";

export function Supervision({
  gateway,
  visit,
}: {
  gateway: QueryGateway;
  visit: PanelContext["visit"];
}) {
  const { at } = useBusinessTime();
  const { refresh, snapshot, issue, loading, stale } = useSnapshot(gateway.risk);
  return (
    <section className="ops-risk" aria-label="风险监控">
      <div className="ops-heading">
        <h2>标的风险与币种头寸</h2>
        <button className="ops-secondary" type="button" onClick={refresh}>
          刷新风险
        </button>
      </div>
      {loading && <p role="status">正在读取敞口…</p>}
      {issue && (
        <p role="status" className="ops-notice" data-warn="true">
          {issue}
        </p>
      )}
      {snapshot && (
        <>
          <p className="ops-source">
            数据源　{snapshot.source}　·　快照有效至 {at(snapshot.expiresAt)}
          </p>
          <section className="ops-alerts" aria-label="风险告警">
            {snapshot.alerts.length === 0 && <p>当前无告警记录</p>}
            {snapshot.alerts.map((alert) => (
              <div key={alert.id}>
                <div>
                  <h3>
                    {alert.id}　·　{alert.source}
                  </h3>
                  <p>{alert.text}</p>
                  <p>始于 {at(alert.since)}</p>
                </div>
                {/^R-[0-9]+$/.test(alert.reference) ? (
                  <p>请核对风险规则 {alert.reference} 和当前持仓</p>
                ) : (
                  <button
                    type="button"
                    className="ops-secondary"
                    onClick={() => visit("positions", alert.reference)}
                  >
                    穿透 {alert.reference}
                  </button>
                )}
              </div>
            ))}
          </section>
          <Exposure snapshot={snapshot} stale={stale} blocked={snapshot.halted} />
          <section className="ops-differences">
            <h2>余额差异</h2>
            <p className="ops-muted">
              场所与账面采用相同截止时点。只有双方数据齐全才展示差额，差异需凭证核查。
            </p>
            {snapshot.differences.length === 0 && <p>暂无差异记录</p>}
            {snapshot.differences.map((row) => (
              <div key={`${row.source}-${row.asset}`}>
                <b>
                  {row.source} · {row.asset}
                </b>
                <span>{row.reason}</span>
                <strong>
                  {row.difference === null ? "未知" : `${grouped(row.difference)} ${row.asset}`}
                </strong>
              </div>
            ))}
          </section>
        </>
      )}
    </section>
  );
}
