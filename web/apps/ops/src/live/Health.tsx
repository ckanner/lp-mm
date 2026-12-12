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
};
const status = {
  ONLINE: "在线",
  OFFLINE: "离线",
  UNKNOWN: "未知",
  TIMEOUT: "超时",
  DISCONNECTED: "已断开",
};
const labels = {
  code: "状态码",
  latencyMs: "延迟（毫秒）",
  lagMs: "落后（毫秒）",
  ageMs: "采样间隔（毫秒）",
  attempts: "尝试次数",
};

export function checkHealth(
  snapshot: Snapshot,
  access: Access,
  previous?: Pick<Snapshot, "asOf" | "revision">,
) {
  requireShape(snapshot.entity === access.profile.organization && snapshot.items.length > 0);
  if (previous)
    requireShape(
      snapshot.asOf >= previous.asOf && BigInt(snapshot.revision) >= BigInt(previous.revision),
    );
  distinct(snapshot.items.map((item) => item.id));
  for (const item of snapshot.items) {
    requireShape(
      item.lastHealthyAt <= snapshot.asOf && (item.state !== "ONLINE" || !!item.lastHealthyAt),
    );
    requireShape(!item.diagnostics.length || authorized(access, "HEALTH_DETAIL"));
    distinct(item.diagnostics.map((entry) => entry.label));
    for (const diagnostic of item.diagnostics) {
      requireShape(
        diagnostic.label === "code"
          ? /^[A-Z][A-Z0-9_]{0,31}$/.test(diagnostic.value)
          : /^\d{1,18}$/.test(diagnostic.value),
      );
    }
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
