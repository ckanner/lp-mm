import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { Agent } from "node:https";
import { preview } from "vite";

// This server only previews already built production bundles. It cannot
// expose the Vite source tree, target non-loopback APIs or skip TLS checks.
const sites = {
  platform: { base: "/v1/", port: 5173 },
  ops: { base: "/ops/v1/", port: 5174 },
  wallet: { base: "/wallet/v1/", port: 5175 },
};
export function settings(app, env) {
  assert(Object.hasOwn(sites, app), "需要明确指定 platform、ops 或 wallet");
  const { base, port } = sites[app];
  const target = env[`LPMM_${app.toUpperCase()}_API`];
  assert(
    /^https:\/\/(?:127\.0\.0\.1|\[::1\]):[1-9]\d{0,4}$/.test(target),
    "上游必须为 HTTPS 回环地址及端口",
  );
  const endpoint = new URL(target);
  assert(endpoint.port !== String(port), "禁止代理回当前服务");
  const host = `${app}.localhost:${port}`;
  return { base, port, host, target: endpoint.origin };
}
export function allowedHost(req, expected) {
  const host = req.headers.host;
  const authority = req.headers[":authority"];
  return (host ?? authority) === expected && (authority === undefined || authority === expected);
}
export async function serve(app, env) {
  const { base, host, port, target } = settings(app, env);
  const cert = readFileSync(env.LPMM_LOCAL_CERT);
  const key = readFileSync(env.LPMM_LOCAL_KEY);
  const ca = readFileSync(env.LPMM_LOCAL_CA);
  const server = await preview({
    root: `apps/${app}`,
    configFile: "vite.config.ts",
    mode: "production",
    plugins: [
      {
        name: "loopback-host",
        configurePreviewServer(instance) {
          instance.middlewares.use((req, res, next) => {
            if (!allowedHost(req, host)) {
              res.writeHead(403);
              res.end();
              return;
            }
            // Browser HTTP/2 has :authority. Forward the verified authority
            // as Host to the HTTP/1.1 upstream, never a client-selected host.
            req.headers.host = host;
            next();
          });
        },
      },
    ],
    preview: {
      host: "127.0.0.1",
      port,
      strictPort: true,
      cors: false,
      https: { cert, key },
      proxy: { [base]: { target, changeOrigin: false, secure: true, agent: new Agent({ ca }) } },
    },
  });
  console.log(`本地联调 https://${host}/app`);
  return server;
}
// Playwright's webServer gives each detached process its own stdin pipe.
// EOF survives a hard runner exit, even when its shell is reparented.
export function watchPlaywright() {
  const stop = () => process.exit(1);
  process.stdin.once("end", stop).once("close", stop).once("error", stop).resume();
}

if (import.meta.main) {
  if (process.argv[3] === "--playwright") watchPlaywright();
  await serve(process.argv[2], process.env);
}
