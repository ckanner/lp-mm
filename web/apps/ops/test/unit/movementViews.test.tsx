import * as w from "@lpmm/contracts/movements";
import * as registry from "@lpmm/contracts/registry";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import books from "../../../../test/fixtures/books.json";
import data from "../../../../test/fixtures/movements.json";
import bank from "../../../../test/fixtures/payment-registry.json";
import {
  all,
  btc,
  client,
  context,
  empty,
  endpoint,
  feeDirectory,
  grants,
  hash,
  recipients,
  saved,
  shown,
  track,
  venueConversion,
  venueFee,
  venuePlan,
} from "../../../../test/paymentExamples";
import { BankResult } from "../../src/live/BankResult";
import { loadAccounts } from "../../src/live/MovementsPanel";
import { checked } from "../../src/live/movements";
import Operations from "../../src/live/Operations";
import { operator, reply } from "../operator";

const button = (name: string | RegExp) => screen.getByRole("button", { name });
const click = (name: string | RegExp) => fireEvent.click(button(name));
const open = async (name: string | RegExp) =>
  fireEvent.click(await screen.findByRole("button", { name }));
const fill = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } });
const first = (name: string) => screen.findByLabelText(name);
const outside = checked(bank.delivery.legs[0]);
const incoming = checked(data.receipt.legs[0]);
const fxOut = checked(data.exchange.legs[0]),
  fxIn = checked(data.exchange.legs[1]);
const customer = () => fill("客户机构", client.id);
function fake(scope = grants, readonly = false, accounts = [client]) {
  const access = operator({
    organization: "issuer",
    principal: "console",
    grants: ["OPS_CONTEXT", ...scope],
    accounts,
    role: readonly ? "ops-reader" : "operator",
  });
  return access;
}
const calls = (access: ReturnType<typeof fake>) =>
  access.request.mock.calls.flatMap(([path, opts]) =>
    opts?.body ? [[path, JSON.parse(opts.body)] as const] : [],
  );
function scoped(access: ReturnType<typeof fake>, path: string) {
  if (path === "/recipients" && !access.profile.grants.includes("OPS_ALL_PARTIES"))
    return { ...recipients, items: recipients.items.filter((x) => x.ownerKind === "CUSTOMER") };
  return endpoint(path);
}
function seed(access: ReturnType<typeof fake>) {
  access.request.mockImplementation(async (path) =>
    reply(path === "/movements" ? empty : scoped(access, path)),
  );
}
async function mount(access: ReturnType<typeof fake>) {
  const view = render(<Operations access={access} />);
  await open("资金业务登记");
  await screen.findByText(/暂无符合条件的已登记业务/);
  await open("新增登记");
  await first("登记类型");
  return view;
}
function inbound() {
  customer();
  fill("收款账户", incoming.externalId);
  fill("收款币种", incoming.currency);
  fill("收款金额", incoming.amount);
  fill("收款流水号", incoming.reference);
  fill("收款凭据编号", incoming.proof);
  fill("来源编号", incoming.source);
  fill("操作原因", data.receipt.reason);
}
function debit() {
  fill("登记类型", "DELIVERY");
  click("生成");
  customer();
  fill("付款账户", outside.externalId);
  fill("付款币种", outside.currency);
  fill("付款金额", outside.amount);
  fill("付款流水号", outside.reference);
  fill("付款凭据编号", outside.proof);
  fill("收款方", outside.recipientId);
  fill("操作原因", bank.delivery.reason);
  fill("查看依据编号", bank.reveal.proof);
}
afterEach(() => {
  sessionStorage.clear();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

test("全域客户可在名单和完整机构编号间切换，变更时清除金额、凭据和上一名客户", async () => {
  const access = fake(all);
  seed(access);
  const view = await mount(access);
  inbound();
  expect(button("预览登记")).toBeEnabled();
  click("按完整机构编号输入");
  const field = screen.getByLabelText("客户机构");
  expect(field.tagName).toBe("INPUT");
  expect(field).toHaveValue("");
  expect(screen.getByLabelText("收款金额")).toHaveValue("");
  expect(screen.getByLabelText("收款凭据编号")).toHaveValue("");
  expect(screen.getByLabelText("操作原因")).toHaveValue("");
  expect(button("预览登记")).toBeDisabled();
  inbound();
  fill("客户机构", "another");
  expect(screen.getByLabelText("收款金额")).toHaveValue("");
  fill("收款账户", incoming.externalId);
  fill("收款币种", incoming.currency);
  fill("收款金额", incoming.amount);
  fill("收款流水号", incoming.reference);
  fill("收款凭据编号", incoming.proof);
  fill("来源编号", incoming.source);
  fill("操作原因", data.receipt.reason);
  expect(button("预览登记")).toBeEnabled();
  access.request.mockRejectedValueOnce(new Error("fail"));
  click("预览登记");
  await screen.findByText(/未发出登记请求/);
  expect(screen.getByLabelText("客户机构").tagName).toBe("INPUT");
  expect(screen.getByLabelText("客户机构")).toHaveValue("another");
  expect(calls(access)).toEqual([
    ["/movements/preview", expect.objectContaining({ party: "another" })],
  ]);
  click("从客户名单选择");
  expect(screen.getByLabelText("客户机构").tagName).toBe("SELECT");
  expect(screen.getByLabelText("客户机构")).toHaveValue("");
  expect(screen.getByLabelText("收款金额")).toHaveValue("");
  expect(calls(access)).toHaveLength(1);
  view.unmount();
  const limited = fake();
  seed(limited);
  await mount(limited);
  expect(screen.getByLabelText("客户机构").tagName).toBe("SELECT");
  expect(screen.queryByRole("button", { name: "按完整机构编号输入" })).toBeNull();
});

test("只读历史逐笔显示费用、方向和来源，可按时间及客户筛选，点击原凭证返回", async () => {
  const access = fake([...all, "JOURNAL_READ"], true);
  access.request.mockImplementation(async (path, opts) => {
    if (path === "/movements")
      return reply(
        opts?.query?.get("kind") === "DELIVERY"
          ? { ...bank.page, items: bank.page.items.map((x) => ({ ...x, status: "REVERSED" })) }
          : data.page,
      );
    if (path.startsWith("/journals")) return reply({ ...books.journal, id: "J-CASH-2" });
    return reply(scoped(access, path));
  });
  render(<Operations access={access} />);
  await open("资金业务登记");
  expect(await screen.findByText(/手续费.*1 USD/)).toBeVisible();
  expect(screen.queryByText("新增登记")).toBeNull();
  await open("查看凭证 J-CASH-2");
  click("返回资金业务登记");
  await screen.findByText(/手续费.*1 USD/);
  fill("客户编号", "client");
  expect(screen.queryByText(/手续费.*1 USD/)).toBeNull();
  expect(screen.queryByText("查看凭证 J-CASH-2")).toBeNull();
  expect(screen.getByText("筛选已更改，请查询登记。")).toBeVisible();
  fill("资金类型", "DELIVERY");
  fill("资金币种", "???");
  expect(button("查询登记")).toBeDisabled();
  expect(screen.queryByText(/手续费.*1 USD/)).toBeNull();
  fireEvent.submit(checked(button("查询登记").closest("form") ?? undefined));
  fill("资金币种", "USD");
  fill("登记起时（含）", "2026-12-01T20:00");
  fill("登记止时（不含）", "2026-12-25T20:00");
  click("查询登记");
  expect(await screen.findByText("已冲正")).toBeVisible();
  expect(screen.getByText(/收款方 payee/)).toBeVisible();
  expect(Object.fromEntries(checked(access.request.mock.calls.at(-1)?.[1]?.query))).toMatchObject({
    party: "client",
    currency: "USD",
    kind: "DELIVERY",
    from: "2026-12-01T12:00:00.000Z",
    until: "2026-12-25T12:00:00.000Z",
  });
  expect(calls(access)).toHaveLength(0);
});
test("账户和白名单逐页校验，未授权不加载，拒绝游标环及跨页重复", async () => {
  const access = fake(grants.filter((g) => g !== "BENEFICIARY_READ"));
  access.request
    .mockResolvedValueOnce(
      reply({ ...bank.externals, asOf: "2026-12-12T18:00:00.000Z", items: [], nextCursor: "next" }),
    )
    .mockResolvedValueOnce(reply(bank.externals));
  const signal = new AbortController().signal;
  expect(await loadAccounts(access, signal)).toMatchObject({
    recipients: [],
    reads: ["2026-12-12T18:00:00.000Z", bank.externals.asOf],
  });
  expect(access.request.mock.calls.map((x) => x[0])).toEqual(["/externals", "/externals"]);
  expect(access.request.mock.calls[1]?.[1]?.query?.get("cursor")).toBe("next");
  for (const page of [bank.externals, { ...bank.externals, nextCursor: "next" }]) {
    access.request
      .mockResolvedValueOnce(reply({ ...bank.externals, nextCursor: "next" }))
      .mockResolvedValueOnce(reply(page));
    await expect(loadAccounts(access, signal)).rejects.toThrow();
  }
  access.request.mockResolvedValueOnce(reply({}, 403));
  await expect(loadAccounts(access, signal)).rejects.toThrow();
  const repeated = reply({ ...bank.externals, items: [], nextCursor: "next" });
  access.request
    .mockResolvedValueOnce(repeated)
    .mockResolvedValueOnce(repeated)
    .mockResolvedValueOnce(reply(bank.externals));
  await expect(loadAccounts(access, signal)).rejects.toThrow();
});
test("新增收款先预览，修改回退清除警告确认，确认同号快照。未知只回查原登记", async () => {
  const access = fake();
  let id = "",
    attempts = 0;
  access.request.mockImplementation(async (path, opts) => {
    if (path === "/movements/preview") {
      const body = JSON.parse(checked(opts?.body));
      id = body.operationId;
      attempts++;
      return attempts === 1 ? reply({}, 422) : reply({ ...data.receiptPreview, operationId: id });
    }
    if (path === "/movements") {
      if (opts?.body) throw new Error("超时");
      return reply(empty);
    }
    if (path.startsWith("/operations/")) return reply(saved(id, "RECEIPT"));
    return reply(scoped(access, path));
  });
  await mount(access);
  expect(screen.getByText(/启用字典读取/)).toHaveTextContent(
    "2026-12-13 03:29:07.435 Asia/Hong_Kong",
  );
  const read = screen.getByText(/收付选项读取/);
  expect(read).toHaveTextContent(
    "2026-12-13 03:29:07.433 Asia/Hong_Kong 至 2026-12-13 03:29:07.438 Asia/Hong_Kong",
  );
  inbound();
  fill("备注（选填）", "1".repeat(8));
  expect(button("预览登记")).toBeDisabled();
  fill("备注（选填）", data.receipt.memo);
  fill("收款金额", "-1");
  expect(screen.getByRole("alert")).toHaveTextContent("正数");
  fill("收款金额", "1.00");
  expect(button("预览登记")).toBeEnabled();
  click("预览登记");
  await screen.findByText(/未能核对预览/);
  click("预览登记");
  await screen.findByText(/本笔超过当前/);
  const reviewed = screen.getByRole("region", { name: "登记复核" });
  expect(reviewed).toHaveTextContent("我方已收 1 USD");
  expect(reviewed).toHaveTextContent(
    `我方账户 ${data.receipt.legs[0]?.externalId} · 账本 ${data.receipt.legs[0]?.ledgerKey}`,
  );
  expect(button("确认登记")).toBeDisabled();
  fireEvent.click(screen.getByLabelText("已核对全部警告"));
  click("返回核对");
  click("预览登记");
  await screen.findByText(/本笔超过当前/);
  expect(button("确认登记")).toBeDisabled();
  fireEvent.click(screen.getByLabelText("已核对全部警告"));
  click("确认登记");
  await waitFor(() =>
    expect(Object.values(sessionStorage)).toEqual([JSON.stringify([id, "movements"])]),
  );
  expect(calls(access)).toEqual([
    ...Array.from({ length: 3 }, () => [
      "/movements/preview",
      { ...data.receipt, operationId: id },
    ]),
    ["/movements", { ...data.receipt, operationId: id, snapshot: data.receiptPreview.snapshot }],
  ]);
  await open(/查询原操作/);
  await screen.findByText(/已核实操作回执/);
  click("新增登记");
  await first("登记类型");
  expect(screen.queryByText(/已核实操作回执/)).toBeNull();
  expect(access.request.mock.calls.some(([path]) => path === `/operations/${id}`)).toBe(true);
  expect(sessionStorage.length).toBe(0);
});
test("银行付款在白名单匹配后才可核验，一次响应仅展示一次，确认只携授权号和原付款号", async () => {
  const access = fake();
  let id = "",
    reveal = "",
    recorded = false;
  access.request.mockImplementation(async (path, opts) => {
    if (path === "/bank-reveals") {
      const body = JSON.parse(checked(opts?.body));
      id = body.movementId;
      reveal = body.operationId;
      return reply(shown(reveal));
    }
    if (path === "/movements/preview") return reply({ ...bank.preview, operationId: id });
    if (path === "/movements") {
      if (opts?.body) {
        recorded = true;
        return reply(saved(id, "DELIVERY"));
      }
      return reply(recorded ? track(id) : empty);
    }
    return reply(scoped(access, path));
  });
  await mount(access);
  fill("登记类型", "DELIVERY");
  fill("付款账户", "b");
  fill("付款币种", "USD");
  expect(screen.queryByLabelText("收款方")).toBeNull();
  fill("登记类型", "RECEIPT");
  debit();
  expect(screen.queryByRole("option", { name: /own/ })).toBeNull();
  fill("查看依据编号", "9".repeat(8));
  expect(button("核对收款账号")).toBeDisabled();
  fill("查看依据编号", bank.reveal.proof);
  fill("操作原因", "复核 2026_1213");
  expect(button("核对收款账号")).toBeDisabled();
  expect(reveal).toBe("");
  expect(screen.getByText(/请修改操作原因/)).toBeVisible();
  expect(screen.getByLabelText("付款金额")).toHaveValue("-8");
  fill("操作原因", bank.delivery.reason);
  expect(screen.queryByText(/请修改操作原因/)).toBeNull();
  click("核对收款账号");
  await screen.findByText(/银行账号$/);
  expect(screen.getByText(/Customer.*Synthetic.*HK/)).toBeVisible();
  const original = shown(reveal).disclosure.number;
  expect(document.body.textContent?.includes(original)).toBe(true);
  expect(sessionStorage.length).toBe(0);
  click("核对一致并隐藏");
  expect(document.body.textContent?.includes(original)).toBe(false);
  expect(screen.queryByLabelText("付款金额")).toBeNull();
  expect(screen.getByText(/原号已隐藏/)).toBeVisible();
  click("预览登记");
  await screen.findByText(/余额将为负/);
  const reviewed = screen.getByRole("region", { name: "登记复核" });
  expect(reviewed).toHaveTextContent("我方已付 -8 USD");
  expect(reviewed).toHaveTextContent(`我方账户 b · 账本 ${outside.ledgerKey}`);
  expect(reviewed).not.toHaveTextContent(original);
  fireEvent.click(screen.getByLabelText("已核对全部警告"));
  click("确认登记");
  await screen.findByText(/凭证.*J-CASH-1/);
  expect(id).not.toBe(reveal);
  const payment = { ...bank.delivery, operationId: id, legs: [{ ...outside, revealId: reveal }] };
  expect(calls(access)).toEqual([
    ["/bank-reveals", { ...bank.reveal, operationId: reveal, movementId: id }],
    ["/movements/preview", payment],
    ["/movements", { ...payment, snapshot: bank.preview.snapshot }],
  ]);
  expect(JSON.stringify(calls(access)).includes(original)).toBe(false);
});
test("银行查阅响应前失焦销毁，不恢复意图；已核验的授权过期后不让登记", async () => {
  const access = fake();
  let answer: (v: ReturnType<typeof reply>) => void = () => {};
  const waiting = new Promise<ReturnType<typeof reply>>((resolve) => {
    answer = resolve;
  });
  let attempts = 0,
    id = "";
  access.request.mockImplementation(async (path, opts) => {
    if (path === "/bank-reveals") {
      id = JSON.parse(checked(opts?.body)).operationId;
      if (++attempts === 1) return waiting;
      return reply(shown(id));
    }
    return reply(path === "/movements" ? empty : scoped(access, path));
  });
  await mount(access);
  debit();
  click("核对收款账号");
  fireEvent.blur(window);
  fireEvent.focus(window);
  await act(async () => answer(reply(shown(id))));
  expect(await screen.findByText(/窗口已切离/)).toBeVisible();
  expect(screen.queryByText("核对一致并隐藏")).toBeNull();
  await open("新增登记");
  await first("登记类型");
  debit();
  click("核对收款账号");
  await screen.findByText(/银行账号$/);
  vi.useFakeTimers();
  click("核对一致并隐藏");
  act(() => vi.advanceTimersByTime(61000));
  expect(screen.getByRole("alert")).toHaveTextContent("授权已到期");
  click("返回登记列表");
  expect(screen.queryByText("预览登记")).toBeNull();
});
test("收款和付款切换清除前一机构、网络和依据，链上确认完整白名单地址", async () => {
  const access = fake();
  seed(access);
  await mount(access);
  inbound();
  fill("登记类型", "DELIVERY");
  click("生成");
  customer();
  fill("付款账户", "v");
  fill("付款币种", "BTC");
  expect(screen.queryByLabelText("收款方")).toBeNull();
  fill("付款网络", "BITCOIN");
  fill("收款方", "customer-btc");
  expect(screen.getByText(/已选收款方/)).toHaveTextContent(btc);
  fill("付款金额", "-0.01");
  fill("付款流水号", hash);
  fill("付款凭据编号", "proof-chain");
  fill("操作原因", "独立核实");
  expect(button("预览登记")).toBeEnabled();
  fill("付款网络", "");
  expect(screen.queryByLabelText("收款方")).toBeNull();
  expect(screen.getByLabelText("付款金额")).toHaveValue("");
  expect(button("预览登记")).toBeDisabled();
  click("取消登记");
  await open("新增登记");
  await first("登记类型");
  expect(screen.getByLabelText("收款账户")).toHaveValue("");
});
test("换汇双腿和手续费均需明确，提交前按参考价与净额校验，代理权限不展示自有划转", async () => {
  const access = fake(all, false, []);
  access.request.mockImplementation(async (path, opts) => {
    if (path === "/bank-reveals")
      return reply(shown(JSON.parse(checked(opts?.body)).operationId, "own"));
    if (path === "/movements/preview")
      return reply({
        ...data.exchangePreview,
        operationId: JSON.parse(checked(opts?.body)).operationId,
      });
    return reply(path === "/movements" ? empty : scoped(access, path));
  });
  await mount(access);
  expect(screen.getByLabelText("客户机构").tagName).toBe("INPUT");
  fill("登记类型", "EXCHANGE");
  click("生成");
  for (const [label, row] of [
    ["付款", fxOut],
    ["收款", fxIn],
  ] as const) {
    fill(`${label}账户`, row.externalId);
    fill(`${label}币种`, row.currency);
    fill(`${label}金额`, row.amount);
    fill(`${label}流水号`, row.reference);
    fill(`${label}凭据编号`, row.proof);
  }
  fill("来源编号", fxIn.source);
  fill("收款方", fxOut.recipientId);
  expect(screen.getByText(/换汇试算/)).toHaveTextContent("0.9 EUR");
  fill("扣费账户", "b");
  fill("手续费币种", "USD");
  fill("手续费金额", "-1");
  fill("操作原因", data.exchange.reason);
  fill("查看依据编号", bank.reveal.proof);
  expect(button("核对收款账号")).toBeDisabled();
  fill("手续费金额", "1");
  click("核对收款账号");
  await open("核对一致并隐藏");
  click("预览登记");
  const actual = await screen.findByText(/实际汇率/);
  expect(actual).toHaveTextContent("1 USD = 0.9 EUR（不含手续费）");
  expect(actual).toHaveTextContent("市场参考与偏差阈值未知");
  expect(actual).not.toHaveTextContent("bp");
  const summary = screen.getByRole("region", { name: "登记复核" });
  expect(summary).toHaveTextContent("我方已付");
  expect(summary).toHaveTextContent("我方已收");
  expect(summary).toHaveTextContent(
    `手续费扣款 1 USD · 我方账户 ${data.exchange.fee.externalId} · 账本 ${data.exchange.fee.ledgerKey}`,
  );
  expect(screen.getByText(/缺有效市场参考价/)).toBeVisible();
  expect(screen.getByText(/手续费.*1 USD/)).toBeVisible();
});
test("经纪商了结只验证材料，无确认交易入口", async () => {
  const access = fake(all);
  access.request.mockImplementation(async (path, opts) => {
    if (path === "/movements/preview")
      return reply({
        ...JSON.parse(checked(opts?.body)),
        reason: undefined,
        memo: undefined,
        broker: undefined,
        asOf: context.asOf,
        entries: [],
        snapshot: "",
        warnings: ["BROKER_UNCONFIRMED"],
        canSubmit: false,
        netBefore: "",
        netAfter: "",
        rate: "",
        marketRate: "",
        thresholdBps: "",
      });
    return reply(path === "/movements" ? empty : scoped(access, path));
  });
  await mount(access);
  fill("登记类型", "BROKER_CLOSE");
  fill("经纪商账户", "fx");
  fill("币种对", "EUR/USD");
  fill("了结数量", "2");
  fill("了结价格", "1.05");
  fill("损益", "-0.01");
  fill("费用", "0");
  fill("外部流水号", "FX-1");
  fill("操作原因", "核实");
  click("预览登记");
  await screen.findByText(/当前仅可检查材料/);
  expect(screen.queryByText("确认登记")).toBeNull();
  expect(screen.getByText("EUR/USD")).toBeVisible();
});
test("白名单读取失败时不开放草稿，重试与取消阻断过期请求", async () => {
  const access = fake();
  let count = 0;
  access.request.mockImplementation(async (path) => {
    if (path === "/externals" && count++ === 0) throw Error("offline");
    if (path === "/movements/preview") return new Promise(() => {});
    return reply(path === "/movements" ? empty : scoped(access, path));
  });
  const view = render(<Operations access={access} />);
  await open("资金业务登记");
  await open("新增登记");
  await open("重新读取账户");
  await first("登记类型");
  inbound();
  click("预览登记");
  const signal = checked(access.request.mock.calls.at(-1)?.[1]?.signal);
  view.unmount();
  expect(signal.aborted).toBe(true);
});
test("全域待结算带入的客户不在会话快捷列表时仍须明确选中原客户", async () => {
  const access = fake([...all, "BALANCE_READ"], false, [
    { ...client, id: "another", name: "其他机构" },
  ]);
  const original = checked(books.settlement.items[0]);
  access.request.mockImplementation(async (path, opts) => {
    if (path === "/balances") {
      if (opts?.query?.get("tab") === "balances") return reply(books.balances);
      return reply({ ...books.settlement, items: [original] });
    }
    return reply(scoped(access, path));
  });
  render(<Operations access={access} />);
  await open("余额与待结算");
  await open("待结算");
  await open("登记本币收付");
  const clients = await first("客户机构");
  expect(clients).toHaveValue(original.party);
  expect(screen.getByRole("option", { name: /来自待结算/ })).toHaveValue(original.party);
  expect(screen.getByText(/来自余额与待结算/)).toHaveTextContent(original.party);
  fill("客户机构", "another");
  expect(screen.getByLabelText("付款金额")).toHaveValue("");
  expect(calls(access)).toHaveLength(0);
});

test("余额穿透预填方向，预览前已看到净额和试算，变更币种使原试算失效", async () => {
  const access = fake([...all, "BALANCE_READ"]);
  const original = checked(books.settlement.items[0]);
  let amount = "-0.3";
  access.request.mockImplementation(async (path, opts) => {
    if (path === "/balances") {
      const currency = opts?.query?.get("currency");
      if (opts?.query?.get("tab") === "balances") return reply(books.balances);
      return reply({
        ...books.settlement,
        items: currency === "USD" ? [] : [{ ...original, amount }],
      });
    }
    return reply(scoped(access, path));
  });
  render(<Operations access={access} />);
  await open("余额与待结算");
  await open("待结算");
  await open("登记本币收付");
  await first("付款金额");
  expect(screen.getByLabelText("付款金额")).toHaveValue("-0.3");
  fill("付款账户", "v");
  expect(await screen.findByText(/当前未结净额/)).toHaveTextContent("0 BTC");
  expect(screen.getByText(/净额快照/)).toHaveTextContent("2026-12-13 02:44:43.239 Asia/Hong_Kong");
  fill("付款金额", "-0.2");
  expect(screen.getByText(/当前未结净额/)).toHaveTextContent("-0.1 BTC");
  amount = "0.5";
  click("返回余额与待结算");
  await open("登记本币收付");
  await first("收款金额");
  expect(screen.getByLabelText("收款金额")).toHaveValue("0.5");
  fill("收款账户", "b");
  fill("收款币种", "USD");
  expect(await screen.findByText(/当前未结净额/)).toHaveTextContent("无待结");
  expect(screen.getByText(/净额快照/)).toHaveTextContent("2026-12-13 02:44:43.239 Asia/Hong_Kong");
  fill("收款金额", "1");
  expect(screen.getByText(/当前未结净额/)).toHaveTextContent("-1 USD");
});
test("单次核验窗口原号到期后立即按关闭处理", () => {
  const { disclosure } = shown("d");
  const close = vi.fn();
  const payment = {
    request: w.request(bank.delivery),
    directory: { externals: [], codes: [], recipients: registry.recipients(bank.recipients).items },
  };
  render(
    <BankResult
      value={disclosure}
      close={close}
      payment={payment}
      accept={() => {
        throw Error("不应接受");
      }}
    />,
  );
  vi.spyOn(Date, "now").mockReturnValue(Date.parse(disclosure.expiresAt) + 1);
  click("核对一致并隐藏");
  expect(close).toHaveBeenCalledOnce();
});
test("付款失去银行核验权且未启用链上账户时留空，未匹配白名单不提供提交", async () => {
  const access = fake(grants.filter((x) => x !== "BANK_REVEAL"));
  let emptyRows = true;
  access.request.mockImplementation(async (path) => {
    if (path === "/externals" && emptyRows)
      return reply({
        ...bank.externals,
        items: bank.externals.items.filter((row) => row.kind === "BANK"),
      });
    return reply(path === "/movements" ? empty : scoped(access, path));
  });
  const view = await mount(access);
  fill("登记类型", "DELIVERY");
  expect(screen.getByText(/暂无符合登记类型/)).toBeVisible();
  click("取消登记");
  emptyRows = false;
  await open("新增登记");
  await first("登记类型");
  fill("登记类型", "DELIVERY");
  customer();
  fill("付款账户", "v");
  fill("付款币种", "USDT");
  fill("付款网络", "ETHEREUM");
  expect(screen.getByText("无匹配的白名单")).toBeVisible();
  fill("付款金额", "1");
  expect(screen.getByRole("alert")).toHaveTextContent("负数");
  view.unmount();
});
test("切离读取中的账户列表，迟到的响应不会恢复草稿", async () => {
  const access = fake();
  let finish: (result: ReturnType<typeof reply>) => void = () => {};
  const loading = new Promise<ReturnType<typeof reply>>((resolve) => {
    finish = resolve;
  });
  access.request.mockImplementation(async (path) =>
    path === "/externals" ? loading : reply(path === "/movements" ? empty : endpoint(path)),
  );
  render(<Operations access={access} />);
  await open("资金业务登记");
  await open("新增登记");
  await screen.findByText(/正在核对账户/);
  click("取消登记");
  await act(async () => finish(reply(bank.externals)));
  expect(screen.queryByLabelText("登记类型")).toBeNull();
  expect(screen.queryByText(/无法核实账户/)).toBeNull();
});
test.each([false, true])(
  "切离前双击预览只请求一次，迟到的响应或错误不能被下一张草稿沿用 %s",
  async (fail) => {
    const access = fake();
    let conclude: () => void = () => {};
    const loading = new Promise<ReturnType<typeof reply>>((resolve, reject) => {
      conclude = () => (fail ? reject(Error("offline")) : resolve(reply(data.receiptPreview)));
    });
    let count = 0;
    access.request.mockImplementation(async (path) => {
      if (path === "/movements/preview") {
        if (++count === 1) click("预览登记");
        return loading;
      }
      return reply(path === "/movements" ? empty : scoped(access, path));
    });
    await mount(access);
    inbound();
    click("预览登记");
    expect(count).toBe(1);
    click("取消登记");
    await act(async () => conclude());
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByText("确认登记")).toBeNull();
  },
);

test("手续费只按扣费账户的有效绑定选择，停用 BTC 网络只影响本金", async () => {
  const access = fake(all);
  const plans: unknown[] = [];
  access.request.mockImplementation(async (path, opts) => {
    if (path === "/bank-reveals")
      return reply(shown(JSON.parse(checked(opts?.body)).operationId, "own"));
    if (path === "/movements/preview") {
      const command = JSON.parse(checked(opts?.body));
      plans.push([command.fee, command.legs[1].ledgerKey]);
      return reply({
        ...venuePlan,
        operationId: command.operationId,
        marketRate: "1",
        thresholdBps: "5",
        warnings: ["INSUFFICIENT_BALANCE", "RATE_DEVIATION"],
      });
    }
    return reply(feeDirectory(path));
  });
  await mount(access);
  fill("登记类型", "EXCHANGE");
  click("生成");
  for (const row of venueConversion.legs) {
    const label = row.legId === "out" ? "付款" : "收款";
    fill(`${label}账户`, row.externalId);
    if (row.legId === "in") expect(screen.getByLabelText("收款币种")).not.toHaveTextContent("BTC");
    fill(`${label}币种`, row.currency);
    if (row.network) fill(`${label}网络`, row.network);
    fill(`${label}金额`, row.amount);
    fill(`${label}流水号`, row.reference);
    fill(`${label}凭据编号`, row.proof);
    if (row.legId === "out") fill("收款方", row.recipientId);
    else fill("来源编号", row.source);
  }
  fill("扣费账户", "b");
  expect(screen.getByLabelText("手续费币种")).not.toHaveTextContent("BTC");
  fill("扣费账户", venueFee.externalId);
  const fees = screen.getByLabelText("手续费币种");
  expect(fees).toHaveTextContent("BTC");
  expect(fees).not.toHaveTextContent(/USD(?!T)|JPY|EUR/);
  fill("手续费币种", venueFee.currency);
  fill("手续费金额", venueFee.amount);
  // A fee cannot be silently carried to another account or denomination.
  fill("手续费币种", "USDT");
  expect(screen.getByLabelText("手续费金额")).toHaveValue("");
  fill("手续费金额", "1");
  fill("扣费账户", "b");
  expect(screen.getByLabelText("手续费币种")).toHaveValue("");
  expect(screen.getByLabelText("手续费金额")).toHaveValue("");
  fill("扣费账户", venueFee.externalId);
  expect(screen.getByLabelText("手续费币种")).toHaveValue("");
  fill("手续费币种", venueFee.currency);
  fill("手续费金额", venueFee.amount);
  fill("操作原因", venueConversion.reason);
  fill("查看依据编号", bank.reveal.proof);
  click("核对收款账号");
  await open("核对一致并隐藏");
  expect(plans).toEqual([]);
  click("预览登记");
  expect(await screen.findByText(/手续费.*0.00001 BTC/)).toBeVisible();
  const actual = screen.getByText(/实际汇率/);
  expect(actual).toHaveTextContent("1 USD = 0.999 USDT（不含手续费）");
  expect(actual).toHaveTextContent("市场参考 1 · 偏差阈值 5 bp");
  expect(screen.getByText(/超出已确认的市场偏差阈值/)).toBeVisible();
  expect(plans).toEqual([[venueFee, venuePlan.entries[2]?.ledgerKey]]);
});
