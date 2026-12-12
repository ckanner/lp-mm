import assert from "node:assert/strict";
import test from "node:test";
import { allowedHost, settings } from "./loopback.mjs";
import { verifyProfile } from "./profile.mjs";

test("离线样例和正式入口双向隔离，正式包必须走会话", () => {
  const root = "apps/ops";
  const production = new Set([
    "apps/ops/src/live.tsx",
    "packages/session/src/AccessGate.tsx",
    "apps/ops/src/live/Desk.tsx",
  ]);
  const demo = new Set(["apps/ops/src/main.tsx", "apps/ops/src/OperationsSample.tsx"]);
  verifyProfile(production, root, false);
  verifyProfile(demo, root, true);
  for (const invalid of [
    new Set(),
    new Set(["apps/ops/src/live.tsx"]),
    new Set([...production, ...demo]),
  ]) {
    assert.throws(() => verifyProfile(invalid, root, false));
  }
  assert.throws(() => verifyProfile(new Set([...demo, "apps/ops/src/live/B.tsx"]), root, true));
  assert.throws(() =>
    verifyProfile(new Set([...demo, "packages/session/src/http.ts"]), root, true),
  );
});
test("联合调试只允许当前入口代理到独立的 HTTPS 回环地址", () => {
  const env = { LPMM_OPS_API: "https://127.0.0.1:9444", LPMM_PLATFORM_API: "https://[::1]:9443" };
  assert.deepEqual(settings("platform", env), {
    base: "/v1/",
    port: 5173,
    host: "platform.localhost:5173",
    target: env.LPMM_PLATFORM_API,
  });
  const ops = settings("ops", env);
  assert.equal(ops.base, "/ops/v1/");
  assert.equal(ops.target, env.LPMM_OPS_API);
  assert(allowedHost({ headers: { host: "ops.localhost:5174" } }, ops.host));
  assert(allowedHost({ headers: { ":authority": ops.host } }, ops.host));
  assert(allowedHost({ headers: { host: ops.host, ":authority": ops.host } }, ops.host));
  assert(!allowedHost({ headers: { host: ops.host, ":authority": "untrusted" } }, ops.host));
  assert(!allowedHost({ headers: { host: "untrusted", ":authority": ops.host } }, ops.host));
  assert(!allowedHost({ headers: {} }, ops.host));
  assert(!allowedHost({ headers: { host: "platform.localhost:5173" } }, ops.host));
  assert.throws(() => settings("admin", env));
  for (const target of [
    undefined,
    "http://127.0.0.1:9000",
    "https://127.0.0.1:5174",
    "https://localhost:9000",
    "https://127.0.0.1:443/a",
    "https://192.0.2.1:9444",
  ]) {
    assert.throws(() => settings("ops", { LPMM_OPS_API: target }));
  }
});
