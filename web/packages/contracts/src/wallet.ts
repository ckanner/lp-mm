import {
  type DescField,
  type DescMessage,
  type MessageShape,
  ScalarType,
} from "@bufbuild/protobuf";
import {
  type bodyLimits,
  brand,
  countries,
  enUS,
  kycFields,
  queries,
  walletFormats,
  walletValues,
  zhCN,
} from "../gen/wallet_spec";
import { checksummed } from "./checksum";

export * from "../gen/wallet_pb";
export { keccak } from "./checksum";
export { brand, kycFields, queries, walletValues };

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
export type ProblemCode = keyof Values["problems"];
export type ChargeBearer = Values["chargeBearers"][number];
export type SessionScope = Values["sessionScopes"][number];
/** Method and path of every wallet endpoint, from the generated route table. */
export type WalletRoute = keyof typeof bodyLimits;
export type EmailChangeStatus = Values["emailChangeStatuses"][number];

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

/** The public shape of the message that a schema describes. */
export type Body<D extends DescMessage> = Wire<MessageShape<D>>;
export type { DescMessage };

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
}>;
// One node of the declarative cross field rules. wallet.go reads the same table.
type Condition = Readonly<{
  field?: string;
  in?: readonly unknown[];
  present?: boolean;
  positive?: boolean;
  zero?: boolean;
  atMost?: string;
  equals?: string;
  // Compares two strings verbatim; equals compares decimals.
  same?: string;
  // Replaces field as the subject of atMost and equals.
  sum?: readonly string[];
  statusOf?: string;
  table?: string;
  // Holds for each message in the list at field, seen from that message.
  every?: Condition;
  // No two messages in the list at field agree in that field of theirs.
  distinct?: string;
  not?: Condition;
  if?: Condition;
  then?: Condition;
  iff?: readonly Condition[];
  all?: readonly Condition[];
  any?: readonly Condition[];
}>;

const rules: Readonly<Record<string, Rule>> = walletFormats.fields;
const crossRules: Readonly<Record<string, readonly Condition[]>> = walletFormats.rules;
const limits: Readonly<Record<string, number>> = walletFormats.limits;
const shared: Readonly<Record<string, unknown>> = walletValues;
const scales = new Map<string, number>(
  Object.entries(walletValues.currencies).map(([name, row]) => [name, row.scale]),
);
const rails = new Map<string, string>(Object.entries(walletValues.rails));
const media: readonly string[] = kycFields.upload.mediaTypes;
const names = (rows: readonly { slot: string }[]): readonly string[] => rows.map((row) => row.slot);
const kycSlots = names([
  ...kycFields.individual.attachments,
  ...kycFields.business.attachments,
  ...kycFields.business.owners.attachments,
]);
const recoverySlots = names(kycFields.recovery.attachments);
const assigned: ReadonlySet<string> = new Set(countries.codes);

// Keep these patterns identical to backend/internal/adapters/wire/wallet.go.
const identifier = /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/;
const revision = /^[1-9][0-9]{0,17}$/;
const patterns: Readonly<Record<string, RegExp>> = {
  id: identifier,
  otp: /^[0-9]{6}$/,
  token: /^[A-Za-z0-9_-]+$/,
  base32: /^[A-Z2-7]{16,64}$/,
  otpauth: /^otpauth:\/\/totp\/[!-~]+$/,
  sha256: /^[0-9a-f]{64}$/,
  hash: /^[0-9a-f]{32}$/,
  fieldName: /^[A-Za-z][A-Za-z0-9_.-]{0,127}$/,
  account: /^[A-Za-z0-9]{4,34}$/,
  routing: /^[0-9]{9}$/,
  swift: /^[A-Z]{6}[A-Z0-9]{2}([A-Z0-9]{3})?$/,
  address: /^[A-Za-z0-9]{26,64}$/,
  // The holder types this one, and capitals do not count. "account" is what a provider names.
  payoutAccount: /^[A-Z0-9]{4,34}$/,
  // An IANA time zone. "Local" would be that of the server.
  zone: /^(UTC|[A-Z][A-Za-z0-9_+-]{0,31}(\/[A-Za-z0-9_+-]{1,31}){1,2})$/,
  mapKey: /^[A-Za-z][A-Za-z0-9]{0,63}$/,
};
const control = /\p{Cc}/u;
const blank = /^\p{Zs}*$/u;
const surrogate = /\p{Surrogate}/u;
const email = new RegExp(walletFormats.emailPattern);
// A label and the names of a payout go into a letter. They must not look like a link,
// or hide what they say.
const typed = {
  fits: new RegExp(kycFields.types.text.pattern, "u"),
  blank: new RegExp(kycFields.blank, "u"),
  deny: {
    label: new RegExp(walletFormats.labelDeny, "u"),
    name: new RegExp(walletFormats.nameDeny, "u"),
  },
};
const nameBlank = new RegExp(walletFormats.nameBlank, "gu");
// The server also refuses 1.0, 1e0 or -0: an integer has one spelling.
const integer = /^(0|[1-9][0-9]*)$/;

const invalid = "钱包消息格式不合法";

function requireField(ok: boolean): asserts ok {
  if (!ok) throw new TypeError(invalid);
}

/** The largest encoded body of one message. */
export function messageBytes(schema: DescMessage): number {
  return limits[schema.name] ?? (limits.default as number);
}

/** An officially assigned ISO 3166-1 alpha-2 code. */
export function isCountry(code: string): boolean {
  return assigned.has(code);
}

/** The HTTP status that belongs to a problem code. */
export function problemStatus(code: ProblemCode): number {
  return walletValues.problems[code];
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

/** The amounts and the rate of a quote or an order. */
export type Conversion = Readonly<{
  fromCurrency: string;
  toCurrency: string;
  fromAmount: string;
  toAmount: string;
  rate: string;
  feeAmount: string;
}>;

/**
 * Whether a decoded conversion gives what its rate says. The rate is USD for one USDT both
 * ways. The server rounds down to the last decimal of what is bought, before the fee.
 */
export function converts(row: Conversion): boolean {
  const bought = scaleOf(row.toCurrency);
  const paid = coefficient(row.fromAmount, scaleOf(row.fromCurrency), false);
  const got = coefficient(row.toAmount, bought, false) + coefficient(row.feeAmount, bought, true);
  const rate = coefficient(row.rate, walletFormats.rateScale, false);
  const one = 10n ** BigInt(walletFormats.rateScale + scaleOf("USDT") - scaleOf("USD"));
  return got === (row.toCurrency === "USDT" ? (paid * one) / rate : (paid * rate) / one);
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

/**
 * What the customer typed for one part of a payout destination, as it is sent and shown.
 * The codec takes nothing else. A wrong character stays, for the customer to see.
 */
export function tidyTarget(
  part: "name" | "account" | "routing" | "swift" | "address",
  text: string,
): string {
  if (part === "name") return text.normalize("NFC").replace(nameBlank, " ").trim();
  const joined = text.replace(nameBlank, "");
  // Not toUpperCase on the whole: it makes Latin letters out of a few others.
  return part === "address" || part === "routing"
    ? joined
    : joined.replace(/[a-z]/g, (letter) => letter.toUpperCase());
}

const messages: Readonly<Record<Locale, Readonly<Record<string, string>>>> = {
  "zh-CN": zhCN,
  "en-US": enUS,
};
export type MessageKey = keyof typeof zhCN;

/** Fills {brand}, {supportEmail}, {countries} and {ownership}; every other placeholder is the caller's. */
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
    ownership: `${Number(kycFields.ownershipThreshold)}`,
  };
  return (table[key] as string).replace(/\{(\w+)\}/g, (_, name: string) => {
    requireField(Object.hasOwn(known, name));
    return known[name] as string;
  });
}

export const isMessage = (key: string): key is MessageKey => Object.hasOwn(zhCN, key);

export const countryCodes: readonly string[] = countries.codes;
/** The shared copy names some countries itself. The browser knows the others. */
export function countryNames(locale: Locale): (code: string) => string {
  const others = new Intl.DisplayNames(locale, { type: "region" });
  return (code) => messages[locale][`country.${code}`] ?? `${others.of(code)}`;
}

// JSON.parse keeps the last duplicate silently and forgets how a number was
// spelled. The body already parsed, so a colon always follows a key of the
// innermost object, and every number belongs to an integer field.
function scan(text: string) {
  const scopes: Set<string>[] = [];
  let last = "";
  for (const [token] of text.matchAll(/"(?:[^"\\]|\\.)*"|-?\d[\d.eE+-]*|[{}:]/g)) {
    if (token === "{") scopes.push(new Set());
    else if (token === "}") scopes.pop();
    else if (token === ":") {
      const keys = scopes.at(-1) as Set<string>;
      const key: string = JSON.parse(last);
      requireField(!keys.has(key));
      keys.add(key);
    } else {
      requireField(token.startsWith('"') || integer.test(token));
      last = token;
    }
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

const decimal = (value: unknown) => coefficient(value as string, 18, true);

// A field or an exact decimal sum against another field, on integer coefficients.
// A missing amount satisfies neither comparison.
function compares(rule: Condition, raw: Json, schema: DescMessage): boolean {
  const terms = (rule.sum ?? [rule.field as string]).map((path) => sibling(raw, schema, path));
  if (terms.includes(undefined)) return false;
  const total = terms.reduce<bigint>((sum, term) => sum + decimal(term), 0n);
  const bound = sibling(raw, schema, (rule.equals ?? rule.atMost) as string);
  if (bound === undefined) return false;
  return rule.equals === undefined ? total <= decimal(bound) : total === decimal(bound);
}

function holds(rule: Condition, raw: Json, schema: DescMessage): boolean {
  const check = (child: Condition) => holds(child, raw, schema);
  if (rule.not) return !check(rule.not);
  if (rule.if) return !check(rule.if) || check(rule.then as Condition);
  if (rule.iff) return check(rule.iff[0] as Condition) === check(rule.iff[1] as Condition);
  if (rule.all) return rule.all.every(check);
  if (rule.any) return rule.any.some(check);
  if (rule.atMost !== undefined || rule.equals !== undefined) return compares(rule, raw, schema);
  const value = sibling(raw, schema, rule.field as string);
  if (rule.present !== undefined) return (value !== undefined) === rule.present;
  if (rule.every) {
    const of = schema.fields.find((row) => row.name === rule.field)?.message as DescMessage;
    return (value as Json[]).every((item) => holds(rule.every as Condition, item, of));
  }
  if (rule.distinct) {
    const of = schema.fields.find((row) => row.name === rule.field)?.message as DescMessage;
    const own = (value as Json[]).map((item) => sibling(item, of, rule.distinct as string));
    return new Set(own).size === own.length;
  }
  if (rule.in) return rule.in.includes(value);
  if (rule.same !== undefined) {
    return value !== undefined && value === sibling(raw, schema, rule.same);
  }
  if (rule.statusOf !== undefined) {
    const table = shared[rule.table as string] as Json;
    const from = sibling(raw, schema, rule.statusOf) as string;
    return Object.hasOwn(table, from) && value === table[from];
  }
  // Positive or zero.
  if (value === undefined) return false;
  return decimal(value) > 0n === (rule.positive === true);
}

function object(raw: unknown, schema: DescMessage) {
  requireField(isObject(raw));
  let found = 0;
  for (const field of schema.fields) {
    const rule = rules[`${schema.name}.${field.name}`] ?? { format: "" };
    if (!Object.hasOwn(raw, field.jsonName)) {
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
  // Cross field rules see only valid values.
  requireField((crossRules[schema.name] ?? []).every((rule) => holds(rule, raw, schema)));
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
    // The schema's only other kind is uint32. scan() has judged its spelling.
    else requireField(typeof item === "number" && item < 2 ** 32);
  };
  if (field.fieldKind !== "list") return one(raw);
  requireField(Array.isArray(raw));
  // A message with a cursor is one page of a longer list.
  const page = schema.fields.some((other) => other.name === "next_cursor");
  requireField(!page || raw.length <= walletFormats.pageSize);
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
    case "label":
    case "name":
      return requireField(
        length <= (rule.max as number) &&
          typed.fits.test(value) &&
          !typed.blank.test(value) &&
          !typed.deny[rule.format].test(value),
      );
    case "address":
      return requireField(
        matches("address") &&
          (sibling(parent, schema, rule.by as string) !== "ERC20" || checksummed(value)),
      );
    case "mediaType":
      return requireField(media.includes(value));
    case "kycSlot":
      return requireField(kycSlots.includes(value));
    case "recoverySlot":
      return requireField(recoverySlots.includes(value));
    case "anySlot":
      return requireField(kycSlots.includes(value) || recoverySlots.includes(value));
    case "enum":
      return requireField(member(rule, value));
    case "money":
      coefficient(value, scaleFor(rule, parent, schema), rule.allowZero === true);
      return;
    case "rate":
      coefficient(value, walletFormats.rateScale, false);
      return;
    case "email":
      // RFC 5321 also bounds the local part to 64 octets.
      return requireField(value.length <= 254 && email.test(value) && value.indexOf("@") <= 64);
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
    requireField(
      bytes.length <= messageBytes(schema) && schema.typeName.startsWith("octoport.wallet.v1."),
    );
    // Keep a byte order mark so JSON.parse rejects it, as the server does.
    const source =
      typeof body === "string"
        ? body
        : new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(body);
    const raw: unknown = JSON.parse(source);
    scan(source);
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
