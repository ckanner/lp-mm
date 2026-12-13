import * as wire from "@lpmm/contracts/operations";
import type { Section } from "@lpmm/operations/configuration";
import { grouped, units } from "@lpmm/ui/Amount";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useContext, useId, useState } from "react";
import { Interlock } from "./Emergency";
import { MissingTarget, requireCurrent } from "./Items";
import type { Desk } from "./navigation";
import { policyAccess, rulePermission } from "./policy";
import { Confirm, type Context, Lookup, Queue, Remote } from "./Remote";

type Model = ReturnType<typeof wire.catalogue>;
type Resource = Model["items"][number];
type RecordLine = ReturnType<typeof wire.audit>;
const names = {
  QUOTE_TEMPLATE: "报价模板",
  VENUE_ENABLED: "交易通道",
  RATING: "机构评级",
  NEAR_LIMIT: "临近线",
  CREDIT_LIMIT: "授信额度",
  DEPOSIT_LIMIT: "预存上限",
  SINGLE_LIMIT: "单笔上限",
  DAILY_LIMIT: "日累计上限",
  PAIR_BPS: "报价点差",
  PAIR_ENABLED: "交易开关",
  LONG_LIMIT: "多头限额",
  SHORT_LIMIT: "空头限额",
  QUANTITY_THRESHOLD: "数量阈值",
  POSITION: "净持仓",
} as const;
function toggle(row: Resource) {
  return row.kind === "PAIR_ENABLED" || row.kind === "VENUE_ENABLED";
}
function choice(row: Resource) {
  return toggle(row) || row.kind === "RATING" || row.kind === "QUOTE_TEMPLATE";
}
function display(row: Resource, value = row.value) {
  if (toggle(row)) return value === "true" ? "启用" : "禁用";
  if (row.kind === "QUOTE_TEMPLATE" && (!value || value === "CUSTOM")) return "自定义配置";
  return choice(row) ? value : `${grouped(value)} ${row.currency}`.trim();
}
const groups: Record<Resource["kind"], Section> = {
  QUOTE_TEMPLATE: "prices",
  VENUE_ENABLED: "settings",
  RATING: "parties",
  NEAR_LIMIT: "parties",
  CREDIT_LIMIT: "parties",
  DEPOSIT_LIMIT: "parties",
  SINGLE_LIMIT: "settings",
  DAILY_LIMIT: "settings",
  PAIR_BPS: "prices",
  PAIR_ENABLED: "pairs",
  LONG_LIMIT: "risk",
  SHORT_LIMIT: "risk",
  QUANTITY_THRESHOLD: "risk",
  POSITION: "positions",
};
export function checkPage(data: Model, section: Section) {
  const ids = new Set<string>();
  for (const row of data.items) {
    wire.requireShape(
      row.section === section &&
        groups[row.kind] === section &&
        row.resourceId.startsWith(`${row.kind}-`) &&
        !ids.has(row.resourceId),
    );
    ids.add(row.resourceId);
    if (choice(row)) {
      wire.requireShape(
        row.options.every(
          (option) => !!option.trim() && option === option.trim() && option.length <= 128,
        ),
      );
      wire.requireShape(new Set(row.options).size === row.options.length);
      if (toggle(row))
        wire.requireShape(
          row.options.includes(row.value) &&
            row.options.every((option) => option === "true" || option === "false"),
        );
      if (row.kind === "RATING")
        wire.requireShape(
          row.mode === "DEPOSIT" &&
            !!row.value &&
            (!row.editable || row.options.includes(row.value)),
        );
      if (row.kind === "QUOTE_TEMPLATE")
        wire.requireShape(
          !row.editable || !row.value || row.value === "CUSTOM" || row.options.includes(row.value),
        );
    } else {
      const text = row.kind === "POSITION" ? row.value.replace(/^-/, "") : row.value;
      wire.requireShape(units(text, row.scale) !== undefined);
    }
  }
}
export function changed(row: Resource, next: string) {
  if (choice(row)) return next !== row.value && row.options.includes(next);
  const value = units(next, row.scale),
    min = units(row.minimum || "0", row.scale),
    max = units(row.maximum, row.scale);
  return (
    value !== undefined &&
    value !== units(row.value, row.scale) &&
    min !== undefined &&
    value >= min &&
    (!row.maximum || (max !== undefined && value <= max))
  );
}
export function Catalogue({ context, section }: { context: Desk; section: Section }) {
  return (
    <>
      <Queue
        path="/catalogue"
        access={context.access}
        filter={{ section }}
        decode={wire.catalogue}
        check={(data) => {
          checkPage(data, section);
          requireCurrent(data.items, context.pin);
        }}
      >
        {(data) => <Directory context={context} model={data} />}
      </Queue>
      <AuditLookup context={context} />
    </>
  );
}
export function AuditLookup({ context }: { context: Context }) {
  return (
    <section className="ops-audit">
      <div className="ops-heading">
        <h2>操作审计</h2>
        <span>按完整操作号查询</span>
      </div>
      <Lookup label="操作号">
        {(id) => (
          <Remote
            access={context.access}
            path="/audit"
            query={new URLSearchParams({ operationId: id }).toString()}
            decode={wire.audit}
            check={(record) => wire.requireShape(record.operationId === id)}
          >
            {(entry) => <Audit entry={entry} />}
          </Remote>
        )}
      </Lookup>
    </section>
  );
}
function Directory({ context, model }: { context: Desk; model: Model }) {
  const { at } = useBusinessTime();
  const [id, select] = useState(context.target);
  const row = id ? model.items.find((item) => item.resourceId === id) : model.items[0];
  return (
    <>
      <p className="ops-muted live-stamp">
        目录版本 {model.revision}　·　快照 {at(model.asOf)}
      </p>
      {model.items.length || id ? (
        <div className="ops-grid">
          <section className="ops-directory" aria-label="配置对象">
            <div className="ops-heading">
              <h2>配置对象</h2>
              <span>{model.items.length} 项</span>
            </div>
            {model.items.map((item) => (
              <button
                type="button"
                key={item.resourceId}
                aria-pressed={item === row}
                onClick={() => select(item.resourceId)}
              >
                <span>
                  <b>{item.displayName}</b>
                  <small>{item.pair || item.partyId || "机构全局"}</small>
                </span>
                <span>
                  {names[item.kind]}
                  <strong>{display(item)}</strong>
                </span>
              </button>
            ))}
          </section>
          {row ? (
            <Detail key={row.resourceId} row={row} context={context} />
          ) : (
            <MissingTarget id={id} />
          )}
        </div>
      ) : (
        <p className="ops-detail">当前模块暂无已授权的配置记录。</p>
      )}
      {model.audit.map((entry) => (
        <Audit key={entry.operationId} entry={entry} />
      ))}
    </>
  );
}
function Audit({ entry }: { entry: RecordLine }) {
  const { at } = useBusinessTime();
  return (
    <details className="live-record">
      <summary>
        操作记录 {entry.operationId}　·　{entry.actor}
      </summary>
      <Facts
        values={[
          ["变更对象", entry.resourceId],
          ["原值", entry.oldValue],
          ["新值", entry.newValue],
          ["单位", entry.currency || "—"],
          ["版本", entry.version],
          ["生效时间", at(entry.effectiveAt)],
          ["操作原因", entry.reason],
        ]}
      />
    </details>
  );
}
function Detail({ row, context }: { row: Resource; context: Desk }) {
  const field = useId();
  const [next, edit] = useState(row.value);
  const governed = row.kind === "QUOTE_TEMPLATE" || row.kind === "RATING";
  const permitted =
    !useContext(Interlock).blocked &&
    !governed &&
    row.editable &&
    row.kind !== "POSITION" &&
    row.kind !== "DEPOSIT_LIMIT" &&
    (!choice(row) || row.options.length > 0) &&
    rulePermission(context.access, row.resourceId);
  const label = names[row.kind];
  return (
    <section className="ops-detail" aria-label="当前配置">
      <div className="ops-heading">
        <h2>{row.displayName}</h2>
        <span>版本 {row.version}</span>
      </div>
      <div className="ops-value">
        <span>{label}</span>
        <strong>{display(row)}</strong>
      </div>
      <Facts
        values={[
          ["资源编号", row.resourceId],
          ["作用对象", row.pair || row.partyId || "机构全局"],
          ["生效状态", row.enabled ? "启用" : "禁用"],
          ["当前占用", row.used ? `${grouped(row.used)} ${row.currency}`.trim() : "未知"],
        ]}
      />
      {governed && policyAccess(context.access) && (
        <button
          type="button"
          className="ops-secondary"
          onClick={() => context.open("rules", row.resourceId)}
        >
          核对{label}明细
        </button>
      )}
      {permitted ? (
        <Confirm
          title="变更"
          canSubmit={changed(row, next)}
          facts={[
            ["资源编号", row.resourceId],
            ["原版本", row.version],
            ["当前值", display(row)],
            ["拟改为", display(row, next)],
          ]}
          commit={(reason, operationId) =>
            context.submit(
              {
                kind: "change",
                section: row.section,
                input: {
                  reason,
                  resourceId: row.resourceId,
                  expectedVersion: row.version,
                  value: next,
                },
              },
              operationId,
            )
          }
        >
          {row.kind === "NEAR_LIMIT" && (
            <p className="ops-muted">按机构计量币种的绝对金额填写，达到临近线后暂停新增。</p>
          )}
          {row.kind === "VENUE_ENABLED" && (
            <p className="ops-muted">停用通道只影响后续发送，原外单仍需逐笔查证。</p>
          )}
          <label htmlFor={field}>
            新的{label}
            {choice(row) ? (
              <select id={field} value={next} onChange={(e) => edit(e.currentTarget.value)}>
                {row.options.map((value) => (
                  <option value={value} key={value}>
                    {display(row, value)}
                  </option>
                ))}
              </select>
            ) : (
              <input
                id={field}
                type="text"
                inputMode="decimal"
                maxLength={39}
                value={next}
                onChange={(e) => edit(e.currentTarget.value)}
              />
            )}
          </label>
          {!choice(row) && (
            <p className="ops-muted">
              最多 {row.scale} 位小数，最小 {row.minimum || "0"}
              {row.maximum && `，最大 ${row.maximum}`}。
            </p>
          )}
          {next !== row.value && !changed(row, next) && (
            <p className="ops-hint" role="alert">
              请填写范围内且与当前值不同的新值。
            </p>
          )}
        </Confirm>
      ) : (
        <p className="ops-muted">
          仅供核查。
          {governed ? "请到开关和参数核对批准内容后再变更。" : "当前记录或账户未开放变更。"}
        </p>
      )}
    </section>
  );
}
