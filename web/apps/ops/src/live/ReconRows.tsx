import type { Line, Page } from "@lpmm/contracts/reconboard";
import { cashPattern, orderIdentifier, safeAlias } from "@lpmm/contracts/reconboard";
import { assetPattern, codePattern, safeName } from "@lpmm/contracts/registry";
import { validID } from "@lpmm/contracts/session";
import { Facts } from "@lpmm/ui/Desk";
import { useState } from "react";
import { bookAccess, bookReference, numbered } from "./books";
import { validProof } from "./Items";
import type { Desk, Origin } from "./navigation";
import { Confirm } from "./Remote";
import { acceptsPosting, batchTime, compact, tradingDesk, validBank } from "./reconChecks";
import { bankable, explainable } from "./reconWrites";
import { authorized, writable } from "./transactions";

type Props = { desk: Desk; page: Page };
type Current = Props & { row: Line };
const severity = { RED: "红 · 差异", YELLOW: "黄 · 缺数", NONE: "相符" };
const reasons = {
  "": "可比数据相符",
  DIFFERENCE: "实测与预期不一致",
  MISSING_EXTERNAL: "尚无外部观测，不能当作零",
  MISSING_INTERNAL: "外部有记录，内部无对应项",
  NO_SNAPSHOT: "历史截点未保留银行快照",
  UNCONFIRMED: "尚未确认无启用银行账户",
  UNMAPPED: "缺少对应关系，暂不能比较",
  TOLERATED: "差额位于已确认的容差内",
  COMBINED_DIFFERENCE: "可用与冻结合计超过容差",
};
const fields: Record<string, string> = {
  TRIAL: "试算",
  ENTRIES: "分录",
  NET: "净持仓",
  TRADING: "交易余额",
  POSITION: "头寸",
  REVISION: "版本",
  ROLLING: "滚动余额",
  LEG: "交易腿",
  PRICE: "价格",
  AVAILABLE: "可用",
  FROZEN: "冻结",
  MARGIN: "保证金",
  MAPPING: "映射",
  FEE: "手续费",
  FEE_ASSET: "手续费币种",
  ORDER_ID: "场所订单号",
  QUANTITY: "数量",
  FILLED: "已成交",
  REMOTE_ID: "场所回报号",
  REVIEW: "回报复核",
  SIDE: "方向",
  STATE: "状态",
  SUM: "合计",
  EXECUTED_US: "成交时点（微秒）",
  UNDELIVERED: "未交付",
  ELIGIBLE: "合格预存",
  DAILY: "当日用量",
  HOLD: "占用",
  USED: "已用",
  UNPAID: "未收",
  BALANCE: "银行余额",
  SCOPE: "银行范围",
};
export function ReconRows({ desk, page }: Props) {
  const [chosen, set] = useState("");
  if (!page.items.length)
    return <p className="ops-detail">当前条件无明细，不能据此判定全批相符。</p>;
  return (
    <section className="policy-table" aria-label="对账明细">
      <div className="policy-line policy-label" aria-hidden="true">
        <span>核对项 / 对象</span>
        <span>差额</span>
        <span>结论 / 说明</span>
        <span>查看</span>
      </div>
      {page.items.map((row) => (
        <article key={row.id}>
          <button
            className="policy-line"
            type="button"
            aria-expanded={chosen === row.id}
            onClick={() => set(chosen === row.id ? "" : row.id)}
          >
            <span>
              <strong>
                {row.code}　{fields[row.field] ?? row.field}
              </strong>
              <span>
                {row.asset}　{row.reference || row.account || row.id}
              </span>
            </span>
            <span>{orderIdentifier(row) ? "原号比对" : (row.difference ?? "—")}</span>
            <span>
              <strong data-state={row.state}>
                {severity[row.severity]}　{row.verification && "已核实"}
              </strong>
              <span>{reasons[row.reason]}</span>
            </span>
            <span>{chosen === row.id ? "收起" : "组成"}</span>
          </button>
          {chosen === row.id && <LineDetail desk={desk} page={page} row={row} />}
        </article>
      ))}
    </section>
  );
}
function LineDetail({ desk, page, row }: Current) {
  const v = row.verification;
  const deskKey = tradingDesk(row);
  return (
    <section className="ops-detail policy-detail" aria-label="明细组成">
      <h3>
        {row.id}　·　版本 {row.version}
      </h3>
      <Facts
        values={[
          ["核对字段", row.field],
          ["机构或场所", row.venue || page.entity],
          ["账户", row.account || "未指定"],
          ["关联编号", row.reference || "未指定"],
          ["币种或币对", row.asset || "未指定"],
          [
            "预期",
            row.field === "REMOTE_ID" && row.expected === "[UNCONFIRMED]"
              ? "尚未确认远端单号"
              : row.expected || "未知",
          ],
          ["实测", row.observed || "未知"],
          orderIdentifier(row)
            ? ["核对方式", "按原号逐字比对"]
            : ["实测－预期", row.difference ?? "无可比差额"],
          ["允许差额", row.tolerance || "不适用"],
        ]}
      />
      {deskKey && (
        <p className="ops-notice">
          本行只核对交易户 {deskKey.ledgerKey} 的 {deskKey.currency}{" "}
          余额。同币种的其他差异须分别核实。
        </p>
      )}
      {row.code === "RECON-05" && row.observed === "UNMAPPED" && (
        <p className="ops-notice">
          交易户或标的归属不清。请核对历史策略、外单和换汇凭据，再判断差额。
        </p>
      )}
      {row.recordedBy && (
        <p className="ops-muted">
          银行观测　{row.recordedBy}　{batchTime(page.zone, row.recordedAt)}　凭据 {row.proof}
        </p>
      )}
      {v && (
        <div className="live-note">
          <strong>
            已核实　{v.actor}　{batchTime(page.zone, v.at)}
          </strong>
          <p>{v.reason}</p>
          <p>
            凭据 {v.proof}　{v.journalId || "独立外部更正"}
          </p>
        </div>
      )}
      <Investigation page={page} row={row} desk={desk} />
      <Evidence page={page} row={row} desk={desk} />
    </section>
  );
}

// SETTLE-01/02 carry S{obligation} or S…/A…/V…/J{allocation}.
// The H in B…/H…/S… is a hold, and never a venue hedge.
const allocation = /^S([1-9]\d*)(?:\/A[1-9]\d*\/V[1-9]\d*\/J([1-9]\d*))?$/;
function obligation(row: Line) {
  if (row.code === "SETTLE-01" || row.code === "SETTLE-02") return allocation.exec(row.reference);
  if (row.code === "SETTLE-04" && row.field === "HOLD")
    return /^B[1-9]\d*\/H[1-9]\d*\/S([1-9]\d*)$/.exec(row.reference);
  return;
}
function journalTarget(row: Line, action: string | undefined): Origin["ledger"] {
  const desk = tradingDesk(row);
  if (desk) return desk;
  if (row.code === "RECON-02") {
    // Both local identifiers must be addressable. The order API reserves MaxInt64.
    const match = /^H([1-9]\d{0,18})(?:\/F([1-9]\d{0,18}))?$/.exec(row.reference);
    if (!match || match.slice(1).some((id) => id && BigInt(id) >= 9223372036854775807n)) return;
    const reference = `H-${match[1]}`;
    return { referenceType: "HEDGE", reference };
  }
  if (row.code === "RECON-07") {
    if (bookReference("ORDER", row.reference, undefined))
      return { referenceType: "ORDER", reference: row.reference };
    return;
  }
  const journal =
    row.code === "SETTLE-03" ? /^(?:V[1-9]\d*\/)?J([1-9]\d*)$/.exec(row.reference)?.[1] : action;
  if (journal && bookReference("JOURNAL", `J-${journal}`, undefined))
    return { referenceType: "JOURNAL", reference: `J-${journal}` };
  const currency = assetPattern.test(row.asset) ? row.asset : "";
  if (row.code === "SETTLE-04" && row.field === "USED" && codePattern.test(row.reference))
    return { party: row.reference, currency };
  const ledger = row.layer === "EXTERNAL" || (row.code === "RECON-04" && row.field === "ENTRIES");
  const ledgerKey = row.code === "RECON-09" ? row.account : ledger ? row.reference : "";
  if (ledgerKey || currency) return { ledgerKey, currency };
  return;
}
function Investigation({ desk, page, row }: Current) {
  const { access } = desk;
  const target = { via: "reconboard", label: row.id, returnTarget: page.batch } as const;
  const warning =
    row.observed === "NO_OBLIGATION" && !orderIdentifier(row)
      ? "占用未关联履约。请按上方预算与占用编号核查。"
      : row.reason === "MISSING_INTERNAL"
        ? "只有外部编号。请向场所核对原始记录。"
        : "";
  const ref = warning ? undefined : obligation(row);
  const settlement = ref?.[1];
  const query = warning ? undefined : journalTarget(row, ref?.[2]);
  const order = query && "referenceType" in query ? query : undefined;
  const journal = row.verification?.journalId;
  const external = row.code === "RECON-09" ? row.reference : "";
  return (
    <div className="ops-actions recon-links">
      {journal && bookAccess(access, "JOURNAL_READ") && (
        <button
          type="button"
          className="ops-secondary"
          onClick={() => desk.open("journals", journal, target)}
        >
          核对凭证 {journal}
        </button>
      )}
      {warning && <p className="ops-muted">{warning}</p>}
      {!warning &&
        (row.code !== "RECON-09" || !!row.account) &&
        bookAccess(access, "JOURNAL_READ") &&
        (query ? (
          <button
            type="button"
            className="ops-secondary"
            onClick={() => desk.open("journals", "", { ...target, ledger: query })}
          >
            {"ledgerKey" in query && !query.ledgerKey
              ? `按 ${query.currency} 查流水`
              : "查看相关流水"}
          </button>
        ) : (
          <p className="ops-muted">
            缺少可定位流水的账本、订单号或单一币种。请按上方核对信息查证。
          </p>
        ))}
      {order?.referenceType === "HEDGE" && authorized(access, "EXTERNAL_READ") && (
        <>
          {row.orderKind === "SPOT" && (
            <button
              type="button"
              className="ops-secondary"
              onClick={() => desk.open("review", order.reference, target)}
            >
              查看场所订单 {order.reference}
            </button>
          )}
          {row.orderKind === "FX" && authorized(access, "RISK_READ") && (
            <button
              type="button"
              className="ops-secondary"
              onClick={() =>
                desk.open("trace", order.reference, {
                  ...target,
                  traceKind: "FX",
                  label: `${page.batch} · ${row.id} · ${row.reference}。当前链路仅供核对，净额对冲不能归属单一客户。原截点请返回批次查看。`,
                })
              }
            >
              追溯外汇外单 {order.reference}
            </button>
          )}
        </>
      )}
      {settlement &&
        numbered(settlement, /^[1-9]\d{0,18}$/) &&
        authorized(access, "SETTLEMENT_READ") && (
          <button
            type="button"
            className="ops-secondary"
            onClick={() => desk.open("settlement", `S-${settlement}`, target)}
          >
            查看履约 S-{settlement}
          </button>
        )}
      {!warning &&
        row.layer === "EXTERNAL" &&
        authorized(access, "REGISTRY_READ") &&
        (validID(external) ? (
          <button
            type="button"
            className="ops-secondary"
            onClick={() => desk.open("externals", external, target)}
          >
            核对外部账户
          </button>
        ) : (
          <p className="ops-muted">未提供外部账户编号。请按上方机构、账户及关联编号核对。</p>
        ))}
      {order?.referenceType === "ORDER" && authorized(access, "RISK_READ") && (
        <button
          type="button"
          className="ops-secondary"
          onClick={() => desk.open("trace", row.reference, target)}
        >
          核对原始成交
        </button>
      )}
    </div>
  );
}
function Evidence({ desk, row, page }: Current) {
  const bank = bankable(row) && writable(desk.access, "RECON_READ", "RECON_BANK");
  const verify = explainable(row) && writable(desk.access, "RECON_READ", "RECON_VERIFY");
  const [mode, select] = useState<"bank" | "verify">();
  if (!bank && !verify) return null;
  if (mode)
    return (
      <div>
        <button className="ops-secondary" type="button" onClick={() => select(undefined)}>
          取消录入
        </button>
        <EvidenceForm desk={desk} row={row} page={page} bank={mode === "bank"} />
      </div>
    );
  return (
    <div className="ops-actions">
      {bank && (
        <button type="button" className="ops-primary" onClick={() => select("bank")}>
          {row.version === "0" ? "录入实际余额" : "更正实际余额"}
        </button>
      )}
      {verify && (
        <button type="button" className="ops-primary" onClick={() => select("verify")}>
          补充核实记录
        </button>
      )}
    </div>
  );
}
function EvidenceForm({ desk, page, row, bank }: Current & { bank: boolean }) {
  const [value, edit] = useState(""),
    [proof, enter] = useState("");
  const posting = acceptsPosting(row);
  const valid = bank ? validBank(value, row.asset) : !value || cashPattern.test(value);
  const field = bank ? "实际余额" : "关联凭证";
  const shown = bank ? compact(value) : value || "独立外部更正";
  return (
    <Confirm
      title={bank ? "银行观测" : "差异核实"}
      evidenceScope={JSON.stringify([value, proof])}
      canSubmit={valid && validProof(proof) && safeAlias(proof)}
      checkReason={safeName}
      facts={[
        ["原批次", page.batch],
        ["原始截点", batchTime(page.zone, page.asOf)],
        ["业务日期", page.day],
        ["对象", row.id],
        ["账户", row.account || "未指定"],
        ["币种或币对", row.asset],
        ["当前版本", row.version],
        ["原实测", row.observed || "未知"],
        [field, shown],
        ["凭据编号", proof],
      ]}
      commit={(reason, operationId) =>
        desk.submit(
          bank
            ? { kind: "observe", page, row, input: { amount: value, proof, reason } }
            : {
                kind: "explain",
                page,
                row,
                input: { proof, reason, ...(value ? { journalId: value } : {}) },
              },
          operationId,
        )
      }
    >
      <p>
        {bank
          ? "只登记当日实际观测。负余额可录入，真实零填 0。更正会新增版本，旧核实不会沿用。"
          : !posting
            ? "这项差异须提供独立更正依据。普通收付款凭证不能解释冻结余额或交易记录。"
            : "关联同法人、同账户和同币种的已登记或冲正凭证。不填凭证时，须已有经独立确认的外部更正依据。"}
      </p>
      {(bank || posting) && (
        <label>
          {bank ? `实际余额 · ${row.asset}` : "关联凭证（选填）"}
          <input
            autoComplete="off"
            value={value}
            maxLength={64}
            onChange={(e) => edit(e.target.value)}
          />
        </label>
      )}
      {!valid && (
        <p role="alert">
          {bank
            ? "请核对币种精度和金额。日元限整数，其他法币最多两位小数，零不带负号。"
            : "请填写 J-CASH- 开头的凭证号。"}
        </p>
      )}
      <p className="ops-muted">
        凭据请填内部别名，凭据与原因禁止账号原号和连续 8 位数字。日期请写为 2026-12-12。
      </p>
      <label>
        核实凭据编号
        <input
          autoComplete="off"
          maxLength={128}
          value={proof}
          onChange={(e) => enter(e.target.value)}
        />
      </label>
    </Confirm>
  );
}
