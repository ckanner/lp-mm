import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import ConnectedReporter from "../test/connected/reporter.ts";

const spec = readFileSync(new URL("../test/connected/materials.spec.ts", import.meta.url), "utf8");
const labels = Array.from(spec.matchAll(/await checkpoint\(\s*"([^"]+)"/g), (match) => match[1]);
const login = "双因子登录与入口隔离";
const logout = "注销、清理与跨站检查";
function labelsFor(phase) {
  const suite = readFileSync(
    new URL(`../test/connected/${phase}.spec.ts`, import.meta.url),
    "utf8",
  );
  return [
    login,
    ...Array.from(suite.matchAll(/await checkpoint\(\s*"([^"]+)"/g), (match) => match[1]),
    logout,
  ];
}
const extra = {
  fxBoard: "外汇对账",
  reversal: "未核销收款与独立冲正",
  recon: "固定批次对账差异与独立更正",
  policy: "审批同名替换与模板生效",
  venue: "原号外单查证与部分成交",
};
// financeReview is declared before the dealer and reader checkpoints.
const venue = labelsFor("venue");
const [dealerBefore, dealerAfter, reader] = venue.slice(-4);
const steps = {
  fxBoard: [
    login,
    ...Array.from(
      readFileSync(new URL("../test/connected/fxBoard.spec.ts", import.meta.url), "utf8").matchAll(
        /await test\.step\(\s*"([^"]+)"/g,
      ),
      (match) => match[1],
    ),
    logout,
  ],
  reversal: labelsFor("reversal"),
  recon: labelsFor("recon"),
  venue: [
    login,
    dealerBefore,
    ...venue.slice(0, -4),
    logout,
    dealerAfter,
    logout,
    login,
    reader,
    logout,
  ],
  policy: labelsFor("policy"),
  before: [login, ...labels.slice(0, 3), labels[7], logout],
  after: [
    login,
    ...labels.slice(0, 2),
    ...labels.slice(3, 12),
    logout,
    login,
    ...labels.slice(12),
    logout,
  ],
};

function report(
  phase,
  names,
  {
    bad,
    skip,
    child,
    skipped,
    repeat,
    retry = 0,
    finish = "passed",
    file = Object.hasOwn(extra, phase) ? `${phase}.spec.ts` : "materials.spec.ts",
  } = {},
) {
  const previous = process.env.LPMM_MATERIALS_PHASE;
  const original = process.stdout.write;
  let output = "";
  try {
    if (phase === "fxBoard") delete process.env.LPMM_MATERIALS_PHASE;
    else process.env.LPMM_MATERIALS_PHASE = phase;
    process.stdout.write = (chunk) => {
      output += chunk;
      return true;
    };
    const reporter = new ConnectedReporter();
    const task = {
      title: extra[phase] ?? "独立原件与同笔客户成交",
      location: { file },
      expectedStatus: "passed",
    };
    const result = {
      steps: names.map((title, index) => ({
        title,
        category: "test.step",
        annotations: index === skip ? [{ type: "skip" }] : [],
        steps: index === child ? [{ annotations: [{ type: "skip" }], steps: [] }] : [],
        error: index === bad ? {} : undefined,
      })),
      status: "passed",
      duration: 17,
      retry,
      annotations: skipped ? [{ type: "skip" }] : [],
      errors: [],
    };
    reporter.onTestEnd(task, result);
    if (repeat) reporter.onTestEnd(task, result);
    const end = reporter.onEnd({ status: finish });
    return { output, end };
  } finally {
    process.stdout.write = original;
    if (previous === undefined) delete process.env.LPMM_MATERIALS_PHASE;
    else process.env.LPMM_MATERIALS_PHASE = previous;
  }
}

test("收付、规则审批及外单须完成各自全部步骤，缺步、出错、错序或重跑均拒绝", async () => {
  assert.equal(labels.length, 15);
  assert.equal(steps.fxBoard.length, 6);
  assert.equal(steps.recon.length, 8);
  assert.equal(steps.reversal.length, 9);
  assert.equal(steps.policy.length, 8);
  assert.equal(steps.venue.length, 15);
  assert.equal(steps.before.length, 6);
  assert.equal(steps.after.length, 18);
  for (const [phase, names] of Object.entries(steps)) {
    const good = report(phase, names);
    const marker = phase === "fxBoard" ? "" : `LPMM_MATERIALS_${phase.toUpperCase()}_OK\n`;
    assert.equal(await good.end, undefined);
    assert.equal(
      good.output,
      `passed · ${extra[phase] ?? "独立原件与同笔客户成交"} · 注销、清理与跨站检查 · 17 ms\n${marker}联调 passed\n`,
    );
    const reject = async ({ output, end }) => {
      assert.deepEqual(await end, { status: "failed" });
      assert.doesNotMatch(output, /_OK|passed ·|隐私占位/);
    };
    for (const index of names.keys()) {
      await reject(report(phase, names.toSpliced(index, 1)));
      await reject(report(phase, names.toSpliced(index, 0, names[index])));
      await reject(report(phase, names.with(index, "隐私占位")));
      await reject(report(phase, names, { bad: index }));
      await reject(report(phase, names, { skip: index }));
      await reject(report(phase, names, { child: index }));
    }
    await reject(report(phase, names.toReversed()));
    await reject(report(phase, names, { skipped: true }));
    await reject(report(phase, names, { repeat: true }));
    await reject(report(phase, names, { retry: 1 }));
    await reject(report(phase, names, { file: "review.spec.ts" }));
    await reject(report(phase, names, { finish: "interrupted" }));
    await reject(report(phase, phase === "before" ? steps.after : steps.before));
  }
});
