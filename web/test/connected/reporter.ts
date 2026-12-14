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

type Flow = { label: string; steps: readonly string[] };
// A Go test starts one browser process per spec. Keep a fixed sequence within
// that spec, even when Go shuffles the independent databases between runs.
const flows = new Map<string, readonly Flow[]>([
  [
    "pairSetup.spec.ts",
    [
      {
        label: "首配复核",
        steps: [
          login,
          "未配产品时模拟启用，按币种定位获批首配",
          "逐主体核对价格、路线与关闭中的法币开关",
          "仅提交一次并按原号核对首配快照",
          "现状有红项，模拟无红，返回现状仍关闭",
          logout,
        ],
      },
      {
        label: "法币禁报",
        steps: [
          login,
          "已开币对正常询价，未开币对不可选",
          "同一客户双向直询未开币对均无报价",
          logout,
        ],
      },
    ],
  ],
  [
    "journey.spec.ts",
    [
      {
        label: "客户交易",
        steps: [login, "客户窄屏询价、键盘提交一次", "按原客户订单号查证并复核他账户拒绝", logout],
      },
      {
        label: "客户只读",
        steps: [
          login,
          "本机构只读复核同一成交与确认单白名单",
          "只读账号直接访问提交、改价与停发接口均被拒绝",
          logout,
        ],
      },
      {
        label: "运营操作",
        steps: [
          login,
          "六模块目录、机构授信变更与操作审计",
          "在用币对、场所、持仓带变更与同版体检",
          "停用再恢复同一时段，审计能核实第一次暂停的完整边界",
          "开通预绑定职员，查审计及脱敏健康状态",
          "仅开通预绑定客户用户，无凭据交换",
          "银行原号经授权查看并主动清除",
          "按维度预览并新增费用户",
          "按所有权登记自有链上收款方",
          "敞口、订单穿透与待交收原始占用",
          "核对两笔预置凭据后登记，逐笔复核借贷方向",
          "核销来款仅减少应收，交付核销后才释放原占用",
          "逐币核对分录、校验 CSV 文件与分层批次",
          logout,
        ],
      },
      {
        label: "内部只读",
        steps: [
          login,
          "内部只读查看结清、凭证和独立对账入口",
          "独立只读人员核同一经办人的历史快照",
          "内部只读无法管理职员或查看详细诊断",
          "只读查看脱敏外部账户",
          "内部只读直接提交财务和配置操作被拒，授信版本未变",
          logout,
        ],
      },
      {
        label: "交易员",
        steps: [
          login,
          "代客点档只改草稿，切换内部主体后旧价作废",
          "交易员全局持仓按真实风险快照展示",
          "一次停发指令，按原指令核查同一范围和状态",
          logout,
        ],
      },
    ],
  ],
  [
    "dealer.spec.ts",
    [
      {
        label: "代客改价",
        steps: [
          login,
          "客户原档拒绝低于成本和超偏离，合法派生仍未成交",
          "已提交的代客回执迟于切换主体和内部询价",
          "切回客户仅按原号查回，收据不重记",
          logout,
        ],
      },
      {
        label: "客户回看",
        steps: [
          login,
          "同渠道普通报价归本人，改价不改变下次客户价格",
          "客户查本人代客单，列表、原号、详情与确认单同价",
          "客户不能自行使用交易员派生报价",
          logout,
        ],
      },
      {
        label: "改价审计",
        steps: [login, "只读运营按改价人筛选，核对原报价号和派生报价号", logout],
      },
      {
        label: "客户隔离",
        steps: [
          login,
          "另一客户有独立报价及有效登录，订单列表没有代客单",
          "另一客户按本方身份查报价、详情、确认单和提交均被拒",
          logout,
        ],
      },
    ],
  ],
  [
    "limit.spec.ts",
    [
      {
        label: "客户限额拒绝与原号重试",
        steps: [
          login,
          "同一客户两张有效报价，另一标签页先占用",
          "按档一次收到限额拒绝，不泄露内部额度或遗留待查",
          login,
          "独立运营核销旧单，仅双边结清释放占用",
          logout,
          "客户手动换报价，明确再确认时复用拒绝号成交",
          "成功后改回旧报价重放，仍返回新报价的唯一回执",
          logout,
        ],
      },
    ],
  ],
  [
    "customer.spec.ts",
    [
      {
        label: "客户连续成交与会话恢复",
        steps: [
          login,
          "同档连击、回车与自定量交叉只发一个意图",
          "同号并发只成交一次，旧价拒绝保留余量",
          "主动再选同报价，第二笔按累计档重新定价",
          "超量拒绝，耗尽后不可再成交",
          "等锁到期拒单，成功原号过期后回放",
          "成交已提交而会话过期，保留待查原号",
          "换人后原单隔离，新单在授权前过期",
          "原客户重新登录只按原号找回成交",
          "前台恢复核实会话，过期报价禁提交",
          logout,
        ],
      },
    ],
  ],
  [
    "review.spec.ts",
    [{ label: "外单核查", steps: [login, "独立凭据核对外单，未成交部分仍在途", logout] }],
  ],
  [
    "exposure.spec.ts",
    [{ label: "触发对冲", steps: [login, "客户实走一笔买入，触发单一受控对冲", logout] }],
  ],
]);

function complete(task: TestCase, result: TestResult, expected: readonly string[]) {
  const steps = result.steps.filter((step) => step.category === "test.step");
  return (
    task.expectedStatus === "passed" &&
    result.status === "passed" &&
    result.retry === 0 &&
    Number.isSafeInteger(result.duration) &&
    result.duration >= 0 &&
    !result.error &&
    !result.errors.length &&
    !result.annotations.some((item) => item.type === "skip" || item.type === "fixme") &&
    result.steps.every(noSkip) &&
    steps.length === expected.length &&
    steps.every((step, index) => !step.error && step.title === expected[index])
  );
}

// Skipped test.step calls can yield a passing TestResult. The annotation
// also survives on nested steps even when the parent itself was not skipped.
function noSkip(step: TestStep): boolean {
  return (
    !(step.category === "test.step" && step.error) &&
    !step.annotations.some((item) => item.type === "skip" || item.type === "fixme") &&
    step.steps.every(noSkip)
  );
}

// Playwright's default diagnostics may include login values or DOM snapshots.
// Allow only static steps, HTTP status and source positions in the report.
export default class ConnectedReporter implements Reporter {
  private phase = process.env.LPMM_MATERIALS_PHASE;
  private runs = 0;
  private materials = false;
  private duration: number | undefined;
  private failed = false;
  private expected: readonly Flow[] | undefined;
  private passed: string[] = [];

  printsToStdio() {
    return true;
  }
  onError() {
    this.failed = true;
    process.stderr.write("联调执行器错误，请核对本地代理和隔离测试环境。\n");
  }
  onTestEnd(task: TestCase, result: TestResult) {
    const file = basename(task.location.file);
    const spec = flows.get(file);
    const flow = spec?.[this.runs];
    this.runs++;
    // Only the Go harness invokes the read-only FX path without an explicit phase.
    if (this.phase === undefined && (file === files.fxBoard || task.title === title.fxBoard)) {
      this.phase = "fxBoard";
    }
    if (this.phase !== undefined || Object.values(files).some((name) => file === name)) {
      this.materials = true;
      const phase = this.phase;
      if (
        materialPhase(phase) &&
        file === files[phase] &&
        task.title === title[phase] &&
        complete(task, result, required[phase])
      ) {
        this.duration = result.duration;
        return;
      }
    } else if (flow && spec) {
      this.expected ??= spec;
      if (
        spec === this.expected &&
        task.title === flow.label &&
        complete(task, result, flow.steps)
      ) {
        this.passed.push(`passed · ${flow.label} · ${logout} · ${result.duration} ms\n`);
        return;
      }
    }
    this.failed = true;
    const stage = result.steps.filter((step) => step.category === "test.step").at(-1);
    const status = result.error?.message?.match(/^Error: HTTP \d{3}$|net::ERR_[A-Z_]+/)?.[0];
    const source = result.error?.stack?.match(
      /(?:customer|limit|dealer|platform|browser|operations|fixture|review|exposure|materials|policy|pairSetup|venue|reversal|recon|fxBoard)(?:\.spec)?\.ts:\d+:\d+/g,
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
    const step = stage && flow?.steps.includes(stage.title) ? stage.title : "步骤不完整";
    process.stdout.write(`failed · ${flow?.label ?? "未登记路径"} · ${step} · ${diagnosis}\n`);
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
    } else {
      if (
        this.failed ||
        result.status !== "passed" ||
        !this.expected ||
        this.passed.length !== this.expected.length ||
        this.runs !== this.passed.length
      ) {
        process.stdout.write("联调 failed\n");
        return Promise.resolve({ status: "failed" as const });
      }
      process.stdout.write(this.passed.join(""));
    }
    process.stdout.write(`联调 ${result.status}\n`);
    return;
  }
}
