import { read, requireShape } from "@lpmm/contracts/operations";
import * as wire from "@lpmm/contracts/registry";
import type { Access } from "@lpmm/session/identity";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { type ReactNode, useContext, useEffect, useState } from "react";
import { distinct, ReadTime } from "./Items";
import type { Desk } from "./navigation";
import { Confirm, PendingWrite, useScopedText } from "./Remote";
import { checkCodes, validReference } from "./registry";
import { authorized } from "./transactions";

type Edit = (value: string) => void;
export function Text({
  label,
  value,
  edit,
  max = 64,
  secret = false,
}: {
  label: string;
  value: string;
  edit: Edit;
  max?: number;
  secret?: boolean;
}) {
  return (
    <label>
      {label}
      <input
        type={secret ? "password" : "text"}
        value={value}
        spellCheck={false}
        autoComplete={secret ? "new-password" : "off"}
        maxLength={max}
        onChange={(event) => edit(event.currentTarget.value)}
      />
    </label>
  );
}
export function Select<T extends string>({
  label,
  value,
  edit,
  options,
  blank,
}: {
  label: string;
  value: string;
  edit: (value: T) => void;
  options: Readonly<Record<T, string>>;
  blank?: string;
}) {
  return (
    <label>
      {label}
      <select value={value} onChange={(event) => edit(event.currentTarget.value as T)}>
        {blank && <option value="">{blank}</option>}
        {(Object.keys(options) as T[]).map((code) => (
          <option key={code} value={code}>
            {options[code]}
          </option>
        ))}
      </select>
    </label>
  );
}
export function choices(rows: readonly wire.Entry[]) {
  return Object.fromEntries(
    rows.map((row) => [row.code, row.name === row.code ? row.code : `${row.name} · ${row.code}`]),
  );
}
export const disableImpact = [
  "停用影响",
  "本法人当前交易配置将失效。重新核准前暂停新报价和新对冲，在途订单仍须核查。",
] as const;

export function Review({
  evidenceScope = "",
  title,
  valid,
  facts,
  send,
  children,
}: {
  title: string;
  evidenceScope?: string;
  valid: boolean;
  facts: readonly (readonly [string, string])[];
  send: (e: { proof: string; reason: string }, id: string) => void;
  children?: ReactNode;
}) {
  const [proof, set] = useScopedText(evidenceScope);
  return (
    <Confirm
      title={title}
      evidenceScope={evidenceScope}
      canSubmit={valid && validReference(proof)}
      facts={[...facts, ["核验依据", proof]]}
      checkReason={wire.safeRegistryText}
      commit={(reason, id) => send({ proof, reason }, id)}
    >
      {children}
      <Text label="核验依据编号" value={proof} edit={set} max={128} />
      <p className="ops-muted">请填写已核验的依据编号。原因和依据中请勿填写账号、密码或密钥。</p>
    </Confirm>
  );
}
export function ChangeLog({ desk, id }: { desk: Desk; id: string }) {
  return (
    authorized(desk.access, "AUDIT_READ") && (
      <button className="ops-secondary" type="button" onClick={() => desk.open("changes", id)}>
        查配置变更
      </button>
    )
  );
}
export function CanEdit({ enabled, children }: { enabled: boolean; children: ReactNode }) {
  const waiting = useContext(PendingWrite);
  return enabled && !waiting && children;
}

export async function activeCodes(access: Access, signal: AbortSignal) {
  const active: wire.Entry[] = [];
  const reads: string[] = [];
  const seen = new Set<string>();
  let cursor = "";
  do {
    const query = new URLSearchParams({ status: "ACTIVE", limit: "100" });
    if (cursor) query.set("cursor", cursor);
    const result = await access.request("/dictionaries", { signal, query });
    if (signal.aborted) return;
    requireShape(result.status === 200);
    const page = read(wire.dictionaries, result.body);
    checkCodes(page, access.profile.organization, { status: "ACTIVE" });
    requireShape(page.items.length <= 100);
    active.push(...page.items);
    reads.push(page.asOf);
    cursor = page.nextCursor;
    requireShape(!seen.has(cursor) && /^[!-~]{0,512}$/.test(cursor));
    seen.add(cursor);
  } while (cursor);
  distinct(active.map((row) => `${row.kind}:${row.code}`));
  return { entries: active, reads };
}
export function ActiveCodes({
  access,
  children,
}: {
  access: Access;
  children: (rows: readonly wire.Entry[]) => ReactNode;
}) {
  const [rows, set] = useState<{ entries: wire.Entry[]; reads: string[] } | "failed" | "loading">(
    "loading",
  );
  useEffect(() => {
    if (rows !== "loading") return;
    const controller = new AbortController(),
      { signal } = controller;
    activeCodes(access, signal)
      .then((data) => {
        if (data && !signal.aborted) set(data);
      })
      .catch(() => {
        if (!signal.aborted) set("failed");
      });
    return () => controller.abort();
  }, [access, rows]);
  if (rows === "loading") return <p role="status">正在核对可用的币种和渠道…</p>;
  if (rows === "failed")
    return (
      <aside role="alert" className="ops-notice live-read" data-warn="true">
        启用字典无法核实，请重新查询。
        <button type="button" className="ops-secondary" onClick={() => set("loading")}>
          重新读取字典
        </button>
      </aside>
    );
  return (
    <>
      <ReadTime label="启用字典读取" asOf={rows.reads} />
      {children(rows.entries)}
    </>
  );
}
export type RegistryProps = { desk: Desk; filter: Record<string, string> };
export function Stamp({ asOf, children }: { asOf: string; children: ReactNode }) {
  const { at } = useBusinessTime();
  return (
    <>
      <p className="ops-muted live-stamp">目录快照　{at(asOf)}</p>
      {children}
    </>
  );
}
