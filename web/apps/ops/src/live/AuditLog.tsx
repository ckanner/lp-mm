import { auditLog } from "@lpmm/contracts/operations";
import { historyKind } from "@lpmm/contracts/policyboard";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useState } from "react";
import { auditMark, auditQuery, checkAudit, type Filters, type Scope } from "./auditQueries";
import { History, historyNames } from "./History";
import type { Desk } from "./navigation";
import { Queue } from "./Remote";
import { TradeEntry, TradeHelp } from "./TradeAudit";
import { authorized } from "./transactions";

const states = {
  SUCCESS: "成功",
  DENIED: "已拒绝",
  FAILED: "失败",
  EXECUTION_MISMATCH: "成交不符，已隔离",
  VERIFY: "等待核实",
};
const defaults: Filters = { actor: "", action: "", resourceId: "", from: "", until: "" };
const labels: Record<Exclude<keyof Filters, "party">, string> = {
  actor: "经办人",
  action: "操作类型",
  resourceId: "资源编号",
  from: "起始时间（包含）",
  until: "结束时间（不含）",
};
const tradeLabels = {
  ...labels,
  actor: "操作者",
  action: "交易事件码",
  resourceId: "报价号或拒绝关联号",
  party: "目标机构",
};
function records(data: ReturnType<typeof auditLog>) {
  // Attempt logs can share the same second and the same application number.
  // Scope keys to this immutable server page, with a counter for exact ties.
  const seen = new Map<string, number>();
  return data.items.map((row) => {
    const key = [row.at, row.operationId, row.actor, row.kind].join("/");
    const n = seen.get(key) ?? 0;
    seen.set(key, n + 1);
    return { key: `${key}/${n}`, row };
  });
}
export function AuditLog({ desk, scope }: { desk: Desk; scope: Exclude<Scope, "trading"> }) {
  const [trading, select] = useState(false);
  if (
    !authorized(desk.access, "AUDIT_READ") ||
    !["operator", "ops-reader"].includes(desk.access.profile.role)
  )
    return <p role="alert">审计查询授权已失效，请核实访问范围。</p>;
  const canInspect = scope === "operations" && authorized(desk.access, "RISK_READ");
  const selected = canInspect && trading ? "trading" : scope;
  return (
    <>
      {canInspect && (
        <nav className="ops-tabs" aria-label="操作记录类别">
          <button type="button" aria-pressed={!trading} onClick={() => select(false)}>
            后台操作
          </button>
          <button type="button" aria-pressed={trading} onClick={() => select(true)}>
            改价与拒绝记录
          </button>
        </nav>
      )}
      <AuditView key={selected} desk={desk} scope={selected} />
    </>
  );
}

function AuditView({ desk, scope }: { desk: Desk; scope: Scope }) {
  const clock = useBusinessTime();
  const fields = scope === "trading" ? tradeLabels : labels;
  const [form, edit] = useState<Filters>({
    ...defaults,
    ...(scope !== "trading" && desk.target
      ? { action: scope === "operations" ? "STAFF_ADMIN" : "", resourceId: desk.target }
      : {}),
  });
  const [active, apply] = useState({ query: form, version: 1 });
  const query = auditQuery(scope, form, clock);
  const { organization, principal, role, authorizationVersion, grants } = desk.access.profile;
  function submit(filter: Filters) {
    apply({ query: filter, version: active.version + 1 });
  }
  return (
    <>
      <form
        className="ops-audit-query"
        onSubmit={(event) => {
          event.preventDefault();
          if (query) submit(form);
        }}
      >
        {(Object.entries(fields) as [keyof Filters, string][]).map(([field, label]) => (
          <label key={field}>
            {label}
            <input
              type={field === "from" || field === "until" ? "datetime-local" : "text"}
              value={form[field] ?? ""}
              list={scope === "trading" && field === "action" ? "trade-audit-actions" : undefined}
              autoComplete="off"
              onChange={(event) => edit({ ...form, [field]: event.currentTarget.value })}
            />
          </label>
        ))}
        <div className="ops-actions">
          <button type="submit" className="ops-primary" disabled={!query}>
            查询记录
          </button>
          <button
            type="button"
            className="ops-secondary"
            onClick={() => {
              edit(defaults);
              submit(defaults);
            }}
          >
            清空筛选
          </button>
        </div>
        <p className="ops-muted">时间范围按 {clock.zone} 解释，操作类型和编号需完整匹配。</p>
        {scope === "trading" && <TradeHelp />}
      </form>
      {!query ? (
        <p role="alert" className="ops-hint">
          请核对筛选编号、时间顺序和时区。夏令时跳过或重复的分钟不可用。
        </p>
      ) : active.query !== form ? (
        <p role="status">筛选已更改，请查询记录。</p>
      ) : (
        <Queue<ReturnType<typeof auditLog>, string>
          key={JSON.stringify([
            active.version,
            scope,
            organization,
            principal,
            role,
            authorizationVersion,
            grants,
          ])}
          path="/audit-log"
          access={desk.access}
          filter={query}
          limit={50}
          decode={auditLog}
          check={(data) => checkAudit(data, query)}
          mark={(data, history) => auditMark(data, scope, history)}
          conflict="审计记录已变化，请从首页重新核对。"
        >
          {(data) => (
            <section className="ops-detail audit-list" aria-label="历史记录">
              <div className="ops-heading">
                <h2>本页 {data.items.length} 条</h2>
                <span>截至 {clock.at(data.asOf)}</span>
              </div>
              {data.items.length === 0 && <p className="ops-muted">当前条件下暂无已授权的记录。</p>}
              {records(data).map(({ row, key }) =>
                "trade" in row ? (
                  <TradeEntry key={row.trade.eventId} row={row} />
                ) : (
                  <Entry key={key} access={desk.access} scope={scope} row={row} />
                ),
              )}
            </section>
          )}
        </Queue>
      )}
    </>
  );
}

function Entry({
  access,
  scope,
  row,
}: {
  access: Desk["access"];
  scope: Scope;
  row: ReturnType<typeof auditLog>["items"][number];
}) {
  const clock = useBusinessTime();
  const [open, setOpen] = useState(false);
  const named = scope === "configuration" ? historyKind(row) : undefined;
  return (
    <details
      className="live-record"
      onToggle={(event) => {
        if (!event.currentTarget.open) setOpen(false);
      }}
    >
      <summary>
        <span>
          {row.kind}
          {named && <small className="history-name">{historyNames[named]}</small>}
        </span>
        <span>{row.actor || "登录前"}</span>
        <span data-result={row.result}>{states[row.result]}</span>
        <time dateTime={row.at}>{clock.at(row.at)}</time>
      </summary>
      <Facts
        values={[
          ["来源地址", row.address],
          ["业务分区", row.section],
          ["资源编号", row.resourceId || "未记录"],
          ["申请编号", row.operationId || "未记录"],
          ["原因", row.reason || "未记录"],
        ]}
      />
      {scope === "configuration" && (
        <History access={access} row={row} open={open} toggle={() => setOpen(!open)} />
      )}
    </details>
  );
}
