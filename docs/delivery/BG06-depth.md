# BG05、BG06　体检与在用币对如何判断现货场所可用

运营要先分清两个问题。当前还有没有能用于新报价的场所，已报给客户的价格还有没有余量。比如唯一的场所有行情、有库存登记，但账户内的币已全部用于在途对冲。此时新询价应提示无可用场所，原报价仍按原有约定到期、消耗或处理。

## 展示和决策范围

| 现场状态 | 体检与在用币对 | 新询价 |
|---|---|---|
| 只有 BTC 有可支配量，买盘有深度 | 此现货场所通过库存检查 | 在 BTC/USDT 样例中，客户卖出可用，买入会因 USDT 不足被拒 |
| 只有 USDT 有可支配量，计费后的卖盘有深度 | 此场所仍在候选内 | 客户买入可用，卖出会因 BTC 不足被拒 |
| 双侧都无法对冲且没有可用备选 | `NO_ROUTE` 标红，指出相应交易腿，已有报价余量单列 | 买卖两侧均拒绝 |
| 唯一问题是主场所库存不足，另一场所有可用深度 | 列出通过检查的备选 | 仍按该方向可用档位检查 |
| 已登记场所的坏盘口会中断整笔询价 | 显示盘口异常，并保留健康备选的名称 | 维持原有阻断。不能因有备选而掩盖异常 |

“通过检查”表示查询时点至少一侧可用。实际金额、会话、授权、客户可用额度和临近成交时点的复核仍由交易服务负责。经纪商汇率腿继续使用独立限额。

## 核对依据

1. [体检](../../backend/db/queries/checkup.sql)和[在用币对](../../backend/db/queries/policy_board.sql)分别在一条只读语句的快照里匹配法人、场所、接单账户、库存账户与币种。两次不同时间的查询可能看到不同版本。已登记的键用来识别必须检查的盘口，不能把待刷新当作未登记。
2. 按[新询价可用库存](../../backend/db/queries/hedges.sql)取场所可用量和账面余额的较小值，减去同账户同币种所有未释放占用。观察时间在未来、已到过期点、必须刷新或账户待核实时，该侧不能用。新请求无原对冲占用可扣回。
3. [盘口判断](../../backend/internal/adapters/postgres/policy_books.go)复用审批、时限、手续费及 [LimitBook](../../backend/internal/domain/orders/routes.go)。基础币检买盘，报价币检计费后卖盘。测试价 2、费率 0.001，实际卖价为 2.002。若报价币只余两个最小计算单位，向下截取后可买量为零。余三个才足够一个单位。这里的精度是内部计算精度，场所实际最小委托另验。
4. 库存值只用于服务端判断。页面只接收已有的候选场所、异常、阻断和余量结果。查询不会锁定资金、撤销原报价或发出对冲。

## 本地复验

在同一组合成盘口中，让唯一场所的库存过期、尚未生效、可用量为零、待刷新、账本已空、只剩无法买入的尾数、全额占用或账户待复核。修复前逐例双向询价失败，体检仍为 `Complete=true`、`Red=0`，在用币对仍列出该场所。修复后两处均按实际深度筛选。另验单侧可用、健康备选、已报余量和坏盘口。两侧都不可用的样本中，直接询价也分别验证拒绝。

- [库存集成用例](../../backend/tests/integration/policy_stock_test.go)及关联用例在隔离 PostgreSQL 19 运行，34 个顶层测试通过。Go 单测 192 个手写文件、13,689 条语句全覆盖。报价、体检、参数及相关适配层另跑 `-race`，执行 `go vet`、`golangci-lint` 和 sqlc 一致性检查。
- 前端 `pnpm run check` 通过 772 个用例，135 个手写文件四项覆盖率均为 100%。18 条浏览器用例覆盖配置与体检间往返、可用场所和受阻原因，截图核查了 390 px 下仍可读取整行说明。这些页面用合成响应，与数据库用例分别取证。
- 对照变异逐个核实指定测试失败。7 个 Go 变异检验方向、单侧与登记判断，16 个数据库变异分别检验两个视图的时效、余额、占用和待复核条件，1 个页面变异将单侧可用误写为双侧均可成交。该结果不替代客户试用、真实场所约束和 BG16 开币前的版本核对。

```sh
sh scripts/with_pg19.sh sh -ec 'cd backend && go test -v -count=1 -race -shuffle=on -tags=integration,pgrestart -run "^(TestBoardStock.*|TestBoardDepth.*|TestBoardRulesAndRealQuotes|TestBoardPairSpreadSource|TestBoardCumulativeSpread|TestCheckup.*|TestStable.*|TestClientLedgerManaged|TestBoardVenue.*|TestOpsAcceptanceThreeChecks)$" ./tests/integration'
sh scripts/with_pg19.sh python3 -B -c 'from scripts import mutate_postgres as m; m.board_stock(m.probe)'
PYTHONPATH=scripts python3 -B -c 'import mutate_go; mutate_go.board_stock()'
(cd web && pnpm run check && pnpm run e2e test/e2e/policyBoardLive.spec.ts test/e2e/targetingLive.spec.ts --workers=1)
```
