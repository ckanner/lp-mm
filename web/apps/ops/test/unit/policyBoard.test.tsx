import { pending } from "@lpmm/session/pending";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test, vi } from "vitest";
import catalogue from "../../../../test/fixtures/operations.json";
import data from "../../../../test/fixtures/policyboard.json";
import {
  applied,
  evidence,
  grants,
  halt,
  item,
  noRows,
  reason,
  resume,
  spread,
  stopped,
} from "../../../../test/policyExamples";
import { Emergency } from "../../src/live/Emergency";
import Operations from "../../src/live/Operations";
import { PolicyBoard } from "../../src/live/PolicyBoard";
import { operator, policyContext, reply, supervisor } from "../operator";

afterEach(() => sessionStorage.clear());
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const click = (name: string | RegExp) => fireEvent.click(button(name));
const field = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } });
function client() {
  const access = supervisor(grants);
  access.request
    .mockResolvedValueOnce(reply(policyContext))
    .mockResolvedValueOnce(reply({ ...catalogue.catalogue, items: [] }));
  return access;
}
async function enter(access: ReturnType<typeof client>, page = "开关和参数") {
  const view = render(<Operations access={access} />);
  await screen.findByText(/当前模块暂无/);
  click(page);
  return view;
}
const rules = (...items: object[]) => reply({ ...noRows, items });

test("参数总表按类别重读，未授予的资源不开放，二次确认后重查原规则", async () => {
  const access = client(),
    user = userEvent.setup();
  access.request
    .mockResolvedValueOnce(reply(noRows))
    .mockResolvedValueOnce(reply(data.rules))
    .mockResolvedValueOnce(rules(spread))
    .mockImplementationOnce(async (_, args) =>
      reply(applied("rule", JSON.parse(args?.body ?? "{}").operationId)),
    )
    .mockResolvedValueOnce(rules({ ...spread, version: "2", value: "20" }))
    .mockResolvedValueOnce(reply(noRows));
  await enter(access);
  await screen.findByText("当前条件下暂无配置。");
  click("重新读取");
  await screen.findByText("锚定汇率");
  expect(screen.getAllByRole("article")).toHaveLength(data.rules.items.length);
  expect(screen.getByText(/18:12:36.613080 UTC/)).toBeVisible();
  expect(screen.getByText("未记录")).toBeVisible();
  click(/场所手续费率/);
  expect(screen.getByText(/当前参数只可查阅/)).toBeVisible();
  click(/场所手续费率/);
  expect(screen.queryByText(/当前参数只可查阅/)).toBeNull();
  click(/紧急停发.*资金敏感/);
  expect(screen.getByText(/此状态仅供核实/)).toBeVisible();
  await user.selectOptions(screen.getByLabelText("配置类别"), "prices");
  expect(access.request.mock.calls.at(-1)?.[1]?.query?.get("section")).toBe("prices");
  click(/基准点差/);
  expect(screen.getByRole("option", { name: "10000 bps" })).toBeDisabled();
  expect(screen.getByRole("option", { name: "10 bps" })).toBeDisabled();
  expect(button("复核参数变更")).toBeDisabled();
  await user.selectOptions(screen.getByLabelText("新值"), "20");
  field("操作原因", reason);
  click("复核参数变更");
  expect(screen.getByText("拟改为")).toBeVisible();
  expect(button("返回修改")).toHaveFocus();
  expect(access.request.mock.calls.every(([, payload]) => !payload?.body)).toBe(true);
  click("确认参数变更");
  await screen.findByText(/已核实操作回执/);
  expect(await screen.findByText("20 bps")).toBeVisible();
  expect(access.request.mock.calls.at(-1)?.[1]?.query?.get("id")).toBe(spread.resourceId);
  click(/清除限定编号/);
  expect(await screen.findByText("当前条件下暂无配置。")).toBeVisible();
  expect(access.request.mock.calls.at(-1)?.[1]?.query?.get("id")).toBe(null);
});

test("法币启用提示人工核对，恢复发送要求凭证编号，恢复持仓使用原双版本", async () => {
  const access = client(),
    fiat = {
      ...item("PAIR_ENABLED"),
      kind: "FIAT_ENABLED",
      resourceId: `FIAT_ENABLED-${"b".repeat(24)}`,
      section: "settings",
      name: "法币开关",
      source: "fiat_versions",
      instrument: "USD",
      editable: false,
    };
  const posts: unknown[] = [];
  access.request
    .mockResolvedValueOnce(rules(fiat, resume, stopped))
    .mockImplementationOnce(async (_, args) => {
      const body = JSON.parse(args?.body ?? "{}");
      posts.push(body);
      return reply(applied("resume", body.operationId));
    })
    .mockResolvedValueOnce(rules({ ...halt, version: "6" }))
    .mockResolvedValueOnce(rules(stopped))
    .mockImplementationOnce(async (_, args) => {
      const body = JSON.parse(args?.body ?? "{}");
      posts.push(body);
      return reply(applied("restore", body.operationId));
    })
    .mockResolvedValueOnce(rules({ ...stopped, value: "false", version: "18" }));
  await enter(access);
  await screen.findByText("法币开关");
  click(/法币开关/);
  expect(screen.getByText(/开通前须按 PAIR-07/)).toBeVisible();
  click(/紧急停发.*资金敏感/);
  field("核对凭据编号", "?bad");
  field("操作原因", reason);
  expect(button("复核恢复发送")).toBeDisabled();
  field("核对凭据编号", evidence);
  click("复核恢复发送");
  expect(screen.getByText(evidence)).toBeVisible();
  click("确认恢复发送");
  await screen.findByText("允许发送");
  click(/清除限定编号/);
  await screen.findByText("止损状态");
  click(/止损状态/);
  expect(screen.getByText("仓位版本")).toBeVisible();
  field("操作原因", reason);
  click("复核恢复持仓带");
  click("确认恢复持仓带");
  await screen.findByText("未止损");
  expect(posts).toEqual([
    { operationId: expect.any(String), proof: evidence, expectedVersion: "5", reason },
    {
      operationId: expect.any(String),
      instrument: "BTC/USDT",
      positionVersion: "8",
      expectedVersion: "11",
      reason,
    },
  ]);
});

test("在用币对保留受阻前的有效报价，交易所和经纪商缺证据时明确未知，链接可返回", async () => {
  const access = client();
  const pairs = data["active-pairs"],
    venues = data["venue-status"];
  access.request
    .mockResolvedValueOnce(
      reply({
        ...pairs,
        items: [
          ...pairs.items,
          {
            ...pairs.items[0],
            party: "client-b",
            blocked: true,
            quoting: false,
            legs: [{ instrument: "BTC/USDT", venues: [], blocked: true }],
          },
        ],
      }),
    )
    .mockResolvedValueOnce(reply({ ...noRows, asOf: pairs.asOf }))
    .mockResolvedValueOnce(reply(noRows))
    .mockResolvedValueOnce(
      reply({
        ...venues,
        items: [
          ...venues.items,
          {
            ...venues.items[0],
            kind: "BROKER",
            externalId: "broker",
            enabled: false,
            lastHealthyAt: venues.asOf,
          },
        ],
      }),
    )
    .mockResolvedValueOnce(
      reply({ entity: "ORG1", asOf: policyContext.asOf, nextCursor: "", items: [] }),
    )
    .mockResolvedValueOnce(reply(noRows));
  await enter(access, "在用币对");
  await screen.findByText("配置可用");
  expect(screen.getByText("当前受阻")).toBeVisible();
  expect(screen.getByText("仍有余量")).toBeVisible();
  expect(screen.getByText("暂无可用余量")).toBeVisible();
  expect(screen.getAllByText("未到期报价")).toHaveLength(2);
  expect(screen.queryByText(/报价虽有余量/)).toBeNull();
  expect(screen.getByText("该腿无可用场所，币对敞口无法对冲")).toHaveAttribute("data-warn", "true");
  expect(screen.getAllByText(/敞口无法对冲/)).toHaveLength(1);
  const first = screen.getAllByRole("button", { name: "核对币对开关" })[0];
  if (!first) throw Error();
  fireEvent.click(first);
  await screen.findByText(/未找到与原对象精确匹配/);
  expect(access.request.mock.calls.at(-1)?.[1]?.query?.get("section")).toBe("pairs");
  click("返回在用币对");
  await screen.findByText("暂无启用的客户币对。");
  click("场所状态");
  await screen.findByText("交易所");
  expect(screen.getByText("经纪商")).toBeVisible();
  const latest = screen.getAllByText("本账户最近交易接口成功时间");
  expect(latest[0]?.nextElementSibling).toHaveTextContent("暂无记录");
  expect(latest[1]?.nextElementSibling).toHaveTextContent(/UTC/);
  expect(screen.getAllByText("最近场所行情")[0]?.nextElementSibling).toHaveTextContent(
    /18:12:36.560140 UTC/,
  );
  expect(screen.getAllByText(/账户有效期内留存/)).toHaveLength(2);
  expect(screen.getByText("账户已停用")).toBeVisible();
  click("核对外部账户 alpha-demo");
  expect(access.request.mock.calls.at(-1)?.[1]?.query?.get("id")).toBe("alpha-demo");
  click("返回场所状态");
  expect(await screen.findByText("暂无接单场所账户。")).toBeVisible();
});

function reviewHalt(name = "紧急停发") {
  click(name);
  expect(button("复核紧急停发")).toBeDisabled();
  const area = within(screen.getByRole("complementary", { name: "停发控制" }));
  fireEvent.change(area.getByLabelText("操作原因"), { target: { value: reason } });
  click("复核紧急停发");
  return button("确认紧急停发");
}

test("紧急停发独立于未决普通操作，重复确认只发一次，控制未知刷新后只查同号", async () => {
  const access = supervisor(grants);
  pending(access.profile, "operations").reserve("pending-other", "rules");
  let finish = () => {};
  access.request
    .mockResolvedValueOnce(reply(policyContext))
    .mockResolvedValueOnce(rules(halt))
    .mockReturnValueOnce(
      new Promise((resolve) => {
        finish = () => resolve(reply({}, 503));
      }),
    );
  const view = render(<Operations access={access} />);
  await screen.findByText(/原操作号.*pending-other/);
  await screen.findByRole("button", { name: /核对时区/ });
  click("开关和参数");
  await screen.findByText("允许发送");
  const confirm = reviewHalt();
  act(() => {
    confirm.click();
    confirm.click();
  });
  expect(screen.getByText(/正在核实停发指令/)).toBeVisible();
  expect(screen.queryByText("允许发送")).toBeNull();
  expect(screen.getByText(/已暂停显示开关/)).toBeVisible();
  expect(access.request.mock.calls.filter(([path]) => path === "/halt")).toHaveLength(1);
  await act(async () => finish());
  const key = pending(access.profile, "controls").read()?.operationId;
  if (!key) throw Error();
  expect(screen.getByText(/停发结果未知/)).toHaveTextContent(key);
  expect(screen.getByText(/原操作号.*pending-other/)).toBeVisible();
  expect(JSON.stringify(sessionStorage)).not.toContain(reason);
  view.unmount();
  const next = supervisor(grants);
  next.request
    .mockResolvedValueOnce(reply(policyContext))
    .mockResolvedValueOnce(reply({}, 404))
    .mockResolvedValueOnce(reply(applied("halt", key)))
    .mockResolvedValueOnce(rules(halt))
    .mockResolvedValueOnce(rules(resume));
  render(<Operations access={next} />);
  await screen.findByRole("button", { name: /核对时区/ });
  click("查原停发指令");
  await screen.findByText(/停发结果未知/);
  click("查原停发指令");
  await screen.findByText(/停发指令已记入控制版本 5，请逐个核实发送端/);
  expect(next.request.mock.calls.map(([path]) => path)).toEqual([
    "/context",
    `/operations/${key}`,
    `/operations/${key}`,
  ]);
  expect(pending(next.profile, "controls").read()).toBeUndefined();
  expect(pending(next.profile, "operations").read()?.operationId).toBe("pending-other");
  click("开关和参数");
  await screen.findByText(/未取得可核实的记录/);
  expect(screen.queryByText("允许发送")).toBeNull();
  click("重新查询");
  expect(await screen.findByText("已下达停发")).toBeVisible();
});

test("停发未受理时明确提示，没有先前的编号就可立即重试，已有的编号与原因保留", async () => {
  const access = supervisor(grants);
  render(<Emergency access={access}>控制页</Emergency>);
  const sent = () => access.request.mock.calls.map(([, input]) => JSON.parse(input?.body ?? "{}"));
  const pointer = () => pending(access.profile, "controls").read()?.operationId;
  const limited = reply({ code: "RATE_LIMITED", requestId: "R-1" }, 429);
  const press = async (name?: string) => {
    const confirm = reviewHalt(name);
    await act(async () => confirm.click());
  };
  access.request.mockResolvedValueOnce(limited);
  await press();
  expect(screen.getByRole("alert")).toHaveTextContent("本次未受理，请立即重试或联系他人急停。");
  expect(screen.queryByText(/结果未知/)).toBeNull();
  expect(pointer()).toBeUndefined();
  access.request.mockResolvedValueOnce(reply({}, 503));
  await press();
  const first = pointer();
  expect(screen.queryByText(/本次未受理/)).toBeNull();
  access.request.mockResolvedValue(limited);
  await press("重新急停");
  await act(async () => click("以原编号重发"));
  expect(screen.getByText(/停发结果未知/)).toHaveTextContent(
    `原申请 ${first} 本次未受理，先前的指令仍待核实。请立即以原编号重发或联系他人急停。`,
  );
  expect(pointer()).toBe(first);
  expect(sent()[2].operationId).not.toBe(first);
  expect(sent()[3]).toEqual(sent()[1]);
  // After a reload the original cannot be sent again, so nobody is told to do that.
  cleanup();
  render(<Emergency access={access}>控制页</Emergency>);
  expect(screen.getByText(/停发结果未知/)).not.toHaveTextContent("请立即");
  await press("重新急停");
  expect(screen.getByText(/停发结果未知/)).toHaveTextContent(
    `原申请 ${first} 本次未受理，先前的指令仍待核实。请立即查原停发指令或联系他人急停。`,
  );
});

test("停发结果未知时可以原编号原原因重发，也可以新编号重新急停，被拒绝的重发不当作原指令失败", async () => {
  const access = supervisor(grants);
  const view = render(<Emergency access={access}>控制页</Emergency>);
  const sent = () => access.request.mock.calls.map(([, input]) => JSON.parse(input?.body ?? "{}"));
  const pointer = () => pending(access.profile, "controls").read()?.operationId;
  access.request.mockResolvedValueOnce(reply({}, 503));
  fireEvent.click(reviewHalt());
  await screen.findByText(/停发结果未知，发出后 60 秒内仍可能生效，请按尚未停发处理/);
  const first = pointer();
  const refused = reply({ code: "INVALID_CONFIG", requestId: "R-1" }, 422);
  access.request.mockResolvedValueOnce(refused);
  click("以原编号重发");
  expect(await screen.findByText(/本次未执行，先前的指令仍待核实/)).toHaveTextContent(first ?? "?");
  expect(sent()).toEqual(Array(2).fill({ operationId: first, reason }));
  // A new one that is refused leaves the original open.
  access.request.mockResolvedValueOnce(refused);
  fireEvent.click(reviewHalt("重新急停"));
  expect(await screen.findByText(/本次未执行/)).toHaveTextContent(first ?? "?");
  expect(pointer()).toBe(first);
  expect(button("以原编号重发")).toBeEnabled();
  access.request.mockResolvedValueOnce(reply({}, 503));
  fireEvent.click(reviewHalt("重新急停"));
  await waitFor(() => expect(pointer()).not.toBe(first));
  await screen.findByRole("button", { name: "以原编号重发" });
  const next = pointer();
  expect(next).not.toBe(first);
  expect(sent()[3]).toEqual({ operationId: next, reason });
  expect(screen.queryByText(/本次未执行/)).toBeNull();
  expect(JSON.stringify(sessionStorage)).not.toContain(reason);
  access.request.mockResolvedValueOnce(reply(applied("halt", next ?? "")));
  click("以原编号重发");
  expect(await screen.findByText(/停发指令已记入控制版本 5/)).toBeVisible();
  expect(sent()[4]).toEqual(sent()[3]);
  expect(pointer()).toBeUndefined();
  view.unmount();
  // After a reload the reason is gone, so only a new one can be sent.
  pending(access.profile, "controls").reserve("before", "halt");
  render(<Emergency access={access}>控制页</Emergency>);
  expect(button("查原停发指令")).toBeEnabled();
  expect(button("重新急停")).toBeEnabled();
  expect(screen.queryByRole("button", { name: "以原编号重发" })).toBeNull();
});

test("明确拒绝允许复核，取消草稿无写入，损坏记录不发送也不丢原号", async () => {
  const access = supervisor(grants);
  access.request.mockResolvedValueOnce(reply({ code: "INVALID_CONFIG", requestId: "R-1" }, 422));
  const view = render(<Emergency access={access}>控制页</Emergency>);
  click("紧急停发");
  click("取消停发操作");
  expect(access.request).not.toHaveBeenCalled();
  fireEvent.click(reviewHalt());
  expect(await screen.findByText(/配置内容无效/)).toBeVisible();
  const confirm = reviewHalt();
  pending(access.profile, "controls").reserve("existing", "halt");
  const key = sessionStorage.key(0);
  if (!key) throw Error();
  sessionStorage.setItem(key, "bad");
  fireEvent.click(confirm);
  expect(await screen.findByText(/无法核实停发原指令/)).toBeVisible();
  expect(access.request).toHaveBeenCalledTimes(1);
  expect(sessionStorage.getItem(key)).toBe("bad");
  view.unmount();
  render(<Emergency access={access}>控制页</Emergency>);
  expect(screen.getByText(/无法核实停发原指令/)).toBeVisible();
  expect(screen.queryByRole("button")).toBeNull();
});

test("只读账号看不到停发或参数写入，权限收回保留已申请查证通道，卸载后不写入视图", async () => {
  const reader = operator({
    role: "ops-reader",
    grants: [...grants, "OPS_CONTEXT"],
    tradingLead: true,
  });
  reader.request.mockResolvedValueOnce(rules(spread));
  const view = render(
    <Emergency access={reader}>
      <PolicyBoard
        page="rules"
        desk={{ access: reader, submit: vi.fn(), target: "", open: vi.fn() }}
      />
    </Emergency>,
  );
  await screen.findByText("基准点差");
  click(/基准点差/);
  expect(screen.queryByLabelText("新值")).toBeNull();
  expect(screen.queryByRole("button", { name: "紧急停发" })).toBeNull();
  view.unmount();
  const original = supervisor(grants);
  let finish = () => {};
  original.request.mockReturnValueOnce(
    new Promise((resolve) => {
      finish = () => resolve(reply({}, 503));
    }),
  );
  const current = render(<Emergency access={original}>原身份</Emergency>);
  fireEvent.click(reviewHalt());
  const key = pending(original.profile, "controls").read()?.operationId;
  if (!key) throw Error();
  current.unmount();
  const next = operator({ grants: [...grants, "OPS_CONTEXT"] });
  next.request.mockResolvedValueOnce(reply(applied("halt", key)));
  render(<Emergency access={next}>新会话</Emergency>);
  click("查原停发指令");
  await screen.findByText(/逐个核实/);
  await act(async () => finish());
  expect(screen.queryByRole("button", { name: "紧急停发" })).toBeNull();
  expect(screen.getByText(/逐个核实/)).toBeVisible();
});

test("有健康场所仍显示另一来源盘口异常造成的阻断", async () => {
  const access = client(),
    pairs = data["active-pairs"];
  access.request.mockResolvedValueOnce(
    reply({
      ...pairs,
      items: [
        {
          ...pairs.items[0],
          blocked: true,
          bookInvalid: true,
          legs: [{ instrument: "BTC/USDT", venues: ["beta"], blocked: true, bookInvalid: true }],
        },
      ],
    }),
  );
  await enter(access, "在用币对");
  expect(await screen.findByText("盘口异常，报价受阻")).toHaveAttribute("data-warn", "true");
  expect(screen.getByText(/报价虽有余量/)).toHaveAttribute("data-warn", "true");
  expect(screen.getByText(/即使还有其他场所/)).toBeVisible();
  expect(screen.getByText(/至少一侧有可用深度/)).toHaveTextContent(
    "具体方向、数量和会话状态在询价时复核",
  );
  expect(screen.getByText("BTC/USDT", { selector: "b" }).parentElement).toHaveTextContent("beta");
  expect(screen.queryByText(/该腿无可用场所/)).toBeNull();
  expect(screen.queryByText("配置可用")).toBeNull();
});

test("旧版来源引用标为脱敏，不能误认成用户名", async () => {
  const access = client(),
    actor = "ACTOR-REF-123456789012345678901234";
  access.request.mockResolvedValueOnce(rules({ ...spread, actor }));
  await enter(access);
  expect(await screen.findByText("修改人已脱敏 · " + actor)).toBeVisible();
});
