import { expect, test } from "@playwright/test";
import sample from "../fixtures/operations.json" with { type: "json" };
import history from "../fixtures/reconciliation-pages.json" with { type: "json" };
import { business, closedReview } from "../opsBusiness";
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

for (const width of widths) {
  test(`BNF-16 · ${width} · 外单和跟进超时查原号，跨页重读原批，穿透只读摘要`, async ({ page }) => {
    test.setTimeout(70000);
    const review = "/external-orders/H-7016/review",
      batch = "/reconciliations/B-801";
    const postNote = `${batch}/findings/D-801-1/notes`;
    const writes: string[] = [],
      reads: string[] = [];
    const reason = "已核对原始凭证",
      actor = "finance",
      entity = "issuer";
    const { batches } = sample,
      item = batches.items[0];
    const finding = history.follow.finding,
      latest = finding.notes[0];
    if (!item || !latest) throw new Error("缺差异跟进样例");
    let reviewId = "",
      noteId = "",
      checked = false,
      stale = true;
    const issue = { status: 503, json: { code: "RESULT_UNKNOWN", requestId: "R-1" } };
    const update = () => ({
      ...finding,
      notes: [{ ...latest, actor, reason, operationId: noteId }],
    });
    const { button, errors, checkpoint, profile } = await openConsole(
      page,
      width,
      business,
      (req, url) => {
        const path = url.pathname.slice(7),
          cursor = url.searchParams.get("cursor");
        if (req.method() === "GET") {
          reads.push(path + url.search);
          if (path === "/risk")
            return {
              json: { ...history.risk, differenceSummary: { batch: "B-811", findingCount: "1" } },
            };
          if (path === "/reconciliations/B-811")
            return {
              json: {
                ...history.pairBatch,
                entity,
                id: "B-811",
                findings: history.pairBatch.findings.map((x) => ({
                  ...x,
                  batch: "B-811",
                  id: "D-811-1",
                })),
              },
            };
          if (path === review) return { json: checked ? closedReview : sample.reviewCase };
          if (reviewId && path === `/operations/${reviewId}`) {
            checked = true;
            return {
              json: {
                ...sample.reviewed,
                status: "VERIFY",
                operationId: reviewId,
                audit: { ...sample.reviewed.audit, actor, operationId: reviewId },
              },
            };
          }
          if (path === "/reconciliations")
            return {
              json: {
                ...batches,
                items: [
                  { ...item, entity, ...(!cursor ? { id: "B-802", findingCount: "0" } : {}) },
                ],
                nextCursor: cursor ? "" : "older",
              },
            };
          if (path === "/reconciliations/B-802")
            return {
              json: { ...sample.batch, id: "B-802", entity, findingCount: "0", findings: [] },
            };
          if (path === batch) {
            expect(url.searchParams.get("limit")).toBe("30");
            if (!noteId) return { json: { ...sample.batch, entity } };
            const single = url.searchParams.get("findingId");
            if (!single) return { json: { ...history.first, entity } };
            expect(single).toBe(finding.id);
            if (cursor && stale) {
              stale = false;
              return { status: 409, json: { code: "VERSION_CONFLICT", requestId: "R-2" } };
            }
            if (cursor) return { json: { ...history.second, entity } };
            return { json: { ...history.focused, entity, findings: [update()] } };
          }
          if (noteId && path === `/operations/${noteId}`)
            return {
              json: {
                ...history.follow,
                operationId: noteId,
                finding: update(),
                audit: { ...history.follow.audit, actor, operationId: noteId, reason },
              },
            };
          if (path === "/traces/H-7016")
            return { json: { ...history.summary, batch: { ...history.summary.batch, entity } } };
        }
        if (req.method() === "POST") {
          const body = req.postDataJSON();
          writes.push(path);
          if (path === review) {
            reviewId = body.operationId;
            expect(body).toEqual({
              operationId: reviewId,
              proof: "V-418",
              expectedVersion: "3",
              reason,
            });
            return issue;
          }
          if (path === postNote) {
            noteId = body.operationId;
            expect(body).toEqual({
              operationId: noteId,
              findingId: finding.id,
              expectedVersion: "2",
              proof: latest.proof,
              reason,
            });
            return issue;
          }
        }
        return undefined;
      },
    );
    const key = (name: string | RegExp) => button(name).press("Enter");
    const type = (label: string | RegExp, value: string) =>
      page.getByLabel(label, { exact: typeof label === "string" }).fill(value);
    async function confirm(action: string) {
      await type("操作原因", reason);
      await key(`复核${action}`);
      await key(`确认${action}`);
      await expect(button("查询原操作")).toBeVisible();
      await page.reload();
      await key("查询原操作");
    }
    await key("外单核查");
    await type("外单号", "H-7016");
    await key("查询外单号");
    await type("场所凭据编号", "V-418");
    await confirm("凭据核查");
    await expect(page.getByText(/撤余已确认/)).toBeVisible();
    await expect(page.getByLabel("外单号", { exact: true })).toHaveValue("H-7016");
    expect(reads.slice(-2)).toEqual([`/operations/${reviewId}`, review]);
    await checkpoint("history-review");
    await key("对账差异");
    await expect(page.getByText(/本批次没有已记录的差异/)).toBeVisible();
    await key("批次列表下一页");
    await page.getByText(/D-801-1.*待新批次复验/).click();
    await type("补充凭据编号", latest.proof);
    await confirm("跟进");
    await expect(page.getByText(`证据 ${latest.proof}`, { exact: false })).toBeVisible();
    const target = `${batch}?findingId=D-801-1&limit=30`;
    expect(reads.slice(-2)).toEqual([`/operations/${noteId}`, target]);
    await expect(page.getByRole("heading", { name: /B-802/ })).toHaveCount(0);
    await checkpoint("history-focus");
    await key("下一页");
    await expect(page.getByRole("alert")).toContainText("批次记录已变化");
    await key("重读首页");
    await expect(page.getByText(/原后续报告已归档/)).toHaveCount(0);
    await key("下一页");
    await expect(page.getByText(/证据 EX-9/)).toBeVisible();
    expect(reads.slice(-3)).toEqual([
      `${target}&cursor=notes-1`,
      target,
      `${target}&cursor=notes-1`,
    ]);
    await checkpoint("history-notes");
    await key("查看全批");
    await expect(page.getByText(/原始证据游标/)).toBeVisible();
    await key("返回批次列表");
    await expect(page.getByText(/本批次没有已记录的差异/)).toBeVisible();
    profile.role = "ops-reader";
    profile.authorizationVersion = "4";
    await page.reload();
    await key("订单穿透");
    await type(/订单、交易腿/, "H-7016");
    await key("查询链路");
    await expect(page.getByText(/仅含批次摘要/)).toBeVisible();
    await key("查看对账批次 B-801");
    await page.getByText(/D-801-1.*待新批次复验/).click();
    await expect(page.getByText(/原后续报告已归档/)).toBeVisible();
    await expect(button("复核跟进")).toHaveCount(0);
    expect(reads.slice(-2)).toEqual(["/traces/H-7016", `${batch}?limit=30`]);
    expect(writes).toEqual([review, postNote]);
    expect(errors).toEqual([]);
    expect(await page.evaluate(() => sessionStorage.length)).toBe(0);
    await checkpoint("history-readonly");
    await key("风险监控");
    await expect(page.getByText(/全批 1 项差异/)).toBeVisible();
    await checkpoint("history-summary");
    await key("查看对账批次 B-811");
    await page.getByText(/D-811-1.*待新批次复验/).click();
    await expect(page.getByText("BTC/USDT", { exact: true })).toBeVisible();
    await expect(page.getByText("0.01", { exact: true })).toBeVisible();
    await expect(page.getByText("0.01 BTC/USDT", { exact: true })).toHaveCount(0);
    await expect(button("复核跟进")).toHaveCount(0);
    expect(reads.slice(-2)).toEqual(["/risk", "/reconciliations/B-811?limit=30"]);
    expect(writes).toEqual([review, postNote]);
    expect(errors).toEqual([]);
    await checkpoint("history-pair");
  });
}
