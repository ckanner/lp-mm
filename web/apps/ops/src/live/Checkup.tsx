import type { Finding, Report } from "@lpmm/contracts/checkup";
import { requireShape } from "@lpmm/contracts/operations";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { useEffect, useRef, useState } from "react";
import { inspect, locationOf } from "./inspection";
import { type Desk, type Origin, pages, ruleSections } from "./navigation";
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
type Guide = Report["guides"][number];
type Step = Guide["steps"][number];
type Destination =
  | { page: "rules"; ruleSection: keyof typeof ruleSections }
  | { page: Step["section"] | "activePairs"; ruleSection?: never };

// The diagnostic section is a wire classification, not the name of a screen.
// Both anchor terms and the per-currency switch live in settings. Preserve
// the diagnostic section in scope so a global USDT alert stays global.
const destinations: Record<Finding["code"], Destination> = {
  ACCOUNT_BINDING: { page: "externals" },
  ANCHOR_RATE: { page: "rules", ruleSection: "settings" },
  FIAT_BANK: { page: "externals" },
  MISSING_SPREAD: { page: "rules", ruleSection: "prices" },
  TIER_LIMIT: { page: "rules", ruleSection: "prices" },
  NO_ROUTE: { page: "rules", ruleSection: "pairs" },
  BOOK_INVALID: { page: "activePairs" },
  POSITION_LIMIT: { page: "rules", ruleSection: "risk" },
  VENUE_FEE: { page: "rules", ruleSection: "venues" },
  CUSTOMER_LIMIT: { page: "rules", ruleSection: "parties" },
  DEPEG_THRESHOLD: { page: "rules", ruleSection: "settings" },
  NO_RECIPIENT: { page: "recipients" },
  POSITION_BAND: { page: "rules", ruleSection: "risk" },
  STALE_SPEC: { page: "rules", ruleSection: "venues" },
};
function stepTarget(guide: Guide, step: Step, index: number): Destination {
  // The validated VENUE sequence has a distinct fee/schedule step before activation.
  if (guide.id === "VENUE" && index === 2) return { page: "rules", ruleSection: "venues" };
  const { section } = step;
  if (section === "settings" || section === "prices" || section === "risk")
    return { page: "rules", ruleSection: section };
  return { page: section };
}
function Jump({
  desk,
  destination,
  focus,
  id,
  origin,
}: {
  desk: Desk;
  destination: Destination;
  focus?: boolean;
  id: string;
  origin: Origin;
}) {
  const ref = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (focus) ref.current?.focus();
  }, [focus]);
  const { page, ruleSection } = destination;
  const label = `前往${ruleSection ? ruleSections[ruleSection] : pages[page].label}`;
  return (
    <button
      className="ops-secondary"
      type="button"
      ref={ref}
      aria-label={origin.via === "checkup" ? `${label}，${origin.label}` : undefined}
      onClick={() => desk.open(page, id, { ...origin, ruleSection })}
    >
      {label}
    </button>
  );
}

const filters = { ALL: "全部", RED: "红项", YELLOW: "黄项" };
type Detail = { report: Report; desk: Desk };
const size = 25;
function Results({ report, desk }: Detail) {
  const [level, returning] = desk.target.split("@");
  const [filter, choose] = useState(level || "ALL");
  const rows = report.items.filter((row) => filter === "ALL" || row.severity === filter);
  const [offset, move] = useState(
    () =>
      Math.floor(
        Math.max(
          0,
          rows.findIndex((row) => row.id === returning),
        ) / size,
      ) * size,
  );
  return (
    <>
      {returning && !report.items.some((row) => row.id === returning) && (
        <p className="ops-notice" role="status">
          原体检项已变化，请按最新结果核查。
        </p>
      )}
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
                <Jump
                  desk={desk}
                  destination={
                    row.code === "NO_ROUTE" && row.instrument
                      ? { page: "activePairs" }
                      : destinations[row.code]
                  }
                  id={row.resourceId}
                  focus={row.id === returning}
                  origin={{
                    via: "checkup",
                    label: `${row.description}　·　${where}`,
                    party: row.party,
                    returnTarget: `${filter}@${row.id}`,
                    scope: { ...row, asOf: report.asOf, settingsRevision: report.settingsRevision },
                  }}
                />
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
            <Jump
              desk={desk}
              destination={stepTarget(guide, step, index)}
              id=""
              origin={{
                via: "guides",
                label: `${guide.title}　·　${index + 1}　${step.label}`,
                returnTarget: guide.id,
              }}
            />
          </li>
        ))}
      </ol>
      <p className="ops-muted">
        完成修改后请重新体检。启用开关前须由获授权的负责人复核，体检结果不授予开通权限。
      </p>
    </>
  );
}
