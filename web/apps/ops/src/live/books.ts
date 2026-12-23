import * as w from "@lpmm/contracts/books";
import { requireShape } from "@lpmm/contracts/operations";
import { assetPattern, codePattern } from "@lpmm/contracts/registry";
import { validID } from "@lpmm/contracts/session";
import type { Access } from "@lpmm/session/identity";
import type { businessTime } from "@lpmm/ui/BusinessTime";
import { toUTC } from "./filterTime";
import { distinct, exact, validProof } from "./Items";
import { whole } from "./registry";

export type Clock = ReturnType<typeof businessTime>;
export type Filters = Record<string, string>;
export const categories = {
  CLIENT: "客户往来",
  VENUE: "场所",
  BANK: "银行",
  BROKER: "经纪商",
  MARGIN: "预存",
  CUSTODY: "托管",
  TRADING: "交易",
  FEE: "手续费",
  EQUITY: "权益",
};
export const events: Record<string, string> = {
  OPENING: "期初",
  CLIENT_TRADE: "客户成交",
  VENUE_FILL: "对冲成交",
  FEE: "手续费",
  DEPOSIT: "客户预存",
  RECEIPT: "客户收款",
  DELIVERY: "客户付款",
  CAPITAL_IN: "入金",
  CAPITAL_OUT: "出金",
  TOP_UP: "补充资金",
  EXCHANGE: "换汇",
  BROKER_IN: "经纪商入金",
  BROKER_OUT: "经纪商出金",
  TRANSFER: "划转",
  BROKER_CLOSE: "头寸了结",
  ALLOCATION: "核销",
  REVERSAL: "冲正",
};
export const sourceNames = {
  CUSTOMER: "客户交易",
  HEDGE: "场所交易",
  MOVEMENT: "资金登记",
  SETTLEMENT: "履约结算",
  CORRECTION: "更正",
  LEDGER: "账本",
};
export const reasons = {
  REVERSAL: "这是冲正分录",
  ALREADY_REVERSED: "原动作已冲正",
  UNSUPPORTED: "本类账务不可从后台冲正",
  ALLOCATED: "原款项已核销",
  RESERVED: "已有占用",
  FORBIDDEN: "缺少冲正授权",
};
export const references = {
  JOURNAL: "动作编号",
  ORDER: "系统订单号",
  CLIENT_ORDER: "客户原始订单号",
  HEDGE: "对冲单号",
  OPERATION: "申请编号",
};
export const links = {
  ...references,
  TRIGGER: "触发持仓变动的订单",
  QUOTE: "报价",
  FILL: "场所成交",
  OBLIGATION: "履约单",
  EVIDENCE: "证据索引",
};
export function bookAccess(access: Access, read: "JOURNAL_READ" | "BALANCE_READ") {
  return (
    whole(access) &&
    access.profile.grants.includes("OPS_CONTEXT") &&
    access.profile.grants.includes(read)
  );
}
export function numbered(value: string, pattern: RegExp) {
  return pattern.test(value) && BigInt(value.replace(/^\D+/, "")) <= 9223372036854775807n;
}
export function bookReference(kind: string, key: string, party: string | undefined) {
  switch (kind) {
    case "JOURNAL":
      return numbered(key, w.journalCode);
    case "ORDER":
      return numbered(key, /^O[1-9]\d{0,18}$/);
    case "HEDGE":
      return numbered(key, /^H-[1-9]\d{0,18}$/);
    case "CLIENT_ORDER":
      return !!party && validID(key);
    case "OPERATION":
      return validID(key);
    default:
      return false;
  }
}
export function filters(form: Filters, clock: Clock) {
  const out: Filters = {};
  for (const [key, raw] of Object.entries(form)) {
    const value = raw.trim();
    if (!value) continue;
    if (key === "from" || key === "until") {
      const time = toUTC(clock, value);
      if (!time || Date.parse(time) < 0) return;
      out[key] = time;
    } else out[key] = value;
  }
  if (out.from && out.until && out.from >= out.until) return;
  if (out.currency && !assetPattern.test(out.currency)) return;
  if (out.ledgerKey && !validProof(out.ledgerKey)) return;
  if (out.kind && !w.eventCode.test(out.kind)) return;
  if (out.party && !codePattern.test(out.party)) return;
  if (out.venue && (!codePattern.test(out.venue) || out.party)) return;
  if (out.referenceType || out.reference) {
    if (
      !out.referenceType ||
      !out.reference ||
      !bookReference(out.referenceType, out.reference, out.party)
    )
      return;
  }
  return out;
}
export function canReverse(access: Access) {
  const { grants } = access.profile;
  return (
    access.profile.role === "operator" &&
    bookAccess(access, "JOURNAL_READ") &&
    grants.includes("CASH_READ") &&
    grants.includes("CASH_REVERSE")
  );
}
const facts = new Map([
  ["CLIENT_TRADE", "CUSTOMER"],
  ["VENUE_FILL", "HEDGE"],
  ["ALLOCATION", "SETTLEMENT"],
  ["REVERSAL", "CORRECTION"],
]);
// The protocol restricts these three fields to ASCII. A zero byte separates
// prefixes while preserving the database's field-by-field COLLATE C ordering.
export function linkKey(link: w.Journal["links"][number]) {
  return [link.type, link.reference, link.party].join("\0");
}
function checkLinks(row: w.Journal, offset: number, priorKey: string) {
  const { links, linkCount, nextLinkCursor } = row;
  const keys = links.map(linkKey);
  if (linkCount === undefined) {
    // A small historic journal can be unsorted, but is always complete.
    requireShape(offset === 0 && !nextLinkCursor && links.length <= w.linkLimit);
    distinct(keys);
    return;
  }
  const end = offset + links.length;
  requireShape(links.length > 0 && links.length === Math.min(w.linkLimit, linkCount - offset));
  if (end === linkCount) requireShape(nextLinkCursor === undefined);
  else requireShape(!!nextLinkCursor && nextLinkCursor.startsWith(`L.${end}.`));
  for (const key of keys) {
    requireShape(priorKey < key);
    priorKey = key;
  }
}
export function checkJournal(row: w.Journal, access: Access, offset = 0, priorKey = "") {
  const cash = row.id.startsWith("J-CASH-");
  requireShape(row.source === (facts.get(row.kind) ?? (cash ? "MOVEMENT" : "LEDGER")));
  requireShape(row.reversible === (row.blockedReason === ""));
  requireShape(
    (row.status === "REVERSED") === !!row.reversedBy && (row.version === "2") === !!row.reversedBy,
  );
  requireShape((row.kind === "REVERSAL") === !!row.reverses);
  if (row.reverses)
    requireShape(row.reverses !== row.id && !row.reversedBy && row.blockedReason === "REVERSAL");
  else if (row.reversedBy)
    requireShape(row.reversedBy !== row.id && row.blockedReason === "ALREADY_REVERSED");
  else if (row.source !== "MOVEMENT") requireShape(row.blockedReason === "UNSUPPORTED");
  else requireShape(["ALLOCATED", "RESERVED", "FORBIDDEN", ""].includes(row.blockedReason));
  if (row.reversible) requireShape(canReverse(access));
  checkLinks(row, offset, priorKey);
  requireShape(row.entries.length >= 2);
  const totals = new Map<string, bigint>();
  for (const entry of row.entries) {
    const n = exact(entry.amount.replace(/^-/, ""), 18);
    requireShape(n > 0n && (entry.side === "C") === entry.amount.startsWith("-"));
    totals.set(entry.currency, (totals.get(entry.currency) ?? 0n) + (entry.side === "C" ? -n : n));
  }
  requireShape([...totals.values()].every((value) => value === 0n));
  return [...totals.keys()];
}
export function checkJournals(
  data: ReturnType<typeof w.journals>,
  query: Filters,
  access: Access,
  clock: Clock,
) {
  requireShape(data.entity === access.profile.organization && data.zone === clock.zone);
  distinct(data.items.map((row) => row.id));
  let previous = data.asOf;
  for (const row of data.items) {
    checkJournal(row, access);
    requireShape(
      row.at <= previous &&
        (!query.from || row.at >= query.from) &&
        (!query.until || row.at < query.until),
    );
    previous = row.at;
    requireShape(!query.kind || row.kind === query.kind);
    requireShape(
      row.entries.some(
        (entry) =>
          (!query.currency || entry.currency === query.currency) &&
          (!query.ledgerKey || entry.ledgerKey === query.ledgerKey),
      ),
    );
  }
}

function dayOf(time: string, clock: Clock) {
  return Date.parse(clock.at(time).slice(0, 10));
}
function customer(row: w.Balance, asOf: string, clock: Clock) {
  requireShape(
    row.category === "CLIENT" && !!row.party && !row.venue && !row.ledgerKey && !row.day,
  );
  requireShape(row.openIn !== null && row.openOut !== null && row.unallocated !== null);
  const open = exact(row.openIn, 18) > 0n || exact(row.openOut, 18) > 0n;
  requireShape(open === !!row.oldestAt && open === (row.ageDays !== null));
  if (row.oldestAt)
    requireShape(
      row.oldestAt <= asOf &&
        String((dayOf(asOf, clock) - dayOf(row.oldestAt, clock)) / 86400000) === row.ageDays,
    );
  requireShape((row.shadowState === "PREVIEW") === (row.shadowRelease !== null));
  if (row.shadowRelease !== null)
    requireShape(row.used !== null && row.limit !== null && !/[1-9]/.test(row.unallocated));
  requireShape(!!row.limitAsset === (row.used !== null));
  if (row.limit === null) {
    requireShape(row.utilizationPct === null && row.shadowState === "UNAVAILABLE");
    return;
  }
  requireShape(row.used !== null);
  const cap = exact(row.limit, 18);
  if (!cap) {
    requireShape(row.utilizationPct === null);
    return;
  }
  // Percent rounded to two decimal places, ties to even, using integers.
  const scaled = exact(row.used, 18) * 10000n,
    whole = scaled / cap,
    twice = (scaled % cap) * 2n;
  const round = twice > cap || (twice === cap && whole % 2n === 1n);
  requireShape(
    row.utilizationPct !== null && exact(row.utilizationPct, 2) === whole + (round ? 1n : 0n),
  );
}
export function balanceKey(row: w.Balance) {
  return JSON.stringify([row.kind, row.ledgerKey, row.currency, row.party, row.venue, row.day]);
}
export function checkBalances(
  data: ReturnType<typeof w.balances>,
  query: Filters,
  access: Access,
  clock: Clock,
) {
  requireShape(
    data.entity === access.profile.organization &&
      data.zone === clock.zone &&
      data.tab === query.tab,
  );
  const keys: string[] = [];
  for (const row of data.items) {
    for (const field of ["currency", "category", "party", "venue"] as const)
      requireShape(!query[field] || query[field] === row[field]);
    if (data.tab === "settlement") requireShape(row.kind === "CUSTOMER" || row.kind === "BROKER");
    else requireShape(row.kind === (data.tab === "fees" ? "FEE" : "ACCOUNT"));
    if (row.kind === "CUSTOMER") customer(row, data.asOf, clock);
    else {
      requireShape(
        row.shadowState === "NONE" &&
          !row.limitAsset &&
          [
            row.openIn,
            row.openOut,
            row.unallocated,
            row.oldestAt,
            row.ageDays,
            row.limit,
            row.used,
            row.utilizationPct,
            row.shadowRelease,
          ].every((value) => value === null),
      );
      if (row.kind === "FEE") requireShape(row.category === "FEE" && !!row.day && !row.ledgerKey);
      else {
        requireShape(!!row.ledgerKey && !row.day);
        if (row.kind === "BROKER") requireShape(row.category === "BROKER");
      }
    }
    keys.push(balanceKey(row));
  }
  distinct(keys);
}
