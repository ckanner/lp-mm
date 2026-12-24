# M0 · 首尔测试环境的钱包部署准备

2026-12-23。**本记录只说明仓库内的准备和本机验证，没有部署，也没有接触云账号或主机。** 操作步骤见[首尔单机测试环境](../../deploy/seoul/README.md)。

## 业务影响

- 机构端可以先升级，钱包随后单独开启。钱包组缺省关闭，关闭时五个机构端组与原作业逐字段相同。
- **数据库升级后，换回旧镜像不能回滚。** 首尔首次发布预计 43 个迁移，核对以本次程序的迁移数为准。旧程序的全部角色拒绝启动。目前唯一可用的回滚是恢复升级前备份。**无业务损失的界线是发布新作业之前**：新 worker 一启动就每分钟写对账记录，发布后恢复备份会丢失备份之后的全部写入。
- 钱包业务接口尚未开放，预览只能看页面，登录与业务请求返回 503 `UNAVAILABLE`。

## 准备内容

| 项 | 内容 |
|---|---|
| 发布包 | `deploy/release.py` 增加 `wallet.tar`，保留逐路由正文上限。打包前用三个真实产物互相核对站点隔离 |
| 镜像 | 增加 wallet 镜像。冒烟增加钱包 HTTPS、错误 Host 403、上游不可用 502、其他站点接口 404，以及钱包 API 和三个站点缺配置拒启 |
| Nomad | `images` 增加 wallet，`wallet_enabled` 缺省 false。钱包使用独立网络和两个只读目录，只有 platform-api 设置两个机构开关 |
| 检查 | `check_nomad.py` 覆盖钱包开关两种作业、网络互不重叠、开关位置、只读目录、内存合计和公网边缘不含钱包 |
| 回滚演练 | `check_rollback.py` 从指定提交构建旧程序，在一次性 PG19 上重放备份、升级与回滚 |
| 备份核对 | `backup_check.sql` 输出迁移指纹、逐币配平、余额摘要和各表行数，原库与两种恢复副本逐行比较 |
| 命令段 | 升级、回滚与钱包准备共 16 段，各自独立执行，先核对变量、目录与主库状态再改动。`check_steps.py` 从说明中取出原文，在一次性 PG19 容器中逐段执行并核对拒绝情形。另有[首次发布清单](../../deploy/seoul/README.md#首次发布清单) |
| 附件内存 | 站点与 API 各自最多同时处理 4 个附件，`check_container.py` 在作业约束下测发布镜像的容器峰值与 OOM，`check_memory.py` 测本机进程。钱包站点增加 `NODE_OPTIONS=--max-semi-space-size=1` |
| 原生 amd64 检查 | `staging-release` 增加最后一步：构建本提交的四个镜像并冒烟，按作业约束运行 `check_container.py`，不达标即失败。没有增加检查总数，日志只有聚合数字。单测固定该步骤不能被跳过，也固定主流程的 14 轮全部执行、逐轮判定，任一轮失败即失败 |
| 产物扫描 | 拦截完整 URL、平台与运营互串的具体接口。查不出的拼接写入[发布说明](../../deploy/release.md#构建) |
| 监控 | 采集只读数据库，没有按容器设置目标，指标和规则不改。钱包停止不会告警 |

## 旧程序与新库的实测

旧版本为 `b15f8f9`（36 个迁移），新版本为本分支（37 个迁移），库内装有首尔登录服务的表。

- 迁移前换新程序、迁移后换旧程序，都会拒绝启动。
- 旧进程未停时迁移也会成功。旧连接仍能成交，数秒内旧 worker 退出并停止报价，连接重建后业务返回 503，健康检查始终 200。所以必须先停全部写入。
- 只执行降级 SQL 后，新旧程序都无法启动。仓库没有受控的降级命令，最小方案见[回滚](../../deploy/seoul/README.md#回滚)，需单独立项。
- 冷备和 `pg_dump` 各自恢复到独立套接字与端口，核对结果与原库一致。改动副本中一笔余额或删去一行，核对即不一致。
- `pg_dump` 单库归档不含角色，必须同时用 `pg_dumpall --globals-only` 导出。
- 恢复升级前冷备后旧程序正常，升级后的写入丢失。
- 新程序启动后不发任何请求，也会写 `recon_cuts` 和 `recon_runs`。实际登录会写会话。
- **两套独立库同时在线时，两个 worker 都能启动**，单实例锁互不可见。同一套库的第二个 worker 被拒绝。所以恢复前必须先停主库并隔离原卷。
- 已有钱包账户时，数据库拒绝降级，只能前滚修复。

## 容量

五组机构端、监控和钱包合计 4768 MiB，节点可见内存须不少于 7840 MiB。2026-12-24 只读核对为 7841 MiB，**只余 1 MiB**，开启钱包前须再核对，不足时先扩容，不压缩机构端。

钱包站点与 API 限额由 96／128 改为各 112 MiB，总量 224 MiB 不变。发布镜像在 linux/arm64 上按作业约束运行（内存限额、无交换区、只读根、uid 65532、去除全部权限、internal 网络），10、20、40 并发持续上传未登录的 5 MiB 附件，**没有 OOM**。cgroup `memory.peak` 如下，单位 MiB：

| 并发 | 站点 | API（经站点） | API（直连） |
|---|---|---|---|
| 0 | 74～88 | 31～35 | 31～35 |
| 10 | 97～105 | 77～95 | 82～97 |
| 20 | 96～106 | 77～94 | 88～101 |
| 40 | 98～103 | 73～89 | 89～107 |

- **已裁定：保持 112／112，标准为「没有 OOM，且不可回收部分距限额至少留 25%」，节点预留不变。** 峰值含可回收的文件缓存，站点与 API 最差都只剩 5%，不作为标准。
- arm64 达标。采样到的不可回收部分，站点最高 42，API 最高 71，上限为 84。采样有漏计，所以另把限额降到 84 重跑两轮，均没有 OOM。
- API 限额降到 72 与 64 时被系统终止，比站点更怕超限。
- linux/amd64 在本机是模拟执行，API 在 112 下被终止，不能代表原生结果。原生 amd64 的结果见下。
- **原生 linux/amd64 已达标。** [PR #130](https://github.com/ckanner/lp-mm/pull/130) 的 `staging-release` 检查（提交 `cd4f88e`，[运行记录](https://github.com/ckanner/lp-mm/actions/runs/51503718608)，2026-12-24，已合入 `1122375`）在 GitHub 运行器上通过：不可回收部分 API 最高 63、站点最高 39，上限为 84；`memory.peak` API 最高 84、站点最高 99；限额降到 84 后同样没有 OOM。该步骤用时 2 分 23 秒。
- 去掉应用内的 4 个上限后，本机进程的 API 峰值为 427（经站点）与 448（直连）。

已裁定：负责人定下 `PENDING_SEND`、`SENDING` 外部单的处理办法前，不得启动旧 worker。按来源限流或先登录再收附件归 OC06。名额 4 与 10 秒保持固定值。

## 验证

首轮准备（提交 `f442d93`）：

| 命令 | 结果 |
|---|---|
| `deploy/release.py build … --arch amd64` 两次、`verify` | 退出 0，两份输出逐文件相同 |
| `deploy/docker/images.py … --smoke`，amd64 与 arm64 | 均退出 0，各四个镜像通过 |

评审修正并合入 `main`（`9ee1eba`，含 OC03）后重跑。发布包与镜像由提交 `0718b3f` 构建，之后只改说明、注释、检查脚本和 CI：

| 命令 | 结果 |
|---|---|
| `deploy/release.py build` 与 `verify`，amd64 与 arm64 | 均退出 0，未重做二次构建比对 |
| `deploy/docker/images.py … --smoke`，amd64（模拟执行）与 arm64 | 均退出 0，各四个镜像通过 |
| `check_container.py`，linux/arm64 本机执行 | 退出 0，6 秒与 20 秒多轮，其中两轮用含 25% 断言与四分之三限额的最终脚本 |
| 同上，反例 | 均退出 1：API 限额 88（不可回收占 76%）、站点 48（79%）、API 72 与 64（`OOMKilled` 或占比超限），amd64 镜像加 `--native` 被拒绝 |
| `check_container.py`，linux/amd64 模拟执行 | **退出 1**，API 在 112 下被终止，见「容量」 |
| `check_memory.py`，macOS arm64 进程 | 退出 0，站点最高 94，API 最高 98。合入前临时去掉两处上限后退出 1 |
| `check_rollback.py --previous b15f8f9` | 退出 0，PG19 真实进程，含两种备份恢复与双库同时在线 |
| `check_services.py`（PG19、Chrome） | 退出 0，全流程 |
| `check_nomad.py`（官方 Nomad 2.1.1，已核对 SHA256） | 退出 0，6 项 |
| `go_quality.py`、`probe_go.py` | 退出 0，256 个文件 18102/18102 条语句 |
| `go vet`、`golangci-lint`（带与不带标签）、`go test -race ./...` | 退出 0 |
| `SURFACES` 中 `wallet.go` 与 `router.go` 的 29 条变异 | 全部拦截 |
| `pnpm run check`、钱包浏览器用例（Chrome） | 退出 0，8 例 |
| `python3 -B -m unittest discover -s tests` | 退出 0，521 项 |
| `node --test tests/*.test.mjs`、`check_tracker.py`、`contracts.py` | 退出 0 |
| `gitleaks`（`git archive` 干净树） | 退出 0，0 处命中 |

部署说明中备份与恢复核对的两段命令，在合入前已替换路径后于一次性库上原样执行，退出 0，改动预期结果后退出 1。

合入 PR #130 后修正评审的 4 项 P2：

| 命令 | 结果 |
|---|---|
| `check_steps.py --previous b15f8f9` | 退出 0，16 段按原文执行，迁移 36 到 37。`B` 为空或未设置、目录不存在、目标已存在、空间不足、主库未停、备份过期等情形均立即失败，文件与账务逐项比对没有变化。改名隔离与换快照卷两条路径各走一遍 |
| 同上，`--new` 指向 OC02 第二批分支（36 到 41） | 退出 0，停发开关两行写入为停用并留有历史，重复执行被拒绝。该分支尚未合入，合入后须重跑 |
| 说明的反例：去掉「目标已存在」核对（两处）、空间改为 2 倍、去掉备份过期核对 | 均退出 1 |
| `check_container.py` 主流程单测 | 去掉判定、去掉降额轮、缩减并发档、忽略某一轮失败等 16 种改法均使单测失败 |
| `check_rollback.py --previous b15f8f9`、`check_nomad.py` | 退出 0 |
| `python3 -B -m unittest discover -s tests` | 退出 0，533 项 |
| `node --test tests/*.test.mjs`、`check_tracker.py`、`octoport_sheet.py` | 退出 0 |
| `gitleaks`（`git archive` 干净树） | 退出 0，0 处命中 |

复核 PR #131 后修正 1 项 P1 与 4 项 P2。停作业的行为先在本机用官方 Nomad 2.1.1（darwin/arm64，已核对 SHA256，单节点代理，`raw_exec`，两个组的合成作业）测得：

| 作业状态 | `nomad job stop` | 加 `-detach` |
|---|---|---|
| 部署已完成 | 退出 0 | 退出 0 |
| 部署未完成 | 作业停下，**退出 1**，重跑仍是 1 | 退出 0，重跑仍是 0 |
| 任务反复崩溃 | 作业停下，**退出 1**，重跑仍是 1 | 退出 0，重跑仍是 0 |
| 从未注册，或停止后已回收 | 退出 1，`No job(s) with prefix or ID … found` | 相同 |
| 代理连不上 | 退出 1，`Error querying job prefix …` | 相同 |

`-detach` 返回时分配还在运行，崩溃的任务在两次重启之间没有进程但分配仍是 pending，所以 U2 同时等容器与分配结束。停过的作业再执行 `nomad job plan` 退出 1，显示 `Stop: "true" => "false"` 与各组 `1 create`。代理重启后已停的作业没有复活。

| 命令 | 结果 |
|---|---|
| U2 原文对上述真实代理执行，`systemctl`、`docker` 与数据库查询为替身 | 查无作业、部署未完成、重复执行、反复崩溃、正常共 5 种均退出 0，且分配全部结束。代理连不上时退出 1 |
| `check_steps.py --previous b15f8f9` | 退出 0，117 次失败或拒绝均核对了提示文字。新增：部署未完成、反复崩溃、作业已停、Nomad 不可用、容器超时、登录服务停不下、主库已停、主库读不到，U7 失败后从 U2 走完回滚，U5、U6、R2 中断后按提示处理再续做，7 种证书问题与 12 种 HBA 写法 |
| 同上，`--new` 指向 OC02 第二批分支（36 到 41） | 退出 0，该分支尚未合入，合入后须重跑 |
| 说明的 13 个反例：去掉 `-detach`、不等分配结束、U2 要求主库在运行、某项停不下即退出、超时不失败、主库读不到时放行、U7 允许重试、R2 先改名后复制、直接复制到续做目录、W4 不核对配对、签发链、剩余有效期或 samenet | 均退出 1 |
| `check_rollback.py --previous b15f8f9`、`check_nomad.py` | 退出 0 |
| `python3 -B -m unittest discover -s tests` | 退出 0，537 项 |
| `node --test tests/*.test.mjs`、`check_tracker.py`、`octoport_sheet.py` | 退出 0 |
| `gitleaks`（`git archive` 干净树） | 退出 0，0 处命中 |

增量复核后再修正 3 项 P2。先用同一版真实代理确认：作业在运行而 `NOMAD_NAMESPACE` 指向别处时，停止命令回答 `No job(s) with prefix or ID … found` 并退出 1，与作业不存在无法区分。

| 命令 | 结果 |
|---|---|
| U2 原文对真实代理执行，`NOMAD_NAMESPACE` 指向另一命名空间 | 部署未完成与反复崩溃时均退出 0，且分配全部结束。作业被回收后退出 1，设 `JOB_ABSENT=confirmed` 后退出 0 |
| `check_steps.py --previous b15f8f9` | 退出 0（36 到 37）。新增主库进程被挂起（`SIGSTOP`）与连上后没有应答两种情形，U2、U3、R1、W5 均在 40 秒内失败并给出提示，数据没有变化 |
| 说明的 10 个反例：不等 pending 或 running 的分配、停止或查询不带命名空间、查无作业即视为已停、任意值都算确认、U2、U3、R1、W5 去掉限时 | 均退出 1 |
| `python3 -B -m unittest discover -s tests` | 退出 0，539 项 |
| `node --test tests/*.test.mjs`、`check_tracker.py`、`check_nomad.py`、`gitleaks` | 退出 0 |

合入 PR #131 后补上 nomad 与 docker 的限时，并实测主库被挂起时的停库。W4 要求证书与签发者至少还有 30 天有效期，已认可。

停库用一次性特权容器中的真实 systemd 257、PG 19.0 和仓库的 `octo-pg.service`，按 README 原文执行 U4 与 R2：

| 情形 | 停库 | R2 |
|---|---|---|
| 主进程或全部进程被 `SIGSTOP` | systemd 会一并发 `SIGCONT`，1 秒内正常停库，U4 退出 0 | 退出 0 |
| 不归 systemd 管的实例被 `SIGSTOP` | U4 约 10 秒后退出 1。`pg_ctl stop` 61 秒后失败，`kill -CONT` 后正常停库 | 停库后退出 0 |
| 主进程始终不响应（反复挂起） | 120 秒后被强杀，留有 `postmaster.pid`，控制文件仍写着 `shut down`。旧版 U4 报「主库已停」，启动后已确认的 9911 条写入只剩 173 条。现在 U4 与 U8 都退出 1 | 退出 0，原数据原样隔离 |

| 命令 | 结果 |
|---|---|
| U2 原文对真实 Nomad 2.1.1 代理执行，代理被 `SIGSTOP` | 31 秒后退出 1。代理恢复后重跑退出 0，分配全部结束 |
| 同上，真实 docker 命令行连到只接受不应答的套接字 | 16 秒后退出 1，提示无法确认已停 |
| `check_steps.py --previous b15f8f9` | 退出 0（36 到 37），含代理挂起、docker 挂起、主库挂起、崩溃与强制结束 |
| 同上，`--new e313940`（OC02 第二批，36 到 41） | 退出 0，W5 写入两行停用并留有历史，重复执行被拒绝。该分支尚未合入 |
| 说明的 6 个反例：停止命令、分配查询或 `docker ps` 不限时，没有应答当作已停，U4 或 U8 不识别强制结束 | 均退出 1 |
| `python3 -B -m unittest discover -s tests` | 退出 0，540 项 |
| `check_tracker.py`、`gitleaks`、`git diff --check` | 退出 0 |

复核 PR #133 后更正停库丢数据的原因。上表把丢失归因于强制结束，**这个说法不完整**：根因是 `octo-pg.service` 缺 `KillMode=mixed`。systemd 缺省把 `SIGINT` 同时发给 checkpointer，它立即写关闭检查点，其他会话仍可在其后提交，下次启动不重放这些提交。**普通停库也会丢失，首尔现有节点在换上新单元前，每次停库、重启主库或重启主机都有这个风险。** 新单元尚未安装到首尔节点，安装列为首次发布清单第 0 条。

评审实测持续写入时普通停库 126 次丢 6 次，加 `KillMode=mixed` 后 120 次 0 丢失，未在本机重做。本次用 `check_stop.py` 在一次性特权容器的真实 systemd、PG 19.0 与仓库单元上小量核对：

| 情形 | 结果 |
|---|---|
| `mixed`，8 个会话持续写入，按原文执行 U4、U8 共 3 次 | 已确认 394233 条，丢失 0 条 |
| `mixed`，主进程始终不响应，到时限强制结束（时限改为 10 秒） | U4 提示先用 U8 恢复。启动后 193637 条，丢失 0 条 |
| 反例：去掉 `mixed`，同样情形，低频写入 | 已确认 139 条，启动后丢失 98 条。启动前 U4 与 U8 均拒绝 |

仓库内其他停止 PostgreSQL 的地方：

| 位置 | 停法 | 结论 |
|---|---|---|
| `deploy/seoul/octo-pg.service` | systemd，`SIGINT` | 有缺陷，已改为 `mixed` |
| `deploy/staging/lpmm.service` 的 database 角色 | systemd 缺省 `control-group`，但信号是 `SIGTERM` | 不是同一缺陷，checkpointer 不会因 `SIGTERM` 写关闭检查点。同一脚本换成该单元的停止参数停库 12 次（高频、低频写入各 6 次），0 丢失且停库均干净。样本小，未改该单元 |
| `octoport-nomad.service` 的 `KillMode=process` | 只停 Nomad 代理，业务容器继续运行和写库 | 不停主库，本身不丢数据。但停 Nomad 不等于停写入，必须用 U2。重启主机时主库先于 docker 停止，业务可能仍在写，由 `mixed` 保证已确认的写入不丢 |
| `octo-login`、`octo-metrics`、`octo-edge` 单元 | 只是客户端。前两个依赖主库 | 不影响停库。停用主库自启时须一并停用前两个，否则会把主库带起来 |
| README 的 U6、U7、R3、R4，`access/test.sh`、`check_rollback.py` | `pg_ctl -m fast` | 只通知主进程，与 `mixed` 等价 |
| 本机演示：`services.py`、`local_demo.py`、`demo.sh`、`with_pg19.sh`、`run_t44.py`、`check_infra.py` | `pg_ctl`，前两者以 `fast` 停库，`local_demo.py` 停不下时对一次性库改用 `immediate` | 同上。`immediate` 不写关闭检查点，下次启动会重放 |
| 重启与故障用例（`*_restart_test.go`、`pressure_faults_test.go`、`testnet_pg_test.go`） | `pg_ctl` 的 `fast` 或 `immediate` | 同上 |
| CI 的 postgres 服务容器、各检查脚本自建的容器 | `docker stop` 只通知容器的 1 号进程，脚本以 `docker rm --force` 删除 | 数据用完即弃 |
| `deploy/monitoring/compose.yml`、各发布镜像、Terraform | 不运行 PostgreSQL | 不涉及 |

U4、U5、U7、U8、R3、W4 共用同一段核对，不再以 `postmaster.pid` 为依据。实现时发现 `pg_waldump` 只给目录时会任取一段判断段大小，遇到预分配的空段即报错，使正常停库也被拒绝，已改为写明起止段。

| 命令 | 结果 |
|---|---|
| `check_stop.py --rounds 3` | 退出 0，结果见上表。CI 以 `--rounds 10` 运行 |
| `check_steps.py --previous b15f8f9`（36 到 37），本机整套一遍 | **退出 1**。U8 在 `data` 不在原位时的提示已改，用例仍核对旧文字。提示补上「先续做 R2」并更正用例后，只补跑该处及其后的全部步骤，退出 0。整套以 CI 结果为准 |
| 新增情形 | 单元不是 `mixed`，崩溃后有无 pid 文件，到时限强制结束，空闲时强制结束后放行，关闭检查点后还有提交（U4、U5、U7、U8、R3、W4 均拒绝），日志不可读，R4 找回已确认的写入且原数据不变，`docker network` 三个命令被挂起 |
| 说明的 4 个反例：不识别检查点之后的日志、U4 不核对 `KillMode`、R4 不建 `recovery.signal`、W3 查询不限时 | 均退出 1 |
| 单测的反例 | 单元 12 种改法，nomad、docker 限时 17 种写法，数据库限时 9 种，CI 步骤 5 种，均被识别 |
| `python3 -B -m unittest tests.test_seoul_steps tests.test_seoul_container` | 退出 0，20 项。整套单测由 CI 运行 |
| `node --test tests/*.test.mjs`、`check_tracker.py`、`gitleaks`、`git diff --check` | 退出 0 |

首轮反例 13 个，均使检查失败：钱包缺省开启、钱包占用平台网络、改用公网域名、公网边缘指向钱包、开关给到钱包、`ops_backend` 覆盖钱包、只读目录串用、内存超出预留、路由上限缺失、清单缺 wallet、漏测钱包拒启，以及钱包产物混入平台或运营接口。

附件上限的 Go 与网页门禁、变异见 [OC16](OC16.md#附件并发上限)。产物扫描的新反例在修正前的代码上 3 项失败。

## worker 受控出网

2026-12-24。worker 要接真实行情，而它所在的网络没有外网。节点上增加一个只做 SNI 透传的服务，按域名放行 TCP 443，不解密。步骤、中断处理、回滚与局限见[worker 受控出网](../../deploy/seoul/README.md#worker-受控出网)。**没有接触云账号或主机，没有连接交易所。**

- **必须同时改公网入口。** 原 Caddyfile 监听全部地址的 443，出网服务无法启动，容器内已重现。两个公网站点改为只监听节点私网地址。该做法待认可，备选是把 worker 的 443 转到另一端口。
- 作业变量 `market` 没有缺省值，不填或写错即校验失败。`extra_hosts` 只允许出现在 worker，且恰为放行名单。
- 新增指标 `lpmm_egress_up` 与告警 `LPEgressDown`。原有告警看不出只丢了 USDT/USD 汇率来源。

| 命令（linux/amd64 容器，在 arm64 本机模拟执行） | 结果 |
|---|---|
| `check_egress.py` | 退出 0。真实 systemd 与锁定版本的 HAProxy 3.0.31，来源与 DNS 为替身。`multi` 放行 4 个域名，`testnet` 放行 6 个 |
| 同上，拦截 | 名单外域名、无 SNI、明文、80 端口、直连公网、VPC、IMDS、其他容器网段与同网段容器，以及 9 种解析到私网、链路本地、回环或 IPv6 的结果 |
| 同上，恢复 | 域名不存在、DNS 不应答、来源连不上、服务停止与强制结束，恢复后重新放行，指标随之变化 |
| 同上，内存 | 32 路并发各下载 20 MiB，三次峰值 21.5～24.4 MiB，上限 64 MiB。缩小套接字缓冲之前为 61.3 MiB，被检查判为失败 |
| 同上，反例 | 去掉域名、解析结果或来源地址的核对，请求都会通过，检查均能发现。配置漏掉解析核对时单元仍拦截 VPC 地址 |
| `check_nomad.py` | 退出 0，8 项。反例含其他组带 `extra_hosts`、多一个或少一个域名、地址不是网关、`market` 缺失或无效 |
| `caddy adapt`，Caddy 2.11.9 | 公网站点只监听给定地址，运营回环入口不变 |
| `test_seoul_egress` 等 5 个单测文件 | 退出 0，36 项。配置 16 种、单元 9 种改法均被识别 |

`check_egress.py` 与 `check_nomad.py` 已接入 `staging-release`，没有增加检查总数。

尚未验证：首尔节点上的安装事务、主机防火墙、实际 DNS 地址与共存的 Caddy；真实交易所域名；真实 worker 断线后停报停成与自动重连的完整链路，这部分的逻辑与单测在行情任务中；原生 amd64 上的内存峰值与告警规则的 promtool 用例由 CI 给出。

## 改为直接建新库

2026-12-24。用户决定数据库不做兼容，旧测试数据可以丢弃。首尔不再升级旧库，改为停作业、停主库、移走旧数据、建新库、迁移、写入初始数据、换作业与镜像，失败时直接重建。步骤见[建新库与换版](../../deploy/seoul/README.md#建新库与换版)。**本文前面关于旧库升级、备份比对与回滚的结果只作历史记录，相应步骤与脚本已删除。**

- 删除 U1、U3、U5～U8、R1～R4 与 W4 共 11 段命令，以及 `check_rollback.py` 与 `backup_check.sql`，仓库内已无引用。保留 U2 停写入、U4 停主库与停库核对、`KillMode=mixed`。
- 新增 N1 建新库与 N2 分发密钥并启动。主库配置、HBA 与身份映射由 N1 全部写出，钱包一并包含，所以不再需要 W4。证书核对移到 N1。
- **发现原升级步骤在真实节点上走不通**：登录服务的 ACL 使 `/srv/lpmm` 的权限位变成 0710，程序只接受 0700，迁移会被拒绝。已用真实 `setfacl` 核对。N1 先恢复 0700，N2 再加回 ACL。
- 新库会生成新的 `keys.json`，漏装的后端拒绝启动，登录服务的包装密钥也随之改变。N2 负责分发。

| 命令 | 结果 |
|---|---|
| `check_steps.py` | 退出 0，8 段按原文执行，迁移 41 个。含 N1 的 11 种拒绝、迁移与初始数据失败后直接重建、旧数据原样留存、三个本机用户不能互相冒用、钱包 API 以新密钥连上主库 |
| `check_stop.py --rounds 2` | 退出 0，普通停库与强制结束均 0 丢失。旧单元反例丢失 99 条，U4 能够发现 |
| 说明的 3 个反例：N1 不恢复 0700、N2 不更新钱包密钥、HBA 改为 `trust` | 均退出 1 |

尚未验证：首尔节点上的 N1、N2，以及节点旧配置中是否有另外调过的参数。

## 未验证

- 云上主机、SSM 转发、主机防火墙、实际 HBA 与证书、节点可见内存和 Nomad 实际放置。
- 作业只做本机解析，没有经过 Nomad 集群调度。
- EBS 快照的建立与恢复未演练。冷备与 `pg_dump` 只在本机一次性库上演练。`systemctl` 停启、卷隔离和按原订单号核对外部订单没有演练，当前也没有外部场所可核对。
- 原生 linux/amd64 只在 GitHub 运行器上测过，它不是首尔节点。开启钱包前仍须在节点上重跑 `check_container.py`。
- 命令段的实测用替身代替 `systemctl`、`nomad` 和节点上的 `docker ps`。Nomad 的退出码来自本机 `raw_exec` 作业，没有用 docker 驱动、TLS 与 ACL 测过。停库的实测在容器内的 systemd 上完成，不是首尔节点的 Amazon Linux。「始终不响应」用反复挂起主进程模拟，没有测过磁盘卡死。残留用出错的工具模拟，没有断电或强制终止。换快照卷只模拟了卷内容，没有做 EBS 分离与挂载。主机防火墙没有对应命令。
- 新的 `octo-pg.service` 没有装到首尔节点。900 秒的启动时限没有用真实数据量的崩溃恢复测过。首尔节点经只读核对没有 `pg_waldump`，它由 `postgresql19-contrib` 提供，源里有与现装 server 同版本的 `19.0-1.amzn2023.0.1`。安装步骤写在首次发布清单第 0 条，尚未在节点上执行，`dnf` 的实际事务内容未核对。cloud-init 不安装软件包，无须改动。现网附加单元 `octo-pg.service.d/socket.conf` 换单元时须保留。
- 首尔节点此前的停库是否已经丢过数据，没有核对。
- 容器实测用 Docker Desktop 的 Linux 虚拟机，没有经过 Nomad 的 docker 驱动。不可回收内存是采样值，可能漏掉瞬时高点。
- 旧程序由 `b15f8f9` 源码在本机构建，没有使用首尔正在运行的镜像。
- 钱包站点未在浏览器中经预览端口打开。业务验收和人工签收未进行。
