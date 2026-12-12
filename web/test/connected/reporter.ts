import type { FullResult, Reporter, TestCase, TestResult } from "@playwright/test/reporter";

// Playwright's default diagnostics may include login values or DOM snapshots.
// Allow only static steps, HTTP status and source positions in the report.
export default class ConnectedReporter implements Reporter {
  printsToStdio() {
    return true;
  }
  onError() {
    process.stderr.write("联调执行器错误，请核对本地代理和隔离测试环境。\n");
  }
  onTestEnd(task: TestCase, result: TestResult) {
    const stage = result.steps.filter((step) => step.category === "test.step").at(-1);
    const status = result.error?.message?.match(/^Error: HTTP \d{3}$|net::ERR_[A-Z_]+/)?.[0];
    const source = result.error?.stack?.match(
      /(?:platform|browser|operations|fixture)\.ts:\d+:\d+/g,
    );
    const diagnosis = [status, ...new Set(source)].filter(Boolean).join(" ");
    process.stdout.write(
      `${result.status} · ${task.title} · ${stage?.title ?? "初始化"} · ${result.duration} ms ${diagnosis}\n`,
    );
  }
  onEnd(result: FullResult) {
    process.stdout.write(`联调 ${result.status}\n`);
  }
}
