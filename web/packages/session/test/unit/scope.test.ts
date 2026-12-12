import { expect, test } from "vitest";
import { journal } from "../../src/intent";
import { operationsView, platformView } from "../../src/roles";

test("不同应用的授权与只读角色不通用，缺省拒绝", () => {
  expect(platformView("customer")).toBe("customer");
  expect(platformView("dealer")).toBe("dealer");
  expect(platformView("platform-reader")).toBe("readonly");
  expect(operationsView("ops-reader")).toBe("readonly");
  expect(operationsView("operator")).toBe("operations");
  for (const role of ["ops-reader", "operator", null] as const)
    expect(platformView(role)).toBe("denied");
  for (const role of ["customer", "dealer", "platform-reader", null] as const)
    expect(operationsView(role)).toBe("denied");
});
test("未决意图冻结原号，法人、操作人和目标主体分别隔离", () => {
  const subject = { organization: "A", principal: "agent", account: "client" };
  const a = journal(subject);
  expect(a.pending()).toBeNull();
  expect(a.reserve("ID-1")).toBe(true);
  expect(a.reserve("ID-2")).toBe(false);
  expect(journal(subject).pending()).toBe("ID-1");
  for (const field of Object.keys(subject))
    expect(journal({ ...subject, [field]: "B" }).pending()).toBeNull();
  a.release("ID-2");
  expect(a.pending()).toBe("ID-1");
  a.release("ID-1");
  expect(a.pending()).toBeNull();
});
test("损坏的待查编号不发送给服务端，也不能被覆盖", () => {
  const ledger = journal({ organization: "A", principal: "dealer", account: "XX" });
  expect(ledger.reserve("INTENT")).toBe(true);
  const key = sessionStorage.key(0);
  if (!key) throw Error("缺少原单记录");
  for (const value of ["", "../other", "a/b", "x".repeat(65)]) {
    sessionStorage.setItem(key, value);
    expect(() => ledger.pending()).toThrow("原单编号损坏");
    expect(ledger.reserve("NEXT")).toBe(false);
  }
  sessionStorage.removeItem(key);
});
