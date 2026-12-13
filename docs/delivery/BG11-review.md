# T60、T63 · 履约复核与到期试算

适用 BG11、BAL-03、STL-04～06、OB02。对照[运营 PRD](../../assets/PRD-LP-MM后台.md)与[会后决策](../03-会后决策与变更.md)。单侧释放留在试算。正式交收仍按双边核销、无复核事项、原占用只释放一次执行。B4、B11、B14、ORDER-14 和实际复核人待回签。

## 运营怎么处理

1. 查履约单，逐边核对币种、应收与已收、应交与已交、剩余金额、原始占用和截止时间。有待复核标志时，先看原因。截止时间使用法人时区，显示至微秒。截止与开始冻结的时点可能不同。
2. 已有可核实收付款时，经办人可选择原始凭据，在当前可核销范围内补记。须有 `SETTLEMENT_READ` 和 `SETTLEMENT_ALLOCATE`、对应机构与账户权限，预存抵付另需 `DEPOSIT_ALLOCATE`。复核页再列来源账户、方向、分配额、原因、三个版本、操作号及补记对占用的影响。已完成的一侧无新增核销额。
3. 只分配已登记的事实。无转账、付款或解除按钮。到期未收、先付后收、已冲回和争议单即便补齐仍保留原占用。独立授权的复核人确认两边和版本后才允许解除。当前只用测试可信调用验此步骤。未开对外解除接口。
4. 操作回执若与原意图不符，继续查原号。查到历史回执时保留当时的状态，另查当前履约单判断今天是否仍冻结。不得据回执自行再次交付。

## 服务端和页面如何对齐

| 观察点 | 判定与动作 |
|---|---|
| 当前履约单 | `GET /ops/v1/obligations/{id}` 始终提供 UTC 六位微秒 `dueAt`。仅 `state=REVIEW` 有 `reviewReason`。`OVERDUE` 表示到期未结，`EARLY_DELIVERY` 表示未收齐已交付，`REVERSED` 表示核销冲回，`DISPUTED` 表示有争议。以服务端投影为准，保留已有原因。前端不从毫秒 `asOf` 猜测。跨页原因或截止变化须重读。 |
| 核销和查回 | `POST /ops/v1/allocations` 不接收截止、原因码或解除指令。服务端核验原凭据、剩余量、币种方向、机构、履约版本、资金版本与策略版本。回执只附本次分配。原号查回沿用写入当时的截止与原因，旧存档可能两项均缺，不补造。核对审计版本与履约状态。旧回执以版本号代替状态时只能按相同版本核验。 |
| 额度与余额 | `due_us <= now_us` 且未释放时，机构保留占用，禁止新增风险。结算页和导出使用同一查询，按法人、客户与收付两种原币去重。授信单有复核事项或依据不足时不显示单侧试算值。未分配收付款、预存另列原因。零上限不计算占用比例，未知限额不填零。 |
| 原子性与隔离 | 到期判定无须后台任务先写一条状态。出具余额文件前复算快照，内容变化返回 `VERSION_CONFLICT`。读取、导出、审计和核销不得互相替代。冲回恢复未结，不能凭一次恢复释放两次。 |

## 复验记录

- [受管交收](../../backend/tests/integration/ops_obligation_review_test.go)经过真实会话、Hertz 与回环 TLS，账户、交易和凭证使用本地测试数据。提前交付、逾期、争议分别用 0.2 BTC 和 20.05 USDT。只读核销 403，夹带受信字段 400，超额或重复分配 422。核销两侧后仍冻结 20.05 USD。旧版本、未授权或尚未齐备的复核被拒绝。同号并发复核只释放一次，日累计保持 20.05。复核后按原号读到当时的冻结状态。
- [冲回复验](../../backend/tests/integration/ops_finance_test.go)核实两笔分配冲回，再收 3,503.5 USDT，原来 0.05 BTC 的交付凭证未增加。原结清与恢复后重新结清各释放一次。现行资金登记对已核销原件的直接冲正限制不变。
- [到期反例](../../backend/tests/integration/books_test.go)固定已收齐、待交付的账本。初版在截止时 BTC 仍为 `NONE`，无写入时未感知逾期。修复后，前一微秒 USDT 可试算 3,503.5，精确到期两币都是 `UNAVAILABLE`，试算字段均空，原快照失效，已用仍为 3,503.5。去掉任一币或改成严格小于即失败。
- [操作界面](../../web/test/e2e/obligationReviewLive.spec.ts)用浏览器模拟接口，独立于上述真实数据库和服务端验证。先付 BTC 后，拒绝多核销 0.01 USDT，确认前不发请求，确认后只有一次金额为 `3503.50` 的核销。回执和重读均显示待复核。首次断言遗漏页面的千分位，已按实际显示校正，并保留请求金额的原始精度检查。

## 如何复跑

依赖版本见[技术栈](../engineering/01-技术栈与版本基线.md)。从根目录运行，`LPMM_TEST_PG_BIN` 指向隔离 PostgreSQL 19 二进制目录。不得连接共享客户库。

```sh
python3 -B scripts/operations.py
python3 -B scripts/sqlc_check.py
sh scripts/with_pg19.sh sh -ec 'cd backend && go test -race -count=1 -shuffle=on -tags=integration -run "^(TestOpsObligationReview|TestBooksObligationCut|TestOpsAllocation|TestOpsAllocationArchive|TestOpsAllocationArchiveMissingSource)$" -v ./tests/integration'
(cd web && pnpm run check && pnpm run e2e test/e2e/obligationReviewLive.spec.ts test/e2e/fundingPagesLive.spec.ts test/e2e/depositPagesLive.spec.ts test/e2e/booksLive.spec.ts --workers=1)
```

本次本地扩展回归另含稳定币交收、账本、受管压力、冷恢复与开户，共 43 个 PG19 顶层测试，无跳过。Go 手写生产代码 189 个文件、13,566/13,566 条语句。Web 771 项单测、135 个手写文件四项覆盖均为 100%。浏览器 28 项通过，包含 360、390、768、1024、1280、1440 像素下的键盘复核与补记。受管交收、到期导出和回执版本兼容经独立复核。另跑 Go 5 项、数据库 8 项和前端 17 项定向变异，均被目标测试识别。现场权限、实际收付凭据和客户签收另验。
