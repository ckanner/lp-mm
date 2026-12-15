import * as w from "@lpmm/contracts/movements";
import { safeRegistryText } from "@lpmm/contracts/registry";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useEffect, useRef, useState } from "react";
import { categories } from "./books";
import { money, validProof } from "./Items";
import {
  blank,
  boundCurrencies,
  brokerFields,
  endpoint,
  type Form,
  feeFields,
  prepareDraft,
} from "./movementDraft";
import { preview, rate } from "./movementPlan";
import {
  canSelect,
  checked,
  customer,
  type Directory,
  dual,
  outbound,
  type Payment,
  titles,
  validAmount,
} from "./movements";
import type { Desk } from "./navigation";
import { names, PaymentLeg, recipientLabel } from "./PaymentLeg";
import { choices, Select, Text } from "./RegistryControls";

type Props = { desk: Desk; directory: Directory; cancel: () => void };
type Patch = { form: Form; directory: Directory; change: (f: Form) => void };
const warnings = {
  OPPOSITE: "收付方向与未结净额相反，请核对客户及用途。",
  EXCESS: "本笔超过当前未结净额。请核对是否为预存或提前支付。",
  INSUFFICIENT_BALANCE: "按本次登记的余额将为负，请核实是否另有未登记的入金。",
  RATE_DEVIATION: "本次换汇超出已确认的市场偏差阈值。",
  RATE_UNCONFIRMED: "缺有效市场参考价或阈值，无法判断汇率偏差。",
  BROKER_UNCONFIRMED: "经纪商的交收或平仓方式尚未确认，当前仅可检查材料。",
} satisfies Record<w.Warning, string>;
function clear(kind: w.Kind): Form {
  return {
    operationId: outbound(kind) ? "" : crypto.randomUUID(),
    kind,
    party: "",
    incoming: blank,
    outgoing: blank,
    fee: feeFields,
    broker: brokerFields,
    memo: "",
    reason: "",
    proof: "",
  };
}
function initial(desk: Desk) {
  const source = desk.origin?.settlement;
  if (!source) return clear("RECEIPT");
  const { currency, party, amount } = source;
  const isOut = amount.startsWith("-");
  return {
    ...clear(isOut ? "DELIVERY" : "RECEIPT"),
    party,
    [isOut ? "outgoing" : "incoming"]: { ...blank, currency, amount },
  };
}
function BrokerFields({ form, directory, change }: Patch) {
  const b = form.broker;
  const edit = (key: keyof typeof b) => (value: string) =>
    change({ ...form, broker: { ...b, [key]: value } });
  return (
    <section className="book-row">
      <h3>交收规则待确认，仅检查材料</h3>
      <div className="pay-fields">
        <Select
          label="经纪商账户"
          options={names(directory.externals.filter((x) => x.kind === "BROKER"))}
          blank="选择经纪商"
          value={b.account}
          edit={(account) => change({ ...form, broker: { ...brokerFields, account } })}
        />
        <Text label="币种对" value={b.pair} edit={edit("pair")} />
        <Text label="了结数量" value={b.quantity} edit={edit("quantity")} />
        <Text label="了结价格" value={b.price} edit={edit("price")} />
        <Text label="损益" value={b.pnl} edit={edit("pnl")} />
        <Text label="费用" value={b.fee} edit={edit("fee")} />
        <Text label="外部流水号" value={b.reference} edit={edit("reference")} max={128} />
      </div>
      <p className="ops-muted">例如 EUR/USD，损益与费用按计价币 USD，费用不能为负。</p>
    </section>
  );
}
function FeeFields({ form, directory, change }: Patch) {
  const { fee, incoming, outgoing } = form;
  const accounts = directory.externals.filter((x) =>
    [incoming.account, outgoing.account].includes(x.id),
  );
  const assets = boundCurrencies(
    directory,
    accounts.find((x) => x.id === fee.account),
  );
  const hasRate =
    form.kind === "EXCHANGE" &&
    validAmount(outgoing.amount, outgoing.currency, "out") &&
    validAmount(incoming.amount, incoming.currency, "in");
  return (
    <>
      {hasRate && (
        <p className="book-net">
          换汇试算　1 {outgoing.currency} ={" "}
          {money(rate(outgoing.amount, incoming.amount), incoming.currency)}　·　不含手续费
        </p>
      )}
      <div className="pay-fields">
        <Select
          label="扣费账户"
          blank="无手续费"
          value={fee.account}
          options={names(accounts)}
          edit={(account) => change({ ...form, fee: { ...feeFields, account } })}
        />
        {fee.account && (
          <>
            <p className="ops-muted">
              按扣费账户的实际扣款币种登记。手续费不要求开通该币种的收付网络。
            </p>
            <Select
              label="手续费币种"
              options={choices(assets)}
              blank="选择币种"
              value={fee.currency}
              edit={(currency) => change({ ...form, fee: { ...fee, currency, amount: "" } })}
            />
            <Text
              label="手续费金额"
              value={fee.amount}
              edit={(amount) => change({ ...form, fee: { ...fee, amount } })}
            />
          </>
        )}
      </div>
    </>
  );
}

function Draft({ desk, form, directory, change }: Patch & { desk: Desk }) {
  const { access } = desk;
  const { accounts, grants } = access.profile;
  const clients = Object.fromEntries(
    accounts.filter((x) => !x.internal).map((c) => [c.id, `${c.name} · ${c.id}`]),
  );
  const preset = desk.origin?.settlement?.party;
  if (preset && grants.includes("OPS_ALL_PARTIES") && !Object.hasOwn(clients, preset))
    clients[preset] = `${preset} · 来自待结算`;
  const allParties = grants.includes("OPS_ALL_PARTIES");
  const listed = Object.keys(clients).length > 0;
  // A failed preview remounts this form. An authorized customer entered by
  // number must stay visible, never silently become the first list entry.
  const [manual, choose] = useState(() => !!form.party && !Object.hasOwn(clients, form.party));
  const byNumber = allParties && (manual || !listed);
  const available = Object.fromEntries(
    Object.entries(titles).filter(([kind]) => canSelect(access, kind as w.Kind)),
  );
  const partyUpdate = (party: string) =>
    change({ ...clear(form.kind), party, operationId: form.operationId });
  const out = outbound(form.kind);
  const two = dual(form.kind);
  const bank = out && endpoint(directory, form.outgoing).bank;
  return (
    <>
      <div className="pay-fields">
        <Select
          label="登记类型"
          value={form.kind}
          options={available}
          edit={(kind) => change(clear(kind as w.Kind))}
        />
        {customer(form.kind) &&
          (!byNumber ? (
            <Select
              label="客户机构"
              options={clients}
              blank="选择客户"
              value={form.party}
              edit={partyUpdate}
            />
          ) : (
            <Text label="客户机构" value={form.party} edit={partyUpdate} />
          ))}
        {customer(form.kind) && allParties && listed && (
          <button
            type="button"
            className="ops-secondary"
            onClick={() => {
              change(clear(form.kind));
              choose(!manual);
            }}
          >
            {manual ? "从客户名单选择" : "按完整机构编号输入"}
          </button>
        )}
      </div>
      <div className="pay-id">
        <span>申请编号　{form.operationId || "出金请先生成申请编号"}</span>
        {!form.operationId && (
          <button
            className="ops-secondary"
            type="button"
            onClick={() => change({ ...form, operationId: crypto.randomUUID() })}
          >
            生成
          </button>
        )}
      </div>
      {form.kind === "BROKER_CLOSE" ? (
        <BrokerFields form={form} directory={directory} change={change} />
      ) : (
        <>
          <div className="book-rows">
            {out && (
              <PaymentLeg
                side="out"
                access={access}
                form={form}
                directory={directory}
                update={(outgoing) => change({ ...form, outgoing, fee: feeFields, proof: "" })}
              />
            )}
            {(!out || two) && (
              <PaymentLeg
                side="in"
                access={access}
                form={form}
                directory={directory}
                update={(incoming) => change({ ...form, incoming, fee: feeFields, proof: "" })}
              />
            )}
          </div>
          {two && <FeeFields form={form} directory={directory} change={change} />}
          {bank && (
            <Text
              label="查看依据编号"
              max={128}
              value={form.proof}
              edit={(proof) => change({ ...form, proof })}
            />
          )}
        </>
      )}
      <div className="pay-fields">
        <label>
          操作原因
          <textarea
            rows={2}
            autoComplete="off"
            maxLength={120}
            value={form.reason}
            onChange={(e) => change({ ...form, reason: e.target.value })}
          />
        </label>
        <label>
          备注（选填）
          <textarea
            rows={2}
            autoComplete="off"
            maxLength={500}
            value={form.memo}
            onChange={(e) => change({ ...form, memo: e.target.value })}
          />
        </label>
      </div>
      {bank && form.reason && !safeRegistryText(form.reason) && (
        <p className="ops-notice" role="alert" data-warn="true">
          请修改操作原因。核对银行账号时，原因不能含分隔的长数字、控制字符或首尾空格。
        </p>
      )}
      <p className="ops-muted">
        流水请填外部哈希或银行流水标识。来源和凭据请填内部别名。别名、原因和备注禁止连续 8
        位数字，不要填写账号原号或原文。
      </p>
    </>
  );
}
function Summary({ payment }: { payment: Payment }) {
  const { request, directory } = payment;
  return (
    <section className="book-row" aria-label="登记复核">
      <h3>
        {titles[request.kind]}　·　{request.party || "自有"}
      </h3>
      <p className="ops-muted">申请编号　{request.operationId}</p>
      {request.legs.map((leg) => {
        const recipient = directory.recipients.find((x) => x.id === leg.recipientId);
        return (
          <div key={leg.legId} className="pay-record">
            <b>
              {leg.legId === "in" ? "我方已收" : "我方已付"}　{money(leg.amount, leg.currency)}
            </b>
            <span>
              我方账户 {leg.externalId}　·　账本 {leg.ledgerKey}　·　{leg.channel}
            </span>
            <span>
              {recipient
                ? `收款方 ${recipient.id} · ${recipientLabel(recipient)}`
                : `来源 ${leg.source}`}
            </span>
            <span>凭据 {leg.proof}</span>
          </div>
        );
      })}
      {request.broker && (
        <Facts
          values={[
            ["经纪商", request.broker.externalId],
            ["币种对", request.broker.pair],
            ["数量", request.broker.quantity],
            ["价格", request.broker.price],
            ["损益", request.broker.pnl],
            ["费用", request.broker.fee],
          ]}
        />
      )}
      {request.fee && (
        <p>
          手续费扣款　{money(request.fee.amount, request.fee.currency)}　·　我方账户{" "}
          {request.fee.externalId}　·　账本 {request.fee.ledgerKey}
        </p>
      )}
      {payment.expiresAt && <p>银行收款账号已核对，原号已隐藏。本次授权仅限当前申请。</p>}
      <p>操作原因　{request.reason}</p>
      {request.memo && <p>备注　{request.memo}</p>}
    </section>
  );
}
function Review({
  desk,
  plan,
  payment,
  back,
}: {
  desk: Desk;
  plan: w.Preview;
  payment: Payment;
  back: () => void;
}) {
  const clock = useBusinessTime();
  const [confirmed, set] = useState(false);
  return (
    <>
      <h3>登记前复核　·　{clock.at(plan.asOf)}</h3>
      <Summary payment={payment} />
      {plan.netBefore && (
        <p className="book-net">
          未结净额　{plan.netBefore}　→　{plan.netAfter} {checked(plan.legs[0]).currency}
          　·　双向核销完成前，正式占用保留。
        </p>
      )}
      {plan.rate && (
        <p className="book-net">
          实际汇率　1 {checked(plan.legs[0]).currency} = {plan.rate}{" "}
          {checked(plan.legs[1]).currency}（不含手续费）
          <br />
          {plan.marketRate
            ? `市场参考　${plan.marketRate}　·　偏差阈值　${plan.thresholdBps} bp`
            : "市场参考与偏差阈值未知"}
        </p>
      )}
      {plan.entries.map((row, index) => (
        <div className="pay-record" key={JSON.stringify(plan.entries.slice(0, index + 1))}>
          <b>
            {row.side === "D" ? "借" : "贷"}　{money(row.amount, row.currency)}
          </b>
          <span>{categories[row.category]}</span>
          <span>{row.ledgerKey}</span>
        </div>
      ))}
      {plan.warnings.map((warning) => (
        <p key={warning} className="ops-notice" data-warn="true">
          {warnings[warning]}
        </p>
      ))}
      {plan.warnings.length > 0 && plan.canSubmit && (
        <label className="pay-agree">
          <input type="checkbox" checked={confirmed} onChange={(e) => set(e.target.checked)} />
          已核对全部警告
        </label>
      )}
      <div className="ops-actions">
        <button className="ops-secondary" type="button" onClick={back}>
          返回核对
        </button>
        {plan.canSubmit && (
          <button
            type="button"
            className="ops-primary"
            disabled={plan.warnings.length > 0 && !confirmed}
            onClick={() =>
              desk.submit({ kind: "move", payment, plan, confirmed }, payment.request.operationId)
            }
          >
            确认登记
          </button>
        )}
      </div>
    </>
  );
}
export function MovementEditor({ desk, directory, cancel }: Props) {
  const [form, change] = useState(() => initial(desk)),
    [state, set] = useState<"draft" | "busy" | "failed" | w.Preview>("draft"),
    [expired, expire] = useState(false);
  const controller = useRef<AbortController | null>(null);
  const { access, payment: verified } = desk;
  const expiresAt = verified?.expiresAt;
  useEffect(() => {
    if (!expiresAt) return;
    const timer = window.setTimeout(
      () => expire(true),
      Math.max(0, Date.parse(expiresAt) - Date.now()),
    );
    return () => window.clearTimeout(timer);
  }, [expiresAt]);
  useEffect(() => () => controller.current?.abort(), []);
  async function prepare(payment: Payment) {
    if (controller.current) return;
    const active = new AbortController();
    controller.current = active;
    set("busy");
    try {
      const next = await preview(access, payment, active.signal);
      if (next) set(next);
    } catch {
      if (!active.signal.aborted) set("failed");
    } finally {
      controller.current = null;
    }
  }
  const payment = verified ?? prepareDraft(form, directory, access);
  const reveal = !verified && outbound(form.kind) && endpoint(directory, form.outgoing).bank;
  if (expired)
    return (
      <aside role="alert" className="ops-notice live-read">
        银行核验授权已到期，不能提交。
        <button type="button" onClick={cancel} className="ops-secondary">
          返回登记列表
        </button>
      </aside>
    );
  if (state === "busy") return <p role="status">正在核对独立凭据、账户版本及往来净额…</p>;
  if (typeof state === "object")
    return <Review payment={checked(payment)} desk={desk} plan={state} back={() => set("draft")} />;
  return (
    <div className="pay-edit">
      {verified ? (
        <Summary payment={verified} />
      ) : (
        <Draft
          desk={desk}
          form={form}
          directory={directory}
          change={(next) => {
            change(next);
            set("draft");
          }}
        />
      )}
      {state === "failed" && (
        <p className="ops-notice" role="alert" data-warn="true">
          未能核对预览。请核实独立凭据、账户版本及网络，再重试预览。未发出登记请求。
        </p>
      )}
      <div className="ops-actions">
        {reveal ? (
          <button
            type="button"
            className="ops-primary"
            disabled={!payment || !validProof(form.proof) || !w.label(form.proof)}
            onClick={() =>
              desk.submit(
                { kind: "payee", payment: checked(payment), proof: form.proof },
                crypto.randomUUID(),
              )
            }
          >
            核对收款账号
          </button>
        ) : (
          <button
            type="button"
            className="ops-primary"
            disabled={!payment}
            onClick={() => prepare(checked(payment))}
          >
            预览登记
          </button>
        )}
      </div>
    </div>
  );
}
