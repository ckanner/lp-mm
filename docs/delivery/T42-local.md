# T42 · G1 本地复测清单

**可以复跑本机流程，不能签 G1。** 本页列出 81 个在隔离环境有核对入口的编号。一个编号可能有多个分支。除缺失的测试网记录外，正式验收还要按获批清单复核每个分支、原件、审批时间及独立签收。未签条件见 [G1](./G1.md) 和 [甲方清单](../01-甲方资料与确认清单.md)。

| 先核对什么 | 数量 | 登记口径 |
|---|---:|---|
| [正式前置](../MASTER.md#7-当前执行记录) | 40 | 上游本地复核 40，正式签收仅 T02。T42 自己另列，累计 1/41 |
| 隔离业务 | 58 | P 10、L 8、W 10、F 17、S 13。L06 的非整分、S07 的在途补量等边界见分项 |
| 工程检查 | 11 | X01～11 的 G1 范围，13 个单测覆盖指标分开核算 |
| 本地模拟 | 12 | LOCAL.V01～12，同一编号在两个实现上都通过也只占一行 |
| [币安现货测试网](./C1.md) | 13 | S15 和 BINANCE.V01～12，正式证据 0/13。只读行情、预检、本地回环不能代入 |

[离线程序](../../scripts/release_gate.py)对同批及分批使用相同的 94 个 T42 编号。业务部分为 58 + 13 = 71，加 11 个工程编号和 12 个独立模拟编号。S13、S16、X12 及 [OB01～13](./BG15-T45.md)分别在后续阶段验收。本页没有为签收程序生成凭证。

## 本轮复测基线

检出 [bb3caba](https://github.com/ckanner/lp-mm/commit/bb3caba170ed9619e572f4655791dc4a4e856dc5) 到独立目录。在生成、编译和浏览器验证后，按 Git 对象逐项核回后端 659、前端 409、契约 7、脚本 61 及部署目录 2 个文件。后续 [42e760d](https://github.com/ckanner/lp-mm/commit/42e760d80139d69a81d0aec9256657b761982df4) 调整的是[浏览器安装](./T42-browser.md)、配套检查与记录。业务源码、契约和数据库迁移未动。[bdc2ff3](https://github.com/ckanner/lp-mm/commit/bdc2ff34ac10fec59a1899297012fd8597a8bffc)另修正平台演示页首屏提前登记历史回执。两版后端、契约、部署文件和正式前端源码均相同。下表保留 `bb3caba` 的原始分母。演示页变更后单独复核新增的单测、反例与各浏览器结果。索引测试及离线材料补充随本次文档提交。

| 核验面 | 逐项结果 | 容易误读的地方 |
|---|---|---|
| Go 1.27.5 | 40 个包、199 个手写文件、615 个顶层单测，含子项共 2,280 个通过记录。9,972 个不同代码块，14,295 / 14,295 条语句 | 开启跨包覆盖，同一代码块出现在 40 组结果中。按文件和位置合并，重复次数不能加入分母 |
| 前端 | 7 个包、137 个手写文件，95 个测试文件、832 项通过。逐文件核语句 7,463、分支 7,141、函数 1,923、行 6,645，四项均 100% | 按源文件摘要核对覆盖报告，逐个计数器检查命中。13 项执行表指标和测试数量分列 |
| 反例 | [Go](../../scripts/mutate_go.py) 1,116 项和[前端](../../scripts/probe_trade.py) 1,163 项均命中预期断言。Go 另运行竞态检测、独立进程启动与回环预检 | 逐项查改动和预期失败的测试。数据库、迁移与[离线材料](./G1.md#离线材料规则复验)反例单列，不加入单测覆盖率。离线材料在 `bb3caba` 有 125 项，本次增加 7 项后为 132 项 |
| 浏览器 | 291 项，跳过、失败、重试均为 0。逐项核对每例恰有一条成功记录，前端 39 个构建文件内容不变 | 与接入 PostgreSQL 的双站联调分开。受控回执、隔离账户均为模拟数据 |
| [数据库](./T42-pg.md) | 本机 420 个顶层、含子项 715 条通过记录。独立核对原始清单与日志，本机全跑检出 663 个代码或查询反例、47 个迁移反例，与远端分组清单逐项相同 | CI 每组 410 个常规顶层用例。另 10 个进程级用例和 8 个分支在重启作业单验 |
| [双站](./T43-local.md) | 接入临时 PG 的 7 组、16 条路径及 6 套独立演练均通过，另用 3 次相邻定时对账复核成交前后明细 | 浏览器样例、后台原件核对与云环境分别取证 |

逐行比对 81 个编号在同批与分批的来源，按包名、用例名及子项定位。178 处具名 Go 索引对应 142 个不同入口，均在单测、集成或双站的相应原始通过清单。另核对 15 个前端来源文件，包含浏览器用例、单测和联调入口。一个入口可被多个编号共用。该核对不判断每个业务分支是否达到正式签收条件。

### 演示首屏修正后

[跨浏览器记录](./T42-browser.md)保留每轮问题、对应修复和复验范围。修正前后逐一比对平台与运营站点正式构建产物，两边各 8 份内容均不变。手写源码统计包含演示页。137 个文件仍分布在 7 个包，95 个测试文件里共 833 项通过，增加的是“首屏被放弃时不登记历史成交”。复算逐文件计数器后，语句 7,471、分支 7,145、函数 1,923、行 6,652 均为 100%。与表中前端基线的差额分别为 8、4、0、7。新增两处前端反例分别检验提前写入和重复初始化。[前端反例作业](https://github.com/ckanner/lp-mm/actions/runs/49209839653/job/151386717660)共 1,165 处，按顺序比对源文件、替换目标和失败单测，全部命中。本机独立执行 1,165 处修改，业务源码、单测和反例清单与该作业相同。本地与 Ubuntu 的失败测试名称逐项一致，两份 `trade-probes.json` 的 SHA-256 均为 `fff77d8f2774571b219b55f9b7b0cdaf2f4710aa5549c1710bfb5f7fac6ae9dc`。

在 [#105 的 Go 作业](https://github.com/ckanner/lp-mm/actions/runs/49209839653/job/151386717307)中，按包和测试名比对 2,280 条通过记录，按位置比对 9,972 个覆盖块及各块的语句数，均与本机后端基线相同。[前端归档](https://github.com/ckanner/lp-mm/actions/runs/49209839653/job/151386717655)中 137 个文件的源码摘要和逐项覆盖计数与修正后的本地结果相同。报告所属版本见[三个引擎的同版复验](./T42-browser.md#三个引擎的同版复验)。这些记录没有证明生产环境的网络质量与成交时延。

[执行表](../outputs/01a2688b-6331-7e63-8fe9-043769bb8e58/LP-MM-研发与验收.xlsx)的「单测覆盖」页采用 [CI-49209839653](https://github.com/ckanner/lp-mm/actions/runs/49209839653)。按 Go 语句 1 项、平台与运营各 4 项、5 个共享包汇总 4 项，共 13 项。每个手写源文件和包先单独检查，漏报文件和未达标单元均为 0。报告只对应 `bdc2ff3` 这版工程复核，正式候选须重算。数据库分组用时及回放结果见[同版归档](./T42-pg.md#复核-105-合并前的同版归档)。

[旧版主分支 #73](https://github.com/ckanner/lp-mm/actions/runs/49141831280/job/151168323313) 曾在前端反例作业的原始单测阶段失败，涉及 `dealerHost.test.tsx`。该次未产出完整反例结果。[#74 的修复](./L07.md)把原先共用的响应队列改为按请求路径提供样例，并分别复现行情早到和晚到。当前仅按新版本的原始单测和反例实测登记，保留旧结果。另见[主分支 #77 的审计时钟修正](./BG15-T45.md)和[旧版两组数据库中断](./T42-pg.md#旧版双组的中断与复跑)。

### 金额和回报的补充抽样

在 [e3f087e](https://github.com/ckanner/lp-mm/commit/e3f087e506e8822037c1d3f42e128a9b127d76c8) 的独立目录中串行运行 7 组 Go 性质测试，每组 60 秒，单工作进程。以下是该次运行的执行数。随机生成的输入会变化，执行数不作为门槛，不计入单测、实盘或性能指标。

| 目录（相对 `backend/internal/`） | 目标 | 本轮执行数 |
|---|---|---:|
| domain/amount | FuzzDirectedDivision | 1,326,578 |
| domain/amount | FuzzParse | 1,899,907 |
| app/movements | FuzzPaymentPrecision | 735,592 |
| adapters/cex | FuzzDepthEnvelope | 55,448 |
| adapters/fx | FuzzBrokerFrame | 974,111 |
| adapters/fx | FuzzMarketProfile | 829,655 |
| adapters/wire | FuzzOrder | 662,674 |

共 6,483,965 次，7 组均返回 `PASS`。在 `backend` 下以金额为例，执行 `GOMAXPROCS=1 go test -count=1 -parallel=1 -run '^$' -fuzz '^FuzzDirectedDivision$' -fuzztime 60s ./internal/domain/amount`。其他组分别替换完整目标名和目录。

## 怎样复核一笔交易

1. 看 [S12、X06 客户限额](./S12-X06.md)。两个独立标签页下同一客户的两笔单，核对成交数、拒绝原因、占用和原号重试。核销前后核对日累计，避免用页面剩余额度推断主库裁决。
2. 看[同单交收与对冲](../../backend/tests/integration/lifecycle_funds_test.go)。分别用 `TestLifecycleFundsAndHedge` 和 `TestLifecycleLateFillAndRecon`，在各自同一库、同一订单中核对客户义务、场所原号与成交、分录及剩余冻结。一个分支查回撤余，另一个查回[迟到全成](./T20-late.md)。客户已交收不能当外单已结，外单已结也不能释放客户占用。
3. 看[等锁停发与共享限额](./T21-window.md)。把已发出的未知单和未发送的新意图区分开。停止新增后，原号仍须能查。报文返回后限额结算即使等待主库锁，也不能拖住两个发送端的停发应答。
4. 看 [T44 回放](./T44-local.md)和[异库恢复](./pgrestart.md)。耗时按最慢一笔核对。历史库、当前库、共享限额专项分开统计，不用单测覆盖率或平均耗时替代。

这四组是可独立复跑的场景。下列金额、日期、额度和期限都是样例，不能把不同测试的成交、费用、额度或时间拼成一笔实际业务。

## 持仓与额度 · P01～10

| 编号 | 复测入口 | 本机核对结果 | 证据边界 |
|---|---|---|---|
| P01 | [TestRiskCustomerFlatBeforePlanning](../../backend/tests/integration/risk_boundary_test.go) | 两笔相反的 0.20 BTC 客户成交保留双份凭证。对冲计划、对冲预占、场所写出均为零。 | 在首轮计划前净额已为零。 |
| P02 | [TestRiskBandBothSides](../../backend/tests/integration/risk_boundary_test.go) | 净仓 +0.10、−0.10、+0.09 都在带内，保留原到期点，无异常告警。 | P02～07 使用隔离持仓事实，期限按样例。 |
| P03 | [TestRiskMirrorPending](../../backend/tests/integration/risk_boundary_test.go) | 净量 ±0.35 已占 0.08，争同一触发号只新增 0.17，换号再算不增占用。 | 多空镜像，成交仍须独立核对。 |
| P04 | [TestRiskProtectedPrices](../../backend/tests/integration/risk_boundary_test.go) | 卖 99 和买 101 可成交，98.99 和 101.01 不得预占。 | 均价 100，保护 1% 为演示值。 |
| P05 | [TestRiskMinimumCrossing](../../backend/tests/integration/risk_boundary_test.go) | 0.004 单独留仓，再增加 0.006 才具备发单资格。成交后净仓、冻结归零。 | 起算口径待 B12。 |
| P06 | [TestRiskForceAfterWait](../../backend/tests/integration/risk_boundary_test.go) | 净仓 0.30，超带时限设为 10 秒，模拟超期后尝试减 0.20。98.99 成交，96.99 留仓、告警、停增险方向。 | 合成保护底价 97。 |
| P07 | [TestRiskStopAtLoss](../../backend/tests/integration/risk_boundary_test.go)、[TestRiskStopAndApproval](../../backend/tests/integration/risk_test.go) | 浮亏恰为 1 时锁定并归零，已实现 −1。普通权限不能恢复，两个有权请求仅一次成功。 | 平仓与恢复分库验证。重新启用需负责人和原版本。 |
| P08 | [TestOrderNotionalRecovery](../../backend/tests/integration/order_position_limits_test.go) | 单标的 10 USD 到线，仅停增险。回到 5 USD 可再询价，未交收的占用仍在。 | 旧报价处理待 B1。 |
| P09 | [TestOrderPortfolioContention](../../backend/tests/integration/order_position_limits_test.go) | BTC、ETH 两笔争 20 USD 上限。只放行一笔，先行事务回滚时等待者能继续。 | 共享总额按本地数据库裁决。 |
| P10 | [TestRiskCrossReplayAndRebuild](../../backend/tests/integration/risk_test.go) | +0.30 按均价 100，反向 0.50 按 110，已实现 3，余 −0.20。并发重放不重复计入。 | 费用和均价待 B9。 |

## 法币与对冲 · L01～08

| 编号 | 复测入口 | 本机核对结果 | 证据边界 |
|---|---|---|---|
| L01 | [TestFiatLegs](../../backend/tests/integration/fiat_legs_test.go) | 买 0.20 BTC 应付 12,512.50 EUR。模拟买币支出 14,000 USDT，卖欧元得 14,014 USD。 | 两条独立场所腿。 |
| L02 | [TestFiatLegs](../../backend/tests/integration/fiat_legs_test.go) | 客户买 0.10 BTC 应付 1,051,050 JPY。含小数日元的申请拒绝，不保存报价或占用。 | 合成 USD/JPY 为 150。 |
| L03 | [TestFiatLegs](../../backend/tests/integration/fiat_legs_test.go) | 客户买 0.10 BTC 应付 7,007 USD。仅现货外单，保留美元敞口。 | 外汇通道可用仍不发单。 |
| L04 | [TestDualVenue](../../backend/tests/integration/dual_venue_test.go) | 均先发 FIX。现货成交后丢回执时，外汇先入账。FIX 断线时，现货先入账，外汇按原号查到受理，收到成交回报再入账。已成腿只记一次，未决腿保留占用。 | 独立模拟场所。 |
| L05 | [TestFiatLegsClosed](../../backend/tests/integration/fiat_legs_test.go)、[TestFiatBooksAfterHours](../../backend/tests/integration/fiat_legs_test.go) | 外汇收市仍有报价，EUR、JPY 停报，USD、USDT 独立判断。 | 营业日历和旧报价待 B5、B1。 |
| L06 | [TestFiatLegs](../../backend/tests/integration/fiat_legs_test.go) | 卖 0.20 BTC 的单价 62,376.45 EUR，应收 12,475.29 EUR。原价外汇腿不满足整分入账，零写出。 | 换价与改带后分两笔核对，详见 [L06](./L01-L06.md)。 |
| L07 | [TestNetUSDWarning](../../backend/tests/integration/net_usd_warning_test.go) | 多头 +7,000、空头 −6,990 各自到线，停增险并告警。降至 +3,505、−3,490 后恢复。 | 告警与交易准入独立核验。 |
| L08 | [TestAnchorSettlement](../../backend/tests/integration/anchor_settlement_test.go) | 客户买入 10.03 USDT，平台收 9.03 EUR，现金尾差 0.003 EUR。只有外汇风险腿，分次交付后再释放。 | 锚定折算待 B5，释放口径待 B4。 |

## 平台交互与权限 · W01～10

| 编号 | 复测入口 | 本机核对结果 | 证据边界 |
|---|---|---|---|
| W01 | [TestConnectedDealer](../../backend/tests/integration/connected_dealer_test.go)、[dealer.spec.ts](../../web/test/connected/dealer.spec.ts) | 乙能询本户价，查甲同渠道普通价、派生价、订单和下载均拒绝。甲的确认单十列，整库唯一成交。 | 缓存只在指定时点验证。 |
| W02 | [TestConnectedDesk](../../backend/tests/integration/connected_test.go)、[journey.spec.ts](../../web/test/connected/journey.spec.ts)、[TestOpsReadOnlyWrites](../../backend/tests/integration/ops_acceptance_test.go)、[TestReadGrants](../../backend/internal/domain/identity/identity_test.go)、[TestFinanceConsoleExport](../../backend/tests/integration/ops_reporting_test.go)、[TestOpsAcceptancePartialFinance](../../backend/tests/integration/ops_scenarios_test.go) | 双站联调中两类只读均可登录，平台下单、改价、停发均被拒。另在运营 TLS 回环逐一拒绝 22 个写入口并留痕。余额导出分别核角色配置、本人快照及数据库授权范围。 | [OB08](./BG15-T45.md) 分验业务数据未改和独立审计。生产内网待验。 |
| W03 | [TestConnectedCustomer](../../backend/tests/integration/connected_customer_test.go)、[customer.spec.ts](../../web/test/connected/customer.spec.ts)、[TestOrderExpiryAndClosedQuote](../../backend/tests/integration/orders_test.go) | 等锁到准确到期时刻，拒绝新单。过期的成功订单仍可按原号回读，回到前台禁点。 | 浏览器与主库时钟分别控制。 |
| W04 | [TestConnectedCustomer](../../backend/tests/integration/connected_customer_test.go)、[customer.spec.ts](../../web/test/connected/customer.spec.ts)、[TestOrderPricingReplayAndScopes](../../backend/tests/integration/orders_test.go) | 回车、按档与自定量交叉，浏览器只发一次。独立同号并发请求两份回执一致，成交与占用各一笔。 | 额外副本由测试端并发注入。 |
| W05 | [TestConnectedDealer](../../backend/tests/integration/connected_dealer_test.go)、[dealer.spec.ts](../../web/test/connected/dealer.spec.ts) | 切内部户后旧回执到达，当前单价仍为 70,035。切回甲查原号，核对交易员、渠道和四行分录。 | 账户和审批为合成资料。 |
| W06 | [TestConnectedCustomer](../../backend/tests/integration/connected_customer_test.go)、[customer.spec.ts](../../web/test/connected/customer.spec.ts)、[TestIdentityMeterAndExpiry](../../backend/tests/integration/identity_test.go) | 甲已提交后会话失效，乙登录查甲单被拒。乙用自己的账户查同号为空，提交本人新单时授权失效返回 401。甲再登录只查原号，未重发。 | 浏览器中止旧请求，换人前后核审计。 |
| W07 | [TestIdentityOneFactorAndLock](../../backend/tests/integration/identity_test.go)、[TestMonitorFacts](../../backend/tests/integration/monitor_test.go)、[TestBrowserSessionTLS](../../backend/tests/integration/browser_test.go) | 同一动态码并发仅成功一次，核对锁定、提醒、解锁、停用及日志脱敏。 | 实际身份服务及值班送达待验。 |
| W08 | [TestQuoteAuditJourney](../../backend/tests/integration/quote_audit_journey_test.go)、[platformLive.spec.ts](../../web/test/e2e/platformLive.spec.ts)、[tradeAuditLive.spec.ts](../../web/test/e2e/tradeAuditLive.spec.ts) | Hertz 与 PG 分验三类公开拒绝、五种内部原因，可按询价号追溯。 | 浏览器逐种拒报用模拟响应。 |
| W09 | [TestConnectedCustomer](../../backend/tests/integration/connected_customer_test.go)、[customer.spec.ts](../../web/test/connected/customer.spec.ts)、[TestOrderPricingReplayAndScopes](../../backend/tests/integration/orders_test.go)、[TestOrderExpiryAndClosedQuote](../../backend/tests/integration/orders_test.go) | 同报价两次各 0.05 BTC，分别 3,503.50 和 3,504.50，余 0.10。拒 0.11，双击最后一档只成交一次。 | 另验单次配置并发，选择待 B13。 |
| W10 | [TestConnectedDealer](../../backend/tests/integration/connected_dealer_test.go)、[TestOrderTraderAdjustments](../../backend/tests/integration/orders_test.go)、[TestOpsTradeAudit](../../backend/tests/integration/ops_trade_audit_test.go) | 两种越限改价均拒绝。合法改价按 70,050 成交，策略不变。按改价人追原档。 | 跨渠道拒绝在 PG 另验。B3 待签。 |

## 故障注入 · F01～17

| 编号 | 复测入口 | 本机核对结果 | 证据边界 |
|---|---|---|---|
| F01 | [TestHedgeRecoveryAfterKill/sent](../../backend/tests/integration/hedge_recovery_test.go) | 两次查空后仍占 20.04002，第三次查回，累计只写出一笔。 | 测试场所最终回报有确定脚本。 |
| F02 | [TestHedgeReportOrderAndFees](../../backend/tests/integration/hedge_reports_test.go)、[TestHedgeConcurrentReceipts](../../backend/tests/integration/hedge_reports_test.go) | 推送、查询和独立凭据复核同一成交只记一次。改手续费产生 FILL_CONFLICT，旧分录不改。 | 人工入口使用合成凭据，不能直写回报。 |
| F03 | [TestHedgeReportOrderAndFees](../../backend/tests/integration/hedge_reports_test.go) | 序号缺口进入核查，已确认累计量回退时拒绝倒退。 | 协议补报与真实场所另核。 |
| F04 | [TestHedgeTerminalBeforeDetails](../../backend/tests/integration/hedge_reports_test.go) | 先有撤余终态、后有成交明细。未核清前保留风险，已成与撤余之和等于原量。 | 同一订单的受控乱序。 |
| F05 | [TestHedgeLateVenueFacts](../../backend/tests/integration/hedge_reports_test.go)、[TestG0LateOutcomes](../../backend/tests/integration/recovery_test.go)、[TestLifecycleLateFillAndRecon](../../backend/tests/integration/lifecycle_funds_test.go)、[TestOpsExternalPreview](../../backend/tests/integration/ops_external_test.go) | 全成与撤余分支均保留原号。旧部分回报不能覆盖终态。旧版本人工确认返回 `VERSION_CONFLICT`，未核清不增发。 | 另见[同单交收后迟到](./T20-late.md)。 |
| F06 | [TestHedgeProcessBoundaries/pending](../../backend/tests/integration/dispatch_test.go)、[TestHedgeRecoveryAfterKill/pending](../../backend/tests/integration/hedge_recovery_test.go) | 只有计划及预占，进程退出。恢复先证实从未发出，再撤销原计划。 | 此处实测未发撤销分支。 |
| F07 | [TestHedgeProcessBoundaries/claimed](../../backend/tests/integration/dispatch_test.go)、[TestHedgeRecoveryAfterKill/claimed](../../backend/tests/integration/hedge_recovery_test.go) | 取得发送资格后崩溃，按原号查证并升级。无证据时保留占用，重启写出为零。 | 不能靠查空判失败。 |
| F08 | [TestHedgeProcessBoundaries/sent](../../backend/tests/integration/dispatch_test.go)、[TestHedgeRecoveryAfterKill/sent](../../backend/tests/integration/hedge_recovery_test.go) | 写出后杀进程，重启按原号查到迟到成交。写出总数一笔，剩余占用归零。 | 与 F01 复用原号恢复路径。 |
| F09 | [TestFaultsPrimaryCrash](../../backend/tests/integration/faults_restart_test.go)、[TestOrderDisconnectAndLostReply](../../backend/tests/integration/orders_test.go) | 主库中断使未提交客户用量归零。已提交但丢回执时可按号找回。 | 停库与丢响应分开制造。 |
| F10 | [TestFaultsPrimaryCrash](../../backend/tests/integration/faults_restart_test.go)、[TestHedgeReportDisconnect](../../backend/tests/integration/faults_test.go)、[TestHedgeCommitToWire](../../backend/tests/integration/faults_test.go) | 回报写入中断可恢复。原单只发一次，丢失唤醒后仍可从持久记录补扫。 | 进程、主库及回环传输分层验证。 |
| F11 | [TestMarketOutageRequiresNewSession](../../backend/tests/integration/market_test.go)、[TestMarketReconnectAndOldWriterContend](../../backend/tests/integration/market_test.go)、[TestOrderManualSourceRecovery](../../backend/tests/integration/orders_test.go) | 旧会话、过期来源和迟到写入失效。行情恢复不绕过人工停用。 | 实源失联、重连与时钟漂移另测。 |
| F12 | [TestBrokerDisconnectReplay](../../backend/tests/integration/broker_test.go)、[TestLoopbackThrottle](../../backend/tests/integration/cex_fixture_test.go)、[TestHedgeProbeLeaseAndRollback](../../backend/tests/integration/hedge_recovery_test.go) | 回环限频、FIX 断线补报、复核租约与回滚均可重放。 | 真实会话、查询积压和经纪商认证待 C1、C2。 |
| F13 | [TestOrderPricingReplayAndScopes](../../backend/tests/integration/orders_test.go)、[TestOrderMultiQuoteBudget/institution](../../backend/tests/integration/orders_test.go)、[TestOrderMultiQuoteBudget/daily](../../backend/tests/integration/orders_test.go)、[TestIndependentCustomersCompete](../../backend/tests/integration/capacity_test.go)、[TestOrderRollbackAndCapacity](../../backend/tests/integration/orders_test.go) | 同号只记一次，不同号争末档仅一次成功。两户各加 15 争剩余 20，全局日累计从 80 到 95。 | 同档、跨报价、全局日限额分场景核对。 |
| F14 | [TestHedgeSharedStockAndRollback](../../backend/tests/integration/hedges_test.go)、[TestHedgeDuplicateAndReversal](../../backend/tests/integration/hedges_test.go) | 两个标的抢同一库存只分配一次。在途与新目标冲突转核查并告警。 | 在途时翻向处置待 B8 确认。 |
| F15 | [TestHedgeHaltUnderLoad](../../backend/tests/integration/write_gate_test.go)、[TestVenueWindowDrain](../../backend/tests/integration/venue_window_drain_test.go) | 普通单写出中、强制单排队时，双端确认停发。另验限额入库等锁时双端确认，资金占用不变。 | [等锁](./T21-window.md)另跑，第二端空闲，手动同步。跨机时延待 D3。 |
| F16 | [TestHedgeCommitToWire](../../backend/tests/integration/faults_test.go) | 两笔成交合并写出一次，从最早提交下界计至实际写出，丢失唤醒仍能补扫。 | 本机回环。另见 [T44](./T44-local.md) 两组各三轮。 |
| F17 | [TestHedgeResumeRejectsOldQueue](../../backend/tests/integration/write_gate_test.go)、[TestHedgeControlEpoch](../../backend/tests/integration/control_test.go)、[TestHedgeGateRejectsUnverifiedBalance](../../backend/tests/integration/write_gate_test.go) | 发送权变更、旧排队计划或余额未核验均不能沿用旧权限发送。 | 异机切换和完整冷备仍待现场验收。 |

## 会后规则 · S01～12、S14

| 编号 | 复测入口 | 本机核对结果 | 证据边界 |
|---|---|---|---|
| S01 | [TestCapacityWitness](../../backend/tests/integration/capacity_witness_test.go)、[TestNear](../../backend/internal/domain/capacity/policy_test.go) | 79 加 1 可用，79 加 2、80 加 1 及 100 加 1 拒绝。逐单交收后占用从 80 至 1 再至 0，日累计仍为 80。 | 近限与硬上限待 B11。 |
| S02 | [TestCapacityWitness](../../backend/tests/integration/capacity_witness_test.go)、[TestSharedPolicy](../../backend/tests/integration/capacity_test.go) | 相同 50 万已核实预存，四倍可询 120 万，一倍拒绝。评级变化不重复入账。 | 演示倍率，尚缺正式评级。 |
| S03 | [TestCapacityDowngrade](../../backend/tests/integration/capacity_downgrade_test.go)、[TestClientDepositOrder](../../backend/tests/integration/deposit_opening_test.go)、[TestSettlementDepositNotCashTwice](../../backend/tests/integration/settlement_test.go) | 成交先于降级产生 70 万缺口。降级先提交时旧大、小报价均失效。重新询价 50 万，复用明确拒绝的号码成交。另核冻结、抵付及冲回。 | 顺序由两条独立连接控制。 |
| S04 | [TestDualPairDay](../../backend/tests/integration/dual_pair_day_test.go) | BTC 和 ETH 各折 15 USD 争 20，只一笔成功。切模式、跨日仍可取原估值和占用。 | 隔离库推进香港日切。 |
| S05 | [TestSettlementHKDMirror](../../backend/tests/integration/settlement_hkd_test.go)、[TestSettlementHKDTwoReceiptsAndReturn](../../backend/tests/integration/settlement_test.go) | 双向各验 54,670.20 HKD 与 0.10 BTC 分次履约。单侧完成不释放，双侧完成只释放一次。 | B4 释放时点待签。 |
| S06 | [TestSettlementConcurrency](../../backend/tests/integration/settlement_test.go)、[TestSettlementHKDTwoReceiptsAndReturn](../../backend/tests/integration/settlement_test.go)、[TestOpsAllocation](../../backend/tests/integration/ops_finance_test.go)、[TestClientOpeningTradeAndAllocation](../../backend/tests/integration/client_opening_test.go) | 100 跨两单各分 60 仅一次成功。两笔来款争余 40，80 留待分配。退回后重建差额和冻结。另验开户生成的待核销户。 | 银行凭据与退回为合成。 |
| S07 | [TestBandPendingAtExpiry](../../backend/tests/integration/band_pending_test.go)、[TestBandCrashAndExpiry](../../backend/tests/integration/band_restart_test.go) | 20 秒抵消，29 秒停主库，重启仍按原期限。余 0.05 扣在途 0.02，只写出 0.03，完全抵消零新增。 | [受控时钟](./S07-S08.md)只证明先后顺序。此处直接驱动核心，本机自动演示遇未决先暂停新增。实际耗时待 D3。 |
| S08 | [TestBandOverlapAtExpiry](../../backend/tests/integration/band_overlap_test.go)、[TestDueFIFOAndMinimum](../../backend/internal/domain/risk/decision_test.go)、[TestLossAndControls](../../backend/internal/domain/risk/decision_test.go) | 取到期与超带较大值再扣在途，正常写 0.03，止损写 0.11。反向重算，保护价、最小量及停发分支零新增。 | 样例的时限和在途处置待签。 |
| S09 | [TestNewAssetRequiresApproval](../../backend/internal/domain/catalog/catalog_test.go)、[TestStableAdmission](../../backend/tests/integration/stable_settlement_test.go)、[TestStableDollarSettlement](../../backend/tests/integration/stable_settlement_test.go) | 新币缺批准、源、上限或收付支持时拒绝。旧余额计入敞口，USDT 脱锚恢复后零交易腿，双边核销。 | USDC、RLUSD 未作为可交易资产放行。 |
| S10 | [TestConnectedDesk](../../backend/tests/integration/connected_test.go)、[trading.spec.ts](../../web/test/e2e/trading.spec.ts)、[workbench.test.tsx](../../web/packages/trading/test/unit/workbench.test.tsx)、[dealerContextLive.spec.ts](../../web/test/e2e/dealerContextLive.spec.ts) | 点档不发询价或成交。切主体取消旧请求，切换币对清旧价。 | 390、1280 px 各在同一票据切主体再换币对，分验旧请求中止和旧响应读完，均无订单。 |
| S11 | [trading.spec.ts](../../web/test/e2e/trading.spec.ts)、[workbench.test.tsx](../../web/packages/trading/test/unit/workbench.test.tsx)、[dealerLive.spec.ts](../../web/test/e2e/dealerLive.spec.ts)、[dealerContextLive.spec.ts](../../web/test/e2e/dealerContextLive.spec.ts) | 显示 7,009.00 USDT，改量改向清旧价。行情过期禁核价，正式报价过期须重核。改为 70,085 后另确认，页面显示模拟回执 7,008.50。 | 金额列与操作习惯待 B13。 |
| S12 | [TestConnectedCustomerLimit](../../backend/tests/integration/connected_limit_test.go)、[limit.spec.ts](../../web/test/connected/limit.spec.ts)、[TestConnectedCustomer](../../backend/tests/integration/connected_customer_test.go)、[review.test.tsx](../../web/apps/platform/test/unit/review.test.tsx)、[workbench.test.tsx](../../web/packages/trading/test/unit/workbench.test.tsx)、[customer.spec.ts](../../web/test/connected/customer.spec.ts) | 点档一次提交。单测模拟超时查原号，双站联调验证过期禁点。两个标签页争 5,000 USD，后到请求拒绝，客户只见公开原因与请求号。 | 双边核销后的重试另见 X06。 |
| S14 | [TestMarketSessionAndFences](../../backend/tests/integration/market_test.go)、[TestMarketDepthExpiryAndWriteFailure](../../backend/tests/integration/market_test.go)、[TestHedgeCommitToWire](../../backend/tests/integration/faults_test.go) | 旧代、倒序、快照写失败均无法用旧源。丢首次唤醒按库补扫，合并后仅写一次。 | 断流、数据库故障与通知丢失分验。 |

## 工程检查 · X01～11

| 编号 | 复测入口 | 本机核对结果 | 证据边界 |
|---|---|---|---|
| X01 | [check_go.sh](../../scripts/check_go.sh)、[contracts.py](../../scripts/contracts.py)、[package.json](../../web/package.json) | 手写源清单、覆盖、缺包与缺分支反例、生成差异及锁版构建。 | 工程结果不等于业务签收。 |
| X02 | [probe_go.py](../../scripts/probe_go.py)、[guards.test.mjs](../../web/scripts/guards.test.mjs)、[TestBitstampContract](../../backend/tests/integration/bitstamp_test.go) | 反向依赖、未登记文件被拒。第二家适配器复用现货场景。 | 场所真实联调另验。 |
| X03 | [TestSharedContract](../../backend/internal/adapters/wire/trading_test.go)、[trading.test.ts](../../web/packages/contracts/test/unit/trading.test.ts)、[TestStrictInput](../../backend/internal/domain/amount/decimal_test.go) | 双端 JSON 对照。保留文本精度、零余量、空数组，拒绝日元小数、数字金额、未知及重复键。 | 限当前契约样例。 |
| X04 | [TestOrderDisconnectAndLostReply](../../backend/tests/integration/orders_test.go)、[TestBudgetCrossDay](../../backend/tests/integration/capacity_test.go)、[TestCashIdentityAndCorrections](../../backend/tests/integration/funding_test.go) | 断连回滚、丢回执重放、跨日额度及并发冲正唯一。 | 单机 PG 故障注入。云端主备另验。 |
| X05 | [TestTwoBookChoice](../../backend/tests/integration/two_book_choice_test.go)、[TestChooseFinalCustomerPrice](../../backend/internal/domain/pricing/price_test.go)、[TestLevelDepthAndSpreads](../../backend/internal/domain/pricing/price_test.go)、[TestSpecifiedSizeAndCaps](../../backend/internal/domain/pricing/price_test.go) | 按最终对客价选择，买 100.11、卖 99.80。配置换版后旧报价仍按原依据成交。 | 合成盘口，真实参数待签。 |
| X06 | [TestConnectedCustomerLimit](../../backend/tests/integration/connected_limit_test.go)、[limit.spec.ts](../../web/test/connected/limit.spec.ts)、[TestOrderPricingReplayAndScopes](../../backend/tests/integration/orders_test.go)、[TestConnectedCustomer](../../backend/tests/integration/connected_customer_test.go)、[customer.spec.ts](../../web/test/connected/customer.spec.ts) | 限额拒绝未占报价，核销后换新报价沿用被拒号码成功。旧参数重放仍返回原回执并记一次差异。另核用尽后重放首笔不回退用量。 | [客户限额与重试](./S12-X06.md)，按香港业务日核累计。 |
| X07 | [TestLedgerIncome](../../backend/tests/integration/ledger_income_test.go)、[TestVenueWindowHalt](../../backend/tests/integration/ledger_income_test.go)、[TestCashIdentityAndCorrections](../../backend/tests/integration/funding_test.go)、[TestLedgerAccountsAndCurrencyTrial](../../backend/tests/integration/ledger_test.go) | 毛利 14、费用 2.80、净额 11.20 USDT。跨币抵销不算配平。对冲后逐币配平，客户仍待交收。共享预算后停发不释放原占用。 | [发送与扣减](./T21-window.md)，正式科目和费用待 B6。 |
| X08 | [TestReconMatchingAndNotes](../../backend/tests/integration/recon_test.go)、[TestReconAllDiscrepancies](../../backend/tests/integration/recon_test.go)、[TestReconAcknowledgedBeforeFill](../../backend/tests/integration/recon_test.go)、[TestReconFXAcknowledgedBeforeFill](../../backend/tests/integration/recon_fx_ack_test.go)、[TestLifecycleLateFillAndRecon](../../backend/tests/integration/lifecycle_funds_test.go)、[local_demo.py](../../scripts/local_demo.py) | 核 RECON-01～08 和交收。现货、外汇按原号区分受理和实成。同一交易四个截点复核迟到全成。另验定时三批。 | 银行及真实外部账单、连续观察分开签收。 |
| X09 | [run_t44.py](../../scripts/run_t44.py)、[TestPressureManagedReplay](../../backend/tests/integration/pressure_test.go)、[TestHedgeHaltUnderLoad](../../backend/tests/integration/write_gate_test.go) | 受管 00035 与历史回放在本机各测三轮，逐笔核对停发、写出、中断恢复和账务。 | C4 目标、D3 环境和真实网络未核定。 |
| X10 | [TestConnectedDesk](../../backend/tests/integration/connected_test.go)、[TestIdentityLifecycle](../../backend/tests/integration/identity_test.go)、[TestBrowserSessionTLS](../../backend/tests/integration/browser_test.go) | 角色与入口、撤权、租约轮换、拒绝与日志脱敏。 | 生产内网、密钥治理与独立评估另验。 |
| X11 | [check_connected.sh](../../scripts/check_connected.sh)、[platformLive.spec.ts](../../web/test/e2e/platformLive.spec.ts)、[session.spec.ts](../../web/test/e2e/session.spec.ts) | 双站角色、键盘、切主体、改价及核查。多尺寸用正式构建及受控响应。 | 不替代真机矩阵及客户试用。 |

## 独立模拟 · LOCAL.V01～12

每行先核同一编号的内存模拟与 HTTP 回环，两套各 12 个子例。其余链接用于补验，可能使用不同账户和数值。以 V03 为例，可在隔离库运行 `go test -v -count=1 -race -tags=integration -run '^TestSpotContract$/(simulator|loopback)/^V03$' ./tests/integration`，命令工作目录为 `backend/`。

| 编号 | 复测入口 | 本机核对结果 | 证据边界 |
|---|---|---|---|
| LOCAL.V01 | [TestSpotContract/simulator/V01](../../backend/tests/integration/venue_contract_test.go)、[TestSpotContract/loopback/V01](../../backend/tests/integration/venue_contract_test.go) | 先持久化原号和发送状态，再次领取冲突。限价买入 0.1，仅写一次。 | 回环核对 LIMIT、IOC。 |
| LOCAL.V02 | [TestSpotContract/simulator/V02](../../backend/tests/integration/venue_contract_test.go)、[TestSpotContract/loopback/V02](../../backend/tests/integration/venue_contract_test.go)、[TestBinanceCommission](../../backend/tests/integration/binance_fees_test.go) | 按原号查询订单和成交，核成交号、数量、价格、时间及零 USDT 手续费。 | 非零手续费另测。 |
| LOCAL.V03 | [TestSpotContract/simulator/V03](../../backend/tests/integration/venue_contract_test.go)、[TestSpotContract/loopback/V03](../../backend/tests/integration/venue_contract_test.go)、[TestHedgeTerminalBeforeDetails](../../backend/tests/integration/hedge_reports_test.go) | 成交 0.04，撤余 0.06，明细核齐才释放。对冲子例另用 0.08 和 0.12。 | 真实 IOC 撤余时序另验。 |
| LOCAL.V04 | [TestSpotContract/simulator/V04](../../backend/tests/integration/venue_contract_test.go)、[TestSpotContract/loopback/V04](../../backend/tests/integration/venue_contract_test.go)、[TestDirectDecline](../../backend/tests/integration/direct_decline_test.go) | 明确拒绝且零成交才释放。伪造、迟到或保存失败不释放。 | 真实拒绝代码另验。 |
| LOCAL.V05 | [TestSpotContract/simulator/V05](../../backend/tests/integration/venue_contract_test.go)、[TestSpotContract/loopback/V05](../../backend/tests/integration/venue_contract_test.go)、[TestOrderGrid](../../backend/internal/app/spot/route_test.go)、[TestRefuseUnsafeOrUnavailable](../../backend/internal/app/hedge/plan_test.go) | 步长、最低金额、精度、方向和保护价在发送前核对。 | 使用固定规格。 |
| LOCAL.V06 | [TestSpotContract/simulator/V06](../../backend/tests/integration/venue_contract_test.go)、[TestSpotContract/loopback/V06](../../backend/tests/integration/venue_contract_test.go)、[TestBinanceCommission](../../backend/tests/integration/binance_fees_test.go) | 3,000 可用加 4,200 冻结不能满足 7,000 的要求。BNB 费不足时拒绝。另核未批费用币。 | 余额为样例，经纪商另验。 |
| LOCAL.V07 | [TestSpotContract/simulator/V07](../../backend/tests/integration/venue_contract_test.go)、[TestSpotContract/loopback/V07](../../backend/tests/integration/venue_contract_test.go)、[TestVenueWindowWire](../../backend/tests/integration/venue_window_wire_test.go)、[TestVenueWindowTrial](../../backend/tests/integration/venue_window_trial_test.go)、[TestVenueWindowBurst](../../backend/tests/integration/venue_window_burst_test.go)、[TestVenueWindowCrash](../../backend/tests/integration/venue_window_restart_test.go) | 请求数与权重按出口共享，委托数与最小间隔按 UID 计算。16 条连接、两个出口、96 次数据库票据申请，4 个新单与 2 次查证获准。核 429 退避、418 停发、重启保留未决票据。 | [共享限额](./T21-window.md)使用模拟网关。真实限频、积压恢复另验。 |
| LOCAL.V08 | [TestSpotContract/simulator/V08](../../backend/tests/integration/venue_contract_test.go)、[TestSpotContract/loopback/V08](../../backend/tests/integration/venue_contract_test.go)、[TestMarketDepthExpiryAndWriteFailure](../../backend/tests/integration/market_test.go)、[TestMarketLoopbackPersistence](../../backend/tests/integration/market_socket_test.go) | 过期、深度不足和增量帧剔除，健康备选独立，新代完整快照可恢复。 | 增量缺口重建属后续阶段。 |
| LOCAL.V09 | [TestSpotContract/simulator/V09](../../backend/tests/integration/venue_contract_test.go)、[TestSpotContract/loopback/V09](../../backend/tests/integration/venue_contract_test.go)、[TestMarketSessionAndFences](../../backend/tests/integration/market_test.go) | 停用、时段结束、缺历史时重连不取价或发送，旧会话不复活。 | 外部维护时段与人工记录另验。 |
| LOCAL.V10 | [TestSpotContract/simulator/V10](../../backend/tests/integration/venue_contract_test.go)、[TestSpotContract/loopback/V10](../../backend/tests/integration/venue_contract_test.go)、[TestHedgeRecoveryAfterKill](../../backend/tests/integration/hedge_recovery_test.go) | 丢回执保留原号和占用，重复确认只记一次，连续查空升级。 | 同机进程故障与受控传输。 |
| LOCAL.V11 | [TestSpotContract/simulator/V11](../../backend/tests/integration/venue_contract_test.go)、[TestSpotContract/loopback/V11](../../backend/tests/integration/venue_contract_test.go)、[TestHedgeReportOrderAndFees](../../backend/tests/integration/hedge_reports_test.go)、[TestBinanceCommission](../../backend/tests/integration/binance_fees_test.go) | 重复成交不重记，异账户同号可保留。同键变价报 `ErrConflict`，对冲回报改费另验 `FILL_CONFLICT`。 | 唯一范围待场所确认。 |
| LOCAL.V12 | [TestSpotContract/simulator/V12](../../backend/tests/integration/venue_contract_test.go)、[TestSpotContract/loopback/V12](../../backend/tests/integration/venue_contract_test.go)、[TestBinanceCommission](../../backend/tests/integration/binance_fees_test.go) | 零费用场景断连后补齐 0.04 和 0.06，余额 10.1 BTC、993,000 USDT，冻结归零。另测 0.1 BTC 一笔成交，扣 0.0001 BTC 后余额 10.0999 BTC。 | 费用与缺历史分验，独立场所账单未取。 |

## 并发时先核业务结果

对 [bb3caba](https://github.com/ckanner/lp-mm/commit/bb3caba170ed9619e572f4655791dc4a4e856dc5) 另用 3 个种子各起一套 PG19，按不同顺序跑同一组 16 个顶层用例，开启 Go 竞态检测。三次顺序互异，各 16 个均通过，无跳过。48 次执行仍是 16 个用例。测试包含最后一笔额度的争用、不同客户争用、回滚和降级、发送及回执并发、场所限额、转账冲回、入账导入、对账登记、身份预算和导出。

其中[出口竞争](./T21-window.md)每次用 16 条连接在两个出口分六轮竞争。96 次数据库申请中，4 次获准发新单，2 次获准查原号。该用例只验证额度裁决。网络写出、1 秒上界与故障恢复各用[独立样本](./T44-local.md)。

```sh
set -eu
export GOMAXPROCS=2
export CASE_RE='^(TestLastCapacityUnderContention|TestIndependentCustomersCompete|TestOrderRollbackAndCapacity|TestCapacityDowngrade|TestHedgeConcurrentSend|TestHedgeConcurrentReceipts|TestVenueWindowConcurrent|TestVenueWindowBurst|TestVenueWindowHalt|TestVenueWindowDrain|TestVenueWindowIndependentLimits|TestOpsAcceptanceConcurrentTransferReversal|TestOpsAcceptanceConcurrentChainImport|TestReconBoardConcurrentRegistration|TestIdentityConcurrentBudget|TestFinanceConsoleConcurrentExport)$'
for seed in 21 44 63
do
  LPMM_CASE_SEED="$seed" sh scripts/with_pg19.sh sh -c \
    'cd backend && go test -race -v -count=1 -tags=integration -shuffle="$LPMM_CASE_SEED" -run "$CASE_RE" -timeout=4m ./tests/integration'
done
```

## 在干净目录复跑

从同一提交重新检出。按 [T02](./T02.md) 固定工具与浏览器版本，按 [T03](./T03.md)、[T04～T06](./T04-T06.md) 和[当前 CI](../../.github/workflows/quality.yml) 安装指定版本的 `protoc`、`hz`、`protoc-gen-go` 与 `sqlc`。按 [T43](./T43-local.md) 指定独立的 PostgreSQL 19.0 二进制目录。不要连接已在用的数据库。组内按顺序执行，失败先保留完整报告，重跑使用新目录。

```sh
set -eu
(cd web && pnpm install --frozen-lockfile --strict-peer-dependencies && pnpm exec playwright install chromium)
node --test tests/*.test.mjs
python3 -B tests/check_tracker.py
python3 -B -m unittest discover -s tests
python3 -B scripts/contracts.py
python3 -B scripts/operations.py
python3 -B scripts/sqlc_check.py
python3 -B scripts/verify_release_gate.py
sh scripts/check_go.sh
(cd web && pnpm run check && pnpm run test:loopback && pnpm audit --prod --audit-level high && pnpm run e2e)
python3 -B scripts/probe_trade.py --jobs 2
sh scripts/with_pg19.sh sh scripts/check_connected.sh
sh scripts/with_pg19.sh sh scripts/check_postgres.sh
```

- [场所与故障](./G1.md)另跑 T25、回环预检及[独立重启](./pgrestart.md)。[压力复跑](./T44-local.md)单独占用测试机，先预热，再分别保留受管和历史两次输出。数据库和浏览器的运行环境、覆盖报告、样例及审查凭据分开存放。
- 双站构建和浏览器作业不要在相同目录并发执行。独立进程还要按[收付](./T43-materials.md)、[自动对冲](./T43-auto.md)、[共享限额](./T21-window.md)及[本机观察](./T43-local.md)核对停发、恢复和账务，不能只数浏览器通过数。
- 核分母与测试入口时，在仓库根目录运行 `python3 -B -m unittest discover -s tests -p test_local_evidence.py`。[索引测试](../../tests/test_local_evidence.py)依据两种批次的清单核对 81 项来源、文件、Go 入口和场所子项。另用漏行、重复、编号错位、两次链接同一实现四个反例验证拦截。该检查不判断断言质量或签署状态。
