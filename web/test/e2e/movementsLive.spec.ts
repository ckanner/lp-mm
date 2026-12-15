import { expect, test } from "@playwright/test";
import data from "../fixtures/movements.json" with { type: "json" };
import bank from "../fixtures/payment-registry.json" with { type: "json" };
import {
  all,
  btc,
  client,
  empty,
  endpoint,
  feeDirectory,
  hash,
  saved,
  shown,
  track,
  venueConversion,
  venueFee,
  venuePlan,
} from "../paymentExamples";
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

test.use({ trace: "off", screenshot: "off", video: "off" });
for (const width of widths) {
  test(`BG09+10 · ${width} · 先核对再登记、银行一次可见、未知查原号、换汇与链上收款`, async ({
    page,
  }) => {
    test.setTimeout(90000);
    page.setDefaultTimeout(8000);
    const requests: string[] = [];
    let payment = "",
      recipient = "",
      done = false,
      attempts = 0;
    const { profile, button, errors, checkpoint } = await openConsole(
      page,
      width,
      all,
      (req, url) => {
        const path = url.pathname.slice(7);
        if (req.method() === "GET") {
          if (path === "/movements") return { json: done ? track(payment) : empty };
          if (path === `/operations/${payment}`) {
            requests.push("inspect");
            done = true;
            return { json: saved(payment, "DELIVERY", "finance") };
          }
          return { json: endpoint(path) };
        }
        const body = req.postDataJSON();
        requests.push(path);
        if (path === "/bank-reveals") {
          recipient = body.operationId;
          expect(recipient).not.toBe(body.movementId);
          if (body.id === "payee") {
            payment = body.movementId;
            expect(body).toEqual({ ...bank.reveal, operationId: recipient, movementId: payment });
          }
          return { json: shown(recipient, body.id, "finance") };
        }
        if (path === "/movements/preview" && body.kind === "EXCHANGE") {
          expect(body).toEqual({
            ...data.exchange,
            operationId: body.operationId,
            legs: data.exchange.legs.map((leg, i) => (i ? leg : { ...leg, revealId: recipient })),
          });
          return { json: { ...data.exchangePreview, operationId: body.operationId } };
        }
        if (path === "/movements/preview" && body.kind === "RECEIPT") {
          expect(body.legs[0].reference).toBe(hash);
          return {
            json: {
              ...data.receiptPreview,
              operationId: body.operationId,
              netBefore: "1",
              netAfter: "0",
              warnings: [],
              legs: [
                {
                  ...data.receiptPreview.legs[0],
                  currency: "BTC",
                  externalId: "v",
                  channel: "BITCOIN",
                  network: "BITCOIN",
                  ledgerKey: body.legs[0].ledgerKey,
                },
              ],
              entries: data.receiptPreview.entries.map((x, i) =>
                i
                  ? { ...x, currency: "BTC" }
                  : { ...x, category: "VENUE", currency: "BTC", ledgerKey: body.legs[0].ledgerKey },
              ),
            },
          };
        }
        const expected = {
          ...bank.delivery,
          operationId: payment,
          legs: [{ ...bank.delivery.legs[0], revealId: recipient }],
        };
        if (path === "/movements/preview") {
          expect(body).toEqual(expected);
          return attempts++ === 0
            ? { json: {}, status: 422 }
            : { json: { ...bank.preview, operationId: payment } };
        }
        if (path === "/movements") {
          expect(body).toEqual({ ...expected, snapshot: bank.preview.snapshot });
          return { status: 503, json: { code: "RESULT_UNKNOWN", requestId: "unknown" } };
        }
        return undefined;
      },
    );
    const field = (name: string) => page.getByLabel(name, { exact: true });
    const entry = (name: string, value: string) => field(name).fill(value);
    const select = (name: string, value: string) =>
      page.getByRole("combobox", { name, exact: true }).selectOption(value);
    const key = (name: string) => button(name).press("Enter");
    Object.assign(profile, { accounts: [client] });
    await page.reload();
    await key("资金业务登记");
    await key("新增登记");
    await select("登记类型", "DELIVERY");
    await expect(page.getByText(/启用字典读取/)).toContainText(
      "2026-12-13 03:29:07.435 Asia/Hong_Kong",
    );
    await expect(page.getByText(/收付选项读取/)).toContainText(
      "2026-12-13 03:29:07.438 Asia/Hong_Kong",
    );
    await key("生成");
    await select("客户机构", "client");
    await select("付款账户", "b");
    await select("付款币种", "USD");
    await checkpoint("BG09-options");
    await entry("付款金额", "8");
    await expect(page.getByRole("alert")).toContainText("负数");
    await entry("付款金额", "-8");
    await select("收款方", "payee");
    await entry("付款流水号", "statement-delivery-demo");
    await entry("付款凭据编号", "proof-delivery-demo");
    await entry("查看依据编号", bank.reveal.proof);
    await entry("操作原因", "复核 2026_1213");
    await expect(button("核对收款账号")).toBeDisabled();
    await expect(page.getByRole("alert")).toContainText("请修改操作原因");
    await expect(field("付款金额")).toHaveValue("-8");
    await page.getByRole("textbox", { name: "操作原因", exact: true }).fill(bank.delivery.reason);
    await expect(page.getByText(/请修改操作原因/)).toHaveCount(0);
    await checkpoint("BG09-bank");
    await key("核对收款账号");
    await expect(page.getByRole("region", { name: "本次授权查看" })).toBeVisible();
    await key("核对一致并隐藏");
    await expect(page.getByRole("region", { name: "本次授权查看" })).toHaveCount(0);
    await key("预览登记");
    await expect(page.getByRole("alert")).toContainText("未能核对预览");
    await key("预览登记");
    await expect(button("确认登记")).toBeDisabled();
    const reviewed = page.getByRole("region", { name: "登记复核" });
    await expect(reviewed).toContainText("我方已付 -8 USD");
    await expect(reviewed).toContainText(`我方账户 b · 账本 ${bank.delivery.legs[0]?.ledgerKey}`);
    await expect(reviewed).toContainText("收款方 payee");
    await expect(reviewed).not.toContainText(shown(recipient).disclosure.number);
    await checkpoint("BG09-preview");
    await field("已核对全部警告").press("Space");
    await key("确认登记");
    await expect(button("查询原操作")).toBeVisible();
    expect(await page.evaluate(() => Object.values(sessionStorage))).toEqual([
      JSON.stringify([payment, "movements"]),
    ]);
    await page.reload();
    await key("查询原操作");
    await expect(page.getByText(/凭证.*J-CASH-1/)).toBeVisible();
    expect(requests).toEqual([
      "/bank-reveals",
      "/movements/preview",
      "/movements/preview",
      "/movements",
      "inspect",
    ]);
    const history = page.locator(".pay-history");
    await expect(history).toContainText(payment);
    await entry("客户编号", "another");
    await expect(history).toHaveCount(0);
    await expect(page.getByText("筛选已更改，请查询登记。")).toBeVisible();
    await entry("客户编号", "client");
    await key("查询登记");
    await expect(history).toContainText(payment);
    await key("新增登记");
    await select("登记类型", "EXCHANGE");
    await key("生成");
    for (const leg of data.exchange.legs) {
      const name = leg.legId === "out" ? "付款" : "收款";
      await select(`${name}账户`, leg.externalId);
      await select(`${name}币种`, leg.currency);
      await entry(`${name}金额`, leg.amount);
      await entry(`${name}流水号`, leg.reference);
      await entry(`${name}凭据编号`, leg.proof);
      if (leg.legId === "out") await select("收款方", leg.recipientId);
      else await entry("来源编号", leg.source);
    }
    await select("扣费账户", "b");
    await select("手续费币种", "USD");
    await entry("手续费金额", "1");
    await entry("查看依据编号", bank.reveal.proof);
    await entry("操作原因", data.exchange.reason);
    await checkpoint("BG10-exchange");
    await key("核对收款账号");
    await key("核对一致并隐藏");
    await key("预览登记");
    await expect(page.getByText(/实际汇率/)).toContainText("0.9");
    await checkpoint("BG10-rate");
    await key("取消登记");
    await key("新增登记");
    await select("客户机构", "client");
    await select("收款账户", "v");
    await select("收款币种", "BTC");
    await select("收款网络", "BITCOIN");
    await entry("收款金额", "1");
    await entry("收款流水号", hash);
    await entry("来源编号", "customer-alias");
    await entry("收款凭据编号", "via-btc");
    await entry("操作原因", "核对到账");
    await key("预览登记");
    await expect(button("确认登记")).toBeEnabled();
    await key("返回核对");
    await select("登记类型", "DELIVERY");
    await select("客户机构", "client");
    await select("付款账户", "v");
    await select("付款币种", "BTC");
    await expect(field("收款方")).toHaveCount(0);
    await select("付款网络", "BITCOIN");
    await select("收款方", "customer-btc");
    await expect(page.getByText(/已选收款方/)).toContainText(btc);
    await key("取消登记");
    expect(await page.evaluate(() => [sessionStorage.length, localStorage.length])).toEqual([0, 0]);
    profile.role = "ops-reader";
    profile.authorizationVersion = "4";
    await page.reload();
    await key("资金业务登记");
    await expect(page.getByText(/凭证.*J-CASH-1/)).toBeVisible();
    await expect(button("新增登记")).toHaveCount(0);
    expect(requests.filter((x) => x === "/movements")).toHaveLength(1);
    expect(errors).toEqual([]);
  });
}

for (const width of widths) {
  test(`TRF-02 · ${width} · 只关闭 BTC 通道，换汇本金仍走 USDT，手续费可记 BTC`, async ({
    page,
  }) => {
    const requests: string[] = [];
    let revealId = "";
    const { button, checkpoint, errors } = await openConsole(page, width, all, (req, url) => {
      const path = url.pathname.slice(7);
      if (req.method() === "GET") return { json: feeDirectory(path) };
      const command = req.postDataJSON();
      requests.push(path);
      if (path === "/bank-reveals") {
        revealId = command.operationId;
        return { json: shown(revealId, "own", "finance") };
      }
      if (path === "/movements/preview") {
        expect(command.fee.ledgerKey).not.toEqual(command.legs[1].ledgerKey);
        expect(command).toEqual({
          ...venueConversion,
          operationId: command.operationId,
          legs: venueConversion.legs.map((leg) =>
            leg.legId === "out" ? { ...leg, revealId } : leg,
          ),
        });
        return { json: { ...venuePlan, operationId: command.operationId } };
      }
      return undefined;
    });
    const field = (name: string) => page.getByLabel(name, { exact: true });
    const select = (name: string) => page.getByRole("combobox", { name, exact: true });
    const key = (name: string) => button(name).press("Enter");
    await key("资金业务登记");
    await key("新增登记");
    await select("登记类型").selectOption("EXCHANGE");
    await key("生成");
    for (const leg of venueConversion.legs) {
      const name = leg.legId === "out" ? "付款" : "收款";
      await select(`${name}账户`).selectOption(leg.externalId);
      if (leg.legId === "in")
        await expect(select("收款币种").locator('option[value="BTC"]')).toHaveCount(0);
      await select(`${name}币种`).selectOption(leg.currency);
      if (leg.network) await select(`${name}网络`).selectOption(leg.network);
      await field(`${name}金额`).fill(leg.amount);
      await field(`${name}流水号`).fill(leg.reference);
      await field(`${name}凭据编号`).fill(leg.proof);
      if (leg.legId === "out") await select("收款方").selectOption(leg.recipientId);
      else await field("来源编号").fill(leg.source);
    }
    await select("扣费账户").selectOption("b");
    await expect(select("手续费币种").locator('option[value="BTC"]')).toHaveCount(0);
    await select("手续费币种").selectOption("USD");
    await field("手续费金额").fill("1");
    await select("扣费账户").selectOption(venueFee.externalId);
    await expect(select("手续费币种")).toHaveValue("");
    await expect(field("手续费金额")).toHaveValue("");
    await select("手续费币种").selectOption(venueFee.currency);
    await field("手续费金额").fill(venueFee.amount);
    await field("操作原因").fill(venueConversion.reason);
    await field("查看依据编号").fill(bank.reveal.proof);
    await expect(page.getByText(/手续费不要求/)).toBeVisible();
    await key("核对收款账号");
    await key("核对一致并隐藏");
    await key("预览登记");
    await expect(page.getByText(/实际汇率/)).toContainText("1 USD = 0.999 USDT（不含手续费）");
    await expect(page.getByText(/实际汇率/)).toContainText("市场参考与偏差阈值未知");
    await expect(page.locator(".pay-record b").filter({ hasText: /^[借贷]/ })).toHaveText([
      "贷 -20 USD",
      "借 20 USD",
      "借 19.98 USDT",
      "贷 -19.98 USDT",
      "贷 -0.00001 BTC",
      "借 0.00001 BTC",
    ]);
    await expect(button("确认登记")).toBeDisabled();
    const reviewed = page.getByRole("region", { name: "登记复核" });
    await expect(reviewed).toContainText("我方已付 -20 USD");
    await expect(reviewed).toContainText("我方已收 19.98 USDT");
    await expect(reviewed).toContainText(
      `手续费扣款 0.00001 BTC · 我方账户 ${venueFee.externalId} · 账本 ${venueFee.ledgerKey}`,
    );
    await checkpoint("TRF-02-deducted");
    await key("取消登记");
    expect(requests).toEqual(["/bank-reveals", "/movements/preview"]);
    expect(errors).toEqual([]);
  });
}
