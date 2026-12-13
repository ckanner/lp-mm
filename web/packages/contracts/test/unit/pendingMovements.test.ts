import { expect, test } from "vitest";
import sample from "../../../../test/fixtures/movements.json";
import { pendingPage } from "../../src/movements";
import { read } from "../../src/operations";

test("待核对只含核对号、账户代号与收付事实，分别保留发生时间", () => {
  const page = read(pendingPage, JSON.stringify(sample.pending));
  expect(page).toEqual(sample.pending);
  const item = page.items[0];
  if (!item) throw new Error("缺少换汇示例");
  expect(item.legs.map((leg) => [leg.currency, leg.amount, leg.occurredAt])).toEqual([
    ["USD", "-20", "2026-12-12T19:05:00.000Z"],
    ["EUR", "18", "2026-12-12T19:18:00.000Z"],
  ]);
  const reject = (change: object) =>
    expect(() => pendingPage({ ...page, items: [{ ...item, ...change }] })).toThrow();
  for (const pendingId of [
    item.pendingId.slice(1),
    item.pendingId.toUpperCase(),
    `P-${"f".repeat(31)}`,
    `P-${"0".repeat(33)}`,
  ])
    reject({ pendingId });
  reject({ kind: "BROKER_CLOSE" });
  reject({ recordedAt: "2026-12-12" });
  reject({ memo: "private" });
  for (const bad of [
    { amount: -20 },
    { currency: "" },
    { occurredAt: undefined },
    { legId: "other" },
    { proof: "sample" },
    { reference: "bank-reference" },
    { source: "customer" },
    { recipientId: "hidden" },
  ])
    reject({ legs: [{ ...item.legs[0], ...bad }, item.legs[1]] });
});
