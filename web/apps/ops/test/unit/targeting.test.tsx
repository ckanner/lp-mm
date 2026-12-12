import { type Page, pending } from "@lpmm/session/pending";
import { fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import sample from "../../../../test/fixtures/operations.json";
import extra from "../../../../test/fixtures/operations-new.json";
import registry from "../../../../test/fixtures/registry.json";
import { active, issuer } from "../../../../test/opsPolicy";
import { receipt } from "../../../../test/opsReceipts";
import { applied, grants, noRows, spread } from "../../../../test/policyExamples";
import { Customers } from "../../src/live/Customers";
import { Items } from "../../src/live/Items";
import Operations from "../../src/live/Operations";
import { Recipients } from "../../src/live/Recipients";
import { RegistryPanel } from "../../src/live/RegistryPanel";
import { registryLocation } from "../../src/live/registry";
import { transactions } from "../../src/live/transactions";
import { operator, policyContext, reply, supervisor } from "../operator";
import { receipt as accepted, access, bank, rights, venue } from "../registrySample";

afterEach(() => sessionStorage.clear());
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const click = (name: string | RegExp) => fireEvent.click(button(name));
const userClient = () => operator({ grants: ["USER_ADMIN"], accounts: issuer });
function hold(client: ReturnType<typeof operator>, page: Page, id = "previous") {
  pending(client.profile, "operations").reserve(id, page);
}
test("原号查回客户用户必须明选机构，第一行和旧版均不得替代该用户名", async () => {
  const client = userClient();
  hold(client, "users");
  client.request
    .mockResolvedValueOnce(reply(receipt("user", "previous")))
    .mockResolvedValueOnce(
      reply({
        ...active,
        items: [{ ...active.items[0], principal: "counter-example", party: "CP-022" }],
      }),
    )
    .mockResolvedValueOnce(
      reply({
        ...active,
        items: [{ ...active.items[0], principal: "not-client-01" }],
        nextCursor: "second",
      }),
    )
    .mockResolvedValueOnce(reply(active));
  render(<Operations access={client} />);
  click("查询原操作");
  expect(await screen.findByText(/已核实操作回执/)).toBeVisible();
  expect(screen.getByLabelText("客户机构")).toHaveValue("");
  expect(screen.getByText(/原用户名.*client-01/)).toBeVisible();
  expect(client.request).toHaveBeenCalledTimes(1);
  fireEvent.change(screen.getByLabelText("客户机构"), { target: { value: "CP-022" } });
  await screen.findByText("counter-example");
  expect(screen.queryByLabelText("使用状态")).toBeNull();
  fireEvent.change(screen.getByLabelText("客户机构"), { target: { value: "CP-011" } });
  await screen.findByText("not-client-01");
  expect(screen.queryByLabelText("使用状态")).toBeNull();
  expect(screen.getByText(/本页未包含原操作对象/)).toBeVisible();
  click("下一页");
  expect(await screen.findByLabelText("使用状态")).toHaveValue("enabled");
  expect(client.request.mock.calls.at(-1)?.[1]?.query?.get("cursor")).toBe("second");
  click("退出原号定位");
});
test("内部用户查回后不得把另一名员工展示成原操作对象", async () => {
  const client = operator({
    organization: "issuer",
    principal: "finance",
    grants: ["OPS_CONTEXT", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "STAFF_READ", "STAFF_ADMIN"],
  });
  hold(client, "staff", extra.staffChanged.operationId);
  client.request
    .mockResolvedValueOnce(reply(extra.context))
    .mockResolvedValueOnce(reply(extra.staffChanged))
    .mockResolvedValueOnce(
      reply({ ...extra.staff, items: [{ ...extra.staff.items[0], principal: "another" }] }),
    );
  render(<Operations access={client} />);
  click("查询原操作");
  await screen.findByRole("button", { name: /another/ });
  expect(screen.queryByLabelText("内部角色")).toBeNull();
  expect(screen.getByText(/本页未包含原操作对象/)).toHaveTextContent("analyst");
  click(/another/);
  expect(screen.getByLabelText("内部角色")).toBeVisible();
});
test("旧配置回执定位完整资源号，不回退到另一机构首行", async () => {
  const client = supervisor();
  hold(client, "parties");
  const row = sample.catalogue.items[0];
  client.request
    .mockResolvedValueOnce(reply(policyContext))
    .mockResolvedValueOnce(reply(receipt("change", "previous")))
    .mockResolvedValueOnce(
      reply({
        ...sample.catalogue,
        items: [
          {
            ...row,
            version: "1",
            displayName: "另一机构",
            resourceId: "CREDIT_LIMIT-aaaaaaaaaaaaaaaaaaaaaaaa",
          },
        ],
        audit: [],
        nextCursor: "continue",
      }),
    )
    .mockResolvedValueOnce(reply(sample.catalogue));
  render(<Operations access={client} />);
  click("查询原操作");
  await screen.findByRole("button", { name: /另一机构/ });
  expect(screen.getByText(/本页未包含原操作对象/)).toHaveTextContent(sample.change.resourceId);
  expect(screen.queryByRole("heading", { name: "另一机构" })).toBeNull();
  click("下一页");
  await screen.findByRole("heading", { name: "远岸贸易" });
});
test("内部人员原授权、目录范围或申请类别不再匹配时留原号，禁止跨权查询", async () => {
  const signal = new AbortController().signal;
  for (const page of [
    "users",
    "staff",
    "externals",
    "dictionaries",
    "accounts",
    "recipients",
    "prices",
    "settings",
    "pairs",
    "parties",
    "positions",
    "risk",
    "rules",
  ] as const) {
    const client = operator({ grants: [] });
    hold(client, page);
    expect(() => transactions(client).inspect(signal)).toThrow("原操作授权已失效");
    expect(client.request).not.toHaveBeenCalled();
    expect(transactions(client).current()?.page).toBe(page);
    sessionStorage.clear();
  }
  const client = access(rights.filter((g) => g !== "EXTERNAL_MANAGE"));
  hold(client, "externals");
  client.request
    .mockResolvedValueOnce(reply(accepted("externals", "EXTERNAL_MANAGE", bank.id, "previous")))
    .mockResolvedValueOnce(reply(accepted("externals", "BANK_REVEAL", bank.id, "previous")));
  const service = transactions(client);
  expect((await service.inspect(signal)).kind).toBe("unknown");
  expect(await service.inspect(signal)).toMatchObject({
    kind: "saved",
    resource: bank.id,
    pin: { id: bank.id, version: "1" },
  });
  const lost = supervisor(["CONFIG_READ"]);
  hold(lost, "parties");
  lost.request.mockResolvedValueOnce(reply(receipt("change", "previous")));
  expect((await transactions(lost).inspect(signal)).kind).toBe("unknown");
});
test("客户原机构被撤权不改选别家，过时或未提供版本的详情拒绝开放", () => {
  const client = userClient();
  const open = vi.fn();
  const panel = render(
    <Customers desk={{ target: "removed", access: client, submit: vi.fn(), open }} />,
  );
  expect(screen.getByText(/原机构已不可用/)).toBeVisible();
  expect(client.request).not.toHaveBeenCalled();
  fireEvent.change(screen.getByLabelText("客户机构"), { target: { value: "CP-022" } });
  expect(open).toHaveBeenCalledWith("users", "CP-022");
  panel.unmount();
  for (const row of [{ id: "original", version: "9" }, { id: "original" }]) {
    const view = render(
      <Items
        rows={[row]}
        title="已核实"
        initial="original"
        pin={{ id: "original", version: "10" }}
        summary={(x) => x.id}
      >
        {() => <button type="button">编辑</button>}
      </Items>,
    );
    expect(screen.getByText(/读取版本早于回执/)).toBeVisible();
    expect(screen.queryByRole("button", { name: "编辑" })).toBeNull();
    view.unmount();
  }
});
test("目录复合键锚定首个类型和最后一个币种，原号查回仅按真实键读取", async () => {
  expect(registryLocation("dictionaries", "VENUE:HK:branch")).toEqual({
    id: "HK:branch",
    kind: "VENUE",
    currency: "",
  });
  expect(registryLocation("accounts", "book:first/USD:USD")).toEqual({
    id: "book:first/USD",
    kind: "",
    currency: "USD",
  });
  expect(registryLocation("externals", "bank")).toEqual({ id: "bank", kind: "", currency: "" });
  for (const key of ["xx:USD", "VENUE:!", "VENUEX"])
    expect(() => registryLocation("dictionaries", key)).toThrow();
  for (const key of ["USD", "A!:USD", "A:xx"])
    expect(() => registryLocation("accounts", key)).toThrow();
  expect(() => registryLocation("externals", "12345678")).toThrow();
  const client = access();
  hold(client, "dictionaries");
  const row = registry.dictionaries.items.find((x) => x.code === "JPY");
  client.request
    .mockResolvedValueOnce(reply(extra.context))
    .mockResolvedValueOnce(
      reply(accepted("dictionaries", "DICTIONARY_MANAGE", "CURRENCY:JPY", "previous", "2")),
    )
    .mockResolvedValueOnce(reply({ ...registry.dictionaries, items: [row] }));
  render(<Operations access={client} />);
  click("查询原操作");
  await screen.findByText(/读取版本早于回执/);
  expect(screen.queryByLabelText("新显示名")).toBeNull();
  expect(client.request.mock.calls.at(-1)?.[1]?.query?.toString()).toBe(
    "id=JPY&kind=CURRENCY&limit=50",
  );
});
test("外部账户未指定编号时只列准确场所或开户币种，不按相似显示名自动编辑", async () => {
  for (const scope of [
    { code: "ACCOUNT_BINDING", venue: "spot", match: "v", exclude: "b" },
    { code: "FIAT_BANK", currency: "EUR", match: "b", exclude: "v" },
    { code: "FIAT_BANK", currency: "USD", match: "b", exclude: "v" },
    { code: "FIAT_BANK", currency: "BTC", match: "", exclude: "v" },
    { code: "ACCOUNT_BINDING", venue: "Regional", match: "", exclude: "b" },
  ] as const) {
    const client = access();
    client.request.mockResolvedValueOnce(
      reply(
        scope.code === "FIAT_BANK" ? { ...registry.externals, items: [bank] } : registry.externals,
      ),
    );
    const view = render(
      <RegistryPanel
        page="externals"
        desk={{
          access: client,
          open: vi.fn(),
          submit: vi.fn(),
          target: "",
          origin: {
            via: "checkup",
            scope: { ...scope, asOf: registry.externals.asOf },
            label: "场所",
            returnTarget: "",
          },
        }}
      />,
    );
    await screen.findByText(/诊断未指定账户编号/);
    expect(screen.queryByText("外部账户编号")).toBeNull();
    expect(screen.queryByText(new RegExp("· " + scope.exclude + "$"))).toBeNull();
    if (scope.match) {
      expect(screen.getByText(/请核实完整编号后/)).toBeVisible();
      fireEvent.click(screen.getByText(new RegExp("· " + scope.match + "$")));
      expect(screen.getByText("外部账户编号")).toBeVisible();
      expect(screen.queryByLabelText("账户操作")).toBeNull();
      expect(screen.queryByLabelText("操作原因")).toBeNull();
    } else expect(screen.getByText(/暂无可见的外部账户/)).toBeVisible();
    view.unmount();
  }
});
test("从体检进入白名单，新增锁定原客户，原号定位可显式退出", async () => {
  const client = access([...rights, "BENEFICIARY_READ", "RECIPIENT_MANAGE"]);
  const open = vi.fn();
  const desk = { access: client, submit: vi.fn(), open, target: "" };
  client.request
    .mockResolvedValueOnce(reply(registry.recipients))
    .mockResolvedValueOnce(reply(registry.dictionaries))
    .mockResolvedValueOnce(reply(registry.recipients));
  const pane = render(
    <Recipients
      desk={{
        ...desk,
        origin: { via: "checkup", party: "client", label: "原客户", returnTarget: "RED" },
      }}
    />,
  );
  await screen.findByText(/请核实完整编号后/);
  expect(screen.getByLabelText("客户机构编号")).toHaveAttribute("readonly");
  click("新增收款方");
  expect(await screen.findByText(/本次收款方归属.*client/)).toBeVisible();
  expect(screen.queryByLabelText("收款方归属")).toBeNull();
  pane.unmount();
  const id = registry.recipients.items[0]?.id;
  if (!id) throw Error();
  render(<Recipients desk={{ ...desk, target: id }} />);
  await screen.findByText("•••• 1234");
  expect(client.request.mock.calls.at(-1)?.[1]?.query?.get("id")).toBe(id);
  click(/清除限定编号/);
  expect(open).toHaveBeenCalledWith("recipients");
});
test("场所跳外部户时同时核对编号、账户别名、提供方、类型、版本和时点", async () => {
  const ref = {
    externalId: venue.id,
    account: venue.accountAlias,
    kind: venue.kind,
    venue: venue.provider,
    version: venue.version,
    asOf: registry.externals.asOf.replace("Z", "123Z"),
  };
  for (const patch of [
    {},
    { externalId: "other" },
    { account: "another" },
    { venue: "other" },
    { kind: "BANK" },
    { version: "9" },
    { asOf: "2099-01-01T00:00:00.000123Z" },
  ]) {
    const client = access();
    client.request.mockResolvedValueOnce(reply({ ...registry.externals, items: [venue] }));
    const pane = render(
      <RegistryPanel
        page="externals"
        desk={{
          access: client,
          target: venue.id,
          open: vi.fn(),
          submit: vi.fn(),
          origin: {
            via: "venues",
            label: "场所",
            returnTarget: "",
            venueRef: { ...ref, ...patch },
          },
        }}
      />,
    );
    if (!Object.keys(patch).length) {
      expect(await screen.findByText("外部账户编号")).toBeVisible();
    } else {
      await screen.findByText(/未取得可核实的记录/);
      expect(screen.queryByText("外部账户编号")).toBeNull();
    }
    pane.unmount();
  }
});
test("法币体检无准确银行户时新增不预填无关场所", async () => {
  const client = access();
  client.request
    .mockResolvedValueOnce(reply({ ...registry.externals, items: [] }))
    .mockResolvedValueOnce(reply(registry.dictionaries));
  render(
    <RegistryPanel
      page="externals"
      desk={{
        access: client,
        target: "",
        open: vi.fn(),
        submit: vi.fn(),
        origin: {
          via: "checkup",
          label: "法币",
          returnTarget: "RED",
          scope: { code: "FIAT_BANK", currency: "EUR", asOf: registry.externals.asOf },
        },
      }}
    />,
  );
  await screen.findByText(/诊断未指定账户编号/);
  click("新增外部账户");
  expect(await screen.findByLabelText("外部账户类型")).toHaveValue("BANK");
});
test("规则原号回查同时受负责人、动作和该资源权限限制，不得释放未核实的记录", async () => {
  const signal = new AbortController().signal;
  for (const kind of ["resume", "restore", "rule"] as const) {
    const stored = applied(kind, "previous");
    for (const grant of kind === "resume"
      ? [stored.audit.kind]
      : [stored.audit.kind, stored.audit.resourceId]) {
      const client = supervisor(grants.filter((g) => g !== grant));
      // Remove a category added by the test factory as well as explicit resource grants.
      const denied = operator({
        ...client.profile,
        grants: client.profile.grants.filter((g) => g !== grant),
      });
      hold(denied, "rules");
      denied.request.mockResolvedValueOnce(reply(stored));
      expect((await transactions(denied).inspect(signal)).kind).toBe("unknown");
      expect(transactions(denied).current()?.operationId).toBe("previous");
      const restored = supervisor(grants);
      restored.request.mockResolvedValueOnce(reply(stored));
      expect(await transactions(restored).inspect(signal)).toMatchObject({
        kind: "saved",
        resource: stored.audit.resourceId,
      });
    }
  }
});
test("配置和规则查回只接受该资源的回执版本或更新内容，旧值必须重新读取", async () => {
  for (const page of ["parties", "rules"] as const) {
    const rules = page === "rules";
    const client = rules ? supervisor(grants) : supervisor();
    const readBack = rules ? applied("rule", "previous") : receipt("change", "previous");
    const current = rules ? { ...spread, version: "2", value: "20" } : sample.catalogue.items[0];
    const data = rules ? noRows : sample.catalogue;
    hold(client, page);
    client.request
      .mockResolvedValueOnce(reply(policyContext))
      .mockResolvedValueOnce(reply(readBack))
      .mockResolvedValueOnce(reply({ ...data, items: [{ ...current, version: "1" }] }))
      .mockResolvedValueOnce(reply({ ...data, items: [current] }));
    const pane = render(<Operations access={client} />);
    click("查询原操作");
    expect(await screen.findByText(/未取得可核实的记录/)).toBeVisible();
    const label = rules ? /基准点差/ : /远岸贸易/;
    expect(screen.queryByRole("button", { name: label })).toBeNull();
    click("重新查询");
    expect(await screen.findByRole("button", { name: label })).toBeVisible();
    pane.unmount();
  }
});
