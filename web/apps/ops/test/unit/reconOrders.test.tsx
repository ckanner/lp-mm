import * as w from "@lpmm/contracts/reconboard";
import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test, vi } from "vitest";
import data from "../../../../test/fixtures/reconboard.json";
import { positionRisk, sameKeyTrace } from "../../../../test/positionTrace";
import { context } from "../../../../test/reconExamples";
import { currentClock, currentFxOrder, fxBoard, originalBatch } from "../../../../test/reconOrders";
import Operations from "../../src/live/Operations";
import { ReconRows } from "../../src/live/ReconRows";
import { operator, reply } from "../operator";

const granted = [
  "OPS_CONTEXT",
  "OPS_ALL_PARTIES",
  "OPS_ALL_ACCOUNTS",
  "RECON_READ",
  "JOURNAL_READ",
  "EXTERNAL_READ",
  "RISK_READ",
];
const raw = data.full.items.find((row) => row.field === "FEE");
const fx = { ...raw, orderKind: "FX" };
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const routes = () => screen.queryAllByRole("button", { name: /查看场所订单|追溯外汇外单/ });
function show(source: unknown, omit = "") {
  const row = w.line(source);
  const access = operator({
    organization: "issuer",
    role: "ops-reader",
    grants: granted.filter((value) => value !== omit),
  });
  const desk = { access, open: vi.fn(), submit: vi.fn(), target: "" };
  const view = render(<ReconRows desk={desk} page={{ ...w.page(data.full), items: [row] }} />);
  fireEvent.click(button(/RECON-02/));
  return { ...desk, ...view };
}

test("分层对账仅按可信类型分流，历史缺值仍可按原号看流水，拒绝未知枚举", () => {
  for (const orderKind of [null, "", "UNKNOWN", "fx", 1])
    expect(() => w.line({ ...raw, orderKind })).toThrow();
  for (const [orderKind, reference, tool] of [
    ["SPOT", "H1", "review"],
    ["SPOT", "H1/F1", "review"],
    ["FX", "H1", "trace"],
    ["FX", "H1/F1", "trace"],
    [undefined, "H1/F1", undefined],
  ]) {
    const view = show({ ...raw, orderKind, reference }, tool === "review" ? "RISK_READ" : "");
    expect(routes()).toHaveLength(tool ? 1 : 0);
    if (tool) {
      fireEvent.click(button(tool === "review" ? "查看场所订单 H-1" : "追溯外汇外单 H-1"));
      expect(view.open).toHaveBeenCalledWith(
        tool,
        "H-1",
        expect.objectContaining({
          via: "reconboard",
          returnTarget: "B-1",
          ...(tool === "trace" && { traceKind: "FX" }),
        }),
      );
    }
    fireEvent.click(button("查看相关流水"));
    expect(view.open).toHaveBeenLastCalledWith("journals", "", {
      via: "reconboard",
      label: "D-1-1",
      returnTarget: "B-1",
      ledger: { referenceType: "HEDGE", reference: "H-1" },
    });
    view.unmount();
  }
});

test("回报复核显示本单的原始红项，允许从 H1 查看外汇原单", () => {
  const view = show({
    ...fx,
    asset: "EUR/USD",
    venue: "",
    account: "",
    reference: "H1",
    field: "REVIEW",
    expected: "CLEAR",
    observed: "OPEN",
    difference: null,
  });
  expect(button(/RECON-02.*回报复核.*H1.*红/)).toBeVisible();
  expect(screen.getByText("实测").nextElementSibling).toHaveTextContent("OPEN");
  expect(button("追溯外汇外单 H-1")).toBeVisible();
  expect(screen.queryByRole("button", { name: "查看场所订单 H-1" })).toBeNull();
  view.unmount();
});

test("外汇穿透必须具备双全域与风险、外单权限，拒绝缺失内部记录与越界成交序号", () => {
  for (const omit of ["EXTERNAL_READ", "RISK_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"]) {
    const view = show(fx, omit);
    expect(routes()).toHaveLength(0);
    view.unmount();
  }
  for (const patch of [
    { reason: "MISSING_INTERNAL", expected: "", difference: null },
    ...[
      "H1/F0",
      "H01/F1",
      "H1/F01",
      "H1/F1/2",
      "H1/F9223372036854775807",
      "H1/F9223372036854775808",
      "H9223372036854775807",
      "H1/F10000000000000000000",
    ].map((reference) => ({ reference })),
  ]) {
    const view = show({ ...fx, ...patch });
    expect(routes()).toHaveLength(0);
    expect(screen.queryByRole("button", { name: "查看相关流水" })).toBeNull();
    view.unmount();
  }
  const max = show({ ...fx, reference: "H9223372036854775806/F9223372036854775806" });
  fireEvent.click(button("追溯外汇外单 H-9223372036854775806"));
  expect(max.open).toHaveBeenCalledWith("trace", "H-9223372036854775806", expect.any(Object));
});

const board = "/reconciliations/B-1/board";
function session(traces: ReturnType<typeof reply>[], grants = granted, authorizationVersion = "3") {
  const access = operator({
    organization: "issuer",
    role: "ops-reader",
    grants,
    authorizationVersion,
  });
  access.request.mockImplementation(async (path, options) => {
    if (path === "/context") return reply(context);
    if (path === "/risk") return reply(positionRisk());
    if (path === "/reconciliations") return reply(originalBatch);
    if (path === board) return reply(fxBoard(options?.query ?? new URLSearchParams()));
    if (path === "/traces/H-8002" && !options?.query) return traces.shift() ?? reply({}, 500);
    return reply({}, 500);
  });
  return access;
}
const click = async (name: string | RegExp) =>
  fireEvent.click(await screen.findByRole("button", { name }));
const detail = /RECON-02.*手续费.*H8002\/F102.*红/;
async function launch(access: ReturnType<typeof session>) {
  const view = render(<Operations access={access} />);
  await click("分层对账");
  await click(/B-1/);
  await click(detail);
  button("追溯外汇外单 H-8002").focus();
  await userEvent.setup().keyboard("{Enter}");
  await screen.findByText(/来自分层对账.*B-1.*D-1-1.*当前链路/);
  return view;
}

test("对账直达与刷新只认同号外汇外单，排除现货和同名成交，撤权清除后可回原批次", async () => {
  const other = structuredClone(sameKeyTrace);
  for (const leg of other.legs) for (const order of leg.external) order.id = "H-8002";
  const access = session([
    reply(currentFxOrder()),
    reply({ ...currentFxOrder(), revision: "7" }),
    reply({ ...sameKeyTrace, ...currentClock, revision: "8" }),
    reply({ ...currentFxOrder(), revision: "9" }),
    reply({ ...other, ...currentClock, revision: "10" }),
    reply({ ...currentFxOrder(), revision: "11" }),
    reply({}, 403),
  ]);
  const view = await launch(access);
  for (const revision of ["5", "7"]) {
    if (revision === "7") await click("刷新链路");
    await screen.findByText(new RegExp(`修订 ${revision}$`));
    expect(screen.getByRole("heading", { name: /对账批次\s+B-2/ })).toBeVisible();
    expect(view.container.querySelectorAll("mark")).toHaveLength(1);
    expect(view.container.querySelector(".ops-external .ops-heading mark")).toHaveTextContent(
      "H-8002",
    );
    expect(view.container.querySelector(".ops-fill mark")).toBeNull();
    expect(screen.queryByRole("button", { name: /核查外单/ })).toBeNull();
    expect(screen.getByRole("searchbox")).toHaveAccessibleDescription(/仅按外单号/);
  }
  for (const revision of ["9", "11"]) {
    await click("刷新链路");
    await screen.findByText(/未找到匹配的授权记录/);
    expect(view.container).not.toHaveTextContent(/客户订单|O-2088|H-7016|V-418/);
    await click("刷新链路");
    await screen.findByText(new RegExp(`修订 ${revision}$`));
  }
  await click("刷新链路");
  await screen.findByText(/查阅权限已失效/);
  expect(view.container).not.toHaveTextContent(/客户订单|H-7016|FIX-41/);
  await click("返回分层对账");
  await screen.findByRole("button", { name: detail });
  const requests = access.request.mock.calls;
  expect(requests.every(([, options]) => !options?.body)).toBe(true);
  expect(
    requests.map(([path]) => path).filter((path) => !["/context", "/risk"].includes(path)),
  ).toEqual(["/reconciliations", board, ...Array(7).fill("/traces/H-8002"), board]);
});

test("未关联客户仍保留原批次入口，重新读取权限后不得带入旧追溯", async () => {
  const access = session([reply({}, 404)]);
  const view = await launch(access);
  await screen.findByText(/未找到匹配的授权记录/);
  expect(button("返回分层对账")).toBeVisible();
  expect(view.container).not.toHaveTextContent(/客户订单|H-7016|FIX-41/);
  await click("返回分层对账");
  await click(detail);
  await click("追溯外汇外单 H-8002");
  const next = session(
    [],
    granted.filter((grant) => grant !== "EXTERNAL_READ"),
    "7",
  );
  view.rerender(<Operations access={next} />);
  await click("分层对账");
  await click(/B-1/);
  await click(detail);
  expect(routes()).toHaveLength(0);
  expect(screen.queryByRole("button", { name: "返回分层对账" })).toBeNull();
  expect(next.request.mock.calls.some(([path]) => path.startsWith("/traces/"))).toBe(false);
});

test("外汇原号未关联时仅主动改查才能看同名现货成交，仍能返回原批次", async () => {
  const collision = { ...sameKeyTrace, ...currentClock };
  const access = session([reply(collision), reply(collision)]);
  const view = await launch(access);
  await screen.findByText(/未找到匹配的授权记录/);
  expect(view.container).not.toHaveTextContent(/客户订单|H-7016|V-418/);
  const field = screen.getByRole("searchbox");
  expect(field).toHaveAccessibleDescription(/仅按外单号.*所有编号/);
  field.focus();
  await userEvent.setup().keyboard("{Enter}");
  await screen.findByRole("heading", { name: /客户订单.*O-2088/ });
  expect(view.container.querySelector(".ops-fill mark")).toHaveTextContent("H-8002");
  expect(field).not.toHaveAccessibleDescription(/仅按外单号/);
  expect(button("核查外单 H-7016")).toBeVisible();
  await click("返回分层对账");
  await screen.findByRole("button", { name: detail });
  expect(view.container).not.toHaveTextContent(/客户订单|H-7016|V-418/);
  expect(access.request.mock.calls.every(([, options]) => !options?.body)).toBe(true);
});
