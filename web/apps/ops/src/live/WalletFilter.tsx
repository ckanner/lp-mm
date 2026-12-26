import { validID } from "@lpmm/contracts/session";
import type { Access } from "@lpmm/session/identity";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { type ReactNode, useState } from "react";
import { type Clock, toUTC } from "./filterTime";

export type WalletFilters = {
  status: string;
  kind: string;
  search: string;
  from: string;
  until: string;
};
const none: WalletFilters = { status: "", kind: "", search: "", from: "", until: "" };
// A decision puts the page up anew. What somebody was looking for stays until he signs
// out. It is a status, a kind, two times and a number, and never a name.
const kept = new WeakMap<Access, Map<string, WalletFilters>>();

export function walletQuery(form: WalletFilters, clock: Clock) {
  const search = form.search.trim();
  if (search && !validID(search)) return;
  const query: Record<string, string> = {};
  if (form.status) query["status"] = form.status;
  if (form.kind) query["kind"] = form.kind;
  if (search) query["search"] = search;
  for (const field of ["from", "until"] as const) {
    if (!form[field]) continue;
    const stamp = toUTC(clock, form[field]);
    if (!stamp) return;
    query[field] = stamp;
  }
  if (query["from"] && query["until"] && query["from"] >= query["until"]) return;
  return query;
}

type Options = Readonly<Record<string, string>>;
export function WalletFilter({
  access,
  name,
  statuses,
  kinds,
  searchLabel,
  children,
}: {
  access: Access;
  name: "customers" | "recoveries";
  statuses: Options;
  kinds: Options;
  searchLabel: string;
  children: (query: Record<string, string>) => ReactNode;
}) {
  const clock = useBusinessTime();
  const [form, edit] = useState(() => kept.get(access)?.get(name) ?? none);
  const [active, apply] = useState({ query: form, version: 1 });
  const query = walletQuery(form, clock);
  function submit(next: WalletFilters) {
    kept.set(access, new Map(kept.get(access)).set(name, next));
    apply({ query: next, version: active.version + 1 });
  }
  const choose = (field: "status" | "kind", label: string, options: Options) => (
    <label>
      {label}
      <select
        value={form[field]}
        onChange={(event) => edit({ ...form, [field]: event.currentTarget.value })}
      >
        <option value="">全部</option>
        {Object.entries(options).map(([value, text]) => (
          <option key={value} value={value}>
            {text}
          </option>
        ))}
      </select>
    </label>
  );
  const time = (field: "from" | "until", label: string) => (
    <label>
      {label}
      <input
        type="datetime-local"
        value={form[field]}
        onChange={(event) => edit({ ...form, [field]: event.currentTarget.value })}
      />
    </label>
  );
  return (
    <>
      <form
        className="ops-audit-query"
        onSubmit={(event) => {
          event.preventDefault();
          if (query) submit(form);
        }}
      >
        {choose("status", "状态", statuses)}
        {choose("kind", "类型", kinds)}
        <label>
          {searchLabel}
          <input
            value={form.search}
            maxLength={64}
            autoComplete="off"
            onChange={(event) => edit({ ...form, search: event.currentTarget.value })}
          />
        </label>
        {time("from", "起始时间（包含）")}
        {time("until", "结束时间（不含）")}
        <div className="ops-actions">
          <button type="submit" className="ops-primary" disabled={!query}>
            查询
          </button>
          <button
            type="button"
            className="ops-secondary"
            onClick={() => {
              edit(none);
              submit(none);
            }}
          >
            清空筛选
          </button>
        </div>
        <p className="ops-muted">编号需完整匹配，姓名和邮箱不能搜索。时间按 {clock.zone} 解释。</p>
      </form>
      {!query ? (
        <p role="alert" className="ops-hint">
          请核对编号和起止时间。夏令时跳过或重复的分钟不可用。
        </p>
      ) : active.query !== form ? (
        <p role="status">筛选已更改，请点“查询”。</p>
      ) : (
        <div key={active.version}>{children(query)}</div>
      )}
    </>
  );
}
