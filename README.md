# LP-MM · 机构 OTC 报价与交收系统

机构客户按数量询价、确认成交，交易员管理报价和敞口，运营核对外部收付和账务。系统要能说明客户究竟成交了多少、场所还有多少委托未决，以及交收后能释放多少额度。

**当前进度**　[G0 复核](docs/delivery/G0.md)已有独立的主库回放与[平台演示](docs/delivery/T58.md)。[交易台和运营演示](docs/delivery/T32-T63.md)支持核价、停发、查账、收付与交收。订单、收付、交收和停发已做[主库双轮故障回放](docs/delivery/T10-T25.md)。两套演示和[身份验证入口](docs/delivery/T26-T28.md)分别构建。外部通道、实盘交易和生产发布尚未开放。仓库含业务资料，仅限获授权成员使用。

[文档导航](docs/README.md) · [技术方案](docs/02-系统技术方案.md) · [研发总计划](docs/MASTER.md) · [技术选型实测](docs/engineering/06-WebSocket与前端选型.md) · [协作规范](AGENTS.md)

[运营后台新稿与差异](docs/engineering/07-运营后台实施方案.md)已拆为 [21 个子任务](docs/MASTER.md#41-运营后台子任务与验收顺序)。首发登记已发生的资金事项，审批随 G5，系统不代转账。当前六入口演示保留作对照，实施与验收以新七组导航为准。

## 本地演示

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
