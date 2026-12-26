import * as w from "@lpmm/contracts/policyboard";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useContext, useEffect, useState } from "react";
import { Interlock } from "./Emergency";
import { requireCurrent, validProof } from "./Items";
import { type Desk, ruleSections as sections } from "./navigation";
import { PairSetup } from "./PairSetup";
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
import { Confirm, Queue, Remote } from "./Remote";
import { validObjectId } from "./registry";
import { anchorTerms, locate, type Target, verifySelected } from "./ruleTargets";
import { instant, type ReviewFact, selectionFacts } from "./selectionFacts";
import "./policy.css";

type Props = { desk: Desk; page: "rules" | "activePairs" | "venues" };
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
  // An installed setup is no longer a candidate. Read the resulting rules,
  // never a stale detail page for the consumed resource.
  const installed = desk.pin?.id.startsWith("PAIR_SETUP-");
  const setupOnly =
    desk.origin?.via === "guides" &&
    desk.origin.returnTarget === "FIAT" &&
    desk.origin.ruleSection === "pairs";
  const [section, choose] = useState<string>(
      installed ? "pairs" : (desk.origin?.ruleSection ?? ""),
    ),
    [id, select] = useState(installed ? "" : desk.target),
    [epoch, bump] = useState(0);
  const target = desk.origin?.scope;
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
              disabled={!!target || setupOnly}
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
      {setupOnly && (
        <p className="ops-notice" data-warn="true">
          此处仅核对独立批准的首配组合。建立客户产品和全部主体策略后，法人法币仍关闭。开通须另行授权并核实
          PAIR-07。
        </p>
      )}
      {blocked ? (
        <p role="alert">停发状态待核实，已暂停显示开关、报价和接单状态。</p>
      ) : (
        <div key={JSON.stringify([epoch, id, section, minimum])}>
          {target ? (
            <Located desk={desk} section={section} minimum={minimum} target={target} />
          ) : page === "rules" ? (
            <Queue
              access={desk.access}
              path="/rules"
              filter={filter}
              limit={50}
              decode={w.rules}
              check={(data) => {
                checkRules(data, filter, minimum, desk.access);
                requireCurrent(data.items, desk.pin);
              }}
            >
              {(data) => (
                <>
                  <Stamp snapshot={data} />
                  {setupOnly && !data.items.some((row) => row.kind === "PAIR_SETUP") ? (
                    <p className="ops-detail">
                      本页没有可见的首配组合。请核对后续页面、独立批准、账户及权限。
                    </p>
                  ) : (
                    <RuleTable
                      desk={desk}
                      rows={
                        setupOnly
                          ? data.items.filter((row) => row.kind === "PAIR_SETUP")
                          : data.items
                      }
                      after={data.asOf}
                    />
                  )}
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
                  <ActivePairs rows={data.items} desk={desk} asOf={data.asOf} />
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
                  <Venues rows={data.items} desk={desk} asOf={data.asOf} />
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
function recheck(desk: Desk, row: Rule) {
  return !!desk.origin?.scope || (w.needsDetail(row.kind) && !row.detail);
}
function RuleTable({ rows, desk, after }: Rows<Rule> & { after: string }) {
  const { minimum } = useContext(Interlock);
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
                {row.actor.startsWith("ACTOR-REF-")
                  ? `修改人已脱敏 · ${row.actor}`
                  : row.actor || "未记录"}
                <span>{instant(at, row.updatedAt)}</span>
              </span>
              <span>{current ? "收起" : "核对"}</span>
            </button>
            {current &&
              (recheck(desk, row) ? (
                <Remote
                  access={desk.access}
                  path="/rules"
                  query={new URLSearchParams({
                    section: row.section,
                    id: row.resourceId,
                    limit: "50",
                  }).toString()}
                  decode={(input) =>
                    verifySelected(w.rules(input), row, after, minimum, desk.access)
                  }
                >
                  {(page) => (
                    <>
                      <Stamp snapshot={page} />
                      <RuleDetail desk={desk} row={page.selected} asOf={page.asOf} />
                    </>
                  )}
                </Remote>
              ) : (
                <RuleDetail desk={desk} row={row} />
              ))}
          </article>
        );
      })}
    </section>
  );
}
function RuleDetail({ desk, row, asOf }: { desk: Desk; row: Rule; asOf?: string }) {
  const [value, pick] = useState(""),
    [proof, enter] = useState("");
  const clock = useBusinessTime();
  const selected = row.detail?.options.find((option) => value === option.value);
  const current = selectionFacts("当前", row.detail?.current, clock, row.pair);
  const proposed = selectionFacts("拟用", selected, clock, row.pair);
  const control = row.kind === "HALT" || row.kind === "RESUME_RISK";
  const resume = row.kind === "HALT";
  const permitted = control
    ? enabledControl(desk.access, row)
    : desk.origin?.scope?.code !== "STALE_SPEC" &&
      row.editable &&
      rulePermission(desk.access, row.resourceId);
  const facts: ReviewFact[] = [
    ["资源编号", row.resourceId],
    ["来源", row.source],
    ["配置类型", `${sections[row.section]} · ${row.kind}`],
    ["原版本", row.version],
    ["当前值", displayValue(row, row.value)],
    ["适用范围", scope(row)],
    ...current,
  ];
  if (row.positionVersion !== undefined) facts.push(["仓位版本", row.positionVersion]);
  if (row.kind === "PAIR_SETUP")
    return <PairSetup desk={desk} row={row} facts={facts} permitted={permitted} />;
  const overview = <Facts values={facts} />;
  return (
    <section className="ops-detail policy-detail" aria-label="配置核对">
      <p>{row.description}</p>
      {!permitted && overview}
      {row.kind === "RATING" && (
        <p className="ops-muted">预存倍率受额度上限约束。调低后原有占用继续保留。</p>
      )}
      {asOf && row.kind === "VENUE_ENABLED" && (
        <button
          type="button"
          className="ops-secondary"
          onClick={() =>
            desk.open("rules", "", {
              via: "rules",
              previous: desk.origin,
              label: scope(row),
              returnTarget: "",
              ruleSection: "venues",
              scope: {
                code: "SOURCE",
                asOf,
                venue: row.venue,
                instrument: row.instrument,
                settingsRevision: row.version,
              },
            })
          }
        >
          核对此通道的场所源和时段
        </button>
      )}
      {row.kind === "FIAT_ENABLED" && (
        <p className="ops-notice" data-warn="true">
          开通前须按 PAIR-07 核实收付款账户、报价腿、额度和对冲条件。
        </p>
      )}
      {control ? (
        permitted ? (
          <Confirm
            overview={overview}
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
      ) : permitted ? (
        <Confirm
          overview={overview}
          title="参数变更"
          canSubmit={maySet(desk.access, row, value)}
          evidenceScope={value}
          facts={[...facts, ["拟改为", displayValue(row, value)], ...proposed]}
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
          {!!proposed.length && <Facts values={proposed} />}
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
function ActivePairs({
  rows,
  desk,
  asOf,
}: Rows<ReturnType<typeof w.activePairs>["items"][number]> & { asOf: string }) {
  if (!rows.length) return <p className="ops-detail">暂无启用的客户币对。</p>;
  return (
    <section className="policy-cards" aria-label="客户币对状态">
      <p className="ops-muted">
        现货场所通过检查，表示当前快照中至少一侧有可用深度。具体方向、数量和会话状态在询价时复核。
      </p>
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
              ["未到期报价", row.quoting ? "仍有余量" : "暂无可用余量"],
            ]}
          />
          {row.blocked && row.quoting && (
            <p className="ops-detail" data-warn="true">
              报价虽有余量，当前配置受阻。请先核对体检结果，成交前系统会重新检查交易条件。
            </p>
          )}
          {row.bookInvalid && (
            <p className="ops-detail" data-warn="true">
              有场所的盘口数据异常。即使还有其他场所，新询价也可能被拒绝。
            </p>
          )}
          {desk.origin?.scope && (
            <p className="ops-muted">
              先核对受阻腿的客户通道和场所源。币对开关会影响该客户的整个币对。
            </p>
          )}
          {row.legs.map((leg) => (
            <p key={leg.instrument} className="policy-leg">
              <b>{leg.instrument}</b>
              <span data-warn={leg.blocked}>
                {leg.bookInvalid ? "盘口异常，报价受阻" : leg.blocked ? "受阻" : "可用"}
              </span>
              {leg.venues.length ? (
                <span>通过检查的场所　{leg.venues.join("、")}</span>
              ) : (
                <span data-warn="true">该腿无可用场所，币对敞口无法对冲</span>
              )}
              {(!desk.origin?.scope || desk.origin.scope.instrument === leg.instrument) && (
                <button
                  type="button"
                  className="ops-secondary"
                  onClick={() =>
                    desk.open("rules", "", {
                      via: "activePairs",
                      previous: desk.origin,
                      label: `${row.party} · ${row.subject} · ${row.pair} · ${leg.instrument}`,
                      returnTarget: "",
                      ruleSection: "settings",
                      scope: {
                        code: "CHANNEL",
                        party: row.party,
                        subject: row.subject,
                        pair: row.pair,
                        instrument: leg.instrument,
                        asOf,
                        settingsRevision: desk.origin?.scope?.settingsRevision,
                      },
                    })
                  }
                >
                  核对 {leg.instrument} 通道
                </button>
              )}
            </p>
          ))}
          <button
            className="ops-secondary"
            type="button"
            onClick={() =>
              desk.open("rules", "", {
                via: "activePairs",
                previous: desk.origin,
                ruleSection: "pairs",
                scope: {
                  code: "NO_ROUTE",
                  party: row.party,
                  pair: row.pair,
                  asOf,
                  settingsRevision: desk.origin?.scope?.settingsRevision,
                },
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
function Venues({
  rows,
  desk,
  asOf,
}: Rows<ReturnType<typeof w.venues>["items"][number]> & { asOf: string }) {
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
            仅显示账户有效期内留存、且接单线路用到的币对的场所行情，以及本账户已确认的通信。缺少记录时请核对采集来源，当前连接请查看系统健康。
          </p>
          {validObjectId(row.externalId) ? (
            <button
              className="ops-secondary"
              type="button"
              onClick={() =>
                desk.open("externals", row.externalId, {
                  venueRef: {
                    externalId: row.externalId,
                    venue: row.venue,
                    account: row.account,
                    kind: row.kind,
                    version: row.version,
                    asOf,
                  },
                  via: "venues",
                  label: `${row.venue}　·　${row.account}`,
                  returnTarget: "",
                })
              }
            >
              核对外部账户 {row.externalId}
            </button>
          ) : (
            <p className="ops-notice">外部账户编号不可定位，请人工核实归属。</p>
          )}
        </article>
      ))}
    </section>
  );
}
function Located({
  desk,
  target,
  section,
  minimum,
}: {
  desk: Desk;
  target: Target;
  section: string;
  minimum: string;
}) {
  const [state, update] = useState<"failed" | Awaited<ReturnType<typeof locate>>>();
  useEffect(() => {
    const task = new AbortController();
    locate(desk.access, task.signal, target, section, minimum)
      .then((data) => {
        task.signal.throwIfAborted();
        update(data);
      })
      .catch(() => {
        if (!task.signal.aborted) update("failed");
      });
    return () => task.abort();
  }, [desk.access, target, section, minimum]);
  if (!state) return <p role="status">正在核对原对象和授权范围…</p>;
  if (state === "failed")
    return (
      <p className="ops-notice" data-warn="true" role="alert">
        未能确认相同版本，请核对权限及配置，返回重新体检或读取。范围过大时请人工核实。
      </p>
    );
  return (
    <>
      <Stamp snapshot={state} />
      {target.code === "ANCHOR_RATE" && target.section === "pairs" && (
        <p className="ops-notice">
          {target.currency
            ? `核对 ${target.currency} 法币开关。未配置时请联系负责人核实该币种。`
            : state.items.length === anchorTerms.length
              ? "请将币对的锚定授权、汇率及脱锚上下界逐项与批准版核对。"
              : "未查全锚定汇率、脱锚下界和上界。请联系负责人核对生效的批准版。"}
        </p>
      )}
      {target.code === "NO_ROUTE" && target.currency && (
        <p className="ops-notice" data-warn="true">
          仅列出以 {target.currency} 计价的获批首配组合。请逐项核对客户与币对，首配后法币仍关闭。
        </p>
      )}
      {target.code === "STALE_SPEC" && (
        <p className="ops-notice" data-warn="true">
          请联系场所维护人员核实并更新可信规格。以下行情有效期只供核对，调整它无法刷新规格。
        </p>
      )}
      {target.code === "SOURCE" && (
        <p className="ops-notice">
          仅按场所和标的列出场所源。请另核实场所账户，不能凭库存账户推断归属。
        </p>
      )}
      {!state.items.length ? (
        <p className="ops-notice" data-warn="true" role="status">
          未找到与原对象精确匹配的可见记录。请返回核实配置、主体和权限，必要时转人工处理。
          {target.code === "NO_ROUTE" && target.currency && (
            <button
              className="ops-secondary"
              type="button"
              onClick={() => desk.open("guides", "FIAT", desk.origin)}
            >
              按新开法币向导核对
            </button>
          )}
        </p>
      ) : state.page === "activePairs" ? (
        <ActivePairs rows={state.items} desk={desk} asOf={state.asOf} />
      ) : (
        <RuleTable desk={desk} rows={state.items} after={state.asOf} />
      )}
    </>
  );
}
