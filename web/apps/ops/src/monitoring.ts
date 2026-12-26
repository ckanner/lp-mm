import type { CashSnapshot } from "@lpmm/operations/ledger";
import {
  contains,
  type QueryGateway,
  type RiskReport,
  type TraceReport,
} from "@lpmm/operations/queries";
import type { ReviewCase } from "@lpmm/operations/review";
import { decimal } from "@lpmm/ui/Amount";
import { traces } from "./traces";

export type ReadScenario = "normal" | "old" | "expired" | "failure";
const epoch = Date.parse("2026-12-12T13:10:00.000Z");
const iso = (offset: number) => new Date(epoch + offset).toISOString();

function attachCash(trace: TraceReport, book: CashSnapshot) {
  const sources = book.sources.filter(
    (row) => row.related === trace.orderId || row.related === trace.obligationId,
  );
  const added = book.journal.filter(
    (entry) =>
      sources.some((source) => source.id === entry.source) &&
      !trace.entries.some((line) => line.id === entry.id),
  );
  return {
    ...trace,
    entries: [
      ...trace.entries,
      ...added.map(({ id, source, asset, amount, debit, credit }) => ({
        id,
        source,
        asset,
        amount,
        debit,
        credit,
      })),
    ],
    evidence: [
      ...trace.evidence,
      ...added
        .filter((row) => !row.allocationOf)
        .map((row) => ({
          id: row.proof,
          source: row.source,
          asset: row.asset,
          amount: row.amount,
        })),
    ],
  };
}

// Only the isolated two-decimal SPOT-A preview uses these fixture rates.
function attachReview(trace: TraceReport, current: ReviewCase): TraceReport {
  if (!trace.legs.some((leg) => leg.external.some((order) => order.id === current.external.id)))
    return trace;
  const entries = [...trace.entries],
    evidence = [...trace.evidence];
  for (const row of current.evidence) {
    const { fill } = row;
    if (!fill || entries.some((entry) => entry.source === fill.fillId)) continue;
    const source = fill.fillId;
    const amount = decimal(BigInt(fill.quantity.replace(".", "")) * 70000n, 2);
    entries.push(
      {
        id: `J-B-${source}`,
        source,
        asset: "BTC",
        amount: fill.quantity,
        debit: "现货 A 账户",
        credit: "BTC 交易户",
      },
      {
        id: `J-U-${source}`,
        source,
        asset: "USDT",
        amount,
        debit: "USDT 交易户",
        credit: "现货 A 账户",
      },
    );
    evidence.push({ id: row.proof, source: `成交 ${source}`, asset: "BTC", amount: fill.quantity });
  }
  return {
    ...trace,
    entries,
    evidence,
    legs: trace.legs.map((leg) => ({
      ...leg,
      external: leg.external.map((order) =>
        order.id === current.external.id ? current.external : order,
      ),
    })),
  };
}
export function localMonitoring(readCash?: () => CashSnapshot, readReview?: () => ReviewCase) {
  const started = Date.now();
  let revision = 61n;
  let scenario: ReadScenario = "normal";
  function stamp(mode: ReadScenario) {
    const elapsed = Date.now() - started;
    if (mode === "failure") throw Error("模拟读取失败");
    const old = mode === "old";
    const asOf = elapsed - (old ? 60000 : mode === "expired" ? 40000 : 0);
    return {
      revision: String(old ? revision - 1n : ++revision),
      serverTime: iso(elapsed),
      asOf: iso(asOf),
      expiresAt: iso(asOf + 30000),
    };
  }
  const gateway: QueryGateway = {
    async risk(signal) {
      signal.throwIfAborted();
      const time = stamp(scenario);
      const due = Date.parse(time.asOf) >= epoch + 10000;
      const review = readReview?.();
      const confirmed = BigInt((review?.external.confirmed ?? "0.04").replace(".", ""));
      const unhedged = 10n - confirmed;
      const pending = review?.external.held ?? "0.06";
      const status = review?.external.state ?? "UNVERIFIED";
      const report: RiskReport = {
        ...time,
        source: "现货 A · 外汇 B · 银行对账",
        halted: false,
        aggregate: {
          asset: "USD",
          exposure: decimal(5000n + 70080n * unhedged, 2),
          limit: "100000.00",
          combined: decimal(5000n + 70080n * unhedged, 2),
        },
        alerts:
          status === "UNVERIFIED"
            ? [
                {
                  id: "AL-091",
                  source: "现货 A 回报中断",
                  text: `${pending} BTC 未确认，仍计入在途。只核查原单，不补发。`,
                  since: "2026-12-12T13:02:12.000Z",
                  reference: "H-7016",
                },
              ]
            : [],
        differences: [
          { asset: "USDT", source: "现货 A", difference: "-2.80", reason: "手续费凭据待查" },
          { asset: "HKD", source: "银行", difference: null, reason: "尚无同一截止时点的回单" },
        ],
        positions: [
          {
            pair: "BTC/USDT",
            net: decimal(-unhedged, 2),
            band: "0.00",
            pending,
            side: "BUY",
            sendable: review?.sendable ?? "0.00",
            averagePrice: "70080.00",
            realized: decimal(80n * confirmed, 2),
            unrealized: decimal(-20n * unhedged, 2),
            limit: "0.50",
            reason:
              status === "FILLED" ? "SETTLED" : status === "CANCELLED" ? "OVER_BAND" : "UNVERIFIED",
            externalOrderId: "H-7016",
            since: "2026-12-12T13:02:12.000Z",
          },
          {
            pair: "USDT/USD",
            net: "50.00",
            band: "100.00",
            pending: "20.00",
            side: "SELL",
            sendable: due ? "30.00" : "0.00",
            averagePrice: "1.0000",
            realized: "0.00",
            unrealized: "-0.03",
            limit: "500000.00",
            reason: due ? "DUE" : "WAITING",
            since: iso(-20000),
            dueAt: iso(10000),
          },
        ],
        balances: [
          {
            asset: "USDT",
            net: null,
            bank: null,
            venue: decimal(5000000n - (confirmed - 4n) * 70000n, 2),
            broker: null,
            margin: null,
            custody: null,
            client: null,
          },
          {
            asset: "HKD",
            net: "118500.00",
            bank: "30000.00",
            venue: null,
            broker: "90000.00",
            margin: "1500.00",
            custody: null,
            client: null,
          },
          {
            asset: "USD",
            net: "523800.00",
            bank: "500000.00",
            venue: null,
            broker: "25000.00",
            margin: "1200.00",
            custody: null,
            client: null,
          },
        ],
      };
      return report;
    },
    async trace(reference, signal) {
      signal.throwIfAborted();
      const available = readCash ? traces.map((row) => attachCash(row, readCash())) : traces;
      const reviewed = readReview
        ? available.map((row) => attachReview(row, readReview()))
        : available;
      const report = reviewed.find((row) => contains(row, reference));
      return report && { ...report, ...stamp("normal") };
    },
  };
  return {
    gateway,
    choose: (mode: ReadScenario) => {
      scenario = mode;
    },
  };
}
