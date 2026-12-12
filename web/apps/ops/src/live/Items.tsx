import { ref, requireShape } from "@lpmm/contracts/operations";
import { grouped, units } from "@lpmm/ui/Amount";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { type ReactNode, useState } from "react";

export function ReadTime({ label, asOf }: { label: string; asOf: string | readonly string[] }) {
  const { at } = useBusinessTime();
  // All page stamps have a strict UTC millisecond format. A range calls out separate reads.
  const [start, ...others] = typeof asOf === "string" ? [asOf] : [...new Set(asOf)].sort();
  requireShape(start !== undefined);
  const end = others.at(-1);
  return (
    <p className="ops-muted live-stamp">
      {label}　<time dateTime={start}>{at(start)}</time>
      {end && (
        <>
          {" "}
          至 <time dateTime={end}>{at(end)}</time>
        </>
      )}
    </p>
  );
}

export function distinct(ids: readonly string[]) {
  requireShape(new Set(ids).size === ids.length);
}
export function exact(value: string, scale: number) {
  const n = units(value, scale);
  requireShape(n !== undefined);
  return n;
}
export function money(value: string, asset: string) {
  return `${grouped(value)} ${asset}`.trim();
}
export function validProof(value: string) {
  try {
    ref(value);
    return true;
  } catch {
    return false;
  }
}
export function MissingTarget({ id }: { id: string }) {
  return (
    <p className="ops-notice" data-warn="true" role="status">
      本页未包含原操作对象 {id}，请翻页查找或人工核实编号和授权。
    </p>
  );
}
export type Pin = { id: string; version: string };
// A receipt's audit.version belongs to that resource only, not the configuration page.
export function requireCurrent(
  rows: readonly { resourceId: string; version: string }[],
  pin?: Pin,
) {
  if (pin)
    requireShape(
      rows.every((row) => row.resourceId !== pin.id || BigInt(row.version) >= BigInt(pin.version)),
    );
}
export function Items<Row extends { id: string; version?: string }>({
  rows,
  title,
  initial = "",
  pin,
  manual = false,
  summary,
  children,
}: {
  rows: readonly Row[];
  title: string;
  initial?: string;
  pin?: Pin | undefined;
  manual?: boolean;
  summary: (row: Row) => ReactNode;
  children: (row: Row) => ReactNode;
}) {
  const [id, select] = useState(initial);
  const item = id ? rows.find((row) => row.id === id) : manual ? undefined : rows[0];
  if (!rows.length)
    return id ? <MissingTarget id={id} /> : <p className="ops-detail">暂无可见的{title}。</p>;
  return (
    <div className="ops-grid">
      <section className="ops-directory" aria-label={title}>
        <div className="ops-heading">
          <h2>{title}</h2>
          <span>{rows.length} 项</span>
        </div>
        {rows.map((row) => (
          <button
            type="button"
            key={row.id}
            aria-pressed={row === item}
            onClick={() => select(row.id)}
          >
            {summary(row)}
          </button>
        ))}
      </section>
      {!item ? (
        id ? (
          <MissingTarget id={id} />
        ) : (
          <p className="ops-detail" role="status">
            请核实完整编号后，选择需查看的对象。
          </p>
        )
      ) : pin?.id === item.id && BigInt(item.version ?? "0") < BigInt(pin.version) ? (
        <p className="ops-notice" role="alert">
          读取版本早于回执，请重新核实原操作对象 {item.id}。
        </p>
      ) : (
        <section className="ops-detail" aria-label={`${title}详情`} key={item.id}>
          {children(item)}
        </section>
      )}
    </div>
  );
}
