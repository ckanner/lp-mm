import assert from "node:assert/strict";
import { relative } from "node:path";

const metrics = ["statements", "branches", "functions", "lines"];
const names = (object) => Object.keys(object).sort();
const counts = () => ({ statements: 0, branches: 0, functions: 0, lines: 0 });

function verifySummary(summary, expected, key) {
  for (const metric of metrics) {
    const row = summary[metric];
    assert(
      row.total === expected[metric] && row.covered === row.total && row.skipped === 0,
      `${key} ${metric} 覆盖统计不一致`,
    );
  }
}

export function validate({ sources, tests }, results, raw, summary) {
  assert(
    results.success &&
      results.numPassedTests > 0 &&
      results.numTotalTests === results.numPassedTests,
    "不允许空测试、失败或跳过",
  );
  assert.deepEqual(
    results.testResults.map((test) => test.name).sort(),
    tests.toSorted(),
    "单测清单与执行记录不一致",
  );
  assert.deepEqual(names(raw), [...sources.keys()].sort(), "报告遗漏或多计生产源码");
  assert.deepEqual(names(summary), [...names(raw), "total"].sort(), "汇总与原始清单不一致");

  const packages = {};
  const files = {};
  const total = counts();
  for (const [file, unit] of sources) {
    const { path, s, f, b, statementMap, fnMap, branchMap } = raw[file];
    assert.equal(path, file);
    assert.deepEqual(names(s), names(statementMap), file);
    assert.deepEqual(names(f), names(fnMap), file);
    assert.deepEqual(names(b), names(branchMap), file);
    for (const [key, hits] of Object.entries(b)) {
      assert(
        Array.isArray(hits) && hits.length > 0 && hits.length === branchMap[key].locations.length,
        `分支映射不完整 ${file}`,
      );
    }
    const branches = Object.values(b).flat();
    const hits = [...Object.values(s), ...Object.values(f), ...branches];
    assert(
      Object.keys(s).length > 0 && hits.every((hit) => Number.isSafeInteger(hit) && hit > 0),
      `覆盖缺口或无可执行语句 ${file}`,
    );
    const executed = new Set(Object.values(statementMap).map((loc) => loc.start.line));
    const row = {
      statements: names(s).length,
      branches: branches.length,
      functions: names(f).length,
      lines: executed.size,
    };
    verifySummary(summary[file], row, file);
    files[relative(".", file)] = row;
    packages[unit] ??= counts();
    for (const metric of metrics) {
      packages[unit][metric] += row[metric];
      total[metric] += row[metric];
    }
  }
  verifySummary(summary.total, total, "整体");
  return { files, packages, total };
}
