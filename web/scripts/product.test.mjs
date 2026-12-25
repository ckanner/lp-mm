import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";
import { foreign, marks, verifyProduct } from "./product.mjs";

test("打包模块按站点归属判断，共享包里的机构会话也不得进入钱包", () => {
  for (const [entry, own, others] of [
    [
      "wallet",
      [
        "apps/wallet/src/live.tsx",
        "packages/wallet/src/route.ts",
        "packages/ui/src/mount.tsx",
        "packages/session/src/reply.ts",
        "packages/contracts/src/wallet.ts",
        "packages/contracts/src/kyc.ts",
        "packages/contracts/src/checksum.ts",
        "packages/contracts/gen/wallet_spec.ts",
      ],
      [
        "apps/platform/src/venue.ts",
        "apps/ops/src/live.tsx",
        "packages/trading/src/trade.ts",
        "packages/operations/src/policy.ts",
        "packages/session/src/AccessGate.tsx",
        "packages/session/src/http.ts",
        "packages/contracts/src/trading.ts",
        "packages/contracts/gen/trading_pb.ts",
      ],
    ],
    [
      "platform",
      ["packages/trading/src/trade.ts", "packages/session/src/http.ts"],
      ["packages/operations/src/policy.ts", "packages/wallet/src/route.ts"],
    ],
    [
      "ops",
      ["packages/operations/src/policy.ts", "packages/contracts/src/trading.ts"],
      [
        "apps/wallet/src/live.tsx",
        "packages/contracts/src/wallet.ts",
        "packages/contracts/src/kyc.ts",
        "packages/contracts/src/checksum.ts",
      ],
    ],
  ]) {
    for (const source of own) assert.equal(foreign(entry, source), false, source);
    for (const source of others) assert.equal(foreign(entry, source), true, source);
  }
});

function workspace(t) {
  const root = mkdtempSync(join(tmpdir(), "lpmm-product-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const put = (path, content) => {
    const file = join(root, path);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, content);
  };
  for (const unit of ["session", "ui", "contracts", "wallet"])
    put(`packages/${unit}/src/index.ts`, 'export const shared = "双方共用的文字";');
  put("packages/contracts/gen/spec.ts", 'export const copy = "共享文案里的说法";');
  put("apps/wallet/src/live.tsx", "export const entry = 1;");
  put("apps/platform/src/live.tsx", 'export const name = "交易平台入口";');
  put("apps/ops/src/live.tsx", "export const Name = () => <p>内网运营入口</p>;");
  put(
    "packages/trading/src/index.ts",
    'export const all = ["双方共用的文字", "共享文案里的说法", "按此价格成交", "短语"];',
  );
  put("packages/operations/src/index.ts", "export const text = (n) => `复核收付凭证`;");
  return { root, put };
}

test("钱包产物混入交易或运营的文字、接口即失败，缺产物也失败", (t) => {
  const { root, put } = workspace(t);
  const found = marks(root, "wallet");
  assert.deepEqual(
    [...found].map(([unit, unique]) => [unit, [...unique]]),
    [
      ["apps/platform", ["交易平台入口"]],
      ["packages/trading", ["按此价格成交"]],
      ["apps/ops", ["内网运营入口"]],
      ["packages/operations", ["复核收付凭证"]],
    ],
  );
  const dist = join(root, "dist");
  const check = () => verifyProduct(dist, "wallet", found);
  assert.throws(check, /ENOENT/);
  put("dist/index.html", "");
  assert.throws(check, /缺少构建产物/);
  put("dist/index.html", '<script type="module" src="/assets/app.js"></script>');
  put("dist/assets/app.js", 'fetch("/wallet/v1/session");t("双方共用的文字")');
  check();
  for (const [code, match] of [
    ['x="按此价格成交"', /packages\/trading/],
    ["x=`复核收付凭证`", /packages\/operations/],
    ['x="交易平台入口"', /apps\/platform/],
    ['x="内网运营入口"', /apps\/ops/],
    ['fetch("/v1/orders")', /其他站点的接口/],
    [["fetch(`/ops/v1$", "{path}`)"].join(""), /其他站点的接口/],
    ['p="/ops/v1"', /其他站点的接口/],
    ['fetch("https://platform.example.test/v1/orders")', /其他站点的接口/],
    ['x="//ops.example.test/ops/v1?a=1"', /其他站点的接口/],
    ['x="/webhooks/v1/kyc"', /其他站点的接口/],
  ]) {
    put("dist/assets/extra.js", code);
    assert.throws(check, match, code);
  }
  put("dist/assets/extra.js", "");
  check();
});

test("机构产物不得含钱包接口", (t) => {
  const { root, put } = workspace(t);
  const dist = join(root, "dist");
  put("dist/index.html", '<script type="module" src="/assets/app.js"></script>');
  put("dist/assets/app.js", 'a="/v1",b="/ops/v1"');
  for (const entry of ["platform", "ops"]) verifyProduct(dist, entry, marks(root, entry));
  for (const code of [
    'a="GET /wallet/v1/session"',
    'a="/wallet/v1"',
    'a="https://wallet.example.test/wallet/v1/session"',
  ]) {
    put("dist/assets/app.js", code);
    for (const entry of ["platform", "ops"])
      assert.throws(() => verifyProduct(dist, entry, marks(root, entry)), /其他站点的接口/, code);
  }
});

test("机构两站只共用不带路径的接口前缀，出现对方的具体接口即失败", (t) => {
  const { root, put } = workspace(t);
  const dist = join(root, "dist");
  put("dist/index.html", '<script type="module" src="/assets/app.js"></script>');
  const own = { platform: "/v1", ops: "/ops/v1" };
  const check = (entry, code) => {
    put("dist/assets/app.js", code);
    verifyProduct(dist, entry, marks(root, entry));
  };
  for (const [entry, other] of [
    ["platform", own.ops],
    ["ops", own.platform],
  ]) {
    // Its own calls in every form, the shared prefix, and names of messages.
    check(
      entry,
      `a="${own[entry]}/orders";b="https://site.example.test${own[entry]}";c='${other}';d=\`${other}\`;e="octoport.v1.Order";f="${other}beta"`,
    );
    for (const code of [
      `fetch("${other}/orders")`,
      ["fetch(`", other, "$", "{path}`)"].join(""),
      `x="GET ${other}/session"`,
      `x="${other}?a=1"`,
      `x="https://other.example.test${other}"`,
      `x="https://other.example.test${other}/orders"`,
      // Mismatched quotes are the edge of two literals, not one of them.
      `x="${other}'"`,
    ])
      assert.throws(() => check(entry, code), /其他站点的接口/, `${entry} ${code}`);
  }
});

// The text cannot show what only exists at run time. The list of bundled
// modules refuses the packages such code would come from.
test("拼接和转义写成的接口查不出，由模块来源兜底", (t) => {
  const { root, put } = workspace(t);
  const dist = join(root, "dist");
  put("dist/index.html", '<script type="module" src="/assets/app.js"></script>');
  const found = marks(root, "platform");
  for (const code of [
    'p="/ops/v1";fetch(p+"/orders")',
    'fetch("/ops/"+"v1/orders")',
    'fetch("/wallet"+"/v1/session")',
    'fetch("/wallet/%761/session")',
  ]) {
    put("dist/assets/app.js", code);
    verifyProduct(dist, "platform", found);
  }
  for (const source of ["packages/operations/src/policy.ts", "packages/wallet/src/gateway.ts"])
    assert.equal(foreign("platform", source), true);
});

test("源码里没有可识别文字时拒绝给出空比对", (t) => {
  const { root, put } = workspace(t);
  put("packages/trading/src/index.ts", "export const all = 1;");
  assert.throws(() => marks(root, "wallet"), /缺少可识别的源码文字 packages\/trading/);
});
