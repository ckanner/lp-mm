import * as wire from "@lpmm/contracts/operations";
import { TraceChanged } from "@lpmm/operations/queries";
import { distinct } from "./Items";

type Report = ReturnType<typeof wire.trace>;
type Order = Report["legs"][number]["external"][number];
type Joined = Omit<Order, "fills"> & { fills: Order["fills"][number][] };

// JSON object member order is irrelevant. Array order (including all legs
// and batch checks) is part of the snapshot, even on pages with no orders.
function key(data: unknown) {
  return JSON.stringify(data, (_, value) =>
    value && typeof value === "object" && !Array.isArray(value)
      ? Object.fromEntries(
          Object.keys(value)
            .sort()
            .map((name) => [name, value[name]]),
        )
      : value,
  );
}
function header(report: Report) {
  const {
    page,
    revision: _revision,
    asOf: _asOf,
    serverTime: _server,
    expiresAt: _expiry,
    legs,
    entries: _entries,
    evidence: _evidence,
    ...fixed
  } = report;
  wire.requireShape(page !== undefined);
  const { offset: _offset, take: _take, nextCursor: _cursor, ...counts } = page;
  return key({ ...fixed, counts, legs: legs.map(({ external: _orders, ...leg }) => leg) });
}

function collect(first: Report) {
  distinct(first.legs.map((leg) => leg.id));
  if (first.batch) distinct(first.batch.checks.map((check) => check.code));
  const legs = first.legs.map((leg) => ({ ...leg, external: [] as Joined[] }));
  const entries: Report["entries"][number][] = [],
    evidence: Report["evidence"][number][] = [];
  const orders = new Set<string>();
  let lastLeg = -1,
    fillCount = 0;
  function append(part: Report) {
    let firstOnPage = true;
    for (const [index, leg] of part.legs.entries()) {
      for (const { fills, ...order } of leg.external) {
        const target = legs[index];
        wire.requireShape(target !== undefined && index >= lastLeg);
        const previous = target.external.at(-1);
        // Only the very first order can be a continuation of the page
        // immediately before it. Never re-open a completed or empty order.
        if (firstOnPage && previous?.id === order.id) {
          const { fills: booked, ...original } = previous;
          wire.requireShape(booked.length > 0 && fills.length > 0 && key(order) === key(original));
          booked.push(...fills);
        } else {
          wire.requireShape(!orders.has(order.id));
          orders.add(order.id);
          target.external.push({ ...order, fills: [...fills] });
        }
        firstOnPage = false;
        lastLeg = index;
        fillCount += fills.length;
      }
    }
    entries.push(...part.entries);
    evidence.push(...part.evidence);
  }
  function finish() {
    const { page, ...head } = first;
    wire.requireShape(
      page !== undefined &&
        orders.size === page.orderCount &&
        fillCount === page.fillCount &&
        entries.length === page.entryCount &&
        evidence.length === page.evidenceCount,
    );
    for (const leg of legs)
      for (const order of leg.external) distinct(order.fills.map((fill) => fill.fillId));
    distinct(entries.map((entry) => entry.id));
    distinct(evidence.map((voucher) => voucher.id));
    return { ...head, legs, entries, evidence };
  }
  return { append, finish };
}

export async function readTrace(get: (cursor: string) => Promise<Report | undefined>) {
  const first = await get("");
  if (!first?.page) return first;
  wire.requireShape(first.page.offset === 0);
  const fixed = header(first),
    result = collect(first);
  result.append(first);
  let previous = first,
    page = first.page;
  while (page.nextCursor) {
    const part = await get(page.nextCursor);
    if (!part) return;
    wire.requireShape(part.page !== undefined && part.page.offset === page.offset + page.take);
    if (header(part) !== fixed) throw new TraceChanged();
    wire.requireShape(
      BigInt(part.revision) >= BigInt(previous.revision) &&
        part.asOf >= previous.asOf &&
        part.serverTime >= previous.serverTime &&
        part.expiresAt >= previous.expiresAt,
    );
    result.append(part);
    previous = part;
    page = part.page;
  }
  // Keep the first observation's clock. Later reads cannot extend its life.
  return result.finish();
}
