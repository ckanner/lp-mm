import type { Order, OrderResult, Problem, Quote, QuoteRequest, Receipt } from "@lpmm/contracts";
import { journal, type Subject } from "@lpmm/session/intent";
import {
  type Clock,
  calibrate,
  clockStart,
  isLive,
  secondsLeft,
  useCountdown,
} from "@lpmm/ui/Clock";
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { exact, type Market, pair, preview, quoteSide } from "./pricing";

// A gateway is bound by the host to one authenticated principal and account.
// No retrying write or implicit replay on reconnect is permitted.
export interface Gateway {
  quote(request: QuoteRequest, signal: AbortSignal): Promise<Quote | Problem>;
  refresh(quoteId: string, signal: AbortSignal): Promise<Quote | Problem>;
  place(intent: Order): Promise<OrderResult>;
  lookup(clientOrderId: string): Promise<Receipt | undefined>;
}

export type Account = Readonly<{ subject: Subject; name: string; gateway: Gateway }>;
export type Snapshot = Readonly<{ quote: Quote; clock: Clock }>;
type Open =
  | { kind: "draft" }
  | { kind: "loading" }
  | { kind: "offline" }
  | { kind: "failed"; code: string; requestId?: string | undefined }
  | { kind: "ready"; snapshot: Snapshot };
export type Outcome =
  | { kind: "pending"; id: string; phase: "posting" | "checking" | "unknown" }
  | { kind: "rejected"; code: string; previous: Snapshot; refresh: boolean }
  | { kind: "filled"; receipt: Receipt; review: boolean; previous?: Snapshot | undefined };
type Stage = Open | Outcome | { kind: "unavailable" };

function restored(account: Account, opening: Snapshot | undefined): Stage {
  try {
    const id = journal(account.subject).pending();
    if (id) return { kind: "pending", id, phase: "unknown" };
  } catch {
    return { kind: "unavailable" };
  }
  return opening ? { kind: "ready", snapshot: opening } : { kind: "draft" };
}

function matches(intent: Order, receipt: Receipt, market: Market) {
  const p = market.precision;
  return (
    intent.quoteId === receipt.quoteId &&
    exact(intent.seenPrice, p.price) === exact(receipt.price, p.price) &&
    exact(intent.quantity, p.quantity) === exact(receipt.quantity, p.quantity)
  );
}

// Replayed receipts and conflicts are historical facts. Never refresh a
// ladder below the highest revision already observed for the same quote.
function floor(snapshot: Snapshot, revision: string | undefined): Snapshot {
  if (!revision || BigInt(revision) <= BigInt(snapshot.quote.revision)) return snapshot;
  return { ...snapshot, quote: { ...snapshot.quote, revision } };
}

// Mount a fresh instance on each change of subject. Abort reads on context
// changes. A write in flight remains bound to the old subject's lookup key.
export function useTrade(account: Account, market: Market, opening?: Snapshot) {
  const { gateway, subject } = account;
  const [stage, setStage] = useState<Stage>(() => restored(account, opening));
  const current = useRef(stage);
  const read = useRef<AbortController | null>(null);
  const retry = useRef<string | undefined>(undefined);
  const original = useRef<{ intent: Order; snapshot: Snapshot } | undefined>(undefined);
  const active = useRef(true);
  const seconds = useCountdown(
    stage.kind === "ready"
      ? stage.snapshot.clock
      : stage.kind === "filled"
        ? stage.previous?.clock
        : undefined,
  );
  useEffect(() => {
    active.current = true;
    return () => {
      active.current = false;
      read.current?.abort();
    };
  }, []);

  function change(next: Stage) {
    // A second event in the same React batch already sees the new stage.
    current.current = next;
    setStage(next);
  }

  const waiting = stage.kind === "pending" && stage.phase !== "posting" ? stage.id : undefined;
  useLayoutEffect(() => {
    if (!waiting) return;
    return journal(subject).onRejection(waiting, () => {
      const next = { kind: "draft" } as const;
      current.current = next;
      setStage(next);
    });
  }, [subject, waiting]);

  function clear() {
    if (current.current.kind === "pending") return;
    read.current?.abort();
    change({ kind: "draft" });
  }

  async function request(
    input: QuoteRequest,
    previous?: Snapshot,
    derive?: {
      issue: (signal: AbortSignal) => Promise<Quote | Problem>;
      valid: (quote: Quote) => boolean;
    },
  ) {
    if (current.current !== stage || stage.kind === "pending" || stage.kind === "loading") return;
    if (!navigator.onLine) {
      change({ kind: "offline" });
      return;
    }
    const abort = new AbortController();
    read.current = abort;
    change({ kind: "loading" });
    const sent = clockStart();
    try {
      const response = await (derive
        ? derive.issue(abort.signal)
        : previous
          ? gateway.refresh(previous.quote.quoteId, abort.signal)
          : gateway.quote(input, abort.signal));
      if (abort.signal.aborted) return;
      if ("code" in response) {
        // Only a fresh inquiry has a rejection keyed by its request ID.
        // Re-reading a quote and overriding an existing price have other keys.
        const requestId =
          !previous &&
          !derive &&
          ["MARKET_CLOSED", "LIMIT_EXCEEDED", "NO_QUOTE", "INVENTORY_UNKNOWN"].includes(
            response.code,
          )
            ? response.requestId
            : undefined;
        change({ kind: "failed", code: response.code, requestId });
        return;
      }
      const stale =
        previous &&
        (response.quoteId !== previous.quote.quoteId ||
          response.expiresAt !== previous.quote.expiresAt ||
          BigInt(response.revision) < BigInt(previous.quote.revision));
      if (
        stale ||
        response.pair !== pair(market) ||
        response.side !== input.side ||
        (derive && !derive.valid(response))
      ) {
        change({ kind: "failed", code: "NO_QUOTE" });
        return;
      }
      const updated = calibrate(sent, response);
      const prior = derive && stage.kind === "ready" ? stage.snapshot : previous;
      const clock =
        prior && secondsLeft(prior.clock) <= secondsLeft(updated) ? prior.clock : updated;
      change({ kind: "ready", snapshot: { quote: response, clock } });
    } catch {
      if (!abort.signal.aborted) change({ kind: "failed", code: "NO_QUOTE" });
    }
  }

  function unknown(id: string) {
    change({ kind: "pending", phase: "unknown", id });
  }

  function succeed(id: string, receipt: Receipt, requiresReview: boolean) {
    if (receipt.clientOrderId !== id) {
      unknown(id);
      return;
    }
    const prior = original.current;
    const review =
      requiresReview ||
      !prior ||
      receipt.pair !== pair(market) ||
      receipt.side !== prior.snapshot.quote.side ||
      !matches(prior.intent, receipt, market);
    const previous = prior ? floor(prior.snapshot, receipt.revision) : undefined;
    journal(subject).release(id);
    retry.current = undefined;
    change({ kind: "filled", receipt, review, previous });
  }

  async function submit(quantity: string) {
    if (stage.kind !== "ready" || current.current !== stage) return;
    const { snapshot } = stage;
    const { quote, clock } = snapshot;
    if (!isLive(secondsLeft(clock))) return;
    const price = preview(quote.levels, quantity, quoteSide(quote.side), market.precision);
    if (!price) return;
    if (!navigator.onLine) {
      change({ kind: "offline" });
      return;
    }
    let intent: Order;
    try {
      const id = retry.current ?? crypto.randomUUID();
      if (!journal(subject).reserve(id)) {
        change(restored(account, undefined));
        return;
      }
      intent = Object.freeze({
        clientOrderId: id,
        quoteId: quote.quoteId,
        quantity,
        seenPrice: price.level.price,
      });
    } catch {
      change({ kind: "unavailable" });
      return;
    }
    const id = intent.clientOrderId;
    original.current = { intent, snapshot };
    change({ kind: "pending", id, phase: "posting" });
    try {
      const result = await gateway.place(intent);
      const refused = result.state === "rejected" && result.clientOrderId === id;
      if (refused) journal(subject).reject(id);
      if (!active.current) return;
      if (result.state === "filled") {
        succeed(id, result.receipt, result.requiresReview);
      } else if (refused) {
        retry.current = id;
        change({
          kind: "rejected",
          code: result.problem.code,
          previous: floor(snapshot, result.problem.currentQuote?.revision),
          refresh: result.next === "refresh",
        });
      } else unknown(id);
    } catch {
      if (active.current) unknown(id);
    }
  }

  async function lookup() {
    if (stage.kind !== "pending" || stage.phase !== "unknown" || current.current !== stage) return;
    const { id } = stage;
    const checking = { kind: "pending", id, phase: "checking" } as const;
    change(checking);
    try {
      const receipt = await gateway.lookup(id);
      if (!active.current || current.current !== checking) return;
      if (receipt) succeed(id, receipt, false);
      else unknown(id);
    } catch {
      if (active.current && current.current === checking) unknown(id);
    }
  }

  return { stage, seconds, clear, request, submit, lookup };
}

export type Trade = ReturnType<typeof useTrade>;
