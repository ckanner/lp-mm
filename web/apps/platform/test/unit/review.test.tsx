import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { StrictMode, Suspense } from "react";
import { afterEach, expect, test, vi } from "vitest";
import { Review } from "../../src/Review";
import { orders } from "../../src/sampleAccount";
import { btc, localVenue } from "../../src/venue";

const button = (name: string | RegExp) => screen.getByRole("button", { name });
const link = (name: string) => screen.getByRole("link", { name });
const present = (text: string) => expect(document.body).toHaveTextContent(text);
afterEach(() => {
  sessionStorage.clear();
  orders.clear();
  window.history.replaceState(null, "", "/");
});

const wait = new Promise<never>(() => undefined);
function Suspend(): never {
  throw wait;
}

test("首屏被放弃时不登记历史成交，重新渲染仍有可确认的初始报价", async () => {
  const { default: Customer } = await import("../../src/CustomerSample");
  const { rerender } = render(
    <Suspense fallback="等待样例">
      <Customer single={false} />
      <Suspend />
    </Suspense>,
  );
  expect(screen.getByText("等待样例")).toBeVisible();
  expect.soft(orders.size).toBe(0);
  rerender(
    <StrictMode>
      <Customer single={false} />
    </StrictMode>,
  );
  expect(await screen.findByRole("button", { name: "确认买入 BTC" })).toBeEnabled();
  expect([...orders.keys()]).toEqual(["DEMO-HISTORY"]);
  const previous = orders.get("DEMO-HISTORY");
  if (!previous) throw new Error("缺少首次提交的样例成交");
  const history = screen.getByRole("region", { name: "上笔成交" });
  expect(history).toHaveTextContent(previous.orderId);
  expect(history).toHaveTextContent("3,503.50 USDT");
  present("3,504.50 USDT");
});

test("重进账户保留原始记录，不凭空新增一笔成交或恢复已用报价", async () => {
  window.history.replaceState(null, "", "/?sample=client");
  const user = userEvent.setup();
  render(<Review />);
  await screen.findByRole("heading", { name: "深度下单" });
  const previous = orders.get("DEMO-HISTORY");
  if (!previous) throw new Error("首次打开应显示示例成交");
  await user.click(link("成交记录"));
  await screen.findByRole("heading", { name: "成交记录" });
  await user.click(link("客户深度"));
  await user.click(await screen.findByRole("button", { name: "获取报价" }));
  expect(orders.size).toBe(1);
  expect(orders.get("DEMO-HISTORY")).toBe(previous);
  expect(document.body).not.toHaveTextContent(previous.quoteId);
});

test("样例入口分开装配，历史前进后退不残留其他主体数据", async () => {
  const fetch = vi.spyOn(globalThis, "fetch");
  const user = userEvent.setup();
  render(<Review />);
  await screen.findByRole("heading", { name: "报价工作台" });
  present("7,009.00 USDT");
  await user.click(link("交易员核价"));
  await user.click(button(/南湾资产/));
  present("1,557,800.00 HKD");
  await user.click(button(/内部账户 01/));
  present("内部账户交易");
  await user.click(button("生成内部报价"));
  await user.click(button("确认买入 ETH"));
  present("已成交");
  await user.click(link("客户深度"));
  await screen.findByRole("heading", { name: "深度下单" });
  present("3,504.50 USDT");
  expect(document.body).not.toHaveTextContent(/内部账户|成本|点差|持仓|评级|澄海资本/);
  await user.selectOptions(screen.getByLabelText("下一笔模拟结果"), "interrupted");
  await user.click(button("确认买入 BTC"));
  present("成交结果待核实");
  const id = screen.getByRole("definition").textContent;
  expect(id).toBeTruthy();
  await user.click(link("交易员核价"));
  await screen.findByRole("heading", { name: "报价工作台" });
  expect(document.body).not.toHaveTextContent(String(id));
  await user.click(link("客户深度"));
  await screen.findByRole("heading", { name: "成交结果待核实" });
  present(String(id));
  await user.click(button("查询原单"));
  present("已成交");
  present(String(id));
  await user.click(link("只读询价"));
  await screen.findByRole("heading", { name: "询价工作台" });
  expect(screen.queryByText("确认买入 BTC")).toBeNull();
  act(() => {
    window.history.replaceState(null, "", "/?sample=ops");
    window.dispatchEvent(new PopStateEvent("popstate"));
  });
  present("无权访问交易平台");
  expect(screen.queryByRole("button")).toBeNull();
  expect(fetch).not.toHaveBeenCalled();
});
test("客户多次使用余量，单次试用必须重新取价；变价与限额拒绝不自动重发", async () => {
  const user = userEvent.setup();
  window.history.replaceState(null, "", "/?sample=client");
  render(<Review />);
  await screen.findByRole("heading", { name: "深度下单" });
  await user.click(button(/按档买入 0.05/));
  present("3,504.50 USDT");
  await user.click(button("再次成交"));
  await user.click(button(/按档买入 0.10/));
  present("成交后余量0.00 BTC");
  expect(screen.queryByText("再次成交")).toBeNull();
  await user.click(link("单次报价"));
  await user.click(button("获取报价"));
  await user.selectOptions(screen.getByLabelText("下一笔模拟结果"), "limit");
  await user.click(button(/按档买入 0.05/));
  present("本次交易超出限额");
  await user.click(button("重新询价"));
  await user.click(button("获取报价"));
  await user.selectOptions(screen.getByLabelText("下一笔模拟结果"), "changed");
  await user.click(button(/按档买入 0.05/));
  present("价格已更新");
  await user.click(button("刷新报价"));
  await user.click(button(/按档买入 0.05 BTC，单价 70070.01/));
  present("成交后余量0.00 BTC");
  present("累计已成交0.05 BTC");
  expect(screen.queryByText("再次成交")).toBeNull();
});
test("错误的模拟视角拒绝挂载，浏览器返回后仍按当前视角恢复", async () => {
  window.history.replaceState(null, "", "/?sample=invalid");
  render(<Review />);
  present("无权访问交易平台");
  window.history.replaceState(null, "", "/?sample=client");
  fireEvent(window, new PopStateEvent("popstate"));
  await screen.findByRole("heading", { name: "深度下单" });
});
test("独立本地报价端口拒受错配与超量，重复号只返回同一条原始回执", async () => {
  const book = [{ quantity: "0.05", price: "70070.00" }];
  const demo = { single: false, outcome: "normal" };
  const { gateway } = localVenue(btc, { BUY: book, SELL: book }, demo, new Map());
  const signal = new AbortController().signal;
  const order = { quoteId: "Q-1", quantity: "0.05", seenPrice: "70070.00", clientOrderId: "C-1" };
  expect(await gateway.refresh("missing", signal)).toMatchObject({ code: "NOT_FOUND" });
  expect(await gateway.place(order)).toMatchObject({
    state: "rejected",
    problem: { code: "QUOTE_EXPIRED" },
  });
  expect(await gateway.quote({ pair: "ETH/USDT", side: "BUY" }, signal)).toMatchObject({
    code: "NO_QUOTE",
  });
  const reply = await gateway.quote({ pair: "BTC/USDT", side: "BUY" }, signal);
  if (!("quoteId" in reply)) throw Error("本地报价缺失");
  const valid = { ...order, quoteId: reply.quoteId };
  expect(await gateway.place({ ...valid, quantity: "0.06" })).toMatchObject({
    state: "rejected",
    problem: { code: "INSUFFICIENT_REMAINING" },
  });
  const receipt = await gateway.place(valid);
  expect(receipt).toMatchObject({
    state: "filled",
    receipt: { amount: "3503.50", remainingQuantity: "0.00" },
  });
  expect(await gateway.place(valid)).toEqual(receipt);
  vi.spyOn(Date, "now").mockReturnValue(Date.parse(reply.expiresAt));
  expect(await gateway.place({ ...valid, clientOrderId: "C-2" })).toMatchObject({
    state: "rejected",
    problem: { code: "QUOTE_EXPIRED" },
  });
});
