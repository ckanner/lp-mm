import { type PendingPage, pendingPage } from "@lpmm/contracts/movements";
import { requireShape } from "@lpmm/contracts/operations";
import type { Access } from "@lpmm/session/identity";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { useEffect, useState } from "react";
import { distinct, money } from "./Items";
import { checkPrincipal, movementAccess, titles } from "./movements";
import { type PageMark, Queue } from "./Remote";

type Filters = Record<string, string>;

function checkPending(page: PendingPage, access: Access, filter: Filters) {
  const { grants } = access.profile;
  requireShape(page.asOf < access.profile.expiresAt);
  for (const row of page.items) {
    checkPrincipal(row, access);
    requireShape(row.recordedAt <= page.asOf);
    for (const leg of row.legs) {
      // Counter and fee accounts stay private. Only the server has the
      // full set, but every disclosed principal must be within this lease.
      requireShape(
        grants.includes("OPS_ALL_ACCOUNTS") || grants.includes(`LEDGER_${leg.ledgerKey}`),
      );
      requireShape(leg.occurredAt <= row.recordedAt);
    }
    requireShape(!filter.kind || filter.kind === row.kind);
    requireShape(!filter.party || filter.party === row.party);
    requireShape(!filter.currency || row.legs.some((leg) => leg.currency === filter.currency));
    requireShape(!filter.from || row.recordedAt >= filter.from);
    requireShape(!filter.until || row.recordedAt < filter.until);
  }
}

// Both parts of the ordering key are fixed-width. Keep the last key so
// even distinct IDs cannot move backwards across a page boundary.
function progress(page: PendingPage, history: readonly PageMark<string>[]): PageMark<string> {
  requireShape(page.items.length > 0 || (!page.nextCursor && !history.length));
  const ids = page.items.map((row) => row.pendingId);
  distinct(ids);
  let boundary = history.at(-1)?.groups?.get("last") ?? "";
  for (const row of page.items) {
    const current = row.recordedAt + row.pendingId;
    requireShape(!boundary || current < boundary);
    boundary = current;
  }
  return { snapshot: page.asOf, ids, groups: new Map([["last", boundary]]) };
}

export function PendingMovements({ access, filter }: { access: Access; filter: Filters }) {
  const [scope] = useState(() => JSON.stringify(access.profile));
  const [expired, expire] = useState(false);
  const expires = Date.parse(access.profile.expiresAt);
  const allowed = () =>
    movementAccess(access) && JSON.stringify(access.profile) === scope && Date.now() < expires;
  useEffect(() => {
    const timer = window.setTimeout(() => expire(true), Math.max(0, expires - Date.now()));
    return () => window.clearTimeout(timer);
  }, [expires]);
  if (expired || !allowed()) return <p role="alert">当前授权已失效，请重新登录后查询。</p>;
  return (
    <Queue
      access={access}
      path="/movements/pending"
      decode={pendingPage}
      filter={filter}
      limit={50}
      check={(page) => {
        requireShape(allowed());
        checkPending(page, access, filter);
      }}
      mark={progress}
      conflict="待核对记录已变化，请从首页重新查询。"
    >
      {(page) => <PendingRows page={page} />}
    </Queue>
  );
}

// Compare only after validating the entire authorized page. The query never
// goes to the API and leaves the component when the page or scope changes.
function PendingRows({ page }: { page: PendingPage }) {
  const clock = useBusinessTime();
  const [token, setToken] = useState("");
  const rows = token ? page.items.filter((row) => row.pendingId === token) : page.items;
  return (
    <>
      <p className="ops-muted live-stamp pay-stamp">
        <time dateTime={page.asOf}>截至 {clock.at(page.asOf)}</time>
        <span>本页 {page.items.length} 组</span>
      </p>
      {!page.items.length && <p className="ops-detail">暂无符合条件的待核对收付。</p>}
      {page.items.length > 0 && (
        <div className="pay-locate">
          <label>
            在本页查核对号
            <input
              value={token}
              maxLength={35}
              autoComplete="off"
              spellCheck={false}
              placeholder="P- 开头的完整核对号"
              onChange={(e) => setToken(e.target.value)}
            />
          </label>
          <button
            type="button"
            className="ops-secondary"
            disabled={!token}
            onClick={() => setToken("")}
          >
            显示本页全部
          </button>
          <p className="ops-muted" role="status">
            {!token
              ? "只在本页核对。翻页或重新查询后清空。"
              : !/^P-[0-9a-f]{32}$/.test(token)
                ? "请输入完整核对号，P- 后接 32 位小写十六进制字符。"
                : rows.length
                  ? "本页匹配 1 组。请再核实原件、账户、金额和方向。"
                  : "本页没有匹配项，请核对筛选条件和其他页面。"}
          </p>
        </div>
      )}
      <div className="pay-history pay-pending">
        {rows.map((row) => (
          <article className="book-row" key={row.pendingId}>
            <div className="ops-heading">
              <h3>
                {titles[row.kind]}　·　{row.party || "自有"}
              </h3>
              <span>
                导入于 <time dateTime={row.recordedAt}>{clock.at(row.recordedAt)}</time>
              </span>
            </div>
            <p className="ops-muted">核对号　{row.pendingId}</p>
            {row.legs.map((leg) => (
              <div key={leg.legId} className="pay-record">
                <b>
                  {leg.legId === "in" ? "转入" : "转出"}　{money(leg.amount, leg.currency)}
                </b>
                <span>
                  {leg.network ? "链上" : "银行"}　·　{leg.channel}
                </span>
                <span>
                  我方账户 {leg.externalId}　·　账本 {leg.ledgerKey}
                </span>
                <time dateTime={leg.occurredAt}>发生于 {clock.at(leg.occurredAt)}</time>
              </div>
            ))}
          </article>
        ))}
      </div>
    </>
  );
}
