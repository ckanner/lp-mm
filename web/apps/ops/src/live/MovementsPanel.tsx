import * as w from "@lpmm/contracts/movements";
import { type Decoder, read, requireShape } from "@lpmm/contracts/operations";
import * as registry from "@lpmm/contracts/registry";
import type { Access } from "@lpmm/session/identity";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { useContext, useEffect, useState } from "react";
import { bookAccess, filters } from "./books";
import { distinct, money, ReadTime } from "./Items";
import { MovementEditor } from "./MovementEditor";
import { canRegister, checkHistory, type Directory, titles } from "./movements";
import type { Desk } from "./navigation";
import { PendingMovements } from "./PendingMovements";
import { ActiveCodes, Select, Text } from "./RegistryControls";
import { PendingWrite, Queue } from "./Remote";
import { checkRecipients } from "./recipient";
import { checkExternals, partyAllowed } from "./registry";
import "./movements.css";

async function collect<T extends { id: string }>(
  access: Access,
  signal: AbortSignal,
  path: string,
  decode: Decoder<{ items: readonly T[]; nextCursor: string }>,
) {
  const result: T[] = [];
  const cursors = new Set<string>();
  let cursor = "";
  do {
    const query = new URLSearchParams({ status: "ACTIVE", limit: "100" });
    if (cursor) query.set("cursor", cursor);
    const reply = await access.request(path, { query, signal });
    signal.throwIfAborted();
    requireShape(reply.status === 200);
    const data = read(decode, reply.body);
    requireShape(
      data.items.length <= 100 &&
        /^[!-~]{0,512}$/.test(data.nextCursor) &&
        !cursors.has(data.nextCursor),
    );
    cursor = data.nextCursor;
    cursors.add(cursor);
    result.push(...data.items);
  } while (cursor);
  distinct(result.map((x) => x.id));
  return result;
}
export async function loadAccounts(access: Access, signal: AbortSignal) {
  const status = { status: "ACTIVE" };
  const reads: string[] = [];
  const externals = await collect(access, signal, "/externals", (v) => {
    const page = registry.externals(v);
    checkExternals(page, access.profile.organization, status);
    reads.push(page.asOf);
    return page;
  });
  const recipients = access.profile.grants.includes("BENEFICIARY_READ")
    ? await collect(access, signal, "/recipients", (v) => {
        const page = registry.recipients(v);
        checkRecipients(page, access, status);
        reads.push(page.asOf);
        return page;
      })
    : [];
  return { externals, recipients, reads };
}

function Accounts({
  desk,
  codes,
  cancel,
}: {
  desk: Desk;
  codes: readonly registry.Entry[];
  cancel: () => void;
}) {
  const [state, update] = useState<"waiting" | "failed" | (Directory & { reads: string[] })>(
    "waiting",
  );
  const { access } = desk;
  useEffect(() => {
    if (state !== "waiting") return;
    const controller = new AbortController(),
      { signal } = controller;
    loadAccounts(access, signal)
      .then((rows) => {
        signal.throwIfAborted();
        update({ ...rows, codes });
      })
      .catch(() => {
        if (!signal.aborted) update("failed");
      });
    return () => controller.abort();
  }, [access, codes, state]);
  if (state === "waiting") return <p role="status">正在核对账户、启用币种和可见白名单…</p>;
  if (state === "failed")
    return (
      <aside role="alert" className="ops-notice live-read" data-warn="true">
        无法核实账户与白名单，暂不可填写。
        <button className="ops-secondary" type="button" onClick={() => update("waiting")}>
          重新读取账户
        </button>
      </aside>
    );
  return (
    <>
      <ReadTime label="收付选项读取" asOf={state.reads} />
      <MovementEditor desk={desk} directory={state} cancel={cancel} />
    </>
  );
}
function History({ desk, pending }: { desk: Desk; pending: boolean }) {
  const timeLabel = pending ? "导入" : "登记";
  const action = pending ? "查询待核对" : "查询登记";
  const clock = useBusinessTime();
  const [draft, change] = useState({ kind: "", currency: "", party: "", from: "", until: "" });
  const [search, show] = useState({ form: draft, index: 0 });
  const options = filters(draft, clock);
  const query =
    pending && options?.party && !partyAllowed(desk.access, options.party) ? undefined : options;
  const update = (key: string) => (value: string) => change({ ...draft, [key]: value });
  return (
    <>
      <form
        className="book-filter"
        data-pending={pending}
        onSubmit={(e) => {
          e.preventDefault();
          if (query) show({ form: draft, index: search.index + 1 });
        }}
      >
        <Select
          label="资金类型"
          options={Object.fromEntries(w.kinds.map((k) => [k, titles[k]]))}
          blank={pending ? "全部待核对" : "全部已登记"}
          value={draft.kind}
          edit={update("kind")}
        />
        <Text label="客户编号" value={draft.party} edit={update("party")} />
        <Text label="资金币种" value={draft.currency} edit={update("currency")} max={12} />
        <label>
          {timeLabel}起时（含）
          <input
            type="datetime-local"
            value={draft.from}
            onChange={(e) => update("from")(e.target.value)}
          />
        </label>
        <label>
          {timeLabel}止时（不含）
          <input
            type="datetime-local"
            value={draft.until}
            onChange={(e) => update("until")(e.target.value)}
          />
        </label>
        <button type="submit" className="ops-secondary" disabled={!query}>
          {action}
        </button>
      </form>
      {!query ? (
        <p className="ops-hint" role="alert">
          请核对客户、币种和业务时区内的起止时间。
        </p>
      ) : search.form !== draft ? (
        <p role="status">筛选已更改，请{action}。</p>
      ) : pending ? (
        <PendingMovements key={search.index} access={desk.access} filter={query} />
      ) : (
        <Queue
          key={search.index}
          access={desk.access}
          path="/movements"
          decode={w.page}
          filter={query}
          check={(page) => checkHistory(page, desk.access, query)}
          limit={50}
        >
          {(page) => (
            <>
              <p className="ops-muted live-stamp">
                登记记录　{clock.at(page.asOf)}　·　本页 {page.items.length} 笔
              </p>
              {!page.items.length && <p className="ops-detail">暂无符合条件的已登记业务。</p>}
              <div className="pay-history">
                {page.items.map((row) => (
                  <article
                    className="book-row"
                    key={row.operationId}
                    data-active={desk.target === row.operationId}
                  >
                    <div className="ops-heading">
                      <h2>
                        {titles[row.kind]}　·　{row.party || "自有"}
                      </h2>
                      <strong>{row.status === "POSTED" ? "已登记" : "已冲正"}</strong>
                    </div>
                    <p className="ops-muted">
                      登记于 {clock.at(row.at)}　·　申请 {row.operationId}
                    </p>
                    {row.legs.map((leg) => (
                      <div key={leg.legId} className="pay-record">
                        <b>
                          {leg.legId === "in" ? "已收" : "已付"}　{money(leg.amount, leg.currency)}
                        </b>
                        <span>
                          {leg.network || "银行"}　·　{leg.externalId}
                        </span>
                        <span>
                          {leg.source ? `来源 ${leg.source}` : `收款方 ${leg.recipientId}`}
                        </span>
                        <time>{clock.at(leg.occurredAt)}</time>
                      </div>
                    ))}
                    {row.fee && (
                      <p>
                        手续费　{row.fee.externalId}　·　{money(row.fee.amount, row.fee.currency)}
                      </p>
                    )}
                    {bookAccess(desk.access, "JOURNAL_READ") ? (
                      <button
                        type="button"
                        className="ops-secondary"
                        onClick={() =>
                          desk.open("journals", row.journalId, {
                            via: "movements",
                            label: row.operationId,
                            returnTarget: row.operationId,
                          })
                        }
                      >
                        查看凭证 {row.journalId}
                      </button>
                    ) : (
                      <p>凭证　{row.journalId}</p>
                    )}
                  </article>
                ))}
              </div>
            </>
          )}
        </Queue>
      )}
    </>
  );
}

export function Movements({ desk }: { desk: Desk }) {
  const pending = desk.target === "#pending";
  const editing = desk.target === "#new" || !!desk.origin?.settlement || !!desk.payment;
  const write = !useContext(PendingWrite) && canRegister(desk.access);
  function cancel() {
    desk.open("movements");
  }
  if (write && editing)
    return (
      <>
        <div className="ops-heading">
          <h2>登记已发生的业务</h2>
          <button className="ops-secondary" type="button" onClick={cancel}>
            取消登记
          </button>
        </div>
        {desk.payment ? (
          <MovementEditor desk={desk} directory={desk.payment.directory} cancel={cancel} />
        ) : (
          <ActiveCodes access={desk.access}>
            {(codes) => <Accounts desk={desk} codes={codes} cancel={cancel} />}
          </ActiveCodes>
        )}
      </>
    );
  return (
    <>
      <div className="ops-heading">
        <h2>{pending ? "待核对收付" : "已登记业务"}</h2>
        <div className="ops-actions">
          <button
            type="button"
            className="ops-secondary"
            onClick={() => desk.open("movements", pending ? "" : "#pending")}
          >
            {pending ? "查看已登记" : "待核对"}
          </button>
          {write && !pending && (
            <button
              type="button"
              className="ops-primary"
              onClick={() => desk.open("movements", "#new")}
            >
              新增登记
            </button>
          )}
        </div>
      </div>
      {pending && (
        <p className="ops-muted">
          仅列出已导入、未登记的收付。请按核对号查验原件。待核对不代表登记被拒。此页只读，查询不会记账或转款。
        </p>
      )}
      <History desk={desk} pending={pending} />
    </>
  );
}
