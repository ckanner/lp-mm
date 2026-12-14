# BG03、BG05、BG06　交易户与客户两侧账户核对

对应 [T12、T38、T39、T45](../MASTER.md#7-当前执行记录)。[客户账户保护](./BG03-ledger.md)和[获准首配](./BG05-setup.md)之外，还需处理旧版导入的策略和后续调整。以下数字均为本地隔离库的合成事实。

## 先复现的两处问题

- 在 `2d15371` 的受管账本中，把 BTC/USDT 的交易户指向现成的双币费用户。旧的受信写入接受了第 2 版。另在干净的库中装入同样的历史策略，运营仍显示可用，客户仍看得到该币对，体检没有报错，按同版未用报价提交还写入了第 2 笔成交。问题出在既有策略路径，新首配不能由操作员任填账户。
- 首次发布策略和首次停用交易户同时到达，此前还没有注册表锁行。分别让停用和发布先到，另一连接都能在对方提交前返回成功。测试随即判错并回滚持锁者。这两轮验证的是缺少等待，未把两笔都已提交当作证据。

## 交易前要满足什么

| 时点 | 校验和结果 |
|---|---|
| 发布策略 | 受管法人按币对两侧各查一条启用的客户结算键和一条本法人 `TRADING` 键，归属、用途、币种和实际键逐项匹配。待分配键不能作结算键。允许旧式账户先装策略、再配待分配户，未配齐时仍禁止交易。 |
| 出价和成交 | 先取当前主体的最新策略，再检查每种币的结算户、独立的 `UNALLOCATED` 和交易户，共六条。受阻时不回退到旧策略。旧版离线夹具按其可用字段回放。[询价与下单](../../backend/db/queries/orders.sql)共用这项检查，原订单号的成功重放先查原回执。 |
| 客户与运营 | [客户列表](../../backend/db/queries/desk.sql)隐藏不能交易的路线，[配置体检](../../backend/db/queries/checkup.sql)返回 `NO_ROUTE` 并带客户、交易主体和币对。[运营列表](../../backend/db/queries/policy_board.sql)仍可查看原配置。当前受阻和未到期报价尚有余量可能同时发生，[页面](../../web/apps/ops/src/live/PolicyBoard.tsx)单列二者并提示复核。 |
| 交易户停用 | 沿用客户往来户停用时的顺序，[先取同一法人报价锁](../../backend/internal/adapters/postgres/registry.go)，再核对当前引用和账户。策略先发布，停用依赖户返回 `VERSION_CONFLICT`。先停用，发布等待后重新查户并拒绝。两种顺序均以 `pg_blocking_pids` 观察实际等待。 |

## 怎么复验

[隔离库测试](../../backend/tests/integration/trading_ledger_test.go)使用错误类别、错法人归属、缺一币、其他客户、待分配户及费用户代替结算户六种组合。刻意保留旧的良好版本，并使同版本的历史报价未用且尚未到期。验证错误不能入库，存量错误不能新增成交，已成交的原号仍给出同一订单和成交编号，资金表与报价用量不变。另核停用户经重新批准仍受阻，以及其他币或其他法人同名账户不能补足缺失。

补齐双币并改用获准的非默认交易键后，客户买入 0.01 BTC。该键对应 BTC 余额增加 0.01，USDT 余额减少 700.7。误配的各账户均没有新增余额。没有改动、删除或重算旧账。若外部环境存有类似配置，应由授权方按当时策略和原始分录单独核实，不能据此自动冲正。

```sh
python3 -B scripts/sqlc_check.py
sh scripts/with_pg19.sh sh -ec 'cd backend && go test -race -count=2 -shuffle=on -tags=integration,pgrestart -run "^(TestTradingLedger.*|TestClientLedger.*|TestRegistryCurrencyScope|TestPairSetup|TestCheckupPreviewCustomers|TestBoardRulesAndRealQuotes)$" ./tests/integration'
sh scripts/with_pg19.sh python3 -B -c 'from scripts import mutate_postgres as m; m.trading_ledger(m.probe); m.client_ledger(m.probe)'
(cd web && pnpm run check && pnpm run e2e test/e2e/policyBoardLive.spec.ts --workers=1)
```

以上限于隔离测试，不包含甲方账本盘点、真实银行和交易所核对、实际交易与上线审批。
