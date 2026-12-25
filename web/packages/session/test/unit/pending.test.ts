import { afterEach, expect, test } from "vitest";
import { pending } from "../../src/pending";
import { session } from "../samples";

afterEach(() => sessionStorage.clear());
test("只存原操作号、固定页码和身份键，同主体续期必须先查原号", () => {
  const user = session("operator"),
    recorder = pending(user, "operations");
  expect(recorder.read()).toBeUndefined();
  recorder.reserve("U7", "settlement");
  const same = pending({ ...user, authorizationVersion: "9", grants: [] }, "operations");
  expect(same.read()).toEqual({ operationId: "U7", page: "settlement" });
  expect(() => same.reserve("U8", "cash")).toThrow("先核查原操作");
  expect(Object.keys(sessionStorage)).toEqual(['lpmm:operations:["ORG-1","P-07","operator",""]']);
  expect(Object.values(sessionStorage)).toEqual(['["U7","settlement"]']);
  for (const changed of [
    { principal: "P-08" },
    { organization: "OTHER" },
    { account: "A" },
    { role: "ops-reader" as const },
  ])
    expect(pending({ ...user, ...changed }, "operations").read()).toBeUndefined();
  expect(pending(user, "controls").read()).toBeUndefined();
  recorder.release("U8");
  expect(same.read()?.operationId).toBe("U7");
  same.release("U7");
  expect(recorder.read()).toBeUndefined();
});
test("控制指令与运营操作不能混用，控制指令可重发或换号，拒绝损坏、非法或扩展本地记录", () => {
  const recorder = pending(session("dealer"), "controls");
  expect(() => recorder.reserve("a/b", "halt")).toThrow();
  expect(() => recorder.reserve("A7", "cash")).toThrow();
  recorder.reserve("A7", "halt");
  for (const next of ["A7", "A8", "A7"]) {
    recorder.reserve(next, "halt");
    expect(recorder.read()).toEqual({ operationId: next, page: "halt" });
  }
  const key = String(sessionStorage.key(0));
  for (const invalid of [
    null,
    ["A"],
    ["A", "halt", "extra"],
    [1, "halt"],
    ["A", "bad"],
    ["A", "risk"],
  ]) {
    sessionStorage.setItem(key, JSON.stringify(invalid));
    expect(() => recorder.read()).toThrow();
    expect(() => recorder.reserve("A9", "halt")).toThrow();
    expect(sessionStorage.getItem(key)).toBe(JSON.stringify(invalid));
  }
});
