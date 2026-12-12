import { expect, test } from "@playwright/test";
import book from "../fixtures/books.json" with { type: "json" };
import pg from "../fixtures/journal-links.json" with { type: "json" };
import missing from "../fixtures/missing-obligation.json" with { type: "json" };
import recon from "../fixtures/reconboard.json" with { type: "json" };
import { batches, brief, selected } from "../reconExamples";
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

const red = { state: "DIFFERENCE", differences: "1", unexplained: "1" };
const board = {
  ...recon.full,
  checks: recon.full.checks.map((check) =>
    check.code === "SETTLE-04" ? { ...check, ...red } : check,
  ),
  layers: recon.full.layers.map((layer) =>
    layer.layer === "SETTLEMENT" ? { ...layer, ...red } : layer,
  ),
  items: recon.full.items.map((row) => (row.field === "HOLD" ? missing : row)),
};
const summary = {
  ...brief,
  asOf: `${recon.full.asOf.slice(0, 23)}Z`,
  checks: ["RECON-02", "SETTLE-04"].map((code) => ({ code, state: "ALERT", count: "1" })),
  findingCount: "2",
};
const batch = {
  ...summary,
  cursors: [],
  findings: board.items
    .filter((row) => row.severity === "RED")
    .map((finding) => ({
      id: finding.id,
      batch: summary.id,
      code: finding.code,
      asset: finding.asset,
      source: finding.venue,
      reference: finding.reference,
      expected: finding.expected,
      observed: finding.observed,
      difference: finding.difference,
      reason: finding.reason,
      version: finding.version,
      proof: "",
      owner: summary.owner,
      state: "OPEN",
      notes: [],
    })),
};
const journalPath = `/journals/${pg.first.id}`;
const journals = { ...book.journals, asOf: pg.first.at };
const first = { ...journals, items: [pg.first], nextCursor: "more-actions" };
const other = { ...journals, items: [book.journal] };
const read = ["JOURNAL_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"];

for (const width of widths) {
  test(`JRN-04 / RCN-05 · ${width} · 关联逐组查验、过期重读与红项精确检索`, async ({ page }) => {
    test.setTimeout(65000);
    const list: Record<string, string>[] = [],
      detail: Record<string, string>[] = [];
    let changed = true;
    const { button, checkpoint, profile, errors } = await openConsole(
      page,
      width,
      read,
      (request, url) => {
        if (request.method() !== "GET") return;
        const path = url.pathname.slice(7),
          query = Object.fromEntries(url.searchParams);
        if (path === "/journals") {
          list.push(query);
          if (query.referenceType === "HEDGE" && query.reference === "H-1") return { json: other };
          if (query.referenceType === "ORDER" && query.reference === "O1") return { json: other };
          if (query.cursor === "more-actions") return { json: other };
          return { json: first };
        }
        if (path === journalPath) {
          detail.push(query);
          if (!url.search) return { json: pg.first };
          if (query.cursor !== pg.first.nextLinkCursor) return;
          if (changed) {
            changed = false;
            return { status: 409, json: { code: "VERSION_CONFLICT", requestId: "R-1" } };
          }
          return { json: pg.last };
        }
        if (path === "/reconciliations") return { json: { ...batches, items: [summary] } };
        if (path === "/reconciliations/B-1") return { json: batch };
        if (path === "/reconciliations/B-1/board")
          return { json: selected(board, url.searchParams) };
        return;
      },
    );
    const key = (text: string | RegExp) => button(text).press("Enter");
    await key(/J-CASH-4/);
    await expect(page.getByText("关联 1–50 / 53")).toBeVisible();
    await expect(button("上一组关联")).toBeDisabled();
    await checkpoint("JRN-first");
    await key("下一组关联");
    await expect(page.getByRole("alert")).toContainText("原动作或关联版本已变化");
    await expect(page.getByRole("region", { name: "记账明细" })).toHaveCount(0);
    await checkpoint("JRN-stale");
    await key("重读首组关联");
    await expect(button("上一组关联")).toBeDisabled();
    await button("下一组关联").press("Space");
    await expect(page.getByText("关联 51–53 / 53")).toBeVisible();
    await expect(button("下一组关联")).toBeDisabled();
    await expect(page.getByText(/报价.*Q9/)).toBeVisible();
    await expect(page.getByText(/报价.*Q6/)).toHaveCount(0);
    await expect(page.getByText(/USDT 合计 0/)).toBeVisible();
    await expect(button("复核原动作冲正")).toHaveCount(0);
    await checkpoint("JRN-last");
    await key("上一组关联");
    await expect(page.getByText("关联 1–50 / 53")).toBeVisible();
    expect(detail).toEqual([
      {},
      { cursor: pg.first.nextLinkCursor },
      {},
      { cursor: pg.first.nextLinkCursor },
      {},
    ]);
    await key("下一页");
    await expect(button(/J-5/)).toBeVisible();
    expect(list).toEqual([{ limit: "200" }, { limit: "200", cursor: "more-actions" }]);
    profile.role = "ops-reader";
    profile.authorizationVersion = "4";
    profile.grants.push("RECON_READ");
    await page.reload();
    await key("分层对账");
    await key(/B-1/);
    await key("异常清单");
    await key(/SETTLE-04.*占用.*红/);
    await expect(page.getByText(/占用未关联履约/)).toBeVisible();
    await expect(button(/查看场所订单|查看履约|相关流水|查流水/)).toHaveCount(0);
    await checkpoint("RCN-hold");
    await key(/RECON-02.*手续费.*红/);
    await expect(button("核对外部账户")).toHaveCount(0);
    await expect(button("补充核实记录")).toHaveCount(0);
    await checkpoint("RCN-hotspot");
    await key("查看相关流水");
    await expect(button(/J-5/)).toBeVisible();
    expect(list.at(-1)).toEqual({ referenceType: "HEDGE", reference: "H-1", limit: "200" });
    await expect(page.getByLabel("追踪编号")).toHaveValue("H-1");
    await checkpoint("RCN-hedge");
    await key("返回分层对账");
    await page.getByLabel("限定币种或币对").fill("BTC/USDT");
    await key("应用筛选");
    await button(/RECON-07.*价格/)
      .first()
      .press("Enter");
    await key("查看相关流水");
    await expect(button(/J-5/)).toBeVisible();
    expect(list.at(-1)).toEqual({ referenceType: "ORDER", reference: "O1", limit: "200" });
    expect(list).toHaveLength(4);
    expect(errors).toEqual([]);
    expect(await page.evaluate(() => sessionStorage.length)).toBe(0);
  });
}
test("JRN-04 · 390 · 只读关联也能按键滚动并取完 1202 个编号", async ({ page }) => {
  test.setTimeout(65000);
  const all = Array.from({ length: 1202 }, (_, n) => ({
    type: "QUOTE",
    reference: `Q${1000 + n}`,
    party: "",
  }));
  const cursor = (n: number) => `L.${n}.${"a".repeat(64)}`;
  const journal = (n: number) => ({
    ...book.journal,
    links: all.slice(n, n + 50),
    linkCount: all.length,
    ...(n + 50 < all.length ? { nextLinkCursor: cursor(n + 50) } : {}),
  });
  let start = 0;
  const { button, checkpoint, errors } = await openConsole(page, 390, read, (request, url) => {
    if (request.method() !== "GET") return;
    if (url.pathname === "/ops/v1/journals" && url.search === "?limit=200")
      return { json: { ...book.journals, items: [journal(0)] } };
    if (
      url.pathname === `/ops/v1/journals/${book.journal.id}` &&
      url.search === (start ? `?cursor=${cursor(start)}` : "")
    ) {
      const row = journal(start);
      start += row.links.length;
      return { json: row };
    }
    return;
  });
  await button(/J-5/).press("Enter");
  const list = page.getByRole("region", { name: "本组关联编号" });
  const next = button("下一组关联");
  for (let i = 0; i < all.length; i += 50) {
    await expect(
      page.getByText(`关联 ${i + 1}–${Math.min(all.length, i + 50)} / 1202`),
    ).toBeVisible();
    await expect(list.locator("span")).toHaveText(
      all.slice(i, i + 50).map((item) => new RegExp(`报价.*${item.reference}`)),
    );
    if (i === 0) {
      await next.press("Tab");
      await expect(list).toBeFocused();
      await page.keyboard.press("End");
      await expect
        .poll(() =>
          list.evaluate(
            (el) => el.scrollTop > 0 && el.scrollTop + el.clientHeight >= el.scrollHeight - 1,
          ),
        )
        .toBe(true);
      await checkpoint("JRN-quotes");
      await list.focus();
      await page.keyboard.press("Shift+Tab");
    }
    if (i + 50 < all.length) {
      await expect(next, `当前起始编号 ${i + 1}`).toBeFocused();
      await page.keyboard.press("Enter");
    }
  }
  await expect(next).toBeDisabled();
  await expect(button("上一组关联")).toBeFocused();
  expect(start).toBe(all.length);
  expect(errors).toEqual([]);
});
