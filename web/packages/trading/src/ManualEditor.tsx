import { AmountInput, AmountText } from "@lpmm/ui/Amount";
import { useState } from "react";
import { checkChange } from "./manual";
import { type Market, pair, type Side } from "./pricing";

export function ManualEditor({
  market,
  side,
  cost,
  price,
  maximum,
  submit,
  cancel,
}: {
  market: Market;
  side: Side;
  cost: string;
  price: string;
  maximum: string;
  submit: (value: string, reason: string) => void;
  cancel: () => void;
}) {
  const [candidate, setPrice] = useState("");
  const [reason, setReason] = useState("");
  const check = checkChange(candidate, price, cost, side, market, maximum);
  return (
    <section className="manual-review" aria-label="调整单价">
      <div className="trade-heading">
        <h3>调整单价</h3>
        <span>偏离上限 {maximum} bp</span>
      </div>
      <p className="trade-note">
        直接交易腿 {pair(market)} · 成本 {cost} · 原单价 {price}
      </p>
      <AmountInput
        label="拟改后单价"
        value={candidate}
        unit={market.counter}
        onValue={setPrice}
        issue={candidate ? check.issue : undefined}
      />
      <div className="ticket-price">
        <span>较原价偏离</span>
        <b>
          <AmountText value={check.difference} unit={market.counter} />
        </b>
      </div>
      <label>
        改价原因
        <textarea
          value={reason}
          maxLength={120}
          rows={2}
          onChange={(e) => setReason(e.target.value)}
        />
      </label>
      <button
        className="primary"
        type="button"
        disabled={!!check.issue || !reason.trim()}
        onClick={() => submit(candidate, reason.trim())}
      >
        生成单档手工报价
      </button>
      <button className="secondary" type="button" onClick={cancel}>
        取消改价
      </button>
    </section>
  );
}
