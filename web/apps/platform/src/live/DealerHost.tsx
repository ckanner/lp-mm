import type { Pair } from "@lpmm/contracts/session";
import type { Access } from "@lpmm/session/identity";
import { phaseOf } from "@lpmm/trading/control";
import { type Inquiry, PausedTrading, QuoteDraft } from "@lpmm/trading/Dealer";
import { pair } from "@lpmm/trading/pricing";
import { TraderConsole } from "@lpmm/trading/TraderDesk";
import type { Account } from "@lpmm/trading/trade";
import { units } from "@lpmm/ui/Amount";
import { type ReactNode, useCallback, useEffect, useRef, useState } from "react";
import { control, Declined, inquiry } from "./dealerApi";
import { MarketDepth } from "./MarketDepth";

type RequestKind = "background" | "refresh" | "halt" | "inspect";
type Flight = { controller: AbortController; urgent: boolean };

export function DealerHost({
  access,
  children,
}: {
  access: Access;
  children: (blocked: boolean) => ReactNode;
}) {
  const [feed] = useState(() => control(access));
  const [state, apply] = useState<Awaited<ReturnType<typeof feed.read>>>(() => feed.unknown());
  const [started, start] = useState(false);
  const [failed, report] = useState(false);
  const [waiting, pause] = useState(true);
  const [busy, sending] = useState(false);
  const [declined, decline] = useState(false);
  const flight = useRef<Flight | null>(null);
  const refresh = useCallback(
    async (kind: RequestKind, id?: string) => {
      const active = flight.current;
      if (active && (active.urgent || kind === "background")) return;
      // The emergency write may preempt a slow status read. A status read
      // never cancels a write or causes one to be repeated.
      active?.controller.abort();
      const controller = new AbortController();
      const urgent = kind === "halt";
      flight.current = { controller, urgent };
      const { signal } = controller;
      if (kind !== "background") pause(true);
      sending(urgent || kind === "inspect");
      try {
        const fresh = await (urgent
          ? feed.halt(id ?? crypto.randomUUID(), signal)
          : feed.read(signal, id));
        if (signal.aborted) return;
        apply(fresh);
        report(false);
        // Trading that goes on is no answer to the person who wanted to stop it.
        if (fresh.commandId || urgent) decline(false);
      } catch (issue) {
        if (signal.aborted) return;
        apply(feed.unknown());
        report(true);
        if (urgent) decline(issue instanceof Declined);
      }
      flight.current = null;
      start(true);
      pause(false);
      sending(false);
    },
    [feed],
  );
  useEffect(() => {
    const read = () => refresh("refresh");
    const foreground = () => {
      if (!document.hidden) read();
    };
    const timer = window.setInterval(() => {
      if (!document.hidden) refresh("background");
    }, 5000);
    document.addEventListener("visibilitychange", foreground);
    window.addEventListener("online", read);
    window.addEventListener("offline", read);
    read();
    return () => {
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", foreground);
      window.removeEventListener("online", read);
      window.removeEventListener("offline", read);
      flight.current?.controller.abort();
      flight.current = null;
    };
  }, [refresh]);
  const phase = phaseOf(state, state.required);
  const stop = (id?: string) => refresh("halt", id);
  const send = () => (state.commandId ? refresh("inspect", state.commandId) : stop());
  return (
    <TraderConsole
      canReadRisk={access.profile.grants.includes("RISK_READ")}
      inquiries={[]}
      positions={feed.positions}
      declined={declined}
      status={{ phase, control: state, send, stop, busy, blocked: waiting || phase !== "RUNNING" }}
      retry={
        failed && !state.commandId
          ? () => {
              refresh("refresh");
            }
          : undefined
      }
    >
      {(blocked) => (started ? children(blocked) : <p role="status">正在核查执行端状态…</p>)}
    </TraderConsole>
  );
}
type Props = {
  access: Access;
  internal: boolean;
  blocked: boolean;
  markets: readonly [Pair, ...Pair[]];
  account: (market: Pair) => Account;
};
export function LiveTicket({ access, internal, blocked, markets, account }: Props) {
  const [selection, select] = useState("");
  const [draft, edit] = useState("");
  const [{ revision, quantity }, refresh] = useState({ revision: 0, quantity: "" });
  const market = markets.find((item) => pair(item) === selection) ?? markets[0];
  const invalid = !!draft && (units(draft, market.precision.quantity) ?? 0n) <= 0n;
  return (
    <main className="terminal">
      <div className="trade-title">
        <div>
          <p className="eyebrow">交易员　/　{internal ? "内部账户交易" : "代客户交易"}</p>
          <h1>报价工作台</h1>
        </div>
        <div className="live-market">
          <label>
            交易币对
            <select
              value={pair(market)}
              onChange={(e) => {
                select(e.currentTarget.value);
                edit("");
                refresh({ revision: 0, quantity: "" });
              }}
            >
              {markets.map((item) => (
                <option key={pair(item)} value={pair(item)}>
                  {pair(item)}
                </option>
              ))}
            </select>
          </label>
          <label>
            参考数量 {market.base}
            <input
              type="text"
              inputMode="decimal"
              maxLength={39}
              placeholder="留空看各档"
              disabled={blocked}
              aria-invalid={invalid}
              value={draft}
              onChange={(e) => edit(e.currentTarget.value)}
            />
          </label>
          <button
            type="button"
            className="secondary"
            disabled={blocked || invalid}
            onClick={() => refresh((v) => ({ revision: v.revision + 1, quantity: draft }))}
          >
            刷新参考盘
          </button>
          {invalid && (
            <small role="alert">请输入正数，最多 {market.precision.quantity} 位小数。</small>
          )}
        </div>
      </div>
      {pair(market) === "BTC/USDT" && <MarketDepth access={access} />}
      <Current
        quantity={quantity}
        key={`${pair(market)}-${revision}`}
        access={access}
        market={market}
        account={account(market)}
        internal={internal}
        blocked={blocked}
      />
    </main>
  );
}
function Current({
  quantity,
  access,
  market,
  account,
  internal,
  blocked,
}: {
  access: Access;
  quantity: string;
  market: Pair;
  account: Account;
  internal: boolean;
  blocked: boolean;
}) {
  const [desk] = useState(() => ({ access, market, account, internal, quantity }));
  const [item, receive] = useState<Inquiry>();
  const [failed, report] = useState(false);
  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    inquiry(desk.access, desk.account, desk.market, desk.internal, signal, desk.quantity).then(
      (row) => {
        if (!signal.aborted) receive(row);
      },
      () => {
        if (!signal.aborted) report(true);
      },
    );
    return () => controller.abort();
  }, [desk]);
  // A halted server rejects new ladders. Keep its status visible on a
  // fresh page even when there is no previous draft to display.
  if (blocked && !item) return <PausedTrading />;
  if (failed)
    return (
      <p className="live-failure" role="alert">
        无法核验当前参考盘，可填写具体数量后刷新。未决订单请到成交记录按原号查证。
      </p>
    );
  if (!item) return <p role="status">正在读取最新参考盘…</p>;
  return (
    <div className="client-grid live-ticket">
      <QuoteDraft item={item} blocked={blocked} />
    </div>
  );
}
