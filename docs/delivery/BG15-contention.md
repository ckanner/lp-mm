# BG15 · 资金并发与健康页复验

本页补充 [OB03～05、OB13](./BG15-T45.md)。使用本机 PostgreSQL 19、合成身份与回环服务。没有联系外部交易所、银行或客户。业务口径仍按 [T18](./T10-T25.md)、[流水追踪](./JRN-04.md) 和 [T45 验收表](./BG15-T45.md) 核实。

## 同一事实最多记一次

| 争用情形 | 如何证实请求相遇 | 放行后的独立核对 |
|---|---|---|
| OB03 出金登记与停用名单 | [TestRegistryPayments 和 TestRegistryRejectLatePayments](../../backend/tests/integration/registry_test.go) 分别让登记、停用先持锁。用 PostgreSQL 报告的阻塞关系确认另一连接正在等待 | 登记先提交时只保留已完成的一笔，停用后不得再付。停用先提交时，先前取得的预览也不能提交，无资金腿和分录。另跑[运营会话](../../backend/tests/integration/ops_funds_acceptance_test.go)核对换链、归属错误和旧草稿 |
| OB04 同链同哈希并发导入 | [TestOpsAcceptanceConcurrentChainImport](../../backend/tests/integration/ops_fund_contention_test.go) 在另一连接改别名、哈希大小写及前缀。再用同样的阻塞检查争用冲正后的更正资格 | 初始只生成一份待登记凭据。原件重复导入、原号登记返回原结果。冲正后换号登记仍为 `DUPLICATE_CASH_EVENT`。只有核实后明确引用原件的 `Replaces` 可产生一个后继。核对一条原件标识、两代事实、分录、账户与回执 |
| OB05 两人对同一划转同时冲正 | [TestOpsAcceptanceConcurrentTransferReversal](../../backend/tests/integration/ops_fund_contention_test.go) 用两个有权会话和不同申请号。第三连接暂缓写冲正关联。确认第一笔等第三连接、第二笔等第一笔，且两者都在读取原件并持锁 | 仅首笔成功，另一笔为 `ALREADY_REVERSED`，无对应命令和回执。原登记与首笔冲正各自可按原号取回。逐行核对 20 USD 本金、1 USD 费用的四条分录，借贷相反，三个账户恢复至 21、0、0 USD。计入划转前资本金后共三张凭证、十条分录 |

并发场景没有用固定休眠来推测执行顺序。两个新增用例与七个关联用例在竞态检测下各跑两轮。另一次隔离回放用 [Go 临时替换](../../scripts/mutate_postgres.py) 分别去掉名单读锁、原件内容比对、重放标记、已用标记、原件写锁和已冲正检查，六个变更都触发目标断言。未修改生产逻辑。

## OB13 从断开到恢复

[联调服务](../../backend/tests/integration/connected_test.go) 只连接本机随机端口。对同一个模拟交易接口做三次 HTTP 探测，依次收到 204、连接提前关闭、204。测试将实测结果交给监控存储。首次进入前写入第一条，后两条各在上次授权读取提交后写入，用于检查页面在无刷新动作时是否保留原快照。

[浏览器](../../web/test/connected/operations.ts) 经 HTTPS 访问运营站，核对 12 张卡和币安交易接口的业务影响。运营首次打开见在线，展开明细不发新读请求。第一次手动检测见断开，最近成功时间不变。再次检测见在线，最近成功时间前移。内部只读角色随后打开，响应和页面均无诊断明细。未显示重启、切主或测试发单按钮。

本次共 4 个持久化请求号，运营 3 个、内部只读 1 个。每号在同一法人、同一角色的运营站按顺序留下 `ADMITTED` 和 `OK` 两条记录，共 8 条。少记、重复、串号、错人或本次操作窗口内额外轮询均会使检查失败。真实监控源、持续观察和报警到达仍需现场验证。

## 复跑和签收边界

按 [本机准备](./T02.md) 安装锁定依赖、构建契约并配置一次性数据库。业务场景汇总和双站浏览器证据分别运行，后者增加 OB13 的页面取证。浏览器未通过时不能只凭场景汇总宣称端到端已完成。

```sh
set -eu
sh scripts/with_pg19.sh sh scripts/check_ops.sh
sh scripts/with_pg19.sh env PYTHONPATH=scripts python3 -B -c 'import mutate_postgres as m; m.funding_races()'
sh scripts/with_pg19.sh sh scripts/check_connected.sh
python3 -B scripts/ci_connected_summary.py
```

真实名单换版、银行唯一性和更正口径、跨币手续费、正式监控来源、D3 五角色试用及独立安全复测仍缺。以上结果不签收 T45，不放行实盘或发布。
