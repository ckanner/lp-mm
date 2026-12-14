import { expect, test } from "vitest";
import sample from "../../../../test/fixtures/pair-setup.json";
import archived from "../../../../test/fixtures/rule-history.json";
import { read } from "../../src/operations";
import { change, rule, ruleHistory, rules } from "../../src/policyboard";

function first<T>(items: T[]): T {
  const item = items[0];
  if (!item) throw Error("首配样例缺项");
  return item;
}

const { page, history, change: request } = sample;
const base = first(page.items);
const detail = base.detail;
const offer = first(detail.options);
const config = offer.setup;
const owner = first(config.subjects);
const spot = first(owner.routes);
const foreign = first(owner.routes.slice(1));
const level = first(owner.tiers);
const session = first(config.sessions);
const quote = (patch: object, pair = base.pair) =>
  rule({
    ...base,
    pair,
    detail: { ...detail, options: [{ ...offer, setup: { ...config, ...patch } }] },
  });

function bothReject(patch: object) {
  expect(() => quote(patch)).toThrow();
  expect(() =>
    ruleHistory({
      ...history,
      detail: { ...history.detail, selected: { ...offer, setup: { ...config, ...patch } } },
    }),
  ).toThrow();
}

test("首配仅接受首版、正确主体、原始审批和未过期的生效证明", () => {
  expect(read(rules, JSON.stringify(page))).toEqual(page);
  expect(read(ruleHistory, JSON.stringify(history))).toEqual(history);
  expect(read(change, JSON.stringify(request))).toEqual(request);
  for (const patch of [
    { oldValue: "previous" },
    { resourceId: "PAIR_SETUP-1" },
    { detailFingerprint: undefined },
    { value: "alias.with:scope" },
    { value: "UNCONFIGURED" },
    { setup: config },
  ])
    expect(() => change({ ...request, ...patch })).toThrow();
  for (const patch of [
    { value: "existing" },
    { party: "someone" },
    { detail: { ...detail, current: offer } },
    { detail: { ...detail, current: { value: "" } } },
    { detail: { ...detail, options: [{ value: offer.value, multiplier: "1" }] } },
    { detail: { ...detail, options: [detail.current] } },
    { detail: { ...detail, options: [{ ...offer, value: "UNCONFIGURED" }] } },
    { detail: { ...detail, options: [{ ...offer, value: "bad.id" }] } },
    { detail: { ...detail, options: [] }, options: [] },
    { detail: { ...detail, options: [offer, offer] }, options: [offer.value, offer.value] },
  ])
    expect(() => rule({ ...base, ...patch })).toThrow();
  const many = Array.from({ length: 17 }, (_, i) => ({ ...offer, value: `option-${i}` }));
  expect(() =>
    rule({
      ...base,
      detail: { ...detail, options: many },
      options: many.map((entry) => entry.value),
    }),
  ).toThrow();
  const next = { ...offer, value: "other", setup: { ...config, fiatVersion: "0" } };
  expect(() =>
    rule({
      ...base,
      detail: { ...detail, options: [offer, next] },
      options: [offer.value, next.value],
    }),
  ).toThrow();

  for (const patch of [
    { sourceBefore: "1" },
    { sourceAfter: "2" },
    { subject: "client" },
    { party: "other" },
    { venue: "spot" },
    { pair: "BTC/USD" },
    { selected: { value: offer.value, tiers: owner.tiers } },
    {
      selected: {
        ...offer,
        setup: { ...config, until: history.audit.effectiveAt.replace("Z", "000Z") },
      },
    },
  ])
    expect(() => ruleHistory({ ...history, detail: { ...history.detail, ...patch } })).toThrow();
  const instant = history.audit.effectiveAt.replace("Z", "001Z");
  const prior = { ...history.detail, selected: { ...offer, setup: { ...config, until: instant } } };
  expect(ruleHistory({ ...history, detail: prior }).detail).toEqual(prior);
  expect(() =>
    ruleHistory({ ...history, status: "LEGACY_UNAVAILABLE", detail: undefined }),
  ).toThrow();
  expect(() =>
    ruleHistory({ ...history, audit: { ...history.audit, kind: "PAIR_SETUP" } }),
  ).toThrow();
  const old = archived.QUOTE_TEMPLATE;
  expect(() =>
    ruleHistory({ ...old, detail: { ...old.detail, sourceBefore: "0", sourceAfter: "1" } }),
  ).toThrow();
});

test("首配详情与归档共同核对币种、产品腿、时段及全部主体", () => {
  for (const patch of [
    { quantityScale: 19 },
    { quantityScale: -1 },
    { priceScale: 1.1 },
    { quantityScale: "8" },
    { amountScale: 0 },
    { amountScale: 1 },
    { quantityScale: 1 },
    { currency: "USD" },
    { anchorAsset: "USD" },
    { anchorAsset: "DOGE", spot: "BTC/DOGE" },
    { spot: "ETH/USDT" },
    { fx: "USD/EUR" },
    { fx: "" },
    { fxOp: "MULTIPLY" },
    { fxOp: "NONE" },
    { depegLower: "1.000000000000000001" },
    { depegUpper: "0.999999999999999999" },
    { always: true },
    { sessions: [] },
    { always: true, sessions: [] },
    { sessions: [session, session] },
    { sessions: [{ ...session, start: session.end }] },
    { subjects: [] },
    { subjects: [owner, owner] },
    { subjects: [{ ...owner, subject: "dealer" }] },
    {
      subjects: Array.from({ length: 9 }, (_, i) => ({
        ...owner,
        subject: i ? `desk${i}` : "client",
      })),
    },
    { bankKey: "not-public" },
    { fiatVersion: "-1" },
  ])
    bothReject(patch);
  expect(() => quote({ spot: "DOGE/USDT" }, "DOGE/EUR")).toThrow();
  // A complete customer route cannot fill in the missing leg of a dealer.
  const dealer = first(config.subjects.slice(1));
  for (const route of dealer.routes) {
    bothReject({ subjects: [owner, { ...dealer, routes: [route] }] });
  }
  const usd = {
    currency: "USD",
    fx: "",
    fxOp: "NONE",
    always: true,
    sessions: [],
    fiatVersion: "0",
    subjects: [{ ...owner, routes: [spot] }],
  };
  expect(quote(usd, "BTC/USD").pair).toBe("BTC/USD");
  const jpy = {
    currency: "JPY",
    fx: "USD/JPY",
    fxOp: "MULTIPLY",
    amountScale: 0,
    subjects: [{ ...owner, routes: [spot, { ...foreign, instrument: "USD/JPY" }] }],
  };
  expect(quote(jpy, "BTC/JPY").pair).toBe("BTC/JPY");
  expect(() => quote({ ...jpy, amountScale: 2 }, "BTC/JPY")).toThrow();
  expect(() => quote({ ...jpy, fxOp: "DIVIDE" }, "BTC/JPY")).toThrow();
});

test("首配数量、点差、期限与路线逐主体独立验证，保留十进制精度", () => {
  for (const patch of [
    { routes: [] },
    { routes: [spot] },
    { routes: [foreign] },
    { routes: [spot, spot, foreign] },
    { routes: [{ ...spot, venue: "a:b" }, foreign] },
    { routes: [{ ...spot, inventory: "private" }, foreign] },
    { routes: [...owner.routes, { ...spot, instrument: "BTC/USD" }] },
    { routes: [spot, { ...foreign, venue: spot.venue }] },
    { routes: Array.from({ length: 17 }, (_, i) => ({ ...spot, venue: `v${i}` })) },
    { tiers: [] },
    { tiers: [level, level] },
    { tiers: [...owner.tiers, level, level] },
    {
      tiers: [
        { ...level, extraBps: "1" },
        { through: "0.10", extraBps: "0.999999999999999999" },
      ],
    },
    { tiers: [{ ...level, extraBps: "10000" }] },
    { tiers: [{ ...level, extraBps: "9990" }] },
    { manualBps: "10000" },
    { globalBps: "10000" },
    { pairBps: "10000" },
    { routes: [{ ...spot, customerBps: "10000" }, foreign] },
    { pairBps: "", globalBps: "", routes: [{ ...spot, customerBps: "" }, foreign] },
    { ttlMs: "9223372036855" },
    { settleWithinUs: "9223372036854776" },
    { settleWithinUs: "0" },
  ])
    bothReject({ subjects: [{ ...owner, ...patch }] });
  const alt = { ...foreign, venue: spot.venue, customerBps: spot.customerBps };
  const policy = {
    ...owner,
    ttlMs: "9223372036854",
    settleWithinUs: "9223372036854775",
    manualBps: "",
    globalBps: "",
    pairBps: "",
    routes: [spot, alt],
    tiers: [{ through: "1", extraBps: "9989.999999999999999999" }],
  };
  expect(quote({ subjects: [policy] }).pair).toBe("BTC/EUR");
  expect(quote({ subjects: [{ ...policy, routes: [spot, foreign] }] }).pair).toBe("BTC/EUR");
  const direct = (pairBps: string) =>
    quote(
      {
        currency: "USD",
        fx: "",
        fxOp: "NONE",
        spot: "",
        sessions: [],
        always: true,
        subjects: [{ ...policy, routes: [], pairBps, tiers: [{ through: "1", extraBps: "1" }] }],
      },
      "USDT/USD",
    );
  expect(direct("0").pair).toBe("USDT/USD");
  expect(() => direct("")).toThrow();
  expect(() => direct("9999")).toThrow();
  expect(() =>
    quote({ spot: "", subjects: [{ ...policy, routes: [foreign] }] }, "USDT/EUR"),
  ).toThrow();
  expect(quote({ spot: "", subjects: [{ ...owner, routes: [foreign] }] }, "USDT/EUR").pair).toBe(
    "USDT/EUR",
  );
});
