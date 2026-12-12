import type { Inquiry } from "@lpmm/trading/Dealer";
import type { Market, Side, SourceLevel } from "@lpmm/trading/pricing";
import { TraderDesk } from "@lpmm/trading/TraderDesk";
import { calibrate, clockStart } from "@lpmm/ui/Clock";
import { useState } from "react";
import { localHalt, localManual, localRisk } from "./dealerDesk";
import { customerAccount, delegatedReceipts } from "./sampleAccount";
import { btc, hkd, localVenue } from "./venue";

type Row = readonly [quantity: string, ask: string, bid: string, buy: string, sell: string];
function sample(
  id: string,
  name: string,
  owner: string,
  market: Market,
  side: Side,
  quantity: string,
  received: string,
  rows: readonly Row[],
  internal = false,
): Inquiry {
  const BUY: SourceLevel[] = rows.map(([quantity, price, , indicative]) => ({
    quantity,
    price,
    indicative,
  }));
  const SELL: SourceLevel[] = rows.map(([quantity, , price, , indicative]) => ({
    quantity,
    price,
    indicative,
  }));
  const indicative = (level: SourceLevel) => ({
    quantity: level.quantity,
    price: level.indicative,
  });
  const target = internal ? "house-01" : id === "R-3208" ? customerAccount.subject.account : "B";
  const venue = localVenue(
    market,
    { BUY: BUY.map(indicative), SELL: SELL.map(indicative) },
    { single: true, outcome: "normal" },
    target === customerAccount.subject.account ? delegatedReceipts : new Map(),
  );
  const now = Date.now();
  return {
    id,
    market,
    side,
    quantity,
    received,
    owner,
    internal,
    version: "V-24.6",
    account: {
      name,
      gateway: venue.gateway,
      subject: { organization: "DEMO-HK", principal: "DEMO-DEALER", account: target },
    },
    ...(!internal ? { manual: localManual(target, market, { BUY, SELL }, venue) } : {}),
    source: {
      name: "本地合成盘",
      serial: `MD-${id.slice(2)}`,
      timestamp: received,
      clock: calibrate(clockStart(), {
        serverTime: new Date(now).toISOString(),
        expiresAt: new Date(now + 300000).toISOString(),
      }),
      BUY,
      SELL,
    },
  };
}

export default function DealerSample() {
  const [inquiries] = useState(() => [
    sample("R-3208", "澄海资本", "澄海资本（香港）", btc, "BUY", "0.10", "13:04:30", [
      ["0.05", "70000.00", "69994.00", "70070.00", "69924.00"],
      ["0.10", "70040.00", "69960.00", "70090.00", "69907.00"],
      ["0.15", "70070.00", "69930.00", "70110.00", "69891.00"],
      ["0.20", "70100.00", "69900.00", "70130.00", "69873.00"],
    ]),
    sample("R-3207", "南湾资产", "南湾资产管理", hkd, "SELL", "200000.00", "13:04:21", [
      ["50000.00", "7.8010", "7.7990", "7.8090", "7.7910"],
      ["100000.00", "7.8030", "7.7970", "7.8100", "7.7900"],
      ["200000.00", "7.8050", "7.7950", "7.8110", "7.7890"],
      ["300000.00", "7.8070", "7.7930", "7.8120", "7.7880"],
    ]),
    sample(
      "R-3206",
      "内部账户 01",
      "内部交易主体",
      { ...btc, base: "ETH" },
      "BUY",
      "2.00",
      "13:03:58",
      [
        ["1.00", "3580.00", "3579.80", "3583.60", "3576.20"],
        ["2.00", "3581.00", "3578.80", "3584.10", "3575.70"],
        ["5.00", "3582.00", "3577.80", "3584.70", "3575.00"],
        ["10.00", "3583.00", "3576.80", "3585.30", "3574.50"],
      ],
      true,
    ),
  ]);
  return <TraderDesk inquiries={inquiries} port={localHalt} positions={localRisk} />;
}
