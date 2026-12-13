import { requireShape } from "@lpmm/contracts/operations";
import * as wire from "@lpmm/contracts/registry";
import { Facts } from "@lpmm/ui/Desk";
import { type ReactNode, useState } from "react";
import { Items, money } from "./Items";
import type { Desk } from "./navigation";
import {
  CanEdit,
  ChangeLog,
  choices,
  disableImpact,
  type RegistryProps,
  Review,
  Select,
  Stamp,
  Text,
} from "./RegistryControls";
import { Queue } from "./Remote";
import {
  checkExternals,
  fiat,
  kinds,
  ledgerKey,
  roles,
  titles,
  validAlias,
  validBank,
  validObjectId,
  whole,
  zeroBalance,
} from "./registry";
import { writable } from "./transactions";

export function Externals({
  desk,
  filter,
  missingBank,
}: RegistryProps & { missingBank?: ReactNode }) {
  const scope = desk.origin?.scope;
  const matches = (row: wire.External) => {
    if (scope?.code === "FIAT_BANK")
      return row.kind === "BANK" && row.accounts.some((item) => item.currency === scope.currency);
    if (scope?.code === "ACCOUNT_BINDING" && scope.venue) return row.provider === scope.venue;
    return true;
  };
  return (
    <Queue
      access={desk.access}
      path="/externals"
      filter={filter}
      limit={10}
      decode={wire.externals}
      check={(page) => {
        checkExternals(page, desk.access.profile.organization, filter);
        if (scope?.code === "FIAT_BANK") requireShape(page.asOf >= `${scope.asOf.slice(0, 23)}Z`);
        const venue = desk.origin?.venueRef;
        if (venue && desk.target) {
          requireShape(page.asOf >= venue.asOf.slice(0, 23) + "Z");
          requireShape(
            page.items.every(
              (row) =>
                row.id === venue.externalId &&
                row.provider === venue.venue &&
                row.accountAlias === venue.account &&
                row.kind === venue.kind &&
                row.version === venue.version,
            ),
          );
        }
      }}
    >
      {(page, firstPage) => {
        const rows = page.items.filter(matches);
        return (
          <Stamp asOf={page.asOf}>
            {scope && !desk.target && (
              <p className="ops-notice">
                诊断未指定账户编号，仅列本页符合条件的账户。未找到时请翻页或转人工核实。
              </p>
            )}
            {scope?.code === "FIAT_BANK" && (
              <>
                <p className="ops-notice">
                  请核对 {scope.currency}{" "}
                  收付款绑定。已有有效银行户时，请核实报价批准版是否覆盖该币种，无需重复开户。
                </p>
                {firstPage &&
                  !page.nextCursor &&
                  !filter.status &&
                  !filter.search &&
                  !filter.id &&
                  !rows.some((row) => row.status === "ACTIVE") &&
                  missingBank}
              </>
            )}
            <Items
              manual={!!scope}
              title="外部账户"
              initial={desk.target}
              pin={desk.pin}
              rows={rows}
              summary={(row) => (
                <>
                  <span>
                    <b>
                      {row.name} · {row.id}
                    </b>
                    <small>
                      {kinds[row.kind]} · {row.accountAlias}
                    </small>
                  </span>
                  <span>
                    {desk.access.profile.organization}
                    <strong>{titles[row.status]}</strong>
                  </span>
                </>
              )}
            >
              {(row) => <ExternalRecord desk={desk} row={row} />}
            </Items>
          </Stamp>
        );
      }}
    </Queue>
  );
}
function ExternalRecord({ desk, row }: { desk: Desk; row: wire.External }) {
  const manage =
    (!desk.origin?.scope || !!desk.target) && whole(desk.access) && row.status === "ACTIVE";
  const canReveal = manage && !!row.bank && writable(desk.access, "REGISTRY_READ", "BANK_REVEAL");
  const canDisable = manage && writable(desk.access, "REGISTRY_READ", "EXTERNAL_MANAGE");
  const [action, select] = useState<"REVEAL" | "DISABLE">(canReveal ? "REVEAL" : "DISABLE");
  const ready = row.accounts.every((account) => zeroBalance(account.balance));
  const facts = [
    ["外部账户编号", row.id],
    ["原版本", row.version],
    ["标识", row.accountAlias],
    ["渠道", row.provider],
  ] as const;
  return (
    <>
      <div className="ops-heading">
        <h2>{row.name}</h2>
        <span>
          {titles[row.status]} · 版本 {row.version}
        </span>
      </div>
      <Facts
        values={[
          ["法人", desk.access.profile.organization],
          ["账户类型", kinds[row.kind]],
          ...facts,
        ]}
      />
      {row.bank && (
        <Facts
          values={[
            ["户名", row.bank.holder],
            ["银行", row.bank.bankName],
            ["地区", row.bank.region],
            ["银行账号", `•••• ${row.bank.last4}`],
          ]}
        />
      )}
      <ChangeLog desk={desk} id={row.id} />
      <h3 className="registry-heading">绑定账本与余额</h3>
      <ul className="registry-balances">
        {row.accounts.map((item) => (
          <li key={ledgerKey(item)}>
            <span>
              {roles[item.role]}
              <small>{item.ledgerKey}</small>
            </span>
            <strong>{money(item.balance, item.currency)}</strong>
          </li>
        ))}
      </ul>
      <CanEdit enabled={canReveal || canDisable}>
        {canReveal && canDisable && (
          <Select<"REVEAL" | "DISABLE">
            label="账户操作"
            value={action}
            options={{ REVEAL: "查看完整银行账号", DISABLE: "停用外部账户" }}
            edit={select}
          />
        )}
        {action === "REVEAL" ? (
          <Review
            key="reveal"
            title="查看完整银行账号"
            valid
            facts={facts}
            send={(e, id) =>
              desk.submit(
                {
                  kind: "registry",
                  page: "externals",
                  row,
                  input: {
                    ...e,
                    action,
                    id: row.id,
                    target: "EXTERNAL",
                    expectedVersion: row.version,
                  },
                },
                id,
              )
            }
          >
            <p className="ops-muted">账号仅在本次核验通过后显示一次。切换页面会隐藏账号。</p>
          </Review>
        ) : ready ? (
          <Review
            key="disable"
            title="停用外部账户"
            valid
            facts={[...facts, ["同步停用", `${row.accounts.length} 个绑定账本账户`], disableImpact]}
            send={(e, id) =>
              desk.submit(
                {
                  kind: "registry",
                  page: "externals",
                  row,
                  input: { ...e, action, id: row.id, expectedVersion: row.version },
                },
                id,
              )
            }
          >
            <p className="ops-notice" data-warn="true">
              停用前系统将复核余额、在途订单和未完成的审批。绑定账本将一起停用。
            </p>
          </Review>
        ) : (
          <p className="ops-notice" data-warn="true">
            绑定账本还有余额，不能停用。
          </p>
        )}
      </CanEdit>
    </>
  );
}

export const blankBank = { holder: "", number: "", region: "", bankName: "" };
export function BankForm({ bank, change }: { bank: wire.Bank; change: (bank: wire.Bank) => void }) {
  return (
    <>
      <Text
        label="户名"
        value={bank.holder}
        edit={(holder) => change({ ...bank, holder })}
        max={120}
      />
      <Text
        label="银行名称"
        value={bank.bankName}
        edit={(bankName) => change({ ...bank, bankName })}
        max={120}
      />
      <Text
        label="国家或地区（两位大写字母）"
        value={bank.region}
        edit={(region) => change({ ...bank, region })}
        max={2}
      />
      <Text
        label="银行账号（8 至 34 位数字）"
        value={bank.number}
        edit={(number) => change({ ...bank, number })}
        secret
        max={34}
      />
    </>
  );
}
export function bankFacts(bank: wire.Bank) {
  return [
    ["户名", bank.holder],
    ["银行", bank.bankName],
    ["地区", bank.region],
    ["账号尾号", bank.number.slice(-4)],
  ] as const;
}
export function NewExternal({ desk, codes }: { desk: Desk; codes: readonly wire.Entry[] }) {
  const [kind, select] = useState<wire.External["kind"]>(
    desk.origin?.scope?.code === "FIAT_BANK" ? "BANK" : "CEX",
  );
  const [id, identify] = useState(""),
    [name, rename] = useState(""),
    [alias, set] = useState(""),
    [provider, choose] = useState("");
  const [bank, edit] = useState<wire.Bank>(blankBank);
  const [assets, list] = useState<string[]>([]);
  const banking = kind === "BANK";
  const providers = choices(
    codes.filter((row) => (banking ? row.channelType === "BANK" : row.kind === "VENUE")),
  );
  const available = codes.filter(
    (row) => row.kind === "CURRENCY" && (!banking || fiat.has(row.code)),
  );
  const valid =
    validObjectId(id) &&
    wire.safeRegistryText(name) &&
    validAlias(alias, banking) &&
    Object.hasOwn(providers, provider) &&
    assets.length > 0 &&
    assets.length <= 32 &&
    (!banking || validBank(bank));
  return (
    <Review
      key={kind}
      title="新增外部账户"
      valid={valid}
      facts={[
        ["外部账户编号", id],
        ["类型", kinds[kind]],
        ["名称", name],
        ["渠道", provider],
        ["外部标识", alias],
        ["绑定币种", assets.join(" · ")],
        ...(banking ? bankFacts(bank) : []),
      ]}
      send={(e, key) =>
        desk.submit(
          {
            kind: "registry",
            page: "externals",
            input: {
              ...e,
              action: "CREATE",
              id,
              kind,
              name,
              provider,
              accountAlias: alias,
              assets,
              expectedVersion: "0",
              ...(banking ? { bank } : {}),
            },
          },
          key,
        )
      }
    >
      <Select
        label="外部账户类型"
        value={kind}
        options={kinds}
        edit={(value) => {
          select(value);
          edit(blankBank);
          choose("");
          list([]);
          set("");
          identify("");
          rename("");
        }}
      />
      <Text label="外部账户编号" value={id} edit={identify} />
      <Text label="名称" value={name} edit={rename} max={120} />
      <Select
        label={banking ? "银行通道" : "场所"}
        value={provider}
        options={providers}
        blank="选择已启用项"
        edit={choose}
      />
      <Text label="外部标识（非敏感别名）" value={alias} edit={set} />
      {banking && (
        <p className="ops-muted">
          仅在银行账号栏填写账号。名称、银行标识和操作原因不可含连续或分隔的 8 位及以上数字。
        </p>
      )}
      <fieldset className="registry-assets">
        <legend>绑定币种（最多 32 种）</legend>
        {available.map(({ code }) => (
          <label key={code}>
            <input
              type="checkbox"
              checked={assets.includes(code)}
              onChange={(event) =>
                list(
                  event.currentTarget.checked
                    ? [...assets, code]
                    : assets.filter((asset) => asset !== code),
                )
              }
            />
            {code}
          </label>
        ))}
        {!available.length && <p>暂无适用币种，请先启用字典项。</p>}
      </fieldset>
      {banking && <BankForm bank={bank} change={edit} />}
    </Review>
  );
}
