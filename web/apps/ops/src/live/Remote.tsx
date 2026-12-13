import { type Decoder, issue, read, requireShape } from "@lpmm/contracts/operations";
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
  restart?: (() => void) | undefined;
  restartLabel?: string;
  conflict?: string | undefined;
  children: (data: T) => ReactNode;
};
export function Remote<T>(props: Props<T>) {
  return <Read key={`${props.path}?${props.query ?? ""}`} {...props} />;
}
function Read<T>({
  access,
  path,
  query,
  decode,
  check,
  restart,
  restartLabel = "重读首页",
  conflict,
  children,
}: Props<T>) {
  const [item, show] = useState<T>();
  const [failed, report] = useState<false | "unavailable" | "changed">(false);
  // Network reads belong to the mounted route, never to a later selection.
  const [spec] = useState(() => ({ access, path, query, decode, check, restart }));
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
        if (
          spec.restart &&
          result.status === 409 &&
          read(issue, result.body).code === "VERSION_CONFLICT"
        ) {
          report("changed");
          return;
        }
        requireShape(result.status === 200);
        const data = read(spec.decode, result.body);
        spec.check?.(data);
        show(data);
      } catch {
        if (!signal.aborted) report("unavailable");
      }
    }
    load();
    return () => controller.abort();
  }, [failed, spec]);
  if (failed)
    return (
      <aside className="ops-notice live-read" role="alert" data-warn="true">
        {failed === "changed"
          ? (conflict ?? "资金记录已变化，请从首页重新核对。")
          : "未取得可核实的记录，请核对权限、编号和连接。"}
        {spec.restart ? (
          <button className="ops-secondary" type="button" onClick={spec.restart}>
            {restartLabel}
          </button>
        ) : (
          <button className="ops-secondary" type="button" onClick={() => report(false)}>
            重新查询
          </button>
        )}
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
// A source may occur again on the next financial page. A single allocation cannot.
export type PageMark<Group = never> = {
  snapshot: string;
  ids: readonly string[];
  groups?: ReadonlyMap<string, Group>;
};
export function Queue<
  T extends { nextCursor: string } & (
    | { items: readonly unknown[] }
    | { sources: readonly unknown[] }
  ),
  Group = never,
>({
  path,
  access,
  filter,
  limit = 30,
  mark,
  conflict,
  pagerLabel = "",
  decode,
  check,
  children,
}: {
  path: string;
  access: Access;
  filter: Record<string, string>;
  limit?: number;
  mark?: (data: T, history: readonly PageMark<Group>[]) => PageMark<Group>;
  conflict?: string;
  pagerLabel?: string;
  decode: Decoder<T>;
  check: (row: T) => void;
  children: (data: T, firstPage: boolean) => ReactNode;
}) {
  const [history, record] = useState<Array<PageMark<Group> & { cursor: string }>>([]);
  const size = Math.min(limit, 200);
  const query = new URLSearchParams({ ...filter, limit: String(size) });
  const cursor = history.at(-1)?.cursor;
  if (cursor) query.set("cursor", cursor);
  return (
    <Remote
      access={access}
      path={path}
      query={query.toString()}
      decode={decode}
      restart={mark && cursor ? () => record([]) : undefined}
      conflict={conflict}
      check={(row) => {
        requireShape(("items" in row ? row.items : row.sources).length <= size);
        requireShape(
          !history.some((prior) => prior.cursor === row.nextCursor) &&
            /^[!-~]{0,512}$/.test(row.nextCursor),
        );
        check(row);
        if (mark) {
          const current = mark(row, history);
          const keys = new Set(current.ids);
          for (const prior of history) {
            requireShape(prior.snapshot === current.snapshot);
            requireShape(!prior.ids.some((key) => keys.has(key)));
          }
        }
      }}
    >
      {(data) => (
        <>
          {children(data, !cursor)}
          {(cursor || data.nextCursor) && (
            <div className="ops-actions">
              <button
                type="button"
                className="ops-secondary"
                disabled={!cursor}
                onClick={() => record(history.slice(0, -1))}
              >
                {pagerLabel}上一页
              </button>
              <span>第 {history.length + 1} 页</span>
              <button
                type="button"
                className="ops-secondary"
                disabled={!data.nextCursor}
                onClick={() =>
                  record([
                    ...history,
                    {
                      cursor: data.nextCursor,
                      ...(mark ? mark(data, history) : { snapshot: "", ids: [] }),
                    },
                  ])
                }
              >
                {pagerLabel}下一页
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
  overview?: ReactNode;
  evidenceScope?: string;
  title: string;
  canSubmit: boolean;
  checkReason?: (value: string) => boolean;
  facts: readonly (readonly [string, string])[];
  children: ReactNode;
  commit: (reason: string, operationId: string) => void;
};
export function Confirm({
  overview,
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
  if (useContext(PendingWrite))
    return (
      <>
        {overview}
        <p className="ops-muted">原申请待核实，暂时只能查阅。</p>
      </>
    );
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
          {overview}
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
