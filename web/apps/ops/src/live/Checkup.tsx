import type { Report } from "@lpmm/contracts/checkup";
import { requireShape } from "@lpmm/contracts/operations";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { useEffect, useRef, useState } from "react";
import { inspect, locationOf } from "./inspection";
import { type Desk, pages } from "./navigation";
import "./checkup.css";

type Props = { desk: Desk; page: "checkup" | "guides" };
export function Checkup({ desk, page }: Props) {
  const { access } = desk;
  const [state, show] = useState<"loading" | "failed" | Report>("loading");
  const after = useRef("");
  const clock = useBusinessTime();
  useEffect(() => {
    if (state !== "loading") return;
    const active = new AbortController(),
      { signal } = active;
    inspect(access, signal, after.current)
      .then((report) => {
        signal.throwIfAborted();
        after.current = report.asOf;
        show(report);
      })
      .catch(() => {
        if (!signal.aborted) show("failed");
      });
    return () => active.abort();
  }, [access, state]);
  return (
    <>
      <div className="ops-heading check-head">
        {state === "loading" ? (
          <p role="status">正在核对全部配置和体检版本…</p>
        ) : state === "failed" ? (
          <p role="alert">未取得完整的同版体检。请核实权限或连接后重新体检。</p>
        ) : (
          <div role="status">
            <strong data-ready={state.complete}>
              {state.complete ? "红项清零" : "当前配置未完成"}
            </strong>
            <span>
              红项 {state.red}　·　黄项 {state.yellow}
            </span>
            <p>
              体检时间{" "}
              <time dateTime={state.asOf}>
                {clock.at(state.asOf).slice(0, 23)}
                {state.asOf.slice(23, 26)} {clock.zone}
              </time>
              　·　配置版本 {state.settingsRevision || "未提供"}
            </p>
          </div>
        )}
        <button
          type="button"
          className="ops-primary"
          disabled={state === "loading"}
          onClick={() => show("loading")}
        >
          重新体检
        </button>
      </div>
      {typeof state === "object" && (
        <>
          <details className="check-version">
            <summary>核对快照编号</summary>
            <code>{state.revision}</code>
          </details>
          {page === "checkup" ? (
            <Results report={state} desk={desk} />
          ) : (
            <Guides report={state} desk={desk} />
          )}
        </>
      )}
    </>
  );
}
const filters = { ALL: "全部", RED: "红项", YELLOW: "黄项" };
type Detail = { report: Report; desk: Desk };
const size = 25;
function Results({ report, desk }: Detail) {
  const [filter, choose] = useState(desk.target || "ALL");
  const [offset, move] = useState(0);
  const rows = report.items.filter((row) => filter === "ALL" || row.severity === filter);
  return (
    <>
      <fieldset className="check-options" aria-label="筛选严重程度">
        {Object.entries(filters).map(([value, label]) => (
          <button
            key={value}
            type="button"
            aria-pressed={filter === value}
            onClick={() => {
              choose(value);
              move(0);
            }}
          >
            {label}
          </button>
        ))}
      </fieldset>
      {rows.length === 0 ? (
        <p className="ops-detail">当前范围没有体检项。</p>
      ) : (
        <ul className="check-results" aria-label="体检明细">
          {rows.slice(offset, offset + size).map((row) => {
            const where = locationOf(row);
            return (
              <li key={row.id}>
                <span data-tone={row.severity}>{filters[row.severity]}</span>
                <div>
                  <strong>{row.description}</strong>
                  <p>{where}</p>
                  <small>{row.code}</small>
                </div>
                <button
                  className="ops-secondary"
                  type="button"
                  aria-label={`前往${pages[row.section].label}，${row.description}${where}`}
                  onClick={() =>
                    desk.open(row.section, row.resourceId, {
                      via: "checkup",
                      label: `${row.description}　·　${where}`,
                      party: row.party,
                      returnTarget: filter,
                    })
                  }
                >
                  前往{pages[row.section].label}
                </button>
              </li>
            );
          })}
        </ul>
      )}
      {rows.length > size && (
        <div className="ops-heading">
          <button
            className="ops-secondary"
            type="button"
            disabled={!offset}
            onClick={() => move(offset - size)}
          >
            上一页
          </button>
          <span>
            {offset + 1}–{Math.min(offset + size, rows.length)} / {rows.length}
          </span>
          <button
            className="ops-secondary"
            type="button"
            disabled={offset + size >= rows.length}
            onClick={() => move(offset + size)}
          >
            下一页
          </button>
        </div>
      )}
    </>
  );
}
function Guides({ report, desk }: Detail) {
  const [id, choose] = useState(desk.target);
  const guide = report.guides.find((entry) => entry.id === id) ?? report.guides[0];
  requireShape(!!guide);
  return (
    <>
      <fieldset className="check-options" aria-label="选择新增场景">
        {report.guides.map((row) => (
          <button
            key={row.id}
            type="button"
            aria-pressed={row.id === guide.id}
            onClick={() => choose(row.id)}
          >
            {row.title}
          </button>
        ))}
      </fieldset>
      <ol className="check-results" aria-label={guide.title}>
        {guide.steps.map((step, index) => (
          <li key={step.label + step.section}>
            <span>{String(index + 1).padStart(2, "0")}</span>
            <strong>{step.label}</strong>
            <button
              type="button"
              className="ops-secondary"
              onClick={() =>
                desk.open(step.section, "", {
                  via: "guides",
                  label: `${guide.title}　·　${index + 1}　${step.label}`,
                  returnTarget: guide.id,
                })
              }
            >
              前往{pages[step.section].label}
            </button>
          </li>
        ))}
      </ol>
      <p className="ops-muted">
        完成修改后请重新体检。启用开关前须由获授权的负责人复核，体检结果不授予开通权限。
      </p>
    </>
  );
}
