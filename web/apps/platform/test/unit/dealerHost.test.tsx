import { decodeControl } from "@lpmm/contracts/trader";
import type { Reply } from "@lpmm/session/identity";
import { pending } from "@lpmm/session/pending";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test, vi } from "vitest";
import { halt, ladder, running } from "../../../../test/dealerSample";
import * as api from "../../src/live/dealerApi";
import { PlatformDesk } from "../../src/live/PlatformDesk";
import { access, btc, hkd, quote, receipt, reply, unavailable } from "../liveSample";

const button = (name: RegExp | string) => screen.getByRole("button", { name });
const catalogue = reply({ items: [btc, hkd] });
afterEach(() => {
  sessionStorage.clear();
  vi.useRealTimers();
});
test("控制端异常暂停新增，仍可查成交；重试后切自营或换币对清空原报价", async () => {
  // Advance the control refresh explicitly. Otherwise a busy worker can fire
  // the 5 s poll in the middle of the scripted account change.
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  const client = access("dealer"),
    user = userEvent.setup();
  client.request
    .mockResolvedValueOnce(unavailable)
    .mockResolvedValueOnce(catalogue)
    .mockResolvedValueOnce(reply(ladder()))
    .mockResolvedValueOnce(reply({ items: [], nextCursor: "" }))
    .mockResolvedValueOnce(reply(running))
    .mockResolvedValueOnce(unavailable);
  render(<PlatformDesk access={client} />);
  await screen.findByText("暂停新报价与提交");
  await user.click(button("成交记录"));
  expect(client.request.mock.calls[3]?.[0]).toBe("/orders");
  await user.click(button("重新查询控制状态"));
  await user.click(button("报价工作台"));
  await screen.findByText(/无法核验当前参考盘/);
  expect(screen.queryByRole("button", { name: "持仓与敞口" })).toBeNull();
  client.request.mockResolvedValueOnce(reply(ladder())).mockResolvedValueOnce(reply(quote()));
  await user.click(button("刷新参考盘"));
  await user.click(button(/卖 1，填入买入/));
  expect(client.request).toHaveBeenCalledTimes(7);
  await user.click(button("生成客户报价"));
  expect(button("手工改价")).toBeEnabled();
  client.request
    .mockResolvedValueOnce(reply(ladder("USDT/HKD")))
    .mockResolvedValueOnce(catalogue)
    .mockResolvedValueOnce(reply(ladder()));
  await user.selectOptions(screen.getByLabelText("交易币对"), "USDT/HKD");
  expect(screen.queryByText("手工改价")).toBeNull();
  expect(client.request.mock.calls[8]?.[1]?.query?.get("pair")).toBe("USDT/HKD");
  await user.selectOptions(screen.getByLabelText("交易主体"), "SELF");
  expect(button("生成内部报价")).toBeDisabled();
  expect(client.request.mock.calls[10]?.[1]?.account).toBe("SELF");
  client.request
    .mockResolvedValueOnce(reply({ items: [], nextCursor: "" }))
    .mockResolvedValueOnce(reply(ladder()));
  await user.click(button("成交记录"));
  await user.click(button("报价工作台"));
  expect(button("生成内部报价")).toBeDisabled();
  client.request.mockResolvedValueOnce(unavailable);
  await act(async () => vi.advanceTimersByTimeAsync(5000));
  expect(client.request.mock.calls.at(-1)?.[0]).toBe("/trader/control");
  expect(screen.getByText("暂停新报价与提交")).toBeVisible();
  expect(screen.queryByRole("button", { name: "生成内部报价" })).toBeNull();
});
test("停发后刷新页面拿不到新深度，仍显示停发原因并可查成交", async () => {
  const client = access("dealer");
  client.request
    .mockResolvedValueOnce(reply(halt("stop-8")))
    .mockResolvedValueOnce(catalogue)
    .mockResolvedValueOnce(unavailable);
  await act(async () => {
    render(<PlatformDesk access={client} />);
  });
  expect(screen.getByText("暂停新报价与提交")).toBeVisible();
  expect(screen.queryByText(/无法核验当前参考盘/)).toBeNull();
  expect(button("已停发")).toBeDisabled();
  expect(button("成交记录")).toBeEnabled();
  expect(screen.queryByText("生成客户报价")).toBeNull();
});
test("正式手工改价先派生单档报价，另行确认才发订单且回执标注行情编号", async () => {
  const client = access("dealer"),
    user = userEvent.setup();
  const initial = quote(),
    price = "70085.00";
  client.request
    .mockResolvedValueOnce(reply(running))
    .mockResolvedValueOnce(catalogue)
    .mockResolvedValueOnce(reply(ladder()))
    .mockResolvedValueOnce(reply(initial))
    .mockResolvedValueOnce(
      reply({ ...initial, quoteId: "Q-Man", levels: [{ quantity: "0.10", price }] }),
    )
    .mockImplementationOnce(async (_, input) =>
      reply({
        ...receipt,
        clientOrderId: JSON.parse(input?.body ?? "{}").clientOrderId,
        quoteId: "Q-Man",
        price,
        amount: "7008.50",
      }),
    );
  render(<PlatformDesk access={client} />);
  await user.click(await screen.findByRole("button", { name: /卖 1，填入买入/ }));
  await user.click(button("生成客户报价"));
  await user.click(button("手工改价"));
  await user.type(screen.getByLabelText(/拟改后单价/), price);
  await user.type(screen.getByLabelText("改价原因"), "客户约定");
  await user.click(button("生成单档手工报价"));
  expect(client.request).toHaveBeenCalledTimes(5);
  await user.click(button("确认买入 BTC"));
  expect(client.request.mock.calls[5]?.[1]?.body).toContain("Q-Man");
  await user.click(screen.getByText("交易员改价记录"));
  expect(screen.getByText("行情编号")).toBeVisible();
});
test.each([true, false])("卸载后控制与行情请求的迟到结果不污染当前主体 · 成功=%s", async (ok) => {
  const client = access("dealer");
  for (const path of ["/trader/control", "/trader/ladder"]) {
    if (path === "/trader/ladder")
      client.request.mockResolvedValueOnce(reply(running)).mockResolvedValueOnce(catalogue);
    let finish: (value: Reply) => void = () => {};
    let fail: (error: Error) => void = () => {};
    const late = new Promise<Reply>((resolve, reject) => {
      finish = resolve;
      fail = reject;
    });
    client.request.mockReturnValueOnce(late);
    const view = render(<PlatformDesk access={client} />);
    if (path === "/trader/ladder") await screen.findByText("正在读取最新参考盘…");
    await waitFor(() => expect(client.request.mock.calls.at(-1)?.[0]).toBe(path));
    view.unmount();
    await act(async () => {
      if (ok) finish(reply(path === "/trader/ladder" ? ladder() : running));
      else fail(Error());
    });
    expect(client.request.mock.calls.at(-1)?.[1]?.signal?.aborted).toBe(true);
  }
});

test("停发可抢占首屏慢读，状态待查也只能按原指令核查，抢占前的旧结果不得恢复", async () => {
  const client = access("dealer");
  let finish: (r: Reply) => void = () => {};
  const late = new Promise<Reply>((resolve) => {
    finish = resolve;
  });
  let fail: (e: Error) => void = () => {};
  const posting = new Promise<Reply>((_, reject) => {
    fail = reject;
  });
  client.request
    .mockReturnValueOnce(late)
    .mockReturnValueOnce(posting)
    .mockResolvedValueOnce(catalogue)
    .mockResolvedValueOnce(reply(ladder()));
  render(<PlatformDesk access={client} />);
  const stop = button("一键停止新对冲");
  act(() => {
    stop.click();
    stop.click();
    window.dispatchEvent(new Event("online"));
  });
  expect(client.request.mock.calls[0]?.[1]?.signal?.aborted).toBe(true);
  const id = JSON.parse(client.request.mock.calls[1]?.[1]?.body ?? "{}").commandId;
  expect(id).toMatch(/^[a-z0-9-]{36}$/);
  expect(client.request.mock.calls.map(([path]) => path)).toEqual([
    "/trader/control",
    "/trader/halt",
  ]);
  await act(async () => finish(reply(running)));
  expect(button("一键停止新对冲")).toBeDisabled();
  await act(async () => fail(Error()));
  expect(button("查询停发进度")).toBeEnabled();
  await screen.findByText("暂停新报价与提交");
  expect(screen.queryByText("对冲运行中")).toBeNull();
  const stopped = reply(halt(id));
  client.request.mockResolvedValueOnce(stopped).mockResolvedValueOnce(stopped);
  await act(async () => button("查询停发进度").click());
  expect(button("已停发")).toBeDisabled();
  expect(client.request.mock.calls.slice(-2).map(([path]) => path)).toEqual([
    `/trader/halt/${id}`,
    "/trader/control",
  ]);
  expect(sessionStorage.length).toBe(0);
});

test("停发答复丢失后以原编号重发得到原回执，重新急停使用新编号，周期刷新不得打断", async () => {
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  const client = access("dealer");
  const sent: string[] = [];
  let answer = (_: string) => unavailable;
  client.request.mockImplementation(async (path, input) => {
    if (path === "/pairs") return catalogue;
    if (path === "/trader/ladder") return reply(ladder());
    if (path === "/trader/halt") {
      const { commandId } = JSON.parse(input?.body ?? "{}");
      sent.push(commandId);
      return answer(commandId);
    }
    return sent.length ? answer(sent.at(-1) ?? "") : reply(running);
  });
  await act(async () => {
    render(<PlatformDesk access={client} />);
  });
  await act(async () => button("一键停止新对冲").click());
  await act(async () => button("以原编号重发").click());
  await act(async () => vi.advanceTimersByTimeAsync(5000));
  await act(async () => button("重新急停").click());
  expect(sent).toHaveLength(3);
  expect(sent[1]).toBe(sent[0]);
  expect(sent[2]).not.toBe(sent[0]);
  expect(screen.getByText("暂停新报价与提交")).toBeVisible();
  answer = (id) => reply(halt(id));
  await act(async () => button("以原编号重发").click());
  expect(sent[3]).toBe(sent[2]);
  expect(button("已停发")).toBeDisabled();
  expect(screen.queryByRole("button", { name: "重新急停" })).toBeNull();
  expect(sessionStorage.length).toBe(0);
});

test("停发未受理时明确提示，没有先前的编号就可立即重试，已有的编号保留待核实", async () => {
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  const client = access("dealer");
  const sent: string[] = [];
  const limited = reply({ code: "RATE_LIMITED", requestId: "R-1" }, 429);
  let answer = (_: string) => limited;
  let state = () => reply(running);
  client.request.mockImplementation(async (path, input) => {
    if (path === "/pairs") return catalogue;
    if (path === "/trader/ladder") return reply(ladder());
    if (path !== "/trader/halt") return state();
    const { commandId } = JSON.parse(input?.body ?? "{}");
    sent.push(commandId);
    return answer(commandId);
  });
  const stored = () => pending(client.profile, "controls").read()?.operationId;
  const declined = (how = "重试") => screen.queryByText(`本次未受理，请立即${how}或联系他人急停。`);
  const poll = () => act(async () => vi.advanceTimersByTimeAsync(5000));
  await act(async () => {
    render(<PlatformDesk access={client} />);
  });
  expect(declined()).toBeNull();
  await act(async () => button("一键停止新对冲").click());
  expect(declined()?.closest('[role="alert"]')).toBeVisible();
  expect(stored()).toBeUndefined();
  expect(screen.queryByText(/结果未知/)).toBeNull();
  // It still stands there while trading goes on.
  await poll();
  expect(screen.getByText("对冲运行中")).toBeVisible();
  expect(declined()).toBeVisible();
  answer = () => unavailable;
  await act(async () => button("一键停止新对冲").click());
  expect(sent[1]).not.toBe(sent[0]);
  expect(screen.queryByText(/本次未受理/)).toBeNull();
  // Neither another one nor the same again takes the place of what may have been stored.
  answer = () => limited;
  for (const name of ["重新急停", "以原编号重发"]) {
    await act(async () => button(name).click());
    // Only the number that may have been stored is worth another try.
    expect(declined("以原编号重发")).toBeVisible();
    expect(screen.getByText(/结果未知，发出后 60 秒内/)).toHaveTextContent(sent[1] ?? "?");
    expect(stored()).toBe(sent[1]);
  }
  expect(sent[3]).toBe(sent[1]);
  state = () => reply(halt(sent[1] ?? ""));
  await poll();
  expect(button("已停发")).toBeDisabled();
  expect(screen.queryByText(/本次未受理/)).toBeNull();
  // It does not come back with trading.
  state = () => reply({ ...running, revision: "10" });
  await poll();
  expect(screen.getByText("对冲运行中")).toBeVisible();
  expect(declined()).toBeNull();
});

test.each([false, true])(
  "初读 503 时停发入口独立可用，前台复核发现已恢复时不沿用旧停发状态 · 行情后发=%s",
  async (lateMarket) => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    const client = access("dealer");
    const command = "15f42d9e-8e02-44d0-b865-ab2d5d731318";
    const issue = vi.spyOn(crypto, "randomUUID").mockReturnValue(command);
    let choose: (r: Reply) => void = () => {};
    let publish: (r: Reply) => void = () => {};
    const pairs = new Promise<Reply>((resolve) => {
      choose = resolve;
    });
    const market = new Promise<Reply>((resolve) => {
      publish = resolve;
    });
    // The ladder and emergency write are independent. Neither may consume the
    // other's reply, even if the first control read completes before /pairs.
    const control = vi
      .fn<() => Promise<Reply>>()
      .mockResolvedValueOnce(reply({ code: "RESULT_UNKNOWN", requestId: "first-control" }, 503))
      .mockResolvedValueOnce(reply(halt(command)))
      .mockResolvedValueOnce(reply({ ...running, revision: "10" }));
    client.request.mockImplementation(async (path) => {
      switch (path) {
        case "/trader/control":
          return control();
        case "/pairs":
          return pairs;
        case "/trader/ladder":
          return market;
        case "/trader/halt":
          return reply(halt(command));
        default:
          throw Error(path);
      }
    });
    const paths = () => client.request.mock.calls.map(([path]) => path);
    await act(async () => {
      render(<PlatformDesk access={client} />);
    });
    expect(button("重新查询控制状态")).toBeEnabled();
    if (!lateMarket) {
      await act(async () => choose(catalogue));
      expect(screen.getByText("暂停新报价与提交")).toBeVisible();
    }
    const first = ["/trader/control", "/pairs"];
    if (!lateMarket) first.push("/trader/ladder");
    expect(paths()).toEqual(first);
    const stop = button("一键停止新对冲");
    expect(stop).toBeEnabled();
    await act(async () => stop.click());
    expect(paths()).toEqual([...first, "/trader/halt", "/trader/control"]);
    expect(issue).toHaveBeenCalledTimes(1);
    expect(client.request.mock.calls[first.length]?.[1]).toEqual({
      body: JSON.stringify({ commandId: command }),
    });
    expect(screen.getByText(`全部普通与强制新发 · 指令 ${command}`)).toBeInTheDocument();
    expect(button("已停发")).toBeDisabled();
    expect(sessionStorage.length).toBe(0);
    if (lateMarket) await act(async () => choose(catalogue));
    expect(screen.getByText("暂停新报价与提交")).toBeVisible();
    await act(async () => publish(reply(ladder())));
    expect(button("已停发")).toBeDisabled();
    expect(screen.getByText("暂停新报价与提交")).toBeVisible();
    expect(screen.queryByText("生成客户报价")).toBeNull();
    expect(screen.queryByText("对冲运行中")).toBeNull();
    await act(async () => document.dispatchEvent(new Event("visibilitychange")));
    expect(await screen.findByText("对冲运行中")).toBeVisible();
    expect(screen.getByText("版本 10")).toBeVisible();
    expect(button("生成客户报价")).toBeDisabled();
    fireEvent.click(button(/卖 1，填入买入/));
    expect(button("生成客户报价")).toBeEnabled();
    expect(issue).toHaveBeenCalledTimes(1);
    expect(button("一键停止新对冲")).toBeEnabled();
    expect(screen.queryByText("暂停新报价与提交")).toBeNull();
    expect(paths()).toEqual([
      ...first,
      "/trader/halt",
      "/trader/control",
      ...(lateMarket ? ["/trader/ladder"] : []),
      "/trader/control",
    ]);
  },
);

test("同一标签周期刷新、回前台刷新、离线即封锁，已核报价在恢复后不可直接提交", async () => {
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  const client = access("dealer");
  client.request
    .mockResolvedValueOnce(reply(running))
    .mockResolvedValueOnce(catalogue)
    .mockResolvedValueOnce(reply(ladder()))
    .mockResolvedValueOnce(reply(quote()));
  render(<PlatformDesk access={client} />);
  fireEvent.click(await screen.findByRole("button", { name: /卖 1，填入买入/ }));
  await act(async () => button("生成客户报价").click());
  expect(button("确认买入 BTC")).toBeEnabled();
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
  await act(async () => {
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.advanceTimersByTimeAsync(5000);
  });
  expect(client.request).toHaveBeenCalledTimes(4);
  hidden.mockReturnValue(false);
  let resolve: (r: Reply) => void = () => {};
  client.request.mockReturnValueOnce(
    new Promise((r) => {
      resolve = r;
    }),
  );
  await act(async () => vi.advanceTimersByTimeAsync(10000));
  expect(client.request).toHaveBeenCalledTimes(5);
  client.request.mockResolvedValueOnce(reply(halt("OTHER")));
  await act(async () => document.dispatchEvent(new Event("visibilitychange")));
  expect(button("已停发")).toBeDisabled();
  expect(client.request.mock.calls[4]?.[1]?.signal?.aborted).toBe(true);
  await act(async () => resolve(reply(running)));
  expect(button("已停发")).toBeDisabled();
  client.request.mockResolvedValueOnce(reply({ ...running, revision: "10" }));
  await act(async () => vi.advanceTimersByTimeAsync(5000));
  expect(button("生成客户报价")).toBeEnabled();
  expect(screen.queryByText("确认买入 BTC")).toBeNull();
  client.request.mockRejectedValueOnce(Error("offline"));
  await act(async () => window.dispatchEvent(new Event("offline")));
  expect(button("一键停止新对冲")).toBeEnabled();
  expect(screen.getByText("暂停新报价与提交")).toBeVisible();
  expect(client.request.mock.calls.filter(([path]) => path === "/orders")).toEqual([]);
});
test("控制端旧读取即使已成功解析，UI 应用前被新轮次替代时也必须丢弃", async () => {
  const client = access("dealer");
  const feed = api.control(client);
  type Snapshot = Awaited<ReturnType<typeof feed.read>>;
  let finish: (value: Snapshot) => void = () => {};
  const slow = new Promise<Snapshot>((r) => {
    finish = r;
  });
  const read = vi
    .fn<typeof feed.read>()
    .mockReturnValueOnce(slow)
    .mockResolvedValueOnce(decodeControl(JSON.stringify(halt("active"))));
  vi.spyOn(api, "control").mockReturnValue({ ...feed, read });
  client.request.mockResolvedValueOnce(catalogue).mockResolvedValueOnce(reply(ladder()));
  render(<PlatformDesk access={client} />);
  await act(async () => window.dispatchEvent(new Event("online")));
  expect(button("已停发")).toBeDisabled();
  expect(read.mock.calls[0]?.[0].aborted).toBe(true);
  await act(async () => finish(decodeControl(JSON.stringify(running))));
  expect(button("已停发")).toBeDisabled();
  expect(screen.queryByText("对冲运行中")).toBeNull();
});

test("无完整首档时可按更小数量只读询价，禁止零、超精度和停发，换币对不继承原数量", async () => {
  const client = access("dealer");
  client.request
    .mockResolvedValueOnce(reply(running))
    .mockResolvedValueOnce(catalogue)
    .mockResolvedValueOnce(unavailable)
    .mockResolvedValueOnce(
      reply({
        ...ladder(),
        buy: [{ quantity: "0.01", price: "70065.00", indicative: "70090.00" }],
        sell: [],
      }),
    )
    .mockResolvedValueOnce(reply(ladder("USDT/HKD")));
  render(<PlatformDesk access={client} />);
  await screen.findByText(/无法核验当前参考盘/);
  const field = screen.getByLabelText("参考数量 BTC");
  const enter = (value: string) => fireEvent.change(field, { target: { value } });
  for (const invalid of ["0", "0.000000001", "1e1"]) {
    enter(invalid);
    expect(button("刷新参考盘")).toBeDisabled();
  }
  expect(client.request).toHaveBeenCalledTimes(3);
  enter("0.01");
  await act(async () => button("刷新参考盘").click());
  expect(client.request.mock.calls[3]?.[0]).toBe("/trader/ladder");
  expect(client.request.mock.calls[3]?.[1]?.query?.get("quantity")).toBe("0.01");
  expect(screen.getByLabelText("买入数量")).toHaveValue("0.01");
  expect(button("生成客户报价")).toBeEnabled();
  expect(client.request).toHaveBeenCalledTimes(4);
  await userEvent.setup().selectOptions(screen.getByLabelText("交易币对"), "USDT/HKD");
  expect(screen.getByLabelText("参考数量 USDT")).toHaveValue("");
  expect(client.request.mock.calls[4]?.[1]?.query?.has("quantity")).toBe(false);
  client.request.mockResolvedValueOnce(reply(halt("stopping")));
  await act(async () => window.dispatchEvent(new Event("online")));
  expect(button("刷新参考盘")).toBeDisabled();
});
