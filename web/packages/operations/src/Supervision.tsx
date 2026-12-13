import { grouped } from "@lpmm/ui/Amount";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Exposure } from "@lpmm/ui/Exposure";
import type { PanelContext } from "./Console";
import { type QueryGateway, useSnapshot } from "./queries";
import "./queries.css";

export function Supervision({
  gateway,
  visit,
  autoRefresh = false,
  canTraceExternal = false,
  showDifferences = true,
  openBatch,
}: {
  gateway: QueryGateway;
  visit: PanelContext["visit"];
  autoRefresh?: boolean;
  canTraceExternal?: boolean;
  showDifferences?: boolean;
  openBatch?: (id: string) => void;
}) {
  const { at } = useBusinessTime();
  const { refresh, snapshot, issue, loading, stale } = useSnapshot(gateway.risk, autoRefresh);
  const summary = snapshot?.differenceSummary;
  function traceLink(id: string, label: string) {
    if (!canTraceExternal || !/^H-[1-9]\d{0,18}$/.test(id)) return null;
    return (
      <button type="button" className="ops-secondary" onClick={() => visit("positions", id)}>
        {label} {id}
      </button>
    );
  }
  // Several independent checks can have identical projections. Use the
  // occurrence within the same result, never just the asset and venue.
  const duplicates = new Map<string, number>();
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
            {snapshot.alerts.length === 0 ? (
              <p>{stale ? "上次快照无告警，当前状态待核实。" : "当前无告警记录"}</p>
            ) : (
              stale && (
                <p className="ops-notice" data-warn="true">
                  告警来自上次快照，当前状态待核实。
                </p>
              )
            )}
            {snapshot.alerts.map((alert) => (
              <div key={alert.id}>
                <div>
                  <h3>
                    {alert.id}　·　{alert.source}
                  </h3>
                  <p>{alert.text}</p>
                  <p>
                    {alert.observedOnly ? "本次快照" : "始于"} {at(alert.since)}
                  </p>
                </div>
                {!alert.observedOnly &&
                  (/^R-[0-9]+$/.test(alert.reference) ? (
                    <p>请核对风险规则 {alert.reference} 和当前持仓</p>
                  ) : (
                    (traceLink(alert.reference, "穿透") ?? <p>关联编号 {alert.reference}</p>)
                  ))}
              </div>
            ))}
          </section>
          <Exposure
            snapshot={snapshot}
            stale={stale}
            blocked={snapshot.halted}
            orderLink={(id) => traceLink(id, "查看外单")}
          />
          {showDifferences && (
            <section className="ops-differences">
              <h2>对账差异</h2>
              {summary ? (
                <div>
                  <b>全批 {summary.findingCount} 项差异</b>
                  <span>此处仅显示摘要，请打开原批次核对。</span>
                  {openBatch && (
                    <button
                      type="button"
                      className="ops-secondary"
                      onClick={() => openBatch(summary.batch)}
                    >
                      查看对账批次 {summary.batch}
                    </button>
                  )}
                </div>
              ) : (
                <>
                  <p className="ops-muted">
                    下列差值取自原批次。币对标识核对对象，差值单位以对应核查字段为准。
                  </p>
                  {snapshot.differences.length === 0 && <p>暂无差异记录</p>}
                  {snapshot.differences.map((row) => {
                    const key = JSON.stringify([row.source, row.asset, row.reason, row.difference]);
                    const count = (duplicates.get(key) ?? 0) + 1;
                    duplicates.set(key, count);
                    const value = row.difference === null ? "未知" : grouped(row.difference);
                    return (
                      <div key={`${key}/${count}`}>
                        <b>
                          {row.source} · {row.asset}
                        </b>
                        <span>{row.reason}</span>
                        <strong>
                          {row.difference === null || row.asset.includes("/")
                            ? value
                            : `${value} ${row.asset}`}
                        </strong>
                      </div>
                    );
                  })}
                </>
              )}
            </section>
          )}
        </>
      )}
    </section>
  );
}
