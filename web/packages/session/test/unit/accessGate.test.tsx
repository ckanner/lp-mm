import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test, vi } from "vitest";
import { AccessGate } from "../../src/AccessGate";
import * as identity from "../../src/identity";
import { expiry, response, session } from "../samples";

const button = (name: string) => screen.getByRole("button", { name });
const present = (text: string) => expect(document.body).toHaveTextContent(text);
const fill = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } });
function login() {
  fill("账号", "demo");
  fill("密码", "local:test");
  fill("六位动态口令", "012345");
}
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

test("登录先验动态口令，失败清空表单，续期替换授权，退出返回登录", async () => {
  const api = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(response({}, 401));
  const user = userEvent.setup();
  render(<AccessGate area="platform" />);
  await screen.findByLabelText("账号");
  await user.click(button("登录"));
  present("请填写账号");
  fill("账号", "demo");
  await user.click(button("登录"));
  fill("密码", "test");
  fill("六位动态口令", "12x");
  await user.click(button("登录"));
  expect(api).toHaveBeenCalledTimes(1);
  login();
  api.mockResolvedValueOnce(response({}, 401));
  await user.click(button("登录"));
  present("不正确");
  expect(screen.getByLabelText("密码")).toHaveValue("");
  login();
  api.mockResolvedValueOnce(response({}, 429));
  await user.click(button("登录"));
  present("频繁");
  expect(screen.getByLabelText("六位动态口令")).toHaveValue("");
  login();
  api.mockResolvedValueOnce(
    response(session("dealer", { accounts: [{ id: "H", name: "内部甲", internal: true }] })),
  );
  await user.click(button("登录"));
  present("内部账户");
  present("授权版本 2");
  api.mockResolvedValueOnce(response(session("dealer", { authorizationVersion: "3" })));
  await user.click(button("续期"));
  present("授权版本 3");
  api.mockResolvedValueOnce(response(null, 204));
  await user.click(button("退出"));
  present("已安全退出");
  expect(screen.queryByText("授权账户")).toBeNull();
});
test("读取故障不能进入样例，注销结果未知只检查会话，撤权清除旧内容", async () => {
  const api = vi.spyOn(globalThis, "fetch").mockRejectedValueOnce(Error("not shown"));
  const user = userEvent.setup();
  render(
    <AccessGate area="ops">
      {(access) => (
        <button type="button" onClick={() => access.request("/risk").catch(() => {})}>
          受保护的操作
        </button>
      )}
    </AccessGate>,
  );
  await screen.findByText(/无法确认当前会话/);
  expect(screen.queryByLabelText("账号")).toBeNull();
  api.mockResolvedValueOnce(response({}, 429));
  await user.click(button("检查当前会话"));
  present("频繁");
  api.mockResolvedValueOnce(response(session("operator")));
  await user.click(button("检查当前会话"));
  api.mockRejectedValueOnce(Error("lost"));
  await user.click(button("退出"));
  present("退出结果尚未确认");
  api.mockResolvedValueOnce(response(session("operator")));
  await user.click(button("检查当前会话"));
  api.mockResolvedValueOnce(response({}, 403));
  await user.click(button("受保护的操作"));
  present("会话或授权已失效");
  expect(screen.queryByText("受保护的操作")).toBeNull();
});
test("页面恢复时重查会话，迟到请求丢弃，切回已过期页及时清屏", async () => {
  const profile = session("customer", { expiresAt: expiry(120000), authorizationVersion: "4" });
  const api = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(response(profile));
  render(<AccessGate area="platform" />);
  await screen.findByText("授权账户");
  window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: false }));
  expect(api).toHaveBeenCalledTimes(1);
  let finish: (r: Response) => void = () => {};
  api.mockImplementationOnce(
    () =>
      new Promise((resolve) => {
        finish = resolve;
      }),
  );
  await act(async () =>
    window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true })),
  );
  present("正在核验");
  expect(screen.getByText("授权账户")).not.toBeVisible();
  api.mockResolvedValueOnce(response(profile));
  await act(async () =>
    window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true })),
  );
  await act(async () => finish(response(session("operator"))));
  present("授权版本 4");
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(Date.now() + 130000);
  act(() => document.dispatchEvent(new Event("visibilitychange")));
  present("会话或授权已失效");
  expect(screen.queryByText("远岸示例")).toBeNull();
});
test("同一批次重复提交登录仅发送一次，续期被拒绝后要求重新登录", async () => {
  const api = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(response({}, 401));
  render(<AccessGate area="platform" />);
  await screen.findByLabelText("账号");
  login();
  const submit = button("登录");
  api.mockResolvedValueOnce(response(session()));
  await act(async () => {
    submit.click();
    submit.click();
  });
  expect(api).toHaveBeenCalledTimes(2);
  api.mockResolvedValueOnce(response({}, 403));
  await userEvent.setup().click(button("续期"));
  present("当前会话已结束");
});
test("退出操作互斥，已卸载视图忽略迟到的成功响应", async () => {
  const api = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(response(session()));
  const view = render(<AccessGate area="platform" />);
  const exit = await screen.findByRole("button", { name: "退出" });
  let finish: (value: Response) => void = () => {};
  api.mockImplementationOnce(
    () =>
      new Promise((resolve) => {
        finish = resolve;
      }),
  );
  act(() => {
    exit.click();
    exit.click();
  });
  expect(api).toHaveBeenCalledTimes(2);
  view.unmount();
  await act(async () => finish(response(null, 204)));
  expect(screen.queryByText("已安全退出。")).toBeNull();
});

test("另一标签更换角色或 Cookie 后当前页面立即清空，不接收新身份的数据", async () => {
  const sessions: Channel[] = [];
  class Channel {
    onmessage?: () => void;
    postMessage = vi.fn();
    close = vi.fn();
    readonly name: string;
    constructor(name: string) {
      this.name = name;
      sessions.push(this);
    }
  }
  vi.stubGlobal("BroadcastChannel", Channel);
  const first = session("operator"),
    other = { ...first, principal: "OTHER" };
  const api = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(response(first));
  const view = render(<AccessGate area="ops" />);
  await screen.findByText("授权账户");
  const peer = sessions[0];
  if (!peer) throw Error();
  expect(peer.name).toBe("lpmm:session:ops");
  act(() => peer.onmessage?.());
  present("会话或授权已失效");
  expect(screen.queryByText("授权账户")).toBeNull();
  api.mockResolvedValueOnce(response(first));
  login();
  await userEvent.setup().click(button("登录"));
  expect(peer.postMessage.mock.calls).toEqual([["changed"]]);
  api.mockResolvedValueOnce(response(other));
  await act(async () => document.dispatchEvent(new Event("visibilitychange")));
  present("会话或授权已失效");
  expect(screen.queryByText(/OTHER/)).toBeNull();
  view.unmount();
  expect(peer.close).toHaveBeenCalledTimes(1);
});
test("浏览器不允许广播仍须隐藏旧内容、回到前台重新核验、退出时废弃核验", async () => {
  vi.stubGlobal("BroadcastChannel", undefined);
  const first = session();
  const api = vi
    .spyOn(globalThis, "fetch")
    .mockResolvedValueOnce(response({}, 401))
    .mockResolvedValueOnce(response(first));
  const view = render(<AccessGate area="platform" />);
  await screen.findByLabelText("账号");
  await act(async () =>
    window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true })),
  );
  expect(screen.getByText("授权账户")).toBeVisible();
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
  act(() => document.dispatchEvent(new Event("visibilitychange")));
  expect(screen.getByText("授权账户")).not.toBeVisible();
  expect(api).toHaveBeenCalledTimes(2);
  hidden.mockReturnValue(false);
  api.mockResolvedValueOnce(response(first));
  await act(async () => document.dispatchEvent(new Event("visibilitychange")));
  expect(screen.getByText("授权账户")).toBeVisible();
  let release: (r: Response) => void = () => {};
  api.mockImplementationOnce(
    () =>
      new Promise((r) => {
        release = r;
      }),
  );
  act(() => document.dispatchEvent(new Event("visibilitychange")));
  view.unmount();
  await act(async () => release(response(first)));
  expect(api.mock.calls.at(-1)?.[1]?.signal?.aborted).toBe(true);
});

test("核验完成但渲染前再次切到后台，上一核验不得提前打开旧页面", async () => {
  const profile = session("operator");
  vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(response(profile));
  const lease = await identity.authenticate({
    area: "ops",
    signal: new AbortController().signal,
    revoked: vi.fn(),
  });
  let unlock: () => void = () => {};
  const verify = vi.fn().mockReturnValue(
    new Promise<void>((resolve) => {
      unlock = resolve;
    }),
  );
  vi.spyOn(identity, "authenticate").mockResolvedValue({ ...lease, verify });
  render(<AccessGate area="ops" />);
  await screen.findByText("授权账户");
  act(() => document.dispatchEvent(new Event("visibilitychange")));
  vi.spyOn(document, "hidden", "get").mockReturnValue(true);
  act(() => document.dispatchEvent(new Event("visibilitychange")));
  await act(async () => unlock());
  expect(verify.mock.calls[0]?.[0].aborted).toBe(true);
  expect(screen.getByText("授权账户")).not.toBeVisible();
});
test("前台静止直到自然过期时清屏，无须操作下一条接口", async () => {
  vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"] });
  vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
    response(session("customer", { expiresAt: expiry(100) })),
  );
  await act(async () => {
    render(<AccessGate area="platform" />);
  });
  expect(screen.getByText("授权账户")).toBeVisible();
  await act(async () => vi.advanceTimersByTimeAsync(100));
  present("会话或授权已失效");
  expect(screen.queryByText("授权账户")).toBeNull();
});

test("测试部署使用本站登录入口，管理入口只对有权限的指定运营账户显示", async () => {
  const meta = document.createElement("meta");
  meta.name = "lpmm-test-access";
  document.head.append(meta);
  const api = vi.spyOn(globalThis, "fetch");
  try {
    api.mockResolvedValueOnce(response({}, 401));
    const gate = render(<AccessGate area="platform" />);
    expect(await screen.findByText("重新登录")).toHaveAttribute("href", "/access");
    expect(screen.queryByLabelText("六位动态口令")).toBeNull();
    gate.unmount();
    for (const [area, principal, grants, admin] of [
      ["platform", "buyer", [], false],
      ["ops", "observer", [], false],
      ["ops", "finance", [], false],
      ["ops", "finance", ["USER_ADMIN"], true],
    ] as const) {
      api.mockResolvedValueOnce(
        response(
          session(area === "platform" ? "customer" : "operator", {
            principal,
            grants: [...grants],
          }),
        ),
      );
      const view = render(<AccessGate area={area} />);
      await screen.findByText("退出");
      expect(screen.queryByText("验证器设置")).toBeNull();
      expect(Boolean(screen.queryByText("测试用户管理"))).toBe(admin);
      view.unmount();
    }
  } finally {
    meta.remove();
  }
});
