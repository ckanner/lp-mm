# BG09～10　未登记收付核对

[场景与权限](./BG-recheck.md) · [资金登记](./BG09-10.md) · [登记与冲正接口](../engineering/07-运营后台实施方案.md) · [后台验收](./BG15-T45.md)

## 运营流程

在“资金业务登记”打开“待核对”。这里回答的是“哪些可信导入仍未登记”。有人填错申请、收款方不在白名单或从未提交过，均可能留下同样的待核对状态。是否曾经拒绝按原请求号查审计。只有操作者自报、没有独立导入时，不能据此认定款项已收付。

1. 按机构、类型、币种和导入时间查询。换汇与划转按完整组展示，导入时间取各腿最晚导入时点，发生时间逐腿展示。筛 BTC 不会隐藏同组的另一币种，仅扣费币种命中时不显示该组。
2. 核对号只用于定位独立导入的这一组原件。查明原因后，回“查看已登记”核实是否已处理。确需登记时按既有表单重新核对凭据。列表不代填、不接收转账指令、不自动认领、不释放额度。
3. 登记成功后该组移出待核对。冲正只反向记账，旧凭据不会回到列表。独立导入的新更正件使用新核对号。上游原件与编号怎样关联、链上同哈希如何分笔，仍需 B6 确认。

## 服务端与页面

- [读取接口](../../contracts/operations.openapi.json) `GET /ops/v1/movements/pending`。同时要求 `OPS_CONTEXT`、`CASH_READ`、`REGISTRY_READ`，重读法人和授权范围。[数据库查询](../../backend/db/queries/ops_movements.sql)只从可信且未登记的付款或收款中取完整组。看不到客户、任一腿、本金户、对手账或费用账户时整组不可见。自有资金须全法人范围。未知部分不通过计数或翻页暴露。
- [只读结果](../../backend/internal/adapters/postgres/movements_pending.go)只给导入组、客户和收付事实。核对号 `P-` 加 32 位小写十六进制，原件标识、流水号及其存储摘要、地址、白名单指纹、备注和验证人都不返回。脱敏后的编号不能用作授权依据。
- 按导入 UTC 毫秒和核对号倒序。时间左闭右开。默认 50 组，最多 200 组，响应过大时提前续页。可查集合、授权、筛选和首屏时点随游标复核。同毫秒等数替换也要重新查。可查范围之外的其他客户导入不干扰本人的游标。服务端和[页面](../../web/apps/ops/src/live/PendingMovements.tsx)均核对“发生 ≤ 导入 ≤ 检查时点”，页面额外按本金账本核权。
- 更改筛选、撤销权限、读失败或翻页冲突时清除旧结果，保留重新查询入口。时钟异常时拒绝出页。该实现每次对授权可见的未登集合求摘要。待查积压大的部署须按 D3 实测首屏、翻页和并发登记。若代价过高，优先考虑事务内维护按法人和授权范围隔离的变化版本，保留等数替换与跨户隔离验证。

## 本地证据

| 路径 | 实际校验 |
|---|---|
| [PG19 只读事务](../../backend/tests/integration/movements_pending_test.go) | 同一笔已核实的 8 USD 付款，错误登记 7 时拒绝且完全不记账，待核结果不变。正确登记、冲正、更正分开核对。另验换汇、账户限制、缺腿、链上回补和重复导入 |
| [受管会话](../../backend/tests/integration/ops_movements_test.go)与[浏览器联验](../../web/test/connected/operations.ts) | 受管查询在登记前后由一笔降至零。正式双站在独立 PG19 先查到 3,503.50 USDT 收款、0.05 BTC 付款。登记后依次剩 1 和 0 组，未办项的核对号不变，仍只发两次登记 |
| [交互](../../web/test/e2e/pendingMovementsLive.spec.ts)与[前端反例](../../web/apps/ops/test/unit/pendingMovements.test.tsx) | 390 和 1280 像素、键盘、可访问性、筛选、错误重试、换权、到期和迟到响应。另验整页混入无授权本金户时拒收 |
| 回归 | 数据库 14 组各两轮，双站 5 个隔离库 13 条路径。前端单测 811 项、收付浏览器 20 项。Go 手写 13,809 条语句、前端四类手写指标均 100% |

最初两组时钟夹具在固定导入时刻之后又产生新流水，新增校验将其拒绝。修订为先生成发生事实，再指定同毫秒导入，独立后续划转恢复数据库时钟。保留了前后倒置和超出查询时点的两项反例。

```sh
sh scripts/with_pg19.sh sh -ec 'cd backend && go test -count=2 -race -shuffle=on -tags=integration -run "^(TestPendingMovements.*|TestMovementConsole.*)$" ./tests/integration'
sh scripts/with_pg19.sh python3 -B -u -c 'from scripts import mutate_postgres as m; m.pending_payments(m.probe)'
(cd web && pnpm run check && pnpm run e2e test/e2e/pendingMovementsLive.spec.ts test/e2e/movementsLive.spec.ts test/e2e/opsCash.spec.ts --workers=1)
sh scripts/with_pg19.sh sh scripts/check_connected.sh
```

所有数据为隔离样例。未接收真实客户原件，未转账。G5 付款审批、外部账户核验、正式人员试用及对方验收仍分开记录。
