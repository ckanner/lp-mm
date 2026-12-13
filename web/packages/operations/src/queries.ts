import { type Clock, calibrate, clockStart, isLive, useCountdown } from "@lpmm/ui/Clock";
import type { RiskSnapshot } from "@lpmm/ui/Exposure";
import { useCallback, useEffect, useRef, useState } from "react";

type Timestamped = Pick<RiskSnapshot, "serverTime" | "asOf" | "revision" | "expiresAt">;
export type Alert = Readonly<{
  id: string;
  source: string;
  text: string;
  since: string;
  observedOnly?: boolean | undefined;
  reference: string;
}>;
export type RiskReport = RiskSnapshot &
  Readonly<{
    source: string;
    halted: boolean;
    alerts: readonly Alert[];
    differenceSummary?: { batch: string; findingCount: string } | undefined;
    differences: readonly {
      asset: string;
      source: string;
      difference: string | null;
      reason: string;
    }[];
  }>;
export type Fill = Readonly<{
  fillId: string;
  quantity: string;
  price: string;
  at: string;
  // Live wire requires this field. Older sample reports omit it.
  proof?: string;
}>;
export type External = Readonly<{
  id: string;
  revision: string;
  venue: string;
  side: "BUY" | "SELL";
  state: "OPEN" | "FILLED" | "UNVERIFIED" | "CANCELLED";
  requested: string;
  confirmed: string;
  held: string;
  lastEvent: string;
  fills: readonly Fill[];
}>;
export type Leg = Readonly<{
  id: string;
  pair: string;
  type: "SPOT" | "FX" | "ANCHOR";
  quantity: string;
  price: string;
  external: readonly External[];
}>;
export type Entry = Readonly<{
  id: string;
  asset: string;
  amount: string;
  debit: string;
  credit: string;
  source: string;
}>;
export type TraceReport = Timestamped &
  Readonly<{
    orderId: string;
    quoteId: string;
    party: string;
    side: "BUY" | "SELL";
    quantity: string;
    price: string;
    amount: string;
    pair: string;
    filledAt: string;
    obligationId: string;
    legs: readonly Leg[];
    entries: readonly Entry[];
    evidence: readonly { id: string; source: string; asset: string; amount: string }[];
    batch: null | Readonly<{
      zone: string;
      id: string;
      asOf: string;
      entity: string;
      cursor: string;
      checks: readonly {
        code: string;
        label: string;
        state: "MATCHED" | "DIFFERENCE" | "UNVERIFIED";
        reason: string;
      }[];
    }>;
  }>;
export interface QueryGateway {
  risk(signal: AbortSignal): Promise<RiskReport | undefined>;
  trace(reference: string, signal: AbortSignal): Promise<TraceReport | undefined>;
}
export const utc = (value: string) => value.replace("T", " ").replace("Z", " UTC");
export const validReference = (value: string) => /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(value);
// Trace searches also accept an external fill key. Operation IDs and other
// inputs keep their shorter grammar, even when a reference contains a slash.
export const validTraceReference = (value: string) =>
  /^[A-Za-z0-9][A-Za-z0-9_./:-]{0,127}$/.test(value);
export function hasTraceDetail(report: TraceReport, reference: string) {
  return (
    report.evidence.some((item) => item.id === reference) ||
    report.entries.some((row) => row.id === reference) ||
    report.legs.some((leg) =>
      leg.external.some((order) => order.fills.some((fill) => fill.fillId === reference)),
    )
  );
}
export function contains(report: TraceReport, reference: string) {
  return (
    [report.orderId, report.quoteId, report.obligationId, report.batch?.id].includes(reference) ||
    report.legs.some(
      (leg) => leg.id === reference || leg.external.some((order) => order.id === reference),
    ) ||
    hasTraceDetail(report, reference)
  );
}

export class NoReadAccess extends Error {}
export class Ambiguous extends Error {}
export class TraceChanged extends Error {}

// Poll after the previous read finishes. A stale valuation can have
// zero remaining lifetime, which is never a request to retry immediately.
const refreshMs = 2_000;
const maxBackoffMs = 30_000;

export function useSnapshot<T extends Timestamped>(
  read: (signal: AbortSignal) => Promise<T | undefined>,
  autoRefresh = false,
) {
  const [data, show] = useState<{ snapshot: T; clock: Clock }>();
  const [issue, report] = useState("");
  const [loading, setLoading] = useState(true);
  const active = useRef<AbortController | null>(null);
  const version = useRef(0n);
  const asOf = useRef("");
  const seconds = useCountdown(data?.clock);
  const timer = useRef<number | undefined>(undefined);
  const delay = useRef(refreshMs);
  const denied = useRef(false);
  const cancel = useCallback(() => {
    window.clearTimeout(timer.current);
    active.current?.abort();
  }, []);
  const refresh = useCallback(
    async function run(background = false) {
      if (autoRefresh && document.hidden) return;
      cancel();
      const request = new AbortController();
      active.current = request;
      const sent = clockStart();
      if (!background) setLoading(true);
      let accepted = false;
      try {
        const snapshot = await read(request.signal);
        if (request.signal.aborted) return;
        if (!snapshot) {
          show(undefined);
          report("未找到匹配的授权记录，请核对编号。");
        } else if (
          BigInt(snapshot.revision) <= version.current ||
          snapshot.asOf < asOf.current ||
          snapshot.asOf > snapshot.serverTime
        ) {
          report("返回版本未更新，已保留最后可信记录。");
        } else {
          version.current = BigInt(snapshot.revision);
          asOf.current = snapshot.asOf;
          show({ snapshot, clock: calibrate(sent, snapshot) });
          accepted = true;
          denied.current = false;
          report("");
        }
      } catch (error) {
        if (request.signal.aborted) return;
        if (error instanceof NoReadAccess) {
          denied.current = true;
          show(undefined);
          report("查阅权限已失效，已清除上次记录。");
        } else if (error instanceof Ambiguous) {
          show(undefined);
          report("此编号关联多笔订单，请改用完整订单号。");
        } else if (error instanceof TraceChanged) {
          show(undefined);
          report("追溯资料已变化，请按原编号刷新链路。");
        } else {
          report("读取失败，请稍后刷新。");
        }
      }
      active.current = null;
      setLoading(false);
      if (autoRefresh && !denied.current) {
        delay.current = accepted ? refreshMs : Math.min(delay.current * 2, maxBackoffMs);
        timer.current = window.setTimeout(() => run(true), delay.current);
      }
    },
    [autoRefresh, cancel, read],
  );
  useEffect(() => {
    function visibility() {
      if (document.hidden) cancel();
      else if (!denied.current) refresh();
    }
    if (autoRefresh) document.addEventListener("visibilitychange", visibility);
    refresh();
    return () => {
      document.removeEventListener("visibilitychange", visibility);
      cancel();
    };
  }, [autoRefresh, cancel, refresh]);
  return {
    refresh: () => refresh(),
    snapshot: data?.snapshot,
    issue,
    loading,
    stale: !!issue || !isLive(seconds) || (autoRefresh && loading),
  };
}
