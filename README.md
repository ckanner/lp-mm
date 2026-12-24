# LP-MM · 机构 OTC 报价与交收系统

[四阶段本机验收与 AWS 准备](docs/delivery/Operational.md)汇总三家回放、分次交收、独立恢复、监控、压测及浏览器录屏。

[研发与验收表（Excel）](docs/outputs/01a2688b-6331-7e63-8fe9-043769bb8e58/LP-MM-研发与验收.xlsx) · [还差哪些、谁来补、怎样演示](docs/04-交付状态与本地演示.md) · [81 项本机复测](docs/delivery/T42-local.md)

机构客户按数量询价、确认成交，交易员管理报价和敞口，运营核对外部收付和账务。系统要能说明客户究竟成交了多少、场所还有多少委托未决，以及交收后能释放多少额度。

## 正常启动与使用

装好[依赖](deploy/README.md#首次准备)后，在仓库根目录执行。在第一个终端运行第一条命令并保持运行，其余命令在第二个终端按需执行。

```sh
mise run dev           # 启动常驻服务，首次自动建库、迁移、初始化测试商户。行情取自公开盘口，需能出网
mise run dev:cert trust  # macOS 首次使用，明确同意后信任本机站点证书
mise run dev:browser     # 用系统默认浏览器打开两站
mise run dev:accounts    # 只列登录名和角色
mise run dev:password customer
mise run dev:otp customer
```

登录时将 `customer` 换成对应角色，运营写入用 `operator`。密码和六位动态口令仅在私有交互终端查看，每 30 秒换码，同期不可复用。详见[本机证书和登录](deploy/README.md#本机证书和登录)。操作会写入持久库。关闭浏览器不会停服，Ctrl-C 停服后再执行 `mise run dev` 可继续查原单。用 `mise run db:onboard test-alpha` 开通另一个隔离测试商户。默认使用合成行情和测试资产，不会向交易所发单或转账。

**看实时盘口**　先停止原服务，将首条命令换成 `mise run dev:binance`、`mise run dev:bitstamp`、`mise run dev:kraken` 或 [`mise run dev:multi` 三家择一](docs/delivery/T36-T65-live.md)。沿用本机数据库，无需交易所账户。用 `dealer` 登录平台，展开「BTC/USDT 订单簿」。客户按实时盘口询价，成交留在本机。独立测试网的启动、授权和复核见[三阶段操作说明](docs/delivery/T34-live.md)和[单笔虚拟成交与对账记录](docs/delivery/T64-trial.md)。

**验收收款**　运行 `mise run dev:receipt-check`，在临时库验证独立签名、撤权、按摘要查回和浏览器登记。操作常驻库前请先读[本机收款导入](docs/delivery/BG09-import.md)。

[按页面成交、收付与核销](web/README.md#本地启动与实操) · [六个进程独立启动与分机部署](deploy/README.md) · [本机冷备与定点恢复](docs/delivery/T43-pitr.md) · [重启与分机验收](docs/delivery/T43-services.md) · [后台逐项对照](docs/delivery/BG15-T45.md) · [工程验收](docs/delivery/G1.md) · [甲方待确认资料](docs/01-甲方资料与确认清单.md)

[文档导航](docs/README.md) · [技术方案](docs/02-系统技术方案.md) · [研发总计划](docs/MASTER.md) · [技术选型实测](docs/engineering/06-WebSocket与前端选型.md) · [协作规范](AGENTS.md)

[运营后台新稿与差异](docs/engineering/07-运营后台实施方案.md)已拆为 [21 个子任务](docs/MASTER.md#41-运营后台子任务与验收顺序)。首发登记已发生的资金事项，并复核经办权限和原始凭据。系统不代转账。完整线上审批流列入 G5。当前六入口演示保留作对照，实施与验收以新七组导航为准。

## 一次性演示与异常演练

已按[首次准备](docs/04-交付状态与本地演示.md#首次准备)装好依赖时，在仓库根目录任选一条运行。演示只使用临时库和合成数据，无需充值。结束时按 Ctrl-C。

```sh
mise run demo-check          # 自动核验成交和三轮对账，结束即退出
mise run demo                # 手动登录平台和运营，默认 15 分钟
mise run demo --hedge auto   # 加开交易员窗口，演示本机模拟对冲
```

只想看界面可直接打开 [desk.html](docs/engineering/ui/desk.html)。手动登录和操作顺序见[三角色演示](docs/04-交付状态与本地演示.md#三角色演示)。

### 不使用 mise 时

按 [T43 本地说明](docs/delivery/T43-local.md)准备固定版本、离线 Go 依赖和独立 PG19 可执行目录。先关闭占用 5173、5174、8080、8081 的演示进程。下列命令从仓库根目录执行。

```sh
export LPMM_TEST_PG_BIN=/absolute/path/to/pg19/bin
(cd web && pnpm install --frozen-lockfile --strict-peer-dependencies && pnpm run build)
(cd web && pnpm exec playwright install chromium)
python3 -B scripts/local_demo.py --browser --smoke --observe-cycle
```

已安装 Google Chrome 时，可跳过 Chromium 下载，改在当前终端设置 `export LPMM_CHROME=1`。上述命令用一次性库核对两个站点的只读用户、交易员窗口隔离、健康快照、双客户开户、报表、合成成交和连续三轮对账。交互演练改用 `python3 -B scripts/local_demo.py --browser --seconds 900`。只验证 API 可用 `--api-only --smoke`。脚本启动后只在本机显示临时账户文件的位置，不要把文件、凭据或现场日志上传到仓库。

完成构建并在同一工具目录准备 `psql` 后，可单独执行 `python3 -B scripts/rehearse_local.py`。[收付联验](docs/delivery/T43-materials.md)先验证第二张凭据失败时两侧回滚，再在新库按原单登记、核销和重放。用 `python3 -B scripts/rehearse_policy.py` [复验审批与停发](docs/delivery/T43-materials.md#第二阶段验收步骤)，对照同名模板、旧证明和两代执行端应答。另可依次运行 `python3 -B scripts/rehearse_venue.py` 和 `python3 -B scripts/rehearse_recon.py`，分别验证[断线查原号](docs/delivery/T43-venue.md)和[同批核实差异](docs/delivery/T43-recon.md)。`python3 -B scripts/rehearse_reversal.py` 另起新库验证[未核销收款冲正](docs/delivery/T43-reversal.md)。全部使用合成数据，不连接客户账户。

[自动对冲联验](docs/delivery/T43-auto.md)用 `python3 -B scripts/rehearse_hedge.py` 复测反向抵消、仅对冲差额、断线查原号、停发后继续核查及[超带跨档](docs/delivery/T61-band.md)。交互演示用 `python3 -B scripts/local_demo.py --browser --hedge partial`。先按[分窗步骤](docs/delivery/T43-auto.md#分窗演示)在主窗口登录客户和运营，在独立窗口登录交易员。只有显式选择模拟模式才会驱动本机撮合，不能连接真实场所。

## 独立网页演示

环境和完整检查见 [T02 工程记录](docs/delivery/T02.md)。以下命令从仓库根目录开始。三个进程分别使用独立终端，全部绑定回环地址。

```sh
(cd backend && GOTOOLCHAIN=go1.27.5 go run ./cmd/lpmm)
(cd web && pnpm install --frozen-lockfile --strict-peer-dependencies && pnpm dev:demo-platform)
(cd web && pnpm dev:demo-ops)
```

平台与运营演示分别使用 5173、5174 端口。第一个进程默认只做健康检查，分别为 `http://127.0.0.1:8080/healthz` 和 `http://127.0.0.1:8081/ops/healthz`。演示使用合成数据，无需登录，不接这个进程。正式入口的独立打包、双站点 HTTPS 和会话复核见 [Web 说明](web/README.md)。迁移不设默认账号。

首笔交易按[本地回放说明](docs/delivery/T04-T06.md)在独立 PostgreSQL 19.0 运行。下单只到进程内模拟器。可检查抢占、重复成交、进程崩溃后的原号恢复、迟到全成和撤余。

## 五分钟看懂业务

克隆后在浏览器打开 [desk.html](docs/engineering/ui/desk.html)。在 GitHub 上可单独下载该 HTML 后打开。样稿在本地运行，无需服务、账号或联网，三个角色使用独立模拟数据。

1. **交易员**　选择机构，点击卖二带入累计数量，核对 0.10 BTC × 70,090 USDT/BTC = 7,009.00 USDT。点档只填草稿。
2. **客户**　模拟回执中断，提交后查原单。结果未知期间保留原编号和占用，避免重复成交。
3. **运营**　在对手方管理登记收款与交付，再看敞口与持仓，核对未结、在途和可释放量。

![交易员价格梯与核价票据，使用模拟数据](docs/engineering/ui/ladder.png)

## 按角色开始

| 目标 | 从哪里开始 |
|---|---|
| 与甲方确认范围 | [资料与确认清单](docs/01-甲方资料与确认清单.md) 第 1 节、[会后决策](docs/03-会后决策与变更.md) |
| 确定架构和依赖 | [系统技术方案](docs/02-系统技术方案.md)、[版本基线](docs/engineering/01-技术栈与版本基线.md)、[WebSocket 与 UI 比选](docs/engineering/06-WebSocket与前端选型.md) |
| 开发第一笔交易 | [后端模块与接口](docs/engineering/02-后端模块与接口.md)、[前端与交互](docs/engineering/03-前端与UI设计.md) |
| 排期和签收 | [MASTER](docs/MASTER.md)、[执行表](docs/outputs/01a2688b-6331-7e63-8fe9-043769bb8e58/LP-MM-研发与验收.xlsx)、[质量门禁](docs/engineering/04-测试与质量门禁.md)、[验收用例](docs/engineering/05-验收用例.md) |

当前进度见 [MASTER 执行记录](docs/MASTER.md#7-当前执行记录)，G1 的[品种准入与账本复算](docs/delivery/T07-T17.md)按[交易与结算样例](docs/delivery/T01.md)在隔离环境实施。

## 怎样安排并行开发

下载[离线依赖图](docs/engineering/ui/plan.html)在浏览器打开。展开任务顺序可按交易、执行、前端三条线排工。选择「契约与组件已验」，筛选「前端」「可先行」，可看到 9 项能先用模拟接口测试的工作。真实接口联调和签收条件见 [MASTER](docs/MASTER.md)。

## 一期技术边界

- 一个 Go 模块化单体，CloudWeGo Hertz 承载 HTTP，PostgreSQL 保存报价、额度、成交、账本与恢复任务。交易所行情由 Go 主动订阅。二期机构推送协议待确认。
- React + TypeScript + Vite 分别构建交易平台和内网运营后台。Ant Design 提供通用控件，价格梯、金额、回执和风险提示单独设计。
- 现货覆盖币安、Bitstamp、Kraken。先用本地模拟，再接[币安现货测试网](docs/delivery/C1.md)，随后是云端隔离环境、获授权的小额实盘和生产放行。正式币对和启动批次待 A2。

用 Node.js 和 Python 3 标准库检查文档、两种批次的任务依赖、验收范围与执行表，无需安装第三方依赖。业务构建、单测与集成验证另见 T02 工程记录。

```sh
node --test tests/*.test.mjs
python3 tests/check_tracker.py
python3 -B -m unittest discover -s tests
```
