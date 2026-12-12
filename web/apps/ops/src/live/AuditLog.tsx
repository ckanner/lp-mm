import { auditLog } from "@lpmm/contracts/operations";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useState } from "react";
import { auditQuery, checkAudit, type Filters, type Scope } from "./auditQueries";
import type { Desk } from "./navigation";
import { Queue } from "./Remote";

const states = {
  SUCCESS: "成功",
  DENIED: "已拒绝",
  FAILED: "失败",
  EXECUTION_MISMATCH: "成交不符，已隔离",
  VERIFY: "等待核实",
};
const defaults: Filters = { actor: "", action: "", resourceId: "", from: "", until: "" };
const labels: Record<keyof Filters, string> = {
  actor: "经办人",
  action: "操作类型",
  resourceId: "资源编号",
  from: "起始时间（包含）",
  until: "结束时间（不含）",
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
export function AuditLog({ desk, scope }: { desk: Desk; scope: Scope }) {
  const clock = useBusinessTime();
  const [form, edit] = useState({
    ...defaults,
    ...(desk.target
      ? { action: scope === "operations" ? "STAFF_ADMIN" : "", resourceId: desk.target }
      : {}),
  });
  const [active, apply] = useState({ query: form, version: 1 });
  const query = auditQuery(scope, form, clock);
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
        {(Object.keys(labels) as (keyof Filters)[]).map((field) => (
          <label key={field}>
            {labels[field]}
            <input
              type={field === "from" || field === "until" ? "datetime-local" : "text"}
              value={form[field]}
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
      </form>
      {!query ? (
        <p role="alert" className="ops-hint">
          请核对筛选编号、时间顺序和时区。夏令时跳过或重复的分钟不可用。
        </p>
      ) : active.query !== form ? (
        <p role="status">筛选已更改，请查询记录。</p>
      ) : (
        <Queue
          key={active.version}
          path="/audit-log"
          access={desk.access}
          filter={query}
          limit={50}
          decode={auditLog}
          check={(data) => checkAudit(data, query)}
        >
          {(data) => (
            <section className="ops-detail audit-list" aria-label="历史记录">
              <div className="ops-heading">
                <h2>本页 {data.items.length} 条</h2>
                <span>截至 {clock.at(data.asOf)}</span>
              </div>
              {data.items.length === 0 && <p className="ops-muted">当前条件下暂无已授权的记录。</p>}
              {records(data).map(({ row, key }) => (
                <details className="live-record" key={key}>
                  <summary>
                    <span>{row.kind}</span>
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
                    <div className="live-columns audit-values">
                      <div>
                        改前<strong>{row.oldValue || "未设置"}</strong>
                      </div>
                      <div>
                        改后<strong>{row.newValue || "未设置"}</strong>
                      </div>
                    </div>
                  )}
                </details>
              ))}
            </section>
          )}
        </Queue>
      )}
    </>
  );
}
