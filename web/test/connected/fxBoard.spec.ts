import { expect, type Page, test } from "@playwright/test";
import { journals } from "../../packages/contracts/src/books";
import { batches, read, trace } from "../../packages/contracts/src/operations";
import { batchPattern, page as boardPage } from "../../packages/contracts/src/reconboard";
import { button, journey, press, response, wrap } from "./browser";
import { loadFixture } from "./fixture";

const index = "/ops/v1/reconciliations";
type Batch = ReturnType<typeof batches>["items"][number];
type Phase = "sent" | "accepted" | "partial" | "conflict";
const counts = { sent: 6, accepted: 6, partial: 12, conflict: 13 };
const differences = {
  sent: ["REMOTE_ID", "STATE"],
  accepted: [],
  partial: ["FEE"],
  conflict: ["FEE", "REVIEW"],
};

// Select an actual list row or follow the original return target. Both paths
// must fetch the cut before the operator requests just its order layer.
async function orders(page: Page, row: Batch, phase: Phase, returning = false) {
  const path = `${index}/${row.id}/board`;
  const action = returning ? "返回分层对账" : new RegExp(`^${row.id}(?:\\s|$)`);
  const first = await response(page, path, "GET", () => press(page, action));
  const initial = read(boardPage, await first.text());
  expect(initial.batch).toBe(row.id);
  expect(Date.parse(initial.asOf)).toBe(Date.parse(row.asOf));
  await expect(page.locator(".recon-summary")).toBeVisible();
  const orderPage = await response(page, path, "GET", () => press(page, /^逐单\s*·\s*场所/));
  expect(new URL(orderPage.url()).searchParams.get("layer")).toBe("ORDER");
  const report = read(boardPage, await orderPage.text());
  expect(report.batch).toBe(row.id);
  expect(report.asOf).toBe(initial.asOf);
  expect(report.nextCursor).toBe("");
  expect(report.items.length).toBe(counts[phase]);
  expect(
    report.items.every(
      (item) => item.code === "RECON-02" && item.orderKind === "FX" && item.asset === "EUR/USD",
    ),
  ).toBe(true);
  expect(
    report.items
      .filter((item) => item.severity === "RED")
      .map((item) => item.field)
      .sort(),
  ).toEqual(differences[phase]);
  if (phase === "partial" || phase === "conflict") {
    const charge = report.items.find((item) => item.field === "FEE");
    expect(charge?.expected).toBe("0.04");
    expect(charge?.observed).toBe("0.05");
    expect(charge?.difference).toBe("0.01");
  }
  await expect(
    page.getByRole("region", { name: "对账明细" }).locator("article > button"),
  ).toHaveCount(counts[phase]);
  return report;
}

test("外汇对账", async ({ page }) => {
  const order = process.env.LPMM_REVIEW_ID;
  if (!order || !/^H-[1-9]\d{0,18}$/.test(order)) throw Error("缺少本轮外汇外单");
  const hedge = order.replace("H-", "H");
  const fee = new RegExp(`RECON-02.*手续费.*${hedge}/F[1-9]\\d*.*0\\.01.*红`);
  const jump = `追溯外汇外单 ${order}`;
  const details = page.getByRole("region", { name: "明细组成" });
  const field = (value: string) => details.getByText(value, { exact: true });
  const wrongActions = button(page, /查看场所订单|核查外单|补充核实记录/);
  const selectFee = async () => {
    await press(page, fee);
    for (const value of ["0.04", "0.05", "0.01"]) await expect(field(value)).toBeVisible();
    await expect(button(page, jump)).toBeVisible();
    await expect(wrongActions).toHaveCount(0);
  };
  const writes: string[] = [];
  page.on("request", (req) => {
    if (!["GET", "HEAD", "OPTIONS"].includes(req.method())) {
      writes.push(`${req.method()} ${new URL(req.url()).pathname}`);
    }
  });
  await journey(page, loadFixture(), "ops-reader", async () => {
    const { partial, conflict } = await test.step("核对发送与确认批次的原号", async () => {
      await expect(page.getByText(/目录版本/)).toBeVisible();
      const reply = await response(page, index, "GET", () => press(page, "分层对账"));
      const list = read(batches, await reply.text());
      const [conflict, partial, accepted, sent] = list.items;
      if (
        !conflict ||
        !partial ||
        !accepted ||
        !sent ||
        list.items.length !== 4 ||
        list.nextCursor ||
        !list.items.every(
          (item) =>
            batchPattern.test(item.id) && item.entity === "issuer" && item.owner === "finance",
        )
      ) {
        throw Error("本轮四个对账批次不完整");
      }
      await orders(page, sent, "sent");
      await press(page, new RegExp(`RECON-02.*场所回报号.*${hedge}.*红`));
      await expect(details).toContainText("尚未确认远端单号");
      await expect(field("UNKNOWN")).toHaveCount(1);
      await expect(details).toContainText("按原号逐字比对");
      await response(page, index, "GET", () => press(page, "返回批次列表"));
      await orders(page, accepted, "accepted");
      await press(page, new RegExp(`RECON-02.*场所回报号.*${hedge}.*相符`));
      await expect(field("UNKNOWN")).toHaveCount(2);
      await expect(details).not.toContainText("尚未确认远端单号");
      return { partial, conflict };
    });

    const { original, fill, orderId, quoteId, party, obligationId } =
      await test.step("从部分成交批次追溯当前外单", async () => {
        await response(page, index, "GET", () => press(page, "返回批次列表"));
        const old = await orders(page, partial, "partial");
        await selectFee();
        const reply = await response(page, `/ops/v1/traces/${order}`, "GET", () =>
          press(page, jump),
        );
        const current = read(trace, await reply.text());
        expect(current.batch?.id).toBe(conflict.id);
        expect(current.batch?.id).not.toBe(partial.id);
        await expect(page.getByRole("heading", { name: `对账批次 ${conflict.id}` })).toBeVisible();
        expect(current.pair).toBe("BTC/EUR");
        expect(current.amount).toBe("1000");
        const linked = current.legs
          .filter((leg) => leg.type === "FX" && leg.pair === "EUR/USD")
          .flatMap((leg) => leg.external);
        const [external] = linked;
        if (
          !external ||
          linked.length !== 1 ||
          external.id !== order ||
          external.state !== "UNVERIFIED" ||
          external.confirmed !== "400" ||
          external.held !== "600" ||
          external.fills.length !== 1 ||
          external.fills[0]?.quantity !== "400" ||
          external.fills[0]?.price !== "1.119"
        ) {
          throw Error("当前外汇链路未保留原外单的成交和余量");
        }
        const fx = page.locator(".ops-external");
        await expect(fx.locator(".ops-heading mark")).toHaveText(order);
        await expect(fx).toContainText("回报待核实");
        await expect(fx.locator("dd").nth(1)).toHaveText("400 EUR");
        await expect(fx.locator("dd").nth(2)).toHaveText("600 EUR");
        await expect(fx.locator(".ops-fill")).toHaveCount(1);
        await expect(fx).toContainText("本机回报索引 FIX-");
        await expect(wrongActions).toHaveCount(0);
        await wrap(page, 390);
        const charge = old.items.find((item) => item.field === "FEE");
        const id = new RegExp(`^${hedge}/F([1-9]\\d*)$`).exec(charge?.reference ?? "")?.[1];
        if (!id || current.party !== "client") throw Error("原费行与客户成交无法识别");
        return {
          original: old,
          fill: `F-${id}`,
          orderId: current.orderId,
          quoteId: current.quoteId,
          party: current.party,
          obligationId: current.obligationId,
        };
      });

    await test.step("返回原批次核对手续费与流水", async () => {
      const restored = await orders(page, partial, "partial", true);
      expect(JSON.stringify(restored) === JSON.stringify(original)).toBe(true);
      await expect(page.getByRole("heading", { name: `对账批次 ${conflict.id}` })).toHaveCount(0);
      await expect(button(page, /RECON-02.*回报复核/)).toHaveCount(0);
      await selectFee();
      const reply = await response(page, "/ops/v1/journals", "GET", () =>
        press(page, "查看相关流水"),
      );
      const query = new URL(reply.url()).searchParams;
      expect(query.get("referenceType")).toBe("HEDGE");
      expect(query.get("reference")).toBe(order);
      const { items, nextCursor } = read(journals, await reply.text());
      const [execution, sale] = items;
      expect(nextCursor).toBe("");
      if (
        !execution ||
        items.length !== 2 ||
        execution.kind !== "VENUE_FILL" ||
        execution.reversible ||
        sale?.kind !== "CLIENT_TRADE" ||
        !execution.entries.some(
          (e) =>
            e.category === "FEE" && e.currency === "USD" && e.side === "D" && e.amount === "0.04",
        )
      ) {
        throw Error("外汇成交凭证未关联原外单或实际入账费用");
      }
      const client = { type: "CLIENT_ORDER", reference: "customer-a", party };
      const quote = { type: "QUOTE", reference: quoteId, party };
      expect(execution.links).toEqual([
        client,
        { type: "FILL", reference: fill, party: "" },
        { type: "HEDGE", reference: order, party: "" },
        quote,
        { type: "TRIGGER", reference: orderId, party },
      ]);
      expect(sale.links).toEqual([
        client,
        { type: "OBLIGATION", reference: obligationId, party },
        { type: "ORDER", reference: orderId, party },
        quote,
      ]);
      await expect(page.getByLabel("追踪编号")).toHaveValue(order);
      await expect(
        page.getByRole("region", { name: "记账动作" }).locator("article > button"),
      ).toHaveCount(2);
      const again = await orders(page, partial, "partial", true);
      expect(JSON.stringify(again) === JSON.stringify(original)).toBe(true);
    });

    await test.step("核对最新批次的回报复核", async () => {
      await response(page, index, "GET", () => press(page, "返回批次列表"));
      await orders(page, conflict, "conflict");
      await expect(button(page, fee)).toBeVisible();
      await press(page, new RegExp(`RECON-02.*回报复核.*${hedge}.*红`));
      await expect(field("CLEAR")).toBeVisible();
      await expect(field("OPEN")).toBeVisible();
      await expect(button(page, jump)).toBeVisible();
      await expect(wrongActions).toHaveCount(0);
      await wrap(page, 390);
    });
  });
  expect(writes).toEqual(["POST /ops/v1/session/login", "POST /ops/v1/session/logout"]);
});
