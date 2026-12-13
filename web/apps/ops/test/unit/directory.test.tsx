import { act, fireEvent, render, screen } from "@testing-library/react";
import { useLayoutEffect } from "react";
import { afterEach, expect, test, vi } from "vitest";
import sample from "../../../../test/fixtures/operations-new.json";
import fixture from "../../../../test/fixtures/registry.json";
import { depositLedger } from "../../../../test/opsBusiness";
import { BankResult } from "../../src/live/BankResult";
import type { Desk } from "../../src/live/navigation";
import Operations from "../../src/live/Operations";
import { ActiveCodes, choices } from "../../src/live/RegistryControls";
import { RegistryPanel } from "../../src/live/RegistryPanel";
import { type Directory, registration } from "../../src/live/registry";
import { transactions } from "../../src/live/transactions";
import { operator, reply } from "../operator";
import {
  access,
  account,
  bank,
  beneficiary,
  edit,
  first,
  proof,
  reason,
  receipt,
  rights,
} from "../registrySample";

const input = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } });
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const click = (name: string | RegExp) => fireEvent.click(button(name));
const fill = () => {
  input("核验依据编号", proof);
  input("操作原因", reason);
};
function confirm(title: string) {
  fill();
  click(`复核${title}`);
  expect(button("返回修改")).toHaveFocus();
  if (["停用字典项", "停用外部账户", "停用账本账户"].includes(title)) {
    expect(
      screen.getByText(
        "本法人当前交易配置将失效。重新核准前暂停新报价和新对冲，在途订单仍须核查。",
      ),
    ).toBeVisible();
  } else {
    expect(screen.queryByText("停用影响")).toBeNull();
  }
  if (title === "停用账本账户")
    expect(
      screen.getByText("余额为零仍须核对开户记录、交易配置和未清义务。仍在使用的账户不能停用。"),
    ).toBeVisible();
  click(`确认${title}`);
}
function makeDesk(client = access()) {
  return {
    access: client,
    target: "",
    submit: vi.fn<Desk["submit"]>(),
    open: vi.fn<Desk["open"]>(),
  };
}
async function panel(page: Directory, desk = makeDesk()) {
  render(<RegistryPanel desk={desk} page={page} />);
  await screen.findByText(/目录快照/);
  return desk;
}
function payload(desk: ReturnType<typeof makeDesk>) {
  const args = desk.submit.mock.calls.at(-1);
  if (args?.[0].kind !== "registry") throw Error();
  const out = registration(desk.access, args[1], args[0]);
  return JSON.parse(out.body);
}
afterEach(() => {
  sessionStorage.clear();
  vi.useRealTimers();
});

test("字典项双确认，编码固定，改名与停用各自留证据，新增链和法人不可自填", async () => {
  const desk = makeDesk();
  const client = desk.access;
  client.request.mockResolvedValue(reply(fixture.dictionaries));
  await panel("dictionaries", desk);
  input("新显示名", "2026_1213");
  fill();
  expect(button("复核修改显示名")).toBeDisabled();
  input("新显示名", "日元");
  input("操作原因", "复核 １２３４:５６７８");
  expect(button("复核修改显示名")).toBeDisabled();
  fill();
  click("复核修改显示名");
  expect(screen.queryByText("停用影响")).toBeNull();
  expect(desk.submit).not.toHaveBeenCalled();
  click("确认修改显示名");
  expect(payload(desk)).toEqual({
    ...edit,
    kind: "CURRENCY",
    code: "JPY",
    action: "RENAME",
    expectedVersion: "1",
    operationId: expect.any(String),
    name: "日元",
  });
  click("返回修改");
  input("变更方式", "DISABLE");
  confirm("停用字典项");
  expect(payload(desk)).toEqual({
    ...edit,
    kind: "CURRENCY",
    code: "JPY",
    action: "DISABLE",
    expectedVersion: "1",
    operationId: expect.any(String),
  });
  click(/BITCOIN/);
  expect(screen.getByText("区块链")).toBeVisible();
  click("新增字典项");
  input("固定编码", "new");
  input("显示名", "新场所");
  input("字典类别", "ENTITY");
  expect(screen.queryByLabelText("固定编码")).toBeNull();
  expect(screen.getByText(/法人编码/)).toBeVisible();
  input("字典类别", "CHANNEL");
  input("通道类型", "CHAIN");
  input("链编码", "ETHEREUM");
  input("显示名", "记录 1234/5678");
  fill();
  expect(button("复核新增字典项")).toBeDisabled();
  input("显示名", "以太坊");
  confirm("新增字典项");
  expect(payload(desk)).toEqual({
    ...edit,
    kind: "CHANNEL",
    code: "ETHEREUM",
    action: "CREATE",
    operationId: expect.any(String),
    channelType: "CHAIN",
    name: "以太坊",
  });
  click("取消新增");
  await screen.findByText(/目录快照/);
  click("新增字典项");
  input("固定编码", "gate");
  input("显示名", "场所");
  confirm("新增字典项");
  expect(payload(desk)).toEqual({
    ...edit,
    kind: "VENUE",
    code: "gate",
    action: "CREATE",
    operationId: expect.any(String),
    name: "场所",
  });
});

test("外部账户筛选撤下旧列表，包含银行号的搜索不发出，关联配置审计仅传固定资源", async () => {
  const client = access([...rights, "AUDIT_READ"]);
  client.request
    .mockResolvedValueOnce(reply(sample.context))
    .mockResolvedValueOnce(reply({ ...sample.auditLog, items: [] }))
    .mockResolvedValueOnce(reply(fixture.externals))
    .mockResolvedValueOnce(reply({ ...fixture.externals, items: [bank] }))
    .mockResolvedValueOnce(reply({ ...sample.auditLog, items: [] }));
  render(<Operations access={client} />);
  await screen.findByText(/暂无已授权/);
  click("外部账户");
  await screen.findByText(/目录快照/);
  input("类别", "BANK");
  input("状态", "ACTIVE");
  input("编号或名称", beneficiary.number);
  expect(screen.queryByText(/目录快照/)).toBeNull();
  expect(button("查询目录")).toBeDisabled();
  fireEvent.submit(button("查询目录"));
  expect(client.request).toHaveBeenCalledTimes(3);
  input("编号或名称", "region");
  click("查询目录");
  await screen.findByText("•••• 5001");
  expect(client.request.mock.calls[3]?.[1]?.query?.toString()).toBe(
    "kind=BANK&status=ACTIVE&search=region&limit=10",
  );
  click("查配置变更");
  await screen.findByText(/暂无已授权/);
  expect(client.request.mock.calls.at(-1)?.[1]?.query?.toString()).toBe(
    "scope=configuration&resourceId=b&limit=50",
  );
});
test("外部户仅启用字典选项，切换账户类型清空银行原号，确认只见尾号，场所不传银行数据", async () => {
  const client = access();
  client.request
    .mockResolvedValueOnce(reply(fixture.externals))
    .mockResolvedValueOnce(reply({}, 503))
    .mockResolvedValueOnce(reply(fixture.dictionaries));
  const desk = await panel("externals", makeDesk(client));
  click("新增外部账户");
  await screen.findByRole("alert");
  click("重新读取字典");
  await screen.findByLabelText("外部账户类型");
  expect(
    choices([
      { ...fixture.dictionaries.items[0], name: "日元", code: "JPY" } as Parameters<
        typeof choices
      >[0][number],
    ]).JPY,
  ).toBe("日元 · JPY");
  const number = "银行账号（8 至 34 位数字）";
  const enter = () => {
    input("外部账户编号", "new");
    input("名称", "演练");
    input("外部标识（非敏感别名）", "branch");
  };
  input("外部账户类型", "BANK");
  enter();
  expect(screen.queryByLabelText("BTC")).toBeNull();
  input("银行通道", "wire");
  fireEvent.click(screen.getByLabelText("USD"));
  fireEvent.click(screen.getByLabelText("USD"));
  fireEvent.click(screen.getByLabelText("EUR"));
  input("户名", beneficiary.holder);
  input("国家或地区（两位大写字母）", "HK");
  input("银行名称", beneficiary.bankName);
  input(number, beneficiary.number);
  expect(screen.getByLabelText(number)).toHaveAttribute("type", "password");
  fill();
  for (const [field, original] of [
    ["名称", "演练"],
    ["外部标识（非敏感别名）", "branch"],
    ["户名", beneficiary.holder],
    ["银行名称", beneficiary.bankName],
  ] as const) {
    input(field, "ref-1234_5678");
    expect(button("复核新增外部账户")).toBeDisabled();
    input(field, original);
  }
  confirm("新增外部账户");
  expect(screen.getByText("5001")).toBeVisible();
  expect(document.body.textContent).not.toContain(beneficiary.number);
  expect(payload(desk)).toEqual({
    ...edit,
    action: "CREATE",
    id: "new",
    name: "演练",
    accountAlias: "branch",
    kind: "BANK",
    provider: "wire",
    assets: ["EUR"],
    bank: beneficiary,
    operationId: expect.any(String),
  });
  click("返回修改");
  input("外部账户类型", "CEX");
  input("外部账户类型", "BANK");
  expect(screen.getByLabelText(number)).toHaveValue("");
  input("外部账户类型", "BROKER");
  enter();
  input("场所", "fx");
  fireEvent.click(screen.getByLabelText("USD"));
  confirm("新增外部账户");
  expect(payload(desk)).toEqual({
    ...edit,
    action: "CREATE",
    id: "new",
    name: "演练",
    accountAlias: "branch",
    kind: "BROKER",
    provider: "fx",
    assets: ["USD"],
    operationId: expect.any(String),
  });
  expect(sessionStorage).toHaveLength(0);
});
test("停用时关联账本同行，非零余额禁止停用，无适用币种不提交", async () => {
  const client = access(rights.filter((key) => key !== "BANK_REVEAL"));
  client.request
    .mockResolvedValueOnce(
      reply({
        ...fixture.externals,
        items: [
          bank,
          {
            ...fixture.externals.items[1],
            accounts: fixture.externals.items[1]?.accounts.map((item) => ({
              ...item,
              balance: "-1",
            })),
          },
        ],
      }),
    )
    .mockResolvedValueOnce(reply({ ...fixture.dictionaries, items: [] }));
  const desk = await panel("externals", makeDesk(client));
  confirm("停用外部账户");
  expect(payload(desk)).toEqual({
    ...edit,
    action: "DISABLE",
    id: bank.id,
    expectedVersion: "1",
    operationId: expect.any(String),
  });
  click(/Local/);
  expect(screen.getByText(/绑定账本还有余额/)).toBeVisible();
  click("新增外部账户");
  await screen.findByText(/暂无适用币种/);
  expect(button("复核新增外部账户")).toBeDisabled();
});
test("客户预存户按实键查看，零余额也不能在通用开户页停用或新增", async () => {
  const client = access();
  client.request
    .mockResolvedValueOnce(reply({ ...fixture.accounts, items: [depositLedger] }))
    .mockResolvedValueOnce(reply(fixture.dictionaries));
  const desk = await panel("accounts", makeDesk(client));
  expect(screen.getByRole("heading", { name: depositLedger.name })).toBeVisible();
  expect(screen.getByText("客户预存户 · client")).toBeVisible();
  expect(screen.getByText(depositLedger.ledgerKey)).toBeVisible();
  expect(screen.queryByRole("button", { name: /停用账本账户/ })).toBeNull();
  click("新增账本账户");
  const select = await screen.findByLabelText("账户类别");
  expect(select.querySelector('option[value="MARGIN"]')).toBeNull();
  expect(desk.submit).not.toHaveBeenCalled();
});

test("账本账户名只能预览，维度变化销毁预览，旧名称或错归属不可提交", async () => {
  const client = access();
  client.request
    .mockResolvedValueOnce(reply(fixture.accounts))
    .mockResolvedValueOnce(reply(fixture.dictionaries))
    .mockResolvedValueOnce(reply({ ...account, currency: "EUR" }))
    .mockResolvedValueOnce(reply(account))
    .mockResolvedValueOnce(reply(account));
  const desk = await panel("accounts", makeDesk(client));
  expect(screen.queryByLabelText("操作原因")).toBeNull();
  click("新增账本账户");
  await screen.findByLabelText("账户类别");
  input("账户类别", "CLIENT");
  input("客户机构编号", "client");
  input("子账户", "SETTLEMENT");
  input("账户类别", "FEE");
  input("子账户", "agency");
  input("币种", "USD");
  click("预览账户名");
  await screen.findByRole("alert");
  expect(screen.queryByLabelText("核验依据编号")).toBeNull();
  expect(client.request.mock.calls[2]?.[1]?.query?.toString()).toBe(
    "role=FEE&owner=issuer&subaccount=agency&currency=USD",
  );
  click("重新查询");
  await screen.findByText(account.name);
  input("币种", "EUR");
  expect(screen.queryByText(account.name)).toBeNull();
  input("币种", "USD");
  click("预览账户名");
  await screen.findByText(account.name);
  confirm("新增账本账户");
  expect(payload(desk)).toEqual({
    ...edit,
    role: "FEE",
    owner: "issuer",
    subaccount: "agency",
    currency: "USD",
    action: "CREATE",
    operationId: expect.any(String),
  });
});
test("限制账户只能选授权机构，账本有余额不可停，空余额须明确确认", async () => {
  const client = access(rights.filter((grant) => grant !== "OPS_ALL_PARTIES"));
  const ledger = {
    ...account,
    status: "ACTIVE",
    version: "1",
    updatedAt: fixture.accounts.items[0]?.updatedAt,
    role: "CLIENT",
    owner: "client",
    subaccount: "SETTLEMENT",
    category: "CLIENT",
    name: "结算户",
  };
  client.request
    .mockResolvedValueOnce(
      reply({
        ...fixture.accounts,
        items: [ledger, { ...ledger, name: "有余额", balance: "-2", currency: "EUR" }],
      }),
    )
    .mockResolvedValueOnce(reply(fixture.dictionaries));
  const desk = await panel("accounts", makeDesk(client));
  confirm("停用账本账户");
  expect(payload(desk)).toEqual({
    ...edit,
    role: "CLIENT",
    owner: "client",
    subaccount: "SETTLEMENT",
    currency: "USD",
    action: "DISABLE",
    expectedVersion: "1",
    operationId: expect.any(String),
  });
  click(/有余额/);
  expect(screen.getByText(/还有余额/)).toBeVisible();
  click("新增账本账户");
  await screen.findByLabelText("客户机构");
  expect(screen.getByLabelText("账户类别")).toHaveValue("CLIENT");
  input("客户机构", "client");
  input("子账户", "UNALLOCATED");
  input("币种", "USD");
  expect(button("预览账户名")).toBeEnabled();
});
test("查阅原号仅限一次，切窗、打印、离开和到期销毁，自动返回不复用旧授权", async () => {
  const client = access();
  client.request
    .mockResolvedValueOnce(reply(sample.context))
    .mockResolvedValueOnce(reply(fixture.dictionaries))
    .mockResolvedValueOnce(reply(fixture.externals))
    .mockImplementationOnce(async (_, opts) =>
      reply(first(JSON.parse(opts?.body ?? "{}").operationId)),
    )
    .mockResolvedValueOnce(reply({ ...fixture.externals, items: [bank] }));
  render(<Operations access={client} />);
  await screen.findByText(/目录快照/);
  click("外部账户");
  await screen.findByText("•••• 5001");
  input("账户操作", "DISABLE");
  input("账户操作", "REVEAL");
  confirm("查看完整银行账号");
  await screen.findByText(beneficiary.number);
  expect(sessionStorage).toHaveLength(0);
  expect(localStorage).toHaveLength(0);
  fireEvent(window, new Event("blur"));
  await screen.findByText("•••• 5001");
  expect(document.body.textContent).not.toContain(beneficiary.number);
  const close = vi.fn();
  vi.useFakeTimers();
  const view = render(<BankResult value={first().disclosure} close={close} />);
  fireEvent(window, new Event("beforeprint"));
  fireEvent(window, new Event("pagehide"));
  fireEvent(document, new Event("visibilitychange"));
  click("隐藏并返回");
  expect(close).toHaveBeenCalledTimes(4);
  vi.advanceTimersByTime(121000);
  expect(close).toHaveBeenCalledTimes(5);
  view.unmount();
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
  const late = render(<BankResult value={first().disclosure} close={close} />);
  expect(document.body.textContent).not.toContain(beneficiary.number);
  vi.advanceTimersByTime(1);
  expect(close).toHaveBeenCalledTimes(6);
  late.unmount();
  hidden.mockRestore();
  const expired = first().disclosure;
  render(
    <BankResult value={{ ...expired, expiresAt: "2025-01-01T00:00:00.000Z" }} close={close} />,
  );
  expect(screen.getByRole("alert")).toHaveTextContent("授权已过期");
  expect(document.body.textContent).not.toContain(beneficiary.number);
});
test("撤回授权和卸载后字典迟到成功或错误都不得回填", async () => {
  for (const status of [true, false]) {
    const client = access();
    let respond = () => {};
    client.request.mockReturnValueOnce(
      new Promise((resolve, reject) => {
        respond = () => (status ? resolve(reply(fixture.dictionaries)) : reject(Error()));
      }),
    );
    const view = render(<ActiveCodes access={client}>{() => null}</ActiveCodes>);
    view.unmount();
    await act(async () => respond());
    expect(client.request.mock.calls[0]?.[1]?.signal?.aborted).toBe(true);
  }
});
test("字典和账本原号回查核实同种回执，不重发且保留动作和目标", async () => {
  const client = access();
  const service = transactions(client);
  const signal = new AbortController().signal;
  for (const page of ["dictionaries", "accounts"] as const) {
    const command =
      page === "dictionaries"
        ? ({
            kind: "registry",
            page,
            input: { ...edit, action: "CREATE", kind: "VENUE", code: "x", name: "场所" },
          } as const)
        : ({
            kind: "registry",
            page,
            row: account,
            input: {
              ...edit,
              action: "CREATE",
              role: "FEE",
              owner: "issuer",
              subaccount: "agency",
              currency: "USD",
            },
          } as const);
    const result =
      page === "dictionaries"
        ? receipt(page, "DICTIONARY_MANAGE", "VENUE:x")
        : receipt(page, "ACCOUNT_MANAGE", "A-123:USD");
    client.request
      .mockResolvedValueOnce(reply(result))
      .mockRejectedValueOnce(Error())
      .mockResolvedValueOnce(reply(result));
    expect((await service.submit(command, "entry")).kind).toBe("saved");
    expect((await service.submit(command, "entry")).kind).toBe("unknown");
    expect((await service.inspect(signal)).kind).toBe("saved");
  }
});
test("受限只读账户提示导入来源，不能手工新增或查看未授权的后台变更", async () => {
  const restricted = operator({
    organization: "issuer",
    role: "ops-reader",
    grants: ["OPS_CONTEXT", "REGISTRY_READ", "OPS_ALL_ACCOUNTS", "ACCOUNT_MANAGE"],
    accounts: [{ id: "own", internal: true, name: "内部" }],
  });
  restricted.request.mockResolvedValue(reply(fixture.accounts));
  await panel("accounts", makeDesk(restricted));
  expect(screen.queryByRole("button", { name: "新增账本账户" })).toBeNull();
  expect(screen.getByText(/后台变更记录仅包含后台提交的操作/)).toHaveTextContent(
    "导入开户请按原始开户凭据核查",
  );
  expect(screen.queryByRole("button", { name: "查配置变更" })).toBeNull();
});

test("客户往来以账本键和币种精确查后台操作，保留导入开户核验提示", async () => {
  const viewer = operator({
    organization: "issuer",
    role: "ops-reader",
    grants: ["OPS_CONTEXT", "REGISTRY_READ", "AUDIT_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"],
    accounts: [],
  });
  const items = fixture.accounts.items.map((row) => ({
    ...row,
    role: "CLIENT",
    category: "CLIENT",
    owner: "client",
    subaccount: "SETTLEMENT",
    name: `客户结算 - ${row.currency}`,
    externalId: undefined,
  }));
  viewer.request.mockResolvedValueOnce(reply({ ...fixture.accounts, items }));
  const desk = await panel("accounts", makeDesk(viewer));
  expect(screen.getByText(/导入开户请按原始开户凭据核查/)).toBeVisible();
  expect(screen.queryByRole("button", { name: /新增账本账户|停用账本账户/ })).toBeNull();
  for (const [index, row] of items.entries()) {
    click(new RegExp(row.name));
    click("查配置变更");
    expect(desk.open).toHaveBeenNthCalledWith(
      index + 1,
      "changes",
      `${row.ledgerKey}:${row.currency}`,
    );
  }
});

function BlurOnMount({ close }: { close: () => void }) {
  useLayoutEffect(() => {
    window.dispatchEvent(new Event("blur"));
  }, []);
  return <BankResult value={first().disclosure} close={close} />;
}

test("首次渲染的失焦事件在显示前就应隐藏银行原号", () => {
  const close = vi.fn();
  render(<BlurOnMount close={close} />);
  expect(close).toHaveBeenCalledTimes(1);
});

test("揭示在途切离或隐藏后，不因重获焦点展示迟到的原号或重新揭示", async () => {
  for (const event of ["blur", "pagehide", "beforeprint", "visibilitychange", "hidden"]) {
    const client = access();
    let finish = () => {};
    client.request
      .mockResolvedValueOnce(reply(sample.context))
      .mockResolvedValueOnce(reply(fixture.dictionaries))
      .mockResolvedValueOnce(reply(fixture.externals))
      .mockImplementationOnce(
        (_, opts) =>
          new Promise((resolve) => {
            finish = () => resolve(reply(first(JSON.parse(opts?.body ?? "{}").operationId)));
          }),
      )
      .mockResolvedValueOnce(reply({ ...fixture.externals, items: [bank] }));
    const view = render(<Operations access={client} />);
    await screen.findByText(/目录快照/);
    click("外部账户");
    await screen.findByText("•••• 5001");
    input("账户操作", "REVEAL");
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(event === "hidden");
    confirm("查看完整银行账号");
    expect(client.request.mock.calls[3]?.[0]).toBe("/bank-reveals");
    if (event !== "hidden")
      fireEvent(event === "visibilitychange" ? document : window, new Event(event));
    hidden.mockRestore();
    fireEvent(window, new Event("focus"));
    await act(async () => finish());
    expect(screen.queryByRole("region", { name: "本次授权查看" })).toBeNull();
    expect(document.body.textContent).not.toContain(beneficiary.number);
    await screen.findByText(/原号已隐藏/);
    await screen.findByText("•••• 5001");
    expect(client.request.mock.calls.filter(([path]) => path === "/bank-reveals")).toHaveLength(1);
    expect(sessionStorage.length).toBe(0);
    view.unmount();
  }
});

test("精确编号与名称检索分开，分隔的长数字不进模糊条件，模式切换清空旧值", async () => {
  const client = access();
  const id = "BR-2026_1213";
  const item = { ...bank, id, accounts: bank.accounts.map((row) => ({ ...row, externalId: id })) };
  client.request
    .mockResolvedValueOnce(reply(fixture.externals))
    .mockResolvedValueOnce(reply({ ...fixture.externals, items: [item] }));
  const desk = await panel("externals", makeDesk(client));
  input("编号或名称", id);
  expect(button("查询目录")).toBeDisabled();
  fireEvent.submit(button("查询目录"));
  expect(client.request).toHaveBeenCalledTimes(1);
  input("查找方式", "id");
  expect(screen.getByLabelText("外部账户编号")).toHaveValue("");
  expect(button("查询目录")).toBeDisabled();
  for (const invalid of ["1234-5678", "1234_5678", "12345678", "1234:5678"]) {
    input("外部账户编号", invalid);
    expect(button("查询目录")).toBeDisabled();
  }
  expect(screen.getByText(/按编号短片段模糊查找/)).toBeVisible();
  input("外部账户编号", id);
  click("查询目录");
  await screen.findByText("•••• 5001");
  expect(client.request.mock.calls[1]?.[1]?.query?.toString()).toBe("id=BR-2026_1213&limit=10");
  confirm("查看完整银行账号");
  expect(payload(desk)).toMatchObject({ action: "REVEAL", target: "EXTERNAL", id });
  input("查找方式", "search");
  expect(screen.getByLabelText("编号或名称")).toHaveValue("");
  expect(screen.queryByText("•••• 5001")).toBeNull();
});
test("相同银行别名仍按外部账户和账本键区分，缺少历史绑定时保留账本键", async () => {
  const client = access();
  const name = "BANK / wire / BANK-HIDDEN / USD";
  const items = [
    { externalId: "first", ledgerKey: "A-1" },
    { externalId: "second", ledgerKey: "A-2" },
    { externalId: undefined, ledgerKey: "A-3" },
  ].map((row) => ({ ...fixture.accounts.items[0], subaccount: "BANK-HIDDEN", name, ...row }));
  client.request.mockResolvedValue(reply({ ...fixture.accounts, items }));
  await panel("accounts", makeDesk(client));
  expect(screen.getByText("外部账户 first · 账本键 A-1")).toBeVisible();
  expect(screen.getByText("外部账户 无 · 账本键 A-3")).toBeVisible();
  click(/外部账户 second · 账本键 A-2/);
  expect(screen.getByText("A-2", { exact: true })).toBeVisible();
  expect(screen.getByText("second", { exact: true })).toBeVisible();
});
