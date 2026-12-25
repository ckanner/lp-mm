# T42、T45 · 浏览器作业的依赖与复核

[质量工作流](../../.github/workflows/quality.yml)在 Ubuntu 24.04 x64 分开验证前端交互和后端联调。验收时先看浏览器是否真正启动，再看逐项结果与运行提交。

| 作业 | 安装 | 用例与取证 |
|---|---|---|
| `web` | `--only-shell` | 用 [Playwright](../../web/package.json) 锁定的 Chromium headless shell，检查两站生产构建、多尺寸和键盘路径。查 `web/artifacts/browser/results.json` 的通过、跳过、重试和失败数 |
| `connected` | `--no-shell` | 完整 Chromium 放入独立临时目录。[真实浏览器、双 HTTPS 站点和隔离主库](../../scripts/check_connected.sh)核对交易、额度、交收和运营操作。单独核验[进程演练](../../scripts/ci_materials.sh)，只归档[脱敏汇总](../../scripts/ci_connected_summary.py) |
| `web-firefox` | `firefox` | 用锁版 Firefox 运行同一套浏览器测试。独立构建两站正式版和样例版，单工作进程，零重试 |
| `web-webkit` | `webkit` | 用锁版 WebKit 运行同一套测试。单独记录引擎、用例清单摘要及执行数量 |

## Chromium 首次失败保留

- [PR #99 的 web](https://github.com/ckanner/lp-mm/actions/runs/49187612954/job/151314934361) 在前端检查之后、浏览器下载之前失败。
- [PR #101 早期版本的 connected](https://github.com/ckanner/lp-mm/actions/runs/49183855432/job/151302794272) 也在安装依赖时失败。该提交已被更新，不能用旧版重试代替当前版本的联调。

两次均为 `apt-get update` 访问 `packages.microsoft.com/ubuntu/24.04/prod` 返回 HTTP 403，安装器退出 100。此处没有浏览器用例结果。保留原失败，两次重试均在原版本通过。查看 [#99 重试](https://github.com/ckanner/lp-mm/actions/runs/49187612954/job/151346988181) 和 [#101 旧版重试](https://github.com/ckanner/lp-mm/actions/runs/49183855432/job/151332226796)。修订后的安装流程另验。

PR #104 第一版的 [web](https://github.com/ckanner/lp-mm/actions/runs/49193298650/job/151333316064) 和 [connected](https://github.com/ckanner/lp-mm/actions/runs/49193298650/job/151333316201) 均完成 APT 更新和安装。随后 Python 启动 `pnpm` 报 `OSError: [Errno 8] Exec format error`，未进入浏览器验收。修订版直接由锁版 Node 运行项目安装的 Playwright CLI，仍验证系统依赖并区分两种浏览器。

## 安装与复测

[安装脚本](../../scripts/ci_chromium.py)仅供上述 Linux 作业使用。按[托管运行器](https://github.com/actions/runner-images/blob/main/images/ubuntu/scripts/build/configure-apt.sh)自带的 `ubuntu.sources` 取得镜像、发行套件和签名信息。只对这两条 [APT 命令](https://manpages.debian.org/bookworm/apt/apt-get.8.en.html)指定来源，保留其他索引。缺源、更新失败或安装失败均中止，不重写全局源或签名配置。

1. 先用 `sudo -n apt-get` 安装当前 Playwright 1.66.0 在 `ubuntu24.04-x64` 的 `tools` 12 项及对应浏览器依赖。按顺序去重后，Chromium 33 项、Firefox 35 项、WebKit 61 项。保留中文字体、图形和音频支持。升级时按锁版包分别核对清单。
2. 回到普通用户，在 `web/` 执行 `node node_modules/@playwright/test/cli.js install-deps --dry-run "$engine"` 复核对应引擎的依赖，再按作业下载对应浏览器。参照 [Playwright 浏览器安装说明](https://playwright.dev/docs/browsers#install-system-dependencies)。两项检查都须通过。
3. [离线测试](../../tests/test_ci_chromium.py)核对参数、目录、锁版、缺源和四个步骤失败时的退出顺序，不调用系统安装器。实际依赖解析、各浏览器的下载与完整业务验收分别以该提交的 GitHub 作业为准。macOS 复测另见 [T02](./T02.md)。

## Chromium 修订版验收

[42e760d](https://github.com/ckanner/lp-mm/commit/42e760d80139d69a81d0aec9256657b761982df4) 在本机用无有效可执行格式的临时 `pnpm` 启动器复现错误。限制测试进程只看临时工具目录，确认旧调用在安装浏览器前报错。随后用同一目录的 Node 跑项目内的 CLI，确认版本 1.66.0，两种安装预演成功。本机没有执行 Ubuntu 系统包安装。

- [完整 Chromium](https://github.com/ckanner/lp-mm/actions/runs/49195501271/job/151340356319) 在 Ubuntu 成功完成依赖核验和安装。7 组双站联调通过，16 条路径均核对退出、清理和跨站边界。随后通过[独立进程演练](../../scripts/ci_materials.sh)，包括三轮观察、收付、审批、场所、对账、冲正和自动对冲。
- [Chromium headless shell](https://github.com/ckanner/lp-mm/actions/runs/49195501271/job/151340356510) 从另一个全新 Ubuntu 作业安装。95 个文件的 832 个前端单测、13 个检查脚本用例、双入口 TLS 探测及生产依赖审计通过，291 个浏览器用例全部通过。两条作业属于[同一次检查](https://github.com/ckanner/lp-mm/actions/runs/49195501271)。

## 跨浏览器复测

**判定范围。** 每个浏览器分别跑 47 个文件、291 例，不能把多个浏览器的通过数加成新的业务场景数。与 [T43](./T43-local.md) 的双站真实服务、临时 PG 和 16 条路径分开。额外两组使用合成报文。WebKit 内核与 Safari 实机、Chromium 与指定 Chrome 或 Edge 版本仍须各自取证，正式兼容范围见[前端方案](../engineering/03-前端与UI设计.md)。

### 首轮问题与修复

在 [bb3caba](https://github.com/ckanner/lp-mm/commit/bb3caba170ed9619e572f4655791dc4a4e856dc5) 的两个干净目录中核对 39 个前端构建文件的 SHA-256 全部相同。macOS 27.0.1 下 Chrome 291 项通过。用同一套测试换 WebKit 27.2，274 项通过、17 项失败。保留失败于以下四项，未放宽业务条件。

| 用例 | 首次失败 | 如何复核 |
|---|---:|---|
| [S10、S11](./S10-S11.md) | 2 | Chrome 报 `net::ERR_ABORTED`，macOS WebKit 报 `cancelled`。按引擎和平台精确核对传输错误。切换机构前确认信号仍在等待，切换后、切换币对前须为 `AbortError`。另验成功迟到回包确实被读完，乙的票据保持不变，订单请求仍为零 |
| [W06](../../web/test/e2e/fresh.spec.ts) | 2 | 在空白页附加无业务含义的合成标记，WebKit 拦截层两次均未读到，回环服务第二次已收到。改成由独立端口的测试服务判断当前模拟主体，验证第一条读取、撤权、客户信息清除和重新登录入口。首改误将查询参数当路径，目录请求返回 404。改为按路径匹配，保留全部业务断言，3 个 W06 用例连跑两轮 6/6 通过 |
| [JRN-04](../../web/test/e2e/journalLinksLive.spec.ts) | 1 | 关联区按 End 触底并确认焦点仍在，反向导航回按钮。逐页按 Enter，核对全部 1,202 个编号和末页焦点 |
| [两站只读入口](../../web/test/e2e/readonly.spec.ts) | 12 | 两站各 6 种宽度。由搜索框分别移至第一、第二条原生按钮，每步检查焦点，按 Enter 核对第二条详情及金额 |

在只有两个输入框、一个按钮和一个可聚焦区的页面上复验，macOS WebKit 用 Shift+Tab 会越过按钮，Option+Shift+Tab 可回到该按钮。仅在这个平台与引擎组合下，用 [Option+Tab](https://support.apple.com/guide/safari/keyboard-shortcuts-and-gestures-cpsh003/mac) 及反向组合导航到原生按钮，其余引擎仍按 Tab 或 Shift+Tab。[按键选择](../../web/test/e2e/buttonTab.ts)不替页面移动焦点。

本机 Firefox 162.0 初次启动报 `Could not find profile folder.`，首例未进入业务流程，另外 290 例未运行。改用独立临时配置目录复现，保留首次错误。参照[上游 macOS 27 问题](https://github.com/microsoft/playwright/issues/42768)，本机没有修改系统隐私配置或访问用户的浏览器资料。Linux Firefox 的执行结果另列。

### 回执中断用例的第二次失败

修正首轮 17 项后，macOS 的 Chrome 291 项通过，WebKit 290 项通过、1 项失败，两次均无跳过或重试。[从深度页进入记录](../../web/test/e2e/orders.spec.ts)在首屏找不到“确认买入 BTC”。跟踪记录显示，导航约 405 毫秒后、选择“回执中断”前就只显示“获取报价”。9 个同源资源请求均成功。该例等待按钮 30 秒后超时，已保留这次失败的首屏快照和跟踪。

[客户演示页](../../web/apps/platform/src/CustomerSample.tsx)曾在渲染期间创建初始报价，并把示例成交写入共享记录。React 放弃这一轮渲染后，下一轮读到记录非空，会按用户已经离开再进入处理。[定向单测](../../web/apps/platform/test/unit/review.test.tsx)在首屏提交前挂起并重建，复现了界面尚未显示就存在一笔订单、重绘后缺少确认按钮的问题。跟踪记录只证明当次页面状态，未记录 React 内部调度。

现在等界面提交后再初始化，同次挂载只处理一次。核对未提交时记录为空、上笔金额 3,503.50 USDT、本次金额 3,504.50 USDT，切去档案再回来不恢复用过的报价。模拟下单仍先记成交再返回 `503`。[两处反例](../../scripts/probe_trade.py)分别恢复提前初始化、撤去重复执行保护，均触发该用例。原浏览器断言、超时和重试数保持不变。

在两个独立构建目录按相对路径和 SHA-256 比对修复前后产物。平台与运营的正式版各 8 份文件、运营演示版 8 份全部相同。平台演示版 15 份中 8 份更新。新版本的单测为 95 个文件、833 项。WebKit 在新进程中逐次打开客户演示页，连续 12 次均能在回执中断后从记录页按原号查回。单项重跑不代替整套 291 项。

### Ubuntu 首次验证

[WebKit 首次运行](https://github.com/ckanner/lp-mm/actions/runs/49206519915/job/151376068270)通过 287 项，4 项失败。390 和 1280 两个宽度的切户用例都收到 `Load request cancelled`，与 macOS 返回的 `cancelled` 不同。现在按平台核对完整错误文本，仍分别要求切户时的 `AbortError`、旧报价被丢弃和当前机构报价正确。另两项是回执中断与报价到期，均在等待初始确认按钮时失败，与上一节复现的首屏状态一致。

同一首版提交的 [Linux Firefox](https://github.com/ckanner/lp-mm/actions/runs/49206519915/job/151376068397)通过全部 291 项。Firefox 的成功不能替代 WebKit 的失败，也不能代替修订版重新运行。

### 三个引擎的同版复验

[PR #105](https://github.com/ckanner/lp-mm/pull/105) 的修订版为 `bdc2ff34ac10fec59a1899297012fd8597a8bffc`。核对 [Ubuntu 作业](https://github.com/ckanner/lp-mm/actions/runs/49209839653) 的实际构建提交 `d3abb5fb509df66de1ad2461e6658486054c0776`，其末个父提交为本次修订，源码树相同。按每份 GitHub 归档的 SHA-256 验证下载文件，再核对报告。

| 引擎与原始作业 | 通过 | 失败、跳过、重试 | 核对依据 |
|---|---:|---|---|
| [Chromium](https://github.com/ckanner/lp-mm/actions/runs/49209839653/job/151386717655) | 291 | 各 0 | 逐项读取完整报告，47 个文件，每项恰有 1 条成功结果 |
| [Firefox](https://github.com/ckanner/lp-mm/actions/runs/49209839653/job/151386717575) | 291 | 各 0 | 单进程校验实际浏览器、完整用例清单和报告，归档统计与清单摘要 |
| [WebKit](https://github.com/ckanner/lp-mm/actions/runs/49209839653/job/151386717669) | 291 | 各 0 | 同样校验后仅上传汇总，首轮失败的切户和首次确认路径均通过 |

按相对文件名和用例名称排序，三份清单的 SHA-256 都是 `a7bc614e6de37e49f04f55b9db473a13131040b023b8be01e02c44c02c756611`。这是同一批 291 项。本机 macOS 修复后先用 Chrome 和 WebKit 各完整跑一次，再从 `bdc2ff3` 的干净目录各跑一次，4 份结果均为 291 项通过，零跳过、零重试。核对两轮 39 份构建产物内容一致。四份报告里的文件及用例名称集合与 Ubuntu Chromium 相同。macOS Firefox 仍缺实际运行记录。

独立的[双站联调](https://github.com/ckanner/lp-mm/actions/runs/49209839653/job/151386717567)另验 7 组、16 条路径，归档汇总与本地记录一致。工作流只保留 14 天的测试归档，正式验收前还要在获批版本和环境中重新执行并留档。

### Firefox 的表单历史吃掉点击

[钱包认证](../../web/test/e2e/walletAuth.spec.ts)的「找回到重新登录」在 Firefox 作业中间歇失败：填完邮箱后立刻按「发送重置邮件」，没有提示，也没有请求。在页面最外层[记录事件](https://github.com/ckanner/lp-mm/actions/runs/51805548288)，失败时只收到 `pointerup` 与 `mouseup`，没有按下，也就没有 `click`。同一页面再按一次即成功，说明提交逻辑没有执行。

在 CI 上反复跑同一条用例，做了对照：

| 浏览器设置 | 次数 | 点击丢失 |
|---|---:|---:|
| 不改设置（[第一轮](https://github.com/ckanner/lp-mm/actions/runs/51800586726)只计跑完的两片、[记录事件](https://github.com/ckanner/lp-mm/actions/runs/51805548288)、[丢失时补按](https://github.com/ckanner/lp-mm/actions/runs/51807154003)、[对照组](https://github.com/ckanner/lp-mm/actions/runs/51807816488)） | 3,040 | 37 |
| 关闭登录信息保存与自动填写（同一次对照） | 800 | 10 |
| 关闭表单历史 `browser.formfill.enable`（同一次对照） | 800 | 0 |

推断是：前面的步骤提交过同一个邮箱，Firefox 记住后在再次填写时弹出历史列表，紧接着的按下由列表接走。弹层没有截到图。另写的简化脚本只循环退出、填邮箱、点击这几步，不改设置[跑了 1,500 次](https://github.com/ckanner/lp-mm/actions/runs/51804832700)也没有丢，所以完整的触发条件仍不清楚。[项目配置](../../web/playwright.config.ts)因此只在 Firefox 中关闭表单历史，用例与断言不变，没有加重试或等待。真人使用时是否会遇到，没有验证。

### 怎样复跑

每个引擎各用一个干净目录，准备方法见 [T02](./T02.md)。在仓库根执行下列命令。把 `engine` 改为 `webkit` 可运行另一套。默认 Chromium 和 [TLS 联调](../../scripts/check_connected.sh)不设 `LPMM_E2E_BROWSER`。各目录不能同时占用同一组预览端口。

```sh
set -eu
engine=firefox
cd web
pnpm install --frozen-lockfile --strict-peer-dependencies
pnpm run build
pnpm run build:demo
pnpm exec playwright install "$engine"
LPMM_E2E_BROWSER="$engine" pnpm run e2e --workers=1 --retries=0
LPMM_E2E_BROWSER="$engine" python3 -B ../scripts/ci_browser_results.py
```

[项目配置](../../web/playwright.config.ts)将引擎与测试项目同名绑定。两站的只读用例另从浏览器对象读取实际引擎名，与作业要求、项目名及 Playwright 的 `browserName` 核对。两个新增作业均使用[报告检查](../../scripts/ci_browser_results.py)，核对唯一项目的名称、编号、解析后的 `use.browserName` 和无额外 `channel`，再逐项核对执行计数、成功状态和文件名与标题的清单摘要。初版只核对项目标签。给 Chromium 报告换上两种项目标签并设单进程，都曾误通过。补充实际配置校验后，两份错标报告均被拒绝。任一用例缺失、重复、跳过、重试、失败或执行引擎不符均中止。通过时只上传固定统计与摘要。失败时另上传 `wallet` 开头的钱包用例的页面快照与追踪，内容均为合成数据，其他用例的不上传。`registryLive` 与 `recipientsLive` 仍关闭追踪。两份归档都按引擎、构建提交及尝试号隔离，保留 14 天。变更用例时须先审查清单差异，再同步数量和摘要。
