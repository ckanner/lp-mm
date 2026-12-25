// No Vite or package imports. build.mjs ships this server with one verified site.
import assert from "node:assert/strict";
import { createHash, X509Certificate } from "node:crypto";
import { lstatSync, readFileSync } from "node:fs";
import { createServer, request } from "node:https";
import { isIP } from "node:net";
import { join } from "node:path";
import { checkServerIdentity } from "node:tls";

function endpoint(value) {
  const url = new URL(value);
  assert(
    url.protocol === "https:" && url.origin === value && url.port !== "0",
    "需规范 HTTPS 源地址，不含路径或凭证",
  );
  return url;
}

// A dual-stack socket writes an IPv4 peer as an IPv6 address.
function plainAddress(value) {
  return value.replace(/^::ffff:(?=\d+(?:\.\d+){3}$)/, "");
}

const sites = {
  platform: { port: "5173", api: "8080", prefix: "/v1/", limit: 65536 },
  ops: { port: "5174", api: "8081", prefix: "/ops/v1/", limit: 262144 },
  // No single limit: site.json carries the generated one of every route.
  wallet: { port: "5175", api: "8082", prefix: "/wallet/v1/" },
};

// Only this very word tells customers of the wallet that their real papers are
// welcome. A missing one keeps the warning, and a misspelt one is no answer.
const environments = ["sandbox", "production"];
const mark = (environment) => `name="lpmm-environment" content="${environment}"`;

export function configuration(args, env) {
  const [app] = args;
  assert(args.length === 1 && Object.hasOwn(sites, app), "需指定 platform、ops 或 wallet");
  const defaults = sites[app];
  const listen = env.LPMM_SITE_LISTEN ?? "127.0.0.1";
  const port = env.LPMM_SITE_PORT ?? defaults.port;
  // The load balancer in front of this site, by the address it connects from.
  const peer = env.LPMM_SITE_PROXY;
  assert(
    peer === undefined || (isIP(peer) && plainAddress(peer) === peer),
    "受信入口须为规范的单个 IP",
  );
  assert(
    isIP(listen) && /^[1-9]\d{0,4}$/.test(port) && Number(port) <= 65535,
    "监听地址或端口无效",
  );
  const environment = env.LPMM_SITE_ENVIRONMENT ?? "sandbox";
  assert(environments.includes(environment), "运行环境只能是 sandbox 或 production");
  const local = `https://${app}.localhost:${port}`;
  const site = endpoint(env.LPMM_SITE_ORIGIN ?? local);
  if (listen !== "127.0.0.1" || site.origin !== local) {
    assert(env.LPMM_SITE_API && env.LPMM_SITE_ORIGIN, "非默认站点必须显式配置站点和上游地址");
  }
  const api = endpoint(env.LPMM_SITE_API ?? `https://127.0.0.1:${defaults.api}`);
  assert(
    api.origin !== site.origin && api.origin !== `https://127.0.0.1:${port}`,
    "禁止转发回当前站点",
  );
  const remote = api.hostname.replace(/^\[|\]$/g, "");
  const tls = {
    ca: readFileSync(env.LPMM_SITE_CA),
    minVersion: "TLSv1.3",
    rejectUnauthorized: true,
    // Host is the validated public site, but the peer identity is the API.
    servername: isIP(remote) ? "" : remote,
    checkServerIdentity: (_, cert) => checkServerIdentity(remote, cert),
  };
  const cert = readFileSync(env.LPMM_SITE_CERT);
  const key = readFileSync(env.LPMM_SITE_KEY);
  const identity = new X509Certificate(cert);
  assert(identity.checkHost(site.hostname, { subject: "never" }), "站点与证书域名不符");
  assert(new X509Certificate(tls.ca).ca, "上游必须配置 CA 证书");
  return {
    app,
    listen,
    port: Number(port),
    peer,
    environment,
    site,
    api,
    tls,
    cert,
    key,
    prefix: defaults.prefix,
    limit: defaults.limit,
  };
}

function loadSite(root, app) {
  const { entry, files, limits } = JSON.parse(readFileSync(join(root, "site.json"), "utf8"));
  assert.equal(entry, app, "部署包与站点不符");
  assert(
    Object.hasOwn(files, "index.html") && lstatSync(join(root, "assets")).isDirectory(),
    "缺少站点入口或资源目录",
  );
  const result = new Map();
  for (const [name, digest] of Object.entries(files)) {
    const html = name === "index.html";
    assert(html || /^assets\/[\w-]+\.(?:css|js)$/.test(name), "站点资源名称错误");
    const path = join(root, name);
    assert(lstatSync(path).isFile(), "需普通文件");
    const data = readFileSync(path);
    assert.equal(createHash("sha256").update(data).digest("hex"), digest, "站点资源摘要不符");
    const type = html ? "text/html" : name.endsWith(".css") ? "text/css" : "text/javascript";
    result.set(html ? "/app" : "/" + name, { data, type });
  }
  return { files: result, routes: entry === "wallet" ? routesOf(limits) : undefined };
}

// The page is built once, with the warning. The digest was checked before this.
function markSite(files, environment) {
  const page = files.get("/app");
  const [before, after, ...more] = page.data.toString().split(mark("sandbox"));
  assert(after !== undefined && !more.length, "钱包入口缺少运行环境标记");
  files.set("/app", { ...page, data: Buffer.from(before + mark(environment) + after) });
}

// Only the routes of the shared contract exist here, each with its own limit.
function routesOf(limits) {
  const rows = Object.entries(limits ?? {});
  assert(rows.length > 0, "缺少钱包路由上限");
  return rows.map(([key, limit]) => {
    assert(
      /^(?:GET|POST|PUT|DELETE) \/wallet\/v1(?:\/:?[\w-]+)+$/.test(key) &&
        Number.isSafeInteger(limit) &&
        limit > 0,
      "钱包路由上限无效",
    );
    const [method, path] = key.split(" ");
    return { method, limit, path: new RegExp(`^${path.replace(/:\w+/g, "[\\w-]+")}$`) };
  });
}

// Only attachments are this large. The API refuses a stranger on the headers, but
// until then nobody has signed in, and the memory of the deployment is measured
// with a few of them at a time. One source leaves room for the others.
const attachment = 1 << 20;
const slots = 4;
const share = 2;

// One address, or the network of an IPv6 customer, who owns 2^64 of them.
export function sourceOf(client) {
  if (isIP(client) !== 6) return client;
  // One spelling only, with a single gap at most.
  const { hostname } = new URL(`http://[${client.split("%")[0]}]`);
  const [before, after] = `${hostname.slice(1, -1)}::`
    .split("::")
    .map((part) => part.split(":").filter(Boolean));
  const gap = Array(8 - before.length - after.length).fill("0");
  return [...before, ...gap, ...after].slice(0, 4).join(":");
}

function hold(config, client) {
  const source = sourceOf(client);
  const mine = config.uploads.get(source) ?? 0;
  const all = [...config.uploads.values()].reduce((sum, n) => sum + n, 0);
  if (all >= slots || mine >= share) return undefined;
  config.uploads.set(source, mine + 1);
  return () => {
    const left = config.uploads.get(source) - 1;
    if (left) config.uploads.set(source, left);
    else config.uploads.delete(source);
  };
}

// The largest body the site forwards for this request, or undefined for 404.
function limitOf(config, req) {
  const { method, url } = req;
  if (!/^(?:[\w-]+\/)*[\w-]+(?:\?[^#]*)?$/.test(url.slice(config.prefix.length))) return undefined;
  if (!config.routes) return { GET: 0, POST: config.limit }[method];
  const path = url.split("?")[0];
  const route = config.routes.find((row) => row.method === method && row.path.test(path));
  return route && (method === "GET" ? 0 : route.limit);
}

function end(res, status) {
  res.writeHead(status);
  res.end();
}

// The address of the customer. Without a configured entrance it is the peer of
// this connection, and a header is never read. Behind one, only that peer may
// speak, and it names exactly one address. undefined refuses the request.
function clientOf(config, req) {
  const peer = plainAddress(req.socket.remoteAddress);
  if (config.peer === undefined) return peer;
  const named = req.headersDistinct["x-lpmm-client-ip"] ?? [];
  if (peer !== config.peer || named.length !== 1 || !isIP(named[0])) return undefined;
  return plainAddress(named[0]);
}

// The wallet also knows a browser by a cookie of its own.
function own(config, cookie) {
  const [name] = cookie.split("=", 1);
  return (
    name === `__Host-lpmm-${config.app}` ||
    (config.app === "wallet" && name === "__Host-lpmm-wallet-device")
  );
}

// An answer has to be complete in this time. Only a page of a document may take
// longer on its way, once it has been drawn. The largest one needs 52 seconds at a
// million bits a second.
const picture = "/ops/v1/wallet/attachment-views";
const download = 60000;

const allowed = [
  "origin",
  "sec-fetch-site",
  "content-type",
  "content-length",
  "accept",
  "x-csrf-token",
  "x-account-id",
];
function upstream(config, req, release, client) {
  // Browser-supplied address headers never enter the allowlist.
  const headers = {
    host: config.site.host,
    "x-lpmm-client-ip": client,
    "x-lpmm-site-proxy": config.app,
  };
  for (const name of allowed) {
    if (req.headers[name] !== undefined) headers[name] = req.headers[name];
  }
  const tokens = (req.headers.cookie ?? "").split(/;\s*/).filter((part) => own(config, part));
  if (tokens.length) headers.cookie = tokens.join("; ");
  const late = new AbortController();
  let limit;
  const within = (ms) => {
    const own = AbortSignal.timeout(ms);
    limit = own;
    own.addEventListener("abort", () => limit === own && late.abort(own.reason));
  };
  // The API ends an attachment by itself two seconds earlier.
  within(release ? 30000 : 10000);
  return new Promise((resolve, reject) => {
    // A failed write may already have committed. Never replay or redirect it.
    const out = request(
      config.api,
      {
        ...config.tls,
        agent: false,
        method: req.method,
        path: req.url,
        headers,
        signal: late.signal,
      },
      (response) => {
        if (req.url === picture && response.statusCode === 200) within(download);
        resolve(response);
      },
    );
    out.on("error", reject);
    if (release) {
      // The API judges a stranger by the headers, so they do not wait for the body.
      out.flushHeaders();
      // The slot belongs to the upstream request, which closes exactly once: with
      // its reply, an error, the deadline or the loss of the browser.
      const lost = () => out.destroy(new Error("browser disconnected"));
      req.socket.once("close", lost);
      out.once("close", () => {
        release();
        req.socket.off("close", lost);
      });
    }
    req.pipe(out);
  });
}

async function proxy(config, req, res) {
  const limit = limitOf(config, req);
  if (limit === undefined) return end(res, 404);
  const write = req.method !== "GET";
  const h = req.headers;
  const client = clientOf(config, req);
  if (
    client === undefined ||
    h["x-lpmm-site-proxy"] !== undefined ||
    (write && !h.origin) ||
    (h["sec-fetch-site"] !== undefined && h["sec-fetch-site"] !== "same-origin") ||
    allowed.some((key) => req.headersDistinct[key]?.length > 1)
  )
    return end(res, 403);
  if (h["transfer-encoding"] || Number(h["content-length"] ?? 0) > limit) return end(res, 413);
  const large = limit > attachment;
  const release = large ? hold(config, client) : undefined;
  if (large && !release) {
    // Refused unread, so the connection cannot serve another request.
    res.setHeader("retry-after", "10");
    res.setHeader("connection", "close");
    return end(res, 503);
  }
  // The rest of an attachment that already has its answer is not worth receiving.
  const settle = () => {
    if (large && !req.complete) res.setHeader("connection", "close");
  };
  try {
    const response = await upstream(config, req, release, client);
    settle();
    if (response.statusCode >= 300 && response.statusCode < 400) {
      response.destroy();
      return end(res, 502);
    }
    for (const key of [
      "content-type",
      "content-disposition",
      "content-digest",
      "x-request-id",
      "content-length",
      "retry-after",
      // What belongs to the picture of a page of a document.
      "x-page-count",
      "x-page-plain",
      "x-page-expires",
    ]) {
      const value = response.headers[key];
      if (value !== undefined) res.setHeader(key, value);
    }
    for (const value of response.headers["set-cookie"] ?? []) {
      if (own(config, value)) res.appendHeader("set-cookie", value);
    }
    res.writeHead(response.statusCode);
    response.on("error", () => res.destroy());
    response.pipe(res);
  } catch {
    settle();
    end(res, 502);
  }
}

export function launch(args, env, base) {
  const settings = configuration(args, env);
  const { files, routes } = loadSite(
    base ? join(base, settings.app) : import.meta.dirname,
    settings.app,
  );
  if (settings.app === "wallet") markSite(files, settings.environment);
  const config = { ...settings, routes, uploads: new Map() };
  const { key, cert, site } = config;
  // An attachment may take as long as its deadline. The headers never do.
  const requestTimeout = routes ? 35000 : 15000;
  const server = createServer(
    { key, cert, minVersion: "TLSv1.3", headersTimeout: 15000, requestTimeout },
    (req, res) => {
      res.setHeader("cache-control", "no-store");
      res.setHeader("x-content-type-options", "nosniff");
      res.setHeader("referrer-policy", "no-referrer");
      res.setHeader("cross-origin-resource-policy", "same-origin");
      res.setHeader(
        "content-security-policy",
        "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'",
      );
      if (
        req.headers.host !== site.host ||
        req.headersDistinct.host.length !== 1 ||
        (req.headers.origin !== undefined && req.headers.origin !== site.origin)
      )
        return end(res, 403);
      if (req.url.startsWith(config.prefix)) return proxy(config, req, res);
      const file = files.get(req.url === "/" ? "/app" : req.url);
      if (!file || (req.method !== "GET" && req.method !== "HEAD")) return end(res, 404);
      res.writeHead(200, { "content-type": file.type, "content-length": file.data.length });
      res.end(file.data);
    },
  );
  return server.listen(config.port, config.listen, () =>
    console.log(`${config.app} ${site.origin}/app`),
  );
}
