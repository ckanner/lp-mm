import * as wire from "@lpmm/contracts/operations";
import { pending } from "@lpmm/session/pending";
import { afterEach, expect, test, vi } from "vitest";
import sample from "../../../../test/fixtures/operations.json";
import {
  archive,
  externalId,
  externalScope,
  largeOrder,
  later,
  part,
  required,
  reviewPath,
  reviewReason,
  time,
} from "../../../../test/reviewPages";
import { checkCase, reviewReader } from "../../src/live/reviewPages";
import { type Command, transactions } from "../../src/live/transactions";
import { operator, reply } from "../operator";

const signal = new AbortController().signal;
const command: Command = {
  kind: "review",
  clientId: sample.reviewCase.clientId,
  externalId,
  input: { proof: sample.reviewCase.proof, expectedVersion: "3", reason: reviewReason },
};
const operatorWithScope = () => operator({ grants: [...externalScope] });
const key = "review-long-1";
afterEach(() => sessionStorage.clear());
const row = largeOrder(51, 101);
const first = part(row, 0),
  middle = part(row, 50),
  last = part(row, 100);

test("每页双侧条数、页宽上界、游标用途和偏移由协议逐一检查", () => {
  expect(wire.reviewCase(first).page).toEqual(first.page);
  const max = { ...first.page, previewCount: 2 ** 31 - 1 };
  expect(wire.reviewCase({ ...first, page: max }).page).toEqual(max);
  expect(wire.reviewCase(middle).fills).toHaveLength(1);
  expect(wire.reviewCase(last).fills).toHaveLength(0);
  expect(() => checkCase(wire.reviewCase(first), externalId)).toThrow();
  for (const change of [
    { source: "RECEIPT" },
    { snapshot: "A".repeat(64) },
    { snapshot: "a".repeat(63) },
    { offset: -1 },
    { take: 0 },
    { take: 51 },
    { take: 49.5 },
    { take: "50" },
    { previewCount: null },
    { previewCount: 2 ** 31 },
    { bookedCount: 2 ** 31 },
    { bookedCount: Number.MAX_SAFE_INTEGER + 1 },
    { bookedCount: 49 },
    { previewCount: 49 },
    { nextCursor: "" },
    { nextCursor: `L.50.${"a".repeat(64)}` },
    { nextCursor: first.page.nextCursor.replace("L.", "R.") },
    { nextCursor: first.page.nextCursor.replace("50", "49") },
    { nextCursor: first.page.nextCursor.replace("50", "050") },
    { nextCursor: `${first.page.nextCursor}x` },
    { nextCursor: undefined },
    { misc: "bad" },
  ])
    expect(() => wire.reviewCase({ ...first, page: { ...first.page, ...change } })).toThrow();
  for (const item of [
    { ...last, page: { ...last.page, take: 2 } },
    { ...last, page: { ...last.page, source: "RECEIPT" } },
    { ...last, page: { ...last.page, nextCursor: first.page.nextCursor } },
    { ...last, fills: middle.fills },
    { ...middle, preview: null, proof: "", checkedAt: null },
    { ...middle, preview: { ...middle.preview, fills: [] } },
    { ...middle, fills: [] },
    { ...part(row, 100), preview: null, proof: "", checkedAt: null },
    part(row, 0, "LIVE", 51),
  ])
    expect(() => wire.reviewCase(item)).toThrow();
  expect(() => wire.reviewed({ ...sample.reviewed, current: first })).toThrow();
  expect(() => wire.reviewCase(part(row, 0, "RECEIPT"))).toThrow();
  const packet = JSON.stringify(first);
  expect(() =>
    wire.read(wire.reviewCase, packet.replace('"offset":0', '"offset":0,"offset":0')),
  ).toThrow();
  expect(() => wire.read(wire.reviewCase, packet.padEnd(65537))).toThrow();
});

test.each([
  [0, 556],
  [275, 275],
  [999, 21],
  [111, 501],
  [47, 999],
  [541, null],
] as const)("双侧各自保留原始顺序并按实际页宽续读 %s / %s", async (booked, observed) => {
  const order = largeOrder(booked, observed),
    user = operatorWithScope();
  expect(new TextEncoder().encode(JSON.stringify(order)).length).toBeGreaterThan(65536);
  const queries = [""];
  const max = Math.max(booked, observed ?? 0);
  for (let i = 0; i < max; ) {
    const frame = part(order, i, "LIVE", i === 0 ? 37 : 50);
    const data = reply({ ...frame, asOf: i === 0 ? time : later });
    expect(new TextEncoder().encode(data.body).length).toBeLessThanOrEqual(65536);
    user.request.mockResolvedValueOnce(data);
    if (frame.page.nextCursor) queries.push(`cursor=${frame.page.nextCursor}`);
    i += frame.page.take;
  }
  const progress = vi.fn();
  const result = await reviewReader(user, signal, progress).live(externalId);
  expect(result).toEqual(order);
  expect(progress).toHaveBeenCalledTimes(queries.length - 1);
  expect(
    user.request.mock.calls.map(([path, opts]) => [path, opts?.query?.toString(), opts?.body]),
  ).toEqual(queries.map((q) => [reviewPath, q, undefined]));
});

test("版本、同版换件、读时回退、页缺失、连续偏移与全局重复号单独拒绝", async () => {
  async function attempt(...pages: unknown[]) {
    const user = operatorWithScope();
    for (const item of pages) user.request.mockResolvedValueOnce(reply(item));
    await expect(reviewReader(user, signal).live(externalId)).rejects.toThrow();
    return user.request.mock.calls.length;
  }
  const old = { ...middle, asOf: "2026-12-12T13:00:59.000Z" };
  const observed = required(middle.preview);
  const duplicate = { ...required(first.preview?.fills[0]) };
  for (const next of [
    { ...middle, revision: "4" },
    { ...middle, proof: "P-2" },
    { ...middle, clientId: "H-another" },
    { ...middle, checkedAt: later },
    { ...middle, venue: "OTHER" },
    { ...middle, externalId: "H-9" },
    old,
    { ...middle, preview: { ...observed, remoteId: "other-remote" } },
    { ...middle, preview: { ...observed, at: later } },
    { ...middle, page: { ...middle.page, snapshot: "f".repeat(64) } },
    { ...middle, page: { ...middle.page, previewCount: 102 } },
    row,
    last,
    first,
  ]) {
    wire.reviewCase(next);
    expect(await attempt(first, next)).toBe(2);
  }
  expect(await attempt({ ...first, externalId: "H-2" })).toBe(1);
  expect(await attempt(middle)).toBe(1);
  expect(await attempt(first, middle)).toBe(3);
  await attempt(first, { ...middle, fills: [first.fills[0]] }, last);
  await attempt(first, middle, { ...last, preview: { ...last.preview, fills: [duplicate] } });
  for (const comparison of ["DIFFERENT", "SAME"]) {
    const tail = structuredClone(last);
    required(tail.preview?.fills[0]).comparison = comparison;
    expect(await attempt(first, middle, tail)).toBe(3);
  }
  const unmatched = structuredClone(first);
  required(unmatched.preview?.fills[0]).comparison = "NEW";
  expect(await attempt(unmatched, middle, last)).toBe(3);
  for (const changed of [
    { ...row, confirmed: "0.00052", held: "0.09948" },
    { ...row, preview: { ...required(row.preview), filled: "0.00102" } },
  ])
    await attempt(part(changed, 0), part(changed, 50), part(changed, 100));
  await attempt(first, { ...middle, asOf: later }, last);
});

test("授权、主体、角色、到期或页面取消时丢弃进行中的记录", async () => {
  for (const patch of [
    { authorizationVersion: "9" },
    { principal: "OP-9" },
    { organization: "ORG-2" },
    { role: "ops-reader" },
    { grants: externalScope.slice(0, 2) },
  ]) {
    const user = operatorWithScope();
    user.request.mockResolvedValueOnce(reply(first)).mockImplementationOnce(async () => {
      Object.assign(user.profile, patch);
      return reply(middle);
    });
    await expect(reviewReader(user, signal).live(externalId)).rejects.toThrow();
    expect(user.request).toHaveBeenCalledTimes(2);
  }
  const expired = operator({ expiresAt: "2024-03-01T00:00:00.000Z" });
  await expect(reviewReader(expired, signal).live(externalId)).rejects.toThrow();
  expect(expired.request).not.toHaveBeenCalled();
  const user = operatorWithScope(),
    controller = new AbortController();
  user.request.mockResolvedValueOnce(reply(first));
  await expect(
    reviewReader(user, controller.signal, () => controller.abort()).live(externalId),
  ).rejects.toThrow();
  expect(user.request).toHaveBeenCalledTimes(1);
});

const saved = largeOrder(541, null);
test("超限 POST 只提交一次，续读完整历史并核对每页原号，旧版 JSONB 字段顺序也可恢复", async () => {
  const user = operatorWithScope(),
    service = transactions(user);
  const progress = vi.fn();
  const reader = transactions(user, "operations", "0", progress);
  const requests = Array.from({ length: 11 }, (_, index) => archive(saved, index * 50, key));
  expect(JSON.stringify({ ...requests[0], current: saved }).length).toBeGreaterThan(65536);
  for (const frame of requests)
    user.request.mockResolvedValueOnce(
      reply({
        ...frame,
        audit: Object.fromEntries(Object.entries(frame.audit).reverse()),
        current: Object.fromEntries(Object.entries(frame.current).reverse()),
      }),
    );
  const result = await reader.submit(command, key);
  expect(result.kind).toBe("saved");
  if (result.kind === "unknown") throw Error("回执未读完");
  expect(result.review?.current).toEqual(saved);
  expect(service.current()).toBeUndefined();
  expect(progress).toHaveBeenCalledTimes(10);
  const [write, ...reads] = user.request.mock.calls;
  expect(write?.[0]).toBe(reviewPath);
  expect(JSON.parse(required(write?.[1]?.body))).toEqual({ ...command.input, operationId: key });
  expect(reads.map(([path, opts]) => [path, opts?.body, opts?.query?.toString()])).toEqual(
    requests
      .slice(0, -1)
      .map((item) => [`/operations/${key}`, undefined, `cursor=${item.current.page.nextCursor}`]),
  );
});

test("换主体或回执身份、头部、归档时点、尾页或读权不一致，保留原号直至重查完整", async () => {
  const user = operatorWithScope(),
    gateway = transactions(user),
    complete = largeOrder(51, null);
  const head = archive(complete, 0, key),
    end = archive(complete, 50, key);
  user.request.mockResolvedValueOnce(reply(head)).mockResolvedValueOnce(reply({}, 403));
  expect((await gateway.submit(command, key)).kind).toBe("unknown");
  expect(Object.values(sessionStorage)).toEqual([JSON.stringify([key, "review"])]);
  for (const invalid of [
    reply({ ...end, operationId: "other" }),
    reply({ ...end, revision: "9" }),
    reply({ ...end, status: "ACK" }),
    reply({ ...end, audit: { ...end.audit, reason: "核对其他订单" } }),
    reply({ ...end, audit: { ...end.audit, actor: "OTHER" } }),
    reply({ ...end, current: { ...end.current, asOf: later } }),
    reply({ ...end, current: { ...end.current, fills: [head.current.fills[1]] } }),
    reply({ ...end, current: { ...end.current, page: { ...end.current.page, source: "LIVE" } } }),
    reply({ ...end, current: complete }),
    reply(head),
    reply({ requestId: "R-1", code: "VERSION_CONFLICT" }, 409),
    reply({ requestId: "R-2", code: "OPERATION_MISMATCH" }, 409),
    reply({}, 503),
  ]) {
    user.request.mockResolvedValueOnce(reply(head)).mockResolvedValueOnce(invalid);
    expect((await gateway.inspect(signal)).kind).toBe("unknown");
    expect(gateway.current()?.operationId).toBe(key);
  }
  user.request.mockResolvedValueOnce(reply({ ...head, audit: { ...head.audit, actor: "OTHER" } }));
  const calls = user.request.mock.calls.length;
  expect((await gateway.inspect(signal)).kind).toBe("unknown");
  expect(user.request).toHaveBeenCalledTimes(calls + 1);
  for (const grant of externalScope) {
    const scoped = operator({ grants: externalScope.filter((g) => g !== grant) });
    expect(() => transactions(scoped).inspect(signal)).toThrow("授权已失效");
    expect(scoped.request).not.toHaveBeenCalled();
  }
  const controller = new AbortController();
  user.request.mockResolvedValueOnce(reply(head)).mockImplementationOnce(async () => {
    controller.abort();
    return reply(end);
  });
  expect((await gateway.inspect(controller.signal)).kind).toBe("unknown");
  expect(gateway.current()?.operationId).toBe(key);
  user.request.mockResolvedValueOnce(reply(head)).mockResolvedValueOnce(reply(end));
  expect((await gateway.inspect(signal)).kind).toBe("saved");
  expect(gateway.current()).toBeUndefined();
  expect(user.request.mock.calls.filter(([, opts]) => opts?.body)).toHaveLength(1);
});

test("归档 409 核查冲突保留原申请，只读取对应冻结回执，不能当作普通拒单或成功", async () => {
  const user = operatorWithScope(),
    gateway = transactions(user);
  user.request.mockResolvedValueOnce(reply({ code: "EXECUTION_MISMATCH", requestId: "R-1" }, 409));
  expect(await gateway.submit(command, key)).toMatchObject({
    kind: "unknown",
    note: expect.stringMatching(/保留原占用/),
  });
  expect(() => gateway.submit(command)).toThrow("先核查原操作");
  const quarantined = { ...largeOrder(8, null), state: "UNVERIFIED" };
  user.request.mockResolvedValueOnce(
    reply({ ...archive(quarantined, 0, key), status: "EXECUTION_MISMATCH" }),
  );
  expect(await gateway.inspect(signal)).toMatchObject({
    kind: "rejected",
    message: expect.stringContaining("已记录核查冲突"),
  });
  expect(gateway.current()).toBeUndefined();
  expect(user.request.mock.calls.map(([path]) => path)).toEqual([reviewPath, `/operations/${key}`]);
});

test("历史域保留小件与大件旧回执，两项缺省不补今日数据", async () => {
  const user = operatorWithScope(),
    gateway = transactions(user);
  const current = largeOrder(52, null);
  const { clientId: _client, preview: _preview, ...legacy } = current;
  for (const offsets of [[0, 50], [0]]) {
    pending(user.profile, "operations").reserve(key, "review");
    for (const offset of offsets) {
      const frame = archive(current, offset, key);
      const { clientId: _key, preview: _pending, ...old } = frame.current;
      user.request.mockResolvedValueOnce(
        reply({ ...frame, current: offsets.length === 2 ? old : legacy }),
      );
    }
    const outcome = await gateway.inspect(signal);
    if (outcome.kind === "unknown") throw Error("缺历史回执");
    expect(outcome.review?.current).toEqual(legacy);
    expect(gateway.current()).toBeUndefined();
  }
});
test("单条记录过大要人工核查原号，投递错误不能当作未提交", async () => {
  const user = operatorWithScope(),
    gateway = transactions(user);
  const denied = reply({ code: "REPORT_TOO_LARGE", requestId: "R-17" }, 422);
  const unavailable = { kind: "unknown", note: expect.stringContaining("原号人工核查") };
  user.request.mockResolvedValueOnce(denied);
  expect(await gateway.submit(command, key)).toMatchObject(unavailable);
  expect(gateway.current()?.operationId).toBe(key);
  user.request.mockResolvedValueOnce(denied);
  expect(await gateway.inspect(signal)).toMatchObject(unavailable);
  user.request.mockResolvedValueOnce(reply(archive(saved, 0, key))).mockResolvedValueOnce(denied);
  expect(await gateway.inspect(signal)).toMatchObject(unavailable);
  user.request
    .mockResolvedValueOnce(reply(archive(saved, 0, key)))
    .mockResolvedValueOnce(reply({ code: "VERSION_CONFLICT", requestId: "R-18" }, 409));
  expect(await gateway.inspect(signal)).toMatchObject({
    kind: "unknown",
    note: expect.stringContaining("按原号重新读取"),
  });
  expect(gateway.current()?.operationId).toBe(key);
  user.request.mockResolvedValueOnce(denied);
  await expect(reviewReader(user, signal).live(externalId)).rejects.toThrow("原号人工核查");
  expect(user.request.mock.calls.filter(([, opts]) => opts?.body)).toHaveLength(1);
});
