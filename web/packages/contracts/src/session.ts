import { create, type DescMessage, fromJsonString, toJsonString } from "@bufbuild/protobuf";
import { LoginRequestSchema, PairDirectorySchema, SessionSchema } from "../gen/trading_pb";
import type { Precision } from "./trading";

export type Account = Readonly<{ id: string; name: string; internal: boolean }>;
export type Session = Readonly<{
  organization: string;
  principal: string;
  account: string;
  role: "customer" | "platform-reader" | "dealer" | "operator" | "ops-reader";
  authorizationVersion: string;
  csrf: string;
  expiresAt: string;
  accounts: readonly [Account, ...Account[]];
  grants: readonly string[];
  tradingLead: boolean;
}>;
export type Pair = Readonly<{ base: string; counter: string; precision: Precision }>;
export type Credentials = Readonly<{ username: string; password: string; otp: string }>;

function requireValid(valid: boolean): asserts valid {
  if (!valid) throw new TypeError("无法验证服务响应");
}
function read(body: string, schema: DescMessage) {
  try {
    requireValid(new TextEncoder().encode(body).length <= 65536);
    // Validate original input first. Parsing to plain JS alone loses duplicate
    // field names, including aliases written as Unicode escapes.
    fromJsonString(schema, body, { ignoreUnknownFields: false });
    return JSON.parse(body) as unknown;
  } catch {
    throw new TypeError("无法验证服务响应");
  }
}
function fields(value: unknown, keys: string): asserts value is Record<string, unknown> {
  requireValid(!!value && typeof value === "object" && !Array.isArray(value));
  const names = keys.split(" ");
  requireValid(
    Object.keys(value).length === names.length && names.every((name) => Object.hasOwn(value, name)),
  );
}
export function validID(value: unknown): value is string {
  return typeof value === "string" && /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(value);
}
function account(value: unknown): Account {
  fields(value, "id name internal");
  const { id, name, internal } = value;
  requireValid(
    validID(id) &&
      typeof internal === "boolean" &&
      typeof name === "string" &&
      !!name.trim() &&
      name.length <= 128 &&
      !/\p{Cc}|\p{Cf}/u.test(name),
  );
  return Object.freeze({ id, name, internal });
}
function validTime(value: unknown): value is string {
  if (typeof value !== "string" || !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/.test(value))
    return false;
  const date = new Date(value);
  return Number.isFinite(date.getTime()) && date.toISOString() === value;
}
export function decodeSession(body: string): Session {
  const value = read(body, SessionSchema);
  fields(
    value,
    "organization principal account role authorizationVersion csrf expiresAt accounts grants tradingLead",
  );
  const {
    organization,
    principal,
    account: id,
    role,
    authorizationVersion,
    csrf,
    expiresAt,
    grants,
    tradingLead,
  } = value;
  requireValid(validID(organization) && validID(principal));
  requireValid(
    role === "customer" ||
      role === "platform-reader" ||
      role === "dealer" ||
      role === "operator" ||
      role === "ops-reader",
  );
  requireValid(
    typeof authorizationVersion === "string" && /^[1-9]\d{0,17}$/.test(authorizationVersion),
  );
  requireValid(typeof csrf === "string" && /^[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]$/.test(csrf));
  requireValid(validTime(expiresAt) && typeof tradingLead === "boolean");
  requireValid(
    Array.isArray(grants) && grants.every(validID) && new Set(grants).size === grants.length,
  );
  requireValid(Array.isArray(value.accounts));
  const [first, ...rest] = value.accounts.map(account);
  requireValid(!!first && new Set([first, ...rest].map((row) => row.id)).size === rest.length + 1);
  requireValid(typeof id === "string");
  if (role === "customer" || role === "platform-reader")
    requireValid(!rest.length && !first.internal && first.id === id);
  else requireValid(id === "");
  const accounts: Session["accounts"] = [first, ...rest];
  return Object.freeze({
    organization,
    principal,
    account: id,
    role,
    authorizationVersion,
    csrf,
    expiresAt,
    accounts: Object.freeze(accounts),
    grants: Object.freeze(grants),
    tradingLead,
  });
}
function scale(value: unknown): value is number {
  return typeof value === "number" && Number.isInteger(value) && value >= 0 && value <= 18;
}
function currency(value: unknown): value is string {
  return typeof value === "string" && /^[A-Z][A-Z0-9]{1,11}$/.test(value);
}
function pair(item: unknown): Pair {
  fields(item, "base counter precision");
  const { base, counter, precision } = item;
  requireValid(currency(base) && currency(counter) && base !== counter);
  fields(precision, "quantity price amount");
  const { quantity, price, amount } = precision;
  requireValid(scale(quantity) && scale(price) && scale(amount));
  if (counter === "JPY") requireValid(amount === 0);
  if (["USD", "EUR", "GBP", "CAD", "CHF", "AUD", "HKD", "SGD"].includes(counter))
    requireValid(amount <= 2);
  return Object.freeze({ base, counter, precision: Object.freeze({ quantity, price, amount }) });
}
export function decodePairs(body: string): readonly Pair[] {
  const data = read(body, PairDirectorySchema);
  fields(data, "items");
  requireValid(Array.isArray(data.items));
  const items = data.items.map(pair);
  requireValid(new Set(items.map((row) => `${row.base}/${row.counter}`)).size === items.length);
  return Object.freeze(items);
}
export function encodeLogin(credentials: Credentials) {
  const { username, password, otp } = credentials;
  requireValid(
    typeof username === "string" &&
      !!username.trim() &&
      username.length <= 128 &&
      typeof password === "string" &&
      !!password &&
      password.length <= 1024 &&
      typeof otp === "string" &&
      /^\d{6}$/.test(otp),
  );
  return toJsonString(
    LoginRequestSchema,
    create(LoginRequestSchema, { username: username.trim(), password, otp }),
  );
}
