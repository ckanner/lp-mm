import { expect, test } from "@playwright/test";
import operations from "../fixtures/operations.json" with { type: "json" };
import sample from "../fixtures/policyboard.json" with { type: "json" };
import {
  applied,
  evidence,
  grants,
  noRows,
  reason,
  resume,
  spread,
  stopped,
} from "../policyExamples";
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

for (const width of widths) {
  test(`BG05 · ${width} · 负责人授权、独立停发、同号待查与双版本恢复`, async ({ page }) => {
    test.setTimeout(60000);
    const pairs = sample["active-pairs"];
    const unavailable = {
      ...pairs,
      items: pairs.items.map((row) => ({
        ...row,
        blocked: true,
        legs: row.legs.map((leg) => ({ ...leg, venues: [], blocked: true })),
      })),
    };
    const writes: string[] = [],
      queries: string[] = [];
    let policyId = "",
      haltId = "",
      confirmed = false,
      hold = true,
      delayed = true;
    const { profile, button, errors, checkpoint } = await openConsole(
      page,
      width,
      grants,
      (request, url) => {
        const path = url.pathname.slice(7);
        if (request.method() === "GET") {
          if (path === "/catalogue") return { json: { ...operations.catalogue, items: [] } };
          if (path === "/active-pairs" || path === "/venue-status")
            return {
              json: path === "/active-pairs" ? unavailable : sample["venue-status"],
            };
          if (path === "/rules") {
            const id = url.searchParams.get("id");
            const rows = sample.rules.items.map((row) => {
              if (row.kind === "HALT" && confirmed) return resume;
              if (row.kind === "RESUME_RISK") {
                if (hold) return stopped;
                // The first read after the write is deliberately one revision behind.
                if (delayed) {
                  delayed = false;
                  return stopped;
                }
                return { ...row, version: "18", positionVersion: "9" };
              }
              if (row.kind === "GLOBAL_BPS" && confirmed)
                return { ...row, value: "20", version: "2" };
              return row;
            });
            return {
              json: { ...noRows, items: rows.filter((row) => !id || row.resourceId === id) },
            };
          }
          if (path === `/operations/${haltId}` || path === `/operations/${policyId}`) {
            queries.push(path);
            if (path === `/operations/${haltId}`) {
              confirmed = true;
              return { json: applied("halt", haltId, "finance") };
            }
            return { json: applied("rule", policyId, "finance") };
          }
          return undefined;
        }
        if (request.method() !== "POST") return undefined;
        writes.push(path);
        const body = request.postDataJSON(),
          operationId = body.operationId;
        expect(operationId).toMatch(/^[a-f0-9-]{36}$/);
        const shared = { operationId, reason };
        if (path === "/rules") {
          expect(body).toEqual({
            ...shared,
            expectedVersion: spread.version,
            resourceId: spread.resourceId,
            oldValue: "10",
            value: "20",
          });
          policyId = operationId;
        } else if (path === "/halt") {
          expect(body).toEqual(shared);
          haltId = operationId;
        } else if (path === "/restore-risk") {
          expect(body).toEqual({
            ...shared,
            expectedVersion: stopped.version,
            positionVersion: stopped.positionVersion,
            instrument: "BTC/USDT",
          });
          hold = false;
          return { json: applied("restore", operationId, "finance") };
        } else if (path === "/resume") {
          expect(body).toEqual({ ...shared, expectedVersion: resume.version, proof: evidence });
          return { status: 409, json: { code: "VERSION_CONFLICT", operationId, requestId: "r-2" } };
        } else return undefined;
        return { status: 503, json: { code: "RESULT_UNKNOWN", operationId, requestId: "r-1" } };
      },
    );
    const press = (name: string | RegExp) => button(name).press("Enter");
    const note = () => page.getByRole("textbox", { name: "操作原因", exact: true }).fill(reason);
    await press("开关和参数");
    await press(/基准点差/);
    await expect(page.getByText(/当前参数只可查阅/)).toBeVisible();
    await expect(button("紧急停发")).toHaveCount(0);
    profile.tradingLead = true;
    await page.reload();
    await press("在用币对");
    await expect(page.getByText("仍有余量")).toBeVisible();
    await expect(page.getByText("未到期报价")).toBeVisible();
    await expect(page.getByText(/报价虽有余量，当前配置受阻/)).toHaveAttribute("data-warn", "true");
    await expect(page.getByText("该腿无可用场所，币对敞口无法对冲")).toBeVisible();
    await expect(page.getByText(/至少一侧有可用深度/)).toBeVisible();
    await checkpoint("BG05-no-venue");
    await press("场所状态");
    await expect(page.getByText("最近场所行情")).toBeVisible();
    await expect(page.getByText("本账户最近交易接口成功时间")).toBeVisible();
    await expect(page.getByText("暂无记录")).toBeVisible();
    await expect(page.getByText(/账户有效期内留存/)).toBeVisible();
    await press("开关和参数");
    await press(/基准点差/);
    await expect(page.getByRole("option", { name: "10000 bps" })).toBeDisabled();
    await page.getByRole("combobox", { name: "新值" }).selectOption("20");
    await note();
    await press("复核参数变更");
    await expect(button("返回修改")).toBeFocused();
    await press("确认参数变更");
    await expect(button("查询原操作")).toBeVisible();
    await press("紧急停发");
    await note();
    await press("复核紧急停发");
    await checkpoint("BG05-emergency");
    await press("确认紧急停发");
    await expect(button("查原停发指令")).toBeVisible();
    expect(haltId).not.toEqual(policyId);
    await page.reload();
    await expect(button("查询原操作")).toBeVisible();
    await press("查原停发指令");
    await expect(page.getByText(/逐个核实发送端/)).toBeVisible();
    await press("查询原操作");
    await expect(page.getByText("20 bps")).toBeVisible();
    await press(/清除限定编号/);
    await press(/紧急停发.*资金敏感/);
    await page.getByLabel("核对凭据编号").fill(evidence);
    await note();
    await press("复核恢复发送");
    await press("确认恢复发送");
    await expect(page.getByText(/版本已变化/)).toBeVisible();
    await press(/清除限定编号/);
    await press(/止损状态/);
    await note();
    await press("复核恢复持仓带");
    await checkpoint("BG05-controls");
    await press("确认恢复持仓带");
    await expect(page.getByText(/未取得可核实的记录/)).toBeVisible();
    await expect(button(/止损状态/)).toHaveCount(0);
    await press("重新查询");
    await expect(page.getByText("未止损")).toBeVisible();
    expect(writes).toEqual(["/rules", "/halt", "/resume", "/restore-risk"]);
    expect(queries).toEqual([`/operations/${haltId}`, `/operations/${policyId}`]);
    expect(errors).toEqual([]);
  });
}
