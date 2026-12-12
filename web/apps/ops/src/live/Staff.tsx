import * as wire from "@lpmm/contracts/operations";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useState } from "react";
import { distinct, Items } from "./Items";
import type { Desk } from "./navigation";
import { Confirm, Queue } from "./Remote";
import { authorized, canManageStaff, type StaffMember } from "./transactions";

const roles = { operator: "运营操作", "ops-reader": "内部只读", dealer: "交易员" };
const status = (enabled: boolean) => (enabled ? "开通" : "停用");
export function checkStaff(page: ReturnType<typeof wire.staff>) {
  distinct(page.items.map((row) => row.principal));
  wire.requireShape(page.items.every((row) => !row.tradingLead || row.role === "operator"));
}

export function Staff({ desk }: { desk: Desk }) {
  const { at } = useBusinessTime();
  return (
    <Queue
      path="/staff"
      access={desk.access}
      decode={wire.staff}
      limit={50}
      filter={{}}
      check={checkStaff}
    >
      {(page) => (
        <>
          <p className="ops-muted live-stamp">内部人员快照　{at(page.asOf)}</p>
          {desk.target && !page.items.some((row) => row.principal === desk.target) && (
            <p className="ops-notice" data-warn="true">
              本页未包含原操作对象，请核对人员编号再操作。
            </p>
          )}
          <Items
            title="内部人员"
            rows={page.items.map((row) => ({ ...row, id: row.principal }))}
            initial={desk.target}
            summary={(row) => (
              <>
                <span>
                  <b>{row.principal}</b>
                  <small>{roles[row.role]}</small>
                </span>
                <span>
                  版本 {row.version}
                  <strong>
                    {status(row.enabled)}
                    {row.locked && " · 已锁定"}
                  </strong>
                </span>
              </>
            )}
          >
            {({ id: _id, ...row }) => <Member row={row} desk={desk} />}
          </Items>
        </>
      )}
    </Queue>
  );
}

function Member({ desk, row }: { desk: Desk; row: StaffMember }) {
  const [role, change] = useState(row.role),
    [enabled, enable] = useState(row.enabled),
    [unlock, allow] = useState(false);
  const dealer = row.role === "dealer";
  return (
    <>
      <div className="ops-heading">
        <h2>{row.principal}</h2>
        <span>版本 {row.version}</span>
      </div>
      <p className="ops-value">
        <span>{dealer ? "交易平台" : "内网运营"}</span>
        <strong>{roles[row.role]}</strong>
      </p>
      <Facts
        values={[
          ["使用状态", status(row.enabled)],
          ["登录锁定", row.locked ? "已锁定" : "未锁定"],
          ["交易台负责人", row.tradingLead ? "是" : "否"],
        ]}
      />
      {authorized(desk.access, "AUDIT_READ") && (
        <button
          type="button"
          className="ops-secondary"
          onClick={() => desk.open("actions", row.principal)}
        >
          查该人员的变更记录
        </button>
      )}
      {canManageStaff(desk.access, row) ? (
        <Confirm
          title="人员变更"
          canSubmit={role !== row.role || enabled !== row.enabled || unlock}
          facts={[
            ["人员编号", row.principal],
            ["原版本", row.version],
            ["岗位", `${roles[row.role]} → ${roles[role]}`],
            ["业务授权", role === row.role ? "保持不变" : "收回原授权，须重新授权"],
            ["使用状态", `${status(row.enabled)} → ${status(enabled)}`],
            ["登录锁定", unlock ? "解除锁定" : "保持不变"],
          ]}
          commit={(reason, operationId) =>
            desk.submit(
              {
                kind: "staff",
                current: row,
                input: {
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
          <p className="ops-muted">
            {dealer ? "交易员只可启停或解锁。" : "变更岗位会收回原业务授权，须另行授权。"}
            登录凭据由独立渠道管理。
          </p>
          {!dealer && (
            <label>
              内部角色
              <select
                value={role}
                onChange={(event) => change(event.currentTarget.value as StaffMember["role"])}
              >
                <option value="ops-reader">{roles["ops-reader"]}</option>
                <option value="operator">{roles.operator}</option>
              </select>
            </label>
          )}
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
      ) : (
        <p className="ops-muted">仅可查看此人员。本人、负责人和受保护账号不能在这里变更。</p>
      )}
    </>
  );
}
