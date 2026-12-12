import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";

// Keep the complete set of versioned upstream diagnostics reviewable in the PR.
// A removed exception also requires review, never regenerate the fixture in CI.
const compiler = spawnSync("tsc", ["--project", "tsconfig.full.json", "--pretty", "false"], {
  encoding: "utf8",
});
if (compiler.error) throw compiler.error;
mkdirSync("artifacts", { recursive: true });
const report = compiler.stdout.replaceAll("\r\n", "\n");
writeFileSync("artifacts/tsc-full.txt", report + compiler.stderr);
assert.equal(compiler.stderr, "");
const approved = readFileSync("scripts/known-antd-diagnostics.txt", "utf8");
assert.equal(compiler.status, approved ? 1 : 0, report || "请重新评审第三方诊断清单");
assert.equal(report, approved, "全量类型诊断与已复核清单不一致，请检查 artifacts/tsc-full.txt");
console.log(
  "全量声明检查，已知第三方诊断 %d 条，无新增诊断",
  report.match(/error TS/g)?.length ?? 0,
);
