import type { Access } from "@lpmm/session/identity";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test } from "vitest";
import { ladder, running } from "../../../../test/dealerSample";
import { PlatformDesk } from "../../src/live/PlatformDesk";
import { access, btc, hkd, quote, receipt, reply, unavailable } from "../liveSample";

const button = (name: string | RegExp) => screen.getByRole("button", { name });
const present = (text: string) => expect(document.body).toHaveTextContent(text);
afterEach(() => sessionStorage.clear());
test("正式客户未授权币对时保留历史入口，目录重试后可切换并重新核价", async () => {
  const client = access(),
    user = userEvent.setup();
  client.request.mockResolvedValueOnce(unavailable);
  render(<PlatformDesk access={client} />);
  await screen.findByText(/无法读取授权币对/);
  expect(screen.queryByText("获取报价")).toBeNull();
  client.request.mockResolvedValueOnce(reply({ items: [btc, hkd] }));
  await user.click(button("重新读取币对"));
  await user.selectOptions(screen.getByLabelText("交易币对"), "USDT/HKD");
  client.request.mockResolvedValueOnce(reply({ items: [], nextCursor: "" }));
  await user.click(button("成交记录"));
  await user.click(button("深度下单"));
  expect(screen.getByLabelText("交易币对")).toHaveValue("BTC/USDT");
});
test("空目录不展示可写下单，客户只读仅有历史和本人确认单", async () => {
  const user = userEvent.setup(),
    client = access();
  client.request.mockResolvedValueOnce(reply({ items: [] }));
  const view = render(<PlatformDesk access={client} />);
  await screen.findByRole("heading", { name: "暂无可交易币对" });
  expect(screen.queryByText("获取报价")).toBeNull();
  view.unmount();
  const reader = access("platform-reader");
  reader.request
    .mockResolvedValueOnce(reply({ items: [] }))
    .mockResolvedValueOnce(reply({ items: [receipt], nextCursor: "" }))
    .mockResolvedValueOnce(reply(receipt));
  render(<PlatformDesk access={reader} />);
  await user.click(await screen.findByRole("button", { name: "O-71" }));
  expect(button(/下载确认单/)).toBeVisible();
  expect(screen.queryByText("深度下单")).toBeNull();
});
test("未知结果刷新后仍查同号，不能重发或切换新交易", async () => {
  const client = access(),
    user = userEvent.setup();
  client.request
    .mockResolvedValueOnce(reply({ items: [btc] }))
    .mockResolvedValueOnce(reply(quote()))
    .mockRejectedValueOnce(Error("offline"));
  const view = render(<PlatformDesk access={client} />);
  await user.click(await screen.findByRole("button", { name: "获取报价" }));
  await user.click(button(/按档买入/));
  present("成交结果待核实");
  const id = JSON.parse(client.request.mock.calls[2]?.[1]?.body ?? "{}").clientOrderId;
  view.unmount();
  client.request
    .mockResolvedValueOnce(reply({ items: [btc] }))
    .mockResolvedValueOnce(reply({ ...receipt, clientOrderId: id }));
  render(<PlatformDesk access={client} />);
  await user.click(await screen.findByRole("button", { name: "查询原单" }));
  present("已找回原单");
  present(id);
  expect(sessionStorage.length).toBe(0);
  expect(
    client.request.mock.calls.filter(([path, input]) => path === "/orders" && input?.body),
  ).toHaveLength(1);
});
test("授权主体切换会取消旧目录读取，迟到成功和失败都不串入新账户", async () => {
  const client = access("dealer"),
    user = userEvent.setup();
  let finish: (value: Awaited<ReturnType<Access["request"]>>) => void = () => {};
  let fail: () => void = () => {};
  client.request
    .mockResolvedValueOnce(reply(running))
    .mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finish = resolve;
        }),
    )
    .mockImplementationOnce(
      () =>
        new Promise((_, reject) => {
          fail = () => reject(Error());
        }),
    )
    .mockResolvedValueOnce(reply({ items: [btc] }))
    .mockResolvedValueOnce(reply(ladder()));
  render(<PlatformDesk access={client} />);
  const target = await screen.findByLabelText("交易主体");
  await user.selectOptions(target, "SELF");
  await user.selectOptions(screen.getByLabelText("交易主体"), "AC1");
  await act(async () => {
    finish(reply({ items: [hkd] }));
    fail();
  });
  await waitFor(() => expect(client.request.mock.calls[4]?.[0]).toBe("/trader/ladder"));
  expect(
    client.request.mock.calls
      .slice(1, 4)
      .map(([, input]) => [input?.account, input?.signal?.aborted]),
  ).toEqual([
    ["AC1", true],
    ["SELF", true],
    ["AC1", false],
  ]);
  expect(screen.queryByRole("alert")).toBeNull();
});
test("正式入口从有效会话进入授权交易台", async () => {
  const client = access();
  const fetch = globalThis.fetch;
  globalThis.fetch = async (url) =>
    new Response(
      JSON.stringify(
        url === "/v1/session" ? { ...client.profile, csrf: "A".repeat(43) } : { items: [btc] },
      ),
      { headers: { "Content-Type": "application/json" } },
    );
  document.body.innerHTML = '<div id="root"></div>';
  try {
    await act(async () => {
      await import("../../src/live");
    });
    expect(await screen.findByRole("button", { name: "获取报价" })).toBeVisible();
  } finally {
    globalThis.fetch = fetch;
  }
});

test("空授权不得进入平台", () => {
  const client = access("dealer");
  render(<PlatformDesk access={{ ...client, profile: { ...client.profile, accounts: [] } }} />);
  expect(screen.getByText("无权访问交易平台")).toBeVisible();
  expect(client.request).not.toHaveBeenCalled();
});
