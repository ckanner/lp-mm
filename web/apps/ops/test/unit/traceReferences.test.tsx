import * as wire from "@lpmm/contracts/operations";
import {
  contains,
  NoReadAccess,
  TraceChanged,
  validReference,
  validTraceReference,
} from "@lpmm/operations/queries";
import { Trace } from "@lpmm/operations/Trace";
import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test, vi } from "vitest";
import sample from "../../../../test/fixtures/operations.json";
import { cursorFor } from "../../../../test/tracePages";
import { longFill, longVoucher, referencePages } from "../../../../test/traceReferences";
import { monitoring } from "../../src/live/monitoring";
import { operator, reply } from "../operator";

const signal = new AbortController().signal;
const trace = "/traces";

test("128 位成交号作为查询数据逐页原样传递，整笔收齐后核对最后成交、分录与凭证", async () => {
  const client = operator();
  expect(longFill).toHaveLength(128);
  expect(validReference(longFill)).toBe(false);
  const pages = referencePages();
  for (const page of pages) {
    const row = reply(page);
    expect(new TextEncoder().encode(row.body).length).toBeLessThanOrEqual(65536);
    client.request.mockResolvedValueOnce(row);
  }
  const result = await monitoring(client).trace(longFill, signal);
  if (!result) throw new Error("无穿透结果");
  expect(contains(result, longFill)).toBe(true);
  expect(result.legs[0]?.external[0]?.fills.at(-1)?.fillId).toBe(longFill);
  expect(result.entries[0]?.source).toBe(longFill);
  expect(result.evidence[0]?.id).toBe(longVoucher);
  expect(new TextEncoder().encode(JSON.stringify(result)).length).toBeGreaterThan(65536);
  const encoded = `reference=X1.-_%2F..%2F%2F%3A${"a".repeat(117)}`;
  expect(
    client.request.mock.calls.map(([path, options]) => [path, options?.query?.toString()]),
  ).toEqual([
    [trace, encoded],
    [trace, `${encoded}&cursor=${cursorFor(200)}`],
    [trace, `${encoded}&cursor=${cursorFor(400)}`],
  ]);
});

test("穿透输入允许完整 128 位编号，过长、非法前缀、保留字符及空白不发请求", async () => {
  const client = operator(),
    gateway = monitoring(client);
  const lookup = vi.spyOn(gateway, "trace");
  render(<Trace initial="../" visit={vi.fn()} gateway={gateway} />);
  expect(screen.queryByRole("button", { name: "刷新链路" })).toBeNull();
  const field = screen.getByRole("searchbox");
  const submit = screen.getByRole("button", { name: "查询链路" });
  for (const id of [longFill, "A.1", "C:2", "C/2", "X".repeat(65)]) {
    fireEvent.change(field, { target: { value: id } });
    expect(submit).toBeEnabled();
  }
  for (const id of [
    `${longFill}X`,
    ".F",
    "/H",
    "_X",
    ":Z",
    "A&B",
    "A%2F",
    "a?cursor=3",
    "A=5",
    "O 1",
    " A",
    "A ",
    "中文",
  ]) {
    fireEvent.change(field, { target: { value: id } });
    expect(submit).toBeDisabled();
    fireEvent.submit(submit.closest("form") as HTMLFormElement);
  }
  expect(lookup).not.toHaveBeenCalled();
  expect(client.request).not.toHaveBeenCalled();
});

test("追溯编号与外部凭据语法相同，通用操作号的字符和长度上限不变", async () => {
  const client = operator();
  const check = monitoring(client);
  for (const id of [
    "A",
    "0",
    "N_1-8",
    "X".repeat(64),
    "O8/1",
    "F.1",
    "N:5",
    "z".repeat(65),
    longFill,
    "T.F1.200.value",
    "f/../../orders",
  ]) {
    expect(validTraceReference(id)).toBe(true);
    expect(wire.ref(id)).toBe(id);
    const path = id.length <= 64 && !/[.:/]/.test(id);
    expect(validReference(id)).toBe(path);
    client.request.mockResolvedValueOnce(reply({}, 404));
    expect(await check.trace(id, signal)).toBeUndefined();
    expect(client.request.mock.calls.at(-1)?.[0]).toBe(path ? `/traces/${id}` : trace);
    const q = client.request.mock.calls.at(-1)?.[1]?.query;
    expect(q ? [...q] : []).toEqual(path ? [] : [["reference", id]]);
  }
  for (const id of [
    "",
    "/A",
    ".B",
    ":C",
    "_D",
    "-E",
    "a\n",
    "\tB",
    "A\u200C",
    "a=1",
    "A+B",
    "F?ref=2",
    "F#G",
    "X%2F",
    "M&cursor=T",
    "x ".repeat(2),
    " a",
    "a ",
    "中文",
    "A".repeat(129),
  ]) {
    expect(validTraceReference(id)).toBe(false);
    expect(() => wire.ref(id)).toThrow();
    client.request.mockClear();
    await expect(check.trace(id, signal)).rejects.toThrow();
    expect(client.request).not.toHaveBeenCalled();
  }
});

test("追溯参数不创建读取权限，缺业务范围和非运营角色在请求前拒绝", async () => {
  for (const patch of [
    { role: "dealer" },
    { role: "customer" },
    { role: "platform-reader" },
    { grants: ["OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "CASH_READ", "EXTERNAL_READ"] },
    { grants: ["RISK_READ", "OPS_ALL_PARTIES"] },
    { grants: ["RISK_READ", "OPS_ALL_ACCOUNTS"] },
  ] as const) {
    const client = operator(patch);
    await expect(monitoring(client).trace(longFill, signal)).rejects.toBeInstanceOf(NoReadAccess);
    expect(client.request).not.toHaveBeenCalled();
  }
  const client = operator({
    role: "ops-reader",
    grants: ["OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "RISK_READ"],
  });
  client.request
    .mockResolvedValueOnce(reply({}, 404))
    .mockResolvedValueOnce(reply(referencePages()[0]));
  await expect(monitoring(client).trace(longFill, signal)).resolves.toBeUndefined();
  await expect(monitoring(client).trace(longFill, signal)).rejects.toThrow();
  expect(client.request).toHaveBeenCalledTimes(2);
});

test("扩展编号续查冲突、撤权或查询取消后，不能换回路径重试或使用首段", async () => {
  const [first] = referencePages();
  for (const [status, error] of [
    [409, TraceChanged],
    [403, NoReadAccess],
  ] as const) {
    const client = operator();
    client.request
      .mockResolvedValueOnce(reply(first))
      .mockResolvedValueOnce(reply(sample.issue, status));
    await expect(monitoring(client).trace(longFill, signal)).rejects.toBeInstanceOf(error);
    expect(client.request).toHaveBeenCalledTimes(2);
    for (const [path, options] of client.request.mock.calls) {
      expect(path).toBe(trace);
      expect(options?.query?.getAll("reference")).toEqual([longFill]);
    }
  }
  const client = operator(),
    abort = new AbortController();
  client.request.mockImplementationOnce(async () => {
    abort.abort();
    return reply(first);
  });
  await expect(monitoring(client).trace(longFill, abort.signal)).rejects.toThrow();
  expect(client.request).toHaveBeenCalledTimes(1);
});

test("按原号标记成交、分录或凭据，主动定位才滚动且不改变焦点，来源同名不算命中", async () => {
  const user = userEvent.setup(),
    client = operator({ role: "ops-reader" });
  const fixture = {
    ...sample.trace,
    batch: null,
    legs: sample.trace.legs.map((leg) => ({
      ...leg,
      external: leg.external.map((order) => ({
        ...order,
        fills: order.fills.map((fill) => ({ ...fill, fillId: longFill })),
      })),
    })),
    evidence: sample.trace.evidence.map((row) => ({ ...row, id: longVoucher })),
  };
  client.request.mockResolvedValue(reply(fixture));
  const view = render(<Trace initial={longFill} visit={vi.fn()} gateway={monitoring(client)} />);
  const field = screen.getByRole("searchbox");
  expect(field).toHaveAccessibleDescription(/最多 128 个字符.*英文字母.*_ \. \/ : -/);
  const lookup = async (id: string) => {
    fireEvent.change(field, { target: { value: id } });
    await user.click(screen.getByRole("button", { name: "查询链路" }));
  };
  for (const [id, selector] of [
    [longFill, ".ops-fill"],
    ["J-CASH-83", ".ops-journal"],
    [longVoucher, ".ops-evidence"],
  ] as const) {
    if (id !== longFill) await lookup(id);
    const locate = await screen.findByRole("button", { name: "定位首个匹配项" });
    const match = view.container.querySelector(`${selector} mark`);
    if (!match) throw new Error("没有标记命中的明细");
    expect(match.textContent).toBe(id);
    expect(view.container.querySelectorAll("mark")).toHaveLength(1);
    const scroll = vi.fn();
    Object.defineProperty(match, "scrollIntoView", { value: scroll });
    locate.focus();
    await user.keyboard("{Enter}");
    expect(scroll).toHaveBeenCalledWith({ block: "center" });
    expect(locate).toHaveFocus();
  }
  await lookup("IN-882");
  expect(await screen.findByText(/未找到匹配的授权记录/)).toBeVisible();
  expect(view.container.querySelectorAll("mark")).toHaveLength(0);
  expect(screen.queryByRole("button", { name: "定位首个匹配项" })).toBeNull();
});
