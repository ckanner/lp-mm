import * as wire from "@lpmm/contracts/registry";
import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test, vi } from "vitest";
import context from "../../../../test/fixtures/operations-new.json";
import sample from "../../../../test/fixtures/registry.json";
import { validAddress } from "../../src/live/address";
import { type Desk, menu } from "../../src/live/navigation";
import Operations from "../../src/live/Operations";
import { Recipients } from "../../src/live/Recipients";
import {
  checkRecipients,
  type RecipientCommand,
  recipientDispatch,
  verifyRecipient,
} from "../../src/live/recipient";
import { transactions } from "../../src/live/transactions";
import { operator, reply } from "../operator";
import { access, beneficiary, edit, proof, reason, receipt, rights } from "../registrySample";

// Same public-format synthetic examples as the Go registry test vectors.
const btc = "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4";
const extended = "bc1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3qccfmv3";
const eth = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed";
const grants = [...rights, "BENEFICIARY_READ", "RECIPIENT_MANAGE"];
const limited = grants.filter((key) => !key.startsWith("OPS_ALL_"));
const payee = wire.recipient(sample.recipients.items[0]);
const own = {
  ...payee,
  bank: undefined,
  id: "own1",
  ownerKind: "OWN",
  party: "",
  currency: "BTC",
  network: "BITCOIN",
  channel: "BITCOIN",
  address: btc,
};
const chain = {
  kind: "recipient",
  input: {
    ...edit,
    id: "own1",
    ownerKind: "OWN",
    currency: "BTC",
    channel: "BITCOIN",
    network: "BITCOIN",
    address: btc,
    action: "CREATE",
  },
} as const;
const disable = {
  kind: "recipient",
  input: { ...edit, id: payee.id, action: "DISABLE", expectedVersion: "1" },
  row: payee,
} as const;
const created = receipt("recipients", "RECIPIENT_MANAGE", "own1");
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const click = (name: string | RegExp) => fireEvent.click(button(name));
const set = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } });
const notes = () => {
  set("核验依据编号", proof);
  set("操作原因", reason);
};
const fixture = { ...sample.recipients, items: [payee, own] };
const desk = (client = access(grants)) => ({
  access: client,
  target: "",
  submit: vi.fn<Desk["submit"]>(),
  open: vi.fn<Desk["open"]>(),
});
afterEach(() => sessionStorage.clear());

test("比特币仅小写主网 Bech32 v0，拒绝错误前缀、长度、字符、填充及校验和", () => {
  const valid = (value: string) => validAddress("BTC", "BITCOIN", value);
  expect(valid(btc)).toBe(true);
  expect(valid(extended)).toBe(true);
  for (const value of [
    "bc1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3p9waw3r",
    btc.toUpperCase(),
    btc.slice(1),
    btc.slice(0, 41),
    `${btc.slice(0, 41)}0`,
    `${btc.slice(0, 41)}!`,
    `${extended.slice(0, 55)}p${extended.slice(56)}`,
  ])
    expect(valid(value)).toBe(false);
});
test("以太坊只允许 ETH 和 USDT 使用 ERC-55 校验地址，拒绝换链、错大小写与零地址", () => {
  for (const asset of ["ETH", "USDT"]) expect(validAddress(asset, "ETHEREUM", eth)).toBe(true);
  for (const value of [
    "0x123",
    eth.toUpperCase(),
    eth.toLowerCase(),
    `${eth.slice(0, 41)}z`,
    `0x${"0".repeat(40)}`,
  ])
    expect(validAddress("ETH", "ETHEREUM", value)).toBe(false);
  expect(validAddress("ETH", "BITCOIN", btc)).toBe(false);
  expect(validAddress("BTC", "ETHEREUM", eth)).toBe(false);
  expect(validAddress("ETH", "test", eth)).toBe(false);
  expect(validAddress("BTC", "test", btc)).toBe(false);
});
test("收款白名单强制客户与自有分域，列表查错目标、状态、币种、渠道时整体拒绝", () => {
  const all = access(grants),
    narrow = access(limited),
    data = wire.recipients(fixture);
  checkRecipients(data, all, {});
  const list = (row: object) => wire.recipients({ ...fixture, items: [row] });
  checkRecipients(list(payee), narrow, {
    id: payee.id,
    party: "client",
    status: "ACTIVE",
    currency: "USD",
    channel: "wire",
  });
  for (const filter of [
    { party: "other" },
    { id: "other" },
    { currency: "JPY" },
    { channel: "wrong" },
    { status: "DISABLED" },
    { ownerKind: "OWN" },
  ])
    expect(() => checkRecipients(list(payee), narrow, filter)).toThrow();
  expect(() => checkRecipients({ ...data, entity: "other" }, all, {})).toThrow();
  expect(() => checkRecipients(data, narrow, {})).toThrow();
  for (const patch of [
    { party: "other" },
    { ownerKind: "OWN" },
    { party: "" },
    { network: "BITCOIN" },
    { address: btc },
    { currency: "BTC" },
    { bank: { ...payee.bank, number: beneficiary.number } },
    { tag: "memo" },
  ])
    expect(() => checkRecipients(list({ ...payee, ...patch }), narrow, {})).toThrow();
  for (const patch of [
    { network: "ETHEREUM" },
    { channel: "wire" },
    { address: "" },
    { currency: "ETH" },
    { address: btc.toUpperCase() },
    { party: "client" },
  ])
    expect(() => checkRecipients(list({ ...own, ...patch }), all, {})).toThrow();
});
test("写网关逐项复核读写授权、依据、版本、归属和目标，不允许借全域参数提权", () => {
  const narrow = access(limited);
  expect(menu(access(["BENEFICIARY_READ"]))).toEqual([]);
  for (const missing of ["RECIPIENT_MANAGE", "OPS_CONTEXT", "REGISTRY_READ", "BENEFICIARY_READ"])
    expect(() =>
      transactions(access(grants.filter((key) => key !== missing))).submit(chain),
    ).toThrow();
  expect(() => transactions(narrow).submit(chain)).toThrow();
  for (const patch of [
    { id: beneficiary.number },
    { expectedVersion: "1" },
    { proof: beneficiary.number },
    { address: "invalid" },
    { tag: "memo" },
    { party: "client" },
  ])
    expect(() =>
      recipientDispatch(access(grants), "op", { ...chain, input: { ...chain.input, ...patch } }),
    ).toThrow();
  for (const patch of [
    { row: undefined },
    { row: { ...payee, status: "DISABLED" } },
    { row: { ...payee, version: "2" } },
    { row: { ...payee, id: "other" } },
    { row: { ...payee, party: "other" } },
  ])
    expect(() =>
      recipientDispatch(narrow, "op", { ...disable, ...patch } as RecipientCommand),
    ).toThrow();
  expect(narrow.request).not.toHaveBeenCalled();
});
test("收款方原号回查只接受本页同主体回执，确认目标和生效状态不符不解除原号", async () => {
  const client = access(grants),
    service = transactions(client);
  client.request.mockRejectedValueOnce(Error()).mockResolvedValueOnce(reply(created));
  expect((await service.submit(chain, "entry")).kind).toBe("unknown");
  expect(Object.values(sessionStorage)).toEqual([JSON.stringify(["entry", "recipients"])]);
  expect((await service.inspect(new AbortController().signal)).kind).toBe("saved");
  expect(client.request.mock.calls.map(([path]) => path)).toEqual([
    "/recipients",
    "/operations/entry",
  ]);
  for (const patch of [
    { section: "accounts" },
    { kind: "BANK_REVEAL" },
    { resourceId: "other" },
    { version: "2" },
    { newValue: "DISABLED" },
  ])
    expect(() =>
      verifyRecipient(JSON.stringify({ ...created, audit: { ...created.audit, ...patch } }), chain),
    ).toThrow();
  verifyRecipient(JSON.stringify(created), chain);
});
test("客户银行原号输入只显示尾号，变更客户清除原地址和依据，明确核对后才提交", async () => {
  const current = desk();
  current.access.request
    .mockResolvedValueOnce(reply(fixture))
    .mockResolvedValueOnce(reply(sample.dictionaries));
  render(<Recipients desk={current} />);
  await screen.findByText("•••• 1234");
  click("新增收款方");
  await screen.findByLabelText("收款方编号");
  const user = userEvent.setup();
  await user.type(screen.getByLabelText("客户机构编号"), "client");
  expect(screen.getByLabelText("客户机构编号")).toHaveValue("client");
  set("收款方编号", "dest");
  set("收款币种", "USD");
  set("链或银行通道", "wire");
  const bankNo = "银行账号（8 至 34 位数字）";
  set(bankNo, beneficiary.number);
  notes();
  set("客户机构编号", "other");
  expect(screen.queryByLabelText(bankNo)).toBeNull();
  expect(screen.getByLabelText("核验依据编号")).toHaveValue("");
  expect(screen.getByLabelText("操作原因")).toHaveValue("");
  set("客户机构编号", "client");
  set("收款方编号", "dest");
  set("收款币种", "USD");
  set("链或银行通道", "wire");
  expect(screen.getByLabelText(bankNo)).toHaveValue("");
  set("户名", beneficiary.holder);
  set("银行名称", beneficiary.bankName);
  set("国家或地区（两位大写字母）", beneficiary.region);
  set(bankNo, beneficiary.number);
  notes();
  click("复核新增收款方");
  expect(current.submit).not.toHaveBeenCalled();
  expect(screen.getByText("5001")).toBeVisible();
  expect(document.body.textContent).not.toContain(beneficiary.number);
  click("确认新增收款方");
  const cmd = current.submit.mock.calls[0]?.[0];
  if (cmd?.kind !== "recipient") throw Error();
  const result = recipientDispatch(current.access, "op", cmd);
  expect(JSON.parse(result.body)).toEqual({
    ...edit,
    id: "dest",
    ownerKind: "CUSTOMER",
    party: "client",
    bank: beneficiary,
    currency: "USD",
    channel: "wire",
    action: "CREATE",
    operationId: "op",
  });
});

test("自有链目标只开放当前网络格式，客户机构和备注标签都不进入本次命令", async () => {
  const currencies = {
    ...sample.dictionaries,
    items: [
      ...sample.dictionaries.items,
      { ...sample.dictionaries.items[0], code: "ETH" },
      { ...sample.dictionaries.items[0], code: "ETHEREUM", kind: "CHANNEL", channelType: "CHAIN" },
    ],
  };
  const current = desk();
  current.access.request
    .mockResolvedValueOnce(reply(fixture))
    .mockResolvedValueOnce(reply(currencies));
  render(<Recipients desk={current} />);
  await screen.findByText("•••• 1234");
  click(/own1/);
  expect(screen.getByText(btc)).toBeVisible();
  click("新增收款方");
  await screen.findByLabelText("收款方编号");
  set("收款方归属", "OWN");
  expect(screen.queryByLabelText("客户机构编号")).toBeNull();
  set("收款方编号", "own1");
  set("收款币种", "ETH");
  set("链或银行通道", "ETHEREUM");
  set("链上地址", eth.toLowerCase());
  expect(screen.getByRole("alert")).toBeVisible();
  notes();
  expect(button("复核新增收款方")).toBeDisabled();
  set("收款币种", "BTC");
  set("链或银行通道", "BITCOIN");
  expect(screen.getByLabelText("链上地址")).toHaveValue("");
  set("链上地址", btc);
  notes();
  click("复核新增收款方");
  click("确认新增收款方");
  expect(current.submit.mock.calls[0]?.[0]).toEqual(chain);
});
test("受限运营只能选择会话授权机构，无适用通道不放行，可取消新增", async () => {
  const current = desk(access(limited));
  current.access.request
    .mockResolvedValueOnce(reply(sample.recipients))
    .mockResolvedValueOnce(reply({ ...sample.dictionaries, items: [] }))
    .mockResolvedValueOnce(reply(sample.recipients));
  render(<Recipients desk={current} />);
  await screen.findByText("•••• 1234");
  click("新增收款方");
  await screen.findByLabelText("客户机构");
  set("客户机构", "client");
  expect(screen.getByText(/没有可用的币种/)).toBeVisible();
  expect(button("复核新增收款方")).toBeDisabled();
  click("取消新增");
  await screen.findByText("•••• 1234");
});
test("白名单可精确筛选，停用强制确认本行版本，回到已停用项不再允许变更", async () => {
  const client = access(["OPS_CONTEXT", "BENEFICIARY_READ", "RECIPIENT_MANAGE"]);
  client.request
    .mockResolvedValueOnce(reply(context.context))
    .mockResolvedValueOnce(reply(sample.recipients))
    .mockResolvedValueOnce(reply(sample.recipients))
    .mockImplementationOnce(async (_, opts) => {
      const { operationId } = JSON.parse(opts?.body ?? "{}");
      const result = receipt("recipients", "RECIPIENT_MANAGE", payee.id, operationId, "2");
      return reply({ ...result, audit: { ...result.audit, newValue: "DISABLED" } });
    })
    .mockResolvedValueOnce(
      reply({ ...sample.recipients, items: [{ ...payee, status: "DISABLED", version: "2" }] }),
    );
  render(<Operations access={client} />);
  await screen.findByText("•••• 1234");
  set("归属", "CUSTOMER");
  set("客户机构编号", "other");
  expect(button("查询白名单")).toBeDisabled();
  fireEvent.submit(button("查询白名单"));
  expect(client.request).toHaveBeenCalledTimes(2);
  set("客户机构编号", "client");
  set("币种", "USD");
  set("链或通道编码", "wire");
  set("状态", "ACTIVE");
  click("查询白名单");
  await screen.findByText("•••• 1234");
  expect(client.request.mock.calls.at(-1)?.[1]?.query?.toString()).toBe(
    "ownerKind=CUSTOMER&party=client&currency=USD&channel=wire&status=ACTIVE&limit=50",
  );
  notes();
  click("复核停用收款方");
  click("确认停用收款方");
  await screen.findByText(/已停用，不能用于/);
  expect(screen.queryByLabelText("操作原因")).toBeNull();
  expect(JSON.parse(client.request.mock.calls[3]?.[1]?.body ?? "{}")).toEqual({
    ...disable.input,
    operationId: expect.any(String),
  });
});

test("内部只读或没有授权机构时不会给出登记入口，自有筛选隐藏客户编号", async () => {
  for (const grants of [
    ["OPS_CONTEXT", "BENEFICIARY_READ"],
    ["OPS_CONTEXT", "BENEFICIARY_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"],
  ]) {
    const viewer = operator({ organization: "issuer", role: "ops-reader", accounts: [], grants });
    viewer.request.mockResolvedValueOnce(reply({ ...fixture, items: [] }));
    const view = render(<Recipients desk={desk(viewer)} />);
    await screen.findByText(/暂无可见/);
    expect(screen.queryByRole("button", { name: "新增收款方" })).toBeNull();
    if (grants.includes("OPS_ALL_PARTIES")) {
      set("归属", "OWN");
      expect(screen.queryByLabelText("客户机构编号")).toBeNull();
    }
    view.unmount();
  }
});
