import { type Decoder, read, requireShape } from "@lpmm/contracts/operations";
import { validID } from "@lpmm/contracts/session";
import type { Access } from "@lpmm/session/identity";
import { Facts } from "@lpmm/ui/Desk";
import { createContext, type ReactNode, useContext, useEffect, useState } from "react";
import type { Command } from "./transactions";

export const PendingWrite = createContext(false);
export type Context = { access: Access; submit: (command: Command, operationId: string) => void };
type Props<T> = {
  access: Access;
  path: string;
  query?: string;
  decode: Decoder<T>;
  check?: (data: T) => void;
  children: (data: T) => ReactNode;
};
export function Remote<T>(props: Props<T>) {
  return <Read key={`${props.path}?${props.query ?? ""}`} {...props} />;
}
function Read<T>({ access, path, query, decode, check, children }: Props<T>) {
  const [item, show] = useState<T>();
  const [failed, report] = useState(false);
  // Network reads belong to the mounted route, never to a later selection.
  const [spec] = useState(() => ({ access, path, query, decode, check }));
  useEffect(() => {
    if (failed) return;
    const controller = new AbortController(),
      { signal } = controller;
    async function load() {
      try {
        const result = await spec.access.request(spec.path, {
          signal,
          query: new URLSearchParams(spec.query),
        });
        if (signal.aborted) return;
        requireShape(result.status === 200);
        const data = read(spec.decode, result.body);
        spec.check?.(data);
        show(data);
      } catch {
        if (!signal.aborted) report(true);
      }
    }
    load();
    return () => controller.abort();
  }, [failed, spec]);
  if (failed)
    return (
      <aside className="ops-notice live-read" role="alert" data-warn="true">
        未取得可核实的记录，请核对权限、编号和连接。
        <button type="button" className="ops-secondary" onClick={() => report(false)}>
          重新查询
        </button>
      </aside>
    );
  return item === undefined ? <p role="status">正在读取授权记录…</p> : children(item);
}
export function Lookup({
  label,
  initial = "",
  children,
}: {
  label: string;
  initial?: string;
  children: (id: string) => ReactNode;
}) {
  const [draft, edit] = useState(initial),
    [id, search] = useState(initial);
  const [version, refresh] = useState(0);
  const value = draft.trim(),
    valid = validID(value);
  return (
    <>
      <form
        className="ops-query live-query"
        onSubmit={(event) => {
          event.preventDefault();
          if (valid) {
            search(value);
            refresh((previous) => previous + 1);
          }
        }}
      >
        <label>
          {label}
          <input
            value={draft}
            onChange={(e) => {
              edit(e.currentTarget.value);
              search("");
            }}
            autoComplete="off"
            maxLength={64}
          />
        </label>
        <button className="ops-secondary" type="submit" disabled={!valid}>
          查询{label}
        </button>
      </form>
      {id && <div key={version}>{children(id)}</div>}
    </>
  );
}
export function Queue<
  T extends { nextCursor: string } & (
    | { items: readonly unknown[] }
    | { sources: readonly unknown[] }
  ),
>({
  path,
  access,
  filter,
  limit = 30,
  decode,
  check,
  children,
}: {
  path: string;
  access: Access;
  filter: Record<string, string>;
  limit?: number;
  decode: Decoder<T>;
  check: (row: T) => void;
  children: (data: T) => ReactNode;
}) {
  const [history, record] = useState<string[]>([]);
  const size = Math.min(limit, 200);
  const query = new URLSearchParams({ ...filter, limit: String(size) });
  const cursor = history.at(-1);
  if (cursor) query.set("cursor", cursor);
  return (
    <Remote
      access={access}
      path={path}
      query={query.toString()}
      decode={decode}
      check={(row) => {
        requireShape(("items" in row ? row.items : row.sources).length <= size);
        requireShape(!history.includes(row.nextCursor) && /^[!-~]{0,512}$/.test(row.nextCursor));
        check(row);
      }}
    >
      {(data) => (
        <>
          {children(data)}
          {(cursor || data.nextCursor) && (
            <div className="ops-actions">
              <button
                type="button"
                className="ops-secondary"
                disabled={!cursor}
                onClick={() => record(history.slice(0, -1))}
              >
                上一页
              </button>
              <span>第 {history.length + 1} 页</span>
              <button
                type="button"
                className="ops-secondary"
                disabled={!data.nextCursor}
                onClick={() => record([...history, data.nextCursor])}
              >
                下一页
              </button>
            </div>
          )}
        </>
      )}
    </Remote>
  );
}
function focusBack(button: HTMLButtonElement | null) {
  button?.focus();
}
// Switching the evidence target must erase the earlier note without remounting
// the recipient editor or moving focus out of a partially typed organisation.
export function useScopedText(scope?: string) {
  const [draft, write] = useState({ scope, value: "" });
  if (scope !== draft.scope) write({ scope, value: "" });
  return [draft.value, (value: string) => write({ scope, value })] as const;
}
type PropsConfirm = {
  evidenceScope?: string;
  title: string;
  canSubmit: boolean;
  checkReason?: (value: string) => boolean;
  facts: readonly (readonly [string, string])[];
  children: ReactNode;
  commit: (reason: string, operationId: string) => void;
};
export function Confirm({
  title,
  canSubmit,
  facts,
  children,
  commit,
  checkReason,
  evidenceScope,
}: PropsConfirm) {
  const [reason, update] = useScopedText(evidenceScope),
    [operationId, review] = useState("");
  if (useContext(PendingWrite)) return <p className="ops-muted">原申请待核实，暂时只能查阅。</p>;
  const note = reason.trim();
  return (
    <div className="ops-edit">
      {operationId ? (
        <>
          <h3>请核对{title}内容</h3>
          <Facts values={[...facts, ["操作原因", note], ["申请编号", operationId]]} />
          <div className="ops-actions">
            <button type="button" className="ops-primary" onClick={() => commit(note, operationId)}>
              确认{title}
            </button>
            <button
              type="button"
              className="ops-secondary"
              ref={focusBack}
              onClick={() => review("")}
            >
              返回修改
            </button>
          </div>
        </>
      ) : (
        <>
          {children}
          <label>
            操作原因
            <textarea
              rows={2}
              maxLength={120}
              value={reason}
              onChange={(event) => update(event.currentTarget.value)}
            />
          </label>
          <div className="ops-actions">
            <button
              type="button"
              className="ops-primary"
              disabled={
                !canSubmit ||
                !note ||
                (checkReason && !checkReason(note)) ||
                /[\p{Cc}\p{Cf}]/u.test(note)
              }
              onClick={() => review(crypto.randomUUID())}
            >
              复核{title}
            </button>
          </div>
        </>
      )}
    </div>
  );
}
