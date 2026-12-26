import { businessTime } from "@lpmm/ui/BusinessTime";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import { menu, pages } from "../../src/live/navigation";
import Operations from "../../src/live/Operations";
import { WalletCustomers } from "../../src/live/WalletCustomers";
import { walletQuery } from "../../src/live/WalletFilter";
import { operator } from "../operator";
import {
  button,
  click,
  desk,
  enter,
  first,
  problem,
  reader,
  reply,
  reviewer,
  sample,
  serve,
} from "../walletSample";

afterEach(() => {
  sessionStorage.clear();
  localStorage.clear();
});
const list = "GET /wallet/customers",
  detail = `GET /wallet/applications/${first}`;

test("名单与恢复申请只向只读岗位的名单授权和合规岗位开放，其余岗位没有入口", () => {
  const wallet = (access: Parameters<typeof menu>[0]) =>
    menu(access)
      .map((row) => row.tool)
      .filter((tool) => tool.startsWith("wallet"));
  const both = ["walletCustomers", "walletRecoveries"];
  expect(wallet(reader())).toEqual(both);
  expect(wallet(reviewer())).toEqual(both);
  expect(wallet(operator({ grants: ["WALLET_CUSTOMER_READ"] }))).toEqual(both);
  expect(wallet(operator({ role: "ops-reader", grants: ["WALLET_COMPLIANCE"] }))).toEqual([]);
  expect(wallet(operator())).toEqual([]);
  expect(wallet(operator({ role: "dealer", grants: ["WALLET_CUSTOMER_READ"] }))).toEqual([]);
  expect(pages.walletCustomers.group).toBe("wallet");
});

test("没有授权时页面说明原因且不发请求，只读岗位看得到名单但没有打开按钮", async () => {
  const nobody = operator({ grants: [] });
  const { unmount } = render(<WalletCustomers desk={desk(nobody)} />);
  expect(screen.getByRole("alert")).toHaveTextContent("没有查看钱包客户的权限");
  expect(nobody.request).not.toHaveBeenCalled();
  unmount();
  const client = serve(reader(), { [list]: () => reply(sample.customers) });
  render(<WalletCustomers desk={desk(client, { target: first })} />);
  expect(await screen.findByText("J*** R***")).toBeVisible();
  expect(screen.getByText(/需要钱包合规权限/)).toBeVisible();
  expect(screen.queryByRole("button", { name: /打开申请/ })).toBeNull();
  expect(client.request).toHaveBeenCalledTimes(1);
});

test("名单逐项显示打码资料，未提交、已存草稿、不可读、没有余额与零余额互不混淆", async () => {
  const [a, b, c, draft] = sample.customers.items;
  const items = [
    a,
    { ...b, balance: "0" },
    c,
    { ...a, uid: "U4", name: "", country: "" },
    { ...a, uid: "U5", name: "", content: "LOCKED" },
    draft,
  ];
  const client = serve(reviewer(), {
    [list]: () => reply({ ...sample.customers, items, nextCursor: "" }),
  });
  render(<WalletCustomers desk={desk(client)} />);
  await screen.findByText("J*** R***");
  const rows = screen.getAllByRole("listitem").map((row) => row.textContent);
  expect(rows[0]).toContain("状态待初审");
  expect(rows[0]).toContain("可用余额—");
  expect(rows[1]).toContain("可用余额0 USD");
  expect(rows[1]).toContain("类型企业");
  expect(rows[2]).toContain("未提交资料");
  expect(rows[2]).toContain("类型—");
  expect(rows[3]).toContain("未填写姓名");
  expect(rows[3]).toContain("国家或地区—");
  expect(rows[4]).toContain("资料暂不可读");
  // A draft has its number and its kind, and nobody can read it.
  expect(rows[5]).toContain("已保存草稿，未提交");
  expect(rows[5]).toContain("申请 SYNTHETICAPPLICATION000004");
  expect(rows[5]).toContain("状态未提交");
  expect(rows[5]).toContain("类型企业");
  // Nothing was submitted, so there is nothing to open.
  expect(screen.getAllByRole("button", { name: /打开申请/ })).toHaveLength(4);
});

test("名单加载中、为空、读取失败各有明确提示，失败可重试", async () => {
  let turn = 0;
  const client = serve(reviewer(), {
    [list]: () => (turn++ ? reply({ ...sample.customers, items: [] }) : problem(500, "INTERNAL")),
  });
  render(<WalletCustomers desk={desk(client)} />);
  expect(screen.getByText("正在读取授权记录…")).toBeVisible();
  expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实的记录");
  click("重新查询");
  expect(await screen.findByText(/当前条件下没有客户/)).toBeVisible();
});

test("筛选按状态、类型、完整编号与业务时区送出，无效时不能查询", async () => {
  const queries: string[] = [];
  const client = serve(reviewer(), {
    [list]: (_, query) => {
      queries.push(query);
      const [row] = sample.customers.items;
      return reply({ ...sample.customers, items: query.includes("status") ? [row] : [] });
    },
  });
  render(<WalletCustomers desk={desk(client)} />);
  await screen.findByText(/当前条件下没有客户/);
  enter("状态", "PENDING");
  enter("类型", "INDIVIDUAL");
  expect(screen.getByText(/筛选已更改/)).toBeVisible();
  enter("客户 UID 或申请编号", "张三");
  expect(button("查询")).toBeDisabled();
  fireEvent.submit(button("查询").closest("form") as HTMLFormElement);
  expect(screen.getByRole("alert")).toHaveTextContent("请核对编号和起止时间");
  enter("客户 UID 或申请编号", ` ${first} `);
  enter("起始时间（包含）", "2026-12-20T08:00");
  enter("结束时间（不含）", "2026-12-20T09:00");
  click("查询");
  await screen.findByText("J*** R***");
  expect(queries).toEqual([
    "limit=50",
    `status=PENDING&kind=INDIVIDUAL&search=${first}&from=2026-12-20T08%3A00%3A00.000Z&until=2026-12-20T09%3A00%3A00.000Z&limit=50`,
  ]);
  click("清空筛选");
  await screen.findByText(/当前条件下没有客户/);
  expect(screen.getByLabelText("状态")).toHaveValue("");
});

test("起止颠倒、不存在的时刻与服务端答错状态的名单都不采用", async () => {
  const clock = businessTime("Asia/Shanghai");
  const form = { status: "", kind: "", search: "", from: "", until: "" };
  expect(walletQuery(form, clock)).toEqual({});
  expect(walletQuery({ ...form, from: "2026-12-20T08:00" }, clock)).toEqual({
    from: "2026-12-20T00:00:00.000Z",
  });
  const day = { from: "2026-12-20T08:00", until: "2026-12-20T08:00" };
  expect(walletQuery({ ...form, ...day }, clock)).toBeUndefined();
  const gap = { ...form, from: "2026-03-08T02:30" };
  expect(walletQuery(gap, businessTime("America/New_York"))).toBeUndefined();
  for (const [field, value] of [
    ["状态", "APPROVED"],
    ["类型", "BUSINESS"],
  ] as const) {
    let turn = 0;
    const client = serve(reviewer(), {
      [list]: () =>
        reply({ ...sample.customers, items: turn++ ? sample.customers.items.slice(0, 1) : [] }),
    });
    const { unmount } = render(<WalletCustomers desk={desk(client)} />);
    await screen.findByText(/当前条件下没有客户/);
    enter(field, value);
    click("查询");
    expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实的记录");
    unmount();
  }
});

test("翻页后打开申请再返回，页码与筛选不变，焦点回到原按钮", async () => {
  const next = { ...sample.customers.items[0], uid: "NEXT", applicationId: first };
  const client = serve(reviewer(), {
    [list]: (_, query) =>
      query.includes("cursor=")
        ? reply({ ...sample.customers, items: [next] })
        : reply({ ...sample.customers, items: [sample.customers.items[1]], nextCursor: "c1" }),
    [detail]: () => reply(sample.application),
  });
  render(<WalletCustomers desk={desk(client)} />);
  fireEvent.click(await screen.findByRole("button", { name: "下一页" }));
  await screen.findByText("NEXT");
  click(`打开申请 ${first}`);
  const title = screen.getByRole("heading", { name: `申请 ${first}` });
  expect(title).toHaveFocus();
  expect(screen.queryByText("NEXT")).not.toBeVisible();
  await screen.findByText("J***");
  click("返回名单");
  expect(screen.getByText("NEXT")).toBeVisible();
  expect(screen.getByText("第 2 页")).toBeVisible();
  expect(button(`打开申请 ${first}`)).toHaveFocus();
  expect(client.request).toHaveBeenCalledTimes(3);
});

test("跨页出现同一客户时停用旧页并从首页重读", async () => {
  const client = serve(reviewer(), {
    [list]: () => reply({ ...sample.customers, nextCursor: "c1" }),
  });
  render(<WalletCustomers desk={desk(client)} />);
  fireEvent.click(await screen.findByRole("button", { name: "下一页" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实的记录");
  click("重读首页");
  expect(await screen.findByText("J*** R***")).toBeVisible();
});

test("筛选只留在本次登录的内存里，换人登录从空白筛选开始", async () => {
  const answer = { [list]: () => reply({ ...sample.customers, items: [] }) };
  const mine = serve(reviewer(), answer);
  const { unmount } = render(<WalletCustomers desk={desk(mine)} />);
  await screen.findByText(/当前条件下没有客户/);
  enter("状态", "REJECTED");
  click("查询");
  await screen.findByText(/当前条件下没有客户/);
  unmount();
  const again = render(<WalletCustomers desk={desk(mine)} />);
  expect(screen.getByLabelText("状态")).toHaveValue("REJECTED");
  again.unmount();
  render(<WalletCustomers desk={desk(serve(reviewer("compliance-c"), answer))} />);
  expect(screen.getByLabelText("状态")).toHaveValue("");
  await waitFor(() => expect(sessionStorage.length + localStorage.length).toBe(0));
});

test("合规人员从菜单进入钱包客户，页面标题与说明一致", async () => {
  const client = serve(reviewer(), { [list]: () => reply(sample.customers) });
  render(<Operations access={client} />);
  expect(await screen.findByText("J*** R***")).toBeVisible();
  expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("钱包客户");
  expect(screen.getByText("钱包合规", { selector: "legend" })).toBeVisible();
});
