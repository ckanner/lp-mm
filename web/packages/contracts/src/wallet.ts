import {
  type DescField,
  type DescMessage,
  type MessageShape,
  ScalarType,
} from "@bufbuild/protobuf";
import {
  brand,
  countries,
  enUS,
  kycFields,
  walletFormats,
  walletValues,
  zhCN,
} from "../gen/wallet_spec";

export * from "../gen/wallet_pb";
export { brand, kycFields, walletValues };

type Values = typeof walletValues;
export type Currency = keyof Values["currencies"];
export type Rail = keyof Values["rails"];
export type Network = Values["networks"][number];
export type Locale = Values["locales"][number];
export type ApplicantType = Values["applicantTypes"][number];
export type KycStatus = Values["kycStatuses"][number];
export type KycStageName = Values["kycStages"][number];
export type StageStatus = Values["stageStatuses"][number];
export type ScanStatus = Values["scanStatuses"][number];
export type RecoveryKind = Values["recoveryKinds"][number];
export type RecoveryStatusName = Values["recoveryStatuses"][number];
export type TransactionType = Values["transactionTypes"][number];
export type DisplayStatus = Values["displayStatuses"][number];
export type DepositStatus = keyof Values["depositStatuses"];
export type WithdrawalStatus = keyof Values["withdrawalStatuses"];
export type ConvertStatus = keyof Values["convertStatuses"];
export type DetailStatus = DepositStatus | WithdrawalStatus | ConvertStatus;
export type FailureReason = Values["failureReasons"][number];
export type ProblemCode = Values["problems"][number];

// The public shape is the wire shape: a oneof appears as its chosen member.
type OneofKeys<T> = {
  [K in keyof T]-?: T[K] extends { case: string | undefined } ? K : never;
}[keyof T];
type Member<P> = P extends { case: infer C extends string; value: infer V }
  ? { readonly [K in C]: Wire<V> }
  : never;
type Fields<T> = {
  readonly [K in keyof T as K extends "$typeName" | "$unknown" | OneofKeys<T> ? never : K]: Wire<
    T[K]
  >;
};
export type Wire<T> = T extends readonly (infer U)[]
  ? readonly Wire<U>[]
  : T extends object
    ? [OneofKeys<T>] extends [never]
      ? Fields<T>
      : Fields<T> & Member<T[OneofKeys<T>]>
    : T;

type Json = Readonly<Record<string, unknown>>;
type Rule = Readonly<{
  format: string;
  currency?: string;
  by?: string;
  byRail?: string | readonly string[];
  values?: string | readonly string[];
  in?: readonly string[];
  also?: readonly string[];
  min?: number;
  max?: number;
  allowZero?: boolean;
  allowEmpty?: boolean;
  presentWhen?: Readonly<Record<string, string>>;
  presentWith?: string;
}>;

const rules: Readonly<Record<string, Rule>> = walletFormats.fields;
const shared: Readonly<Record<string, unknown>> = walletValues;
const scales = new Map<string, number>(
  Object.entries(walletValues.currencies).map(([name, row]) => [name, row.scale]),
);
const rails = new Map<string, string>(Object.entries(walletValues.rails));
const media: readonly string[] = kycFields.upload.mediaTypes;
const slots: readonly string[] = [
  ...kycFields.individual.attachments,
  ...kycFields.business.attachments,
  ...kycFields.business.owners.attachments,
].map((row) => row.slot);
const assigned: ReadonlySet<string> = new Set(countries.codes);

// Keep these patterns identical to backend/internal/adapters/wire/wallet.go.
const identifier = /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/;
const revision = /^[1-9][0-9]{0,17}$/;
const patterns: Readonly<Record<string, RegExp>> = {
  id: identifier,
  email:
    /^[A-Za-z0-9_%+-]+(\.[A-Za-z0-9_%+-]+)*@([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z]{2,63}$/,
  otp: /^[0-9]{6}$/,
  token: /^[A-Za-z0-9_-]+$/,
  base32: /^[A-Z2-7]{16,64}$/,
  otpauth: /^otpauth:\/\/totp\/[!-~]+$/,
  sha256: /^[0-9a-f]{64}$/,
  fieldName: /^[A-Za-z][A-Za-z0-9_.-]{0,127}$/,
  account: /^[A-Za-z0-9]{4,34}$/,
  routing: /^[0-9]{9}$/,
  swift: /^[A-Z]{6}[A-Z0-9]{2}([A-Z0-9]{3})?$/,
  address: /^[A-Za-z0-9]{26,64}$/,
  mapKey: /^[A-Za-z][A-Za-z0-9]{0,63}$/,
};
const control = /\p{Cc}/u;
const blank = /^\p{Zs}*$/u;
const surrogate = /\p{Surrogate}/u;

const invalid = "钱包消息格式不合法";
const limit = 65536;

function requireField(ok: boolean): asserts ok {
  if (!ok) throw new TypeError(invalid);
}

/** An officially assigned ISO 3166-1 alpha-2 code. */
export function isCountry(code: string): boolean {
  return assigned.has(code);
}

// Integer coefficients only. Binary floating point never decides an amount.
function coefficient(value: string, scale: number, allowZero: boolean): bigint {
  requireField(/^(?:0|[1-9]\d*)(?:\.\d+)?$/.test(value) && value.replace(".", "").length <= 38);
  const [whole, fraction = ""] = value.split(".");
  requireField(fraction.length <= scale);
  const result = BigInt(whole + fraction.padEnd(scale, "0"));
  requireField(allowZero || result > 0n);
  return result;
}

function scaleOf(currency: string): number {
  const scale = scales.get(currency);
  requireField(scale !== undefined);
  return scale;
}

export function amountUnits(value: string, currency: Currency, allowZero = false): bigint {
  return coefficient(value, scaleOf(currency), allowZero);
}

export function compareAmounts(left: string, right: string, currency: Currency): -1 | 0 | 1 {
  const a = amountUnits(left, currency, true);
  const b = amountUnits(right, currency, true);
  return a < b ? -1 : a > b ? 1 : 0;
}

export function formatUnits(units: bigint, currency: Currency): string {
  requireField(units >= 0n);
  const scale = scaleOf(currency);
  const digits = units.toString().padStart(scale + 1, "0");
  return `${digits.slice(0, -scale)}.${digits.slice(-scale)}`;
}

export function formatAmount(value: string, currency: Currency): string {
  return formatUnits(amountUnits(value, currency, true), currency);
}

const messages: Readonly<Record<Locale, Readonly<Record<string, string>>>> = {
  "zh-CN": zhCN,
  "en-US": enUS,
};
export type MessageKey = keyof typeof zhCN;

/** Fills {brand}, {supportEmail} and {countries}; every other placeholder is the caller's. */
export function translate(
  locale: Locale,
  key: MessageKey,
  params: Readonly<Record<string, string>> = {},
): string {
  const table = messages[locale];
  const restricted = kycFields.restrictedCountries
    .map((code) => table[`country.${code}`])
    .join(locale === "zh-CN" ? "、" : ", ");
  const known: Readonly<Record<string, string>> = {
    ...params,
    brand: brand.name,
    supportEmail: brand.supportEmail,
    countries: restricted,
  };
  return (table[key] as string).replace(/\{(\w+)\}/g, (_, name: string) => {
    requireField(Object.hasOwn(known, name));
    return known[name] as string;
  });
}

// JSON.parse keeps the last duplicate silently. The body already parsed, so a
// colon always follows a key of the innermost object.
function uniqueKeys(text: string) {
  const scopes: Set<string>[] = [];
  let last = "";
  for (const [token] of text.matchAll(/"(?:[^"\\]|\\.)*"|[{}:]/g)) {
    if (token === "{") scopes.push(new Set());
    else if (token === "}") scopes.pop();
    else if (token === ":") {
      const keys = scopes.at(-1) as Set<string>;
      const key: string = JSON.parse(last);
      requireField(!keys.has(key));
      keys.add(key);
    } else last = token;
  }
}

function isObject(value: unknown): value is Json {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

// A dotted path of proto names, followed from the current object.
function sibling(raw: unknown, schema: DescMessage, path: string): unknown {
  const [name, ...rest] = path.split(".");
  const field = schema.fields.find((row) => row.name === name) as DescField;
  const value = isObject(raw) ? raw[field.jsonName] : undefined;
  return rest.length ? sibling(value, field.message as DescMessage, rest.join(".")) : value;
}

function paired(rule: Rule, raw: Json, schema: DescMessage, present: boolean) {
  for (const [name, want] of Object.entries(rule.presentWhen ?? {})) {
    requireField(present === (sibling(raw, schema, name) === want));
  }
  if (rule.presentWith !== undefined) {
    requireField(present === (sibling(raw, schema, rule.presentWith) !== undefined));
  }
}

function object(raw: unknown, schema: DescMessage) {
  requireField(isObject(raw));
  let found = 0;
  for (const field of schema.fields) {
    const rule = rules[`${schema.name}.${field.name}`] ?? { format: "" };
    const present = Object.hasOwn(raw, field.jsonName);
    paired(rule, raw, schema, present);
    if (!present) {
      requireField(field.proto.proto3Optional || field.oneof !== undefined);
      continue;
    }
    found++;
    check(raw[field.jsonName], field, rule, raw, schema);
  }
  // Every declared oneof of this schema is mandatory and takes one member.
  for (const oneof of schema.oneofs) {
    requireField(oneof.fields.filter((field) => Object.hasOwn(raw, field.jsonName)).length === 1);
  }
  // A leftover key is unknown or a snake_case alias.
  requireField(found === Object.keys(raw).length);
}

function check(raw: unknown, field: DescField, rule: Rule, parent: Json, schema: DescMessage) {
  if (field.fieldKind === "map") {
    requireField(isObject(raw));
    for (const [key, value] of Object.entries(raw)) {
      // Values are draft form text. The KYC engine judges them by field type.
      requireField(
        (patterns.mapKey as RegExp).test(key) &&
          typeof value === "string" &&
          [...value].length <= kycFields.types.longText.max &&
          !value.includes("\0") &&
          !surrogate.test(value),
      );
    }
    return;
  }
  const one = (item: unknown) => {
    if (field.message) object(item, field.message);
    else if (field.scalar === ScalarType.STRING) text(rule, item, parent, schema);
    else if (field.scalar === ScalarType.BOOL) requireField(typeof item === "boolean");
    // The schema's only other kind is uint32.
    else {
      // The server's parser also refuses a negative zero.
      const n = item as number;
      requireField(Number.isInteger(n) && !Object.is(n, -0) && n >= 0 && n < 2 ** 32);
    }
  };
  if (field.fieldKind !== "list") return one(raw);
  requireField(Array.isArray(raw));
  for (const item of raw) one(item);
}

function member(rule: Rule, value: string): boolean {
  if (rule.also?.includes(value)) return true;
  if (rule.in && !rule.in.includes(value)) return false;
  return [rule.values as string | readonly string[]].flat().some((name) => {
    const list = shared[name];
    return Array.isArray(list) ? list.includes(value) : Object.hasOwn(list as object, value);
  });
}

function scaleFor(rule: Rule, raw: Json, schema: DescMessage): number {
  let currency: unknown = rule.currency;
  if (rule.by !== undefined) currency = sibling(raw, schema, rule.by);
  for (const path of [rule.byRail ?? []].flat()) {
    const rail = sibling(raw, schema, path);
    if (rail !== undefined) {
      currency = rails.get(rail as string) ?? "";
      break;
    }
  }
  // A saved destination does not name its rail. Check the widest scale here;
  // the withdrawal use case rechecks against the stored currency.
  if (currency === undefined && rule.by === undefined) return Math.max(...scales.values());
  return scaleOf(currency as string);
}

function instant(value: string) {
  const date = new Date(value);
  return (
    /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/.test(value) &&
    Number.isFinite(date.getTime()) &&
    date.toISOString() === value
  );
}

function text(rule: Rule, value: unknown, parent: Json, schema: DescMessage) {
  requireField(typeof value === "string" && !surrogate.test(value));
  if (value === "") {
    requireField(rule.allowEmpty === true);
    return;
  }
  const length = [...value].length;
  const matches = (name: string) => patterns[name]?.test(value) === true;
  switch (rule.format) {
    case "instant":
      return requireField(instant(value));
    case "secret":
      return requireField(length <= (rule.max as number) && !control.test(value));
    case "text":
      return requireField(
        length <= (rule.max as number) && !control.test(value) && !blank.test(value),
      );
    case "mediaType":
      return requireField(media.includes(value));
    case "slot":
      return requireField(slots.includes(value));
    case "enum":
      return requireField(member(rule, value));
    case "money":
      coefficient(value, scaleFor(rule, parent, schema), rule.allowZero === true);
      return;
    case "rate":
      coefficient(value, walletFormats.rateScale, false);
      return;
    case "email":
      return requireField(value.length <= 254 && matches("email"));
    case "token":
      return requireField(
        value.length >= (rule.min ?? 16) && value.length <= 512 && matches("token"),
      );
    case "otpauth":
      return requireField(value.length <= (rule.max as number) && matches("otpauth"));
    case "revision":
      return requireField((rule.allowZero === true && value === "0") || revision.test(value));
    default:
      return requireField(matches(rule.format));
  }
}

function freeze<T>(value: T): T {
  if (typeof value === "object" && value !== null) {
    for (const child of Object.values(value)) freeze(child);
    Object.freeze(value);
  }
  return value;
}

export function decodeWallet<D extends DescMessage>(
  schema: D,
  body: string | Uint8Array,
): Wire<MessageShape<D>> {
  try {
    const bytes = typeof body === "string" ? new TextEncoder().encode(body) : body;
    requireField(bytes.length <= limit && schema.typeName.startsWith("octoport.wallet.v1."));
    // Keep a byte order mark so JSON.parse rejects it, as the server does.
    const source =
      typeof body === "string"
        ? body
        : new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(body);
    const raw: unknown = JSON.parse(source);
    uniqueKeys(source);
    object(raw, schema);
    return freeze(raw) as Wire<MessageShape<D>>;
  } catch {
    // Upstream diagnostics may quote passwords or account numbers.
    throw new TypeError(invalid);
  }
}

export function encodeWallet<D extends DescMessage>(
  schema: D,
  value: Wire<MessageShape<D>>,
): string {
  let body: string;
  try {
    body = JSON.stringify(value);
  } catch {
    throw new TypeError(invalid);
  }
  decodeWallet(schema, body);
  return body;
}
