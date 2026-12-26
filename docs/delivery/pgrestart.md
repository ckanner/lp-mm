# PostgreSQL 进程恢复回归

[独立 CI](../../.github/workflows/pgrestart.yml)在 PR 和推送 main 时运行，使用与主流程相同的 PostgreSQL 19.0 镜像摘要。Linux 执行机用 Go 1.27.5 生成开启 `-race` 的测试程序，再将程序和 SQL 迁移只读挂载到容器。主流程的事务与争用测试仍在独立 service 上执行。

[执行脚本](../../scripts/ci_pgrestart.py)以镜像内的 `postgres` 用户运行，禁网、禁提权、只读根目录，并以只读临时挂载覆盖镜像声明的数据卷。入口清空环境变量，只传入工具位置、临时目录和合成测试参数。每个需要数据库的测试各自在 `/tmp` 的内存文件系统内创建集群，使用私有 Unix socket，拒绝 TCP。测试网对冲的 8 个业务子例先共用一次「建库并执行全部迁移」，停库后各自复制一份独立数据目录再启动，4 个升级子例仍从空库开始。共用只为省时：不带 `-race` 时全程由约 55 秒降到约 43 秒，限时原为 90 秒。`evidence` 加入后按设计要等差异重取，本机带 `-race` 的 13 项合计 125 秒，限时改为 180 秒，超时仍判失败。它只防卡死，不是性能门槛。日志以 `Testnet suite` 一行给出每次的总耗时，便于按实测收紧。仅允许测试进程停启本次创建的主库。

| 检查 | 必须通过的用例 |
| --- | --- |
| [事务与事实重放](./T04-T06.md) | `TestPostgresCrashAndReplay`、`TestFaultsPrimaryCrash` |
| [场所共享限额](./T21-window.md) | `TestVenueWindowCrash` 保留同号记录、未完成票据和退避时钟 |
| [S07 在途与原到期](./S04-S07.md) | `TestBandCrashAndExpiry` 的 `remaining`、`flat` 两个分支 |
| T43 备份拒绝、冷恢复与回滚 | `TestInfraBackupRejectsUnsafeInputs`、`TestInfraColdRestoreAndRollback`、`TestInfraManagedColdRestore` |
| T44 历史和受管两条路径 | `TestPressureReplay`、`TestPressureManagedReplay` |
| T44 迟到回报 | `TestPressureLateCompanion` 及其 6 个子例 |
| [T64 测试网对冲](./T34-live.md) | [TestSpotTestnetPostgres](../../backend/internal/bootstrap/testnet_pg_test.go) 验证客户成交、模拟外单丢回执、换只读 worker 查原单与入账。另验[部分成交、明细不足、撤余和拒绝](./T64-terminal.md) |

共 11 个顶层用例、2 个到期分支和 6 个迟到分支。两个容器分别运行 `integration.test` 的 10 个进程用例和 `bootstrap.test` 的 1 个对冲用例及其 14 个必验子例。`unknown_inventory` 用真实 SQL 核对余额待刷新、只有一种资产或已过期时停报停单，`public_seed` 核对没有场所账户时新库不写期初、收款方和库存，报价直接拒绝，`dollar_market` 核对[测试网 USDT/USD 行情](./OC13.md#13c-测试网市场)由任务进程的数据库角色独立落库，没有下单授权时即使代次号相同也不能成交，`evidence` 核对[测试网对账证据](./REAL-data.md#11-测试网对账证据2026-12-24)取得前后的告警值、读取期间另一连接提交成交时的重取，以及未入库差异的计数，`split`、`split_sell` 核对单笔上限小于敞口时分批对冲：第二批使用新编号，回执丢失和查无此单期间重启不重发、占用不释放，查回后卖出方向净仓归零、买入方向只余手续费零头。换成只读 worker 后，新询价与此前有效的报价都返回 `NO_QUOTE`。新增 [upgrade_00036](../../backend/internal/bootstrap/position_upgrade_pg_test.go) 验证原站原角色升级、重复启动与持仓写入约束。[upgrade_00037](../../backend/internal/bootstrap/wallet_upgrade_pg_test.go) 以非空机构账本升级，核对余额、授权与钱包记账约束。[upgrade_00041](../../backend/internal/bootstrap/wallet_upgrade_pg_test.go) 以非空机构账本与钱包账本升级，以实际角色逐表、逐列尝试读写删。[upgrade_00043](../../backend/internal/bootstrap/wallet_upgrade_pg_test.go) 以已有客户、余额与机构持仓的库升级，再以服务角色完成一笔兑换、一次钱包对账与一次通道状态登记，并确认该角色不能直接写持仓批次。两类冷恢复须分别核对历史投影回滚与受管 00044 的完整数据及[交易户错账重算](./BG12-exchange.md)。具体范围见[本机压测与冷恢复](./T44-local.md)。

T64 使用隔离的 PostgreSQL 19 实例和应用数据库角色，场所余额、行情、校验及回报用本地替身。客户买入 0.05 BTC 后，按 70,000 USDT 单价发送一次模拟买入。丢失回执时保留占用、禁止新报价。更换只读 worker 后，通过原单查回成交，扣除 0.00005 BTC 手续费，核对 BTC 库存从 1.5 增至 1.54995，USDT 从 10,000 减至 6,500。验证只有一笔成交、持仓剩余 −0.00005 BTC、恢复队列关闭且占用释放。整个过程不访问币安，不计入外部测试网验收。

## 在途与原到期怎样验证

[原有恢复测试](../../backend/tests/integration/restart_test.go)核对事务、持仓批次及原期限，决策输入另传 0.02 BTC 在途。[新增同单回归](../../backend/tests/integration/band_restart_test.go)从同一张已受理的外单恢复这 0.02，每个分支都在第 29 秒的决策已提交后强制关闭主库。新连接必须读到相同的数据库集群标识和更新的进程启动时刻，原来的两条连接都必须失效。

重放前先验证原风控决策、查单队列和在途。按数据库内的行情版本重建请求，同一触发号必须找回原计划。原第 30 秒只允许补占 0.03 BTC，或者在完全抵消的分支里保留在途、阻止新增并告警。具体交易过程见 [S07](./S04-S07.md)。这里的 29 秒和 30 秒均为受控的业务时点。主库进程确实停止并重启。[派发与查单](./S07-S08.md)继续核对部分抵消时写出的新单和完全抵消时零新增。实际等待时长与外部场所另验。

## 复现与证据边界

在具备原生 Linux、Docker、Go 1.27.5、C 编译器和 Python 3 的隔离执行机，从仓库根目录运行下列命令。首轮需要取得已锁定的依赖和官方镜像。

```sh
export GOTOOLCHAIN=local GOWORK=off GOFLAGS= GOMAXPROCS=2
python3 -B -m unittest discover -s tests -p test_ci_pgrestart.py
docker pull postgres:19.0@sha256:4ea94de574c17f0372722806c949757050fbb1cd7648410fe45d6bba275cc00e
python3 -B scripts/ci_pgrestart.py
```

容器异常退出、缺失或重复用例、跳过、失败、缺少整包通过事件、两条 T44 运行记录不符合 seed 44、1 轮、2 个 worker、1 次询价时均失败。成功后仅保留固定用例名、合成参数和范围标记，摘要保留 14 天。原始输出、数据库日志、备份和临时目录不上传。

容器失败或超时时，作业日志只列出容器退出码、失败或未结束的用例名，以及固定类别：`DATA_RACE`、`PANIC`、`TEST_TIMEOUT`、`NO_SPACE`、`MISSING_SCHEMA`，都不符合时写 `NO_KNOWN_KIND`。`PROCESS` 一行汇总整个进程的输出，竞态报告和崩溃写在标准错误里，不能对应到用例。用例名取自脚本内的清单，清单以外的一律写 `UNLISTED_TEST`。原文不进入日志。

本回归只检查本机进程级恢复和小样。内存文件系统无法验证断电后的物理持久性、真实磁盘时延、跨机房容灾或生产恢复目标。容量、同轮故障、正式评审、实盘授权和发布分别取证。

## 本机回归

2026-12-13，使用 Go 1.27.5 编译并直接运行开启竞态检测的 PG19 进程用例。9 个顶层、8 个分支全部通过。用 [CI 解析器](../../scripts/ci_pgrestart.py)校验原始测试事件。分别跳过停启、只关闭会话、换错集群标识，两种抵消分支均能检出。另在 Python 验证中各删掉一个到期分支，确认拒收。容器版另由独立的 Linux 作业运行。

在 [bb3caba](https://github.com/ckanner/lp-mm/commit/bb3caba170ed9619e572f4655791dc4a4e856dc5) 的 00035 版本上重新建库，使用 macOS arm64、Go 1.27.5、PostgreSQL 19.0，单独执行开启竞态检测的 10 个顶层用例。与前次相比多了 [TestVenueWindowCrash](./T21-window.md)，另逐项核对原到期的 2 个分支和晚到成交的 6 个分支。全数通过。将 273 条原始 JSON 测试事件交给同一个 CI 解析器，复核了完整名单、两种压力路径的回放参数和整包结束事件。273 是事件行数。容量另见[独立三轮结果](./T44-local.md)。
