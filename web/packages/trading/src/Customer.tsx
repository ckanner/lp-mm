import type { Quote, QuoteRequest, Receipt } from "@lpmm/contracts";
import { AmountInput, AmountText, decimal, grouped, units } from "@lpmm/ui/Amount";
import { isLive } from "@lpmm/ui/Clock";
import { type ReactNode, useState } from "react";
import { Instrument, isOutcome, QuoteStatus, ResultPanel, SideControl, Total } from "./Common";
import { direction, exact, type Market, pair, preview, quoteSide, type Side } from "./pricing";
import { type Account, type Snapshot, type Trade, useTrade } from "./trade";

export type CustomerMarket = Readonly<{ market: Market; account: Account }>;
type Props = {
  markets: readonly [CustomerMarket, ...CustomerMarket[]];
  initial?: { snapshot: Snapshot; receipt: Receipt };
  controls?: ReactNode;
};

export function Customer({ markets, initial, controls }: Props) {
  const [selected, set] = useState<string>();
  const current = markets.find((item) => pair(item.market) === selected) ?? markets[0];
  return (
    <main className="terminal customer">
      <CustomerTicket
        key={JSON.stringify([pair(current.market), current.account.subject])}
        instrument={current}
        chooser={
          <label>
            交易币对
            <select
              aria-label="交易币对"
              value={pair(current.market)}
              onChange={(e) => set(e.target.value)}
            >
              {markets.map(({ market }) => (
                <option key={pair(market)} value={pair(market)}>
                  {market.base} / {market.counter}
                </option>
              ))}
            </select>
          </label>
        }
        initial={selected ? undefined : initial}
        controls={controls}
      />
    </main>
  );
}

function CustomerTicket({
  instrument,
  chooser,
  initial,
  controls,
}: {
  instrument: CustomerMarket;
  chooser: ReactNode;
  initial: Props["initial"];
  controls: ReactNode;
}) {
  const { market, account } = instrument;
  const p = market.precision;
  const trade = useTrade(account, market, initial?.snapshot);
  const [side, setSide] = useState<Side>(() => quoteSide(initial?.snapshot.quote.side ?? "BUY"));
  const [quantity, edit] = useState(initial?.receipt.quantity ?? "");
  const [requestValue, setSize] = useState("");
  const [measure, setMeasure] = useState<"quantity" | "amount">("quantity");
  const [recent, setRecent] = useState(initial?.receipt);
  const { stage, seconds } = trade;

  function reset() {
    trade.clear();
    edit("");
    setSize("");
    setRecent(undefined);
  }
  function switchSide(next: Side) {
    if (next === side) return;
    reset();
    setSide(next);
  }
  const complete = isOutcome(stage);
  const title = (
    <div className="trade-title">
      <div>
        <p className="eyebrow">机构交易　/　{account.name}</p>
        <h1>
          {stage.kind === "filled"
            ? "成交回执"
            : stage.kind === "pending"
              ? "订单查证"
              : "深度下单"}
        </h1>
      </div>
      {!complete && chooser}
    </div>
  );
  if (complete)
    return (
      <>
        {title}
        <ResultPanel
          trade={trade}
          market={market}
          name={account.name}
          onReset={reset}
          onRepeat={(receipt) => {
            setRecent(receipt);
            edit("");
          }}
        />
      </>
    );
  const quote = stage.kind === "ready" ? stage.snapshot.quote : undefined;
  const price = quote && preview(quote.levels, quantity, side, p);
  const enabled = isLive(seconds);
  const byQuantity = measure === "quantity";
  const invalid = requestValue !== "" && !units(requestValue, p[measure]);
  function request() {
    const common = { pair: pair(market), side };
    let input: QuoteRequest = common;
    if (requestValue)
      input = byQuantity
        ? { ...common, quantity: requestValue }
        : { ...common, amount: requestValue };
    edit(byQuantity ? requestValue : "");
    setRecent(undefined);
    trade.request(input);
  }
  return (
    <>
      {title}
      <div className="client-grid">
        <section className="trade-panel client-depth">
          <div className="trade-heading">
            <h2>
              <Instrument market={market} />
            </h2>
            <SideControl side={side} onSide={switchSide} />
          </div>
          <QuoteStatus trade={trade} />
          {quote ? (
            <>
              <div className="depth-stats">
                <div>
                  <span>累计已成交</span>
                  <b>
                    <AmountText value={quote.usedQuantity} unit={market.base} />
                  </b>
                </div>
                <div>
                  <span>剩余可{direction(side)}</span>
                  <b>
                    <AmountText value={quote.remainingQuantity} unit={market.base} />
                  </b>
                </div>
              </div>
              {quote.levels.length > 0 ? (
                <>
                  <QuoteLadder
                    quote={quote}
                    market={market}
                    selected={price?.level}
                    enabled={enabled}
                    trade={trade}
                  />
                  <p className="trade-note">
                    各档显示本次最多可{direction(side)}
                    的数量，不能相加。点击档位按钮会直接提交该数量。
                  </p>
                </>
              ) : (
                <p role="status" className="warning">
                  本张报价已无余量，请重新询价。
                </p>
              )}
            </>
          ) : (
            <div className="waiting">
              <h3>{stage.kind === "loading" ? "正在询价" : "等待询价"}</h3>
              <p>询价后可查看本机构的分档报价和有效期。</p>
            </div>
          )}
        </section>
        <section className="trade-panel ticket">
          <div className="trade-heading">
            <h2>{quote ? "自定数量" : "请求报价"}</h2>
            <span className="tag" data-side={side}>
              {direction(side)} {market.base}
            </span>
          </div>
          {quote ? (
            <>
              <AmountInput
                label={`本次${direction(side)}数量`}
                unit={market.base}
                value={quantity}
                onValue={edit}
                issue={quantity !== "" && !price ? "请输入精度及可用范围内的正数。" : undefined}
              />
              <div className="ticket-price">
                <span>适用单价</span>
                <b>
                  <AmountText value={price?.level.price ?? "—"} unit={market.counter} />
                </b>
              </div>
              <Total side={side} value={price?.total} unit={market.counter} />
              <button
                type="button"
                className="primary"
                disabled={!enabled || !price}
                onClick={() => trade.submit(quantity)}
              >
                确认{direction(side)} {market.base}
              </button>
              <button type="button" className="secondary" onClick={reset}>
                重新询价
              </button>
            </>
          ) : (
            <>
              <label className="select-row">
                询价方式
                <select
                  value={measure}
                  onChange={(e) => {
                    setMeasure(e.target.value === "amount" ? "amount" : "quantity");
                    setSize("");
                  }}
                >
                  <option value="quantity">按数量</option>
                  <option value="amount">按金额</option>
                </select>
              </label>
              <AmountInput
                label={byQuantity ? "询价数量（选填）" : "询价金额（选填）"}
                unit={byQuantity ? market.base : market.counter}
                value={requestValue}
                onValue={(text) => {
                  trade.clear();
                  setSize(text);
                }}
                issue={invalid ? "请输入符合精度的正数，或留空。" : undefined}
              />
              <button
                type="button"
                className="primary"
                disabled={stage.kind === "loading" || invalid}
                onClick={request}
              >
                获取报价
              </button>
              <p className="trade-note">可留空获取分档报价。询价不提交订单。</p>
            </>
          )}
        </section>
      </div>
      {recent && (
        <section className="recent" aria-label="上笔成交">
          <h2>上笔成交</h2>
          <span>{recent.orderId}</span>
          <span>
            {direction(quoteSide(recent.side))}{" "}
            <AmountText value={recent.quantity} unit={market.base} />
          </span>
          <span>
            单价 <AmountText value={recent.price} unit={market.counter} />
          </span>
          <strong>
            <AmountText value={recent.amount} unit={market.counter} />
          </strong>
        </section>
      )}
      {controls}
    </>
  );
}

function QuoteLadder({
  quote,
  market,
  selected,
  enabled,
  trade,
}: {
  quote: Quote;
  market: Market;
  selected: Quote["levels"][number] | undefined;
  enabled: boolean;
  trade: Trade;
}) {
  const action = direction(quoteSide(quote.side));
  const scale = market.precision.quantity;
  const used = exact(quote.usedQuantity, scale);
  return (
    <table className="ladder quotes">
      <caption className="visually-hidden">{action}分档报价</caption>
      <thead>
        <tr>
          <th scope="col">
            累计上限
            <br />
            {market.base}
          </th>
          <th scope="col">
            可{action}
            <br />
            {market.base}
          </th>
          <th scope="col">
            单价
            <br />
            {market.counter}
          </th>
          <th scope="col">按档提交</th>
        </tr>
      </thead>
      <tbody>
        {quote.levels.map((level) => (
          <tr key={level.quantity} aria-current={selected === level}>
            <td>{grouped(decimal(used + exact(level.quantity, scale), scale))}</td>
            <td>{grouped(level.quantity)}</td>
            <td>
              <b>{grouped(level.price)}</b>
            </td>
            <td>
              <button
                type="button"
                disabled={!enabled}
                aria-label={`按档${action} ${level.quantity} ${market.base}，单价 ${level.price} ${market.counter}`}
                onClick={() => trade.submit(level.quantity)}
              >
                {action} {grouped(level.quantity)}
              </button>
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}
