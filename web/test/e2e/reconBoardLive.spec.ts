import { expect, test } from "@playwright/test";
import data from "../fixtures/reconboard.json" with { type: "json" };
import {
  bankReceipt,
  batches,
  brief,
  explained,
  grants,
  proof,
  reason,
  selected,
} from "../reconExamples";
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

for (const width of widths) {
  test(`BG12+13 · ${width} · 截点、银行观测、原号复查及核实失效`, async ({ page }) => {
    test.setTimeout(65000);
    let stage: "unmapped" | "missing" | "difference" | "verified" | "reopened" | "matchedZero" =
      "missing";
    const queries: string[] = [],
      writes: string[] = [];
    let bankId = "";
    const { profile, button, checkpoint, errors } = await openConsole(
      page,
      width,
      grants,
      (request, url) => {
        const route = url.pathname.slice(7);
        if (request.method() === "GET") {
          queries.push(route);
          if (route === "/reconciliations") return { json: batches };
          if (route === "/reconciliations/B-1")
            return { json: { ...brief, cursors: [], findings: [] } };
          if (route === "/reconciliations/B-1/board") {
            expect(url.searchParams.get("limit")).toBe("50");
            return { json: selected(data[stage], url.searchParams) };
          }
          if (route === `/operations/${bankId}` && bankId) {
            stage = "difference";
            return { json: bankReceipt(bankId, "finance") };
          }
          return undefined;
        }
        if (request.method() !== "POST") return undefined;
        writes.push(route);
        const body = request.postDataJSON(),
          { operationId } = body;
        expect(operationId).toMatch(/^[0-9a-f-]{36}$/);
        const shared = { operationId, batch: "B-1", proof, reason };
        if (route === "/reconciliations/B-1/banks") {
          const initial = !bankId;
          expect(body).toEqual({
            ...shared,
            day: data.missing.day,
            asOf: data.missing.asOf,
            account: "cash",
            asset: "USD",
            expectedVersion: initial ? "0" : "1",
            amount: initial ? "2" : "0",
          });
          if (initial) {
            bankId = operationId;
            return { status: 503, json: { code: "RESULT_UNKNOWN", requestId: "new", operationId } };
          }
          stage = "matchedZero";
          const accepted = bankReceipt(operationId, "finance", "0");
          return {
            json: { ...accepted, audit: { ...accepted.audit, oldValue: "2", version: "2" } },
          };
        }
        if (route === "/reconciliations/B-1/verifications") {
          expect(body).toEqual({
            ...shared,
            findingId: "K-1-1",
            journalId: "J-CASH-1",
            expectedVersion: "1",
          });
          stage = "verified";
          return { json: explained(operationId, "finance") };
        }
        return undefined;
      },
    );
    await button("分层对账").press("Enter");
    await expect(page.getByText(/批次列表快照/)).toContainText(
      "2026-12-13 08:00:00.000 Asia/Hong_Kong",
    );
    await checkpoint("BG12-batches");
    await button(/B-1/).press("Enter");
    await page.getByText("核对口径", { exact: true }).nth(2).press("Enter");
    await expect(page.getByText(/实测－账面＝差额/)).toBeVisible();
    await checkpoint("BG12-layers");
    await button("按币种看").click();
    await page.getByLabel("限定币种或币对").fill("USD");
    await button("应用筛选").press("Enter");
    await expect(page.getByRole("heading", { name: /按币种看.*5 项/ })).toBeVisible();
    await button("异常清单").press("Space");
    await button(/RECON-09.*黄/).press("Space");
    await expect(button("补充核实记录")).toHaveCount(0);
    await button("录入实际余额").click();
    const amount = page.getByLabel("实际余额 · USD");
    const enterProof = async () => {
      await page.getByLabel("核实凭据编号").fill(proof);
      await page.getByLabel("操作原因").fill(reason);
    };
    await amount.fill("-0.00");
    await expect(button("复核银行观测")).toBeDisabled();
    await amount.fill("2.00");
    await enterProof();
    await button("复核银行观测").press("Enter");
    await expect(
      page.getByText("2026-12-13 03:14:13.244038 Asia/Hong_Kong", { exact: true }),
    ).toBeVisible();
    expect(writes).toEqual([]);
    await checkpoint("BG13-bank");
    await button("确认银行观测").press("Enter");
    await expect(button("查询原操作")).toBeVisible();
    expect(await page.evaluate(() => JSON.stringify(sessionStorage))).not.toMatch(
      /bank-evidence|银行对照余额|金额|USD|ext-bank|cash/,
    );
    await page.reload();
    await button("查询原操作").press("Enter");
    await button(/RECON-09.*红/).press("Space");
    expect(queries.filter((path) => path.startsWith("/operations/"))).toEqual([
      `/operations/${bankId}`,
    ]);
    await button("补充核实记录").click();
    await page.getByLabel("关联凭证（选填）").fill("J-CASH-1");
    await enterProof();
    await button("复核差异核实").click();
    await button("确认差异核实").click();
    await button(/RECON-09.*已核实/).click();
    await expect(button(/三层.*未解释 0/)).toBeVisible();
    await expect(button("补充核实记录")).toHaveCount(0);
    await expect(page.getByText(/银行观测.*operator/)).toContainText(
      "2026-12-13 03:14:13.316420 Asia/Hong_Kong",
    );
    await expect(page.getByText(/已核实.*operator/)).toContainText(
      "2026-12-13 03:14:13.344830 Asia/Hong_Kong",
    );
    await checkpoint("BG12-verified");
    stage = "reopened";
    await button("刷新批次").click();
    await expect(button(/三层.*未解释 1/)).toBeVisible();
    await button(/RECON-09.*红/).click();
    await expect(button("补充核实记录")).toBeVisible();
    await button("更正实际余额").press("Enter");
    await amount.fill("0");
    await enterProof();
    await button("复核银行观测").click();
    await button("确认银行观测").click();
    await expect(page.getByText(/全批.*相符/)).toBeVisible();
    await button("异常清单").click();
    await expect(page.getByText(/当前条件无明细/)).toBeVisible();
    stage = "unmapped";
    await button("刷新批次").click();
    await button(/RECON-09.*映射/).click();
    await expect(page.getByRole("region", { name: "明细组成" })).toContainText("ext-unbound");
    await expect(button("录入实际余额")).toHaveCount(0);
    await expect(button("补充核实记录")).toHaveCount(0);
    await checkpoint("BG13-unmapped");
    stage = "matchedZero";
    profile.role = "ops-reader";
    await page.reload();
    await button("分层对账").click();
    await button(/B-1/).click();
    await button(/RECON-09.*相符/).click();
    await expect(button("更正实际余额")).toHaveCount(0);
    expect(writes).toEqual([
      "/reconciliations/B-1/banks",
      "/reconciliations/B-1/verifications",
      "/reconciliations/B-1/banks",
    ]);
    expect(errors).toEqual([]);
  });
}
