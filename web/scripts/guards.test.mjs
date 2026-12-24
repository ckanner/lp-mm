import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
  copyFileSync,
  cpSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { dirname, join, resolve } from "node:path";
import { test } from "node:test";
import { checkBundledModule } from "./boundaries.mjs";
import { validate } from "./coverage.mjs";

test("HTML 直接加载的测试代码不得进入构建", () => {
  const plan = {
    sources: new Map([[resolve("apps/platform/src/main.tsx"), "platform"]]),
    generated: new Set(),
  };
  const check = (source) => checkBundledModule(plan, "apps/platform", source);
  check("apps/platform/src/main.tsx");
  assert.throws(() => check("apps/platform/test/fixture.ts"), /未经清点/);
});

function workspace(t) {
  mkdirSync("artifacts", { recursive: true });
  const root = mkdtempSync("artifacts/probe-");
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const put = (path, content) => {
    const file = join(root, path);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, content);
  };
  put("package.json", '{"type":"module"}');
  put("test/setup.ts", "");
  copyFileSync("vitest.unit.config.ts", join(root, "vitest.unit.config.ts"));
  for (const unit of ["apps/platform", "apps/ops", "apps/wallet", "packages/ui"]) {
    put(`${unit}/package.json`, '{"dependencies":{"@lpmm/operations":"workspace:*"}}');
    put(`${unit}/src/index.ts`, "export const allow = (active: boolean) => active;");
    put(
      `${unit}/test/unit/sample.test.ts`,
      'import {test,expect} from "vitest";import {allow} from "../../src/index";test("allowed",()=>expect(allow(true)).toBe(true));',
    );
  }
  function run(script, status) {
    const result = spawnSync(process.execPath, [resolve("scripts", script)], {
      cwd: root,
      encoding: "utf8",
    });
    const output = result.stdout + result.stderr;
    assert.equal(result.status, status, output);
    return output;
  }
  const blocked = (script, match) => assert.match(run(script, 1), match);
  const accepted = (script) => run(script, 0);
  return { root, put, blocked, accepted };
}

test("未被导入的手写文件仍进入 Vitest 分母", (t) => {
  const probe = workspace(t);
  probe.put("apps/ops/src/unseen.ts", "export const hidden = true;");
  probe.blocked("unit.mjs", /unseen\.ts/);
});

test("测试全部通过仍然拒绝漏测分支", (t) => {
  const probe = workspace(t);
  probe.put(
    "apps/platform/src/index.ts",
    "export const allow = (active: boolean) => active ? true : false;",
  );
  probe.blocked("unit.mjs", /branches.*50%|Branches\s+:\s+50%/);
});

test("禁止反向导入、循环、绕过生成目录和测试覆盖豁免", (t) => {
  const probe = workspace(t);
  const entry = "packages/ui/src/index.ts";
  for (const [source, expected] of [
    ['export { grant } from "@lpmm/operations";', /禁止依赖/],
    ['import("@lpmm/operations");', /禁止依赖/],
    ["import(name);", /字面量/],
    ['import "../../../apps/ops/src/index";', /禁止依赖/],
    ['import "./other";', /循环引用/],
    ["/* v8 ignore next */ export const x = 1;", /不得豁免覆盖率/],
  ]) {
    probe.put(entry, source);
    probe.put("packages/ui/src/other.ts", 'import "./index";');
    probe.blocked("boundaries.mjs", expected);
  }
  probe.put(entry, "export const value=1;");
  probe.put("packages/ui/gen/extra.ts", "export const handwritten=true;");
  probe.blocked("boundaries.mjs", /生成物须独立校验/);
});

test("钱包不得依赖交易与运营，机构站点不得依赖钱包", (t) => {
  const probe = workspace(t);
  probe.put("packages/wallet/package.json", '{"dependencies":{"@lpmm/trading":"workspace:*"}}');
  probe.put("packages/wallet/test/unit/sample.test.ts", "");
  const source = "export const value = 1;";
  probe.put("packages/wallet/src/index.ts", source);
  for (const [unit, name] of [
    ["apps/wallet", "trading"],
    ["apps/wallet", "operations"],
    ["packages/wallet", "trading"],
    ["packages/wallet", "operations"],
    ["apps/platform", "wallet"],
    ["apps/ops", "wallet"],
  ]) {
    const file = `${unit}/src/index.ts`;
    probe.put(file, `export { grant } from "@lpmm/${name}/any";`);
    probe.blocked("boundaries.mjs", new RegExp(`${unit}.*禁止依赖 @lpmm/${name}`));
    probe.put(file, source);
  }
});

test("钱包源码不得写死文案", (t) => {
  const probe = workspace(t);
  probe.put("packages/wallet/package.json", '{"dependencies":{"react":"19.3.1"}}');
  probe.put("packages/wallet/test/unit/sample.test.ts", "");
  for (const source of [
    'export const label = "登录";',
    "export const label = `登录`;",
    "export const Label = () => <p>Sign in</p>;",
    'export const Label = () => <button aria-label="Close" />;',
    // The same text inside braces, as a string, a template or a branch.
    'export const Label = () => <p>{"Sign in"}</p>;',
    "export const Label = () => <p>{`Sign in`}</p>;",
    'export const Label = () => <button aria-label={"Close"} />;',
    "export const Label = () => <img alt={`Chart`} />;",
    'export const Label = () => <input placeholder={"Email"} />;',
    'export const Label = (p) => <p title={p.open ? "Open" : p.name}>{p.name}</p>;',
    'export const Label = (p) => <>{p.open && "Open"}</>;',
    `export const Label = (p) => <p>{\`\${p.count} left\`}</p>;`,
    'export const Label = (p) => <p>{"Hello " + p.name}</p>;',
    'export const Label = (p) => <p>{p.names.map((n) => [n, "ready"].join(" "))}</p>;',
    'export const Label = (p) => <p>{t("greeting", { name: "Guest" })}</p>;',
  ]) {
    probe.put("packages/wallet/src/index.tsx", source);
    probe.blocked("boundaries.mjs", /钱包文案须取自共享源/);
  }
  // Keys, comparisons, class names and punctuation are not copy.
  probe.put(
    "packages/wallet/src/index.tsx",
    `export const Label = (p) => (
      <p className={"facts"} title={t("page.assets")} data-state={p.state === "open" ? "on" : "off"}>
        {t(p.state === "open" ? "shell.open" : \`shell.\${p.state}\`)}
        {p.state === "open" && <b lang={"en"}>{p["name"]}</b>}
        {" · "}
        {p.left + "/" + p.right}
      </p>
    );`,
  );
  probe.accepted("boundaries.mjs");
});

test("带生成文件头的手改逻辑仍须核对协议摘要", (t) => {
  const probe = workspace(t);
  probe.put(
    "packages/contracts/gen/probe_pb.ts",
    "// @generated by protoc-gen-es v2.17.0\nexport const local=true;",
  );
  probe.put(
    "packages/contracts/generation.json",
    JSON.stringify({ "gen/probe_pb.ts": "0".repeat(64) }),
  );
  probe.blocked("boundaries.mjs", /协议生成物与核验清单不一致/);
});

test("只有共享钱包 JSON 可以用仓库生成器的文件头", (t) => {
  const probe = workspace(t);
  const source =
    "// Code generated by scripts/contracts.py. DO NOT EDIT.\nexport const local=true;";
  probe.put("packages/contracts/gen/other_spec.ts", source);
  probe.blocked("boundaries.mjs", /非核准的协议生成物/);
  rmSync(join(probe.root, "packages/contracts/gen/other_spec.ts"));
  probe.put("packages/contracts/gen/wallet_spec.ts", source);
  probe.put("packages/contracts/generation.json", '{"gen/wallet_spec.ts":"0"}');
  probe.blocked("boundaries.mjs", /协议生成物与核验清单不一致/);
});

test("缺失测试、源文件或原始分支命中不能被 100% 的汇总掩盖", () => {
  const source = resolve("probe.ts");
  const plan = { sources: new Map([[source, "apps/platform"]]), tests: ["test.ts"] };
  const results = {
    success: true,
    numPassedTests: 1,
    numTotalTests: 1,
    testResults: [{ name: "test.ts" }],
  };
  const file = {
    path: source,
    s: { 0: 3 },
    b: { 0: [1, 2] },
    f: { 0: 3 },
    statementMap: { 0: { start: { line: 1 } } },
    branchMap: { 0: { locations: [{}, {}] } },
    fnMap: { 0: {} },
  };
  const hit = { total: 1, covered: 1, skipped: 0 };
  const counts = {
    statements: hit,
    functions: hit,
    branches: { ...hit, total: 2, covered: 2 },
    lines: hit,
  };
  const report = { total: counts, [source]: counts };
  const check = () => validate(plan, results, { [source]: file }, report);
  assert.equal(check().total.branches, 2);
  results.numTotalTests = 2;
  assert.throws(check, /跳过/);
  results.numTotalTests = 1;
  assert.throws(() => validate(plan, results, {}, report), /遗漏/);
  file.b[0][1] = 0;
  assert.throws(check, /覆盖缺口/);
  file.b[0] = [1];
  assert.throws(check, /分支映射/);
});

test("开户字段矩阵有页面不认识的规则时不能编译", (t) => {
  const probe = workspace(t);
  const contracts = join(probe.root, "packages/contracts");
  for (const part of ["src", "gen"])
    cpSync(join("packages/contracts", part), join(contracts, part), { recursive: true });
  const spec = readFileSync("packages/contracts/gen/wallet_spec.ts", "utf8");
  const start = spec.indexOf("export const kycFields");
  const compile = (text) => {
    probe.put("packages/contracts/gen/wallet_spec.ts", text);
    const flags = ["--noEmit", "--strict", "--exactOptionalPropertyTypes", "--ignoreConfig"];
    const target = ["--target", "ES2023", "--module", "ESNext", "--moduleResolution", "Bundler"];
    const entry = join(contracts, "src/kyc.ts");
    const result = spawnSync("tsc", [...flags, ...target, "--types", "", entry], {
      encoding: "utf8",
    });
    return result.stdout + result.stderr;
  };
  assert.equal(compile(spec), "");
  for (const [name, old, next] of [
    ["不认识的条件", '"in": [', '"notIn": ['],
    ["多出来的条件", '"in": [', '"notIn": [], "in": ['],
    ["不认识的上限", '"max": 200', '"maximum": 200'],
    ["不认识的阈值", '"atLeast": "ownershipThreshold"', '"atLeast": "usStates"'],
    ["条件引用不存在的字段", '"field": "residenceCountry"', '"field": "ghost"'],
    ["名单规则引用企业字段", '"field": "principal"', '"field": "companyName"'],
    ["名单前提引用受益人字段", '"field": "ownersAboveThreshold"', '"field": "principal"'],
    ["不认识的名单规则", '"atLeastOne": {', '"exactlyOne": {'],
    ["不认识的类型", '"type": "gender"', '"type": "sex"'],
    ["不认识的顶层规则", '"recovery": {', '"sanctions": {}, "recovery": {'],
  ]) {
    const matrix = spec.slice(start);
    assert.ok(matrix.includes(old), name);
    const text = spec.slice(0, start) + matrix.replace(old, next);
    assert.match(compile(text), /src\/kyc\.ts.*error TS2322/, name);
  }
});
