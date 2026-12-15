import { decodeMarketDepth } from "@lpmm/contracts/trader";
import type { Access } from "@lpmm/session/identity";
import { exact } from "@lpmm/trading/pricing";
import { decimal, grouped } from "@lpmm/ui/Amount";
import { calibrate, clockStart, useCountdown } from "@lpmm/ui/Clock";
import { useEffect, useState } from "react";
import "./market-depth.css";

type Book = ReturnType<typeof decodeMarketDepth>;
type Reading = { book: Book; clock: ReturnType<typeof calibrate> };
const sources = {
  local: "本地模拟",
  binance: "币安公开行情",
  bitstamp: "Bitstamp 公开行情",
  kraken: "Kraken 公开行情",
  testnet: "币安现货测试网",
} satisfies Record<Book["source"], string>;

export function MarketDepth({ access }: { access: Access }) {
  const [open, toggle] = useState(false);
  return (
    <section className="market-depth" aria-label="场所行情">
      <button type="button" aria-expanded={open} onClick={() => toggle(!open)}>
        <span>BTC/USDT 订单簿</span>
        <span aria-hidden="true">{open ? "收起 −" : "展开 +"}</span>
      </button>
      {open && <Stream access={access} />}
    </section>
  );
}

function Stream({ access }: { access: Access }) {
  const [reading, update] = useState<Reading | null>();
  useEffect(() => {
    let active: AbortController | undefined;
    let timer: number;
    async function read(signal: AbortSignal) {
      const start = clockStart();
      try {
        const { status, body } = await access.request("/trader/depth", { signal });
        signal.throwIfAborted();
        if (status !== 200) throw Error();
        const book = decodeMarketDepth(body);
        update({ book, clock: calibrate(start, book) });
        timer = window.setTimeout(() => read(signal), 1000);
      } catch {
        if (signal.aborted) return;
        update(null);
        timer = window.setTimeout(() => read(signal), 3000);
      }
    }
    function stop() {
      active?.abort();
      window.clearTimeout(timer);
    }
    function resume() {
      stop();
      update(undefined);
      if (document.hidden) return;
      active = new AbortController();
      read(active.signal);
    }
    document.addEventListener("visibilitychange", resume);
    resume();
    return () => {
      stop();
      document.removeEventListener("visibilitychange", resume);
    };
  }, [access]);
  const fresh = useCountdown(reading?.clock);
  if (reading === undefined) return <p role="status">正在读取盘口…</p>;
  if (!reading || !fresh)
    return (
      <p role="status" className="depth-down">
        行情暂不可用，已隐藏盘口，正在自动重试。
      </p>
    );
  const { source, observedAt, bids, asks } = reading.book;
  const max = [...bids, ...asks].reduce((v, row) => {
    const n = exact(row.quantity, 18);
    return n > v ? n : v;
  }, 0n);
  return (
    <>
      <div className="depth-info">
        <span aria-live="polite" aria-atomic="true">
          行情来源 <strong>{sources[source]}</strong>
        </span>
        <time dateTime={observedAt}>
          {observedAt.slice(0, 10)} {observedAt.slice(11, 23)} UTC
        </time>
        <span>单档价量仅供参考，行情与对冲场所可能不同。来源切换后请重新核对报价。</span>
      </div>
      <div className="depth-sides">
        <Levels rows={bids} max={max} side="买" />
        <Levels rows={asks} max={max} side="卖" />
      </div>
    </>
  );
}

function Levels({ rows, max, side }: { rows: Book["bids"]; max: bigint; side: "买" | "卖" }) {
  return (
    <table data-side={side}>
      <caption className="visually-hidden">{side}盘</caption>
      <thead>
        <tr>
          <th scope="col">{side}盘</th>
          <th scope="col">价格 · USDT</th>
          <th scope="col">数量 · BTC</th>
        </tr>
      </thead>
      <tbody>
        {rows.map(({ price, quantity }, index) => (
          <tr key={price}>
            <th scope="row">
              {side} {index + 1}
            </th>
            <td>{grouped(price)}</td>
            <td>
              <i
                aria-hidden="true"
                style={{ width: `${decimal((exact(quantity, 18) * 10000n) / max, 2)}%` }}
              />
              {grouped(quantity)}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}
