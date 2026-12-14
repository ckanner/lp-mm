import { Customer } from "@lpmm/trading/Customer";
import { useLayoutEffect, useRef, useState } from "react";
import { customerAccount, orders } from "./sampleAccount";
import { btc, type Demo, hkd, localVenue } from "./venue";

function sample(single: boolean) {
  const demo = { single, outcome: "normal" };
  const first = localVenue(
    btc,
    {
      BUY: [
        { quantity: "0.05", price: "70070.00" },
        { quantity: "0.10", price: "70090.00" },
        { quantity: "0.20", price: "70130.00" },
      ],
      SELL: [
        { quantity: "0.05", price: "69924.00" },
        { quantity: "0.10", price: "69907.00" },
        { quantity: "0.20", price: "69873.00" },
      ],
    },
    demo,
    orders,
  );
  const second = localVenue(
    hkd,
    {
      BUY: [
        { quantity: "50000.00", price: "7.8090" },
        { quantity: "100000.00", price: "7.8100" },
        { quantity: "200000.00", price: "7.8110" },
      ],
      SELL: [
        { quantity: "50000.00", price: "7.7910" },
        { quantity: "100000.00", price: "7.7900" },
        { quantity: "200000.00", price: "7.7890" },
      ],
    },
    demo,
    orders,
  );
  const markets = [
    { market: btc, account: { ...customerAccount, gateway: first.gateway } },
    { market: hkd, account: { ...customerAccount, gateway: second.gateway } },
  ] as const;
  const initial = single || orders.size > 0 ? {} : { initial: first.opening() };
  return { demo, markets, initial };
}

export default function CustomerSample({ single }: { single: boolean }) {
  // Opening a demo allocates IDs and records a fill in the shared archive.
  // Only a committed mount may do that, once per keyed review view.
  const opened = useRef(false);
  const [state, setState] = useState<ReturnType<typeof sample>>();
  useLayoutEffect(() => {
    if (opened.current) return;
    opened.current = true;
    setState(sample(single));
  }, [single]);
  if (!state) return null;
  const { demo, markets, initial } = state;
  return <Customer markets={markets} {...initial} controls={<Scenarios demo={demo} />} />;
}
function Scenarios({ demo }: { demo: Demo }) {
  return (
    <aside className="sample-scenarios" aria-label="评审设置">
      <label>
        下一笔模拟结果
        <select
          defaultValue={demo.outcome}
          onChange={(e) => {
            demo.outcome = e.target.value;
          }}
        >
          <option value="normal">正常成交</option>
          <option value="interrupted">回执中断</option>
          <option value="limit">限额拒绝</option>
          <option value="changed">价格变化</option>
        </select>
      </label>
      <p>
        {demo.single
          ? "单次报价样例。首笔成交后关闭余量。"
          : "多次报价样例。成交后需主动选择是否继续。"}
      </p>
    </aside>
  );
}
