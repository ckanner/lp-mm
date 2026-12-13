import * as wire from "@lpmm/contracts/operations";
import { pending } from "@lpmm/session/pending";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import {
  appliedOffset,
  lotPage,
  margin,
  ordinary,
  requestBook,
  terms,
} from "../../../../test/depositPages";
import { CapacityReport } from "../../src/live/CapacityReport";
import type { Desk } from "../../src/live/navigation";
import Operations from "../../src/live/Operations";
import { type Command, transactions } from "../../src/live/transactions";
import { operator, reply } from "../operator";

afterEach(() => sessionStorage.clear());
const view = ["SETTLEMENT_READ", "CASH_READ", "OPS_ALL_ACCOUNTS"];
const grants = [...view, "SETTLEMENT_ALLOCATE", "DEPOSIT_ALLOCATE"];
const first = lotPage(false, true);
const next = lotPage(true, true);
const deposit = first.capacity.deposit;
const id = first.party;
function page(data: object, more?: object, rights = view) {
  const access = operator({ grants: rights });
  access.request.mockResolvedValueOnce(reply(data));
  if (more) access.request.mockResolvedValueOnce(reply(more));
  const desk = { access, target: id, submit: vi.fn<Desk["submit"]>(), open: vi.fn<Desk["open"]>() };
  render(<CapacityReport desk={desk} id={id} />);
  return desk;
}
const button = (name: string | RegExp) => screen.findByRole("button", { name });
const patch = (values: object) => ({
  ...first,
  capacity: { ...first.capacity, deposit: { ...deposit, ...values } },
});
test("两笔预存按原币查账，汇总只显示一次，换页不重复折算", async () => {
  const desk = page(first, next, [...view, "OPS_CONTEXT", "OPS_ALL_PARTIES", "JOURNAL_READ"]);
  const link = await button("查看凭证 J-41");
  expect(screen.getByText("核实预存折算合计").nextElementSibling).toHaveTextContent("700 USD");
  expect(screen.getByText("合格本金").nextElementSibling).toHaveTextContent("420 USD");
  expect(screen.getByText("2 笔")).toBeVisible();
  expect(screen.getByText("500 USDT")).toBeVisible();
  expect(screen.getByText("200 USDT")).toBeVisible();
  expect(screen.getByText("150 USDT")).toBeVisible();
  fireEvent.click(link);
  expect(desk.open).toHaveBeenCalledWith("journals", "J-41", {
    via: "capacity",
    label: id,
    returnTarget: id,
  });
  fireEvent.click(await button("预存下一页"));
  await button("查看凭证 J-42");
  expect(screen.queryByText("500 USDT")).toBeNull();
  expect(screen.getByText("300 USD")).toBeVisible();
  expect(screen.getAllByText("700 USD")).toHaveLength(1);
  expect(desk.access.request.mock.calls[1]?.[1]?.query?.get("cursor")).toBe("next-lot");
  expect(desk.submit).not.toHaveBeenCalled();
});
test("无收付读权或缺账户范围只看汇总，无入账时没有凭证入口", async () => {
  for (const rights of [
    ["SETTLEMENT_READ", "OPS_ALL_ACCOUNTS"],
    ["SETTLEMENT_READ", "CASH_READ"],
  ]) {
    page(patch({ items: undefined, nextCursor: undefined }), undefined, rights);
    await screen.findByText(/查看原币明细需/);
    expect(screen.getByText("700 USD")).toBeVisible();
    expect(screen.queryByText(/J-41|500 USDT/)).toBeNull();
    cleanup();
    page(first, undefined, rights);
    await screen.findByText(/未取得可核实的记录/);
    cleanup();
  }
  page(patch({ items: undefined }), undefined, ["SETTLEMENT_READ"]);
  await screen.findByText(/未取得可核实的记录/);
  cleanup();
  page(
    patch({
      count: "0",
      verified: "0",
      principal: "0",
      offset: "0",
      withdrawal: "0",
      items: undefined,
      nextCursor: undefined,
    }),
  );
  await screen.findByText(/暂无未冲正/);
  expect(screen.queryByRole("button", { name: /查看凭证/ })).toBeNull();
});
test("折算分项超界仍保留本金、原币和履约版本，部分缺失拒收", async () => {
  const unknown = { verified: null, withdrawal: null, offset: null };
  page(patch(unknown));
  await screen.findByText(/折算分项超出可表示范围/);
  expect(screen.getByText("420 USD")).toBeVisible();
  expect(screen.getByText("500 USDT")).toBeVisible();
  expect(screen.getByText("200 USDT")).toBeVisible();
  expect(screen.queryByText("700 USD")).toBeNull();
  expect(screen.queryByText("核实预存折算合计")).toBeNull();
  cleanup();
  for (const field of ["verified", "withdrawal", "offset"]) {
    expect(() => wire.capacity(patch({ [field]: null }))).toThrow();
    expect(() => wire.capacity(patch({ ...unknown, [field]: "0" }))).toThrow();
    expect(() => wire.capacity(patch({ ...unknown, [field]: undefined }))).toThrow();
  }
  expect(() => wire.capacity(patch({ ...unknown, count: "0" }))).toThrow();
  expect(() => wire.capacity(patch({ offset: "9".repeat(39) }))).toThrow();
  const access = operator({ grants });
  const current = lotPage(false, false);
  access.request.mockResolvedValueOnce(reply(requestBook)).mockResolvedValueOnce(
    reply({
      ...current,
      capacity: { ...current.capacity, deposit: { ...current.capacity.deposit, ...unknown } },
    }),
  );
  render(<Operations access={access} />);
  fireEvent.click(await button("履约核销"));
  fireEvent.change(screen.getByLabelText("履约单号"), { target: { value: terms.id } });
  fireEvent.click(await button("查询履约单号"));
  fireEvent.click(await button(/IN-41.*预存抵付/));
  expect(screen.getByLabelText(/本次核销金额/)).toBeVisible();
  expect(access.request).toHaveBeenCalledTimes(2);
});
test("合计错配、单凭证冒充多笔、缺项及原币超扣拒绝展示", async () => {
  for (const p of [
    { party: "wrong", capacity: first.capacity },
    patch({ proof: "J-41" }),
    patch({ count: "0", items: undefined, nextCursor: undefined }),
    patch({ nextCursor: "" }),
    patch({ nextCursor: "x".repeat(513) }),
    patch({ items: [] }),
    patch({ items: Array(101).fill(deposit.items[0]) }),
    patch({ verified: "800" }),
    patch({ items: [{ ...deposit.items[0], frozen: "301" }] }),
    patch({ items: [{ ...deposit.items[0], journal: "J-00" }] }),
    patch({ items: [...deposit.items, ...deposit.items] }),
    patch({ nextCursor: undefined }),
    patch({ count: "1", proof: "J-41" }),
    patch({ count: "1", proof: "J-42", nextCursor: undefined }),
    patch({ items: undefined, nextCursor: undefined }),
  ]) {
    page({ ...first, ...p });
    await screen.findByText(/未取得可核实的记录/);
    expect(screen.queryByText(/J-41/)).toBeNull();
    cleanup();
  }
});
test("同笔重复、冻结变化或旧金额混入后页必须重读", async () => {
  for (const second of [
    patch({ nextCursor: undefined }),
    { ...next, cashVersion: "85" },
    {
      ...next,
      capacity: {
        ...next.capacity,
        deposit: { ...next.capacity.deposit, withdrawal: "140", principal: "400" },
      },
    },
  ]) {
    page(first, second);
    fireEvent.click(await button("预存下一页"));
    await button("重读首页");
    expect(screen.queryByText(/J-42/)).toBeNull();
    cleanup();
  }
});

const operationId = "offset-1";
const claim: Command = {
  kind: "allocate",
  purpose: "DEPOSIT",
  sourceAccount: margin.account,
  party: id,
  asset: margin.asset,
  input: {
    source: margin.id,
    journal: margin.journal,
    amount: "200",
    obligationId: terms.id,
    expectedVersion: terms.version,
    cashVersion: terms.cashVersion,
    policyVersion: terms.policyVersion,
    reason: "已核对原始凭证",
  },
};
const saved = appliedOffset(operationId, "OP-1");
function invoice(patch: object) {
  return {
    ...saved,
    current: { ...saved.current, sources: [{ ...saved.current.sources[0], ...patch }] },
  };
}
function inspect(access: ReturnType<typeof operator>) {
  return transactions(access).inspect(new AbortController().signal);
}
test("同向同额的预存和普通收款用途独立，原用途与方向必须一致", () => {
  wire.obligation(requestBook);
  for (const patch of [
    { purpose: undefined },
    { purpose: "UNKNOWN" },
    { direction: "OUT" },
    { purpose: "DELIVERY" },
  ]) {
    expect(() => wire.obligation({ ...terms, sources: [{ ...margin, ...patch }] })).toThrow();
  }
  expect(() => wire.allocated(invoice({ direction: "OUT" }))).toThrow();
});
test("未获抵付权限时隐藏预存核销，普通收款仍可用", async () => {
  const access = operator({ grants: [...view, "SETTLEMENT_ALLOCATE"] });
  const service = transactions(access);
  expect(() => service.submit(claim)).toThrow("缺少操作授权");
  expect(access.request).not.toHaveBeenCalled();
  access.request
    .mockResolvedValueOnce(reply(requestBook))
    .mockResolvedValueOnce(reply(lotPage(false, false)));
  render(<Operations access={access} />);
  fireEvent.click(await button("履约核销"));
  fireEvent.change(screen.getByLabelText("履约单号"), { target: { value: terms.id } });
  fireEvent.click(await button("查询履约单号"));
  fireEvent.click(await button(/IN-41.*预存抵付/));
  await screen.findByText(/当前无预存抵付权限/);
  expect(screen.queryByLabelText(/本次核销金额/)).toBeNull();
  fireEvent.click(await button(/IN-43.*收款/));
  expect(screen.getByLabelText(/本次核销金额/)).toBeVisible();
  expect(screen.getByText("核销用途").nextElementSibling).toHaveTextContent("收款");
});
test("核销时明确本金影响，当前回执按用途与原币重新核查", async () => {
  const access = operator({ grants });
  access.request
    .mockResolvedValueOnce(reply(requestBook))
    .mockResolvedValueOnce(reply(lotPage(false, false)));
  render(<Operations access={access} />);
  fireEvent.click(await button("履约核销"));
  fireEvent.change(screen.getByLabelText("履约单号"), { target: { value: terms.id } });
  fireEvent.click(await button("查询履约单号"));
  fireEvent.click(await button(/IN-41.*预存抵付/));
  expect(screen.getByText("核销用途").nextElementSibling).toHaveTextContent("预存抵付");
  fireEvent.change(screen.getByLabelText(/本次核销金额/), { target: { value: "200" } });
  fireEvent.change(screen.getByLabelText("操作原因"), { target: { value: claim.input.reason } });
  fireEvent.click(await button("复核核销"));
  expect(screen.getByText("核销方向").nextElementSibling).toHaveTextContent("预存抵付");
  expect(screen.getByText("本金影响").nextElementSibling).toHaveTextContent("扣减预存本金");
  access.request
    .mockImplementationOnce(async (_path, opts) => {
      const body = JSON.parse(String(opts?.body));
      expect(body).toEqual({ ...claim.input, operationId: expect.any(String) });
      return reply(appliedOffset(body.operationId, "OP-1"));
    })
    .mockResolvedValueOnce(reply(requestBook))
    .mockResolvedValueOnce(reply(lotPage(false, false)));
  fireEvent.click(await button("确认核销"));
  await screen.findByText(/预存抵付 200 USDT.*IN-41.*已抵付部分从预存本金扣除/);
});
test("不接受与原快照不同的用途、客户或币种，原号 GET 同样核对", async () => {
  for (const mismatch of [
    invoice({ purpose: ordinary.purpose }),
    invoice({ purpose: undefined }),
    { ...saved, current: { ...saved.current, party: "other" } },
    { ...invoice({ asset: "USD" }), audit: { ...saved.audit, currency: "USD" } },
  ]) {
    const access = operator({ grants });
    access.request
      .mockResolvedValueOnce(reply(mismatch))
      .mockResolvedValueOnce(reply(mismatch))
      .mockResolvedValueOnce(reply(saved));
    expect((await transactions(access).submit(claim, operationId)).kind).toBe("unknown");
    expect((await inspect(access)).kind).toBe("unknown");
    expect(JSON.stringify(sessionStorage)).not.toContain("DEPOSIT");
    expect(await inspect(access)).toMatchObject({
      kind: "saved",
      message: expect.stringContaining("预存抵付 200 USDT"),
    });
    expect(access.request.mock.calls.map(([path]) => path)).toEqual([
      "/allocations",
      "/operations/offset-1",
      "/operations/offset-1",
    ]);
  }
});
test("旧回执未具用途仅提示按原单重查，禁止推断收款", async () => {
  const access = operator({ grants });
  pending(access.profile, "operations").reserve(operationId, "settlement");
  access.request.mockResolvedValueOnce(reply(invoice({ purpose: undefined })));
  const result = await inspect(access);
  expect(result).toMatchObject({
    kind: "saved",
    message: expect.stringContaining("历史回执未附用途"),
  });
  expect(JSON.stringify(result)).not.toMatch(/预存抵付|收款/);
});
