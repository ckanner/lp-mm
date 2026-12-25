# 行情与汇率真实来源：设计与切分

任务依据是委托方要求「行情、汇率、币价、余额一律取真实来源或测试网，不写死、不用假数据」。本文只写设计，执行结果在末尾按组补记。基线 `7e7e979`。

## 1. 现状与目标

| 项 | 现状 | 目标 |
|---|---|---|
| BTC/USDT 盘口 | `worker` 不带 `--market` 时每 5 秒写入固定 70000 的盘口，来源为空，平台显示「本地模拟」 | 必须显式指定真实来源或测试网，空值拒绝启动。来源为空或 `local` 的盘口一律不可读 |
| USDT/USD | 观察价写死为 1，直接以 USDT 结算的币对不查脱锚 | 三家公开盘口实测，缺失、过期、互差或偏离时停报停成 |
| BTC 美元标记、单笔换算 | 写死 70000 与 1（B 组） | 真实盘口乘真实 USDT/USD |
| 库存、余额、费率 | 无真实账户也每 5 秒续期（C 组） | 无账户即未知，只看盘不成交 |

## 2. A 组设计

1. **启动**：`worker`、`serve` 只接受 `multi`、`binance`、`bitstamp`、`kraken`，`worker` 另可用 `testnet`。
2. **测试盘口**：固定盘口从 Go 源码删除，由测试编排在链接时注入（`-X`），只有带 `simulation` 标签且注入过的测试程序接受 `--market synthetic` 与 `--local-demo`。发布程序不带标签，不含模拟场所，做法与检查见[§11](#11-模拟场所移出发布程序)。
3. **来源校验**：读盘口的 SQL 与解码器只认 `binance`、`bitstamp`、`kraken`、`testnet`（另有由已登记 FIX 会话写入的 `fix`），去掉「无来源不查 5 秒时效」的放宽。前端契约与深度面板去掉 `local`。
4. **USDT/USD 来源**：Kraken `USDTUSD`、Bitstamp `usdtusd`、Coinbase `USDT-USD`，沿用 4 秒超时、429 退避与时间核对。**请求预算按域名计算**，BTC/USDT 与 USDT/USD 共用：Kraken 按来源 IP 计数，合计每秒最多 1 次，两路轮流，各约 2 秒一次。Bitstamp 合计每秒最多 2 次，Coinbase 每秒最多 1 次，单个币对都不超过每秒 1 次。任一路收到 429，或 Kraken 以 200 加 `error` 返回限频（`EAPI:Rate limit exceeded`、`EGeneral:Too many requests`、`EGeneral:Temporary lockout`、`EService:Throttled`，冒号后带空格的写法同样识别），该域名的两路同时停到 `Retry-After`，没有给出时停 1 分钟，已在排队的请求也不再发出。Coinbase 有最多 2 秒的边缘缓存，因此按应答自带的成像时刻计时，不按收到时刻续期。Bitstamp 盘口没有变动时会重复同一影像，按「无新观察」处理，不断开也不续期，满 4 秒才算过期。时间倒退的影像仍按异常断开。币安现货没有该币对，不用 USDC/USDT 代替。
5. **合成规则**：只取 4 秒内的来源。超过 3 秒的样本，只有在没有更新的来源时才用于定价，避免一家变慢就缩短整个汇率的有效期，但仍参与互差检查。各来源买卖中价互差超过 50 bps 时视为不可用。对外给出最低买价与最高卖价，两端都要在允许区间内（取不利一侧）。观察时刻取参与来源中最早的一个，自该时刻起 5 秒失效。没有可用来源时盘口照常发布但不带汇率，平台能看深度，不能报价和成交，不回退为 1。
6. **存储**：汇率随 BTC/USDT 盘口写入同一行 `market_books.levels` 的 `Peg`，与盘口同一事务、同一代次。**不需要迁移**，已有库可直接使用。旧程序遇到新字段会拒绝读取，三个进程须一起升级。
7. **脱锚检查**：`Product.check` 对直接以稳定币结算的币对同样要求区间。币对未配置 `Lower`、`Upper` 时用默认 0.995～1.005（方案 08 的 ±50 bps，**待甲方回签**）。报价、下单、手工改价和提交前的租约复核都用数据库时钟重查时效与区间，已发出的旧报价同样不能成交。报价证据记录买价、卖价、来源、时间与版本，以及**当时采用的上下限**，五项缺一不可。对账先用当时产品版本配置的上下限，因此证据误写成更宽的区间也能查出。产品没有配置时用证据内的上下限，以后收紧默认值不会改判历史订单。证据缺少任一项即报差异，没有后备值。

## 3. 受影响的测试

- Go 单测与集成测试发布的盘口补上显式来源。直接结算币对的观察值补上价格。
- `check_services`、`check_receipts`、`check_review`、`check_rollback`、负载脚本与一次性演示改用带注入的二进制，成交金额等断言不变。
- 深度面板的浏览器与组件用例把 `local` 换成真实来源名，并新增拒绝 `local` 的用例。

## 4. 出网要求（供首尔部署会话使用）

| 进程 | 域名（均为 443） | 参数 |
|---|---|---|
| `worker --market multi` | `data-stream.binance.vision`、`www.bitstamp.net`、`api.kraken.com`、`api.exchange.coinbase.com` | 无账号、无密钥 |
| `worker --market testnet` | `stream.testnet.binance.vision`、`testnet.binance.vision`，另加后三个域名供 USDT/USD | `--testnet-file` |
| `platform`、`ops`、`wallet` | 不需要 | 无 |

## 5. 切分

- **A（本次）**：上述内容，附带规则与文档修订。
- **B**：BTC 美元标记改为盘口乘 USDT/USD，敞口、名义额、浮盈、单笔上限统一换算。空头用卖价、多头用买价。授信占用的汇率写入订单事实，释放、重放与对账用原值。
- **C**：无真实账户时库存未知，只看盘，返回专用错误码。测试网用真实余额与费率，0.001 只作上限。去掉合成凭据、地址、期初余额与「合成盘口」名称。

## 6. B、C 组改动清单

数据库不做兼容，首尔直接建新库，seed 与 worker 都用 `--market testnet --testnet-file`。不新增迁移。

**B 组：币价标记与授信折算**

1. 美元标记改为 `risk.Mark{多头价, 空头价, 来源, 版本, 时刻}`，由已租用盘口的最优价乘同一行的 USDT/USD 得出。多头用买价乘买价，空头用卖价乘卖价。盘口或汇率任一过期即没有标记，报价和下单停止。
2. `Limit.USDPerBase` 与 `Mark.Ceiling`（80000、200000）删除。单笔上限按「空头标记 ×（1 + 缓冲）× 最大数量档」核对，缓冲 `Mark.BufferBPS` 随批准文件导入，默认 500 bps，**待甲方回签**。没有实时价格时，拒绝改数量档与单笔上限，其余参数仍可修改。
3. 非美元计价的策略不再携带汇率。占用按下单当时的 USDT/USD 卖价折算，汇率、来源、版本与时段写入该单的额度决定。释放与重放只用原占用额。对账按固化汇率重算一次，缺失或不符即报差异。
4. 风险视图的未实现损益与敞口改用实时盘口。没有价格时返回空值，页面显示不可用。清算、回款与对账不读标记。
5. `USDT/USD` 持仓用真实汇率计入组合敞口。三处自动对冲跳过该币对，风险视图标明「不自动对冲，待兑换功能处理」。不实现兑换。
6. 删除 A 组的历史回退：`legacyLower`、`legacyUpper`、单价观察值、可省略的证据字段。双边价、来源、版本和上下限改为必填。

**C 组：库存、测试网与种子**

7. 新增错误码 `INVENTORY_UNKNOWN`（422）。没有场所账户或余额过期时，报价与下单返回该码，页面给出中英文原因。只有带注入的测试二进制才续期合成余额。
8. 测试网模式：
   - 期初余额、手续费率取自 seed 时的真实查询，0.001 只作上限。实际费率高于已批费率时停止刷新库存和对冲，等人工核对。
   - 批准期、授信期取授权文件的到期时间。
   - 单笔、持仓上限与数量档改用测试网小额档。敞口超过授权文件的单笔金额时分批对冲。
9. 常驻 seed 删除两份合成凭据、合成地址、合成期初余额与「合成盘口」名称。测试编排随盘口一起在链接时注入，发布扫描逐项拦截。公开行情模式只开账户，不过账。

**错误码与契约**：机构端错误码不在 proto 内，改 `wire`、契约样例与前端解码表。钱包契约与生成物不变。

## 7. 外汇参考价

ECB 每日参考汇率每个工作日约 16:00（欧洲中部时间）公布一次，只供参考，**不得作为可成交报价**，也不得用于脱锚判断。可用于跨币种的展示换算与人工核对。建议接口只返回 `{pair, rate, asOf, source:"ECB"}`，按工作日加一天过期，与 `market_books` 分开存放，类型上不能传入报价。法币成交仍等 D5 确认的经纪商 FIX 行情。

## 8. A 组结果

> 本节是 A 组当时的记录。其中的历史回退值与遗留三项已由 [B、C 组](#9-bc-组结果)取代。

2026-12-24 完成 A 组代码与单测，同日按评审返工，结果见[评审处理](#评审处理)。**返工后的数据库集成、浏览器和全量变异待 CI**。

### 与设计的差别

- 注入开关有两个，盘口正文在 `bootstrap`，来源名 `market.SyntheticOrigin` 在 `domain/market`，后者供本地 FIX 回放和读写校验共用。缺任一个都视为未注入。两者现在只存在于测试程序，发布程序中来源名是空常量，见[§11](#11-模拟场所移出发布程序)。
- 价格梯的来源一栏改为显示实际来源，不再固定显示内部通道名。
- 汇率要求「4 秒内的样本」参与合成，对外有效期按最早样本起 5 秒，因此失联后最迟 5 秒停成。

### 反例

| 规则 | 用例 | 登记变异 |
|---|---|---|
| 空来源不能启动 | `TestExplicitMarketSource`、`TestSyntheticBook` | 4 |
| `local`、空或未知来源的盘口不能写入或读取 | `TestMarketOrigin`、前端 `marketDepth` 两份 | 4 |
| 三源全断、单源过期、互差超 50 bps | `TestPegSelection`、`TestPegDisagreement`、`TestPegWatch` | 16 |
| 汇率缺失时撤掉观察值，时刻取较早者 | `TestPegObservation`、`TestPegValidity`、`TestMarketPeg` | 9 |
| 直接结算币对偏离即停，两端都查 | `TestSpotAndStableRoutes`、`TestDeskMarketLease` | 5 |
| 三家报文、缓存与竞价状态 | `TestPublicPeg`、`TestCoinbaseCache`、`TestCoinbaseWire` | 6 |
| 同一域名合计限频，任一路被限频则两路都停 | `TestPublicHostBudget`、`TestPublicHostPause` | 7 |
| Bitstamp 重复影像不断开不续期，倒退即断开，满 4 秒过期 | `TestBitstampRepeat` | 4 |
| 报价证据可还原，回放来源不冒充公开源 | `TestReconciliationRebuild`、`TestReadinessRequiresFreshAuthority` | 2 |
| 默认区间收紧后，历史订单对账仍一致。产品自有区间优先于证据 | `TestReconciliationRebuild` | 6 |
| 报价、阶梯、改价和成交在提交前汇率过期、偏离或来源不明 | `TestPegLease`（真实数据库） | 6，本机未执行 |
| 发布包不得带合成盘口 | `test_fixed_book_is_never_released` | Python 用例，无变异框架 |

Go 新增 63 条，总数 1478。数据库新增 6 条，合入 main 后总数 1000。

### 执行记录

| 命令 | 结果 |
|---|---|
| 改动的 7 个 Go 包 `go test -coverprofile` | 通过，语句均 100% |
| `go test ./internal/...`、`go vet`（含 `integration pgrestart connected` 标签） | 通过 |
| 本次新增的 63 条 Go 变异 | 最终写法逐条检出 |
| `node --test tests/*.test.mjs`、`python3 -B -m unittest discover -s tests`、`tests/check_tracker.py` | 26 项、542 项通过，清单一致 |
| 深度面板与契约单测、`pnpm run typecheck`、`pnpm run lint` | 通过 |
| 用真实二进制打包 | 普通构建可打包，带注入的构建被拒绝 |
| 三家 USDT/USD 公开接口只读核对 | 应答结构与解析一致，中价约 0.9989 |

**本机未执行**：数据库集成与重启测试（只做了编译和 `vet`）、6 条数据库变异、全量变异、整体覆盖率门禁、`check_services`、`check_receipts`、`check_review`、`check_rollback`、浏览器、镜像和负载。新 worker 没有连真实行情跑过完整链路。

### 评审处理

| 评审意见 | 处理 |
|---|---|
| CI：`TestPegWatch` 数据竞争 | 测试替身的计数加锁，`-race` 复跑通过 |
| CI：`TestFXAuthorityAndAtomicity` | 直接发布的 FIX 盘口补上来源，仍断言 `LP035` |
| CI：`TestOrderLinkGenerationAndEmergencyStop` | 先断言换代次后旧报价被拒且没有落单，再重新询价成交 |
| Kraken 两路合计可能超过每秒 1 次 | 改为按域名的共用预算与退避 |
| 收紧默认区间会改判历史订单 | 上下限写进报价证据。当时旧证据用固定历史值，B 组已删除 |
| Bitstamp 重复影像被当成错误断开 | 视为无新观察，按成像时刻自然过期 |
| `TestPegLease` 缺阶梯与改价 | 两者都补了断源、过期、低于下限、高于上限四种拒绝和恢复后的成功 |
| CI：`connected` 的并发盘口用例漏改 | 改用带域名预算的测试来源，本机带 `integration` 标签复跑通过 |
| 单源盘口更新慢时汇率间歇停报 | 有更新的来源时，超过 3 秒的样本不用于定价，仍参与互差检查 |
| Kraken 限频提示带空格时识别不到 | 两种写法都识别 |
| 证据区间误写过宽时对账查不出 | 产品自有区间优先于证据 |

返工前的提交 `f833730` 在 CI 上已通过 `TestPegLease` 的询价与成交部分，阶梯和改价部分是新增，等下一轮 CI。返工只在本机跑了改动的 3 个包（语句均 100%）、`vet` 和相关变异。

### 遗留

1. **BTC 美元标记仍是固定 70000**，敞口、名义额和单笔上限在 B 组完成前与市价有偏差。库存仍每 5 秒续期、测试网费率仍为 0.001，属 C 组。
2. 首尔作业文件和其检查脚本的 worker 参数还没有 `--market multi`，换镜像前必须补上，并放行[所列域名](../../deploy/README.md#行情来源与出网)。
3. 真实行情下手工操作的成交额不再是 `3503.5`，内置合成凭据核销不了，手工收付演示要等 C 组。

### 待裁定，当前按保守做法

| 事项 | 当前做法 | 依据 |
|---|---|---|
| 脱锚阈值 | ±50 bps，买卖两端都须在内 | 方案 08 §4.5 |
| 来源互差阈值 | 50 bps，超过即全部不可用 | 与脱锚阈值取同值，无签认 |
| 可用来源的最少家数 | 1 家即可报价 | 任务要求「取可用且未过期者」。改为至少 2 家更稳，但更易停报 |
| 测试网是否也查真实 USDT/USD | 查 | 测试网没有该币对的可信价格 |
| 汇率中断的提示 | 沿用无报价与行情不可用，不新增健康项 | 健康与指标契约条数固定 |

## 9. B、C 组结果

2026-12-24 完成，分支 `feat/real-bc`，未推送。B 组到 `3f98c20` 为止可单独成 PR。没有新增迁移，占用汇率字段直接改在未部署的 `00037`。

### 最终口径

| 项 | 做法 |
|---|---|
| 币价标记 | 已租用盘口最优价乘同一行的 USDT/USD。多头取两个买价，空头取两个卖价。任一过期即没有标记，停止报价和下单。对冲在预留和领取时各用数据库时钟再核一次汇率期限。**预留时**过期不产生外单，敞口留到下一轮再算。**领取时**过期，本单不发送，下一轮撤回预留，敞口保留，按当时持仓换新编号重算 |
| 持仓带与美元上限 | 持仓带按批准时的数量记录。现价使其超过美元上限时，本次决策把它收紧到上限以内并告警，减仓对冲照常。放宽持仓带时，按当前卖价加批准缓冲核对一次，没有现价即拒绝。外汇等没有缓冲的币对按现价本身核对，持仓带为 0 不必核对。调低美元上限属于收紧，有无现价都放行，超出时回执带 `notice=BAND_TIGHTENED`，页面提示持仓带将被收紧。整份导入只核对比在用批准更宽的持仓带，因此续期、开通法币和紧急收紧不受行情影响。是否放宽以当前在用值为准：手工收窄后再恢复原值也按放宽处理，无现价时会被拒。首次导入和新增币对早于行情，没有现价时放行 |
| 预留后价格小幅变动 | 美元上限折成的持仓带随价格变动，领取时的应减数量可能比预留时略小。原单仍为减仓、数量不超过当前净仓扣除其他未决外单时照发，超出即拒绝。限价、费用上限、持仓版本和配置版本仍逐项核对。风控模式也须与预留时相同，例如止损在领取前解除，原全量减仓单不发送，下一轮撤回预留，按解除后的目标换新编号重算 |
| 授信占用 | 下单时按 USDT/USD 卖价折算，汇率、来源、版本与时段随订单固化。释放和重放只用原占用额，对账按固化值重算，缺失即报差异 |
| 风险视图 | 浮盈与敞口只按当前盘口估值，缺价时显示不可用。`USDT/USD` 持仓计入敞口，标明不自动对冲 |
| 场所库存 | 两种资产都有未过期的真实余额才可报价。否则返回 `INVENTORY_UNKNOWN`（422），页面给出中英文原因，盘口照常显示 |
| 测试网 | 期初余额、费率、期限取自真实账户与授权文件，存入 `keys.json`。单笔外单不超过授权金额，超出部分分批对冲 |
| 初始化 | 测试网写真实期初，不写收款方与凭据。公开行情只开空账户，不过账，因此只能看盘。合成余额、收款地址、两份凭据和「合成盘口」名称都由测试编排在链接时注入 |

**各模式能做什么**

| `--market` | 场所账户 | 看盘 | 报价、成交 | 对冲 |
|---|---|---|---|---|
| `testnet`，`allowOrders=true` | 币安现货测试网 | 可 | 可 | 可 |
| `testnet`，`allowOrders=false` | 币安现货测试网 | 可 | 都拒绝，`NO_QUOTE`（422） | 只做预检并核查原单，不发委托 |
| `multi`、`binance`、`bitstamp`、`kraken` | 无 | 可 | 拒绝，`INVENTORY_UNKNOWN` | 无 |
| `synthetic`，仅带 `simulation` 标签且注入过的测试程序 | 注入 | 可 | 可 | 仅演练 |

### 反例

| 规则 | 用例 |
|---|---|
| 多空取价方向反、任一过期仍有标记 | `TestMarkSides`、`TestBookMarkDirections`、`TestLiveControlWindow` |
| 证据或固化汇率缺一项仍算一致 | `TestReconciliationRebuild`，服务演练 `rehearse_recon.py` 逐字段核对 |
| 额度决定与对账切片存了同一个错误的汇率来源、汇率或时段，两边互相一致 | 服务演练 `rehearse_recon.py` 的 `check_rate`，`test_a_rate_that_agrees_with_itself_must_still_be_the_expected_one` |
| 占用、释放误用新汇率 | `TestCounterRate`、`TestQuoteRejectionFacts`，真实数据库用例待 CI |
| `USDT/USD` 持仓使报价失败，或被自动对冲 | `TestConversionPosition`、`TestAllLegControlsBeforePortfolio` |
| 缺价仍给出浮盈与敞口 | `TestFrameValuation`、`TestDollarWarnings` |
| 无账户仍可成交、库存过期仍续期 | `TestInventoryUnknown`、`TestPersistentRefresh`、`unknown_inventory` |
| 费率、期限、单笔上限写死 | `TestTestnetSnapshotTerms`、`TestRuntimeTestnetTerms`、`TestTestnetInitialWallet`、`TestTestnetWorker` |
| 超额敞口整笔发出，第二批未知时重发或释放 | `TestOrderCapSplitsExposure`、`split`、`split_sell` |
| 盘口有效而汇率已过期仍预留或领取 | `TestTestnetFailClosed` 的 `expired-range`、`late-expired`，`TestHedgeReservationFailures`、`TestAcquireHedgeBoundary` |
| 币价上涨使持仓带超过美元上限，减仓随之停止 | `TestBandWithinDollarLimit`、`TestRiskBandAboveDollarLimit`、`TestSignedBandLimit`、`TestBoardBandLimit` |
| 外汇限额没有缓冲而整份导入失败，续期或紧急收紧等行情 | `TestBoardImportAgainstApproved`、`TestFXLimits`，`TestFiatLegs`、`TestPairSetup` |
| 调低美元上限被拒，或放行后没有提示 | `TestBoardBandLimit`、`TestFXLimits`，前端「调低美元上限的回执」 |
| 价格小幅回落后原单被撤回，或原单超过净仓仍发出 | `TestRecheckAfterSmallMove`、`TestHedgeClaimAfterSmallMove` |
| 止损解除后，预留时的全量减仓单仍发出 | `TestRecheckNeedsSameMode`、`TestHedgeStopLiftedBeforeClaim`（多空两向，含解除与领取并发） |
| 在途查单晚于人工终态返回，使单人即可确认，或同量非终态被当作重复 | `TestReportAfterTheEnd`、`TestHedgeResumeProbeInFlight`、`TestHedgeResumeSecondReviewer` |
| 终态后的迟到成交漏记、重复记、单人放行，或改用较小数量恢复 | `TestReportAfterTheEnd`、`TestHedgeResumeLateFills`，前端「终态之后的凭据成交更多时可以补记」「补记数量不得超过原单未成交数量」 |
| 直接被拒的原单后来查到成交，丢掉较大数量后按较小数量入账 | `TestReportAfterTheEnd`、`TestHedgeRefusedThenFilled` |
| 终态后又称未终结，系统不再查单，或查回终态后仍不关闭 | `TestHedgeResumeLooksAgain`、`TestHedgeResumeProbeInFlight`，前端「未确认的外单说明系统会再查」 |
| 终态外单缺状态行而放行，新增时冒充已确认 | `TestHedgeEndingRestore`、`TestStartRestoresHedgeEndings`、`TestHedgeEndingGuards` |
| 反复撤回而不告警、不停止，或发出后、无需对冲后仍不恢复，或新旧法人没有上限 | `TestEndedHedgeAlert`、`TestHedgeStall`、`TestHedgeEndingUpgrade` |
| 直接改库冒充确认，用旧回执或别单回执确认 | `TestHedgeEndingGuards`、`TestHedgeResumeOtherOrder` |
| 放行检查逐张读历史外单 | `TestHedgeResumeLongHistory` |
| 真实兑换持仓不计入敞口，或被自动对冲 | `TestWalletConvertDesk` |
| 注入之外仍写收款方、凭据或余额 | `TestPersistentSeedWithoutMaterials`、`public_seed` |
| 发布包或程序源码带合成材料 | `test_fixed_book_is_never_released`、`test_materials_stay_out_of_the_program` |

本分支增加 Go 反例 105 条、数据库反例 9 条，合入 main 后总数为 Go 1624 条、路由 11 条、数据库 751 条、迁移 367 条。顶层测试增加 19 个：Go 单测侧 15 个，数据库集成 4 个，另在 `TestSpotTestnetPostgres` 下增加 `unknown_inventory`、`public_seed`、`split`、`split_sell` 四个必验子例。

### 执行记录

| 命令 | 结果 |
|---|---|
| `go test ./...`、`go vet`（含 `integration pgrestart connected` 标签） | 通过。各次改动的包语句覆盖均 100% |
| 新增的 Go 变异 | 在各次提交时逐条运行，全部检出 |
| 新增的 9 条数据库变异 | 在一次性 PG19 容器内手工逐条注入，全部检出 |
| 受影响的 104 个数据库集成用例，`TestSpotTestnetPostgres` 全部 12 个子例 | 通过 |
| 从空库顺序执行 43 个迁移，逐个降级后再次升级 | 每步降级后的结构与升级前一致，两次升级结果相同 |
| `node --test tests/*.test.mjs`、`python3 -B -m unittest discover -s tests`、`tests/check_tracker.py` | 26 项、555 项通过，清单一致 |
| 前端 `pnpm run typecheck`、`pnpm run lint`、`pnpm run unit` | 通过，四项覆盖均 100% |
| 真实编译两种二进制后扫描 | 普通构建不含任何合成材料，带注入的构建四个标记全部命中 |

**未执行，待 CI 或首尔环境**：完整数据库套件、全量变异、整体覆盖率门禁、`check_services` 等服务演练、浏览器、镜像、负载。**没有连接真实币安测试网**，测试网结果来自本地替身，首尔首次初始化、报价、成交、对冲和对账仍须实测。

**服务演练（2026-12-24）**：`check_connected.sh` 与 `ci_materials.sh` 的 14 步在本机一次性 PG19 与 Chrome 上逐步执行，全部通过，Linux 与固定版本 Chromium 的结果以 CI 为准。演练用的合成汇率卖价为 1.0001，3,503.5 USDT 的应收因此占用 3,503.86 USD。查账脚本与浏览器断言原先把占用当成 USDT 金额，已改为折算值，应收、应付与分录金额不变。对账见证另核对随单固化的汇率：币种、1.0001 的卖价和来源 `lpmm-fixture` 都须等于演练的固定值，成交时间须落在汇率有效期内。汇率的版本号只核对额度决定与对账切片一致，不核对固定值。演练在换过端口的临时副本中进行，仓库内的端口没有改。

**评审修正（2026-12-24）**：外汇限额导入、领取时小幅变价、调低美元上限三项，在一次性 PG19 上连同受影响的 273 个集成用例、10 个进程恢复用例和 12 个测试网子例全部通过。撤回从未发送的预留时有告警日志。

### 待业务确认

以下各项按暂定值执行，业务可随时改。

| 事项 | 当前做法，均「待业务确认」 |
|---|---|
| 单笔上限的价格缓冲 | 500 bps |
| 测试网规模 | 单笔 500 USD、敞口 5000 USD、总持仓 10000 USD、日亏 250 USD、持仓 0.05 BTC，数量档 0.0002、0.0005、0.001 BTC。客户授信仍为 200000 USD |
| 公开行情模式的批准期 | 1 年。测试网取授权文件期限，到期须换新授权并重建库 |
| USDT/USD 缺失时 | 报价、成交和自动对冲都停 |
| 实际费率高于已批费率 | 停止刷新库存和对冲。已有余额最长 60 秒后过期，期间仍可报价 |
| 币安测试网重置余额 | 账本与钱包不符，任务停止，换新授权与新库 |
| 风险计量币 | 只支持 USD |
| 系统查得的终态 | 由一名负责人确认即可。有过人工回报的原单须另一人确认 |
| 从未发送的撤回 | 不停止业务。同一币对连续 5 次，或从第一次起满 2 分钟，告警并停止报价和下单，发出或无需对冲后清零。上限由迁移写入，累计笔数另有只增不减的指标 |

### 已知限制

1. **外单撤余、未成交或被拒后，报价与对冲停止，等运营人员确认。** 确认入口在运营台外单核查页，规则见[复核后恢复](./T64-terminal.md)。查无、超时或明细不齐时不能确认，要等查回终态。确定从未发送的撤回不需要确认，但连续撤回有上限。场所误报了更大的成交量时不能改小，须另走更正。外汇经纪商外单不在确认范围，列入 D5 前置条件。**测试网与真实通道还没有核验凭据的导入入口**，只能靠系统查回终态。须人工了结的冲突会一直停止，不会误放行。该入口是开放真实通道的前置条件，列入 C1。
2. 每次对冲在查回原单前暂停报价，通常约 5 秒。
3. 常驻服务没有真实法币行情，法币币对不可用，等 D5。
4. **钱包兑换的 `USDT/USD` 持仓计入组合敞口，又不自动对冲，积累后会占满机构客户共用的组合上限，机构报价随之停止。** 目前没有对外开放兑换，不会发生。由 `OC13`、`OC14` 承接，开放前必须具备其一：独立的兑换持仓额度，或明确的换汇处置流程。两种做法都要有接近上限的告警。

### 可删但未动的旧兼容（00036 及以前）

按约定只列出，不改。

| 位置 | 内容 |
|---|---|
| `00010`、`00015` | 仅供 G0 阶段外单使用的未发送状态，以及升级时对在途承诺的保护 |
| `00027` 第 82、124 行 | 旧场所账户核对和向后兼容的过账触发器 |
| `00030` 第 7 行、`00036` 第 224 行 | 从旧表回填风险账与批次合计，新库中不影响任何行 |
| `00032`、`00033`、`00034` | 旧分录的唯一对手分录识别、旧凭据编号的占位、旧对账口径的对照列 |
| `policy_runtime.go` 第 20 行 | `profile` 为空时的旧策略路径 |
| `policyboard/profile.go` 第 60 行 | `SourceAfter` 可省略，以及 `policy_board.sql` 中的对应分支 |
| `reconboard/board.go` 第 170 行、`operations/accounts.go` 第 87 行 | 旧的仅凭证说明与旧回执缺字段的读取分支 |

## 10. 测试网盘口、重连与健康信号（2026-12-24）

### 现象与原因

首尔以 `testnet`、`allowOrders=false` 运行，询价总是 `NO_QUOTE`，两层原因互相独立：

1. **授权为只读。** `allowOrders=false` 时盘口不带下单期限，报价和成交一律拒绝，这是[既定口径](#最终口径)。盘口再稳定也不会有报价，要按[首尔说明](../../deploy/seoul/README.md)第 19、20 条打开下单权限。
2. **盘口频繁过期。** 测试网成交稀少，盘口不变时 `btcusdt@depth5` 不推送，实测两次推送约隔 3～4 秒，而 4 秒没有新消息即判为过期。断开后的等待每次翻倍到 15 秒，恢复正常也不回到起点，加上等下一次推送，约 25～30 秒才重新有盘口。

### 官方依据

出处为 [WebSocket 行情](https://developers.binance.com/docs/binance-spot-api-docs/testnet/web-socket-streams)和 [REST](https://developers.binance.com/en/docs/products/spot/testnet/rest-api)两页，2026-12-24 查阅，原文对应官方仓库 `binance-spot-api-docs` 的提交 `0bdd70b`。

| 事项 | 官方说法 |
|---|---|
| 部分深度流 | 每 1000 ms 或 100 ms 推送前 5、10、20 档。**没有说明盘口不变时是否推送**，因此不能把静默当成「没有变化」 |
| 连接 | 服务器每 20 秒发 ping，一分钟内没有 pong 即断开。单条连接最长 24 小时。每个 IP 每 5 分钟最多 300 次连接 |
| `GET /api/v3/depth` | 返回 `lastUpdateId` 与档位，1～100 档权重 5。官方维护本地盘口的步骤就是拿它与深度流的编号比较 |
| 限流 | 按 IP 计。超限返回 429，继续请求返回 418 并封禁 2 分钟至 3 天，`Retry-After` 给出等待秒数 |

### 做法

| 项 | 规则 |
|---|---|
| 确认 | 距上次有效应答满 1.2 秒时取一次 REST 快照，连接刚建立时立即取。编号相同且档位相同，以**请求发出时刻**作为新的观测时间。编号更大则更新盘口 |
| 不算依据 | 请求失败、超过 2 秒、日期不符、带缓存标记、内容不合规、编号更小。这些都不续期，满 4 秒照旧断开，停报停成。ping 只维持连接，不续期 |
| 矛盾 | 编号相同而档位不同，或推送编号倒退，立即断开重建 |
| 跨连接 | 最近发布的编号跨重连保留。新连接的首份盘口编号更小，或编号相同而档位不同，都不发布、不续期，满 4 秒照旧断开再连。编号追上后立即恢复 |
| 编号倒退 | 同一进程内，小于已发布编号的盘口一律不发布、不续期，不论持续多久、是否仍在增长，编号追上上次发布的值后自然恢复。**追上不等于盘口是当前市场**：推送中断且快照服务器持续落后时，恢复的仍是旧盘口，编号本身看不出来，须人工核对价格。测试网约每月清空一次，之后编号从头开始，与落后的服务器无法区分，所以**不自动采用**：重置同时清空余额与委托，这一批次已不能继续，须按下文「测试网重置」人工处理。首次出现时记一条警告，写明已发布与收到的编号、两种可能与处理办法，之后最多每 5 分钟一条 |
| 乱序 | 推送与快照按编号取新，晚到的旧编号丢弃，观测时间只增不减。重复推送不续期 |
| 写库序号 | 确认时交易所编号不变而主库要求序号递增，所以测试网改用本代内的递增序号，与 `multi` 相同。`market_heads.sequence_no` 不再等于交易所编号 |
| 重连 | 首次等待 0.25～0.5 秒，连续失败逐次翻倍，上限 15 秒，每次随机减去至多一半。一次连接维持满 10 秒后重新从头计。只用于测试网，`multi` 和单一公开来源不变 |
| 出网 | 仍是 `testnet.binance.vision` 与 `stream.testnet.binance.vision`，名单不变。快照不带密钥，复用一条连接 |

### 测试网重置

日志持续出现「测试网盘口编号倒退」且 `LPMarketUnavailable` 不消失，先核对测试网公告与测试账户的委托、余额。确认已重置后**停发、换新批次的授权文件、以新库重建**，步骤见[首尔说明](../../deploy/seoul/README.md#建新库与换版)，旧库留待核查。落后的服务器通常会自行追上。恢复报价后核对盘口是否为当前价，不一致即停发。

**进程重启不记得编号**，重启后的首份盘口直接采用，所以重置后重启的 worker 会发布新编号的盘口。余下的保护来自账户核对，2026-12-24 对照代码与用例的结论如下：

| 重启后的情形 | 结果 | 依据 |
|---|---|---|
| 余额与账本有任何差异 | 首轮报错退出，不打印 `LPMM_WORKER_READY`。运行中同样每 5 秒核对一次，不符即退出 | `testnet_hedge.go` 的 `step` 每轮调用 `checkVenueLedger`，BTC 与 USDT 须逐字相等。`TestTestnetResetRestart`、`TestTestnetFailClosed/mismatch` |
| 有未决外单 | **会就绪，但不核对余额**，也不发新委托。原单已随重置消失，查不到就一直未决。库存不再刷新，最长 1 分钟后停止报价 | `step` 在有未决外单时提前返回。`TestTestnetResetRestart` |
| 实际费率高于授权 | 会就绪，不核对余额，不刷新库存，不对冲，最长 1 分钟后停止报价 | `step` 在核对账本之前返回。`TestTestnetWorker` |
| 有从未发送的预留 | 首轮只撤回预留就返回，会就绪，不核对余额，也不发新委托。约 5 秒后的下一轮核对余额，不符即退出 | `step` 在处理预留后返回 |
| 余额恰与账本相同，例如该批次从未成交 | 会就绪并照常报价。账本与账户一致，没有错账 | 同第一行 |

因此「重置后余额不符即不就绪」只在没有未决外单、没有从未发送的预留、费率未超授权时成立，不能只凭就绪标志判断没有重置。

**裁定（2026-12-24）**：有未决外单时未核对余额即打印就绪，目前安全，不改。报价与成交都要求没有未决外单，此时不会成交。`LPMM_WORKER_READY` 只说明进程已就绪，**不说明账户已核对**。接实盘前须拆成「进程就绪」与「账户已核对」两个信号，列入 [C1](../01-甲方资料与确认清单.md#3-对应场所联调前准备测试条件)。

### 权重核算

全部请求出自同一个 IP，共用一份额度。429 或 418 之后，盘口快照、账户、预检、下单与查单都停到 `Retry-After` 给出的时刻。停顿期间：

- **worker 不退出，也不请求。** 账户轮次一发现停顿就关闭当前行情，盘口、报价与成交同时停止，不等余额的 1 分钟有效期用完。停顿结束后自动重新打开。盘口快照先遇到限流时，由下一次账户轮次发现，最迟 5 秒。
- **没有就绪的 worker 不会就绪。** 首轮账户核对遇到停顿不算完成，重来一次，成功后才打印 `LPMM_WORKER_READY`。
- **重启后继续等。** 截止时刻存入主库 `lpmm_runtime_signals` 的 `testnet-pause` 行，只增不减，新进程先读再请求。运营台的停机指令在等待期间照常确认。
- **没有给出可用时长时停 10 分钟。** `Retry-After` 缺失、不合规或超过 3 天（官方最长封禁）时记一条警告，按 10 分钟处理，同样写库，到时自动恢复。再被拒绝就再停 10 分钟。
- **库中的截止时刻超过 72 小时时不采用。** worker 不会写出这样的值，只可能是时钟错误或人工改动。此时停报停成并等待，记一条错误日志，写明重启不能解除，须先核对节点时钟，再删除 `testnet-pause` 行。删除后 1 秒内自动继续。
- **看得见。** 采集项 `lpmm_testnet_paused_until` 是截止时刻（Unix 秒），没有停顿时为 0。停顿满 10 秒告警 `LPTestnetPaused`，写明「测试网限流停顿至」何时，与 `LPMarketUnavailable` 同时出现。截止时刻超过 72 小时改为另一条严重告警 `LPTestnetPauseInvalid`，写明不会自动继续、须人工处理。运营台的系统健康页不显示截止时刻。

停顿之外的失败仍按原样退出。**以下情形不记得停顿**：`seed` 是一次性命令，不读也不写该行。收到 429 后到写库前（账户轮次为 5 秒一次，开启下单时 0.25 秒）进程异常终止。节点换了出口地址时旧停顿仍然有效。维护者可先删除该行，**再重启 worker**：进程内也记着同一截止时刻，只删行不会提前继续。

| 请求 | 单次权重 | 频率上限 | 每分钟权重 |
|---|---:|---|---:|
| 盘口快照 | 5 | 间隔至少 1 秒，跨重连有效。完全静默时约 50 次 | 250，上限 300 |
| 账户快照：时间 1、账户 20、规则 20、费率 20 | 61 | 每 5 秒一次 | 732 |
| 对冲：`order/test` 20、下单 1 | 21 | 每 5 秒至多一笔 | 252 |
| 合计 | | | **静默且无对冲 982，最坏 1284** |

**只读授权下，每次重连都重做一次账户快照 61 与双向预检 40**，不是一次性。连接每次恰好维持 10 秒就断时最坏约 1600，夹杂几次立即断开时理论上约 2600（不计应答耗时）。开启下单后重连不做预检，只重做快照。核查一次原单连同账户与成交约 34，按 5 秒至 1 分钟退避，期间账户快照暂停，因此合计不会更高。**测试网的每分钟权重上限在文档中没有数字**，只由 `exchangeInfo` 的 `rateLimits` 给出。2026-12-24 在首尔节点实测为每分钟 6000，正常最坏约占 21%，持续重连约占 27%，理论极端约占 43%。上限可能调整，低于 2600 时要先放慢账户快照。

### 健康信号

- `binance-market` 在测试网下表示现货测试网盘口，`lpmm_market_up{venue="binance"}` 随之有效，`LPMarketUnavailable` 不再常响。`bitstamp`、`kraken` 两路仍为 0，它们在测试网只供 USDT/USD 汇率。
- `binance-trade` 只记最近一次成功的账户快照、预检、查单或查成交，15 秒后过期显示「检测超时」。从未成功时保持未接入。失败的请求和公开盘口都不算。查单退避期间也会显示超时。
- 「系统健康」在测试网库上改用「币安现货测试网行情」「币安现货测试网交易接口」，后者在线时注明「接口已响应，不代表已允许下单」。未使用的来源注明不影响报价或对冲。

### 小额与不填数量

权限打开、盘口有效时，按初始数量档 0.0002、0.0005、0.001 BTC，用 1.001 BTC、9955.82 USDT 的余额在一次性 PG19 上验证，买卖两侧结果相同：

| 询价 | 结果 |
|---|---|
| 0.001 BTC | 报出三档 |
| 不填数量 | 报出三档 |
| 0.0003 BTC | 报出四档，含所填数量 |
| 0.0011 BTC | `NO_QUOTE`，超过最大一档 |

`maxUSDT=100` 不影响询价，只把对冲拆成多笔。盘口前五档合计不足某一档数量时，该档不报。**单笔最多 0.001 BTC 是初始值，待业务确认。**

### 反例与未验证范围

| 规则 | 用例 |
|---|---|
| 静默两分钟持续可用，请求次数受限，回复 pong | `TestTestnetQuietBook` |
| 十一种无效应答都不续期，4 秒后停 | `TestTestnetDepthOutage` |
| 推送与快照乱序、同号矛盾 | `TestTestnetDepthOrder`、`TestTestnetDepthMerge`、`TestTestnetDepthFaults` |
| 请求间隔跨重连、429 与 418 共用停顿 | `TestTestnetDepthAllowance` |
| 跨连接不发布更小的编号，静止或仍在增长的落后服务器都不采用，追上后恢复，日志限频 | `TestTestnetDepthBehind`、`TestTestnetPastLimits` |
| 重启后余额不符不就绪，有未决外单时不释放、不补发、不刷新库存 | `TestTestnetResetRestart` |
| 停顿期间不退出、不请求、不续余额、不就绪，其他失败照常退出 | `TestTestnetPauseRunning`、`TestTestnetPauseBeforeOrder`、`TestTestnetPauseLimits`、`TestTestnetPauseReady` |
| 停顿存库、重启后继续等、只增不减、时长不明时停 10 分钟、库中超过 72 小时单独报错并在删除后继续，等待时仍确认停机 | `TestTestnetPausedUntil`、`TestTestnetPauseWait`、`TestRiskWakeJob`，真实 PG19 上为 `TestSignalStorage` |
| 停顿的采集与告警，结束后为 0 | `tests/test_metrics.py`、`rules.test.yml`，真实 PG19 上为 `check_review.py` |
| 重连退避、上限、抖动、恢复，`multi` 不变 | `TestTestnetReconnect` |
| 信号与文案 | `TestTestnetMarketSignal`、`TestTestnetTradeSignal`、`TestTestnetWorkerSignals`、`TestTestnetSensors` |

新增 Go 反例 85 条。停顿截止时刻只增不减由 SQL 条件保证，登记的反例清单不含该处，`TestSignalStorage` 覆盖，去掉条件后实跑失败。**没有连接真实测试网**：开发机访问 `testnet.binance.vision` 返回 451，没有绕行。首尔节点已实测 REST 应答的 `Date` 为当时时刻、没有 `Age`、缓存标记为未命中，额度为每分钟 6000。连续运行一小时的盘口时效仍须在首尔节点核对。限流停顿与编号倒退只用模拟应答验证，没有在真实测试网上触发。

## 11. 模拟场所移出发布程序

此前 `simvenue` 与一次性演示的代码仍编译进 `lpmm`，只靠链接时注入才能启用。现在正式构建不含这些代码。

### 做法

- 构建标签 `simulation` 区分两种程序。**不带标签就是发布版**，漏写标签只会得到不能模拟的程序，不会把模拟场所带进发布。
- 只供模拟的代码放进带标签的文件。`bootstrap/release.go` 为发布版提供同名接缝，一律拒绝或不做事。`domain/market/origin_release.go` 把合成来源名定为空常量，链接时也改不了，存储层因此不认任何合成盘口。
- 发布版收到 `--local-demo`、`--market synthetic` 时退出码为 1，提示「本程序不含模拟场所，拒绝启动」。
- `scripts/local_demo.py`、`scripts/services.py`、`scripts/compare_orders.py` 构建带标签的测试程序。依赖模拟场所的演练照旧执行，没有跳过。
- 集成测试（`-tags=integration`）中的 `bootstrap` 用发布版接缝，另有带两个标签的 vet 与 lint。

### 怎样证明

| 检查 | 位置 | 反例 |
|---|---|---|
| 发布版源码不得导入 `simvenue` | `scripts/go_quality.py` 按两种构建分别核对导入与源码清单 | `probe_go.py`、`test_channel_ports.py` |
| 发布包：依赖图、构建信息、函数名、固定数据标记四项都查 | `deploy/release.py` 的 `graph`、`settings`、`program` | `test_staging_release.py` |
| 镜像：打包前对后端程序执行同一检查 | `deploy/docker/images.py` | `test_staging_docker.py` |
| 首尔步骤演练：用同样参数构建并检查 | `deploy/seoul/check_steps.py` | 用的是同一个 `program`，反例见上两行 |
| 真实构建带标签、带注入、重新导入的程序，逐个确认被拒 | `scripts/probe_release.py`，由 `check_go.sh` 执行 | 脚本自身即反例 |
| 发布版每个接缝有单测和变异，变异在发布版中运行 | `release_test.go`、`origin_release_test.go`、`mutate_go.py` | `test_go_targets.py` 核对接缝与变异逐一对应 |

构建信息用白名单：出现 `-tags` 等未登记的参数就拒绝。它与函数名、依赖图互相独立，固定数据标记改名后仍会失败。`-trimpath` 会让 Go 省略构建信息中的 `-ldflags`，但发布版里已没有可供 `-X` 写入的变量，注入不起作用，`probe_release.py` 已核对。手工核对用 `python3 -B deploy/release.py program <lpmm>`。

### 发布版真实启动的进程

| 进程 | 就绪依据 | 在哪里执行 |
|---|---|---|
| `platform`、`ops` | `/healthz`、`/ops/healthz` 返回 200，并完成登录、查单与重启查证 | `check_services.py` 的分机部署一段 |
| `wallet`、`wallet-documents` | `/wallet/healthz` 返回 200，注册、附件上传与检测走通 | `check_services.py` |
| `migrate`、`seed` | 退出 0，核对写入 | `check_steps.py` |
| `worker --market testnet` | 输出 `LPMM_WORKER_READY` | `check_steps.py`，币安测试网由容器内的受控应答代替，网络为 internal，不访问外网 |

没有覆盖 `onboard`、`rekey`、收款子命令和 `worker --market multi`。`check_services.py` 的常驻一段需要模拟盘口，其中的 `worker`、`seed`、`platform` 仍用测试程序。

### 发布程序中其余固定值

已移出：合成盘口、合成来源名、合成余额与收款方、演示成交与凭据、模拟下单与对账、对冲演练。用 `go tool nm` 与 `strings` 核对，`simvenue`、`simkit`、`inboxmem`、`porttest`、`ReplaySource` 和 `lpmm-fixture` 均为 0 处。

没有查到写死的行情、汇率或余额。以下几项仍在，未改：

| 内容 | 位置 | 性质与建议 |
|---|---|---|
| 单笔、敞口、持仓、亏损上限，数量档与每日额度 | `local_seed.go` 的 `demoSizes`、`testnetSizes` 等 | 配置上限，不是价格。没有真实账户的模式也写入 `demoSizes`，但不能成交。待甲方回签后改由审批导入 |
| 锚定汇率 1，区间 0.99～1.01，批准缓冲 500 bps，加点 10、30 bps，授信 200000 | `local_seed.go` | 审批参数，不用作行情。报价仍取真实 USDT/USD，过期或偏离即停。待甲方回签 |
| 批准凭据名 `local-demo-only`、`demo-` 前缀，账户别名 `alpha`、`demo` | `local_seed.go`、`testnet_hedge.go`、`cex/testnet_orders.go` | 只是名称，但会写入测试网数据库，容易误读。改名牵涉测试网原单编号与授权核对，应单独做 |
| 回环行情与路由回放 `cex/replay.go`、`fx/replay.go`、`bootstrap/routing.go` | 源码仍在发布包的 Go 包内 | 没有入口调用，链接器已去掉，只连回环地址。集成测试大量使用，移到测试目录属大项，应单独做 |
