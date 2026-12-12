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
export function Items<Row extends { id: string }>({
  rows,
  title,
  initial = "",
  summary,
  children,
}: {
  rows: readonly Row[];
  title: string;
  initial?: string;
  summary: (row: Row) => ReactNode;
  children: (row: Row) => ReactNode;
}) {
  const [id, select] = useState(initial);
  const item = rows.find((row) => row.id === id) ?? rows[0];
  if (!item) return <p className="ops-detail">暂无可见的{title}。</p>;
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
      <section className="ops-detail" aria-label={`${title}详情`} key={item.id}>
        {children(item)}
      </section>
    </div>
  );
}
