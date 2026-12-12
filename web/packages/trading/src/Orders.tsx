import type { Problem, Receipt } from "@lpmm/contracts";
import { journal, type Subject } from "@lpmm/session/intent";
import { NoAccess } from "@lpmm/ui/Access";
import { AmountText, grouped } from "@lpmm/ui/Amount";
import { Facts } from "@lpmm/ui/Desk";
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import {
  allOrders,
  downloadConfirmation,
  type Filter,
  type OrderPage,
  type OrdersGateway,
  orderQuery,
  validId,
} from "./archive";
import { direction, quoteSide } from "./pricing";
import "./workbench.css";
import "./orders.css";

type Props = Readonly<{
  name: string;
  subject: Subject;
  authorizationVersion: string;
  pairs: readonly string[];
  gateway: OrdersGateway;
  canDownload: boolean;
}>;

export function Orders(props: Props) {
  return (
    <OrderHistory
      key={JSON.stringify([props.subject, props.authorizationVersion, props.canDownload])}
      {...props}
    />
  );
}

const empty: OrderPage = { items: [], nextCursor: "" };
const missing = "尚未查到匹配记录。未决交易仍需按原号继续核查，切勿重复提交。";
function stored(subject: Subject): string | null | false {
  try {
    return journal(subject).pending();
  } catch {
    return false;
  }
}

type ReadValue = Receipt | OrderPage | string;
function problem(value: ReadValue | Problem): value is Problem {
  return typeof value !== "string" && "code" in value;
}
function OrderHistory({ name, subject, pairs, gateway, canDownload }: Props) {
  const [pending, remember] = useState(() => stored(subject));
  const [id, setId] = useState(pending || "");
  const [denied, revoke] = useState(false);
  const [draft, edit] = useState(allOrders);
  const [search, setSearch] = useState({ filter: allOrders, cursor: "", history: [] as string[] });
  const [page, setPage] = useState(empty);
  const [selected, select] = useState<Receipt>();
  const [notice, report] = useState("");
  const [busy, loading] = useState(false);
  const request = useRef<AbortController | null>(null);

  useLayoutEffect(() => {
    if (!pending) return;
    return journal(subject).onRejection(pending, () => {
      request.current?.abort();
      setId("");
      remember(null);
    });
  }, [subject, pending]);

  // A new read invalidates the previous delivery, including any pending file.
  // A late response after a subject/authorization change cannot trigger a save.
  const read = useCallback(
    async <T extends ReadValue>(
      work: (signal: AbortSignal) => Promise<T | Problem>,
      apply: (value: T) => void,
    ) => {
      request.current?.abort();
      const controller = new AbortController();
      const { signal } = controller;
      request.current = controller;
      loading(true);
      report("");
      try {
        const value = await work(signal);
        if (signal.aborted) return;
        if (problem(value)) {
          if (value.code === "UNAUTHENTICATED" || value.code === "FORBIDDEN") {
            setPage(empty);
            select(undefined);
            revoke(true);
          } else report(value.code === "NOT_FOUND" ? missing : "请求暂未完成，请稍后重试。");
          return;
        }
        apply(value);
      } catch {
        if (!signal.aborted) report("无法核验返回内容，请保留原订单号并重新查询。");
      } finally {
        if (!signal.aborted) loading(false);
      }
    },
    [],
  );

  useEffect(() => {
    if (pending === null) {
      const query = orderQuery(search.filter, search.cursor);
      read<OrderPage>((signal) => gateway.list(query, signal), setPage);
    }
    return () => request.current?.abort();
  }, [search, gateway, read, pending]);

  if (denied) return <NoAccess area="成交记录" />;
  if (pending === false)
    return (
      <main className="terminal">
        <h1>无法恢复待查编号</h1>
        <p role="alert">请联系机构核查原单。</p>
      </main>
    );

  function list(filter: Filter, cursor: string, history: string[]) {
    try {
      orderQuery(filter, cursor);
    } catch {
      report("结束日期不能早于开始日期，请检查范围。");
      return;
    }
    setPage(empty);
    select(undefined);
    setSearch({ filter, cursor, history });
  }
  function lookup() {
    if (!validId(id) || busy) return;
    select(undefined);
    read<Receipt>(
      (signal) => gateway.lookup(id, signal),
      (receipt) => {
        if (receipt.clientOrderId !== id) {
          report(missing);
          return;
        }
        if (pending) {
          journal(subject).release(id);
          remember(null);
        }
        select(receipt);
      },
    );
  }
  function detail(orderId: string) {
    select(undefined);
    read<Receipt>(
      (signal) => gateway.detail(orderId, signal),
      (receipt) => {
        if (receipt.orderId === orderId) select(receipt);
        else report(missing);
      },
    );
  }
  function download(order: Receipt) {
    read<string>(
      (signal) => gateway.confirmation(order.orderId, signal),
      (csv) => {
        downloadConfirmation(order, csv);
        report("已核对当前订单，确认单下载已开始。");
      },
    );
  }
  return (
    <main className="terminal orders">
      <div className="trade-title">
        <div>
          <p className="eyebrow">机构交易　/　{name}</p>
          <h1>成交记录</h1>
        </div>
        <form
          className="order-lookup"
          onSubmit={(e) => {
            e.preventDefault();
            lookup();
          }}
        >
          <label>
            客户订单号
            <input
              type="text"
              autoComplete="off"
              spellCheck={false}
              value={id}
              readOnly={!!pending}
              placeholder="例如 C-3096"
              onChange={(e) => setId(e.target.value)}
            />
          </label>
          <button type="submit" className="primary" disabled={busy || !validId(id)}>
            查询原单
          </button>
        </form>
      </div>
      {pending && (
        <p role="status" className="warning">
          原订单 {pending} 结果待核实。查证期间不能新建交易。
        </p>
      )}
      {notice && (
        <p role="status" className="archive-message">
          {notice}
        </p>
      )}
      {busy && (
        <p role="status" className="eyebrow">
          正在核验…
        </p>
      )}
      {!pending && (
        <div className="orders-grid">
          <section className="trade-panel">
            <div className="trade-heading">
              <h2>已成交订单</h2>
              <span>时间均为 UTC</span>
            </div>
            <form
              className="order-filters"
              onSubmit={(e) => {
                e.preventDefault();
                list(draft, "", []);
              }}
            >
              <label>
                交易币对
                <select
                  value={draft.pair}
                  onChange={(e) => edit({ ...draft, pair: e.target.value })}
                >
                  <option value="">全部币对</option>
                  {pairs.map((pair) => (
                    <option key={pair}>{pair}</option>
                  ))}
                </select>
              </label>
              <label>
                开始日期
                <input
                  type="date"
                  value={draft.start}
                  onChange={(e) => edit({ ...draft, start: e.target.value })}
                />
              </label>
              <label>
                结束日期
                <input
                  type="date"
                  value={draft.end}
                  onChange={(e) => edit({ ...draft, end: e.target.value })}
                />
              </label>
              <button type="submit" className="primary">
                筛选
              </button>
              <button
                type="button"
                className="secondary"
                onClick={() => {
                  edit(allOrders);
                  list(allOrders, "", []);
                }}
              >
                重置
              </button>
            </form>
            <table className="ladder order-table">
              <caption className="visually-hidden">机构订单列表</caption>
              <thead>
                <tr>
                  <th scope="col">订单号 / 时间</th>
                  <th scope="col">方向 / 数量</th>
                  <th scope="col">成交金额</th>
                </tr>
              </thead>
              <tbody>
                {page.items.map((item) => {
                  const [base, counter] = item.pair.split("/") as [string, string];
                  return (
                    <tr key={item.orderId} aria-current={selected?.orderId === item.orderId}>
                      <td>
                        <button type="button" onClick={() => detail(item.orderId)}>
                          {item.orderId}
                        </button>
                        <time dateTime={item.filledAt}>
                          {item.filledAt.slice(0, 19).replace("T", " ")}
                        </time>
                      </td>
                      <td>
                        <span className="tag" data-side={item.side}>
                          {direction(quoteSide(item.side))}
                        </span>
                        <div>
                          <AmountText value={item.quantity} unit={base} />
                        </div>
                      </td>
                      <td>
                        <b>
                          <AmountText value={item.amount} unit={counter} />
                        </b>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
            {!busy && page.items.length === 0 && (
              <p className="archive-empty">暂无匹配的已成交订单</p>
            )}
            <div className="pagination">
              <span>
                第 {search.history.length + 1} 页 · 本页 {page.items.length} 笔
              </span>
              <button
                type="button"
                disabled={busy || !search.history.length}
                onClick={() =>
                  list(search.filter, search.history.at(-1) as string, search.history.slice(0, -1))
                }
              >
                上一页
              </button>
              <button
                type="button"
                disabled={busy || !page.nextCursor}
                onClick={() =>
                  list(search.filter, page.nextCursor, [...search.history, search.cursor])
                }
              >
                下一页
              </button>
            </div>
          </section>
          <section className="trade-panel confirmation" aria-label="订单详情">
            <div className="trade-heading">
              <h2>订单详情</h2>
              <span>{selected ? "已成交" : "待选择"}</span>
            </div>
            {selected ? (
              <OrderDetail
                order={selected}
                busy={busy}
                canDownload={canDownload}
                download={download}
              />
            ) : (
              <div className="waiting">
                <h3>请选择订单号</h3>
                <p>也可输入客户订单号，单独核查成交结果。</p>
              </div>
            )}
          </section>
        </div>
      )}
    </main>
  );
}

function OrderDetail({
  order,
  busy,
  canDownload,
  download,
}: {
  order: Receipt;
  busy: boolean;
  canDownload: boolean;
  download: (order: Receipt) => void;
}) {
  const [base, counter] = order.pair.split("/") as [string, string];
  return (
    <>
      <div className="ticket-total">
        <span>
          {direction(quoteSide(order.side))} {order.pair} · 成交金额
        </span>
        <strong>
          <AmountText value={order.amount} unit={counter} />
        </strong>
      </div>
      <Facts
        values={[
          ["订单号", order.orderId],
          ["成交号", order.fillId],
          ["客户订单号", order.clientOrderId],
          ["报价号", order.quoteId],
          ["成交数量", `${grouped(order.quantity)} ${base}`],
          ["成交单价", `${grouped(order.price)} ${counter}`],
          ["成交时间", order.filledAt.replace("T", " ").replace("Z", " UTC")],
        ]}
      />
      {canDownload ? (
        <button className="primary" type="button" disabled={busy} onClick={() => download(order)}>
          下载确认单 · CSV
        </button>
      ) : (
        <p className="trade-note">当前账户仅可查看订单。</p>
      )}
    </>
  );
}
