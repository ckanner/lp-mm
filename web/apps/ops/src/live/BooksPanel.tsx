import * as w from "@lpmm/contracts/books";
import { label } from "@lpmm/contracts/movements";
import { requireShape } from "@lpmm/contracts/operations";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useContext, useRef, useState } from "react";
import { eligible } from "./bookActions";
import {
  bookAccess,
  categories,
  checkBalances,
  checkJournal,
  checkJournals,
  events,
  type Filters,
  filters,
  links,
  reasons,
  references,
  sourceNames,
} from "./books";
import { money, validProof } from "./Items";
import { canSelect } from "./movements";
import type { Desk } from "./navigation";
import { Confirm, PendingWrite, Queue, Remote } from "./Remote";
import { writable } from "./transactions";
import "./books.css";

const tabs = { balances: "账户余额", settlement: "待结算", fees: "手续费" };
type Mode = w.Tab | "journals";
const labels = {
  kind: "动作类型",
  category: "账户类别",
  ledgerKey: "账本账户",
  party: "客户机构",
  currency: "币种",
  venue: "场所",
  from: "开始时间（含）",
  until: "结束时间（不含）",
  referenceType: "追踪方式",
  reference: "追踪编号",
};
const fields = {
  journals: [
    "kind",
    "currency",
    "ledgerKey",
    "party",
    "referenceType",
    "reference",
    "from",
    "until",
  ],
  balances: ["category", "currency"],
  settlement: ["currency", "party", "venue"],
  fees: ["currency", "venue", "from", "until"],
} as const;
type Field = keyof typeof labels;
const select: Partial<Record<Field, Record<string, string>>> = {
  kind: events,
  category: categories,
  referenceType: references,
};
type Props = { desk: Desk };
export function Journals({ desk }: Props) {
  return <Browser desk={desk} mode="journals" />;
}
export function Balances({ desk }: Props) {
  const [mode, choose] = useState<w.Tab>(
    desk.target === "fees" || desk.target === "settlement" ? desk.target : "balances",
  );
  return (
    <>
      <fieldset className="check-options" aria-label="账务视图">
        {(Object.keys(tabs) as w.Tab[]).map((id) => (
          <button key={id} type="button" aria-pressed={id === mode} onClick={() => choose(id)}>
            {tabs[id]}
          </button>
        ))}
      </fieldset>
      <Browser key={mode} desk={desk} mode={mode} />
    </>
  );
}
function Browser({ desk, mode }: Props & { mode: Mode }) {
  const clock = useBusinessTime();
  const [draft, edit] = useState<Filters>(() =>
    mode === "journals"
      ? desk.target
        ? { referenceType: "JOURNAL", reference: desk.target }
        : { ...desk.origin?.ledger }
      : { tab: mode },
  );
  const [active, apply] = useState({ form: draft, epoch: 0 });
  const filter = filters(draft, clock);
  function visit(next: Filters) {
    edit(next);
    apply({ form: next, epoch: active.epoch + 1 });
  }
  return (
    <>
      {mode === "settlement" && (
        <p className="ops-notice">
          正数为客户欠我方。客户与场所只能选一项。占用及限额按同一机构显示，请勿跨行累加。
        </p>
      )}
      <form
        className="book-filter"
        onSubmit={(event) => {
          event.preventDefault();
          if (filter) visit(draft);
        }}
      >
        {fields[mode].map((name) => {
          const options = select[name],
            value = draft[name] ?? "";
          const set = (text: string) => edit({ ...draft, [name]: text });
          return (
            <label key={name} htmlFor={`book-${name}`}>
              {labels[name]}
              {options ? (
                <select
                  id={`book-${name}`}
                  value={value}
                  onChange={(event) => set(event.currentTarget.value)}
                >
                  <option value="">全部</option>
                  {Object.entries(options).map(([key, label]) => (
                    <option key={key} value={key}>
                      {label}
                    </option>
                  ))}
                </select>
              ) : (
                <input
                  id={`book-${name}`}
                  type={name === "from" || name === "until" ? "datetime-local" : "text"}
                  value={value}
                  maxLength={128}
                  onChange={(event) => set(event.currentTarget.value)}
                />
              )}
            </label>
          );
        })}
        <button type="submit" className="ops-primary" disabled={!filter}>
          查询首页
        </button>
        <button
          type="button"
          className="ops-secondary"
          onClick={() => visit(mode === "journals" ? {} : { tab: mode })}
        >
          清除条件
        </button>
      </form>
      {!filter ? (
        <p role="alert">请核对时区、时段和筛选条件。按客户原始订单号追踪时须同时填写客户机构。</p>
      ) : active.form !== draft ? (
        <p role="status">条件已修改，请查询首页。</p>
      ) : (
        <BookPage key={active.epoch} desk={desk} filter={filter} mode={mode} visit={visit} />
      )}
    </>
  );
}
type Search = { filter: Filters; visit: (next: Filters) => void };
function BookPage({ filter, mode, desk, visit }: Props & Search & { mode: Mode }) {
  const clock = useBusinessTime(),
    stamp = useRef("");
  function bind(token: string) {
    requireShape(!stamp.current || stamp.current === token);
    stamp.current = token;
  }
  if (mode === "journals")
    return (
      <Queue
        access={desk.access}
        path="/journals"
        filter={filter}
        limit={200}
        decode={w.journals}
        check={(data) => {
          checkJournals(data, filter, desk.access, clock);
          bind(data.asOf);
        }}
      >
        {(data) => (
          <>
            <p className="ops-muted">
              记账截止 {clock.at(data.asOf)}　·　本页 {data.items.length} 笔
            </p>
            <JournalTable desk={desk} rows={data.items} visit={visit} />
          </>
        )}
      </Queue>
    );
  return (
    <Queue
      access={desk.access}
      path="/balances"
      filter={filter}
      limit={200}
      decode={w.balances}
      check={(data) => {
        checkBalances(data, filter, desk.access, clock);
        bind(data.snapshot);
      }}
    >
      {(data) => (
        <>
          <div className="ops-heading">
            <p>
              快照 {clock.at(data.asOf)}　·　本页 {data.items.length} 行
            </p>
            {writable(desk.access, "BALANCE_READ", "BALANCE_EXPORT") && (
              <Export desk={desk} filter={filter} data={data} />
            )}
          </div>
          {data.items.length ? (
            <div className="book-rows">
              {data.items.map((row) => (
                <BalanceRow
                  key={JSON.stringify([
                    row.kind,
                    row.ledgerKey,
                    row.currency,
                    row.party,
                    row.venue,
                    row.day,
                  ])}
                  row={row}
                  desk={desk}
                  tab={mode}
                />
              ))}
            </div>
          ) : (
            <p className="ops-detail">当前条件下暂无{tabs[mode]}记录。</p>
          )}
        </>
      )}
    </Queue>
  );
}
function JournalTable({
  desk,
  rows,
  visit,
}: Props & Pick<Search, "visit"> & { rows: readonly w.Journal[] }) {
  const clock = useBusinessTime(),
    [id, choose] = useState("");
  if (!rows.length) return <p className="ops-detail">当前条件下暂无记账动作。</p>;
  return (
    <section className="policy-table" aria-label="记账动作">
      <div className="policy-line policy-label" aria-hidden="true">
        <span>动作 / 来源</span>
        <span>类型 / 状态</span>
        <span>记账时间</span>
        <span>详情</span>
      </div>
      {rows.map((row) => (
        <article key={row.id}>
          <button
            type="button"
            className="policy-line"
            aria-expanded={row.id === id}
            onClick={() => choose(id === row.id ? "" : row.id)}
          >
            <span>
              <strong>{row.id}</strong>
              <span>{sourceNames[row.source]}</span>
            </span>
            <span>
              {events[row.kind] ?? row.kind}
              <span>{row.status === "POSTED" ? "已记账" : "已冲正"}</span>
            </span>
            <span>{clock.at(row.at)}</span>
            <span>{row.id === id ? "收起" : "分录"}</span>
          </button>
          {row.id === id && (
            <Remote
              access={desk.access}
              path={`/journals/${id}`}
              decode={w.journal}
              check={(record) => {
                checkJournal(record, desk.access);
                requireShape(
                  record.id === row.id &&
                    record.kind === row.kind &&
                    record.version === row.version &&
                    record.at === row.at,
                );
                requireShape(
                  record.entries.length === row.entries.length &&
                    record.entries.every((entry, index) => {
                      const prior = row.entries[index];
                      return (
                        prior?.ledgerKey === entry.ledgerKey &&
                        prior.amount === entry.amount &&
                        prior.currency === entry.currency &&
                        prior.side === entry.side &&
                        prior.category === entry.category
                      );
                    }),
                );
              }}
            >
              {(record) => <JournalDetail row={record} desk={desk} visit={visit} />}
            </Remote>
          )}
        </article>
      ))}
    </section>
  );
}
type Detail = Props & Pick<Search, "visit"> & { row: w.Journal };
function JournalDetail({ row, desk, visit }: Detail) {
  const [proof, enter] = useState("");
  const currencies = [...new Set(row.entries.map((line) => line.currency))];
  const lines = row.entries.map(
    (entry, index) =>
      [
        `${index + 1}　${entry.side === "D" ? "借" : "贷"}　·　${entry.ledgerKey}`,
        `${money(entry.amount, entry.currency)}　·　${categories[entry.category]}`,
      ] as const,
  );
  const related = [...row.links];
  const reverse = row.reverses || row.reversedBy;
  if (reverse && !related.some((link) => link.type === "JOURNAL" && link.reference === reverse))
    related.push({ type: "JOURNAL", reference: reverse, party: "" });
  return (
    <section className="ops-detail" aria-label="记账明细">
      <h2>原始分录　{row.id}</h2>
      <Facts values={lines} />
      <p className="book-net">
        逐币核对　{currencies.map((asset) => `${asset} 合计 0`).join("　·　")}
      </p>
      <div className="book-upstream">
        {related.map((link) => {
          const type = link.type === "TRIGGER" ? "ORDER" : link.type;
          const title = `${links[link.type]}　${link.reference} ${link.party}`;
          return Object.hasOwn(references, type) ? (
            <button
              key={title}
              type="button"
              className="ops-secondary"
              onClick={() =>
                visit({ referenceType: type, reference: link.reference, party: link.party })
              }
            >
              {title}
            </button>
          ) : (
            <span key={title}>{title}</span>
          );
        })}
      </div>
      {row.links.some((entry) => entry.type === "TRIGGER") && (
        <p className="ops-muted">该订单触发了净额对冲，不能据此将场所成交分摊给该客户。</p>
      )}
      {eligible(desk.access, row) ? (
        <Confirm
          title="原动作冲正"
          checkReason={label}
          canSubmit={validProof(proof) && label(proof)}
          evidenceScope={proof}
          facts={[["原动作", row.id], ["更正凭据", proof], ...lines]}
          commit={(reason, operationId) =>
            desk.submit({ kind: "correct", row, input: { reason, proof } }, operationId)
          }
        >
          <p>按以上分录逐条取反，原动作保留。请先核实独立更正依据。</p>
          <label>
            更正凭据编号
            <input
              value={proof}
              autoComplete="off"
              maxLength={128}
              onChange={(e) => enter(e.currentTarget.value)}
            />
          </label>
        </Confirm>
      ) : (
        <p className="ops-muted">
          {row.blockedReason ? reasons[row.blockedReason] : "缺少账户或冲正授权"}
        </p>
      )}
    </section>
  );
}

const shadows = {
  PREVIEW: "收款已核销",
  DEPOSIT: "预存模式不推算",
  UNALLOCATED: "已收未分配",
  UNAVAILABLE: "依据不足",
  NONE: "暂无可推算的核销",
};
function BalanceRow({ row, desk, tab }: Props & { row: w.Balance; tab: w.Tab }) {
  const clock = useBusinessTime();
  const customer = row.kind === "CUSTOMER";
  const pending = useContext(PendingWrite);
  return (
    <article className="book-row">
      <div className="ops-heading">
        <h2>{customer ? row.party : row.ledgerKey || row.venue || "场所未区分"}</h2>
        <strong className="book-amount">{money(row.amount, row.currency)}</strong>
      </div>
      <p className="ops-muted">
        {categories[row.category]}　{row.day}　{row.ledgerKey && row.venue}
      </p>
      {customer && (
        <>
          <Facts
            values={[
              ["应收 / 应付", `${row.openIn} / ${row.openOut} ${row.currency}`],
              ["未分配往来", `${row.unallocated} ${row.currency}`],
              [
                "正式占用 / 限额",
                `${row.used ?? "未知"} / ${row.limit ?? "未知"} ${row.limitAsset}`.trim(),
              ],
              ["占用比例", row.utilizationPct === null ? "未知" : `${row.utilizationPct}%`],
              ["最早未清成交", row.oldestAt ? clock.at(row.oldestAt) : "无未清成交"],
              ["账龄", row.ageDays === null ? "—" : `${row.ageDays} 个业务日`],
            ]}
          />
          {!pending &&
            canSelect(desk.access, row.amount.startsWith("-") ? "DELIVERY" : "RECEIPT") && (
              <button
                type="button"
                className="ops-secondary"
                onClick={() =>
                  desk.open("movements", "", {
                    via: "balances",
                    label: `${row.party}　·　${money(row.amount, row.currency)}`,
                    returnTarget: "settlement",
                    settlement: { party: row.party, currency: row.currency, amount: row.amount },
                  })
                }
              >
                登记本币收付
              </button>
            )}
          <p className="book-net">
            {row.shadowRelease === null
              ? shadows[row.shadowState]
              : `单侧释放试算 ${money(row.shadowRelease, row.limitAsset)}，不会改变正式占用。`}
          </p>
        </>
      )}
      {row.ledgerKey && bookAccess(desk.access, "JOURNAL_READ") && (
        <button
          type="button"
          className="ops-secondary"
          onClick={() =>
            desk.open("journals", "", {
              via: "balances",
              label: `${row.ledgerKey}　·　${row.currency}`,
              returnTarget: tab,
              ledger: { ledgerKey: row.ledgerKey, currency: row.currency },
            })
          }
        >
          查看账户流水
        </button>
      )}
    </article>
  );
}
function Export({
  desk,
  filter,
  data,
}: Props & { filter: Filters; data: ReturnType<typeof w.balances> }) {
  const [id, review] = useState("");
  if (useContext(PendingWrite)) return <p>原申请待核实，当前不可导出。</p>;
  return id ? (
    <div className="ops-detail book-export">
      <h2>导出完整筛选结果</h2>
      <p>只在首次成功时提供 CSV，导出将留审计。文件保留完整编号和十进制文本。</p>
      <Facts
        values={[
          ["页签", tabs[data.tab]],
          ...Object.entries(filter)
            .filter(([k]) => k !== "tab")
            .map(([name, value]) => [labels[name as Field], value] as const),
          ["申请编号", id],
        ]}
      />
      <div className="ops-actions">
        <button type="button" className="ops-secondary" onClick={() => review("")}>
          取消导出
        </button>
        <button
          type="button"
          className="ops-primary"
          onClick={() =>
            desk.submit(
              { kind: "export", filter, snapshot: data.snapshot, zone: data.zone, asOf: data.asOf },
              id,
            )
          }
        >
          确认导出
        </button>
      </div>
    </div>
  ) : (
    <button type="button" className="ops-secondary" onClick={() => review(crypto.randomUUID())}>
      导出 CSV
    </button>
  );
}
