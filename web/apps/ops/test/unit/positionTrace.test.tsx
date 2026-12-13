import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test } from "vitest";
import { scopedTrace, wide } from "../../../../test/opsBusiness";
import {
  bothKeys,
  positionRisk,
  positionTrace,
  sameKeyTrace,
} from "../../../../test/positionTrace";
import Operations from "../../src/live/Operations";
import { operator, reply } from "../operator";

const rights = [...wide, "RISK_READ", "EXTERNAL_READ"];
const button = (name: string) => screen.getByRole("button", { name });
const links = () => screen.queryAllByRole("button", { name: /查看外单 |穿透 / });
const card = () => button("查看外单 H-8002");
const paths = (access: ReturnType<typeof operator>) =>
  access.request.mock.calls.map(([path, options]) => [path, options?.body]);

test("风险直达只认外单本身，刷新不接受同名成交，主动按同号改查才可展示另一单", async () => {
  const user = userEvent.setup();
  for (const label of ["查看外单 H-8002", "穿透 H-8002"]) {
    const access = operator({ grants: rights });
    access.request
      .mockResolvedValueOnce(reply(positionRisk("H-8002", "H-8002")))
      .mockResolvedValue(reply(sameKeyTrace));
    const view = render(<Operations access={access} />);
    await user.click(await screen.findByRole("button", { name: label }));
    for (let i = 0; i < 2; i++) {
      if (i) await user.click(button("刷新链路"));
      await screen.findByText(/未找到匹配的授权记录/);
      expect(view.container).not.toHaveTextContent(/O-2088|H-7016|V-418|客户订单/);
      expect(button("返回敞口")).toBeVisible();
    }
    const input = screen.getByRole("searchbox");
    expect(input).toHaveValue("H-8002");
    expect(input).toHaveAccessibleDescription(/仅按外单号.*查询链路.*所有编号/);
    input.focus();
    await user.keyboard("{Enter}");
    await screen.findByRole("heading", { name: /客户订单.*O-2088/ });
    expect(view.container.querySelector(".ops-fill mark")?.textContent).toBe("H-8002");
    expect(view.container).toHaveTextContent("H-7016");
    expect(input).not.toHaveAccessibleDescription(/仅按外单号/);
    expect(paths(access)).toEqual([
      ["/risk", undefined],
      ...Array(3).fill(["/traces/H-8002", undefined]),
    ]);
    view.unmount();
  }
});

test("同一链路里外单与成交重号，风险跳转和刷新都只定位外单，手动查询仍能定位成交", async () => {
  const user = userEvent.setup();
  const access = operator({ grants: rights });
  access.request
    .mockResolvedValueOnce(reply(positionRisk()))
    .mockResolvedValueOnce(reply({ ...bothKeys(), revision: "5" }))
    .mockResolvedValue(reply({ ...bothKeys(), revision: "6" }));
  const view = render(<Operations access={access} />);
  await user.click(await screen.findByRole("button", { name: "查看外单 H-8002" }));
  const fxOrder = () => view.container.querySelector(".ops-external .ops-heading mark");
  for (let i = 0; i < 2; i++) {
    if (i) await user.click(button("刷新链路"));
    await screen.findByText(i ? /修订 6$/ : /修订 5$/);
    expect(button("定位首个匹配项")).toBeVisible();
    expect(view.container.querySelectorAll("mark")).toHaveLength(1);
    expect(fxOrder()).toHaveTextContent("H-8002");
    expect(view.container.querySelector(".ops-fill mark")).toBeNull();
  }
  await user.click(button("查询链路"));
  await screen.findByRole("heading", { name: /客户订单.*O2088/ });
  expect(view.container.querySelector(".ops-fill mark")).toHaveTextContent("H-8002");
  expect(fxOrder()).toBeNull();
  expect(paths(access)).toEqual([
    ["/risk", undefined],
    ...Array(3).fill(["/traces/H-8002", undefined]),
  ]);
});

test("无告警也能从外汇持仓原号穿透，键盘返回后告警和持仓各指原号，余额与时点不变", async () => {
  const user = userEvent.setup();
  for (const role of ["ops-reader", "operator"] as const) {
    const access = operator({ role, grants: rights });
    access.request
      .mockResolvedValueOnce(reply(positionRisk()))
      .mockResolvedValueOnce(reply(positionTrace))
      .mockResolvedValueOnce(reply(positionRisk("H-8002", "H-8002")))
      .mockResolvedValueOnce(reply(positionTrace));
    const { unmount } = render(<Operations access={access} />);
    await screen.findByText("当前无告警记录");
    expect(card().closest(".position-card")).toHaveTextContent("EUR/USD");
    expect(links()).toHaveLength(1);
    expect(screen.getByText("在途卖出").nextElementSibling).toHaveTextContent("600 EUR");
    expect(screen.getByText("可新增卖出").nextElementSibling).toHaveTextContent("0 EUR");
    const balance = () => screen.getByRole("table", { name: "各币种头寸与保证金" }).textContent;
    const original = balance();
    expect(original).toContain("-400");
    card().focus();
    await user.keyboard("{Enter}");
    await screen.findByRole("heading", { name: /客户订单.*O2088/ });
    expect(screen.getByRole("searchbox")).toHaveValue("H-8002");
    expect(screen.getByRole("region", { name: "交易腿 L-2088-FX" })).toHaveTextContent("FIX-41");
    expect(screen.queryByRole("button", { name: "核查外单 H-8002" })).toBeNull();
    button("返回敞口").focus();
    await user.keyboard("{Enter}");
    const alert = await screen.findByRole("button", { name: "穿透 H-8002" });
    expect(card()).toBeVisible();
    expect(links()).toHaveLength(2);
    expect(balance()).toBe(original);
    expect(screen.getByText(/原到期/)).toHaveTextContent("12:59:00.000 UTC");
    fireEvent.click(screen.getByText("持仓、限额与损益"));
    expect(screen.getByText("状态开始").nextElementSibling).toHaveTextContent("12:59:01.000 UTC");
    expect(screen.getByText(/始于/)).toHaveTextContent("12:59:03.000 UTC");
    await user.click(alert);
    await screen.findByRole("heading", { name: /客户订单.*O2088/ });
    expect(paths(access)).toEqual([
      ["/risk", undefined],
      ["/traces/H-8002", undefined],
      ["/risk", undefined],
      ["/traces/H-8002", undefined],
    ]);
    unmount();
  }
});

test("无详情权限时保留只读编号和授权的普通订单查询，撤权后的晚到外单不能回显", async () => {
  const active = operator({ grants: rights });
  let finish!: (data: ReturnType<typeof reply>) => void;
  const delayed = new Promise<ReturnType<typeof reply>>((resolve) => {
    finish = resolve;
  });
  active.request.mockResolvedValueOnce(reply(positionRisk())).mockReturnValueOnce(delayed);
  const view = render(<Operations access={active} />);
  await screen.findByText("当前无告警记录");
  fireEvent.click(card());
  const signal = active.request.mock.calls.at(-1)?.[1]?.signal;
  expect(signal?.aborted).toBe(false);
  const limited = operator({ authorizationVersion: "4", grants: [...wide, "RISK_READ"] });
  limited.request
    .mockResolvedValueOnce(reply(positionRisk("H-8002", "H-8002")))
    .mockResolvedValueOnce(reply(scopedTrace));
  view.rerender(<Operations access={limited} />);
  await screen.findByText("外单 H-8002");
  expect(signal?.aborted).toBe(true);
  await act(async () => finish(reply(positionTrace)));
  expect(links()).toHaveLength(0);
  expect(view.container).not.toHaveTextContent(/FIX-41|客户订单/);
  expect(paths(limited)).toEqual([["/risk", undefined]]);
  fireEvent.click(button("订单穿透"));
  fireEvent.change(screen.getByRole("searchbox"), { target: { value: scopedTrace.orderId } });
  fireEvent.click(button("查询链路"));
  await screen.findByRole("heading", { name: /客户订单/ });
  expect(screen.queryByRole("button", { name: /核查外单/ })).toBeNull();
  expect(paths(limited)).toEqual([
    ["/risk", undefined],
    [`/traces/${scopedTrace.orderId}`, undefined],
  ]);
});

test("只有外单权、法人范围不全或平台角色均无风险穿透入口", async () => {
  for (const patch of [
    { grants: [...wide, "EXTERNAL_READ"] },
    { grants: ["RISK_READ", "EXTERNAL_READ", "OPS_ALL_PARTIES"] },
    { grants: ["RISK_READ", "EXTERNAL_READ", "OPS_ALL_ACCOUNTS"] },
    { role: "dealer", grants: rights },
  ] as const) {
    const access = operator(patch);
    const view = render(<Operations access={access} />);
    expect(screen.queryByRole("button", { name: "风险监控" })).toBeNull();
    expect(screen.queryByRole("button", { name: "订单穿透" })).toBeNull();
    expect(access.request).not.toHaveBeenCalled();
    view.unmount();
  }
});

test("没有外单号、规则告警和非外单引用不生成穿透，告警不得给无号持仓补号", async () => {
  for (const [order, reference] of [
    ["", "R-10"],
    ["R-15", "H-placeholder"],
    ["H-0", "R-22"],
    ["", "H-7016"],
  ] as const) {
    const access = operator({ grants: rights });
    access.request.mockResolvedValueOnce(reply(positionRisk(order, reference)));
    const view = render(<Operations access={access} />);
    await screen.findByText(/始于/);
    const position = view.container.querySelector(".position-card");
    expect(position?.querySelector("button")).toBeNull();
    if (!order) expect(position).toHaveTextContent("持仓带 ±500 EUR");
    if (reference.startsWith("R-"))
      expect(view.container).toHaveTextContent(`风险规则 ${reference}`);
    if (reference === "H-7016") expect(button("穿透 H-7016")).toBeVisible();
    else expect(links()).toHaveLength(0);
    expect(paths(access)).toEqual([["/risk", undefined]]);
    view.unmount();
  }
});

test("未关联客户订单时原号只查一次，空态有返回入口且不自动代查其他编号", async () => {
  const access = operator({ grants: rights });
  access.request
    .mockResolvedValueOnce(reply({ ...positionRisk("H-8002", "R-88"), halted: true }))
    .mockResolvedValueOnce(reply({}, 404))
    .mockResolvedValueOnce(reply(positionRisk()));
  const view = render(<Operations access={access} />);
  await screen.findByText(/风险规则 R-88/);
  expect(screen.getByText("可新增卖出").nextElementSibling).toHaveTextContent("已暂停");
  fireEvent.click(card());
  await screen.findByText(/未找到匹配的授权记录/);
  expect(view.container).not.toHaveTextContent(/客户订单|核查外单|FIX-41/);
  fireEvent.click(button("返回敞口"));
  await screen.findByText("当前无告警记录");
  expect(card()).toBeVisible();
  expect(paths(access)).toEqual([
    ["/risk", undefined],
    ["/traces/H-8002", undefined],
    ["/risk", undefined],
  ]);
});

test("美元告警只标本次快照，不引向个别规则或外单，原告警仍保留起点", async () => {
  const frame = positionRisk("", "H-7016");
  const observed = {
    id: "USD-SHORT",
    source: "美元净敞口",
    text: "美元净空头 100 USD 已达到至少一条法币报价规则的上限。",
    since: frame.asOf,
    observedOnly: true,
    reference: "USD_SHORT",
  };
  const old = { ...frame.alerts[0], id: "AL-10", observedOnly: false, reference: "R-7" };
  const access = operator({ role: "ops-reader", grants: rights });
  access.request
    .mockResolvedValueOnce(
      reply({
        ...frame,
        alerts: [
          ...frame.alerts,
          old,
          observed,
          { ...observed, id: "USD-RULES", text: "请核对上限。", reference: "R-8" },
        ],
      }),
    )
    .mockResolvedValueOnce(reply({ ...frame, alerts: [], revision: "5" }));
  const view = render(<Operations access={access} />);
  const area = await screen.findByRole("region", { name: "风险告警" });
  expect(area).toHaveTextContent("美元净空头 100 USD");
  expect(screen.getAllByText("本次快照 2026-12-12 13:00:00.000 UTC")).toHaveLength(2);
  expect(screen.getAllByText("始于 2026-12-12 12:59:03.000 UTC")).toHaveLength(2);
  expect(area).not.toHaveTextContent(/R-8|USD_SHORT/);
  expect(area).toHaveTextContent("请核对风险规则 R-7");
  expect(button("穿透 H-7016")).toBeVisible();
  fireEvent.click(button("刷新风险"));
  await screen.findByText("当前无告警记录");
  expect(view.container).not.toHaveTextContent(/本次快照|美元净空头|R-7/);
  expect(paths(access)).toEqual([
    ["/risk", undefined],
    ["/risk", undefined],
  ]);
});
