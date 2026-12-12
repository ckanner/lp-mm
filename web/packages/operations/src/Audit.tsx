import { useState } from "react";
import { type RecordLine, type Section, sections } from "./configuration";
export function Audit({ rows, section }: { rows: readonly RecordLine[]; section: Section }) {
  const [query, setQuery] = useState("");
  const key = query.trim().toLowerCase();
  const matches = rows.filter((row) =>
    key ? row.operationId.toLowerCase() === key : row.section === section,
  );
  return (
    <section className="ops-audit" aria-label="变更审计">
      <div className="ops-heading">
        <h2>变更审计</h2>
        <span>
          {key ? "全部模块 · 精确查询" : sections[section]} · {matches.length} 条
        </span>
      </div>
      <label className="ops-query">
        操作号
        <input
          type="search"
          placeholder="粘贴完整操作号查审计"
          value={query}
          onChange={(event) => setQuery(event.target.value)}
        />
      </label>
      {matches.length === 0 && <p className="ops-muted">暂无可见的审计记录</p>}
      {matches.map((row) => (
        <details key={row.operationId}>
          <summary>
            <span>
              {row.label}　·　{row.actor}
            </span>
            <span>{row.operationId}</span>
          </summary>
          <p className="ops-delta">
            <span>{row.oldValue}</span>
            <span aria-hidden="true">→</span>
            <b>{row.newValue}</b>
          </p>
          <p>{row.reason}</p>
          <p className="ops-muted">
            {sections[row.section]}　·　{row.resourceId}　·　版本 {row.version}　·　生效于{" "}
            {row.effectiveAt}
          </p>
        </details>
      ))}
    </section>
  );
}
