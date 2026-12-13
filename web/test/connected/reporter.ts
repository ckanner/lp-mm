import { basename } from "node:path";
import type {
  FullResult,
  Reporter,
  TestCase,
  TestResult,
  TestStep,
} from "@playwright/test/reporter";

// Keep this checklist independent of the spec. A green test that simply
// returns early cannot stand in for a completed financial journey.
const payment = "独立原件与同笔客户成交";
const title = {
  fxBoard: "外汇对账",
  reversal: "未核销收款与独立冲正",
  recon: "固定批次对账差异与独立更正",
  before: payment,
  after: payment,
  policy: "审批同名替换与模板生效",
  venue: "原号外单查证与部分成交",
} as const;
const login = "双因子登录与入口隔离";
const logout = "注销、清理与跨站检查";
const initial = "穿透本轮成交，核实原始占用与同日累计";
const baseline = "核对登记、原始流水和两币待分配账户";
const unchanged = "拒绝后重查原单、流水与两币待分配";
const files = {
  fxBoard: "fxBoard.spec.ts",
  reversal: "reversal.spec.ts",
  recon: "recon.spec.ts",
  before: "materials.spec.ts",
  after: "materials.spec.ts",
  policy: "policy.spec.ts",
  venue: "venue.spec.ts",
} as const;
function materialPhase(value: string | undefined): value is keyof typeof files {
  return value !== undefined && Object.hasOwn(files, value);
}
const required = {
  fxBoard: [
    login,
    "核对发送与确认批次的原号",
    "从部分成交批次追溯当前外单",
    "返回原批次核对手续费与流水",
    "核对最新批次的回报复核",
    logout,
  ],
  reversal: [
    login,
    "核实原客户单占用与未分配账户",
    "网页登记收款且不核销",
    "无独立更正拒绝冲正且原号无回执",
    "等待独立来源核准原收款更正",
    "错件拒绝后网页追加反向凭证",
    "原号重放且原件与反向分录唯一",
    "待分配归零但原交易占用不释放",
    logout,
  ],
  recon: [
    login,
    "核对权限与原外单未决余量",
    "直查本批原始红差和未解释数",
    "无独立更正拒绝核实且原号无回执",
    "等待独立来源导入本批更正",
    "拒绝错件后网页核实并保留原差",
    "原号重放不增解释且审计唯一",
    logout,
  ],
  venue: [
    login,
    "交易员核对原到期和全部在途",
    login,
    "核实外单范围与原号未决占用",
    "无独立凭据拒绝核查且不入账",
    "等待独立场所查证原号",
    "重查凭据并拒绝错件",
    "网页确认部分成交并保留未决余量",
    "原号重放不重复成交并核实审计",
    logout,
    "交易员重读同一外单的部分成交余量",
    logout,
    login,
    "只读按核查申请查新增成交并反查原申请",
    logout,
  ],
  policy: [
    login,
    "核实唯一可写模板和授权范围",
    "核对自定义三档与首次批准候选",
    "等待独立签发方替换同名审批",
    "旧摘要提交被拒，原号无回执",
    "重读新档位并独立确认",
    "核实版本二和原号审批快照",
    logout,
  ],
  before: [login, initial, baseline, "导入前合法预览缺件，原号无回执", unchanged, logout],
  after: [
    login,
    initial,
    baseline,
    "同凭据错币拒绝，原号无回执",
    "同凭据错来源拒绝，原号无回执",
    "同凭据错客户拒绝，原号无回执",
    "同凭据错金额拒绝，原号无回执",
    unchanged,
    "按本轮客户开户及外部账户核对收款和交付分录",
    "仅收款不释放，交付核销后原占用归零且当日累计不回退",
    "以客户原单核对五笔关联流水和四个稳定操作号",
    "已查实成功后逐笔原样回放，流水与履约、资金和策略版本均不变",
    logout,
    login,
    "内部只读重查同笔履约和两张收付凭证",
    "内部只读打开收款原始分录",
    "内部只读打开交付原始分录",
    logout,
  ],
} as const;

// Skipped test.step calls can yield a passing TestResult. The annotation
// also survives on nested steps even when the parent itself was not skipped.
function noSkip(step: TestStep): boolean {
  return !step.annotations.some((item) => item.type === "skip") && step.steps.every(noSkip);
}

// Playwright's default diagnostics may include login values or DOM snapshots.
// Allow only static steps, HTTP status and source positions in the report.
export default class ConnectedReporter implements Reporter {
  private phase = process.env.LPMM_MATERIALS_PHASE;
  private runs = 0;
  private materials = false;
  private duration: number | undefined;
  private failed = false;

  printsToStdio() {
    return true;
  }
  onError() {
    this.failed = true;
    process.stderr.write("联调执行器错误，请核对本地代理和隔离测试环境。\n");
  }
  onTestEnd(task: TestCase, result: TestResult) {
    this.runs++;
    // The Go harness launches this read-only journey directly. It has no
    // external materials phase, and must never emit a materials receipt.
    if (
      this.phase === undefined &&
      (basename(task.location.file) === files.fxBoard || task.title === title.fxBoard)
    )
      this.phase = "fxBoard";
    if (
      this.phase !== undefined ||
      Object.values(files).some((file) => file === basename(task.location.file))
    ) {
      this.materials = true;
      const phase = this.phase;
      const steps = result.steps.filter((step) => step.category === "test.step");
      if (
        materialPhase(phase) &&
        basename(task.location.file) === files[phase] &&
        task.title === title[phase] &&
        task.expectedStatus === "passed" &&
        result.status === "passed" &&
        result.retry === 0 &&
        !result.errors.length &&
        !result.annotations.some((item) => item.type === "skip" || item.type === "fixme") &&
        result.steps.every(noSkip) &&
        steps.length === required[phase].length &&
        steps.every((step, index) => !step.error && step.title === required[phase][index])
      ) {
        this.duration = result.duration;
        return;
      }
      this.failed = true;
    }
    const stage = result.steps.filter((step) => step.category === "test.step").at(-1);
    const status = result.error?.message?.match(/^Error: HTTP \d{3}$|net::ERR_[A-Z_]+/)?.[0];
    const source = result.error?.stack?.match(
      /(?:platform|browser|operations|fixture|review|exposure|materials|policy|venue|reversal|recon|fxBoard)(?:\.spec)?\.ts:\d+:\d+/g,
    );
    const message = result.error?.message ?? "";
    // Never pass through launch arguments, local file names or error details.
    const phase = [
      ["Executable doesn't exist", "浏览器文件缺失"],
      ["browserType.launch", "浏览器未能启动"],
      ["browser.newContext", "浏览器上下文"],
      ["context.newPage", "新页面"],
      ["Test timeout", "路径超时"],
      ["Worker process", "执行器退出"],
      ["EACCES", "目录权限"],
      ["ENOENT", "找不到文件"],
      ["Cannot find module", "依赖缺失"],
      ["browserContext", "页面上下文"],
      ["beforeAll", "初始化钩子"],
    ].find(([prefix]) => prefix && message.includes(prefix))?.[1];
    const diagnosis = [status, phase, ...new Set(source)].filter(Boolean).join(" ");
    if (this.materials) {
      const label = this.phase === "fxBoard" ? title.fxBoard : "独立原件联验";
      process.stdout.write(`failed · ${label} · 业务步骤未完成 ${diagnosis}\n`);
      return;
    }
    process.stdout.write(
      `${result.status} · ${task.title} · ${stage?.title ?? "初始化"} · ${result.duration} ms ${diagnosis}\n`,
    );
  }
  onEnd(result: FullResult) {
    if (this.materials || this.phase !== undefined) {
      if (
        !materialPhase(this.phase) ||
        this.failed ||
        this.runs !== 1 ||
        this.duration === undefined ||
        result.status !== "passed"
      ) {
        process.stdout.write("联调 failed\n");
        return Promise.resolve({ status: "failed" as const });
      }
      const marker =
        this.phase === "fxBoard" ? "" : `LPMM_MATERIALS_${this.phase.toUpperCase()}_OK\n`;
      process.stdout.write(
        `passed · ${title[this.phase]} · ${logout} · ${this.duration} ms\n${marker}`,
      );
    }
    process.stdout.write(`联调 ${result.status}\n`);
    return;
  }
}
