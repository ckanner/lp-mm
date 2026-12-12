import { balances } from "@lpmm/contracts/books";
import { requireShape } from "@lpmm/contracts/operations";
import type { External, Recipient } from "@lpmm/contracts/registry";
import type { Access } from "@lpmm/session/identity";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { bookAccess, checkBalances } from "./books";
import { money, ReadTime } from "./Items";
import { blank, currencies, endpoint, type Form, type Part, wallets } from "./movementDraft";
import { netAfter } from "./movementPlan";
import { type Directory, payees, precision, validAmount } from "./movements";
import { choices, Select, Text } from "./RegistryControls";
import { Remote } from "./Remote";

export function recipientLabel(row: Recipient) {
  return row.bank
    ? `${row.bank.holder} · ${row.bank.bankName} · •••• ${row.bank.last4}`
    : `${row.network} · ${row.address}`;
}
export function names(rows: readonly External[]) {
  return Object.fromEntries(rows.map((e) => [e.id, `${e.name} · ${e.id}`]));
}
function Net({
  access,
  party,
  part,
  side,
}: {
  access: Access;
  party: string;
  part: Part;
  side: string;
}) {
  const clock = useBusinessTime();
  if (!bookAccess(access, "BALANCE_READ"))
    return <p className="ops-muted">预览时仅核对本笔客户往来净额。</p>;
  const query = { tab: "settlement", party, currency: part.currency };
  return (
    <Remote
      access={access}
      path="/balances"
      query={new URLSearchParams(query).toString()}
      decode={balances}
      check={(data) => {
        checkBalances(data, query, access, clock);
        requireShape(!data.nextCursor && data.items.length <= 1);
      }}
    >
      {(data) => {
        const net = data.items[0]?.amount;
        return (
          <>
            <ReadTime label="净额快照" asOf={data.asOf} />
            <p className="book-net">
              当前未结净额　{net ? money(net, part.currency) : "无待结"}　·　登记后试算　
              {validAmount(part.amount, part.currency, side)
                ? money(netAfter(net ?? "0", part.amount), part.currency)
                : "待填金额"}
            </p>
          </>
        );
      }}
    </Remote>
  );
}
export function PaymentLeg({
  form,
  side,
  update,
  access,
  directory,
}: {
  form: Form;
  side: "in" | "out";
  update: (value: Part) => void;
  access: Access;
  directory: Directory;
}) {
  const isOut = side === "out",
    title = isOut ? "付款" : "收款";
  const { party, kind } = form;
  const part = isOut ? form.outgoing : form.incoming;
  const { account, bank, channel, supported } = endpoint(directory, part);
  const assets = currencies(directory, account);
  const ready =
    !!part.currency && !!channel && (!["RECEIPT", "DELIVERY", "DEPOSIT"].includes(kind) || !!party);
  const targets = payees(directory, party, part.currency, channel);
  const selected = targets.find((x) => x.id === part.recipient);
  const choicesById = Object.fromEntries(
    targets.map((x) => [x.id, `${x.id} · ${recipientLabel(x)}`]),
  );
  const value = (key: keyof Part) => (text: string) => update({ ...part, [key]: text });
  const accounts = wallets(directory, kind, isOut, access);
  return (
    <section className="book-row pay-card">
      <h3>
        {title}　
        <span className="ops-muted">{isOut ? "我方已付，填负数" : "我方已收，填正数"}</span>
      </h3>
      <div className="pay-fields">
        <Select
          label={`${title}账户`}
          options={names(accounts)}
          value={part.account}
          blank="选择我方账户"
          edit={(id) => {
            const row = accounts.find((x) => x.id === id);
            const retain =
              !part.account && currencies(directory, row).some((x) => x.code === part.currency);
            update({
              ...blank,
              account: id,
              ...(retain ? { currency: part.currency, amount: part.amount } : {}),
            });
          }}
        />
        <Select
          label={`${title}币种`}
          options={choices(assets)}
          value={part.currency}
          blank="选择币种"
          edit={(currency) => update({ ...blank, account: part.account, currency })}
        />
        {account && !bank && (
          <Select
            label={`${title}网络`}
            options={choices(supported)}
            value={part.network}
            blank="选择网络"
            edit={(network) =>
              update({ ...blank, account: part.account, currency: part.currency, network })
            }
          />
        )}
        <Text label={`${title}金额`} edit={value("amount")} value={part.amount} max={40} />
        {isOut ? (
          ready && (
            <Select
              label="收款方"
              options={choicesById}
              blank={targets.length ? "选择已启用的白名单" : "无匹配的白名单"}
              value={part.recipient}
              edit={value("recipient")}
            />
          )
        ) : (
          <Text label="来源编号" edit={value("source")} value={part.source} />
        )}
        <Text label={`${title}流水号`} value={part.reference} edit={value("reference")} max={128} />
        <Text label={`${title}凭据编号`} value={part.proof} edit={value("proof")} />
      </div>
      {!accounts.length && <p className="ops-hint">暂无符合登记类型及权限的外部账户。</p>}
      {part.amount && part.currency && !validAmount(part.amount, part.currency, side) && (
        <p role="alert" className="ops-hint">
          金额须为{isOut ? "负数" : "正数"}，{part.currency} 最多 {precision(part.currency)}{" "}
          位小数。
        </p>
      )}
      {account && (
        <p className="ops-muted">
          {bank ? `银行 · ${channel}` : "链上请填 64 位十六进制交易哈希，允许 0x 前缀。"}
        </p>
      )}
      {selected && <p className="book-net">已选收款方　{recipientLabel(selected)}</p>}
      {party && part.currency && (kind === "RECEIPT" || kind === "DELIVERY") && (
        <Net access={access} party={party} part={part} side={side} />
      )}
    </section>
  );
}
