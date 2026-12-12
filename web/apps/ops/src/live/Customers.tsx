import * as wire from "@lpmm/contracts/operations";
import { Facts } from "@lpmm/ui/Desk";
import { useState } from "react";
import { AuditLookup } from "./Catalogue";
import { distinct, Items, ReadTime } from "./Items";
import type { Desk } from "./navigation";
import { Confirm, Queue } from "./Remote";
import { managed } from "./transactions";

type Page = ReturnType<typeof wire.users>;
type Customer = Page["items"][number];
const roles = { customer: "客户交易", "platform-reader": "客户只读" };
const status = (active: boolean) => (active ? "已开通" : "已停用");
export function checkUsers(data: Page, party: string, operator: string) {
  wire.requireShape(data.items.every((row) => row.party === party && row.principal !== operator));
  distinct(data.items.map((row) => row.principal));
}

export function Customers({ desk }: { desk: Desk }) {
  const accounts = managed(desk.access);
  const [manual, choose] = useState("");
  const explicit = desk.pin && !desk.target;
  const party =
    desk.target || explicit
      ? accounts.find((row) => row.id === (desk.target || manual))
      : accounts[0];
  return (
    <>
      <div className="live-query live-party">
        <label>
          客户机构
          <select
            value={party?.id ?? ""}
            onChange={(event) =>
              explicit
                ? choose(event.currentTarget.value)
                : desk.open("users", event.currentTarget.value)
            }
          >
            {!party && <option value="">请选择有权管理的机构</option>}
            {accounts.map((row) => (
              <option key={row.id} value={row.id}>
                {row.name} · {row.id}
              </option>
            ))}
          </select>
        </label>
        <span>仅管理已绑定密码和动态口令的客户。初始凭据需由独立渠道交付。</span>
      </div>
      {!party && (
        <p className="ops-notice" role="status">
          {desk.pin
            ? `原用户名 ${desk.pin.id}。回执不能代选机构，请先核实归属。`
            : "原机构已不可用，请先核实授权。"}
        </p>
      )}
      {explicit && (
        <button className="ops-secondary" type="button" onClick={() => desk.open("users", manual)}>
          退出原号定位
        </button>
      )}
      {party && (
        <Queue
          key={party.id}
          path="/customer-users"
          access={desk.access}
          filter={{ party: party.id }}
          limit={50}
          decode={wire.users}
          check={(data) => checkUsers(data, party.id, desk.access.profile.principal)}
        >
          {(data) => (
            <>
              <ReadTime label="客户用户快照" asOf={data.asOf} />
              <Items
                title="机构用户"
                pin={desk.pin}
                initial={desk.pin?.id ?? ""}
                rows={data.items.map((row) => ({ ...row, id: row.principal }))}
                summary={(row) => (
                  <>
                    <span>
                      <b>{row.principal}</b>
                      <small>版本 {row.version}</small>
                    </span>
                    <span>
                      {roles[row.role]}
                      <strong>
                        {status(row.enabled)}
                        {row.locked && " · 已锁定"}
                      </strong>
                    </span>
                  </>
                )}
              >
                {(row) => <CustomerEditor row={row} desk={desk} />}
              </Items>
            </>
          )}
        </Queue>
      )}
      <AuditLookup context={desk} />
    </>
  );
}
function CustomerEditor({ row, desk }: { row: Customer; desk: Desk }) {
  const [role, change] = useState(row.role),
    [enabled, enable] = useState(row.enabled),
    [unlock, allow] = useState(false);
  const changed = role !== row.role || enabled !== row.enabled || unlock;
  const summary = [
    ["所属机构", row.party],
    ["客户用户名", row.principal],
    ["用户版本", row.version],
  ] as const;
  return (
    <>
      <div className="ops-heading">
        <h2>{row.principal}</h2>
        <span>版本 {row.version}</span>
      </div>
      <p className="ops-value">
        <span>{roles[row.role]}</span>
        <strong>
          {status(row.enabled)}
          {row.locked && " · 已锁定"}
        </strong>
      </p>
      <Facts
        values={[
          ["所属机构", row.party],
          ["登录锁定", row.locked ? "已锁定" : "未锁定"],
        ]}
      />
      <p className="ops-notice" data-warn="true">
        变更会使该客户的已有会话失效。客户只读仍可导出本机构的成交确认单。
      </p>
      <Confirm
        title="用户变更"
        canSubmit={changed}
        facts={[
          ...summary,
          ["角色", `${roles[row.role]} → ${roles[role]}`],
          ["使用状态", `${status(row.enabled)} → ${status(enabled)}`],
          ["登录锁定", unlock ? "解除锁定" : "保持不变"],
        ]}
        commit={(reason, operationId) =>
          desk.submit(
            {
              kind: "user",
              input: {
                party: row.party,
                principal: row.principal,
                expectedVersion: row.version,
                role,
                enabled,
                unlock,
                reason,
              },
            },
            operationId,
          )
        }
      >
        <label>
          客户角色
          <select
            value={role}
            onChange={(event) => change(event.currentTarget.value as Customer["role"])}
          >
            <option value="platform-reader">{roles["platform-reader"]}</option>
            <option value="customer">{roles.customer}</option>
          </select>
        </label>
        <label>
          使用状态
          <select
            value={enabled ? "enabled" : "disabled"}
            onChange={(event) => enable(event.currentTarget.value === "enabled")}
          >
            <option value="disabled">停用</option>
            <option value="enabled">开通</option>
          </select>
        </label>
        {row.locked && (
          <label className="live-unlock">
            <input
              type="checkbox"
              checked={unlock}
              onChange={(event) => allow(event.currentTarget.checked)}
            />
            解除登录锁定
          </label>
        )}
      </Confirm>
    </>
  );
}
