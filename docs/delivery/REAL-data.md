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
2. **测试盘口**：固定盘口从 Go 源码删除，由测试编排在链接时注入（`-X`，与现有一次性演示的 `localRoot` 相同），只有注入过的二进制接受 `--market synthetic` 与 `--local-demo`。没有用构建标签，因为 `go_quality.py` 要求全部源码都进入默认构建与覆盖率。`deploy/release.py` 逐个扫描发布二进制，带注入内容即失败。
3. **来源校验**：读盘口的 SQL 与解码器只认 `binance`、`bitstamp`、`kraken`、`testnet`（另有由已登记 FIX 会话写入的 `fix`），去掉「无来源不查 5 秒时效」的放宽。前端契约与深度面板去掉 `local`。
4. **USDT/USD 来源**：Kraken `USDTUSD`、Bitstamp `usdtusd`、Coinbase `USDT-USD`，沿用 4 秒超时、429 退避与时间核对。**请求预算按域名计算**，BTC/USDT 与 USDT/USD 共用：Kraken 按来源 IP 计数，合计每秒最多 1 次，两路轮流，各约 2 秒一次。Bitstamp 合计每秒最多 2 次，Coinbase 每秒最多 1 次，单个币对都不超过每秒 1 次。任一路收到 429，或 Kraken 以 200 加 `error` 返回限频（`EAPI:Rate limit exceeded`、`EGeneral:Too many requests`、`EGeneral:Temporary lockout`、`EService:Throttled`，冒号后带空格的写法同样识别），该域名的两路同时停到 `Retry-After`，没有给出时停 1 分钟，已在排队的请求也不再发出。Coinbase 有最多 2 秒的边缘缓存，因此按应答自带的成像时刻计时，不按收到时刻续期。Bitstamp 盘口没有变动时会重复同一影像，按「无新观察」处理，不断开也不续期，满 4 秒才算过期。时间倒退的影像仍按异常断开。币安现货没有该币对，不用 USDC/USDT 代替。
5. **合成规则**：只取 4 秒内的来源。超过 3 秒的样本，只有在没有更新的来源时才用于定价，避免一家变慢就缩短整个汇率的有效期，但仍参与互差检查。各来源买卖中价互差超过 50 bps 时视为不可用。对外给出最低买价与最高卖价，两端都要在允许区间内（取不利一侧）。观察时刻取参与来源中最早的一个，自该时刻起 5 秒失效。没有可用来源时盘口照常发布但不带汇率，平台能看深度，不能报价和成交，不回退为 1。
6. **存储**：汇率随 BTC/USDT 盘口写入同一行 `market_books.levels` 的 `Peg`，与盘口同一事务、同一代次。**不需要迁移**，已有库可直接使用。旧程序遇到新字段会拒绝读取，三个进程须一起升级。
7. **脱锚检查**：`Product.check` 对直接以稳定币结算的币对同样要求区间。币对未配置 `Lower`、`Upper` 时用默认 0.995～1.005（方案 08 的 ±50 bps，**待甲方回签**）。报价、下单、手工改价和提交前的租约复核都用数据库时钟重查时效与区间，已发出的旧报价同样不能成交。报价证据记录买价、卖价、来源、时间与版本，以及**当时采用的上下限**。对账先用当时产品版本配置的上下限，因此证据误写成更宽的区间也能查出。产品没有配置时用证据内的上下限，以后收紧默认值不会改判历史订单。两者都没有时用固定的历史值 0.995～1.005，该常量与现行默认值分开，不随之修改。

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

## 6. 已有库的切换（C 组，未执行）

| 方案 | 做法 | 代价 |
|---|---|---|
| 新库（推荐） | 停三个进程，保留旧库只读，新目录执行 `migrate` 与去掉合成数据的 `seed` | 测试账号要重建，旧成交只在旧库查 |
| 追加冲正 | 对合成期初、合成收付逐笔冲正，保留全部历史 | 冲正本身仍引用合成凭据，旧成交与占用要先结清，容易漏 |

现有首尔库只有合成业务，没有真实资金事实，因此推荐新库。

## 7. 外汇参考价

ECB 每日参考汇率每个工作日约 16:00（欧洲中部时间）公布一次，只供参考，**不得作为可成交报价**，也不得用于脱锚判断。可用于跨币种的展示换算与人工核对。建议接口只返回 `{pair, rate, asOf, source:"ECB"}`，按工作日加一天过期，与 `market_books` 分开存放，类型上不能传入报价。法币成交仍等 D5 确认的经纪商 FIX 行情。

## 8. A 组结果

2026-12-24 完成 A 组代码与单测，同日按评审返工，结果见[评审处理](#评审处理)。**返工后的数据库集成、浏览器和全量变异待 CI**。

### 与设计的差别

- 注入开关有两个，盘口正文在 `bootstrap`，来源名 `market.SyntheticOrigin` 在 `domain/market`，后者供本地 FIX 回放和读写校验共用。缺任一个都视为未注入。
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
| 收紧默认区间会改判历史订单 | 上下限写进报价证据，旧证据用固定历史值 |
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
