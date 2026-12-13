import { type auditLog, requireShape } from "@lpmm/contracts/operations";
import { historyKind, type RuleHistory, ruleHistory } from "@lpmm/contracts/policyboard";
import type { Access } from "@lpmm/session/identity";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useEffect, useState } from "react";
import { Remote } from "./Remote";
import { type ReviewFact, selectionFacts } from "./selectionFacts";
import { authorized } from "./transactions";
import "./history.css";

type Entry = ReturnType<typeof auditLog>["items"][number];
export const historyNames = {
  PAIR_SETUP: "法币币对首配",
  SCHEDULE: "场所时段",
  QUOTE_TEMPLATE: "报价阶梯",
  RATING: "客户评级",
};
function bind(record: RuleHistory, row: Entry) {
  const a = record.audit;
  requireShape(
    a.operationId === row.operationId && a.actor === row.actor && a.resourceId === row.resourceId,
  );
  requireShape(a.section === row.section && a.kind === row.kind && a.effectiveAt === row.at);
  requireShape(
    a.reason === row.reason && a.oldValue === row.oldValue && a.newValue === row.newValue,
  );
}
type Applied = NonNullable<RuleHistory["detail"]>;
// Mirror operations.ResourceID and the calendar key used by the policy board.
// A valid operation number cannot make a different customer or venue a match.
async function verifyIdentity(entity: string, detail: Applied) {
  const { kind, party, subject, pair, instrument, venue, account } = detail;
  const symbol = kind === "SCHEDULE" ? [instrument, venue, account].join("@") : pair;
  const key = [entity, kind, party, subject, symbol].join("|");
  const hash = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(key));
  const suffix = Array.from(new Uint8Array(hash, 0, 12), (byte) =>
    byte.toString(16).padStart(2, "0"),
  ).join("");
  return detail.resourceId === `${kind}-${suffix}`;
}
function Snapshot({ record, entity }: { record: RuleHistory; entity: string }) {
  const [verified, update] = useState<{ record: RuleHistory; entity: string; ok: boolean }>();
  useEffect(() => {
    let live = true;
    if (record.detail)
      verifyIdentity(entity, record.detail)
        .catch(() => false)
        .then((ok) => {
          if (live) update({ record, entity, ok });
        });
    return () => {
      live = false;
    };
  }, [record, entity]);
  const clock = useBusinessTime();
  const detail = record.detail;
  if (!detail)
    return (
      <p className="ops-notice" data-warn="true" role="status">
        旧记录没有完整的历史快照。上方时间为申请时间，实际生效时点与参数请按申请编号查阅原始审批材料。
      </p>
    );
  if (verified?.record !== record || verified.entity !== entity)
    return <p role="status">正在核对历史记录与配置对象…</p>;
  if (!verified.ok)
    return (
      <p role="alert" className="ops-notice" data-warn="true">
        无法核实历史参数与该配置对象的对应关系。请收起重查，仍有疑问时按申请编号核查。
      </p>
    );
  const scope: ReviewFact[] =
    detail.kind === "SCHEDULE"
      ? [
          ["场所", detail.venue],
          ["账户", detail.account],
          ["标的", detail.instrument],
        ]
      : [["客户", detail.party]];
  if (detail.subject) scope.push(["主体", detail.subject]);
  if (detail.pair) scope.push(["币对", detail.pair]);
  scope.push(
    ["生效时间", clock.at(record.audit.effectiveAt)],
    ["配置版本", `${detail.boardBefore} → ${detail.boardAfter}`],
  );
  if (detail.sourceAfter)
    scope.push([
      detail.kind === "PAIR_SETUP" ? "产品与主体策略版本" : "来源版本",
      `${detail.sourceBefore} → ${detail.sourceAfter}`,
    ]);
  return (
    <section aria-label="变更时参数" className="history-snapshot" data-kind={detail.kind}>
      <div className="ops-heading">
        <h3>{historyNames[detail.kind]} · 变更时参数</h3>
        <span>历史快照</span>
      </div>
      <Facts values={scope} />
      <div className="live-columns audit-values">
        <div>
          <strong>
            改前 · {detail.kind === "PAIR_SETUP" ? "未配置" : detail.current.value || "自定义阶梯"}
          </strong>
          <Facts values={selectionFacts("改前", detail.current, clock, detail.pair)} />
        </div>
        <div>
          <strong>改后 · {detail.selected.value}</strong>
          <Facts values={selectionFacts("改后", detail.selected, clock, detail.pair)} />
        </div>
      </div>
      <p className="ops-muted">
        审批明细摘要　<code>{detail.detailFingerprint}</code>
      </p>
    </section>
  );
}
export function History({
  access,
  row,
  open,
  toggle,
}: {
  access: Access;
  row: Entry;
  open: boolean;
  toggle: () => void;
}) {
  const { operationId, actor, resourceId } = row;
  const kind = historyKind(row);
  const enabled =
    kind &&
    row.result === "SUCCESS" &&
    authorized(access, "AUDIT_READ") &&
    authorized(access, "CONFIG_READ") &&
    (kind !== "PAIR_SETUP" || authorized(access, "REGISTRY_READ"));
  return (
    <>
      <div className="live-columns audit-values">
        <div>
          改前
          <strong>
            {kind === "PAIR_SETUP" && row.oldValue === "UNCONFIGURED"
              ? "未配置"
              : row.oldValue || (kind === "QUOTE_TEMPLATE" ? "自定义阶梯" : "未设置")}
          </strong>
        </div>
        <div>
          改后<strong>{row.newValue || "未设置"}</strong>
        </div>
      </div>
      {enabled && (
        <>
          <div className="ops-actions">
            <button type="button" aria-expanded={open} className="ops-secondary" onClick={toggle}>
              {open ? "收起当时参数" : "查看当时参数"} · {historyNames[kind]}
            </button>
          </div>
          {open && (
            <Remote
              access={access}
              path="/rule-history"
              query={new URLSearchParams({ operationId, actor, resourceId }).toString()}
              decode={ruleHistory}
              check={(data) => bind(data, row)}
            >
              {(record) => <Snapshot entity={access.profile.organization} record={record} />}
            </Remote>
          )}
        </>
      )}
    </>
  );
}
