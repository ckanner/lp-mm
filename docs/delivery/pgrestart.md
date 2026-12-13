# PostgreSQL 进程恢复回归

[独立 CI](../../.github/workflows/pgrestart.yml)在 PR 和推送 main 时运行，使用与主流程相同的 PostgreSQL 19.0 镜像摘要。Linux 执行机用 Go 1.27.5 生成开启 `-race` 的测试程序，再将程序和 SQL 迁移只读挂载到容器。主流程的事务与争用测试仍在独立 service 上执行。

[执行脚本](../../scripts/ci_pgrestart.py)以镜像内的 `postgres` 用户运行，禁网、禁提权、只读根目录，并以只读临时挂载覆盖镜像声明的数据卷。入口清空环境变量，只传入工具位置、临时目录和合成测试参数。每个需要数据库的测试各自在 `/tmp` 的内存文件系统内创建集群，使用私有 Unix socket，拒绝 TCP。仅允许测试进程停启本次创建的主库。

| 检查 | 必须通过的用例 |
| --- | --- |
| [事务与事实重放](./T04-T06.md) | `TestPostgresCrashAndReplay`、`TestFaultsPrimaryCrash` |
| T43 备份拒绝、冷恢复与回滚 | `TestInfraBackupRejectsUnsafeInputs`、`TestInfraColdRestoreAndRollback`、`TestInfraManagedColdRestore` |
| T44 历史和受管两条路径 | `TestPressureReplay`、`TestPressureManagedReplay` |
| T44 迟到回报 | `TestPressureLateCompanion` 及其 6 个子例 |

共 8 个顶层用例和 6 个迟到子例。两类冷恢复须分别核对历史投影回滚与受管 00033 的完整数据。具体范围见[本机压测与冷恢复](./T44-local.md)。

## 复现与证据边界

在具备原生 Linux、Docker、Go 1.27.5、C 编译器和 Python 3 的隔离执行机，从仓库根目录运行下列命令。首轮需要取得已锁定的依赖和官方镜像。

```sh
export GOTOOLCHAIN=local GOWORK=off GOFLAGS= GOMAXPROCS=2
python3 -B -m unittest discover -s tests -p test_ci_pgrestart.py
docker pull postgres:19.0@sha256:4ea94de574c17f0372722806c949757050fbb1cd7648410fe45d6bba275cc00e
python3 -B scripts/ci_pgrestart.py
```

容器异常退出、缺失或重复用例、跳过、失败、缺少整包通过事件、两条 T44 运行记录不符合 seed 44、1 轮、2 个 worker、1 次询价时均失败。成功后仅保留固定用例名、合成参数和范围标记，摘要保留 14 天。原始输出、数据库日志、备份和临时目录不上传。

本回归只检查本机进程级恢复和小样。内存文件系统无法验证断电后的物理持久性、真实磁盘时延、跨机房容灾或生产恢复目标。容量、同轮故障、正式评审、实盘授权和发布分别取证。
