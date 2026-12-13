# T05、T23　连续模拟、成交步长和未决查单

同一个模拟交易所可以保留盘口、钱包和历史订单，连续处理两笔相隔一分钟的委托。若第一笔回报丢失，查单任务可能仍在退避。在这段时间里，暂时领不到查询任务不表示资金已经可用。

## 三个边界

| 边界 | 实现与验收口径 |
|---|---|
| 写出时间 | [模拟器](../../backend/internal/adapters/simvenue/simulator.go)的 `Config.Now` 为空时，原始回放从 `Start` 开始，每条事件间隔一毫秒，保留时区和起始精度。显式传入时钟后按事件取 UTC 微秒，首簿和首条事件同刻，以起始时间为下限。后续若时钟返回零、重复或回拨，则至少比上一条晚一微秒。精度预演不消耗时钟。 |
| 数量步长 | `FillStep` 为零保留旧回放。正步长要求买卖两侧各档数量、委托量均为整手。仅在[模拟器构造断线前的 40% 分笔](../../backend/internal/adapters/simvenue/match.go)时按整手向下取整。连一手也不足时拒绝，不消耗写出次数，不动余额。原单数量、剩余占用、真实场所回报不在此处舍入。 |
| 未决范围 | [主库只读检查](../../backend/db/queries/recovery.sql)按法人查询全部未闭合任务。租约中、未到下次查询时间和已升级人工的任务都算。查询、提交失败或法人非法须先处理错误，不能放行。[仅预占未派发](../../backend/internal/adapters/postgres/recovery.go)另由 `UnsentHedges` 读取。 |

事件时钟只用来记录先后关系。回拨时逻辑时间可能领先当前读数，不能取代派发前的主库检查。数据库查询仅说明该时刻是否有待查外单，不构成新的发送资格。模拟器在同一进程内保留状态，未提供跨进程场所持久化。

## 可复核数据

- [时钟与重连](../../backend/internal/adapters/simvenue/clock_test.go)验证连续两笔丢回执、重连、首档耗尽、再取下一档。钱包从 10 BTC、1,000,000 USDT 变为 13 BTC、789,999 USDT。重新交付第一笔成交，编号和时间均未改变。
- [数量与冻结](../../backend/internal/adapters/simvenue/lot_test.go)覆盖买入 0.01000001 BTC，步长 0.00000001，首次成交 0.004，余 0.00600001 继续按原限价冻结。卖出 0.01000002 时冻结 0.00600002 BTC。另验步长 0.05、18 位步长与 38 位数量的组合，后者的中间手数有 56 位。
- [隔离 PG19](../../backend/tests/integration/hedge_recovery_test.go)验证预占、派发、独占租约、退避、人工、终态及法人隔离。旧的预占、已取得资格、已写出三个进程断点与双人争租约回滚一并复跑。首簿未用新时钟、40% 分笔越过步长、未决永远返回否三个反例均能先失败。

独立评审补入最大手数和首簿丢时间的反例。SQLC 核对 42 个输出，3 个 PG 用例、模拟器及数据库包各跑两轮竞态检查。11 个 Go 错误变体和 4 个查询错误变体均被对应断言检出。全仓 Go 手写生产代码 183 个文件，逐包与整体 12,929 个语句全部覆盖。

## 复跑

按 [T04～T06](./T04-T06.md) 配置隔离工具。所有样例仅使用虚拟余额。

```sh
python3 -B scripts/sqlc_check.py
(cd backend && go test -race -shuffle=on -count=2 ./internal/adapters/simvenue ./internal/adapters/postgres)
sh scripts/with_pg19.sh sh -c 'cd backend && go test -race -tags=integration -shuffle=on -count=2 -run "^Test(HasOpenProbes|HedgeRecoveryAfterKill|HedgeProbeLeaseAndRollback)$" ./tests/integration'
PYTHONPATH=scripts python3 -B -c 'import mutate_go as m; m.venue_clock()'
sh scripts/with_pg19.sh env PYTHONPATH=scripts python3 -B -c 'import mutate_postgres as m; m.open_probes()'
```

真实场所的数量步长、手续费、回执、权限和风控参数仍待 C1～C3 核对。未连接测试网或生产。
