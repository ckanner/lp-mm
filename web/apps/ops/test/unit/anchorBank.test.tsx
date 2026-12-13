import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { expect, test, vi } from "vitest";
import { bank, banks, grants, other, report } from "../../../../test/anchorExamples";
import findings from "../../../../test/fixtures/checkup-anchors.json";
import sample from "../../../../test/fixtures/operations.json";
import business from "../../../../test/fixtures/operations-new.json";
import Operations from "../../src/live/Operations";
import { RegistryPanel } from "../../src/live/RegistryPanel";
import { operator, reply } from "../operator";

const button = (name: string | RegExp) => screen.getByRole("button", { name });
const press = (name: string | RegExp) => fireEvent.click(button(name));
const add = () => screen.queryByRole("button", { name: "新增外部账户" });
const manager = (write = true) =>
  operator({
    organization: "issuer",
    accounts: [],
    grants: ["OPS_CONTEXT", ...grants, ...(write ? ["EXTERNAL_MANAGE"] : []), "BANK_REVEAL"],
  });
const desk = (access: ReturnType<typeof manager>) => ({
  access,
  target: "",
  open: vi.fn(),
  submit: vi.fn(),
  origin: {
    via: "checkup" as const,
    scope: { code: "FIAT_BANK" as const, currency: "USD", asOf: findings.bank.asOf },
    label: findings.bank.description,
    returnTarget: "RED",
  },
});
test("批准版未覆盖已有银行户时按币种定位，筛选不引导重复开户，返回还原红项", async () => {
  const access = manager();
  const calls: string[] = [];
  access.request.mockImplementation(async (path, options) => {
    if (path === "/context") return reply(business.context);
    if (path === "/catalogue") return reply({ ...sample.catalogue, items: [] });
    if (path === "/checkup") return reply(report("bank"));
    calls.push(`${path}?${options?.query}`);
    return reply(calls.length === 1 ? banks : { ...banks, items: [] });
  });
  render(<Operations access={access} />);
  fireEvent.click(await screen.findByRole("button", { name: "体检结果" }));
  fireEvent.click(await screen.findByRole("button", { name: "红项" }));
  const launch = /前往外部账户，当前已有同币种银行户/;
  press(launch);
  expect(add()).toBeNull();
  expect(await screen.findByText(/核实报价批准版.*无需重复开户/)).toBeVisible();
  expect(screen.getByText(/来自体检结果.*报价批准版尚未覆盖该法币.*币种 USD/)).toBeVisible();
  expect(screen.queryByText(/USD only in name/)).toBeNull();
  expect(screen.queryByText("外部账户编号")).toBeNull();
  const kind = screen.getByLabelText("类别");
  expect(kind).toHaveValue("BANK");
  expect(kind.querySelectorAll("option")).toHaveLength(1);
  expect(add()).toBeNull();
  press(/Regional/);
  expect(screen.getByText("外部账户编号")).toBeVisible();
  expect(screen.queryByLabelText("账户操作")).toBeNull();
  expect(screen.queryByLabelText("操作原因")).toBeNull();
  fireEvent.change(screen.getByLabelText("状态"), { target: { value: "DISABLED" } });
  expect(screen.queryByText("外部账户编号")).toBeNull();
  press("查询目录");
  await screen.findByText(/暂无可见的外部账户/);
  expect(add()).toBeNull();
  fireEvent.change(screen.getByLabelText("状态"), { target: { value: "" } });
  fireEvent.change(screen.getByLabelText("编号或名称"), { target: { value: "west" } });
  press("查询目录");
  await screen.findByText(/暂无可见的外部账户/);
  expect(add()).toBeNull();
  fireEvent.change(screen.getByLabelText("查找方式"), { target: { value: "id" } });
  fireEvent.change(screen.getByLabelText("外部账户编号"), { target: { value: "ref-2026-1213" } });
  press("查询目录");
  await screen.findByText(/暂无可见的外部账户/);
  expect(add()).toBeNull();
  expect(calls).toEqual([
    "/externals?kind=BANK&limit=10",
    "/externals?kind=BANK&status=DISABLED&limit=10",
    "/externals?kind=BANK&search=west&limit=10",
    "/externals?id=ref-2026-1213&kind=BANK&limit=10",
  ]);
  press("返回体检结果");
  await waitFor(() => expect(button(launch)).toHaveFocus());
  expect(button("红项")).toHaveAttribute("aria-pressed", "true");
  expect(access.request.mock.calls.every(([, init]) => !init?.body)).toBe(true);
});

test("银行定位拒绝过期目录，首尾任一单页无匹配均不足以建议开户", async () => {
  const access = manager();
  access.request
    .mockResolvedValueOnce(reply({ ...banks, asOf: "2026-12-13T05:21:12.248Z" }))
    .mockResolvedValueOnce(reply({ ...banks, items: [other], nextCursor: "more" }))
    .mockResolvedValueOnce(reply({ ...banks, items: [] }))
    .mockResolvedValueOnce(reply({ ...banks, items: [bank], nextCursor: "more" }));
  render(<RegistryPanel page="externals" desk={desk(access)} />);
  expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实");
  expect(screen.queryByText(/Regional/)).toBeNull();
  expect(add()).toBeNull();
  press("重新查询");
  await screen.findByText("第 1 页");
  expect(add()).toBeNull();
  press("下一页");
  await screen.findByText("第 2 页");
  expect(add()).toBeNull();
  press("上一页");
  await screen.findByText(/Regional/);
  expect(add()).toBeNull();
});

test("单页完整目录仅有其他币种时保留原银行新增权限", async () => {
  for (const writable of [false, true]) {
    const access = manager(writable);
    access.request.mockResolvedValueOnce(reply({ ...banks, items: [other] }));
    const view = render(<RegistryPanel page="externals" desk={desk(access)} />);
    await screen.findByText(/暂无可见的外部账户/);
    if (writable) expect(add()).toBeVisible();
    else expect(add()).toBeNull();
    view.unmount();
  }
});
