import { requireShape } from "@lpmm/contracts/operations";
import * as wire from "@lpmm/contracts/registry";
import { Facts } from "@lpmm/ui/Desk";
import { useState } from "react";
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
import { Queue, Remote } from "./Remote";
import {
  checkAccounts,
  checkCategory,
  ledgerKey,
  roles,
  sameDimensions,
  titles,
  validDimensions,
  whole,
  zeroBalance,
} from "./registry";
import { writable } from "./transactions";

export function dimensions(row: wire.Dimensions) {
  const { owner, role, subaccount, currency } = row;
  return { role, owner, subaccount, currency };
}
export function Accounts({ desk, filter }: RegistryProps) {
  return (
    <>
      <p className="ops-muted live-stamp">
        类别决定记账用途。账户由主体或渠道、子账户和币种共同定位，同一账本键可跨币种使用。
        后台变更记录仅包含后台提交的操作。导入开户请按原始开户凭据核查。
      </p>
      <Queue
        access={desk.access}
        path="/accounts"
        filter={filter}
        limit={50}
        decode={wire.accounts}
        check={(page) => checkAccounts(page, desk.access.profile.organization, filter)}
      >
        {(page) => (
          <Stamp asOf={page.asOf}>
            <Items
              title="账本账户"
              initial={desk.target}
              pin={desk.pin}
              rows={page.items.map((row) => ({ id: ledgerKey(row), ...row }))}
              summary={(row) => (
                <>
                  <span>
                    <b>{row.name}</b>
                    <small>
                      {roles[row.role]} · {row.owner}
                    </small>
                    {row.role === "BANK" && (
                      <small>
                        外部账户 {row.externalId || "无"} · 账本键 {row.ledgerKey}
                      </small>
                    )}
                  </span>
                  <span>
                    {titles[row.status]}
                    <strong>{money(row.balance, row.currency)}</strong>
                  </span>
                </>
              )}
            >
              {(row) => (
                <>
                  <div className="ops-heading">
                    <h2>{row.name}</h2>
                    <span>
                      {titles[row.status]} · 版本 {row.version}
                    </span>
                  </div>
                  <p className="ops-value">
                    <span>余额</span>
                    <strong>{money(row.balance, row.currency)}</strong>
                  </p>
                  <Facts
                    values={[
                      ["账本键", row.ledgerKey],
                      ["类别", roles[row.role]],
                      ["法人", desk.access.profile.organization],
                      ["归属或渠道", row.owner],
                      ["子账户", row.subaccount],
                      ["外部账户", row.externalId || "无"],
                    ]}
                  />
                  <ChangeLog desk={desk} id={row.id} />
                  <CanEdit
                    enabled={
                      row.status === "ACTIVE" &&
                      validDimensions(desk.access, row) &&
                      writable(desk.access, "REGISTRY_READ", "ACCOUNT_MANAGE")
                    }
                  >
                    {zeroBalance(row.balance) ? (
                      <Review
                        title="停用账本账户"
                        valid
                        facts={[
                          ["账户名", row.name],
                          ["账本键", row.ledgerKey],
                          ["原版本", row.version],
                          ["余额", money(row.balance, row.currency)],
                          [
                            "停用条件",
                            "余额为零仍须核对开户记录、交易配置和未清义务。仍在使用的账户不能停用。",
                          ],
                          disableImpact,
                        ]}
                        send={(e, id) =>
                          desk.submit(
                            {
                              kind: "registry",
                              page: "accounts",
                              row,
                              input: {
                                ...dimensions(row),
                                ...e,
                                action: "DISABLE",
                                expectedVersion: row.version,
                              },
                            },
                            id,
                          )
                        }
                      />
                    ) : (
                      <p className="ops-notice" data-warn="true">
                        账户还有余额，不能停用。
                      </p>
                    )}
                  </CanEdit>
                </>
              )}
            </Items>
          </Stamp>
        )}
      </Queue>
    </>
  );
}
const owned = { TRADING: roles.TRADING, FEE: roles.FEE, EQUITY: roles.EQUITY };
const clients = { CLIENT: roles.CLIENT };
export function NewAccount({ desk, codes }: { desk: Desk; codes: readonly wire.Entry[] }) {
  const global = whole(desk.access);
  const [role, choose] = useState<wire.Dimensions["role"]>(global ? "TRADING" : "CLIENT");
  const [party, select] = useState(""),
    [subaccount, set] = useState(""),
    [currency, switchTo] = useState("");
  const [preview, request] = useState<wire.Dimensions>();
  const client = role === "CLIENT",
    owner = client ? party : desk.access.profile.organization;
  const draft = { role, owner, subaccount, currency };
  const parties = Object.fromEntries(
    desk.access.profile.accounts.filter((a) => !a.internal).map((a) => [a.id, a.name]),
  );
  const currencies = choices(codes.filter((row) => row.kind === "CURRENCY"));
  const valid = validDimensions(desk.access, draft) && Object.hasOwn(currencies, currency);
  const cancel = () => request(undefined);
  return (
    <>
      <div className="registry-fields">
        <Select
          label="账户类别"
          value={role}
          options={global ? { ...owned, ...clients } : clients}
          edit={(value) => {
            cancel();
            choose(value);
            set("");
            select("");
          }}
        />
        {client ? (
          <>
            {global ? (
              <Text
                label="客户机构编号"
                value={party}
                edit={(value) => {
                  cancel();
                  select(value);
                }}
              />
            ) : (
              <Select
                label="客户机构"
                value={party}
                options={parties}
                blank="选择授权机构"
                edit={(value) => {
                  cancel();
                  select(value);
                }}
              />
            )}
            <Select
              label="子账户"
              value={subaccount}
              edit={(value) => {
                cancel();
                set(value);
              }}
              options={{ SETTLEMENT: "结算", UNALLOCATED: "待分配" }}
              blank="选择用途"
            />
          </>
        ) : (
          <Text
            label="子账户"
            value={subaccount}
            edit={(value) => {
              cancel();
              set(value);
            }}
            max={128}
          />
        )}
        <Select
          label="币种"
          value={currency}
          edit={(value) => {
            cancel();
            switchTo(value);
          }}
          options={currencies}
          blank="选择启用的币种"
        />
        <button
          type="button"
          className="ops-secondary"
          disabled={!valid || !!preview}
          onClick={() => request(draft)}
        >
          预览账户名
        </button>
      </div>
      {preview && (
        <Remote
          access={desk.access}
          path="/accounts/preview"
          query={new URLSearchParams(preview).toString()}
          decode={wire.preview}
          check={(row) => {
            checkCategory(row);
            requireShape(sameDimensions(row, preview));
          }}
        >
          {(row) => (
            <>
              <p className="ops-value">
                <span>系统生成的账户名</span>
                <strong>{row.name}</strong>
              </p>
              <Review
                title="新增账本账户"
                valid={valid}
                facts={[
                  ["账户名", row.name],
                  ["账本键", row.ledgerKey],
                  ["归属", row.owner],
                  ["币种", row.currency],
                ]}
                send={(e, id) =>
                  desk.submit(
                    {
                      kind: "registry",
                      page: "accounts",
                      row,
                      input: { ...preview, ...e, action: "CREATE", expectedVersion: "0" },
                    },
                    id,
                  )
                }
              />
            </>
          )}
        </Remote>
      )}
    </>
  );
}
