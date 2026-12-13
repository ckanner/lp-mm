import { grouped } from "@lpmm/ui/Amount";
import { Facts } from "@lpmm/ui/Desk";
import { type ReactNode, useLayoutEffect, useState } from "react";
import { CheckEntries } from "./CheckEntries";
import type { PanelContext } from "./Console";
import { validReason } from "./configuration";
import { Review } from "./ExternalReview";
import {
  booking,
  type CashGateway,
  type CashRequest,
  type CashResult,
  cashGrant,
  type Evidence,
  type Finding,
  type Journal,
  matchesAmount,
  purposes,
} from "./ledger";
import { type QueryGateway, utc } from "./queries";
import type { ReviewGateway } from "./review";
import { Trace } from "./Trace";
import { Progress, useOperation } from "./useOperation";
import "./cash.css";

const tabs = {
  trace: "订单穿透",
  review: "外单核查",
  cash: "资金登记与冲正",
  differences: "对账差异",
};
type Tab = keyof typeof tabs;
type WorkspaceProps = {
  context: PanelContext;
  queries: QueryGateway;
  cash: CashGateway;
  review: ReviewGateway;
  reviewTools?: ReactNode;
  tools?: ReactNode;
};
export function Positions({ context, queries, cash, tools, review, reviewTools }: WorkspaceProps) {
  const [tab, select] = useState<Tab>(() =>
    cash.current().sources.some((source) => source.id === context.target) ? "cash" : "trace",
  );
  return (
    <>
      <nav className="ops-tabs" aria-label="持仓工作区">
        {(Object.keys(tabs) as Tab[]).map((value) => (
          <button
            type="button"
            key={value}
            disabled={context.locked}
            aria-pressed={value === tab}
            onClick={() => select(value)}
          >
            {tabs[value]}
          </button>
        ))}
      </nav>
      {tab === "trace" ? (
        <Trace
          gateway={queries}
          initial={context.target ?? "O-2088"}
          visit={context.visit}
          externalOnly={!!context.fromRisk}
        />
      ) : tab === "review" ? (
        <>
          {reviewTools}
          <Review context={context} gateway={review} />
        </>
      ) : (
        <>
          {tools}
          <Cash key={tab} context={context} cash={cash} differences={tab === "differences"} />
        </>
      )}
    </>
  );
}

const actionText = { record: "登记", reverse: "冲正", follow: "跟进" };
type Instruction = Readonly<
  | { type: "record"; source: Evidence }
  | { type: "reverse"; source: Evidence; original: Journal }
  | { type: "follow"; finding: Finding }
>;
type Commit = (build: (operationId: string) => CashRequest) => void;
type Scope = { context: PanelContext; commit: Commit };
const money = (item: { amount: string; asset: string }) => `${grouped(item.amount)} ${item.asset}`;
export function Cash({
  context,
  cash,
  differences,
}: {
  context: PanelContext;
  cash: CashGateway;
  differences: boolean;
}) {
  const [book, replace] = useState(() => cash.current());
  const [selected, select] = useState<string | undefined>(context.target);
  const [message, report] = useState("");
  const [warn, mark] = useState(false);
  const operation = useOperation<CashResult>(
    (id) => cash.lookup(id),
    ({ operationId, result }) => {
      mark(result.status !== "saved");
      if (result.status === "denied") {
        context.revoke();
        report("操作未获授权，已停止写入。");
        return;
      }
      if (result.status === "invalid") {
        report("凭据、金额或原因不符，未写入。");
        return;
      }
      if (BigInt(result.current.revision) < BigInt(book.revision)) {
        mark(true);
        report("返回版本较旧，保留当前记录。请按操作号核查。");
        return;
      }
      replace(result.current);
      if (result.status === "saved") {
        context.record(result.audit);
        report(`${result.audit.label}已记录。操作号 ${operationId}`);
      } else {
        report(
          result.status === "duplicate"
            ? "该外部流水或原凭证已处理，未重复入账。"
            : "记录版本已更新，请重新核对后再决定。",
        );
      }
    },
  );
  const { hold } = context;
  useLayoutEffect(() => {
    hold(operation.locked);
    return () => hold(false);
  }, [hold, operation.locked]);
  const commit: Commit = (build) => {
    report("");
    operation.submit((id) => cash.save(build(id)));
  };
  const source = book.sources.find((row) => row.id === selected) ?? book.sources[0];
  const finding = book.findings.find((row) => row.id === selected) ?? book.findings[0];
  const items = differences
    ? book.findings.map((row) => ({
        id: row.id,
        name: row.check,
        detail: row.difference,
        status: row.state === "OPEN" ? "待核查" : "等待复验",
      }))
    : book.sources.map((row) => {
        const { original, reversal } = booking(book, row.id);
        return {
          id: row.id,
          name: purposes[row.purpose],
          detail: money(row),
          status: reversal ? "已冲正" : original ? "已登记" : "待登记",
        };
      });
  const { original, reversal } = booking(book, source?.id ?? "");
  return (
    <section aria-label={differences ? "差异跟进" : "核实收付事实"}>
      <p className="ops-source">
        版本 {book.revision}　·　{utc(book.asOf)}　·　只登记已发生的外部事实，不触发资金划转。
      </p>
      {message && (
        <p role="status" data-warn={warn} className="ops-notice">
          {message}
        </p>
      )}
      <div className="ops-grid">
        <section className="ops-directory">
          <div className="ops-heading">
            <h2>{differences ? "差异清单" : "已核实的流水"}</h2>
            <span>{items.length} 项</span>
          </div>
          {items.map((item) => (
            <button
              key={item.id}
              type="button"
              disabled={operation.locked}
              aria-pressed={item.id === (differences ? finding?.id : source?.id)}
              onClick={() => {
                select(item.id);
                report("");
              }}
            >
              <span>
                <b>{item.name}</b>
                <small>{item.id}</small>
              </span>
              <span>
                <span>{item.status}</span>
                <strong>{item.detail}</strong>
              </span>
            </button>
          ))}
        </section>
        <div className="ops-detail ops-cash">
          {differences ? (
            finding ? (
              <Difference key={finding.id} finding={finding} context={context} commit={commit} />
            ) : (
              <p>暂无对账差异</p>
            )
          ) : source ? (
            <Source
              key={source.id}
              source={source}
              original={original}
              reversal={reversal}
              context={context}
              commit={commit}
            />
          ) : (
            <p>暂无可见流水</p>
          )}
          <Progress operation={operation} />
          {differences && book.comparison && <CheckEntries proof={book.comparison} />}
        </div>
      </div>
    </section>
  );
}

function Difference({ finding, context, commit }: Scope & { finding: Finding }) {
  return (
    <>
      <div className="ops-heading">
        <h2>
          {finding.check} · {finding.id}
        </h2>
        <span>版本 {finding.version}</span>
      </div>
      <p className="ops-value">
        <span>差异</span>
        <strong>{finding.difference}</strong>
      </p>
      <Facts
        values={[
          ["批次", finding.batch],
          ["数据源", finding.source],
          ["共同截止", utc(finding.cutoff)],
          ["责任人", finding.owner],
          ["跟进说明", finding.note],
        ]}
      />
      <p className="ops-muted">提交跟进不会修改原始差额、账本或持仓。下一对账批次独立复验。</p>
      {finding.state === "RECHECK" ? (
        <p className="ops-notice">等待独立复验</p>
      ) : (
        context.can(cashGrant.follow) && (
          <Action
            instruction={{ type: "follow", finding }}
            commit={commit}
            locked={context.locked}
          />
        )
      )}
    </>
  );
}
function Source({
  source,
  original,
  reversal,
  context,
  commit,
}: Scope & { source: Evidence; original: Journal | undefined; reversal: Journal | undefined }) {
  return (
    <>
      <div className="ops-heading">
        <h2>
          {purposes[source.purpose]}　·　{source.id}
        </h2>
        <span>{source.direction === "IN" ? "已收" : "已付"}</span>
      </div>
      <p className="ops-value">
        <span>
          {source.entity}　/　{source.account}
        </span>
        <strong>{money(source)}</strong>
      </p>
      <Facts
        values={[
          ["受益主体", source.party],
          ["流水号 / 明细", `${source.statement} / ${source.line}`],
          ["用途关联", source.related],
          ["发生时间", utc(source.at)],
          ["证据引用", source.proof],
        ]}
      />
      {original ? (
        <>
          <Voucher row={original} />
          {reversal ? (
            <>
              <Voucher row={reversal} />
              <p className="ops-notice" data-warn="true">
                已追加冲正。保留原流水，相关业务须重新核查。
              </p>
            </>
          ) : (
            context.can(cashGrant.reverse) && (
              <Action
                key={original.id}
                instruction={{ type: "reverse", source, original }}
                locked={context.locked}
                commit={commit}
              />
            )
          )}
        </>
      ) : (
        context.can(cashGrant.record) && (
          <Action
            instruction={{ type: "record", source }}
            locked={context.locked}
            commit={commit}
          />
        )
      )}
    </>
  );
}
function Voucher({ row }: { row: Journal }) {
  return (
    <section className="ops-voucher" aria-label={row.reverses ? "冲正凭证" : "原始凭证"}>
      <div className="ops-heading">
        <h3>
          {row.reverses ? "冲正凭证" : "原始凭证"}　{row.id}
        </h3>
        <span>{money(row)}</span>
      </div>
      {row.reverses && <p>引用原凭证 {row.reverses}</p>}
      <Facts
        values={[
          ["借方", row.debit],
          ["贷方", row.credit],
          ["操作人", row.actor],
          ["操作时间", utc(row.at)],
          ["证据", row.proof],
          ["原因", row.reason],
          ["操作号", row.operationId],
        ]}
      />
    </section>
  );
}
function Action({
  instruction,
  locked,
  commit,
}: {
  instruction: Instruction;
  locked: boolean;
  commit: Commit;
}) {
  const [ready, review] = useState(false),
    [proof, verify] = useState(""),
    [reason, explain] = useState(""),
    [amount, enter] = useState("");
  const kind = instruction.type;
  const action = actionText[kind];
  const verified =
    instruction.type === "follow"
      ? instruction.finding.proof
      : instruction.type === "record"
        ? instruction.source.proof
        : instruction.source.correction;
  const incorrect = instruction.type === "record" && !matchesAmount(instruction.source, amount);
  const blocked = incorrect || proof !== verified || !validReason(reason);
  function submit() {
    commit((operationId) => {
      const base = { operationId, reason: reason.trim() };
      if (instruction.type === "record")
        return { ...base, kind: "record", source: instruction.source };
      if (instruction.type === "reverse")
        return {
          ...base,
          kind: "reverse",
          journalId: instruction.original.id,
          expectedVersion: instruction.original.version,
          proof,
        };
      return {
        ...base,
        kind: "follow",
        findingId: instruction.finding.id,
        expectedVersion: instruction.finding.version,
        proof,
      };
    });
  }
  return (
    <div className="ops-edit">
      <h3>
        {kind === "reverse" ? "追加更正凭证" : kind === "follow" ? "补充核查线索" : "核对外部事实"}
      </h3>
      {ready ? (
        <section aria-label="凭证确认">
          <Facts
            values={[
              ["操作", action],
              ["证据编号", proof],
              ["原因", reason.trim()],
              [
                "本次依据",
                instruction.type === "follow" ? instruction.finding.id : money(instruction.source),
              ],
            ]}
          />
          <div className="ops-actions">
            <button
              type="button"
              className="ops-primary"
              onClick={submit}
              disabled={locked || blocked}
            >
              确认{action}
            </button>
            <button
              type="button"
              className="ops-secondary"
              disabled={locked}
              onClick={() => review(false)}
            >
              返回修改
            </button>
          </div>
        </section>
      ) : (
        <>
          <p className="ops-muted">
            已核实的{kind === "reverse" ? "更正" : "外部"}证据编号　{verified}
          </p>
          {kind === "record" && (
            <label>
              核对流水金额
              <input
                inputMode="decimal"
                value={amount}
                aria-invalid={!!amount && incorrect}
                onChange={(event) => enter(event.target.value)}
              />
            </label>
          )}
          {incorrect && amount && (
            <p role="alert" className="ops-hint">
              金额或精度与原流水不符。
            </p>
          )}
          <label>
            核对证据编号
            <input
              value={proof}
              autoComplete="off"
              onChange={(event) => verify(event.target.value)}
              aria-invalid={!!proof && proof !== verified}
            />
          </label>
          {proof && proof !== verified && (
            <p role="alert" className="ops-hint">
              证据编号与当前记录不符。
            </p>
          )}
          <label>
            {action}原因
            <textarea
              rows={2}
              maxLength={120}
              value={reason}
              onChange={(event) => explain(event.target.value)}
            />
          </label>
          <div className="ops-actions">
            <button
              type="button"
              className="ops-primary"
              disabled={blocked}
              onClick={() => review(true)}
            >
              核对{action}
            </button>
          </div>
        </>
      )}
    </div>
  );
}
