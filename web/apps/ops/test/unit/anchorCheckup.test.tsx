import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { expect, test } from "vitest";
import { eur, grants, report, rules, terms, usd } from "../../../../test/anchorExamples";
import findings from "../../../../test/fixtures/checkup-anchors.json";
import catalogue from "../../../../test/fixtures/operations.json";
import business from "../../../../test/fixtures/operations-new.json";
import { inspect, locationOf } from "../../src/live/inspection";
import Operations from "../../src/live/Operations";
import { operator, reply } from "../operator";

const rights = ["OPS_CONTEXT", ...grants];
const reader = (permissions = rights) =>
  operator({ organization: "issuer", role: "ops-reader", accounts: [], grants: permissions });
const signal = new AbortController().signal;
const read = (name: keyof typeof findings, patch: object = {}) => {
  const access = reader();
  access.request.mockResolvedValueOnce(
    reply({ ...report(name), items: [{ ...findings[name], ...patch }] }),
  );
  return inspect(access, signal, "");
};
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const press = (name: string | RegExp) => fireEvent.click(button(name));
const articles = () => screen.queryAllByRole("article");

test("锚定体检只认同版产品键、法币计价币及全局 USDT，拒绝歧义定位", async () => {
  for (const name of ["terms", "fiat", "bank"] as const) {
    const { items } = await read(name);
    expect(items).toEqual([findings[name]]);
    for (const patch of [
      { subject: "agent" },
      { venue: "alpha" },
      { instrument: "BTC/USD" },
      { resourceId: "other" },
      { approval: "private" },
      { revision: "b".repeat(64) },
      { asOf: rules.asOf },
    ])
      await expect(read(name, patch)).rejects.toThrow();
  }
  expect((await read("fiat")).items.map(locationOf)).toEqual([
    "客户 client　·　币对 BTC/USD　·　币种 USD",
  ]);
  await read("fiat", { pair: "BTC/EUR", currency: "EUR" });
  await read("terms", { pair: "BTC/USDT" });
  for (const patch of [
    { party: undefined },
    { pair: undefined },
    { currency: "EUR" },
    { currency: "BTC" },
    { currency: "USDT", pair: "BTC/USDT" },
    { section: "settings" },
  ])
    await expect(read("fiat", patch)).rejects.toThrow();
  const global = { section: "settings", party: undefined, pair: undefined, currency: "USDT" };
  await read("terms", global);
  for (const patch of [
    { currency: "USD" },
    { currency: undefined },
    { party: "client" },
    { pair: "BTC/USD" },
  ])
    await expect(read("terms", { ...global, ...patch })).rejects.toThrow();
  for (const patch of [
    { party: "client" },
    { pair: "BTC/USD" },
    { currency: undefined },
    { currency: "USDT" },
  ])
    await expect(read("bank", patch)).rejects.toThrow();
});

test("锚定体检在缺任一授权、只读交易员或非法人全域时不发请求", async () => {
  for (const access of [
    operator({ role: "dealer", grants: rights }),
    ...rights.map((key) => reader(rights.filter((grant) => grant !== key))),
  ]) {
    access.request.mockResolvedValueOnce(reply(report("fiat")));
    await expect(inspect(access, signal, "")).rejects.toThrow();
    expect(access.request).not.toHaveBeenCalled();
  }
});

test("锚定产品按原诊断跨页核对三项，缺上下界要提示，读取失败先清空，返回恢复焦点", async () => {
  const access = reader();
  let mode = "complete";
  const queries: string[] = [];
  access.request.mockImplementation(async (path, options) => {
    if (path === "/context") return reply(business.context);
    if (path === "/catalogue") return reply({ ...catalogue.catalogue, items: [] });
    if (path === "/checkup") return reply(report("terms"));
    queries.push(`${path}?${options?.query}`);
    if (mode === "partial") return reply({ ...rules, items: [terms[0]] });
    if (!options?.query?.has("cursor"))
      return reply({ ...rules, items: [eur, terms[0]], nextCursor: "second" });
    if (mode === "denied") return reply({ code: "FORBIDDEN", requestId: "read-1" }, 403);
    return reply({ ...rules, items: [...terms.slice(1), usd] });
  });
  render(<Operations access={access} />);
  fireEvent.click(await screen.findByRole("button", { name: "体检结果" }));
  fireEvent.click(await screen.findByRole("button", { name: "红项" }));
  const jump = /前往全局与业务开关，币对的锚定授权/;
  press(jump);
  expect(await screen.findByText(/逐项与批准版核对/)).toBeVisible();
  expect(screen.getByLabelText("配置类别")).toBeDisabled();
  expect(articles()).toHaveLength(3);
  for (const row of terms) expect(screen.getByText(row.name)).toBeVisible();
  expect(screen.queryByText("法币开关")).toBeNull();
  expect(queries).toEqual([
    "/rules?section=settings&limit=50",
    "/rules?section=settings&limit=50&cursor=second",
  ]);
  mode = "partial";
  press("重新读取");
  expect(articles()).toHaveLength(0);
  expect(await screen.findByText(/未查全锚定汇率/)).toBeVisible();
  expect(articles()).toHaveLength(1);
  mode = "denied";
  press("重新读取");
  expect(await screen.findByRole("alert")).toHaveTextContent("权限");
  expect(articles()).toHaveLength(0);
  expect(screen.queryByText("锚定汇率")).toBeNull();
  press("返回体检结果");
  await waitFor(() => expect(button(jump)).toHaveFocus());
  expect(button("红项")).toHaveAttribute("aria-pressed", "true");
  expect(access.request.mock.calls.every(([, options]) => !options?.body)).toBe(true);
});

test("锚定法币只核对报价币开关，缺项不跳他币，授权变更清除诊断和详情", async () => {
  const access = reader();
  let missing = true;
  const calls: string[] = [];
  access.request.mockImplementation(async (path, options) => {
    if (path === "/context") return reply(business.context);
    if (path === "/catalogue") return reply({ ...catalogue.catalogue, items: [] });
    if (path === "/checkup") return reply(report("fiat"));
    calls.push(`${path}?${options?.query}`);
    if (options?.query?.get("id") === usd.resourceId) return reply({ ...rules, items: [usd] });
    return reply(missing ? { ...rules, items: [eur, ...terms] } : rules);
  });
  const view = render(<Operations access={access} />);
  fireEvent.click(await screen.findByRole("button", { name: "体检结果" }));
  await screen.findByText(findings.fiat.description);
  press(/前往全局与业务开关.*BTC\/USD.*币种 USD/);
  expect(await screen.findByText(/未找到与原对象精确匹配/)).toBeVisible();
  expect(screen.getByText(/核对 USD 法币开关/)).toBeVisible();
  expect(articles()).toHaveLength(0);
  missing = false;
  press("重新读取");
  fireEvent.click(await screen.findByRole("button", { name: /法币开关.*标的 USD/ }));
  expect(articles()).toHaveLength(1);
  expect(await screen.findByText(usd.resourceId)).toBeVisible();
  expect(screen.getByText(/当前参数只可查阅/)).toBeVisible();
  expect(screen.queryByLabelText("新值")).toBeNull();
  expect(calls).toEqual([
    "/rules?section=settings&limit=50",
    "/rules?section=settings&limit=50",
    `/rules?section=settings&id=${usd.resourceId}&limit=50`,
  ]);
  const denied = reader(rights.filter((g) => g !== "CHECKS_READ"));
  denied.request.mockImplementation(async (path) =>
    reply(path === "/context" ? business.context : { ...catalogue.catalogue, items: [] }),
  );
  view.rerender(<Operations access={denied} />);
  await screen.findByRole("button", { name: "对手方管理" });
  expect(screen.queryByRole("button", { name: "体检结果" })).toBeNull();
  expect(screen.queryByText(usd.resourceId)).toBeNull();
  expect(screen.queryByText(/来自体检结果/)).toBeNull();
  expect(denied.request.mock.calls.map(([path]) => path)).not.toContain("/checkup");
  expect(access.request.mock.calls.every(([, options]) => !options?.body)).toBe(true);
});
