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

export function configuration(args, env) {
  const [app] = args;
  assert(args.length === 1 && (app === "platform" || app === "ops"), "需指定 platform 或 ops");
  const platform = app === "platform";
  const listen = env.LPMM_SITE_LISTEN ?? "127.0.0.1";
  const port = env.LPMM_SITE_PORT ?? (platform ? "5173" : "5174");
  assert(
    isIP(listen) && /^[1-9]\d{0,4}$/.test(port) && Number(port) <= 65535,
    "监听地址或端口无效",
  );
  const local = `https://${app}.localhost:${port}`;
  const site = endpoint(env.LPMM_SITE_ORIGIN ?? local);
  if (listen !== "127.0.0.1" || site.origin !== local) {
    assert(env.LPMM_SITE_API && env.LPMM_SITE_ORIGIN, "非默认站点必须显式配置站点和上游地址");
  }
  const api = endpoint(
    env.LPMM_SITE_API ?? (platform ? "https://127.0.0.1:8080" : "https://127.0.0.1:8081"),
  );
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
    site,
    api,
    tls,
    cert,
    key,
    prefix: platform ? "/v1/" : "/ops/v1/",
    limit: platform ? 65536 : 262144,
  };
}

function loadSite(root, app) {
  const { entry, files } = JSON.parse(readFileSync(join(root, "site.json"), "utf8"));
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
  return result;
}

function end(res, status) {
  res.writeHead(status);
  res.end();
}

const allowed = [
  "origin",
  "sec-fetch-site",
  "content-type",
  "content-length",
  "accept",
  "x-csrf-token",
  "x-account-id",
];
function upstream(config, req) {
  // Browser-supplied address headers never enter the allowlist.
  const headers = {
    host: config.site.host,
    "x-lpmm-client-ip": req.socket.remoteAddress,
    "x-lpmm-site-proxy": config.app,
  };
  for (const name of allowed) {
    if (req.headers[name] !== undefined) headers[name] = req.headers[name];
  }
  const cookie = `__Host-lpmm-${config.app}=`;
  const tokens = (req.headers.cookie ?? "").split(/;\s*/).filter((part) => part.startsWith(cookie));
  if (tokens.length) headers.cookie = tokens.join("; ");
  return new Promise((resolve, reject) => {
    // A failed POST may already have committed. Never replay or redirect it.
    const out = request(
      config.api,
      {
        ...config.tls,
        agent: false,
        method: req.method,
        path: req.url,
        headers,
        signal: AbortSignal.timeout(10000),
      },
      resolve,
    );
    out.on("error", reject);
    req.pipe(out);
  });
}

async function proxy(config, req, res) {
  const write = req.method === "POST";
  const h = req.headers;
  if (
    (!write && req.method !== "GET") ||
    !/^(?:[\w-]+\/)*[\w-]+(?:\?[^#]*)?$/.test(req.url.slice(config.prefix.length))
  )
    return end(res, 404);
  if (
    h["x-lpmm-site-proxy"] !== undefined ||
    (write && !h.origin) ||
    (h["sec-fetch-site"] !== undefined && h["sec-fetch-site"] !== "same-origin") ||
    allowed.some((key) => req.headersDistinct[key]?.length > 1)
  )
    return end(res, 403);
  if (h["transfer-encoding"] || Number(h["content-length"] ?? 0) > (write ? config.limit : 0))
    return end(res, 413);
  try {
    const response = await upstream(config, req);
    if (response.statusCode >= 300 && response.statusCode < 400) {
      response.destroy();
      return end(res, 502);
    }
    for (const key of ["content-type", "content-disposition", "x-request-id", "content-length"]) {
      const value = response.headers[key];
      if (value !== undefined) res.setHeader(key, value);
    }
    for (const value of response.headers["set-cookie"] ?? []) {
      if (value.startsWith(`__Host-lpmm-${config.app}=`)) res.appendHeader("set-cookie", value);
    }
    res.writeHead(response.statusCode);
    response.on("error", () => res.destroy());
    response.pipe(res);
  } catch {
    end(res, 502);
  }
}

export function launch(args, env, base) {
  const config = configuration(args, env);
  const files = loadSite(base ? join(base, config.app) : import.meta.dirname, config.app);
  const { key, cert, site } = config;
  const server = createServer(
    { key, cert, minVersion: "TLSv1.3", requestTimeout: 15000 },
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
