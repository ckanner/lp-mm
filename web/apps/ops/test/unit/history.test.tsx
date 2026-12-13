import * as wire from "@lpmm/contracts/operations";
import { Supervision } from "@lpmm/operations/Supervision";
import { pending } from "@lpmm/session/pending";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import sample from "../../../../test/fixtures/operations.json";
import pages from "../../../../test/fixtures/reconciliation-pages.json";
import { business, closedReview, wide } from "../../../../test/opsBusiness";
import { receipt, reviewOutcome } from "../../../../test/opsReceipts";
import { archive, largeOrder } from "../../../../test/reviewPages";
import { monitoring } from "../../src/live/monitoring";
import { checked } from "../../src/live/movements";
import Operations from "../../src/live/Operations";
import { transactions } from "../../src/live/transactions";
import { operator, reply } from "../operator";

afterEach(() => sessionStorage.clear());
const { batch, batches } = sample;
const row = checked(pages.first.findings[0]);
const latest = checked(row.notes[0]);
const scope = [...wide, "RECON_READ", "RECON_FOLLOWUP"];
const review = [...wide, "EXTERNAL_READ", "EXTERNAL_REVIEW"];
const signal = new AbortController().signal;
const click = async (name: string | RegExp) =>
  fireEvent.click(await screen.findByRole("button", { name }));
const edit = (name: string | RegExp, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } });
const paths = (c: ReturnType<typeof operator>) => c.request.mock.calls.map(([path]) => path);

test.each(["ACK", "VERIFY", "DUPLICATE", "EXECUTION_MISMATCH"])(
  "查回历史核查结果 %s 后只读原外单的最新状态",
  async (status) => {
    const client = operator({ grants: review });
    pending(client.profile, "operations").reserve(sample.reviewed.operationId, "review");
    client.request
      .mockResolvedValueOnce(reply(reviewOutcome(status)))
      .mockResolvedValueOnce(reply(closedReview));
    render(<Operations access={client} />);
    await click("查询原操作");
    await screen.findByText(/撤余已确认/);
    expect(screen.getByLabelText("外单号")).toHaveValue("H-7016");
    expect(screen.getByRole("status")).toHaveTextContent(
      status === "EXECUTION_MISMATCH" ? "保留占用" : "已核实操作回执",
    );
    expect(paths(client)).toEqual(["/operations/review-01", "/external-orders/H-7016/review"]);
    expect(client.request.mock.calls.every(([, o]) => !o?.body)).toBe(true);
    expect(sessionStorage.length).toBe(0);
  },
);
test("回查外单或跟进必须核对审核对象与当前读写权限", async () => {
  // A mismatched first page must stop before any request for another order.
  const head = archive(largeOrder(51, null), 0, "review-wrong-order");
  const reader = operator({ grants: review });
  pending(reader.profile, "operations").reserve(head.operationId, "review");
  reader.request.mockResolvedValueOnce(
    reply({ ...head, audit: { ...head.audit, resourceId: "H-9999" } }),
  );
  expect((await transactions(reader).inspect(signal)).kind).toBe("unknown");
  expect(paths(reader)).toEqual([`/operations/${head.operationId}`]);
  expect(transactions(reader).current()?.operationId).toBe(head.operationId);
  sessionStorage.clear();
  for (const [page, grants, body] of [
    ["review", review, sample.reviewed],
    ["differences", scope, pages.follow],
  ] as const) {
    for (const missing of grants) {
      const client = operator({ grants: grants.filter((g) => g !== missing) });
      pending(client.profile, "operations").reserve(body.operationId, page);
      expect(() => transactions(client).inspect(signal)).toThrow("授权已失效");
      expect(client.request).not.toHaveBeenCalled();
      sessionStorage.clear();
    }
    const client = operator({ grants });
    pending(client.profile, "operations").reserve(body.operationId, page);
    client.request.mockResolvedValueOnce(
      reply({ ...body, audit: { ...body.audit, resourceId: "OTHER" } }),
    );
    expect((await transactions(client).inspect(signal)).kind).toBe("unknown");
    expect(transactions(client).current()?.operationId).toBe(body.operationId);
    sessionStorage.clear();
  }
});
test("外单编号即便与审计相符，格式错误也不应打开详情", async () => {
  const client = operator({ grants: review });
  pending(client.profile, "operations").reserve(sample.reviewed.operationId, "review");
  client.request.mockResolvedValueOnce(
    reply({
      ...sample.reviewed,
      current: { ...sample.reviewed.current, externalId: "H-0" },
      audit: { ...sample.reviewed.audit, resourceId: "H-0" },
    }),
  );
  expect((await transactions(client).inspect(signal)).kind).toBe("unknown");
  expect(paths(client)).toEqual(["/operations/review-01"]);
});
test("原号查询不能用串批、错误格式、同张凭据重复操作的差异回执解锁", async () => {
  const client = operator({ grants: scope }),
    service = transactions(client);
  pending(client.profile, "operations").reserve(pages.follow.operationId, "differences");
  for (const patch of [
    { batch: "B-883" },
    { id: "K-801-1" },
    { id: "D-801-00" },
    { notes: [latest, latest] },
    { notes: [{ ...latest, actor: "OTHER" }] },
  ]) {
    const finding = { ...row, ...patch };
    client.request.mockResolvedValueOnce(
      reply({ ...pages.follow, finding, audit: { ...pages.follow.audit, resourceId: finding.id } }),
    );
    expect((await service.inspect(signal)).kind).toBe("unknown");
  }
  expect(service.current()?.operationId).toBe(pages.follow.operationId);
});
test("跨页跟进后精确重读同一项，不得退回首页另一批次", async () => {
  const client = operator({ grants: scope });
  const newer = { ...batch, id: "B-802", findingCount: "0", findings: [] };
  const first = {
    ...batches,
    items: [{ ...batches.items[0], id: newer.id, findingCount: "0" }],
    nextCursor: "older",
  };
  let key = "";
  client.request.mockImplementation(async (path, opts) => {
    if (path.endsWith("/notes")) {
      key = JSON.parse(checked(opts?.body)).operationId;
      return reply(receipt("follow", key));
    }
    if (path.endsWith("/B-802")) return reply(newer);
    if (path.endsWith("/B-801"))
      return reply(key ? (opts?.query?.has("findingId") ? pages.focused : pages.first) : batch);
    return reply(opts?.query?.get("cursor") ? batches : first);
  });
  render(<Operations access={client} />);
  await click("批次列表下一页");
  fireEvent.click(await screen.findByText(/D-801-1/));
  edit("补充凭据编号", "EX-9");
  edit("操作原因", "已核对原始凭证");
  await click("复核跟进");
  await click("确认跟进");
  await screen.findByText(/已核实操作回执/);
  expect(await screen.findByRole("heading", { name: /B-.+/ })).toHaveTextContent("B-801");
  expect(paths(client).slice(-2)).toEqual([
    "/reconciliations/B-801/findings/D-801-1/notes",
    "/reconciliations/B-801",
  ]);
  expect(client.request.mock.calls.at(-1)?.[1]?.query?.toString()).toBe(
    "findingId=D-801-1&limit=30",
  );
  expect(screen.queryByText(/原始证据游标/)).toBeNull();
  expect(screen.getByText(/原后续报告已归档/)).toBeVisible();
  await click("查看全批");
  await screen.findByText(/原始证据游标 ·/);
  expect(client.request.mock.calls.at(-1)?.[1]?.query?.toString()).toBe("limit=30");
  await click("返回批次列表");
  await screen.findByText("本批次没有已记录的差异。");
});
test("查回跟进后只看该项，分段备注保留最新凭据和前后翻页，陈旧游标重读同一项", async () => {
  const client = operator({ grants: scope });
  pending(client.profile, "operations").reserve(pages.follow.operationId, "differences");
  for (const body of [pages.follow, pages.focused, pages.second, pages.focused])
    client.request.mockResolvedValueOnce(reply(body));
  client.request
    .mockResolvedValueOnce(reply({ code: "VERSION_CONFLICT", requestId: "R-1" }, 409))
    .mockResolvedValueOnce(reply(pages.focused));
  render(<Operations access={client} />);
  await click("查询原操作");
  await screen.findByText(latest.reason);
  edit("操作原因", "旧页草稿");
  await click("下一页");
  expect(await screen.findByText(/证据 EX-9/)).toBeVisible();
  expect(screen.getByText("最近跟进依据").nextElementSibling).toHaveTextContent("EX-10");
  expect(screen.queryByText(latest.reason)).toBeNull();
  expect(screen.getByLabelText("操作原因")).toHaveValue("");
  await click("上一页");
  await screen.findByText(latest.reason);
  await click("下一页");
  expect(await screen.findByRole("alert")).toHaveTextContent("批次记录已变化");
  expect(screen.queryByText(latest.reason)).toBeNull();
  await click("重读首页");
  expect(await screen.findByText(latest.reason)).toBeVisible();
  expect(paths(client)).toEqual([
    "/operations/follow-02",
    ...Array(5).fill("/reconciliations/B-801"),
  ]);
  expect(
    client.request.mock.calls.slice(1).every(([, o]) => o?.query?.get("findingId") === row.id),
  ).toBe(true);
});
test("大批次 160 条短备注的原始包超过上限，分段后逐项可达且无重复", async () => {
  const records = Array.from({ length: 160 }, (_, i) => ({
    ...row,
    id: `D-801-${i + 1}`,
    notes: [{ ...latest, operationId: `op-${i + 1}` }],
  }));
  const bulk = { ...batch, findingCount: "160", findings: records };
  expect(wire.batch(bulk).findings).toHaveLength(160);
  expect(new TextEncoder().encode(JSON.stringify(bulk)).length).toBeGreaterThan(65536);
  expect(() => wire.read(wire.batch, JSON.stringify(bulk))).toThrow();
  const client = operator({ role: "ops-reader", grants: scope });
  client.request.mockResolvedValueOnce(
    reply({ ...batches, items: [{ ...batches.items[0], findingCount: "160" }] }),
  );
  const parts: Array<typeof bulk & { nextCursor: string }> = [
    { ...bulk, findings: [], nextCursor: "step-0" },
  ];
  for (let i = 0; i < records.length; i += 30)
    parts.push({
      ...bulk,
      cursors: [],
      findings: records.slice(i, i + 30),
      nextCursor: i + 30 < records.length ? `step-${i + 30}` : "",
    });
  for (const page of parts) client.request.mockResolvedValueOnce(reply(page));
  render(<Operations access={client} />);
  await screen.findByText(/原始证据游标 ·/);
  expect(screen.getByText(/本页只含原始证据游标/)).toBeVisible();
  for (let i = 0; i < records.length; i += 30) {
    await click("下一页");
    await screen.findByText(new RegExp(`D-801-${i + 1}\\D`));
    expect(screen.getAllByText(/D-801-\d+/)).toHaveLength(Math.min(30, records.length - i));
    expect(screen.queryByText("补充凭据编号")).toBeNull();
  }
  expect(screen.getByRole("button", { name: "下一页" })).toBeDisabled();
  expect(client.request.mock.calls.slice(1).map(([, opt]) => opt?.query?.get("cursor"))).toEqual([
    null,
    "step-0",
    "step-30",
    "step-60",
    "step-90",
    "step-120",
    "step-150",
  ]);
});
test("按差异直查后拒绝错对象、附带游标原文、超页宽或不合规的下一页", async () => {
  for (const patch of [
    { findings: [{ ...row, id: "D-801-9" }] },
    { findings: [] },
    { cursors: batch.cursors },
    {
      findings: [
        {
          ...row,
          notes: Array.from({ length: 31 }, (_, i) => ({ ...latest, operationId: `n-${i}` })),
        },
      ],
    },
    { nextCursor: "n".repeat(129) },
    { summaryOnly: true },
    { findingCount: "0" },
  ]) {
    const client = operator({ grants: scope });
    pending(client.profile, "operations").reserve(pages.follow.operationId, "differences");
    client.request
      .mockResolvedValueOnce(reply(pages.follow))
      .mockResolvedValueOnce(reply({ ...pages.focused, ...patch }));
    render(<Operations access={client} />);
    await click("查询原操作");
    expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实");
    expect(screen.queryByLabelText("操作原因")).toBeNull();
    cleanup();
  }
});
test("分段差异拒绝漏明细、错误批次、大于三十项、空页及乱序编号", async () => {
  const manyNotes = Array.from({ length: 30 }, (_, i) => ({ ...latest, operationId: `n-${i}` }));
  for (const data of [
    { ...batch, findings: [], cursors: [], nextCursor: "more" },
    { ...batch, findings: [] },
    { ...batch, findings: [{ ...row, id: "D-999-1" }] },
    { ...batch, findings: [{ ...row, notes: [latest, latest] }] },
    { ...batch, findings: [{ ...row, notes: manyNotes }] },
    {
      ...batch,
      findings: [
        {
          ...row,
          notes: [
            { ...latest, at: "2026-12-12T10:00:00.000Z" },
            { ...latest, operationId: "n-other" },
          ],
        },
      ],
    },
    { ...batch, id: "B-88" },
    { ...batch, findingCount: "2", nextCursor: "more" },
    { ...batch, owner: "OTHER" },
  ]) {
    const client = operator({ grants: scope });
    client.request.mockResolvedValueOnce(reply(batches)).mockResolvedValueOnce(reply(data));
    render(<Operations access={client} />);
    expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实");
    expect(screen.queryByText(latest.reason)).toBeNull();
    cleanup();
  }
});
test("分段差异的截点、版本、历史和证明跨页一致，拒绝重复备注及缺漏", async () => {
  const recent = { ...pages.first, findings: [row] };
  const older = checked(pages.second.findings[0]);
  for (const [first, second] of [
    [recent, { ...pages.second, findings: [row] }],
    [recent, { ...pages.second, findings: [{ ...older, version: "4" }] }],
    [recent, { ...pages.second, findings: [{ ...older, proof: "DIFFERENT" }] }],
    [recent, { ...pages.second, findings: [{ ...older, id: "D-801-2" }] }],
    [
      recent,
      {
        ...pages.second,
        findings: [
          {
            ...older,
            notes: [{ ...latest, at: "2026-12-12T14:03:00.000Z", operationId: "n-other" }],
          },
        ],
      },
    ],
    [recent, { ...pages.second, checks: [] }],
    [
      { ...recent, findings: [] },
      {
        ...pages.second,
        cursors: [{ venue: "A", account: "other", cursor: "more" }],
        findings: [],
      },
    ],
  ] as const) {
    const client = operator({ grants: scope });
    client.request
      .mockResolvedValueOnce(reply(batches))
      .mockResolvedValueOnce(reply(first))
      .mockResolvedValueOnce(reply(second));
    render(<Operations access={client} />);
    await click("下一页");
    expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实");
    expect(screen.getByText("重读首页")).toBeVisible();
    cleanup();
  }
});
test("穿透大批次仅展示摘要，可按原批次直查且无权不显示详情", async () => {
  const client = operator({ grants: business });
  client.request
    .mockResolvedValueOnce(reply(sample.risk))
    .mockResolvedValueOnce(reply(pages.summary))
    .mockResolvedValueOnce(reply(batch));
  render(<Operations access={client} />);
  await click("风险监控");
  await click("穿透 H-7016");
  expect(await screen.findByText(/仅含批次摘要/)).toBeVisible();
  expect(screen.queryByText(/本批次未记录具体差异/)).toBeNull();
  await click(/查看对账批次 B-801/);
  await screen.findByText(/D-801-1/);
  expect(paths(client)).toEqual(["/risk", "/traces/H-7016", "/reconciliations/B-801"]);
  expect(client.request.mock.calls.at(-1)?.[1]?.query?.toString()).toBe("limit=30");
  expect(screen.getByRole("button", { name: "返回批次列表" })).toBeVisible();
});
test("穿透摘要禁止混载详情、错误批次、版本漂移、伪装全量及泄漏游标", async () => {
  const client = operator(),
    gateway = monitoring(client);
  for (const patch of [
    { id: "Q-1" },
    { nextCursor: "page-2" },
    { summaryOnly: false },
    { cursors: batch.cursors },
    { findings: batch.findings },
  ]) {
    client.request.mockResolvedValueOnce(
      reply({ ...pages.summary, batch: { ...pages.summary.batch, ...patch } }),
    );
    await expect(gateway.trace("H-7016", signal)).rejects.toThrow();
  }
  client.request.mockResolvedValueOnce(
    reply({ ...sample.trace, batch: { ...batch, findings: [] } }),
  );
  await expect(gateway.trace("H-7016", signal)).rejects.toThrow();
});
test("风险差异过大按原批次开详情，明细与穿透均可核实币对和未换算的差值", async () => {
  const client = operator({ grants: [...scope, "RISK_READ"] });
  client.request
    .mockResolvedValueOnce(reply(pages.risk))
    .mockResolvedValueOnce(reply(pages.pairBatch));
  render(<Operations access={client} />);
  expect(await screen.findByText(/全批 123 项差异/)).toBeVisible();
  expect(screen.queryByText("暂无差异记录")).toBeNull();
  await click("查看对账批次 B-801");
  fireEvent.click(await screen.findByText(/D-801-1/));
  expect(screen.getByText("核对对象").nextElementSibling).toHaveTextContent("BTC/USDT");
  expect(screen.getByText("差额").nextElementSibling?.textContent).toBe("0.01");
  expect(paths(client)).toEqual(["/risk", "/reconciliations/B-801"]);
  const view = operator();
  view.request.mockResolvedValueOnce(reply({ ...sample.trace, batch: pages.pairBatch }));
  expect((await monitoring(view).trace("H-7016", signal))?.batch?.checks[0]?.state).toBe(
    "DIFFERENCE",
  );
});
test("原批次同场所同币对多项差异均显示，不把币对当作差值单位", async () => {
  const warnings = vi.spyOn(console, "error");
  const client = operator({ grants: [...scope, "RISK_READ"] });
  const difference = checked(pages.riskItems.differences[0]);
  const differences = [...pages.riskItems.differences, difference];
  client.request.mockResolvedValueOnce(reply({ ...pages.riskItems, differences }));
  render(<Operations access={client} />);
  expect(await screen.findAllByText(/alpha · BTC\/USDT/)).toHaveLength(3);
  expect(screen.getAllByText("0.01")).toHaveLength(2);
  expect(screen.queryByText(/0.01 BTC\/USDT/)).toBeNull();
  expect(warnings).not.toHaveBeenCalled();
});
test("独立风险面板仅提示摘要，没有跳转时不显示无效入口", async () => {
  const client = operator();
  client.request.mockResolvedValueOnce(reply(pages.risk));
  render(<Supervision gateway={monitoring(client)} visit={vi.fn()} />);
  expect(await screen.findByText("全批 123 项差异")).toBeVisible();
  expect(screen.queryByRole("button", { name: /查看对账批次/ })).toBeNull();
});
test("风险页拒绝无权明细、无权摘要、混载与错误对象", async () => {
  const client = operator({ grants: [...wide, "RISK_READ"] });
  const request = monitoring(client);
  for (const body of [pages.risk, sample.risk]) {
    client.request.mockResolvedValueOnce(reply(body));
    await expect(request.risk(signal)).rejects.toThrow();
  }
  client.request.mockResolvedValueOnce(reply({ ...sample.risk, differences: [] }));
  render(<Operations access={client} />);
  await screen.findByText("外单 H-7016");
  expect(screen.queryByRole("button", { name: /穿透 H-7016|查看外单 H-7016/ })).toBeNull();
  expect(screen.queryByRole("heading", { name: "对账差异" })).toBeNull();
  expect(screen.queryByText(/暂无差异记录/)).toBeNull();
  const allowed = operator();
  const line = checked(pages.riskItems.differences[0]);
  for (const body of [
    { ...pages.risk, differences: [line] },
    { ...pages.risk, differenceSummary: { batch: "H-1", findingCount: "1" } },
    { ...pages.risk, differenceSummary: { batch: "B-1", findingCount: "01" } },
    { ...pages.riskItems, differences: [{ ...line, asset: "BTC/###" }] },
    { ...pages.riskItems, differences: Array(101).fill(line) },
  ]) {
    allowed.request.mockResolvedValueOnce(reply(body));
    await expect(monitoring(allowed).risk(signal)).rejects.toThrow();
  }
});
test("缺核对对象时明示未指定，缺少观测差额不得显示为零", async () => {
  const client = operator({ grants: scope });
  const findings = batch.findings.map((x) => ({ ...x, asset: "", difference: null }));
  client.request
    .mockResolvedValueOnce(reply(batches))
    .mockResolvedValueOnce(reply({ ...batch, findings }));
  render(<Operations access={client} />);
  fireEvent.click(await screen.findByText(/D-801-1/));
  expect(screen.getByText("核对对象").nextElementSibling).toHaveTextContent("未指定");
  expect(screen.getByText("差额").nextElementSibling).toHaveTextContent("未知");
});
