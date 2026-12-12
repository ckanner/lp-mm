import * as w from "@lpmm/contracts/policyboard";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useContext, useState } from "react";
import { Interlock } from "./Emergency";
import { validProof } from "./Items";
import { type Desk, ruleSections as sections } from "./navigation";
import {
  checkPairs,
  checkRules,
  checkVenues,
  displayValue,
  enabledControl,
  maySet,
  type Rule,
  rulePermission,
} from "./policy";
import { Confirm, Queue } from "./Remote";
import "./policy.css";

type Props = { desk: Desk; page: "rules" | "activePairs" | "venues" };
function instant(at: (stamp: string) => string, stamp: string) {
  return stamp ? at(stamp).replace(/ (\S+)$/, `${stamp.slice(23, 26)} $1`) : "暂无记录";
}
function Stamp({ snapshot }: { snapshot: { asOf: string; revision: string } }) {
  const { at } = useBusinessTime();
  return (
    <details className="check-version">
      <summary>数据时点 {instant(at, snapshot.asOf)} · 查看快照编号</summary>
      <code>{snapshot.revision}</code>
    </details>
  );
}
function scope(row: Rule) {
  const names = {
    party: "客户",
    subject: "主体",
    pair: "品种",
    venue: "场所",
    instrument: "标的",
    account: "账户",
  };
  return (
    (Object.keys(names) as (keyof typeof names)[])
      .filter((k) => row[k])
      .map((k) => `${names[k]} ${row[k]}`)
      .join("　·　") || "法人全局"
  );
}
export function PolicyBoard({ desk, page }: Props) {
  const [section, choose] = useState<string>(desk.origin?.ruleSection ?? ""),
    [id, select] = useState(desk.target),
    [epoch, bump] = useState(0);
  const { blocked, minimum } = useContext(Interlock);
  const filter: Record<string, string> = {};
  if (section) filter.section = section;
  if (id) filter.id = id;
  return (
    <>
      <div className="ops-heading policy-head">
        {page === "rules" && (
          <label>
            配置类别
            <select
              value={section}
              onChange={(e) => {
                select("");
                choose(e.currentTarget.value);
              }}
            >
              <option value="">全部类别</option>
              {Object.entries(sections).map(([key, name]) => (
                <option value={key} key={key}>
                  {name}
                </option>
              ))}
            </select>
          </label>
        )}
        {id && (
          <button type="button" className="ops-secondary" onClick={() => select("")}>
            清除限定编号 {id}
          </button>
        )}
        <button type="button" className="ops-secondary" onClick={() => bump(epoch + 1)}>
          重新读取
        </button>
      </div>
      {blocked ? (
        <p role="alert">停发状态待核实，已暂停显示开关、报价和接单状态。</p>
      ) : (
        <div key={JSON.stringify([epoch, id, section, minimum])}>
          {page === "rules" ? (
            <Queue
              access={desk.access}
              path="/rules"
              filter={filter}
              limit={50}
              decode={w.rules}
              check={(data) => checkRules(data, filter, minimum)}
            >
              {(data) => (
                <>
                  <Stamp snapshot={data} />
                  <RuleTable desk={desk} rows={data.items} />
                </>
              )}
            </Queue>
          ) : page === "activePairs" ? (
            <Queue
              access={desk.access}
              path="/active-pairs"
              filter={{}}
              limit={50}
              decode={w.activePairs}
              check={checkPairs}
            >
              {(data) => (
                <>
                  <Stamp snapshot={data} />
                  <ActivePairs rows={data.items} desk={desk} />
                </>
              )}
            </Queue>
          ) : (
            <Queue
              access={desk.access}
              path="/venue-status"
              filter={{}}
              limit={50}
              decode={w.venues}
              check={checkVenues}
            >
              {(data) => (
                <>
                  <Stamp snapshot={data} />
                  <Venues rows={data.items} desk={desk} />
                </>
              )}
            </Queue>
          )}
        </div>
      )}
    </>
  );
}
type Rows<T> = { desk: Desk; rows: readonly T[] };
function RuleTable({ rows, desk }: Rows<Rule>) {
  const { at } = useBusinessTime(),
    [id, select] = useState("");
  if (!rows.length) return <p className="ops-detail">当前条件下暂无配置。</p>;
  return (
    <section className="policy-table" aria-label="开关和参数明细">
      <div className="policy-line policy-label" aria-hidden="true">
        <span>名称及范围</span>
        <span>当前值 / 版本</span>
        <span>最后修改</span>
        <span>详情</span>
      </div>
      {rows.map((row) => {
        const current = row.resourceId === id;
        return (
          <article key={row.resourceId}>
            <button
              type="button"
              className="policy-line"
              aria-expanded={current}
              onClick={() => select(current ? "" : row.resourceId)}
            >
              <span>
                <strong>{row.name}</strong>
                {row.sensitive && <small className="policy-sensitive">资金敏感</small>}
                <span>{scope(row)}</span>
              </span>
              <span>
                <strong>{displayValue(row, row.value)}</strong>
                <span>版本 {row.version}</span>
              </span>
              <span>
                {row.actor || "未记录"}
                <span>{instant(at, row.updatedAt)}</span>
              </span>
              <span>{current ? "收起" : "核对"}</span>
            </button>
            {current && <RuleDetail desk={desk} row={row} />}
          </article>
        );
      })}
    </section>
  );
}
function RuleDetail({ desk, row }: { desk: Desk; row: Rule }) {
  const [value, pick] = useState(""),
    [proof, enter] = useState("");
  const control = row.kind === "HALT" || row.kind === "RESUME_RISK";
  const resume = row.kind === "HALT";
  const facts: [string, string][] = [
    ["资源编号", row.resourceId],
    ["原版本", row.version],
    ["当前值", displayValue(row, row.value)],
    ["适用范围", scope(row)],
  ];
  if (row.positionVersion !== undefined) facts.push(["仓位版本", row.positionVersion]);
  return (
    <section className="ops-detail policy-detail" aria-label="配置核对">
      <p>{row.description}</p>
      <Facts
        values={[
          ...facts,
          ["来源", row.source],
          ["配置类型", `${sections[row.section]} · ${row.kind}`],
        ]}
      />
      {row.kind === "FIAT_ENABLED" && (
        <p className="ops-notice" data-warn="true">
          开通前须按 PAIR-07 核实收付款账户、报价腿、额度和对冲条件。
        </p>
      )}
      {control ? (
        enabledControl(desk.access, row) ? (
          <Confirm
            title={resume ? "恢复发送" : "恢复持仓带"}
            facts={[
              ...facts,
              ["拟改为", resume ? "允许发送" : "恢复持仓带"],
              ...(resume ? [["核对凭据", proof] as const] : []),
            ]}
            canSubmit={!resume || validProof(proof)}
            commit={(reason, operationId) =>
              desk.submit(
                resume
                  ? { kind: "resume", row, input: { reason, proof } }
                  : { kind: "restore", row, input: { reason } },
                operationId,
              )
            }
          >
            {resume ? (
              <label>
                核对凭据编号
                <input
                  autoComplete="off"
                  value={proof}
                  onChange={(e) => enter(e.currentTarget.value)}
                  maxLength={128}
                />
              </label>
            ) : (
              <p>请先核对当前止损事件与仓位版本。恢复后将继续按持仓带管理。</p>
            )}
          </Confirm>
        ) : (
          <p className="ops-muted">此状态仅供核实，当前无可用的恢复操作。</p>
        )
      ) : row.editable && rulePermission(desk.access, row.resourceId) ? (
        <Confirm
          title="参数变更"
          canSubmit={maySet(desk.access, row, value)}
          evidenceScope={value}
          facts={[...facts, ["拟改为", displayValue(row, value)]]}
          commit={(reason, operationId) =>
            desk.submit({ kind: "rule", row, input: { reason, value } }, operationId)
          }
        >
          <label>
            新值
            <select value={value} onChange={(e) => pick(e.currentTarget.value)}>
              <option disabled value="">
                选择已批准的值
              </option>
              {row.options.map((option) => (
                <option key={option} value={option} disabled={!maySet(desk.access, row, option)}>
                  {displayValue(row, option)}
                </option>
              ))}
            </select>
          </label>
          <p className="ops-muted">
            只可选已批准的值。保存后按新版本重新读取，版本冲突请重新核对。
          </p>
        </Confirm>
      ) : (
        <p className="ops-muted">当前参数只可查阅。请核实负责人、资源权限和已批准的值。</p>
      )}
    </section>
  );
}
function ActivePairs({ rows, desk }: Rows<ReturnType<typeof w.activePairs>["items"][number]>) {
  if (!rows.length) return <p className="ops-detail">暂无启用的客户币对。</p>;
  return (
    <section className="policy-cards" aria-label="客户币对状态">
      {rows.map((row) => (
        <article key={JSON.stringify([row.party, row.subject, row.pair])}>
          <div className="ops-heading">
            <h2>{row.pair}</h2>
            <strong data-warn={row.blocked}>{row.blocked ? "当前受阻" : "配置可用"}</strong>
          </div>
          <Facts
            values={[
              ["客户 / 主体", `${row.party} / ${row.subject}`],
              ["策略版本", row.version],
              ["有效报价", row.quoting ? "仍有余量" : "暂无可用余量"],
            ]}
          />
          {row.legs.map((leg) => (
            <p key={leg.instrument}>
              <b>{leg.instrument}</b>
              {"　"}
              {leg.venues.join("、") || (
                <span data-warn="true">该腿无可用场所，币对敞口无法对冲</span>
              )}
              {"　"}
              <span data-warn={leg.blocked}>{leg.blocked ? "受阻" : "可用"}</span>
            </p>
          ))}
          <button
            className="ops-secondary"
            type="button"
            onClick={() =>
              desk.open("pairs", "", {
                via: "activePairs",
                label: `${row.party}　·　${row.subject}　·　${row.pair}`,
                returnTarget: "",
              })
            }
          >
            核对币对开关
          </button>
        </article>
      ))}
    </section>
  );
}
function Venues({ rows, desk }: Rows<ReturnType<typeof w.venues>["items"][number]>) {
  const { at } = useBusinessTime();
  if (!rows.length) return <p className="ops-detail">暂无接单场所账户。</p>;
  return (
    <section className="policy-cards" aria-label="场所接单状态">
      {rows.map((row) => (
        <article key={row.externalId}>
          <div className="ops-heading">
            <h2>{row.venue}</h2>
            <strong data-warn={!row.enabled}>{row.enabled ? "账户已启用" : "账户已停用"}</strong>
          </div>
          <Facts
            values={[
              ["场所类型", row.kind === "CEX" ? "交易所" : "经纪商"],
              ["账户 / 版本", `${row.account} / ${row.version}`],
              ["最近场所行情", instant(at, row.lastMarketAt)],
              ["本账户最近交易接口成功时间", instant(at, row.lastHealthyAt)],
            ]}
          />
          <p className="ops-muted">
            仅显示账户有效期内留存的场所行情和本账户已确认的通信。缺少记录时请核对采集来源，当前连接请查看系统健康。
          </p>
          <button
            className="ops-secondary"
            type="button"
            onClick={() =>
              desk.open("externals", row.externalId, {
                via: "venues",
                label: `${row.venue}　·　${row.account}`,
                returnTarget: "",
              })
            }
          >
            核对外部账户 {row.externalId}
          </button>
        </article>
      ))}
    </section>
  );
}
