import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { expectedDaily } from "../test/connected/limitDay.ts";
import { open } from "../test/connected/open.ts";
import ConnectedReporter from "../test/connected/reporter.ts";

test("只有证书校验器更换中断的首次打开可再试一次，其余错误照常失败", async () => {
  const visit = async (...errors) => {
    const seen = [];
    const goto = async (url) => {
      seen.push(url);
      const text = errors.shift();
      if (text) throw new Error(`page.goto: ${text} at ${url}`);
    };
    const failure = await open({ goto }, "https://ops.localhost/app").catch((error) => error);
    return [seen.length, failure?.message.split(" ")[1]];
  };
  const changed = "net::ERR_CERT_VERIFIER_CHANGED";
  assert.deepEqual(await visit(), [1, undefined]);
  assert.deepEqual(await visit(changed), [2, undefined]);
  assert.deepEqual(await visit(changed, changed), [2, changed]);
  for (const text of ["net::ERR_CERT_AUTHORITY_INVALID", "net::ERR_CONNECTION_REFUSED", "Timeout"])
    assert.deepEqual(await visit(text), [1, text]);
});

test("核销占用与每日累计分别校验，香港跨日才清零", () => {
  const at = "2026-12-13T15:59:59.999999Z";
  assert.equal(expectedDaily(at, "2026-12-13T23:59:59.999+08:00"), "3503.5");
  assert.equal(expectedDaily(at, "2026-12-13T16:00:00.000Z"), "0");
  assert.equal(expectedDaily("2026-12-13T23:59:59.999Z", "2026-12-14T00:00:00.000Z"), "3503.5");
  assert.throws(() => expectedDaily(at, "2026-12-13T15:59:59.998Z"));
  assert.throws(() => expectedDaily(at, "unknown"));
});

// Derive the actual step labels from the specs, independently of the
// reporter checklist. Each Go invocation starts with a fresh reporter.
function read(file) {
  return readFileSync(new URL(`../test/connected/` + file, import.meta.url), "utf8");
}
const groups = {
  "pairSetup.spec.ts": [["首配复核"], ["法币禁报"]],
  "journey.spec.ts": [
    ["客户交易", "platform.ts", "customer"],
    ["客户只读", "platform.ts", "reader"],
    ["运营操作", "operations.ts", "operator"],
    ["内部只读", "operations.ts", "observer"],
    ["交易员", "platform.ts", "dealer"],
  ],
  "dealer.spec.ts": [["代客改价"], ["客户回看"], ["改价审计"], ["客户隔离"]],
  "exposure.spec.ts": [["触发对冲"]],
  "limit.spec.ts": [["客户限额拒绝与原号重试"]],
  "customer.spec.ts": [["客户连续成交与会话恢复"]],
  "review.spec.ts": [["外单核查"]],
};
function suite(file) {
  const spec = read(file);
  const roles = groups[file];
  assert.deepEqual(
    Array.from(spec.matchAll(/^test\("([^"]+)"/gm), (m) => m[1]),
    roles.map(([role]) => role),
  );
  return roles.map(([title, source, fn]) => {
    const block = source
      ? read(source)
          .split("export async function " + fn + "(")[1]
          .split("export async function ")[0]
      : spec.split('test("' + title + '",')[1].split('\ntest("')[0];
    const actions = Array.from(block.matchAll(/await test\.step\(\s*"([^"]+)"/g), (m) => m[1]);
    assert.ok(actions.length);
    // The original customer stays signed in while finance settles the old
    // trade in a second browser context, with its own login and logout.
    if (file === "limit.spec.ts") {
      assert.match(block, /await journey\(finance, fixture, "operator"/);
      assert.equal(actions.length, 5);
      actions.splice(3, 0, "注销、清理与跨站检查");
      actions.splice(2, 0, "双因子登录与入口隔离");
    }
    const steps = ["双因子登录与入口隔离", ...actions, "注销、清理与跨站检查"].map((label) => ({
      title: label,
      category: "test.step",
      annotations: [],
      steps: [],
    }));
    return {
      task: { title, location: { file }, expectedStatus: "passed" },
      result: { steps, status: "passed", duration: 17, retry: 0, annotations: [], errors: [] },
    };
  });
}

function report(rows, status = "passed") {
  const previous = process.env.LPMM_MATERIALS_PHASE;
  const original = process.stdout.write;
  let output = "";
  try {
    delete process.env.LPMM_MATERIALS_PHASE;
    process.stdout.write = (value) => {
      output += value;
      return true;
    };
    const reporter = new ConnectedReporter();
    for (const { task, result } of rows) reporter.onTestEnd(task, result);
    const end = reporter.onEnd({ status });
    return { end, output };
  } finally {
    process.stdout.write = original;
    if (previous !== undefined) process.env.LPMM_MATERIALS_PHASE = previous;
  }
}

async function rejects(rows, status) {
  const { end, output } = report(rows, status);
  assert.deepEqual(await end, { status: "failed" });
  assert.match(output, /联调 failed/);
  assert.doesNotMatch(output, /passed ·|隐私占位|LPMM_MATERIALS_/);
}

test("分库联验不采信顶层绿灯，逐条核对来源、顺序与每一步", async () => {
  let cases = 0;
  for (const [file, roles] of Object.entries(groups)) {
    const rows = suite(file);
    const { end, output } = report(rows);
    assert.equal(await end, undefined);
    assert.equal(
      output,
      roles.map(([role]) => "passed · " + role + " · 注销、清理与跨站检查 · 17 ms\n").join("") +
        "联调 passed\n",
    );
    await rejects(rows, "interrupted");
    if (rows.length > 1) await rejects(rows.toReversed());
    for (const [i, { result }] of rows.entries()) {
      await rejects(rows.toSpliced(i, 1));
      await rejects(rows.toSpliced(i, 0, rows[i]));
      const corrupt = async (change) => {
        const altered = structuredClone(rows);
        change(altered[i]);
        await rejects(altered);
      };
      await corrupt(({ task }) => {
        task.title = "隐私占位";
      });
      await corrupt(({ task }) => {
        task.location.file = "隐私占位.spec.ts";
      });
      await corrupt(({ task }) => {
        task.expectedStatus = "failed";
      });
      await corrupt(({ result }) => {
        result.retry = 1;
      });
      await corrupt(({ result }) => {
        result.status = "skipped";
      });
      await corrupt(({ result }) => {
        result.annotations = [{ type: "fixme" }];
      });
      await corrupt(({ result }) => {
        result.errors = [{ message: "隐私占位" }];
      });
      for (const j of result.steps.keys()) {
        cases++;
        await corrupt(({ result: { steps } }) => steps.splice(j, 1));
        await corrupt(({ result: { steps } }) => steps.splice(j, 0, steps[j]));
        await corrupt(({ result: { steps } }) => {
          steps[j].title = "隐私占位";
        });
        await corrupt(({ result: { steps } }) => {
          steps[j].error = {};
        });
        await corrupt(({ result: { steps } }) => {
          steps[j].annotations = [{ type: "skip" }];
        });
        await corrupt(({ result: { steps } }) => {
          steps[j].steps = [{ annotations: [{ type: "skip" }], steps: [] }];
        });
      }
    }
  }
  assert.equal(cases, 87);
});
