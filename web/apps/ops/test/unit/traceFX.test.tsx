import { fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test, vi } from "vitest";
import { wide } from "../../../../test/opsBusiness";
import { executionKey, fxTrace, spotReview } from "../../../../test/traceFX";
import { longFill } from "../../../../test/traceReferences";
import { Workbench } from "../../src/live/Workbench";
import { operator, reply } from "../operator";

function show(access: ReturnType<typeof operator>, target = executionKey) {
  const desk = { access, target, open: vi.fn(), submit: vi.fn() };
  const view = render(<Workbench active={{ tool: "trace" }} desk={desk} />);
  return { desk, ...view };
}

const fx = () => screen.getByRole("region", { name: "交易腿 L-2088-FX" });
const spot = () => screen.getByRole("region", { name: "交易腿 L-2088-SPOT" });
const waitForOrder = () => screen.findByRole("heading", { name: /客户订单.*O2088/ });

test("外汇与现货同页只允许现货跳核查，身份不影响已获授权的只读入口", async () => {
  const user = userEvent.setup();
  for (const role of ["operator", "ops-reader"] as const) {
    const access = operator({ role });
    access.request.mockResolvedValueOnce(reply(fxTrace())).mockResolvedValueOnce(reply(spotReview));
    const { desk, unmount, rerender } = show(access, longFill);
    await waitForOrder();
    expect(spot()).toHaveTextContent(longFill);
    expect(fx()).toHaveTextContent("H-8002");
    expect(screen.getAllByRole("button", { name: /核查外单/ })).toHaveLength(1);
    const link = screen.getByRole("button", { name: "核查外单 H-7016" });
    link.focus();
    await user.keyboard("{Enter}");
    expect(desk.open.mock.calls).toEqual([["review", "H-7016"]]);
    rerender(<Workbench active={{ tool: "review" }} desk={{ ...desk, target: "H-7016" }} />);
    await screen.findByRole("region", { name: "外单核查详情" });
    expect(screen.queryByLabelText("场所凭据编号") !== null).toBe(role === "operator");
    expect(access.request.mock.calls.map(([path]) => path)).toEqual([
      "/traces",
      "/external-orders/H-7016/review",
    ]);
    expect(access.request.mock.calls[0]?.[1]?.query?.get("reference")).toBe(longFill);
    expect(desk.submit).not.toHaveBeenCalled();
    unmount();
  }
});

test("客户腿与净仓分列，重查待核实仍保留原成交、费用分录和未决占用", async () => {
  const access = operator();
  access.request
    .mockResolvedValueOnce(reply(fxTrace()))
    .mockResolvedValueOnce(reply(fxTrace(true)));
  const { container } = show(access);
  await waitForOrder();
  expect(screen.getByText(/交易腿对应的持仓版本/)).toHaveTextContent(
    /多笔客户订单.*分录.*整笔对冲.*保留占用/,
  );
  expect(container.querySelector(".ops-value strong")?.textContent).toBe("600 EUR");
  expect(fx()).toHaveTextContent(/600 EUR.*1\.119 USD/);
  expect(screen.getByRole("heading", { name: "关联凭证索引" })).toBeVisible();
  expect(fx()).toHaveTextContent(/净仓外单.*H-8002/);
  expect(fx()).toHaveTextContent("执行中");
  expect(spot()).toHaveTextContent("回报待核实");
  expect(spot()).not.toHaveTextContent("回报中断");
  expect(executionKey).toHaveLength(57);
  for (let i = 0; i < 2; i++) {
    if (i) {
      fireEvent.click(screen.getByRole("button", { name: "刷新链路" }));
      await within(fx()).findByText("回报待核实");
      expect(fx()).toHaveTextContent("12:59:55.000 UTC");
    }
    const details = within(fx());
    for (const [label, amount] of [
      ["委托卖出", "1,000 EUR"],
      ["已确认", "400 EUR"],
      ["未决占用", "600 EUR"],
    ] as const) {
      expect(details.getByText(label).nextElementSibling?.textContent).toBe(amount);
    }
    expect(fx().querySelectorAll(".ops-fill")).toHaveLength(1);
    expect(fx().querySelector("mark")?.textContent).toBe(executionKey);
    expect(fx().querySelector(".ops-fill")).toHaveTextContent(/400 EUR.*1\.119 USD/);
    expect(container.querySelectorAll(".ops-journal")).toHaveLength(7);
    const fee = screen.getByText(/J-102-5/).closest("details");
    expect(fee).toHaveTextContent(executionKey);
    expect(fee).toHaveTextContent("0.04 USD");
    expect(fee).toHaveTextContent(/借方expense.*贷方position/);
    expect(screen.getByText(/V-102/).parentElement).toHaveTextContent("400 EUR");
    expect(screen.queryByRole("button", { name: "核查外单 H-8002" })).toBeNull();
  }
  expect(
    access.request.mock.calls.map(([path, options]) => [
      path,
      options?.query?.get("reference"),
      options?.body,
    ]),
  ).toEqual(Array(2).fill(["/traces", executionKey, undefined]));
});

test("拒绝与撤余共用终止状态，首份回报尚未到达时不推断断开或释放", async () => {
  for (const [state, confirmed, held, status] of [
    ["CANCELLED", "0", "0", "已终止（拒绝或撤余）"],
    ["CANCELLED", "400", "0", "已终止（拒绝或撤余）"],
    ["UNVERIFIED", "0", "1000", "回报待核实"],
  ] as const) {
    const data = fxTrace();
    const entry = confirmed !== "0";
    const access = operator();
    access.request.mockResolvedValueOnce(
      reply({
        ...data,
        legs: data.legs.map((leg) =>
          leg.type !== "FX"
            ? leg
            : {
                ...leg,
                external: leg.external.map((order) => ({
                  ...order,
                  state,
                  held,
                  confirmed,
                  lastEvent: state === "UNVERIFIED" ? null : order.lastEvent,
                  fills: entry ? order.fills : [],
                })),
              },
        ),
        entries: data.entries.filter(({ source }) => entry || source !== executionKey),
        evidence: data.evidence.filter(({ source }) => entry || source !== executionKey),
      }),
    );
    const view = show(access, "H-8002");
    await waitForOrder();
    expect(fx()).toHaveTextContent(status);
    expect(fx()).not.toHaveTextContent(/撤余确认|回报中断|放行/);
    expect(fx().querySelectorAll(".ops-fill")).toHaveLength(entry ? 1 : 0);
    expect(within(fx()).getByText("未决占用").nextElementSibling?.textContent).toBe(
      state === "UNVERIFIED" ? "1,000 EUR" : "0 EUR",
    );
    if (state === "UNVERIFIED") expect(fx()).toHaveTextContent("最后事件未知");
    view.unmount();
  }
});

test("仅外汇成交的数字 FIX 标识是本机回报索引，空值、相似串和现货同形凭据不混用", async () => {
  const access = operator();
  const scoped = { ...fxTrace(), entries: [] };
  access.request.mockResolvedValueOnce(reply(scoped));
  const { unmount } = show(access);
  await waitForOrder();
  expect(fx()).toHaveTextContent(/本机回报索引 FIX-41.*不能代替经纪商原始凭证/);
  expect(spot()).not.toHaveTextContent(/本机回报索引|FIX-81/);
  expect(screen.queryByText(/FIX-41/, { selector: ".ops-evidence *" })).toBeNull();
  unmount();

  for (const proof of ["", "FIX-", "FIX-7A", "A-FIX-7", "V-88"]) {
    access.request.mockResolvedValueOnce(reply(fxTrace(false, proof)));
    const view = show(access);
    await waitForOrder();
    expect(fx()).toHaveTextContent(executionKey);
    expect(fx()).not.toHaveTextContent("本机回报索引");
    view.unmount();
  }
});

test("外单与现金读取分别裁剪，隐藏时不暗示外单存在，越权回报整份拒绝", async () => {
  const data = fxTrace();
  const cash = operator({ grants: [...wide, "RISK_READ", "CASH_READ"] });
  cash.request
    .mockResolvedValueOnce(
      reply({
        ...data,
        legs: data.legs.map((leg) => ({ ...leg, external: [] })),
        entries: data.entries.slice(0, 2),
        evidence: [],
      }),
    )
    .mockResolvedValueOnce(reply(data));
  const view = show(cash, data.orderId);
  await waitForOrder();
  expect(fx()).toHaveTextContent("尚无可见的关联外单");
  expect(view.container).toHaveTextContent("J-101");
  expect(view.container).not.toHaveTextContent(/净仓外单|本机回报索引|H-8002|J-102/);
  expect(screen.queryByText(/交易腿对应的持仓版本/)).toBeNull();
  expect(screen.queryByRole("button", { name: /核查外单/ })).toBeNull();
  view.unmount();

  const blocked = show(cash, data.orderId);
  await screen.findByText(/读取失败/);
  expect(blocked.container).not.toHaveTextContent(/FIX-41|H-8002|客户订单/);
  blocked.unmount();

  const external = operator({ grants: [...wide, "RISK_READ", "EXTERNAL_READ"] });
  external.request
    .mockResolvedValueOnce(reply({ ...data, entries: [] }))
    .mockResolvedValueOnce(reply(data));
  const allowed = show(external);
  await waitForOrder();
  expect(allowed.container).toHaveTextContent("FIX-41");
  expect(allowed.container).toHaveTextContent("V-102");
  expect(allowed.container).toHaveTextContent("尚无可见的入账分录");
  expect(allowed.container).not.toHaveTextContent("J-102");
  allowed.unmount();
  const leak = show(external);
  await screen.findByText(/读取失败/);
  expect(leak.container).not.toHaveTextContent(/J-102|客户订单/);
});
