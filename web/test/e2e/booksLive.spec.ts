import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";
import { cash, corrected, csv, exported, grants, proof, reason, reversal } from "../bookExamples";
import data from "../fixtures/books.json" with { type: "json" };
import old from "../fixtures/operations.json" with { type: "json" };
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

for (const width of widths) {
  test(`BG08+11 · ${width} · 追溯分录、冲正、不确定导出和未结试算`, async ({ page }) => {
    test.setTimeout(65000);
    const writes: string[] = [],
      reads: string[] = [],
      queries: string[] = [];
    let original = "",
      done = false,
      reader = false;
    const { profile, button, checkpoint, errors } = await openConsole(
      page,
      width,
      grants,
      (req, url) => {
        const path = url.pathname.slice(7),
          args = url.searchParams;
        const row = done ? corrected : cash;
        if (req.method() === "GET") {
          reads.push(path);
          if (path === "/cash-events")
            return { json: { ...old.cashPage, sources: [], journal: [] } };
          if (path === "/journals") {
            expect(args.get("limit")).toBe("200");
            queries.push(args.toString());
            if (args.has("ledgerKey")) {
              expect(Object.fromEntries(args)).toEqual({
                ledgerKey: "cash",
                currency: "USD",
                limit: "200",
              });
              return { json: { ...data.journals, items: [row] } };
            }
            if (args.has("referenceType")) {
              expect(Object.fromEntries(args)).toEqual({
                referenceType: "JOURNAL",
                reference: cash.id,
                limit: "200",
              });
              return { json: { ...data.journals, items: [row] } };
            }
            return { json: { ...data.journals, items: [row, data.journal] } };
          }
          if (path === `/journals/${cash.id}`) return { json: row };
          if (path === "/journals/J-5") return { json: data.journal };
          if (path === "/balances") {
            expect(args.get("limit")).toBe("200");
            if (args.get("tab") === "fees") return { json: data.fees };
            if (args.get("tab") === "settlement") return { json: data.settlementPartial };
            return {
              json: {
                ...data.balances,
                items: data.balances.items.filter((r) => r.ledgerKey === "cash"),
              },
            };
          }
          if (path === `/operations/${original}` && original)
            return { json: exported("fees", original, "finance").receipt };
          return undefined;
        }
        expect(req.method()).toBe("POST");
        expect(reader).toBe(false);
        const body = req.postDataJSON(),
          operationId = body.operationId;
        writes.push(path);
        expect(operationId).toMatch(/^[0-9a-f-]{36}$/);
        if (path === "/reversals") {
          expect(body).toEqual({
            operationId,
            reason,
            proof,
            journalId: cash.id,
            expectedVersion: "1",
          });
          done = true;
          return {
            json: {
              ...reversal,
              operationId,
              audit: { ...reversal.audit, operationId, actor: "finance" },
              journal: { ...reversal.journal, actor: "finance", operationId },
            },
          };
        }
        if (path === "/balances/export") {
          expect(body).toEqual({ operationId, tab: "fees", snapshot: data.fees.snapshot });
          if (!original) {
            original = operationId;
            return {
              json: { operationId, code: "RESULT_UNKNOWN", requestId: "req-9" },
              status: 503,
            };
          }
          expect(operationId).not.toBe(original);
          return { json: exported("fees", operationId, "finance") };
        }
        return undefined;
      },
    );
    await button("流水与追踪").press("Enter");
    await button(/J-5/).press("Space");
    await expect(page.getByText(/不能据此将场所成交分摊/)).toBeVisible();
    await expect(page.getByText(/BTC 合计 0.*USDT 合计 0/)).toBeVisible();
    await checkpoint("BG08-journal");
    await button(/J-CASH-6/).press("Enter");
    await page.getByLabel("更正凭据编号").fill(proof);
    await page.getByLabel("操作原因").fill(reason);
    await button("复核原动作冲正").press("Enter");
    await expect(page.getByText(/贷.*deposit/)).toHaveCount(2);
    expect(writes).toEqual([]);
    await checkpoint("BG08-reversal");
    await button("确认原动作冲正").click();
    await expect(page.getByText(/已核实操作回执/)).toBeVisible();
    await button(/J-CASH-6/).click();
    await expect(page.getByText("原动作已冲正")).toBeVisible();
    await expect(page.getByLabel("更正凭据编号")).toHaveCount(0);
    await button("余额与待结算").click();
    await button("查看账户流水").press("Enter");
    await expect(page.getByLabel("账本账户")).toHaveValue("cash");
    await expect(button(/J-CASH-6/)).toBeVisible();
    expect(queries.at(-1)).toContain("ledgerKey=cash");
    await button("返回余额与待结算").click();
    await button("待结算").click();
    await expect(page.getByText(/单侧释放试算.*不会改变正式占用/)).toBeVisible();
    await checkpoint("BG11-settlement");
    await button("手续费").press("Enter");
    await expect(page.getByText(/0\.008 USDT/)).toBeVisible();
    await button("导出 CSV").click();
    await checkpoint("BG11-export");
    await button("确认导出").press("Enter");
    await expect(button("查询原操作")).toBeVisible();
    expect(await page.evaluate(() => JSON.stringify(sessionStorage))).not.toMatch(
      /csv|proof|snapshot|机构|finance@|USDT|J-CASH|alpha/,
    );
    await page.reload();
    await button("余额与待结算").click();
    await expect(page.getByText(/不可导出/)).toBeVisible();
    await button("查询原操作").press("Enter");
    await expect(page.getByText(/原申请只有首次响应提供文件/)).toBeVisible();
    await expect(button("手续费")).toHaveAttribute("aria-pressed", "true");
    expect(reads.filter((path) => path.startsWith("/operations/"))).toEqual([
      `/operations/${original}`,
    ]);
    expect(writes).toEqual(["/reversals", "/balances/export"]);
    await button("导出 CSV").press("Enter");
    const download = page.waitForEvent("download");
    await button("确认导出").click();
    const item = await download;
    expect(item.suggestedFilename()).toBe("lp-mm-fees.csv");
    expect(await readFile(await item.path(), "utf8")).toBe(csv("fees"));
    await item.delete();
    await expect(page.getByText(/发起下载/)).toBeVisible();
    reader = true;
    profile.role = "ops-reader";
    await page.reload();
    await button("余额与待结算").click();
    await expect(button("查看账户流水")).toBeVisible();
    await expect(button("导出 CSV")).toHaveCount(0);
    expect(writes).toEqual(["/reversals", "/balances/export", "/balances/export"]);
    expect(errors).toEqual([]);
  });
}
