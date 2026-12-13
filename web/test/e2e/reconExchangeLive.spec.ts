import { expect, test } from "@playwright/test";
import books from "../fixtures/books.json" with { type: "json" };
import desks from "../fixtures/exchange-desks.json" with { type: "json" };
import { batches, brief, report, selected } from "../reconExamples";
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

// Synthetic PostgreSQL cut. TestReconExchangeSubaccounts checks both
// discrepancies and all rollups against a fresh, independently built cut.
const summary = {
  ...brief,
  id: desks.batch,
  zone: desks.zone,
  owner: desks.owner,
  asOf: `${desks.asOf.slice(0, 23)}Z`,
  checks: [{ code: "RECON-05", state: "ALERT", count: "2" }],
  findingCount: "2",
};
for (const width of widths) {
  test(`RCN-05 · ${width} · 同币种差额相抵时分别追溯两个交易户`, async ({ page }) => {
    const reads: Record<string, string>[] = [];
    const { button, checkpoint, errors, profile } = await openConsole(
      page,
      width,
      ["OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES", "JOURNAL_READ", "RECON_READ"],
      (request, url) => {
        if (request.method() !== "GET") return;
        const path = url.pathname.slice(7);
        if (path === "/reconciliations")
          return { json: { ...batches, asOf: summary.asOf, items: [summary] } };
        if (path === `/reconciliations/${summary.id}`) return { json: report(summary, desks) };
        if (path === `/reconciliations/${summary.id}/board`)
          return { json: selected(desks, url.searchParams) };
        if (path === "/journals") {
          reads.push(Object.fromEntries(url.searchParams));
          return { json: { ...books.journals, asOf: summary.asOf, items: [], nextCursor: "" } };
        }
        return;
      },
    );
    profile.role = "ops-reader";
    profile.authorizationVersion = "4";
    await page.reload();
    const press = (name: string | RegExp) => button(name).press("Enter");
    await press("分层对账");
    await press(/B-7/);
    for (const [ledger, observed, delta] of [
      ["desk2", "-28", "-10"],
      ["exchange", "-8", "10"],
    ] as const) {
      await expect(button(/二层.*未解释 2/)).toBeVisible();
      await press("异常清单");
      await press(new RegExp(`RECON-05.*EUR/USD.*${ledger}.*红`));
      const detail = page.getByRole("region", { name: "明细组成" });
      await expect(detail.getByText(/本行只核对交易户/)).toContainText(`${ledger} 的 EUR 余额`);
      for (const value of ["-18", observed, delta])
        await expect(detail.getByText(value, { exact: true })).toBeVisible();
      await expect(button("补充核实记录")).toHaveCount(0);
      await checkpoint(`RCN-trading-${ledger}`);
      await press("查看相关流水");
      await expect(page.getByLabel("账本账户", { exact: true })).toHaveValue(ledger);
      await expect(page.getByLabel("币种", { exact: true })).toHaveValue("EUR");
      await expect
        .poll(() => reads.at(-1))
        .toEqual({ ledgerKey: ledger, currency: "EUR", limit: "200" });
      await press("返回分层对账");
    }
    await expect(button(/二层.*未解释 2/)).toBeVisible();
    expect(reads.filter((x) => x.ledgerKey)).toHaveLength(2);
    expect(errors).toEqual([]);
  });
}
