import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { once } from "node:events";
import { cpSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { createServer, request } from "node:https";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { afterAll, test, vi } from "vitest";
import { configuration, launch } from "../scripts/site-server.mjs";
import { cert } from "./siteCert.mjs";

const root = mkdtempSync(join(tmpdir(), "lpmm-site-"));
afterAll(() => rmSync(root, { recursive: true, force: true }));
const site = cert(
  root,
  "site",
  "DNS:platform.localhost,DNS:ops.localhost,DNS:ops.internal,DNS:wallet.localhost",
);
const api = cert(root, "api", "IP:127.0.0.1,DNS:localhost");
const env = {
  LPMM_SITE_CERT: site.pem,
  LPMM_SITE_KEY: join(root, "site.key"),
  LPMM_SITE_CA: api.pem,
};
const sites = resolve("artifacts/sites");

function send(port, authority, path, options = {}) {
  return new Promise((accept, reject) => {
    const req = request(
      {
        hostname: options.hostname ?? "127.0.0.1",
        port,
        ca: site.cert,
        servername: authority.split(":")[0],
        path,
        agent: false,
        method: options.method ?? "GET",
        headers: { host: authority, ...options.headers },
      },
      (res) => {
        const parts = [];
        res.on("data", (chunk) => parts.push(chunk));
        res.on("end", () =>
          accept({
            status: res.statusCode,
            headers: res.headers,
            body: Buffer.concat(parts).toString(),
          }),
        );
        res.on("error", reject);
      },
    );
    req.on("error", reject);
    req.end(options.body);
  });
}
async function port(address = "127.0.0.1") {
  const socket = createServer().listen(0, address);
  await once(socket, "listening");
  const value = socket.address().port;
  socket.close();
  await once(socket, "close");
  return value;
}
async function start(t, name, extra) {
  const listen = await port(extra.LPMM_SITE_LISTEN);
  const host = `${name}.localhost:${listen}`;
  const server = launch(
    [name],
    { ...env, ...extra, LPMM_SITE_ORIGIN: `https://${host}`, LPMM_SITE_PORT: String(listen) },
    sites,
  );
  await once(server, "listening");
  t.onTestFinished(() => server.close());
  return { listen, host };
}
async function backend(t, identity = api) {
  const requests = [];
  const server = createServer(identity, async (req, res) => {
    const chunks = [];
    for await (const part of req) chunks.push(part);
    requests.push({
      headers: req.headers,
      body: Buffer.concat(chunks).toString(),
      url: req.url,
      method: req.method,
    });
    if (req.url.endsWith("/submissions")) {
      req.socket.destroy();
      return;
    }
    if (req.url.endsWith("/other")) {
      res.writeHead(302, { location: "https://off.invalid" });
      res.end();
      return;
    }
    if (req.url.endsWith("/partial")) {
      res.writeHead(200, { "content-type": "application/json", "content-length": "64" });
      res.write("{}");
      res.end();
      return;
    }
    if (req.url.endsWith("/logout")) {
      res.writeHead(204);
      res.end();
      return;
    }
    res.writeHead(200, {
      date: "Thu, 01 Jan 2099 00:00:00 GMT",
      "x-request-id": "test",
      "x-private": "not-relayed",
      "set-cookie": [
        "__Host-lpmm-platform=value; Path=/; Secure; HttpOnly; SameSite=Strict",
        "__Host-lpmm-ops=value; Path=/; Secure; HttpOnly; SameSite=Strict",
        "__Host-lpmm-wallet=value; Path=/; Secure; HttpOnly; SameSite=Strict",
        "__Host-lpmm-wallet-device=known; Max-Age=60; Path=/; Secure; HttpOnly; SameSite=Strict",
        "__Host-lpmm-wallet-other=value; Path=/; Secure; HttpOnly; SameSite=Strict",
      ],
      "content-type": "application/json",
    });
    res.end("{}");
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  t.onTestFinished(() => server.close());
  return { requests, url: `https://127.0.0.1:${server.address().port}`, server };
}

test("按入口装载配置。外部部署须明确指定 HTTPS 站点和上游", () => {
  for (const [app, listen, target] of [
    ["platform", 5173, 8080],
    ["ops", 5174, 8081],
    ["wallet", 5175, 8082],
  ]) {
    const conf = configuration([app], env);
    assert.equal(conf.port, listen);
    assert.equal(conf.api.origin, `https://127.0.0.1:${target}`);
  }
  const remote = configuration(["ops"], {
    ...env,
    LPMM_SITE_LISTEN: "::1",
    LPMM_SITE_ORIGIN: "https://ops.internal",
    LPMM_SITE_API: "https://api.internal",
  });
  assert.equal(remote.site.host, "ops.internal");
  assert.equal(remote.tls.servername, "api.internal");
  for (const args of [[], ["demo"], ["toString"], ["platform", "ops"]])
    assert.throws(() => configuration(args, env));
  for (const extra of [
    { LPMM_SITE_LISTEN: "api.internal" },
    { LPMM_SITE_PORT: "65536" },
    { LPMM_SITE_LISTEN: "::1" },
    { LPMM_SITE_ORIGIN: "https://ops.internal" },
    { LPMM_SITE_ORIGIN: "https://other.internal", LPMM_SITE_API: "https://api.internal" },
    { LPMM_SITE_KEY: undefined },
    { LPMM_SITE_CA: env.LPMM_SITE_KEY },
    ...[
      "http://127.0.0.1",
      "https://api.internal/v1",
      "https://api.internal:0",
      "https://ops.localhost:5174",
      "https://127.0.0.1:5174",
    ].map((LPMM_SITE_API) => ({ LPMM_SITE_API })),
  ])
    assert.throws(() => configuration(["ops"], { ...env, ...extra }));
});

test("校验站点标识、文件范围和实际构建摘要", () => {
  const copy = join(root, "copy");
  cpSync(join(sites, "ops"), join(copy, "platform"), { recursive: true });
  assert.throws(() => launch(["platform"], env, copy), /部署包/);
  cpSync(join(sites, "ops"), join(copy, "ops"), { recursive: true });
  writeFileSync(join(copy, "ops", "index.html"), "update");
  assert.throws(() => launch(["ops"], env, copy), /摘要/);
  writeFileSync(
    join(copy, "ops", "site.json"),
    JSON.stringify({ entry: "ops", files: { "../sibling.js": "", "index.html": "" } }),
  );
  assert.throws(() => launch(["ops"], env, copy), /名称/);
  assert.throws(() => launch(["ops"], env));
});

test("钱包站点缺少或改坏路由上限时拒绝启动", () => {
  const copy = join(root, "limits");
  cpSync(join(sites, "wallet"), join(copy, "wallet"), { recursive: true });
  const path = join(copy, "wallet", "site.json");
  const release = JSON.parse(readFileSync(path, "utf8"));
  for (const limits of [
    undefined,
    {},
    { "PATCH /wallet/v1/session": 1 },
    { "GET /v1/session": 1 },
    { "GET /wallet/v1/session": 0 },
    { "GET /wallet/v1/session": "65536" },
    { "POST /wallet/v1/.*": 65536 },
  ]) {
    writeFileSync(path, JSON.stringify({ ...release, limits }));
    assert.throws(() => launch(["wallet"], env, copy), /路由上限/);
  }
});

test("钱包站点只转发契约内的动词与路径，逐路由限制请求体，写请求不重放", async (t) => {
  const back = await backend(t);
  const { listen, host } = await start(t, "wallet", { LPMM_SITE_API: back.url });
  const origin = `https://${host}`;
  const call = (method, path, size, headers = {}) =>
    send(listen, host, path, {
      method,
      headers: { origin, ...(size ? { "content-length": String(size) } : {}), ...headers },
      ...(size === undefined ? {} : { body: "X".repeat(size) }),
    });
  assert.match((await call("GET", "/app")).body, /<title>Octoport<\/title>/);
  for (const [method, path] of [
    ["GET", "/v1/session"],
    ["GET", "/ops/v1/session"],
    ["POST", "/webhooks/v1/kyc"],
    ["GET", "/wallet/healthz"],
    ["GET", "/wallet/v1/unknown"],
    ["PUT", "/wallet/v1/session"],
    ["DELETE", "/wallet/v1/kyc/attachments"],
    ["DELETE", "/wallet/v1/kyc/attachments/A1/more"],
    ["PATCH", "/wallet/v1/password"],
    ["HEAD", "/wallet/v1/session"],
    ["GET", "/wallet/v1/transactions/%2e%2e"],
  ])
    assert.equal((await call(method, path)).status, 404, `${method} ${path}`);
  const kib = 1024;
  const limits = [
    ["POST", "/wallet/v1/withdrawals", 64 * kib],
    ["PUT", "/wallet/v1/password", 64 * kib],
    ["PUT", "/wallet/v1/kyc/draft", 256 * kib],
    ["PUT", "/wallet/v1/kyc/attachments/A1", 5 * kib * kib],
    ["PUT", "/wallet/v1/recovery/attachments/A1", 5 * kib * kib],
    ["DELETE", "/wallet/v1/kyc/attachments/A1", 64 * kib],
  ];
  for (const [method, path, limit] of limits)
    assert.equal(
      (await call(method, path, undefined, { "content-length": String(limit + 1) })).status,
      413,
      path,
    );
  assert.equal((await call("GET", "/wallet/v1/session", 1)).status, 413);
  assert.equal(
    (await call("PUT", "/wallet/v1/password", undefined, { "transfer-encoding": "chunked" }))
      .status,
    413,
  );
  for (const method of ["POST", "PUT", "DELETE"]) {
    const [, path] = limits.find(([verb]) => verb === method);
    assert.equal((await send(listen, host, path, { method })).status, 403, method);
  }
  assert.equal(
    (await call("GET", "/wallet/v1/session", undefined, { origin: "https://ops.localhost" }))
      .status,
    403,
  );
  assert.equal(back.requests.length, 0);

  for (const [method, path, limit] of limits)
    assert.equal((await call(method, path, limit)).status, 200, path);
  assert.deepEqual(
    back.requests.map((row) => [row.method, row.url, row.body.length]),
    limits,
  );
  const reply = await call("GET", "/wallet/v1/transactions?cursor=a", undefined, {
    cookie:
      "__Host-lpmm-platform=a; __Host-lpmm-wallet=own; __Host-lpmm-ops=b; __Host-lpmm-wallet-device=known; __Host-lpmm-wallet-other=d; other=c",
    "x-account-id": "AC1",
  });
  assert.deepEqual(reply.headers["set-cookie"], [
    "__Host-lpmm-wallet=value; Path=/; Secure; HttpOnly; SameSite=Strict",
    "__Host-lpmm-wallet-device=known; Max-Age=60; Path=/; Secure; HttpOnly; SameSite=Strict",
  ]);
  // The wallet page takes its time from the site, not from the service behind it.
  assert(Math.abs(Date.parse(reply.headers.date) - Date.now()) < 60000, reply.headers.date);
  const last = back.requests.at(-1);
  assert.equal(last.headers.cookie, "__Host-lpmm-wallet=own; __Host-lpmm-wallet-device=known");
  assert.equal(last.headers["x-lpmm-site-proxy"], "wallet");
  assert.equal(last.url, "/wallet/v1/transactions?cursor=a");
  const before = back.requests.length;
  assert.equal((await call("POST", "/wallet/v1/kyc/submissions", 2)).status, 502);
  assert.equal(back.requests.length, before + 1);
});

test("独立平台仅访问已打包资源，真实 HTTPS 转发只保留本站会话和请求头", async (t) => {
  const back = await backend(t);
  const { listen, host } = await start(t, "platform", { LPMM_SITE_API: back.url });
  const get = (path, options) => send(listen, host, path, options);
  const main = await get("/app");
  assert.equal(main.status, 200);
  assert.match(main.body, /交易平台/);
  assert.match(main.headers["content-security-policy"], /connect-src 'self'/);
  assert.equal((await get("/")).body, main.body);
  assert.equal((await get("/app", { method: "HEAD" })).body, "");
  const asset = main.body.match(/src="(\/assets\/[^"]+\.js)"/)[1];
  assert.equal((await get(asset)).headers["content-type"], "text/javascript");
  for (const path of [
    "/site.json",
    "/site.mjs",
    "/index.html",
    "/ops/v1/session",
    "/v1/",
    "/v1/../ops",
    "/v1//orders",
    "/v1/%2e",
  ]) {
    assert.equal((await get(path)).status, 404);
  }
  assert.equal((await get("/app", { method: "POST" })).status, 404);
  assert.equal((await get("/v1/session", { method: "PUT" })).status, 404);
  for (const headers of [
    { host: "ops.localhost" },
    { "x-lpmm-site-proxy": "platform" },
    { origin: "https://ops.localhost" },
    { "sec-fetch-site": "same-site" },
    { "x-csrf-token": ["first", "second"] },
  ]) {
    assert.equal((await get("/v1/session", { headers })).status, 403);
  }
  assert.equal((await get("/v1/orders", { method: "POST" })).status, 403);
  const origin = `https://${host}`;
  assert.equal(
    (await get("/v1/orders", { method: "POST", headers: { origin }, body: "X".repeat(65537) }))
      .status,
    413,
  );
  assert.equal(back.requests.length, 0);
  const result = await get("/v1/orders", {
    method: "POST",
    headers: {
      origin,
      "content-type": "application/json",
      "x-csrf-token": "local",
      "x-account-id": "client",
      "sec-fetch-site": "same-origin",
      "X-Lpmm-Client-IP": ["192.0.2.1", "192.0.2.2"],
      "x-forwarded-for": "192.0.2.3",
      "x-real-ip": "192.0.2.4",
      forwarded: "for=192.0.2.5",
      cookie: "__Host-lpmm-ops=ignored; __Host-lpmm-platform=local",
    },
    body: "{}",
  });
  assert.equal(result.status, 200);
  assert.equal(result.body, "{}");
  assert.equal(result.headers["x-request-id"], "test");
  assert.equal(result.headers["x-private"], undefined);
  assert.deepEqual(result.headers["set-cookie"], [
    "__Host-lpmm-platform=value; Path=/; Secure; HttpOnly; SameSite=Strict",
  ]);
  const [first] = back.requests;
  assert.equal(first.body, "{}");
  assert.equal(first.headers.origin, origin);
  assert.equal(first.headers.host, host);
  assert.equal(first.headers["x-lpmm-site-proxy"], "platform");
  assert.equal(first.headers.cookie, "__Host-lpmm-platform=local");
  assert.equal(first.headers["x-csrf-token"], "local");
  assert.equal(first.headers["x-account-id"], "client");
  assert.equal(first.headers["x-lpmm-client-ip"], "127.0.0.1");
  assert.equal(first.headers["x-forwarded-for"], undefined);
  assert.equal(first.headers["x-real-ip"], undefined);
  assert.equal(first.headers.forwarded, undefined);
  assert.equal((await get("/v1/orders?limit=1&party=a%2Fb")).status, 200);
  assert.equal(back.requests[1].url, "/v1/orders?limit=1&party=a%2Fb");
  assert.equal(
    (await get("/v1/session/logout", { method: "POST", headers: { origin }, body: "{}" })).status,
    204,
  );
  assert.equal((await get("/v1/other")).status, 502);
  await assert.rejects(get("/v1/partial"));
  assert.equal(back.requests.length, 5);
});

test("运营站仅将入站 HTTPS 对端 IPv6 写给 IPv4 上游，忽略浏览器提供的地址", async (t) => {
  const back = await backend(t);
  const { listen, host } = await start(t, "ops", {
    LPMM_SITE_LISTEN: "::1",
    LPMM_SITE_API: back.url,
  });
  const result = await send(listen, host, "/ops/v1/session/login", {
    hostname: "::1",
    method: "POST",
    headers: {
      origin: `https://${host}`,
      "x-lpmm-client-ip": "2001:db8::1",
      "x-forwarded-for": "2001:db8::2",
    },
    body: "{}",
  });
  assert.equal(result.status, 200);
  assert.equal(back.requests.length, 1);
  assert.equal(back.requests[0].headers["x-lpmm-client-ip"], "::1");
  assert.equal(back.requests[0].headers["x-forwarded-for"], undefined);
});

test("经过配置的入口时，只认该对端给出的唯一客户地址，其他情形一律拒绝", async (t) => {
  const back = await backend(t);
  for (const LPMM_SITE_PROXY of ["", "entrance", "127.0.0.1,::1", "::ffff:127.0.0.1"])
    assert.throws(() => configuration(["ops"], { ...env, LPMM_SITE_PROXY }), /受信入口/);
  const path = "/ops/v1/session";
  const entrance = await start(t, "ops", {
    LPMM_SITE_API: back.url,
    LPMM_SITE_PROXY: "127.0.0.1",
  });
  const from = (value) => (value === undefined ? {} : { "x-lpmm-client-ip": value });
  const ask = (at, value) => send(at.listen, at.host, path, { headers: from(value) });
  for (const [value, seen] of [
    ["203.0.113.7", "203.0.113.7"],
    ["::ffff:203.0.113.7", "203.0.113.7"],
    ["2001:db8::7", "2001:db8::7"],
  ]) {
    assert.equal((await ask(entrance, value)).status, 200);
    assert.equal(back.requests.at(-1).headers["x-lpmm-client-ip"], seen);
  }
  // The entrance has to name one address. A list or a second line is a chain
  // that nobody has checked.
  for (const value of [
    undefined,
    "",
    "client",
    "203.0.113.7, 198.51.100.1",
    ["203.0.113.7", "198.51.100.1"],
  ])
    assert.equal((await ask(entrance, value)).status, 403, String(value));
  // Another machine of the same network is not the entrance.
  const stranger = await start(t, "ops", {
    LPMM_SITE_API: back.url,
    LPMM_SITE_PROXY: "192.0.2.9",
  });
  assert.equal((await ask(stranger, "203.0.113.7")).status, 403);
  assert.equal((await send(stranger.listen, stranger.host, "/app")).status, 200);
  assert.equal(back.requests.length, 3);
});

test("上游证书未受信或名称不匹配时不发送业务请求，停服时网页仍然可访问", async (t) => {
  const alien = await backend(t, site);
  for (const CA of [site.pem, api.pem]) {
    const { listen, host } = await start(t, "ops", { LPMM_SITE_CA: CA, LPMM_SITE_API: alien.url });
    assert.equal((await send(listen, host, "/ops/v1/session")).status, 502);
  }
  assert.equal(alien.requests.length, 0);
  const down = `https://127.0.0.1:${await port()}`;
  const { listen, host } = await start(t, "ops", { LPMM_SITE_API: down });
  assert.equal((await send(listen, host, "/ops/v1/session")).status, 502);
  assert.equal((await send(listen, host, "/app")).status, 200);
});

test("仅复制运营交付包，独立进程可在不同域名启动，不能访问平台路由", {
  timeout: 15000,
}, async (t) => {
  const back = await backend(t);
  const listen = await port();
  const host = `ops.internal:${listen}`;
  const cwd = join(root, "standalone");
  cpSync(join(sites, "ops"), cwd, { recursive: true });
  const child = spawn(process.execPath, ["site.mjs", "ops"], {
    cwd,
    env: {
      ...env,
      LPMM_SITE_API: back.url,
      LPMM_SITE_ORIGIN: `https://${host}`,
      LPMM_SITE_PORT: String(listen),
    },
    stdio: ["ignore", "pipe", "inherit"],
  });
  t.onTestFinished(() => child.kill());
  const lines = createInterface({ input: child.stdout })[Symbol.asyncIterator]();
  assert.equal((await lines.next()).value, `ops https://${host}/app`);
  assert.match((await send(listen, host, "/app")).body, /交收复核/);
  assert.equal((await send(listen, host, "/v1/session")).status, 404);
  assert.equal((await send(listen, host, "/ops/v1/session")).status, 200);
  assert.equal(back.requests.length, 1);
  assert.equal(back.requests[0].headers.host, host);
  assert.equal(back.requests[0].headers["x-lpmm-client-ip"], "127.0.0.1");
});

test("仓库入口只启动指定站点，不依赖当前工作路径", async (t) => {
  const listen = await port();
  const host = `platform.localhost:${listen}`;
  const args = process.argv;
  try {
    for (const [key, value] of Object.entries({
      ...env,
      LPMM_SITE_PORT: String(listen),
      LPMM_SITE_LISTEN: "127.0.0.1",
      LPMM_SITE_API: "https://127.0.0.1:8080",
      LPMM_SITE_ORIGIN: `https://${host}`,
    }))
      vi.stubEnv(key, value);
    process.argv = [process.execPath, "site.mjs", "platform"];
    const { server } = await import("../scripts/site.mjs");
    t.onTestFinished(() => server.close());
    if (!server.listening) await once(server, "listening");
    assert.equal((await send(listen, host, "/app")).status, 200);
  } finally {
    process.argv = args;
    vi.unstubAllEnvs();
  }
});

for (const [app, feature] of [
  ["platform", "trading"],
  ["ops", "operations"],
  ["wallet", "wallet"],
]) {
  test(`仅用${app}及其依赖源码构建，缺少另一站源码时仍能独立产出`, () => {
    const cwd = join(root, "only-" + app);
    const units = [
      `apps/${app}`,
      "packages/session",
      "packages/ui",
      "packages/contracts",
      `packages/${feature}`,
    ];
    for (const name of [...units, "package.json", "vite.config.ts", "scripts"]) {
      cpSync(name, join(cwd, name), {
        recursive: true,
        verbatimSymlinks: true,
        filter: (path) => !path.endsWith("/dist"),
      });
    }
    symlinkSync(resolve("node_modules"), join(cwd, "node_modules"), "dir");
    execFileSync(process.execPath, ["scripts/build.mjs", app], { cwd, stdio: "pipe" });
    const summary = JSON.parse(readFileSync(join(cwd, `artifacts/build/${app}.json`), "utf8"));
    assert(summary.sources.every((path) => units.some((unit) => path.startsWith(unit + "/"))));
    const release = JSON.parse(readFileSync(join(cwd, `artifacts/sites/${app}/site.json`), "utf8"));
    assert.equal(release.entry, app);
    assert.equal(release.files["index.html"], summary.assets["index.html"].sha256);
  });
}

test("运行环境默认是测试环境，只有明确写明生产才改，写错即拒绝启动", async (t) => {
  const page = async (name, extra) => {
    const { listen, host } = await start(t, name, {
      LPMM_SITE_API: "https://127.0.0.1:1",
      ...extra,
    });
    const reply = await send(listen, host, "/app");
    assert.equal(reply.status, 200);
    assert.equal(Number(reply.headers["content-length"]), Buffer.byteLength(reply.body));
    return reply.body;
  };
  const built = readFileSync(join(sites, "wallet", "index.html"), "utf8");
  assert.match(built, /<meta name="lpmm-environment" content="sandbox" \/>/);
  assert.equal(await page("wallet", {}), built);
  assert.equal(await page("wallet", { LPMM_SITE_ENVIRONMENT: "sandbox" }), built);
  assert.equal(
    await page("wallet", { LPMM_SITE_ENVIRONMENT: "production" }),
    built.replace('content="sandbox"', 'content="production"'),
  );
  // The other sites have no such word to change.
  assert.doesNotMatch(
    await page("ops", { LPMM_SITE_ENVIRONMENT: "production" }),
    /lpmm-environment/,
  );
  for (const value of ["", "prod", "Production", "production ", "test"])
    assert.throws(
      () => configuration(["wallet"], { ...env, LPMM_SITE_ENVIRONMENT: value }),
      /运行环境只能是/,
      value,
    );
});

test("钱包入口没有或重复出现运行环境标记时拒绝启动", () => {
  const copy = mkdtempSync(join(root, "unmarked-"));
  cpSync(join(sites, "wallet"), join(copy, "wallet"), { recursive: true });
  const [path, manifest] = ["index.html", "site.json"].map((name) => join(copy, "wallet", name));
  const built = readFileSync(path, "utf8");
  const mark = 'name="lpmm-environment" content="sandbox"';
  for (const html of [built.replace(mark, ""), built.replace(mark, `${mark} ${mark}`)]) {
    writeFileSync(path, html);
    const site = JSON.parse(readFileSync(manifest, "utf8"));
    site.files["index.html"] = createHash("sha256").update(html).digest("hex");
    writeFileSync(manifest, JSON.stringify(site));
    assert.throws(() => launch(["wallet"], env, copy), /缺少运行环境标记/);
  }
});
