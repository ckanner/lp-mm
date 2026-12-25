import { health, read, requireShape } from "@lpmm/contracts/operations";
import type { Access } from "@lpmm/session/identity";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { useEffect, useRef, useState } from "react";
import { distinct } from "./Items";
import { authorized } from "./transactions";
import "./health.css";

type Snapshot = ReturnType<typeof health>;
const titles = {
  PROCESS: "进程",
  DATABASE: "数据存储",
  CEX_MARKET: "行情连接",
  CEX_TRADE: "交易接口",
  FIX: "经纪商",
  RECONCILIATION: "定时任务",
  SWEEP: "定时任务",
  ALERT: "通知",
  KYC: "外部渠道",
};
const status = {
  ONLINE: "在线",
  OFFLINE: "离线",
  UNKNOWN: "未知",
  TIMEOUT: "超时",
  DISCONNECTED: "已断开",
};
const labels = {
  code: "采样状态码",
  latencyMs: "延迟（毫秒）",
  lagMs: "超过有效期（毫秒）",
  ageMs: "距采样时间（毫秒）",
  attempts: "尝试次数",
};

type Card = Snapshot["items"][number];
// Keep the full roster even when a channel has no data. Missing cards would
// otherwise make a partial response appear to be an all-green inspection.
const sensors = new Map<string, Card["kind"]>([
  ["system", "PROCESS"],
  ["database", "DATABASE"],
  ["binance-market", "CEX_MARKET"],
  ["binance-trade", "CEX_TRADE"],
  ["bitstamp-market", "CEX_MARKET"],
  ["bitstamp-trade", "CEX_TRADE"],
  ["kraken-market", "CEX_MARKET"],
  ["kraken-trade", "CEX_TRADE"],
  ["broker", "FIX"],
  ["reconciliation", "RECONCILIATION"],
  ["sweep", "SWEEP"],
  ["alert", "ALERT"],
  ["kyc-vendor", "KYC"],
]);

function checkDetails(item: Card, asOf: string, self: boolean) {
  distinct(item.diagnostics.map((entry) => entry.label));
  const values = new Map(item.diagnostics.map(({ label, value }) => [label, value]));
  const code = values.get("code");
  requireShape(code !== undefined && Object.hasOwn(status, code));
  for (const [label, value] of values) if (label !== "code") requireShape(/^\d{1,18}$/.test(value));
  const age = values.get("ageMs");
  const lag = values.get("lagMs");
  if (lag === undefined) requireShape(item.state === code);
  else requireShape(item.state === "TIMEOUT" && age !== undefined && BigInt(lag) <= BigInt(age));
  if (code !== "ONLINE" || self) return;
  requireShape(age !== undefined && !!item.lastHealthyAt);
  // Both UTC instants and the elapsed duration are independently truncated
  // to milliseconds. Their difference can exceed the duration by one.
  const delta = BigInt(Date.parse(asOf) - Date.parse(item.lastHealthyAt)) - BigInt(age);
  requireShape(delta === 0n || delta === 1n);
}

export function checkHealth(
  snapshot: Snapshot,
  access: Access,
  previous?: Pick<Snapshot, "asOf" | "revision">,
) {
  requireShape(authorized(access, "HEALTH_READ"));
  requireShape(
    snapshot.entity === access.profile.organization && snapshot.items.length === sensors.size,
  );
  if (previous)
    requireShape(
      snapshot.asOf >= previous.asOf && BigInt(snapshot.revision) > BigInt(previous.revision),
    );
  distinct(snapshot.items.map((item) => item.id));
  const detail = authorized(access, "HEALTH_DETAIL");
  for (const item of snapshot.items) {
    requireShape(sensors.get(item.id) === item.kind);
    const self = item.kind === "DATABASE" || item.kind === "PROCESS";
    requireShape(
      item.lastHealthyAt <= snapshot.asOf && (item.state !== "ONLINE" || !!item.lastHealthyAt),
    );
    if (self) requireShape(item.lastHealthyAt === snapshot.asOf);
    if (detail) checkDetails(item, snapshot.asOf, self);
    else requireShape(item.diagnostics.length === 0);
  }
}

export function Health({ access }: { access: Access }) {
  const clock = useBusinessTime();
  const [report, show] = useState<"loading" | "failed" | Snapshot>("loading");
  // Keep only the accepted time/version to reject regression. A failed check
  // must not leave any prior "online" card visible.
  const last = useRef<Pick<Snapshot, "asOf" | "revision"> | undefined>(undefined);
  useEffect(() => {
    if (report !== "loading") return;
    const controller = new AbortController(),
      { signal } = controller;
    async function load() {
      try {
        const response = await access.request("/health", { signal });
        if (signal.aborted) return;
        requireShape(response.status === 200);
        const verified = read(health, response.body);
        checkHealth(verified, access, last.current);
        last.current = { asOf: verified.asOf, revision: verified.revision };
        show(verified);
      } catch {
        if (!signal.aborted) show("failed");
      }
    }
    load();
    return () => controller.abort();
  }, [access, report]);
  const pending = report === "loading";
  const sweep =
    typeof report === "object" &&
    report.items.find((item) => item.kind === "SWEEP" && item.state === "UNKNOWN");
  return (
    <>
      <div className="ops-heading health-head">
        {report === "failed" ? (
          <p role="alert">检测结果无法核实。请检查连接和权限后重试。</p>
        ) : report === "loading" ? (
          <p role="status">正在检测授权范围内的服务…</p>
        ) : (
          <p role="status">
            检测时间 <time dateTime={report.asOf}>{clock.at(report.asOf)}</time>
            <span>
              本次 {report.items.length} 项　在线{" "}
              {report.items.filter((row) => row.state === "ONLINE").length} 项
            </span>
          </p>
        )}
        <button
          type="button"
          className="ops-primary"
          disabled={pending}
          onClick={() => show("loading")}
        >
          重新检测
        </button>
      </div>
      {sweep && (
        <div className="health-review" role="note">
          <strong>兜底扫描状态需核实</strong>
          <span>{sweep.summary}</span>
        </div>
      )}
      {typeof report === "object" && (
        <section aria-label="系统健康检查" className="health-cards">
          {report.items.map((row) => (
            <article
              key={row.id}
              className="health-card"
              data-state={row.state}
              aria-label={row.name}
            >
              <div className="ops-heading">
                <span>{titles[row.kind]}</span>
                <strong>{status[row.state]}</strong>
              </div>
              <h2>{row.name}</h2>
              <p>{row.summary}</p>
              <dl>
                <dt>最近正常</dt>
                <dd>
                  {row.lastHealthyAt ? (
                    <time dateTime={row.lastHealthyAt}>{clock.at(row.lastHealthyAt)}</time>
                  ) : (
                    "暂无正常记录"
                  )}
                </dd>
                <dt>离线影响</dt>
                <dd>{row.impact}</dd>
              </dl>
              {row.diagnostics.length > 0 && (
                <details>
                  <summary>查看诊断明细</summary>
                  {row.diagnostics.some((entry) => entry.label === "lagMs") && (
                    <p>上次采样已过期，当前检测结果为超时。</p>
                  )}
                  <dl>
                    {row.diagnostics.map((entry) => (
                      <div key={entry.label}>
                        <dt>{labels[entry.label]}</dt>
                        <dd>{entry.value}</dd>
                      </div>
                    ))}
                  </dl>
                </details>
              )}
            </article>
          ))}
        </section>
      )}
    </>
  );
}
