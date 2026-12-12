# LP-MM · 机构 OTC 报价与交收系统

机构客户按数量询价、确认成交，交易员管理报价和敞口，运营核对外部收付和账务。系统要能说明客户究竟成交了多少、场所还有多少委托未决，以及交收后能释放多少额度。

**当前进度**　V1.2 会后方案、交互样稿和研发验收计划已整理，技术选型做过本地小样验证。正式服务、前端应用、外部通道和生产环境尚待实施。仓库含业务资料，仅限获授权成员使用。

[文档导航](docs/README.md) · [技术方案](docs/02-系统技术方案.md) · [研发总计划](docs/MASTER.md) · [技术选型实测](docs/engineering/06-WebSocket与前端选型.md) · [协作规范](AGENTS.md)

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

当前进度见 [MASTER 执行记录](docs/MASTER.md#7-当前执行记录)，G0 按[交易与结算样例](docs/delivery/T01.md)在隔离环境实施。

## 怎样安排并行开发

下载[离线依赖图](docs/engineering/ui/plan.html)在浏览器打开。展开任务顺序可按交易、执行、前端三条线排工。选择「契约与组件已验」，筛选「前端」「可先行」，可看到 9 项能先用模拟接口测试的工作。真实接口联调和签收条件见 [MASTER](docs/MASTER.md)。

## 一期技术边界

- 一个 Go 模块化单体，CloudWeGo Hertz 承载 HTTP，PostgreSQL 保存报价、额度、成交、账本与恢复任务。交易所行情由 Go 主动订阅。二期机构推送协议待确认。
- React + TypeScript + Vite 分别构建交易平台和内网运营后台。Ant Design 提供通用控件，价格梯、金额、回执和风险提示单独设计。
- 先并行推进 T01 业务确认与 T02 工程基线，随后评审 T58 价格梯、打通 T06 本地回放。验收顺序为本地模拟、现货测试网、云端隔离环境、获授权的小额实盘和生产放行。

用 Node.js 和 Python 3 标准库检查文档、两种批次的任务依赖、验收范围与执行表，无需安装第三方依赖。业务构建、单测与集成验证在工程建成后独立执行。

```sh
node --test tests/*.test.mjs
python3 tests/check_tracker.py
python3 -B -m unittest discover -s tests
```
