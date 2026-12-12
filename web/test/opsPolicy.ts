import sample from "./fixtures/operations.json" with { type: "json" };

const entry = sample.catalogue.items[0];
if (!entry) throw new Error("缺少资源样例");
export const issuer = [
  { id: "CP-011", name: "远岸贸易", internal: false },
  { id: "INTERNAL", name: "自营", internal: true },
  { id: "CP-022", name: "海岬贸易", internal: false },
];
export const rating = {
  ...entry,
  resourceId: "RATING-100000000000000000000000",
  section: "parties",
  kind: "RATING",
  value: "A",
  options: ["AA", "A", "B"],
  mode: "DEPOSIT",
  scale: 0,
  currency: "",
  minimum: "",
  maximum: "",
  used: "",
} as const;
export const near = {
  ...entry,
  resourceId: "NEAR_LIMIT-100000000000000000000000",
  section: "parties",
  kind: "NEAR_LIMIT",
  value: "400000.00",
  maximum: "500000.00",
  mode: "DEPOSIT",
} as const;
export const venue = {
  ...rating,
  resourceId: "VENUE_ENABLED-100000000000000000000000",
  section: "settings",
  kind: "VENUE_ENABLED",
  displayName: "远岸贸易 · 场所 A · A-01",
  pair: "BTC/USDT",
  value: "true",
  mode: "",
  options: ["true", "false"],
} as const;
export const template = {
  ...venue,
  resourceId: "QUOTE_TEMPLATE-100000000000000000000000",
  section: "prices",
  kind: "QUOTE_TEMPLATE",
  displayName: "远岸贸易",
  value: "",
  options: ["一级阶梯", "二级阶梯"],
} as const;
export const configuration = (...items: unknown[]) => ({ ...sample.catalogue, items, audit: [] });
export const active = {
  ...sample.users,
  items: sample.users.items.map((row) => ({
    ...row,
    role: "customer",
    enabled: true,
    locked: false,
    version: "8",
  })),
};
export const partyUsers = {
  ...active,
  items: active.items.map((row) => ({
    ...row,
    party: "CP-022",
    principal: "client-02",
    locked: true,
  })),
};
export const policyGrants = [
  "USER_ADMIN",
  "CONFIG_READ",
  near.resourceId,
  rating.resourceId,
  template.resourceId,
  venue.resourceId,
];
