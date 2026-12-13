import { validID } from "./session";

export type Decoder<T> = (value: unknown) => T;
export function requireShape(valid: boolean): asserts valid {
  if (!valid) throw new TypeError("运营数据格式无效");
}
// Apply only to public registry text and quote notes. A resource ID,
// amount, address or a reason code can legitimately contain long numbers.
export const privateNumber = /\p{Nd}(?:[\p{Z}\p{Pd}._:/\p{Cf}]*\p{Nd}){7}/u;
export function checkRegistryAudit(row: {
  section: string;
  reason: string;
  oldValue: string;
  newValue: string;
}) {
  if (["dictionaries", "accounts", "externals", "recipients"].includes(row.section))
    requireShape(!privateNumber.test(row.reason));
  if (row.section === "dictionaries") {
    requireShape(!privateNumber.test(row.oldValue));
    requireShape(!privateNumber.test(row.newValue));
  }
}

export function read<T>(decode: Decoder<T>, body: string): T {
  return readSized(decode, body, 65536);
}
// Only the single, typed one-time file envelope uses the larger transport limit.
export function readSized<T>(decode: Decoder<T>, body: string, limit: number): T {
  requireShape(new TextEncoder().encode(body).length <= limit);
  // JSON.parse validates syntax, then its reviver counts the surviving keys.
  // Tokenize complete strings (including escaped quotes) so even a repeated
  // escaped property name in a nested array invalidates the whole response.
  let fields = 0;
  const value: unknown = JSON.parse(body, (_key, current: unknown) => {
    if (current && typeof current === "object" && !Array.isArray(current))
      fields += Object.keys(current).length;
    return current;
  });
  for (const token of body.matchAll(/"[^"\\]*(?:\\.[^"\\]*)*"\s*(:?)/g)) if (token[1]) fields--;
  requireShape(fields === 0);
  return decode(value);
}

type Schema = Record<string, Decoder<unknown>>;
type Shape<S extends Schema> = { readonly [K in keyof S]: ReturnType<S[K]> };
export function object<const S extends Schema>(schema: S): Decoder<Shape<S>> {
  return (value) => {
    requireShape(!!value && typeof value === "object" && !Array.isArray(value));
    for (const key of Object.keys(value)) requireShape(Object.hasOwn(schema, key));
    for (const [key, check] of Object.entries(schema))
      check(Object.hasOwn(value, key) ? Reflect.get(value, key) : undefined);
    return value as Shape<S>;
  };
}
export function list<T>(reader: Decoder<T>): Decoder<readonly T[]> {
  return (value) => {
    requireShape(Array.isArray(value));
    return value.map(reader);
  };
}
export function nullable<T>(reader: Decoder<T>): Decoder<T | null> {
  return (value) => (value === null ? null : reader(value));
}
export function optional<T>(reader: Decoder<T>): Decoder<T | undefined> {
  return (value) => (value === undefined ? undefined : reader(value));
}
export function blank<T>(reader: Decoder<T>): Decoder<T | ""> {
  return (value) => (value === "" ? "" : reader(value));
}
export function choice<const T extends readonly string[]>(...options: T): Decoder<T[number]> {
  return (value) => {
    requireShape(typeof value === "string" && options.includes(value));
    return value;
  };
}
export function id(value: unknown) {
  requireShape(validID(value));
  return value;
}
export function text(value: unknown) {
  requireShape(typeof value === "string" && value.length <= 2048 && !/[\p{Cc}\p{Cf}]/u.test(value));
  return value;
}
export function reason(value: unknown) {
  const checked = text(value);
  requireShape(!!checked.trim() && Array.from(checked).length <= 120);
  return checked;
}
export function ref(value: unknown) {
  const checked = text(value);
  requireShape(/^[A-Za-z0-9][A-Za-z0-9_./:-]{0,127}$/.test(checked));
  return checked;
}
export function timestamp(value: unknown) {
  const checked = text(value);
  requireShape(/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/.test(checked));
  const date = new Date(checked);
  requireShape(Number.isFinite(date.getTime()) && date.toISOString() === checked);
  return checked;
}
export function timestampMicros(value: unknown) {
  const stamp = text(value);
  requireShape(/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}Z$/.test(stamp));
  timestamp(`${stamp.slice(0, 23)}Z`);
  return stamp;
}
export function signed(value: unknown) {
  const checked = text(value);
  requireShape(
    /^-?(?:0|[1-9]\d*)(?:\.\d{1,18})?$/.test(checked) && checked.replace(/[.-]/g, "").length <= 38,
  );
  requireShape(!checked.startsWith("-") || /[1-9]/.test(checked));
  return checked;
}
export function amount(value: unknown) {
  const checked = signed(value);
  requireShape(!checked.startsWith("-"));
  return checked;
}
export function positive(value: unknown) {
  const checked = amount(value);
  requireShape(/[1-9]/.test(checked));
  return checked;
}
export function version(value: unknown) {
  const checked = text(value);
  requireShape(/^[1-9]\d{0,17}$/.test(checked));
  return checked;
}
export function count(value: unknown) {
  const checked = text(value);
  requireShape(/^(?:0|[1-9]\d{0,17})$/.test(checked));
  return checked;
}
export function asset(value: unknown) {
  const checked = text(value);
  requireShape(/^[A-Z][A-Z0-9]{1,11}$/.test(checked));
  return checked;
}
export function pair(value: unknown) {
  const checked = text(value);
  requireShape(/^[A-Z][A-Z0-9]{1,11}\/[A-Z][A-Z0-9]{1,11}$/.test(checked));
  return checked;
}
export function boolean(value: unknown) {
  requireShape(typeof value === "boolean");
  return value;
}
export function scale(value: unknown) {
  requireShape(typeof value === "number" && Number.isInteger(value) && value >= 0 && value <= 18);
  return value;
}
