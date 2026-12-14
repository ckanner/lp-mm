import { once } from "node:events";
import { createServer } from "node:http";
import { expect, test } from "@playwright/test";
import { halt, ladder, running } from "../dealerSample";
import sample from "../fixtures/operations.json" with { type: "json" };

const platform = "http://127.0.0.1:4175";
const ops = "http://127.0.0.1:4176";
const token = "A".repeat(43);
const first = {
  role: "ops-reader",
  organization: "ORG1",
  principal: "OP-1",
  account: "",
  grants: ["CONFIG_READ"],
  tradingLead: false,
  authorizationVersion: "4",
  accounts: [],
  csrf: token,
};
function session() {
  return { ...first, expiresAt: new Date(Date.now() + 600000).toISOString() };
}

test("W06 · 第二个标签续期后第一标签立即清屏，敏感信息不会随广播传出", async ({
  context,
  page,
}) => {
  const original = session();
  let active = original;
  await context.route("**/*", (route) => {
    const req = route.request(),
      url = new URL(req.url());
    if (url.origin !== ops) return route.abort();
    if (!["xhr", "fetch"].includes(req.resourceType())) return route.continue();
    if (url.pathname === "/ops/v1/session") return route.fulfill({ json: active });
    if (req.headers()["x-csrf-token"] !== active.csrf)
      return route.fulfill({ status: 403, json: { code: "FORBIDDEN", requestId: "expired" } });
    if (url.pathname === "/ops/v1/session/renew") {
      active = { ...original, csrf: "E".repeat(43), authorizationVersion: "5" };
      return route.fulfill({ json: active });
    }
    if (url.pathname === "/ops/v1/catalogue") return route.fulfill({ json: sample.catalogue });
    return route.abort();
  });
  await page.goto(`${ops}/app`);
  await expect(page.getByText("远岸贸易").first()).toBeVisible();
  const capture = page.evaluate(
    () =>
      new Promise((resolve) => {
        const channel = new BroadcastChannel("lpmm:session:ops");
        channel.onmessage = (event) => {
          channel.close();
          resolve(event.data);
        };
      }),
  );
  const other = await context.newPage();
  await other.goto(`${ops}/app`);
  await other.getByRole("button", { name: "续期" }).press("Enter");
  await expect(other.getByText(/授权版本 5/)).toBeVisible();
  await expect(page.getByText(/授权已失效/)).toBeVisible();
  expect(await capture).toBe("changed");
  await expect(page.getByText("远岸贸易")).toHaveCount(0);
  await expect(page.getByText(/OP-1/)).toHaveCount(0);
  expect(await page.evaluate(() => localStorage.length + sessionStorage.length)).toBe(0);
  await other.close();
});

for (const mechanism of ["direct", "foreground"] as const) {
  test(`W06 · 另一用户接管 Cookie 时旧页拒绝首个读取 · ${mechanism}`, async ({ page, context }) => {
    const original = session();
    const replacement = {
      ...original,
      organization: "ORG2",
      principal: "OP-2",
      csrf: "E".repeat(43),
    };
    const failed: string[] = [];
    // WebKit attaches cookies after Playwright's route handler. Let a fixture
    // on an ephemeral loopback port decide which synthetic user is active.
    const changed: string[] = [];
    const server = createServer((request, response) => {
      const reply = (payload: unknown, status = 200) => {
        response.writeHead(status, {
          "Content-Type": "application/json",
          "Cache-Control": "no-store",
        });
        response.end(JSON.stringify(payload));
      };
      const path = new URL(request.url ?? "/", "http://127.0.0.1").pathname;
      if (request.method !== "GET") return reply({}, 405);
      const newer = request.headers.cookie?.split(/;\s*/).includes("identity=second");
      if (newer) changed.push(path);
      if (path === "/ops/v1/session") return reply(newer ? replacement : original);
      if (newer && request.headers["x-csrf-token"] === original.csrf) {
        failed.push(path);
        return reply({ code: "FORBIDDEN", requestId: "stale" }, 403);
      }
      if (path === "/ops/v1/catalogue") {
        return reply({ ...sample.catalogue, items: newer ? [] : sample.catalogue.items });
      }
      return reply({}, 404);
    });
    server.listen(0, "127.0.0.1");
    try {
      await once(server, "listening");
      const address = server.address();
      if (!address || typeof address === "string") throw new Error("缺少本机测试端口");
      const origin = `http://127.0.0.1:${address.port}`;
      await page.route("**/*", async (route) => {
        const req = route.request(),
          url = new URL(req.url());
        if (url.origin !== origin) return route.abort();
        if (["xhr", "fetch"].includes(req.resourceType())) return route.continue();
        const response = await route.fetch({ url: ops + url.pathname, maxRedirects: 0 });
        return route.fulfill({ response });
      });
      await page.goto(`${origin}/app`);
      await expect(page.getByText("远岸贸易").first()).toBeVisible();
      expect(changed).toEqual([]);
      await context.addCookies([
        { name: "identity", value: "second", url: origin, httpOnly: true },
      ]);
      if (mechanism === "direct")
        await page.getByRole("button", { name: "各项配置" }).press("Enter");
      else await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
      await expect(page.getByText(/授权已失效/)).toBeVisible();
      expect(changed[0]).toBe(mechanism === "direct" ? "/ops/v1/catalogue" : "/ops/v1/session");
      expect(failed).toEqual(mechanism === "direct" ? ["/ops/v1/catalogue"] : []);
      await expect(page.getByText(/OP-1|OP-2|远岸贸易|ORG1|ORG2/)).toHaveCount(0);
      await expect(page.getByLabel("账号")).toHaveValue("");
    } finally {
      server.closeAllConnections();
      await new Promise<void>((resolve) => server.close(() => resolve()));
    }
  });
}

for (const width of [360, 1280]) {
  test(`T32 · ${width} px · 其他交易员停发、前台刷新、读取故障与急停原号查回`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 });
    const profile = {
      ...session(),
      role: "dealer",
      principal: "TR",
      accounts: [{ id: "A", name: "客户甲", internal: false }],
      grants: ["RISK_READ"],
    };
    let current = running;
    let offline = false,
      sent = "",
      recovery = false;
    const writes: string[] = [];
    const errors: string[] = [];
    await page.route("**/*", (route) => {
      const req = route.request(),
        url = new URL(req.url());
      if (url.origin !== platform) return route.abort();
      if (!["xhr", "fetch"].includes(req.resourceType())) return route.continue();
      const path = url.pathname;
      if (path === "/v1/session") return route.fulfill({ json: profile });
      if (req.headers()["x-csrf-token"] !== token) errors.push(path);
      if (req.method() === "POST") writes.push(path);
      if (path === "/v1/pairs")
        return route.fulfill({
          json: {
            items: [
              { base: "BTC", counter: "USDT", precision: { quantity: 8, price: 2, amount: 2 } },
            ],
          },
        });
      if (path === "/v1/trader/ladder") return route.fulfill({ json: ladder() });
      if (path === "/v1/trader/control")
        return offline
          ? route.fulfill({ status: 503, json: { code: "RESULT_UNKNOWN", requestId: "s" } })
          : route.fulfill({ json: current });
      if (path === "/v1/trader/halt") {
        sent = req.postDataJSON().commandId;
        return route.abort("timedout");
      }
      if (path === `/v1/trader/halt/${sent}` && sent && recovery) {
        return route.fulfill({ json: { ...halt(sent), revision: "11" } });
      }
      errors.push(path);
      return route.abort();
    });
    const show = () => page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
    const button = (name: string | RegExp) => page.getByRole("button", { name });
    await page.goto(`${platform}/app`);
    await button(/卖 1，填入买入/).press("Enter");
    await expect(button("生成客户报价")).toBeEnabled();
    current = halt("someone-else");
    await show();
    await expect(page.getByText("全部执行端已停发")).toBeVisible();
    await expect(page.getByText("暂停新报价与提交")).toBeVisible();
    await expect(button("生成客户报价")).toHaveCount(0);
    current = { ...running, revision: "10" };
    await show();
    await expect(button("一键停止新对冲")).toBeEnabled();
    offline = true;
    await page.reload();
    await expect(button("重新查询控制状态")).toBeVisible();
    await expect(page.getByText("暂停新报价与提交")).toBeVisible();
    await expect(button("一键停止新对冲")).toBeInViewport();
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
      true,
    );
    await button("一键停止新对冲").press("Enter");
    await expect(button("查询停发进度")).toBeEnabled();
    recovery = true;
    offline = false;
    current = { ...running, revision: "12" };
    await button("查询停发进度").press("Enter");
    await expect(page.getByText("对冲运行中")).toBeVisible();
    await expect(page.getByText("版本 12")).toBeVisible();
    await expect(button("一键停止新对冲")).toBeInViewport();
    await expect(button("已停发")).toHaveCount(0);
    expect(writes).toEqual(["/v1/trader/halt"]);
    expect(errors).toEqual([]);
    expect(await page.evaluate(() => sessionStorage.length)).toBe(0);
  });
}
