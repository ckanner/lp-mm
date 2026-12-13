import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test, vi } from "vitest";
import { grants } from "../../../../test/anchorExamples";
import sample from "../../../../test/fixtures/checkup.json";
import catalogue from "../../../../test/fixtures/operations.json";
import business from "../../../../test/fixtures/operations-new.json";
import { Checkup } from "../../src/live/Checkup";
import { inspect } from "../../src/live/inspection";
import Operations from "../../src/live/Operations";
import { operator, reply } from "../operator";

const reader = () =>
  operator({
    organization: "issuer",
    grants: ["OPS_CONTEXT", ...grants],
    accounts: [],
    role: "ops-reader",
  });
const desk = () => ({ access: reader(), target: "", open: vi.fn(), submit: vi.fn() });
const queries = (access: ReturnType<typeof reader>) =>
  access.request.mock.calls.map(([path, options]) => {
    expect(options?.body).toBeUndefined();
    return `${path}?${options?.query}`;
  });
const current = "/checkup?limit=50";
const eur = `${current}&currency=EUR`;
const jpy = `${current}&currency=JPY`;
const choice = () => screen.getByRole("combobox", { name: "体检范围" });
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const clear = { ...sample, red: 0, yellow: 0, items: [], complete: true };
const revision = "d".repeat(64);
const preview = {
  ...sample,
  simulatedCurrency: "EUR",
  revision,
  items: sample.items.map((row) => ({ ...row, revision })),
};
const first = { ...preview, nextCursor: "next", items: preview.items.slice(0, 7) };
const last = { ...preview, items: preview.items.slice(7) };
const noRoute = {
  revision,
  id: `C-${"a".repeat(32)}`,
  severity: "RED",
  code: "NO_ROUTE",
  description: "该法币没有可检查的启用产品",
  section: "pairs",
  currency: "EUR",
  resourceId: "",
  asOf: sample.asOf,
};
const unavailable = { ...preview, red: 1, yellow: 0, items: [noRoute] };
const zero = { ...clear, revision, simulatedCurrency: "EUR" };

test("模拟每页只读并复带法币，逐页拒收回显不符或候选变化", async () => {
  const read = async (one: unknown, two: unknown, currency = "EUR") => {
    const access = reader();
    access.request.mockResolvedValueOnce(reply(one)).mockResolvedValueOnce(reply(two));
    const report = await inspect(access, new AbortController().signal, "", currency);
    return { report, access };
  };
  const { report, access } = await read(first, last);
  expect(report.items).toEqual(preview.items);
  expect(queries(access)).toEqual([eur, `${eur}&cursor=next`]);
  for (const patch of [
    { simulatedCurrency: "" },
    { simulatedCurrency: "JPY" },
    { candidates: ["EUR"] },
    { candidates: ["EUR", "GBP", "JPY"] },
  ])
    await expect(read(first, { ...last, ...patch })).rejects.toThrow();
  await expect(read(preview, null, "")).rejects.toThrow();
  await expect(read(sample, null)).rejects.toThrow();
  const denied = reader();
  await expect(inspect(denied, new AbortController().signal, "", "USDT")).rejects.toThrow();
  expect(denied.request).not.toHaveBeenCalled();
});

test("仅模拟目标无关联产品时允许单独以该法币定位，拒绝混入其他对象", async () => {
  const read = (patch: object) => {
    const access = reader();
    access.request.mockResolvedValueOnce(
      reply({ ...unavailable, items: [{ ...noRoute, ...patch }] }),
    );
    return inspect(access, new AbortController().signal, "", "EUR");
  };
  expect((await read({})).items).toEqual([noRoute]);
  for (const patch of [
    { currency: "JPY" },
    { party: "client" },
    { subject: "trader" },
    { pair: "BTC/EUR" },
    { venue: "alpha" },
    { instrument: "EUR/USD" },
  ])
    await expect(read(patch)).rejects.toThrow();
});

test("候选为空仍可重查现状，向导没有模拟入口", async () => {
  const ctx = desk();
  ctx.access.request
    .mockResolvedValueOnce(reply({ ...clear, candidates: [] }))
    .mockResolvedValue(reply(clear));
  const view = render(<Checkup desk={ctx} page="checkup" />);
  await screen.findByText(/暂无已配置且关闭的法币/);
  expect(screen.queryByRole("combobox")).toBeNull();
  await userEvent.setup().click(button("重新体检"));
  await screen.findByText("红项清零");
  expect(screen.getAllByRole("option").map((row) => row.textContent)).toEqual([
    "现状体检",
    "EUR · 模拟启用",
    "JPY · 模拟启用",
  ]);
  view.unmount();
  const origin = { via: "checkup", returnTarget: "RED@item@EUR", label: "模拟启用 EUR" } as const;
  render(<Checkup desk={{ ...ctx, origin, target: "FIAT" }} page="guides" />);
  await screen.findByText("红项清零");
  expect(screen.getByText("现状体检")).toBeVisible();
  await userEvent.setup().click(button("前往体检结果"));
  expect(ctx.open).toHaveBeenCalledExactlyOnceWith(
    "checkup",
    "",
    expect.objectContaining({ via: "guides", returnTarget: "FIAT", previous: origin }),
  );
  expect(screen.queryByRole("combobox")).toBeNull();
  expect(queries(ctx.access)).toEqual([current, current, current]);
});

test("跨目标复用现状或其他模拟版本均拒绝，同模式可重试，失效目标可返回现状", async () => {
  const ctx = desk(),
    user = userEvent.setup();
  ctx.access.request
    .mockResolvedValueOnce(reply(clear))
    .mockResolvedValueOnce(reply({ ...zero, revision: sample.revision }))
    .mockResolvedValueOnce(reply(zero))
    .mockResolvedValueOnce(reply(zero))
    .mockResolvedValueOnce(reply({ ...zero, simulatedCurrency: "JPY" }))
    .mockResolvedValueOnce(reply({ code: "INVALID_CONFIG" }, 422))
    .mockResolvedValueOnce(reply(clear));
  render(<Checkup desk={ctx} page="checkup" />);
  await screen.findByText("红项清零");
  await user.selectOptions(choice(), "EUR");
  expect(await screen.findByRole("alert")).toHaveTextContent("返回现状");
  expect(screen.queryByText("红项清零")).toBeNull();
  await user.click(button("重新体检"));
  await screen.findByText("模拟结果无红项");
  expect(screen.getByText(/未更改开关/)).toHaveTextContent("不授予开通权限");
  expect(screen.queryByText("红项清零")).toBeNull();
  await user.click(button("重新体检"));
  await screen.findByText("模拟结果无红项");
  await user.selectOptions(choice(), "JPY");
  await screen.findByRole("alert");
  expect(screen.queryByText("模拟结果无红项")).toBeNull();
  await user.click(button("重新体检"));
  await screen.findByRole("alert");
  expect(screen.queryByRole("combobox")).toBeNull();
  await user.click(button("返回现状"));
  await screen.findByText("红项清零");
  expect(choice()).toHaveValue("");
  expect(queries(ctx.access)).toEqual([current, eur, eur, eur, jpy, jpy, current]);
  expect(ctx.submit).not.toHaveBeenCalled();
});

test("模式切换立即撤销未完成分页和旧筛选，旧报告迟到不能恢复", async () => {
  const ctx = desk(),
    user = userEvent.setup();
  let finish = () => {},
    show = () => {};
  const rows = Array.from({ length: 26 }, (_, i) => ({
    ...sample.items[0],
    id: `C-${i.toString(16).padStart(32, "0")}`,
    resourceId: `old-${i}`,
  }));
  ctx.access.request
    .mockResolvedValueOnce(reply({ ...sample, red: 26, yellow: 0, items: rows }))
    .mockResolvedValueOnce(reply(first))
    .mockReturnValueOnce(
      new Promise((resolve) => {
        finish = () => resolve(reply(last));
      }),
    )
    .mockReturnValueOnce(
      new Promise((resolve) => {
        show = () =>
          resolve(reply({ ...clear, revision: "a".repeat(64), simulatedCurrency: "JPY" }));
      }),
    );
  render(<Checkup desk={ctx} page="checkup" />);
  await screen.findByText("1–25 / 26");
  await user.click(button("红项"));
  await user.click(button("下一页"));
  expect(screen.getByText("编号 old-25")).toBeVisible();
  await user.selectOptions(choice(), "EUR");
  await waitFor(() => expect(queries(ctx.access)).toEqual([current, eur, `${eur}&cursor=next`]));
  expect(screen.queryByRole("listitem")).toBeNull();
  expect(screen.queryByText("核对快照编号")).toBeNull();
  expect(button("重新体检")).toBeDisabled();
  await user.selectOptions(choice(), "JPY");
  expect(ctx.access.request.mock.calls[2]?.[1]?.signal?.aborted).toBe(true);
  await act(async () => show());
  expect(button("全部")).toHaveAttribute("aria-pressed", "true");
  expect(screen.queryByRole("listitem")).toBeNull();
  await act(async () => finish());
  expect(choice()).toHaveValue("JPY");
  expect(screen.getByText("模拟结果无红项")).toBeVisible();
  expect(screen.queryByRole("alert")).toBeNull();
  expect(screen.queryByRole("listitem")).toBeNull();
  expect(queries(ctx.access)).toEqual([current, eur, `${eur}&cursor=next`, jpy]);
});

test("模拟跳转来源保留目标、实际定位及筛选，返回重读同一法币，切回现状清定位", async () => {
  const ctx = desk(),
    user = userEvent.setup();
  ctx.access.request
    .mockResolvedValueOnce(reply(clear))
    .mockResolvedValueOnce(reply(unavailable))
    .mockResolvedValueOnce(reply(unavailable))
    .mockResolvedValueOnce(reply({ ...zero, revision: "e".repeat(64) }))
    .mockResolvedValueOnce(reply(sample));
  const view = render(<Checkup desk={ctx} page="checkup" />);
  await screen.findByText("红项清零");
  await user.selectOptions(choice(), "EUR");
  await screen.findByText("模拟发现红项");
  await user.click(button("红项"));
  const jump = /前往配置向导，模拟启用 EUR.*没有可检查的启用产品.*币种 EUR/;
  await user.click(button(jump));
  const target = `RED@${noRoute.id}@EUR`;
  expect(ctx.open).toHaveBeenCalledExactlyOnceWith(
    "guides",
    "FIAT",
    expect.objectContaining({
      via: "checkup",
      returnTarget: target,
      ruleSection: undefined,
      scope: { ...noRoute, settingsRevision: sample.settingsRevision },
    }),
  );
  view.unmount();
  render(<Checkup desk={{ ...ctx, target }} page="checkup" />);
  await waitFor(() => expect(button(jump)).toHaveFocus());
  expect(button("红项")).toHaveAttribute("aria-pressed", "true");
  await user.click(button("重新体检"));
  await screen.findByText("模拟结果无红项");
  expect(screen.getByText(/原体检项已变化/)).toBeVisible();
  expect(button("红项")).toHaveAttribute("aria-pressed", "true");
  await user.click(button("返回现状"));
  await screen.findByText("当前配置未完成");
  expect(button("全部")).toHaveAttribute("aria-pressed", "true");
  expect(screen.queryByText(/原体检项已变化/)).toBeNull();
  expect(screen.queryByText(noRoute.description)).toBeNull();
  expect(queries(ctx.access)).toEqual([current, eur, eur, eur, current]);
});

test("模拟报告授权变更时清空全部结果和候选，新会话不读体检", async () => {
  const access = reader(),
    user = userEvent.setup();
  access.request.mockImplementation(async (path, options) => {
    if (path === "/context") return reply(business.context);
    if (path === "/catalogue") return reply({ ...catalogue.catalogue, items: [] });
    return reply(options?.query?.has("currency") ? unavailable : clear);
  });
  const view = render(<Operations access={access} />);
  await user.click(await screen.findByRole("button", { name: "体检结果" }));
  await screen.findByText("红项清零");
  await user.selectOptions(choice(), "EUR");
  await screen.findByText(noRoute.description);
  const next = operator({
    ...access.profile,
    grants: access.profile.grants.filter((g) => g !== "CHECKS_READ"),
  });
  next.request.mockImplementation(access.request);
  view.rerender(<Operations access={next} />);
  expect(screen.queryByText(noRoute.description)).toBeNull();
  expect(screen.queryByLabelText("体检范围")).toBeNull();
  await screen.findByRole("button", { name: "对手方管理" });
  expect(screen.queryByRole("button", { name: "体检结果" })).toBeNull();
  expect(next.request.mock.calls.map(([path]) => path)).not.toContain("/checkup");
});
