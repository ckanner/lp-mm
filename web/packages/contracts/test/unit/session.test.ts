import { expect, test } from "vitest";
import { decodePairs, decodeSession, encodeLogin } from "../../src/session";

const first = { id: "ACC-1", name: "授权示例甲", internal: false };
const sample = {
  organization: "HK-1",
  principal: "C-1",
  account: "ACC-1",
  role: "customer",
  authorizationVersion: "2",
  csrf: "A".repeat(43),
  expiresAt: "2026-12-12T13:00:00.000Z",
  accounts: [first],
  grants: [],
  tradingLead: false,
};
const second = { id: "ACC-2", name: "自营户", internal: true };
const wire = JSON.stringify;
test("会话只允许五种角色，客户只对应唯一外部账户，员工不指定默认交易对象", () => {
  for (const role of ["customer", "platform-reader"])
    expect(decodeSession(wire({ ...sample, role })).account).toBe("ACC-1");
  for (const role of ["operator", "ops-reader"]) {
    const profile = { ...sample, role, account: "", accounts: [], grants: ["CONFIG_READ"] };
    expect(decodeSession(wire(profile))).toEqual(profile);
  }
  expect(() =>
    decodeSession(wire({ ...sample, role: "dealer", account: "", accounts: [] })),
  ).toThrow();
  for (const role of ["operator", "ops-reader", "dealer"]) {
    const value = {
      ...sample,
      role,
      account: "",
      accounts: [second, first],
      grants: ["EXTERNAL_REVIEW", "CP-1"],
      tradingLead: role === "dealer",
    };
    const parsed = decodeSession(wire(value));
    expect(parsed).toEqual(value);
    expect(Object.isFrozen(parsed.accounts[0])).toBe(true);
  }
});
test("会话字段、UTC、授权版本、令牌末位、重复键及主体关联全量校验", () => {
  for (const change of [
    { organization: "" },
    { principal: "+" },
    { principal: 9 },
    { account: "ACC-2" },
    { account: null },
    { role: "dealer" },
    { role: "admin" },
    { authorizationVersion: 1 },
    { authorizationVersion: "0" },
    { authorizationVersion: "01" },
    { authorizationVersion: "1".repeat(19) },
    { csrf: "A".repeat(42) },
    { csrf: `${"A".repeat(42)}B` },
    { csrf: `${"A".repeat(42)}=` },
    { csrf: 23 },
    { expiresAt: 1 },
    { expiresAt: "2027-02-29T12:09:00.000Z" },
    { expiresAt: "2026-19-01T12:09:00.000Z" },
    { expiresAt: "yesterday" },
    { tradingLead: null },
    { tradingLead: undefined },
    { grants: "" },
    { grants: ["A", "A"] },
    { grants: [1] },
    { accounts: undefined },
    { accounts: [] },
    { accounts: [null] },
    { accounts: [first, second] },
    { accounts: [first, first] },
    { accounts: [{ ...first, internal: true }] },
    { accounts: [{ ...first, name: "" }] },
    { accounts: [{ ...first, name: 42 }] },
    { accounts: [{ ...first, name: "x".repeat(129) }] },
    { accounts: [{ ...first, name: "a\u202eb" }] },
    { accounts: [{ ...first, internal: 0 }] },
    { accounts: [{ ...first, id: "../" }] },
    { accounts: [{ ...first, other: true }] },
    { grants: undefined, scope: [] },
  ]) {
    expect(() => decodeSession(wire({ ...sample, ...change }))).toThrow("无法验证");
  }
  for (const body of [
    "{",
    wire(sample).replace('"role":', '"\\u0072ole":"operator","role":'),
    wire(sample).replace('"id":', '"id":"ACC-4","id":'),
    wire(sample) + " ".repeat(65535),
  ]) {
    expect(() => decodeSession(body)).toThrow("无法验证");
  }
});
test("流程只接受六位动态口令并保留密码前后空格，身份不从表单注入", () => {
  const input = { username: "  user  ", password: " sample ", otp: "012345", role: "dealer" };
  expect(JSON.parse(encodeLogin(input))).toEqual({
    username: "user",
    password: " sample ",
    otp: "012345",
  });
  expect(
    JSON.parse(encodeLogin({ ...input, username: "A".repeat(64), password: `${"汉".repeat(85)}x` }))
      .password,
  ).toHaveLength(86);
  for (const patch of [
    { username: " " },
    { username: "x".repeat(65) },
    { username: "/forbidden" },
    { password: "汉".repeat(86) },
    { password: "" },
    { password: "x".repeat(1025) },
    { otp: "12345" },
    { otp: "12345a" },
  ]) {
    expect(() => encodeLogin({ ...input, ...patch })).toThrow();
  }
});
test("授权交易对必须唯一，精度仅接受合法整数并校验结算币种", () => {
  const item = { base: "BTC", counter: "USDT", precision: { quantity: 8, price: 2, amount: 2 } };
  const testPair = (row: unknown) => decodePairs(wire({ items: [row] }));
  expect(decodePairs('{"items":[]}')).toEqual([]);
  expect(testPair(item)).toEqual([item]);
  expect(
    testPair({ ...item, counter: "JPY", precision: { quantity: 8, price: 2, amount: 0 } }),
  ).toHaveLength(1);
  expect(testPair({ ...item, counter: "USD" })).toHaveLength(1);
  for (const patch of [
    { base: "btc" },
    { counter: "A" },
    { counter: "BTC" },
    { base: 1 },
    { counter: "JPY" },
    { precision: null },
    { precision: { quantity: "8", price: 2, amount: 2 } },
    { precision: { quantity: 2.2, price: 2, amount: 2 } },
    { precision: { quantity: 8, price: 19, amount: 2 } },
    { precision: { quantity: 8, price: 2, amount: -1 } },
    { counter: "USD", precision: { quantity: 8, price: 2, amount: 3 } },
  ])
    expect(() => testPair({ ...item, ...patch })).toThrow();
  for (const body of [
    '{"items":1}',
    wire({ items: [item, item] }),
    wire({ items: [item] }).replace('"amount":2', '"amount":2,"amount":3'),
  ]) {
    expect(() => decodePairs(body)).toThrow();
  }
});
