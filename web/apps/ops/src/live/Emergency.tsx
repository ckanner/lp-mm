import type { Access } from "@lpmm/session/identity";
import { createContext, type ReactNode, useEffect, useMemo, useRef, useState } from "react";
import { lead, policyAccess } from "./policy";
import { Confirm } from "./Remote";
import { type Outcome, transactions } from "./transactions";

export const Interlock = createContext({ blocked: false, minimum: "0" });

type Props = { access: Access; children: ReactNode };
export function Emergency({ access, children }: Props) {
  if (!policyAccess(access) || access.profile.role !== "operator") return children;
  return <Station access={access}>{children}</Station>;
}
function retained(service: ReturnType<typeof transactions>): Outcome | "damaged" | undefined {
  try {
    const pointer = service.current();
    return pointer ? { kind: "unknown", pointer } : undefined;
  } catch {
    return "damaged";
  }
}
// The ordinary write may never return. Stop requests use an independent
// pointer and remain reachable while a regular form is locked or resolving.
function Station({ access, children }: Props) {
  const [minimum, stamp] = useState("0");
  const service = useMemo(() => transactions(access, "controls", minimum), [access, minimum]);
  const [outcome, show] = useState(() => retained(service));
  const [busy, lock] = useState(false),
    [editing, edit] = useState(false);
  const inFlight = useRef<AbortController | null>(null);
  // Only for sending it again. It is part of the original and is not stored in the browser.
  const said = useRef<{ id: string; reason: string } | null>(null);
  useEffect(() => () => inFlight.current?.abort(), []);
  const permitted = lead(access, "HALT");
  async function request(reason?: string, id?: string) {
    if (inFlight.current) return;
    const controller = new AbortController();
    inFlight.current = controller;
    edit(false);
    lock(true);
    try {
      const result = await (reason
        ? service.submit({ kind: "halt", input: { reason } }, id)
        : service.inspect(controller.signal));
      if (controller.signal.aborted) return;
      // Whatever was refused leaves the one before it, which can still be sent again.
      if (reason && result.pointer.operationId === id) said.current = { id, reason };
      if (result.kind === "saved" && result.controlVersion) stamp(result.controlVersion);
      show(result);
    } catch {
      show("damaged");
    } finally {
      lock(false);
      inFlight.current = null;
    }
  }
  const unknown = outcome !== "damaged" && outcome?.kind === "unknown";
  const original = said.current;
  const blocked = busy || outcome === "damaged" || unknown;
  return (
    <Interlock value={{ blocked, minimum }}>
      {(permitted || outcome) && (
        <aside className="ops-width policy-emergency" aria-label="停发控制">
          {busy ? (
            <p role="status">正在核实停发指令，发送端状态待确认。</p>
          ) : outcome === "damaged" ? (
            <p role="alert">无法核实停发原指令，请立即通过独立渠道核实发送端和授权记录。</p>
          ) : (
            <>
              <div className="ops-heading">
                {unknown ? (
                  <p role="alert">
                    停发结果未知，发出后 60
                    秒内仍可能生效，请按尚未停发处理，发送端状态待确认。原申请{" "}
                    {outcome.pointer.operationId}
                    {outcome.note && `　${outcome.note}`}
                    {outcome.declined &&
                      `请立即${original ? "以原编号重发" : "查原停发指令"}或联系他人急停。`}
                  </p>
                ) : outcome ? (
                  <p role={outcome.kind === "saved" ? "status" : "alert"}>
                    {outcome.kind === "saved"
                      ? `停发指令已记入控制版本 ${minimum}，请逐个核实发送端。`
                      : outcome.message}
                    　申请 {outcome.pointer.operationId}
                  </p>
                ) : (
                  <p>紧急停发会阻止新的外部发送，原外单仍须逐笔核实。</p>
                )}
                {unknown && (
                  <button type="button" className="ops-secondary" onClick={() => request()}>
                    查原停发指令
                  </button>
                )}
                {unknown && permitted && original && (
                  <button
                    type="button"
                    className="ops-secondary"
                    onClick={() => request(original.reason, original.id)}
                  >
                    以原编号重发
                  </button>
                )}
                {permitted && (
                  <button type="button" className="policy-danger" onClick={() => edit(!editing)}>
                    {editing ? "取消停发操作" : unknown ? "重新急停" : "紧急停发"}
                  </button>
                )}
              </div>
              {editing && (
                <Confirm
                  title="紧急停发"
                  canSubmit
                  facts={[
                    ["法人", access.profile.organization],
                    ["影响范围", "全部发送端 · 不撤销已发出的委托"],
                  ]}
                  commit={request}
                >
                  <p>请说明停发原因。请勿填写账号、密码或密钥。</p>
                </Confirm>
              )}
            </>
          )}
        </aside>
      )}
      {children}
    </Interlock>
  );
}
