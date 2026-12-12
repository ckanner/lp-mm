import {
  amount,
  blank,
  boolean,
  id,
  list,
  object,
  positive,
  requireShape,
  text,
} from "./opsFields";
import { subject, updated } from "./registry";

export function fingerprint(input: unknown) {
  const value = text(input);
  requireShape(/^[a-f0-9]{64}$/.test(value));
  return value;
}

const tier = object({ through: positive, extraBps: amount });
const template = object({ value: blank(id), tiers: list(tier) });
const rating = object({ value: subject, multiplier: positive });
const interval = object({ start: updated, end: updated });

function levels(value: unknown) {
  requireShape(typeof value === "number" && Number.isInteger(value) && value > 0 && value <= 1000);
  return value;
}
function windows(input: unknown) {
  const rows = list(interval)(input);
  let end = "";
  for (const row of rows) {
    requireShape(
      row.start > "1970-01-01T00:00:00.000000Z" && end <= row.start && row.start < row.end,
    );
    end = row.end;
  }
  return rows;
}
const schedule = object({
  value: id,
  zone: text,
  always: boolean,
  sessions: windows,
  pauses: windows,
  maxLevels: levels,
});

// All comparisons are on validated decimal strings. A JavaScript number
// cannot distinguish the last ticks of two adjacent high-precision tiers.
function exact(input: string) {
  const [integer, decimals = ""] = input.split(".");
  return BigInt(integer + decimals.padEnd(18, "0"));
}

export function selection(input: unknown) {
  requireShape(!!input && typeof input === "object");
  if (Object.hasOwn(input, "tiers")) {
    const data = template(input);
    requireShape(data.tiers.length >= 1 && data.tiers.length <= 5);
    let previous = 0n;
    let bps = 0n;
    for (const row of data.tiers) {
      const next = exact(row.through);
      const extra = exact(row.extraBps);
      requireShape(next > previous && extra >= bps && extra < 10000n * 10n ** 18n);
      previous = next;
      bps = extra;
    }
    return data;
  }
  if (Object.hasOwn(input, "multiplier")) return rating(input);
  const row = schedule(input);
  requireShape(row.zone === "UTC" && row.always === (row.sessions.length === 0));
  return row;
}
export type Selection = ReturnType<typeof selection>;
export const detail = object({
  fingerprint,
  current: selection,
  options: list(selection),
});

export function needsDetail(kind: string) {
  return ["QUOTE_TEMPLATE", "RATING", "SCHEDULE"].includes(kind);
}

function sameKind(kind: string, item: Selection) {
  if ("tiers" in item) return kind === "QUOTE_TEMPLATE";
  return "multiplier" in item ? kind === "RATING" : kind === "SCHEDULE";
}

export function verifyDetail(
  kind: string,
  value: string,
  options: readonly string[],
  data: ReturnType<typeof detail> | undefined,
) {
  if (data === undefined) return;
  requireShape(sameKind(kind, data.current) && data.current.value === value);
  requireShape(
    data.options.length === options.length && options.length <= (kind === "SCHEDULE" ? 128 : 32),
  );
  for (const [i, entry] of data.options.entries()) {
    requireShape(sameKind(kind, entry) && id(entry.value) === options[i]);
    if ("tiers" in entry) requireShape(entry.tiers.length <= 4);
  }
}
