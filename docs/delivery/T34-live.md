# T08、T34、T43、T64 · 币安盘口和现货测试网

[执行记录](../MASTER.md#7-当前执行记录) · [回环基线](T34-T64.md) · [测试网授权](C1.md) · [共享限额](T21-window.md)

本轮只接 BTC/USDT。公开行情已在本机联网验证。已完成[测试网单笔联调](T64-trial.md)，正式签收仍待 C1、B14 和独立取证。三个阶段均无需真实资金。

| 启动命令 | 行情来源 | 点确认后的结果 |
|---|---|---|
| `mise run dev` | [三家公开盘口择一](./T36-T65-live.md) | 写本机 PostgreSQL，无外部委托 |
| `mise run dev:binance` | [币安公开现货行情](https://developers.binance.com/docs/binance-spot-api-docs/faqs/market_data_only) | 沿用日常本机库和测试资产，无账户请求和外部委托 |
| `mise run dev:testnet` 且 `allowOrders=false` | 币安现货测试网 | 独立库，买卖各做订单预检，拒绝新客户成交，保留原单核查能力 |
| 同上且 `allowOrders=true` | 币安现货测试网 | 仅限另行授权的独占批次，允许客户成交后按净敞口发虚拟 IOC 限价委托 |

## 1　看实时盘口，做一笔本机交易

按[本机部署](../../deploy/README.md)准备依赖。三种服务共用端口，先在原服务终端按 Ctrl-C，等它退出。无需清库。终端一保持运行。

```sh
mise run dev:binance
```

终端二打开系统默认浏览器，仅在本人终端查看测试登录信息。

```sh
mise run dev:browser platform
mise run dev:accounts
mise run dev:password dealer
mise run dev:otp dealer
```

1. 用交易员身份展开「BTC/USDT 订单簿」，核对来源为「币安公开行情」、买卖各五档、接收时间随新帧变化。刷新参考盘，核对按量核价。展开时页面约每秒查一次 `GET /v1/trader/depth`，隐藏页面或收起后暂停，读取失败隐藏旧值并重试。
2. 退出并改用 `customer` 角色的密码和新口令。客户只看自己的可成交报价。选择买入并输入数量，核对价格和总额，在有效期内只确认一次。在成交记录中查原单，与回执比对。客户价按量、点差、舍入和风控生成，不能直接拿屏幕上的卖一当作承诺价。
3. 断线、过期或切换来源时重新询价。确认后若回执不明，先查原单，禁止因超时另起一笔。

worker 从 `data-stream.binance.vision:443` 订阅 `btcusdt@depth5` 的完整五档快照，无需补增量。检查来源、档位、数量、价序和更新编号。以本机接收时刻计时，4 秒读超时断流，5 秒新鲜度和主库租约共同限制使用。断线后按 1～15 秒退避重建行情连接，每次重新取得单写权并更新代次，不回退合成价。成交复核来源，禁止把公开价带入模拟或测试网。客户额度、资产和风控参数沿用本地测试配置。

## 2　先验证测试网权限和规则

需要可合法访问[币安现货测试网](https://developers.binance.com/docs/binance-spot-api-docs/testnet/general-info)的联调环境、独立测试网 HMAC 凭据、UID、有效期、批次和单笔上限。仅开读取及现货交易，关闭 BNB 折扣，准备均有可用余额且无冻结的虚拟 BTC 和 USDT。账户不能另作交易。不要发送或提交密钥。

由账户方在仓库外的私有目录放置授权文件。下面是不能直接运行的字段示意，替换所有占位值。UID 为正整数，批次为 1～32 位字母、数字、下划线或短横线。文件必须属于运行用户、权限 `0600`、是单链接普通文件。

```json
{
  "environment": "BINANCE_SPOT_TESTNET",
  "apiKey": "<测试网专用>",
  "apiSecret": "<测试网专用>",
  "uid": 0,
  "batch": "<独占批次>",
  "expiresAt": "<RFC3339>",
  "maxUSDT": "<单笔正十进制金额>",
  "allowOrders": false
}
```

在两个终端选同一个全新数据目录，第二个终端用该目录执行浏览器和登录命令。仅启动终端需要指定文件路径。新目录使用独立站点证书，先核对再决定是否信任。

```sh
export LPMM_DEV_ROOT="$HOME/.lpmm-spot-testnet-batch1"
export LPMM_TESTNET_FILE="$HOME/.config/lpmm/spot-testnet.json"
mise run dev:testnet
```

独立进程部署沿用[启动参数](../../deploy/README.md)。公开行情只给 `worker` 增加 `--market binance`。测试网仅给 `seed` 和 `worker` 增加 `--market testnet --testnet-file "$LPMM_TESTNET_FILE"`，API 和前端不配置密钥。首次以账户余额建期初，绑定 UID 与批次，费率取账户实际值，批准期取授权文件的 `expiresAt`，到期后须换新授权并重建库。后续按账核验，不用场所快照覆盖账本。禁止复用日常库。测试网重置后停发、保留旧库待核查，换新批次与新目录。

测试网固定使用 `stream.testnet.binance.vision` 和 `https://testnet.binance.vision`。盘口不变时没有推送，由 REST 快照确认，规则与权重见[测试网盘口](REAL-data.md#10-测试网盘口重连与健康信号2026-12-24)。核对服务器时钟、账户、币对规则、费率与余额，支持收款币扣费且费率上限为 0.1%，也支持经双重校验的测试网零费率账户。按步长及最低名义金额检查双向 [`/api/v3/order/test`](https://developers.binance.com/en/docs/products/spot/testnet/rest-api)，没有撮合。权限、时钟或余额不符时先排查，勿换生产地址。

## 3　验证成交、对冲、恢复与对账

本项目涉及商业交付。继续使用外部测试网前，先核对[测试网条款第 17 条](https://www.binance.com/en/about-legal/terms-testnets)，确认许可或另行取得获准的机构测试环境。未获明确许可时使用本机模拟。

仅在授权后将同一批次的 `allowOrders` 调为 `true` 并重启。确认交易员看到「币安现货测试网」。`maxUSDT` 限制单笔外部委托，不能代替累计预算或客户限额。最小量预检通过不代表客户试单能对冲。`maxUSDT` 还须够一笔最小名义额的委托，否则对冲发不出去。测试网数量档为 0.0002、0.0005、0.001 BTC，敞口超过 `maxUSDT` 时分批发出，每笔都不超过授权金额。实际费率高于初始化时的费率即停止刷新库存和对冲。逐笔观察，未完成核对前不继续操作。

- 客户成交写入本机测试网专库。[成交唤醒](T43-T64-ready.md)通知 worker 检查到期敞口，热快照下另有 250 ms 兜底扫描，库存和恢复仍按 5 秒周期核查。先抵消反向风险。未达到策略触发条件可能没有外单。对冲意图绑定 UID、批次、持仓版本和恢复轮次。
- 事务内预占，事务外按原委托预检，再核实时行情、库存、停发状态与单写权。仅获准一次发送。回执未明时保持占用，重启也只按原编号查单。用 REST 订单和 `myTrades` 核对成交与费用，再逐币核对 BTC、USDT 余额。未决、撤余或拒绝时停止新交易，查到终态后由运营人员[确认恢复](T64-terminal.md)。未发送的预占被撤回后，下一轮按当时持仓换新编号重算。
- 卖出按收款币计费。若买一上涨，按相同费率计算的费用可能超过已批绝对金额。发单前拒绝超限，发单后收到超限成交回报则保留占用、转人工核查 `FEE_LIMIT`。不得自动加大上限或补单。
- 现场按 [C1](C1.md) 留存脱敏的客户单、外单、原号查询、成交、费用、双币余额和停发证据。检查断线重启无第二次发送，部分成交仅按已成量入账。限频或异常响应不自动重发委托。`418/429` 退避只保存在进程内，服务退出后须核对场所的 `Retry-After` 或禁用期限，确认解除再启动。
- 当前限单一测试网 worker 和独占账户，恢复走 REST 查询。多进程共享限额、实盘执行回报流、生产总预算与发布放行需另验。测试网不回退主网。

## 本轮验证与第四阶段

2026-12-14（纽约）在 Dia 通过交易员页面观察到买一/卖一从 45021.26/45021.27 更新为 45013.94/45013.95。客户买入 0.01 BTC，报价 44948.13，金额 449.49 USDT。按原单查回 Q2、O2、F2 一致。这些编号和价格只用于本轮核对，不作为固定预期。

隔离 PostgreSQL 19 的 `TestSpotTestnetPostgres` 使用模拟场所回报，核对客户成交、对冲发送超时、重建执行端、原号查回、手续费及两币余额。复跑方法见[恢复测试](pgrestart.md)。首次联网时公开接口返回 HTTP 451，当时未发单。网络恢复后的虚拟成交与余额核对见[单笔联调记录](T64-trial.md)。

第四阶段仅评估。[T36、T65](T36-T65.md) 目前只验证回环。Bitstamp 需按[官方 API](https://www.bitstamp.net/api/)独立接行情、签名及订单历史。Kraken 需按[盘口规范](https://docs.kraken.com/api/docs/websocket-v2/book/)实现快照、增量和[校验和](https://docs.kraken.com/api/docs/guides/spot-ws-book-v2/)，另核私有请求序号持久化。可复用盘口展示与持久化，三家独立维护币对、费率、批次和限频。先取得 A2 批次和各自 C1，再按 V01～V12 分别签收。
