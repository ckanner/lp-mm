# 首尔单机测试环境

这是同一 AWS 账号中的独立测试 VPC。使用模拟资产及合成行情。与[多机环境](../terraform/README.md)分开管理，不复用生产身份、密钥、数据库或状态。单机不能提供故障转移，也不能替代 T43 的多机隔离、恢复演练及外部验收。

## 资源和状态

| 目录 | 管理范围 | 边界 |
| --- | --- | --- |
| [free](free/main.tf) | 10.20.0.0/16、节点与预留隔离子网、路由、IGW、安全组及 SSM 身份 | 无实例、卷、地址、NAT、负载均衡或付费端点。收紧新 VPC 自带的默认安全组 |
| [host](host/main.tf) | 1 台 t3a.large、20 GiB 系统盘、40 GiB 独立 PG 盘、EIP 及关联 | 收费。独立 [edge 安全组](host/edge.tf) 只放行 IPv4 TCP 443，只有节点子网有默认互联网路由 |
| [nomad](nomad/lpmm.nomad.hcl) | 两个站点、两个 API 和一个 worker，另有缺省关闭的钱包站点与 API | 单节点、每个面各用一个内部 Docker 网络、只读独立配置。数据库由 systemd 单独管理 |

账号级 S3 公共访问阻止、首尔默认 EBS 加密与 IMDSv2 强制设置独立于这两套 Terraform。即使退役测试环境也应保留。管理员登录使用 AWS CLI profile `octoport`，实例角色只有五项 SSM 会话权限。不要把管理员凭据复制到节点。基础安全组无入站，只允许发起 TCP 443 连接，不能限制具体域名。应用网络禁止外连，只有 worker 能经节点上的[出网服务](#worker-受控出网)访问名单内的行情域名。

使用 Terraform 1.17.3 和锁定的 AWS provider 6.75.0。状态位于操作者受保护的本机目录，两个根各有独立状态及锁。多人操作前需迁入加密且支持加锁的受控后端。切换电脑或缺失状态时先安全还原，禁止以空状态重建。不要提交状态、二进制计划、账号参数、证书、授权文件或包含真实标识的日志。

在仓库根目录复核现有环境，`BASE` 要指向已初始化的目录。其中 `account.tfvars.json` 只存已核实的 `account_id` 字符串。初次初始化后不要混用两个根的 backend。

```sh
set -eu
umask 077
BASE="${HOME}/.local/state/octoport-seoul-test"
test -s "$BASE/free/terraform.tfstate"
test -s "$BASE/host/terraform.tfstate"
test -s "$BASE/account.tfvars.json"
aws sts get-caller-identity --profile octoport --query Arn
for root in free host; do
  dir="deploy/seoul/$root"
  terraform -chdir="$dir" init -input=false -lockfile=readonly -backend-config="path=$BASE/$root/terraform.tfstate"
  terraform -chdir="$dir" fmt -check -recursive
  terraform -chdir="$dir" validate
  terraform -chdir="$dir" test
  terraform -chdir="$dir" plan -input=false -var-file="$BASE/account.tfvars.json" -out="$BASE/$root/next.tfplan"
  terraform -chdir="$dir" show -no-color "$BASE/$root/next.tfplan"
done
python3 -B deploy/seoul/check_nomad.py
```

`check_nomad.py` 需要 PATH 中有 Nomad 2.1.1，只在本机解析作业，不连接集群。

已建环境两个根都应为零差异。新建前先核对策略、镜像有效性、价格和授权。EC2 与数据卷启用了 prevent_destroy。EIP 关联后的公网地址标志和一次性 user_data 忽略后续变化，另用 SSM 对照实际配置。更换 AMI、修改安全组、变更启动材料后必须重做计划。状态与 plan 中可能包含敏感数据。日常停机保留数据卷及地址，仍有存储费和 IPv4 费。单机停机前先停入口、API、worker，核对未决订单与任务后正常停库。

## 测试域名和构建

仓库只含保留域名示例。用候选提交的干净导出目录构建，在该目录中将 `access/main.go`、`access/page.html`、`edge/Caddyfile`、`nomad/lpmm.nomad.hcl` 的 `example.test` 替换为已核准的测试域。同步替换 Caddyfile 正则中的 `example[.]test`，每个点都要按字面匹配。只允许已核对的 DNS 标签，不能由 HTTP 请求决定允许的域名。核对四处替换、证书和 Caddy 配置后再编译登录模块、运行测试并打包。不要把渲染结果回写 Git。已有节点的 user_data 不随配置自动更新。

在根目录执行 `bash deploy/seoul/access/test.sh`，使用隔离 PG19 和全新的合成账号。CI 在锁定的 PG19 镜像中运行 [ci.sh](access/ci.sh)。主模块的 Go 测试不会自动进入此独立模块。运行时镜像的入口、site.json 和站点静态文件须与发布包逐文件比对，并在私有预览中确认加载的是新入口。

## 节点配置

1. [cloud-init](host/bootstrap.tf) 仅预置配置、任务和单元文本。EIP 绑定后核对 SSM 在线与出站访问。安装 Docker、Nomad 2.1.1 与下表的 PostgreSQL 包，使用 [octo-pg.service](octo-pg.service)，安装后以 `systemctl show -p KillMode --value octo-pg.service` 核对为 `mixed`，缺了它停库可能丢数据。Nomad Linux amd64 官方 ZIP 的 SHA256 为 `073084f7690fdaea756ff1eff8b669b25c3a6c17778f19ae0c47606973ed3f39`。不要使用开发模式。更新已有主机时显式比较文件摘要，cloud-init 不会在每次重启重新分发。cloud-init 不安装任何软件包，三个 PostgreSQL 包须手工安装，版本必须完全相同：

   | 包（x86_64） | 版本 | 用途 |
   | --- | --- | --- |
   | `postgresql19-server` | `19.0-1.amzn2023.0.1` | 主库与停启、初始化工具 |
   | `postgresql19` | 与 server 相同 | `psql` 与导出、恢复工具 |
   | `postgresql19-contrib` | 与 server 相同 | `pg_waldump`。停库、启动、迁移与回滚的核对都要用它，缺了各段会拒绝执行 |

2. 根据 EBS 卷 ID 核对 NVMe 映射。数据盘专用挂载点为 `/srv/lpmm`，数据在其下的 `data`。只允许首次确认空卷后初始化，已有卷必须恢复原状态。主库单元配置 `RequiresMountsFor=/srv/lpmm` 和 `ConditionPathIsMountPoint=/srv/lpmm`。遵循[主库初始化和迁移](../README.md#主库和制品)，先验版本、迁移和模拟数据，禁止自动格式化或重复 seed。
3. 准备下列 Docker internal bridge，手工核对与主机网络不重叠，固定网关为每段 .1，保留 .128/25 作动态分配。各网桥均不发布宿主机端口。主库只监听各网关上的 59871，证书 SAN 覆盖这些 IP。主机防火墙和 HBA 只允许各自 API 或 worker 的单一源地址使用 `lpmm_app` 客户端证书连接。拒绝站点到 PG、跨网桥、宿主机管理端口及 IMDS 的容器访问。先建立网桥再启动主库。

| Docker 网络 | 子网 | 站点 | API / worker |
| --- | --- | --- | --- |
| octoport-platform | 172.28.20.0/24 | .31:8443 | .21:8080 |
| octoport-ops | 172.28.21.0/24 | .32:8443 | .22:8081 |
| octoport-worker | 172.28.22.0/24 | 无 | .23 |
| octoport-wallet | 172.28.24.0/24 | .31:8443 | .21:8082 |

172.28.23.0/24 归监控使用。钱包网络只在开启钱包时需要，步骤见[钱包私有预览](#钱包私有预览)。

4. 准备 [agent.hcl](nomad/agent.hcl) 中的只读目录。机构端用五个，`wallet-site` 和 `wallet-api` 也须先建好，目录不存在时 Nomad 不能启动。各目录按[镜像说明](../docker/README.md)拆分角色，属主 65532:65532，目录 0700、私有文件 0600。API 证书 SAN 与 API IP 匹配，站点证书匹配 `octo-test.example.test` 和 `ops.localhost`。每个后端的 db 使用本桥网关 IP、verify-full 和独立客户端证书。只导入模拟配置。
5. 在隔离端签发 Nomad 专用 CA、server.global.nomad 服务证书和 CLI 客户端证书。服务证书包含 127.0.0.1，私钥不得提交或写入 Terraform。按 agent 配置安装 TLS 文件。经 SSM 在本机执行 `timeout -k 5 30 nomad config validate /etc/nomad.d/agent.hcl`，核对 PG 和 Docker，加载并启动 octoport-nomad.service。配置 CLI 双向 TLS 后首次执行 ACL bootstrap，独立保管管理令牌，发布使用受限令牌。禁止公网开放 4646～4648。
6. 按[镜像说明](../docker/README.md)核对 linux/amd64 的四个发布镜像，用 `images` 对象提供 backend、platform、ops 和 wallet 四个带 sha256 摘要的引用。钱包关闭时也要填写 wallet，缺一个即拒绝。另须填 `market`，取 `multi` 或 `testnet`，没有缺省值，不填或写错时校验失败，且须与出网服务的取值相同。仅运营 API 需独立修补时，可在同一变量文件中另传 `ops_backend` 的完整镜像摘要。该值仅覆盖 ops-api，交易 API 和 worker 保持原摘要。新旧程序内嵌的迁移不同时，旧摘要的运营 API 会拒绝启动，因此**凡是带迁移的升级都必须先清空 `ops_backend`**。镜像须预装或经授权从私有仓库拉取。先在节点运行 `timeout -k 5 30 nomad job validate -namespace=default -var-file=images.vars /opt/octoport/lpmm.nomad.hcl` 和 `timeout -k 5 30 nomad job plan -namespace=default -var-file=images.vars /opt/octoport/lpmm.nomad.hcl`，确认驱动、容量和差异。再经批准发布。带迁移的版本另按[升级与回滚](#升级与回滚)执行。从没有特性开关的版本升级时，**先更新节点上的作业文件，再换镜像**。作业文件须为 platform-api 设置 `LPMM_ENABLE_OTC_DESK` 与 `LPMM_ENABLE_INSTITUTION_CREDIT`，各设一次，只换镜像会按关闭启动，机构客户与交易员无法登录。发布后查看 platform-api 日志中的「特性开关」一行，并在站内请求平台 `/v1/session`，未登录应为 401。返回 503 `DESK_DISABLED` 即为漏配，先改作业文件再重新发布。worker 仅一份，禁止金丝雀。更新前停旧 worker，确认退出且数据库锁释放，未决外单保留原编号和占用。
7. 管理员也可通过 SSM 的 AWS-StartPortForwardingSessionToRemoteHost 文档，转发到节点 127.0.0.1 的 15174，使用本机 15174。按对应 HTTPS origin 测试。核验两站 API 健康、任务就绪、错误 Host 拒绝、交叉访问失败、停机重启、备份还原与告警。行情取自真实来源，按[worker 受控出网](#worker-受控出网)接入，不得把任何网桥改为可联网。

## 首次发布清单

用于首尔环境从现有机构端版本升级到含钱包的版本。命令段 U1～U8、R1～R4 见[升级与回滚](#升级与回滚)，W1～W5 见[钱包私有预览](#钱包私有预览)。域名均为示例，构建前按[测试域名和构建](#测试域名和构建)替换。逐条执行并记录时间与结果，任何一条不符即停止。

**窗口之前，不影响现有服务**

- [ ] 0. **最先做。全部完成之前不得停库、重启主库或重启主机，不得重启或升级 docker，不得卸载 `/srv/lpmm`。** 主库单元 `Requires=docker.service`，重启 docker 会连带重启主库。旧单元缺 `KillMode=mixed`，每次停库或重启都可能丢掉已确认的写入，原因见 [U4](#升级顺序)。先换单元，消除风险之后再装 `pg_waldump`。以下以 root 依次执行，都不需要重启主库：
  1. 记下 `systemctl show -p MainPID,ActiveEnterTimestamp octo-pg.service` 的输出，供最后比对。
  2. 核对现网 `/etc/systemd/system/octo-pg.service` 与仓库旧版（`git show cceb2a3:deploy/seoul/octo-pg.service`）的摘要一致。不一致说明节点上另有改动，停下，合并进新单元并复核后再继续。
  3. 备份旧单元，只把新的 [octo-pg.service](octo-pg.service) 覆盖到 `/etc/systemd/system/octo-pg.service`，核对摘要。**保留附加单元 `/etc/systemd/system/octo-pg.service.d/socket.conf`，不要删除或覆盖 `octo-pg.service.d` 目录。** 它在主库每次启动后给登录服务授权套接字，丢了它，下次启动主库后无法登录。先与 [access/socket.conf](access/socket.conf) 核对内容，不同时停下查明原因。
  4. 执行 `systemctl daemon-reload`，再执行 `systemctl show -p KillMode,DropInPaths,ExecStartPost octo-pg.service`。`KillMode` 须为 `mixed`，`DropInPaths` 须含上述 `socket.conf`，`ExecStartPost` 须同时有 `pg_isready` 与 `setfacl` 两条。
  5. 执行 `rpm -q --qf '%{NAME} %{EPOCHNUM}:%{VERSION}-%{RELEASE}.%{ARCH}\n' postgresql19 postgresql19-server`，两包的版本须同为 `19.0-1.amzn2023.0.1.x86_64`。不同时停下，先改定要安装的版本，**contrib 必须与 server 完全相同**。
  6. 预览 `dnf install --assumeno postgresql19-contrib-19.0-1.amzn2023.0.1.x86_64`。它不安装，末尾会提示操作已中止并以非零退出，属正常，以列出的事务为准：**只能有新装，出现任何升级、降级、重装或删除即停下**，不论是哪个包，尤其是 `docker`、`containerd`、`systemd` 与 `postgresql19`。找不到该版本时也停下，不要换版本，不要加 `--allowerasing`。
  7. 预览无误后执行 `dnf install postgresql19-contrib-19.0-1.amzn2023.0.1.x86_64`，确认前再核对一次事务与预览相同。
  8. 执行 `rpm -q --qf '%{NAME} %{EPOCHNUM}:%{VERSION}-%{RELEASE}.%{ARCH}\n' postgresql19 postgresql19-server postgresql19-contrib`，三包的版本须一致。`pg_waldump --version` 与 `postgres --version` 都须为 19.0。
  9. 再执行第 1 步的命令，输出须不变，证明主库没有被重启。
- [ ] 1. 候选提交的 CI 全部通过，记下提交、四个镜像摘要、`SHA256SUMS` 摘要与迁移数 `WANT`（预计 43，以该提交的迁移文件数为准）。
- [ ] 2. 用当前运行版本的提交运行 `check_rollback.py` 与 `check_steps.py`，均退出 0。
- [ ] 3. 传到节点暂存目录并核对摘要：新作业文件、`agent.hcl`、`images.vars`、`backup_check.sql`、新程序，以及第 6 条的核对脚本。脚本按仓库内的相对路径读取另外 4 个文件，须从候选提交原样导出、保持目录结构：`deploy/seoul/check_container.py`、`scripts/local_demo.py`、`deploy/seoul/access/ci.sh`、`deploy/docker/site.Dockerfile`、`deploy/seoul/nomad/lpmm.nomad.hcl`。`images.vars` 填四个带摘要的镜像与 `market = "multi"`，不设 `ops_backend`，`wallet_enabled` 为 false。旧作业文件、变量文件与镜像另存。
- [ ] 4. 执行 W1，得到钱包 API 与钱包站点**两套服务证书**、钱包 API 的客户端证书，以及 SAN 增加 172.28.24.1 的主库证书。
- [ ] 5. 执行 W2，建好两个只读目录。`wallet-api` 有 `ca`、`crt`、`key`、`client.crt`、`client.key`、`keys.json`、`db` 共 7 个文件，`wallet-site` 有 `ca`、`crt`、`key` 共 3 个，属主 65532，目录 0700，文件 0600。
- [ ] 6. 选低峰时段，在节点上从第 3 条导出的目录用本次镜像运行 `python3 -B deploy/seoul/check_container.py --native --backend <backend 镜像> --wallet <wallet 镜像>`，未通过不得开启钱包。节点上须有 Python 3.11 以上、`openssl`、`docker` 与 Nomad 2.1.1，并已装好本次的 backend、wallet 镜像，以及 `ci.sh` 中的 postgres 与 `site.Dockerfile` 中的 node 两个带摘要的镜像。缺后两个时脚本会从公开仓库拉取。它临时使用 172.28.24.0/24，**必须在 W3 之前运行**，建网后会因网段重叠而失败。
- [ ] 7. 执行 W3，建立 172.28.24.0/24 的 internal 网络。配置[主机防火墙](#钱包私有预览)并核对。
- [ ] 8. 用 `timeout -k 5 30 nomad node status -namespace=default -self` 核对节点可见内存不少于 7840 MiB，不足先扩容。
- [ ] 9. 记录成交、分录与各账户余额。执行 U1，空间不足即取消本次窗口。
- [ ] 10. 按[worker 受控出网](#worker-受控出网)第 1～4 步安装出网服务，**先不启动**。

**窗口之内**

- [ ] 11. 执行 U2 停全部写入，看到「业务进程已全部停止」才继续，此后不得重启主机。
- [ ] 12. 执行 U3、U4、U5，把摘要存到主机以外。
- [ ] 13. 执行 U6，两份备份都通过后建立加密快照，等快照完成。
- [ ] 14. 执行 U7，版本等于 `WANT`。**失败时不要重试或手工改库**，按[回滚](#回滚)从 U2 开始。此时主库已停，U2 报「主库已停」属正常，新作业没有发布过，可以跳过 R1 的 `upgraded` 导出，接着执行 U4、R2、R3、U8。
- [ ] 15. 原主库证书与私钥改名留存，安装新的一对，执行 W4 核对证书并加入监听与 HBA 条目，再执行 U8。W4 拒绝时主库配置没有改动。在主库上查询 `SELECT line_number, error FROM pg_hba_file_rules WHERE error IS NOT NULL`，应返回 0 行。
- [ ] 16. 停发开关按裁定处理：要写入则执行 W5，不写入则记录「缺行，保持停用」。
- [ ] 17. 按[worker 受控出网](#worker-受控出网)第 5～7 步换上只监听节点私网地址的公网入口配置，启动出网服务并核对。公网入口此时仍停着。
- [ ] 18. 换上新的 `agent.hcl`，重启 `octoport-nomad.service`，核对节点就绪。
- [ ] 19. 换上新作业文件，validate、plan。作业在 U2 停过，所以 plan 会显示 `Stop: "true" => "false"`，五个机构端组各为 `1 create`，**属正常，不是新增了组**。`timeout -k 5 30 nomad job plan -namespace=default` 退出 1 表示有变化，不是失败，退出 124 才是没有应答。除此之外只应改变镜像、已核准的开关，以及 worker 的 `--market` 与 `extra_hosts`，不应出现钱包组。核对后按计划索引发布。**从此刻起恢复备份会丢失新写入。**
- [ ] 20. worker 就绪，「特性开关」两项为 true，平台 `/v1/session` 未登录为 401。启动登录与采集服务，用实际登录、原单与余额核对第 9 条的记录。
- [ ] 21. 启动公网入口，从 `https://octo-test.example.test/app` 与 `https://octo-ops.example.test/app` 各登录一次。

**稳定之后，另作一次变更**

- [ ] 22. 以 `-var wallet_enabled=true` 重新 validate、plan，只应新增 wallet-api 与 wallet-site，核对后发布。
- [ ] 23. 按[钱包私有预览](#钱包私有预览)第 5、6 条核对页面、状态码、错误 Host 与公网不可达。
- [ ] 24. **不得对外开放钱包。** 前置条件是 KYC 附件按来源限流，或先登录再收附件，由 OC06 完成。

## 升级与回滚

以下结论来自 [check_rollback.py](check_rollback.py) 的实测，使用真实 PostgreSQL 19.0、旧版本真实程序和本机一次性库，没有接触本环境。发布前用当前运行版本重跑：

```sh
LPMM_TEST_PG_BIN=/absolute/path/to/pg19/bin python3 -B deploy/seoul/check_rollback.py --previous <当前运行版本的提交>
```

PATH 中还需要 PostgreSQL 19 的 `pg_dump`、`pg_dumpall`、`pg_restore` 和任意版本的 `psql`。旧版 `pg_dump` 不能导出 19 的库。

| 情形 | 实测结果 |
| --- | --- |
| 先换新程序、后迁移 | 新 worker 与两个 API 都拒绝启动 |
| 旧进程未停就迁移 | 迁移照样成功。旧连接上仍能查单和成交，约数秒内旧 worker 退出，之后不再报价。连接重建后业务一律 503。**健康检查始终 200，看不出异常** |
| 迁移后换回旧程序 | 全部角色拒绝启动，提示核对「数据库、版本」。`ops_backend` 指向旧摘要同样如此 |
| 只执行新增迁移的降级 SQL | 账务不变，但版本记录和库内检查函数仍是新版，**新旧程序都无法启动** |
| 已有任何钱包账户时降级 | 数据库拒绝（LP007），余额为零也一样 |
| 恢复升级前的冷备 | 旧程序完全可用，**升级后的写入全部丢失** |
| 恢复升级前的 `pg_dump` 与角色导出 | 迁移指纹、逐币配平、余额与各表行数与原库一致，旧 worker 可以启动 |
| 新 worker 启动后不发任何请求 | 每分钟仍写一条 `recon_cuts` 和 `recon_runs` |
| 两套独立库同时在线 | **两个 worker 都能启动**。同一套库的第二个 worker 会被拒绝 |

因此**单独换回旧镜像不是回滚**，三个后端角色必须同时换到新镜像。

### 命令段的用法

- 每段标题写明编号和执行用户，存成文件后单独执行，例如 `sudo -u lpmm env B=/srv/lpmm/backup-<时间> bash U5.sh`。**不要逐行粘贴到交互终端**，否则某行失败后，余下各行仍会在外层终端继续执行。
- 每段先核对变量、目录和数据库状态，再改动数据。变量为空、目录缺失或目标已存在时立即失败，不改动任何数据，并打印「停止：」加原因与下一步。按提示处理，不要跳过核对行。U2 例外：它把每一项都停一遍，再逐项列出没有停下的。
- 本文的 Nomad 作业与节点命令，包括只写作 validate、plan、run 的步骤，一律带 `-namespace=default`，避免 `NOMAD_NAMESPACE` 把命令引到别处。除发布用的 run 以外一律由 `timeout` 限定时间，退出 124 或 137 表示没有应答，不能当作成功或已停。各命令的上限如下，由单测核对：

  | 命令 | 上限（秒） |
  | --- | --- |
  | `nomad` | 30 |
  | `docker` | 15 |
  | `docker network create` | 60 |
  | `psql` | 600 |
  | `statement_timeout` | 300 |
  | `pg_dumpall` | 60 |
  | `pg_dump` | 1800 |

- 以 lpmm 执行的段落使用 PostgreSQL 19.0 工具。改动 README 的命令后运行 `python3 -B deploy/seoul/check_steps.py --previous <当前运行版本的提交>`，它从本文取出各段，在一次性 PG19 容器中按原文执行，并核对各种拒绝情形。改动 `octo-pg.service` 或停库核对后再运行 `python3 -B deploy/seoul/check_stop.py`，它在一次性特权容器内用真实 systemd 停库并核对已确认的写入。两者都需要 Docker，每次 PR 由 `staging-release` 检查运行。

### 中断后的残留

断线、磁盘写满或主机故障会让某一段停在半途。**现场不要执行 `rm -r`**，也不要手工补做剩余的命令。残留一律改名保留，后缀用 `.bad-<时间>`，占用的空间不够时先扩容，清理另作一次经批准的变更。

| 中断的段 | 会留下什么 | 处理方法 |
| --- | --- | --- |
| U3 | 没有 `SHA256SUMS` 或没有打印 `B=` 的备份目录 | 不使用，重跑 U3 会另建目录 |
| U5 | 不完整的 `$B/data.partial` | 主库没有改动。改名为 `$B/data.bad-<时间>` 后重跑 U5 |
| U6 | `$B/restore`，可能还有端口 59872 的临时实例 | 以 lpmm 对 `$B/restore/cold/data` 或 `$B/restore/dump/data` 执行 `pg_ctl -w -D <数据目录> -m fast stop`，把 `restore` 改名后重跑 U6 |
| U7 | 可能已迁移一部分的 `data`、`$B/migrate.log`，可能还有只接受本机套接字的主库 | **不重试，不改库**，从[回滚](#回滚)第 1 步开始。U4 发现残留的主库进程时会提示停止命令 |
| R1 | 不完整的 `/var/lib/octoport-compare/<PHASE>` | 改名后重跑 R1 |
| R2，复制中断 | 不完整的 `/srv/lpmm/data.copying`，原数据仍是 `data` | 改名为 `data.copying.bad-<时间>` 后重跑 R2 |
| R2，复制后、改名前或两次改名之间中断 | 完整的 `/srv/lpmm/data.restoring`。两次改名之间没有 `data`，原数据是最新的 `isolated-<时间>` | 直接用同一个 `B` 重跑 R2，它从断点续做。**续做之前不要启动主库，也不要新建 `data`** |
| R3 | `$B/rollback-actual`，可能还有只接受本机套接字的主库 | 执行 U4，把 `rollback-actual` 改名后重跑 R3 |

钱包各段的残留由 W1、W2、W4 自己提示，W4 的还原方法写在它后面。U2、U4、U8 可以直接重跑。

### 升级顺序

**维护期间不要重启主机。** 主库、登录服务和公网入口都是开机自启，Nomad 也会恢复未停止的作业，重启等于在备份之后重新放开写入。意外重启后，先重新执行第 2 步，再从第 3 步重做备份，之前的备份作废。

1. 预先核对四个新镜像的摘要、作业文件中 platform-api 的两个开关，并清空 `ops_backend`。保留旧镜像、旧作业文件和旧变量文件。预先记录成交、分录和各账户余额供升级后比对。**停写入之前执行 U1**：数据盘剩余空间至少为数据目录的 4 倍，用于归档、冷备和两份恢复副本，不足即停止，先扩容或移走旧备份。
2. **停全部写入**：执行 U2，依次停公网入口、登录、采集和 Nomad 作业，等容器与分配全部结束，再确认主库没有业务连接。某一项停不下时其余各项照停，最后逐项列出并失败。登录服务不受 Nomad 管理，也不检查库版本，不停就会继续写入会话和用户。未决外单保留原编号和占用。
3. **备份**，顺序固定：U3 先确认没有业务连接再导出，U4 干净停库，U5 最后冷备。冷备或快照必须在停库之后做。把 U3 打印的摘要另存到主机以外。
4. **恢复核对**：U6 把两种备份都恢复到隔离目录，用不同的套接字目录和端口，逐行比较。通过后再为数据盘建立独立加密快照，它与冷备同一时点，并且包含备份目录。同一时点的 `keys.json`、证书和登录服务密钥一并保管。备份目录中的 `taken-at` 就是回滚能回到的时点。
5. **迁移**：执行 U7。维护命令只接受本机套接字模式，所以该段临时以 `listen_addresses=''` 启动主库，完成后停库。`WANT` 是**本次程序的迁移数**，即发布提交中 `backend/db/migrations/*.sql` 的文件数，首尔首次发布预计为 43，以实际提交为准。不要重跑 seed。然后用 U8 恢复正常监听，并再次确认登录服务仍是停止的。
6. **先更新节点上的作业文件，再换镜像**。`wallet_enabled` 保持 false，此时五个组与旧作业相同，只有镜像、开关和 worker 的行情来源按计划变化。先 validate、plan，再发布。**发布新作业后，新 worker 立即开始写库**，见[回滚](#回滚)。
7. **逐组确认**：worker 就绪后看 platform-api 的「特性开关」日志，再看 ops-api 与两个站点。重启登录和采集服务。用实际登录、查原单、余额和第 1 步的记录核对，不以健康检查代替。全部通过后恢复公网入口。
8. 观察稳定后，另作一次变更开启钱包。

**U1 核对空间**（lpmm，停写入之前）

```sh
set -eu
fail() { echo "停止：$1" >&2; exit 1; }
DATA=/srv/lpmm/data
test -s "$DATA/PG_VERSION" || fail "$DATA 不是主库数据目录。核对数据盘是否已挂到 /srv/lpmm"
used=$(du -sk "$DATA" | cut -f1)
free=$(df -Pk /srv/lpmm | awk 'NR == 2 { print $4 }')
command -v pg_waldump >/dev/null ||
  fail "缺少 pg_waldump，不要停写入。按首次发布清单第 0 条安装与 postgresql19-server 完全同版本的 postgresql19-contrib，再重跑 U1"
for tool in pg_controldata pg_ctl pg_dump pg_dumpall pg_restore initdb psql; do
  command -v "$tool" >/dev/null || fail "缺少 $tool，不要停写入。安装 PostgreSQL 19.0 的服务端与附带工具，再重跑 U1"
done
echo "数据目录 $used KiB，至少需要 $((used * 4)) KiB，剩余 $free KiB"
if [ "$free" -lt "$((used * 4))" ]; then
  fail "空间不足，不要停写入。先扩容或移走旧备份，再重跑 U1"
fi
```

**U2 停写入**（root，先按[节点配置](#节点配置)第 5 步配置 Nomad 命令行的 TLS 与令牌）

`JOB_ABSENT` 平时不设。Nomad 查无作业时本段照停其余服务但退出 1，因为连错节点、令牌无权查看也会得到同样的回答。只有核对过连接的是本节点，并确认作业从未发布，或停止已久、记录已被 Nomad 回收时，才以 `JOB_ABSENT=confirmed` 重跑。业务容器仍须为空。

Nomad 或 docker 被挂起时，命令不会报错，只会一直等，所以每条都限定时间。没有应答按「没有接受停止命令」或「无法确认已停」处理，其余服务照停，本段退出 1。停止命令超时后可能仍会生效，重跑 U2 不会有副作用。

```sh
set -eu
JOB_ABSENT="${JOB_ABSENT:-}"
bad=
warn() { echo "停止：$1" >&2; bad=1; }
# 每一项都要停，某一项报错不影响其余各项，最后按实际状态判定。
for unit in octo-edge octo-login octo-metrics; do
  systemctl stop "$unit.service" || echo "停止 $unit 时报错，继续停其余各项"
done
# 部署未完成或任务反复崩溃时，不带 -detach 会停掉作业却退出 1，重跑仍是 1。
job=known
answer=$(timeout -k 5 30 nomad job stop -namespace=default -detach octoport-test 2>&1) ||
  case "$answer" in *'No job(s) with prefix or ID'*) job=absent ;; *) job=unknown ;; esac
echo "$answer"
if [ "$job" = unknown ]; then
  warn "Nomad 没有接受停止命令，或 30 秒内没有应答。查 octoport-nomad.service 与命令行的 TLS、令牌，修好后重跑 U2"
elif [ "$job" = absent ] && [ "$JOB_ABSENT" = confirmed ]; then
  echo "Nomad 查无作业，操作者已确认属预期"
elif [ "$job" = absent ]; then
  # 连错节点、令牌无权查看时也是这个回答，不能当作已停。
  job=unknown
  warn "Nomad 查无 octoport-test，不能认定已停。核对 NOMAD_ADDR 与令牌，执行 timeout -k 5 30 nomad node status -namespace=default -self 确认是本节点。确认作业从未发布，或停止后已被回收，再以 JOB_ABSENT=confirmed 重跑 U2"
fi
for unit in octo-edge octo-login octo-metrics; do
  state=$(systemctl is-active "$unit.service" || true)
  case "$state" in inactive | failed | unknown) ;; *) warn "$unit 仍为 $state。查 journalctl -u $unit，停下后重跑 U2" ;; esac
done
# 容器名为 run-<分配编号>，最长 60 秒退出。崩溃的任务在两次重启之间没有容器，所以还要等分配结束。
left=
silent=
SECONDS=0
for _ in $(seq 90); do
  left=$(timeout -k 5 15 docker ps --quiet --filter name=^run-) || silent="docker"
  if [ "$job" = known ] && [ -z "$silent" ]; then
    left="$left$(timeout -k 5 15 nomad job allocs -namespace=default -t '{{range .}}{{if or (eq .ClientStatus "running") (eq .ClientStatus "pending")}} {{.ID}}{{end}}{{end}}' octoport-test 2>&1)" ||
      silent="nomad"
  fi
  if [ -z "$left" ] || [ -n "$silent" ] || [ "$job" = unknown ] || [ "$SECONDS" -ge 90 ]; then break; fi
  sleep 1
done
if [ -n "$silent" ]; then
  echo "$left"
  warn "无法确认已停：$silent 报错，或 15 秒内没有应答。查 docker.service 与 octoport-nomad.service，恢复后重跑 U2"
elif [ -n "$left" ]; then
  warn "仍有业务容器或未结束的分配：$left。执行 timeout -k 5 30 nomad job status -namespace=default octoport-test 与 timeout -k 5 15 docker ps 查看，停下后重跑 U2"
fi
# 主库可读时确认没有连接，不可读时确认它已停。进程被挂起时连接不会报错只会一直等，所以限定时间。
clients=
for _ in $(seq 10); do
  clients=$(PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=5s' timeout -k 5 15 \
    runuser -u lpmm -- psql -X -qAt -h /srv/lpmm -p 59871 -U lpmm_test -d postgres \
    -c "SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()") || clients=unreadable
  case "$clients" in 0 | unreadable) break ;; esac
  sleep 1
done
case "$clients" in
0) echo "主库可读，业务连接为 0" ;;
unreadable)
  state=$(systemctl is-active octo-pg.service || true)
  running=$(grep -lx postgres /proc/[0-9]*/comm 2>/dev/null || true)
  case "$state" in inactive | failed | unknown) ;; *) running="$running $state" ;; esac
  if [ -z "$running" ]; then echo "主库已停"; else warn "主库仍在运行但读不到，或 15 秒内没有应答。用 ps -C postgres -o pid,stat,args 查看，正在恢复时稍后重跑 U2。状态为 T 是被挂起，先查明原因。仍读不到时执行 U4 再重跑 U2"; fi ;;
*) warn "还有 $clients 个数据库连接。查 pg_stat_activity 找到来源，停下后重跑 U2" ;;
esac
if [ -n "$bad" ]; then echo "没有全部停止，不要继续下一步" >&2; exit 1; fi
echo "业务进程已全部停止"
```

**U3 导出**（lpmm，`CHECK` 指向预先放到节点上的 [backup_check.sql](backup_check.sql)，它只读，输出迁移指纹、逐币配平、余额摘要和每张表的行数）

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
CHECK=/opt/octoport/backup_check.sql
test -s "$CHECK" || fail "缺少 $CHECK。先从仓库 deploy/seoul 传到节点"
test -d /srv/lpmm/data || fail "/srv/lpmm/data 不存在。核对数据盘是否已挂好"
B="/srv/lpmm/backup-$(date -u +%Y%m%dT%H%M%SZ)"
test ! -e "$B" || fail "$B 已存在。等一秒后重跑 U3"
clients=$(PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=5s' timeout -k 5 15 \
  psql -X -qAt -h /srv/lpmm -p 59871 -U lpmm_test -d postgres \
  -c "SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()") ||
  fail "读不到主库，或 15 秒内没有应答。查 octo-pg.service，已停时用 U8 启动，没有应答时先查明原因，再重跑 U3"
if [ "$clients" != 0 ]; then fail "还有 $clients 个连接。先执行 U2 停全部写入"; fi
trap 'echo "U3 未完成，不要使用 $B。查明上面的报错后重跑 U3，会另建目录" >&2' EXIT
mkdir "$B"
date -u +%FT%TZ > "$B/taken-at"
PGCONNECT_TIMEOUT=5 timeout -k 5 1800 pg_dump -h /srv/lpmm -p 59871 -U lpmm_test -Fc -f "$B/lpmm.dump" postgres ||
  fail "导出失败，或超过 30 分钟"
# 单库归档不含角色，缺了它归档无法恢复。
PGCONNECT_TIMEOUT=5 timeout -k 5 60 pg_dumpall -h /srv/lpmm -p 59871 -U lpmm_test --globals-only -f "$B/globals.sql" ||
  fail "导出角色失败，或超过 1 分钟"
PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=300s' timeout -k 5 600 \
  psql -X -qAt -v ON_ERROR_STOP=1 -h /srv/lpmm -p 59871 -U lpmm_test -d postgres -f "$CHECK" > "$B/expected" ||
  fail "读取核对结果失败，或超过 10 分钟"
grep -qx 'unbalanced 0' "$B/expected" || fail "账本不平，不得升级。交负责人核对，恢复服务"
(cd "$B" && sha256sum lpmm.dump globals.sql expected taken-at > SHA256SUMS && cat SHA256SUMS)
trap - EXIT
echo "B=$B"
```

**U4 停主库**（root）

```sh
set -eu
fail() { echo "停止：$1" >&2; exit 1; }
# 停库是否干净。控制文件写着 shut down 还不够：最新检查点之后若还有日志，启动时不会重放。
ending() {
  control=$(LC_ALL=C pg_controldata /srv/lpmm/data) || return 1
  if [ "$(echo "$control" | sed -n 's/^Database cluster state: *//p')" != "shut down" ]; then echo recover; return; fi
  at=$(echo "$control" | sed -n 's/^Latest checkpoint location: *//p')
  first=$(echo "$control" | sed -n "s/^Latest checkpoint's REDO WAL file: *//p")
  # 起止段都要写明：只给目录时它会任取一段判断段大小，遇到预分配的空段就报错。
  last=$(ls /srv/lpmm/data/pg_wal | grep -E "^${first%????????????????}[0-9A-F]{16}$" | tail -n 1) || return 1
  # 读到日志末尾时 pg_waldump 总会报错退出，只看它读出的记录。
  records=$(pg_waldump -p /srv/lpmm/data/pg_wal -s "$at" "$first" "$last" 2>/dev/null || true)
  case "$records" in *$'\n'*) echo lost ;; *CHECKPOINT_SHUTDOWN*) echo clean ;; *) return 1 ;; esac
}
clean() {
  if [ -n "$(grep -lx postgres /proc/[0-9]*/comm 2>/dev/null || true)" ]; then fail "仍有 postgres 进程。执行 U4 停库后再继续"; fi
  case "$(ending || echo unreadable)" in
  clean) ;;
  recover) fail "主库没有正常停止。先执行 U8 让它恢复，再执行 U4，然后继续。启动不了时交负责人，回滚中改用换快照卷" ;;
  lost) fail "控制文件写着 shut down，最新检查点之后却还有日志。启动不会重放它们，会丢掉已确认的写入。不要执行 U8，不要重启主机，按「停库后仍有日志」处理" ;;
  *) fail "读不到控制文件或日志，无法判断停库是否干净。不要启动，data 不在原位时先续做 R2，否则核对数据盘、pg_controldata 与 pg_waldump 后重跑" ;;
  esac
}
# 旧单元没有 KillMode=mixed，停库时可能丢掉已确认的写入。
mode=$(systemctl show -p KillMode --value octo-pg.service)
if [ "$mode" != mixed ]; then
  fail "octo-pg.service 的 KillMode 为 $mode，不是 mixed。不要停库，不要重启主机，按首次发布清单第 0 条换上新单元后重跑 U4"
fi
systemctl stop octo-pg.service || echo "停止 octo-pg 时报错，按实际状态判定"
state=$(systemctl is-active octo-pg.service || true)
case "$state" in inactive | failed | unknown) ;; *) fail "主库仍为 $state。查 journalctl -u octo-pg，停下后重跑 U4" ;; esac
left=
for _ in $(seq 10); do
  left=$(grep -lx postgres /proc/[0-9]*/comm 2>/dev/null || true)
  if [ -z "$left" ]; then break; fi
  sleep 1
done
if [ -n "$left" ]; then
  fail "仍有 postgres 进程，多为中断的 U6、U7 或 R3 留下。用 ps -C postgres -o pid,stat,args 找到数据目录，以 lpmm 执行 pg_ctl -w -D <数据目录> -m fast stop 后重跑 U4。状态为 T 时先对主进程执行 kill -CONT"
fi
clean
echo "主库已停"
```

**停库为什么会丢数据。** systemd 缺省的 `KillMode=control-group` 把 `SIGINT` 同时发给主库的每个进程。主进程收到后先断开会话，再让 checkpointer 写关闭检查点。checkpointer 直接收到 `SIGINT` 时会立刻写关闭检查点，这时其他会话还能提交。控制文件于是写着 `shut down`，下次启动不重放之后的日志，客户端已经收到成功的提交就此丢失。这**不需要主库挂起或超时，普通停库就会发生**。单元加上 `KillMode=mixed` 后只有主进程收到 `SIGINT`。

| 停库方式，持续写入时 | 缺 `KillMode=mixed` | 有 `KillMode=mixed` |
| --- | --- | --- |
| 普通停库，PR #133 评审实测 | 126 次中 6 次丢失 | 120 次 0 丢失 |
| 主进程始终不响应，到时限后被强制结束 | 可能丢失。一次实测已确认 9911 条，启动后剩 173 条 | 控制文件不是 `shut down`，U4 要求先用 U8 恢复，重放日志后不丢失 |

**首尔现有节点在换上新单元之前，每次停库、重启主库或重启主机都有这个风险。** 重启主机时业务容器可能还在写库，因为 docker 晚于主库停止。之前是否丢过数据只能用业务记录核对。

主库进程只是被挂起（`SIGSTOP`）时，systemd 会让它继续运行，随后正常停库。被挂起但不归 systemd 管的实例，`pg_ctl stop` 会一直等到失败，须先 `kill -CONT`。

U4、U5、U7、U8、R3、W4 用同一段核对停库是否干净：控制文件恰为 `shut down`，并且用 `pg_waldump` 从最新检查点读起只有关闭检查点一条记录。残留的 `postmaster.pid` 不作依据，空闲时被强制结束、之后没有日志的主库可以继续。

单元与 [PostgreSQL 19 官方示例](https://www.postgresql.org/docs/19/server-start.html)的差异：

| 参数 | 官方 | 本单元 | 取舍 |
| --- | --- | --- | --- |
| `KillMode`、`KillSignal`、`Restart` | `mixed`、`SIGINT`、`on-failure` | 相同 | 另设 `RestartSec=10`，避免连续重启 |
| `Type` | `notify` | `simple` 加 `ExecStartPost` | `notify` 要求服务端以 `--with-systemd` 编译，节点安装的包尚未核对。改为等 `pg_isready` 成功才算启动完成 |
| `TimeoutSec` | `infinity` | 启动 900 秒，停止 120 秒 | 启动原为 50 秒，崩溃恢复较久时会被中途结束，反复从头恢复。停止到时后强制结束，在 `mixed` 下由下次启动重放日志，不丢数据，所以不无限等待，以免重启主机时卡住 |
| `ExecReload` | `kill -HUP` | 不设 | 改配置都在停库后进行，需要时用 `pg_ctl reload` |
| `After` | `network-online.target` | `docker.service` | 主库监听 docker 网桥地址，须等网桥建立 |

**U5 冷备**（lpmm，须设 `B`）

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
B="${B:?先设为 U3 打印的备份目录}"
case "$B" in /srv/lpmm/backup-?*) ;; *) fail "B 不是备份目录：$B。改用 U3 打印的 B= 一行" ;; esac
test -d "$B" || fail "备份目录 $B 不存在。改用 U3 打印的 B= 一行"
# 停库是否干净。控制文件写着 shut down 还不够：最新检查点之后若还有日志，启动时不会重放。
ending() {
  control=$(LC_ALL=C pg_controldata /srv/lpmm/data) || return 1
  if [ "$(echo "$control" | sed -n 's/^Database cluster state: *//p')" != "shut down" ]; then echo recover; return; fi
  at=$(echo "$control" | sed -n 's/^Latest checkpoint location: *//p')
  first=$(echo "$control" | sed -n "s/^Latest checkpoint's REDO WAL file: *//p")
  # 起止段都要写明：只给目录时它会任取一段判断段大小，遇到预分配的空段就报错。
  last=$(ls /srv/lpmm/data/pg_wal | grep -E "^${first%????????????????}[0-9A-F]{16}$" | tail -n 1) || return 1
  # 读到日志末尾时 pg_waldump 总会报错退出，只看它读出的记录。
  records=$(pg_waldump -p /srv/lpmm/data/pg_wal -s "$at" "$first" "$last" 2>/dev/null || true)
  case "$records" in *$'\n'*) echo lost ;; *CHECKPOINT_SHUTDOWN*) echo clean ;; *) return 1 ;; esac
}
clean() {
  if [ -n "$(grep -lx postgres /proc/[0-9]*/comm 2>/dev/null || true)" ]; then fail "仍有 postgres 进程。执行 U4 停库后再继续"; fi
  case "$(ending || echo unreadable)" in
  clean) ;;
  recover) fail "主库没有正常停止。先执行 U8 让它恢复，再执行 U4，然后继续。启动不了时交负责人，回滚中改用换快照卷" ;;
  lost) fail "控制文件写着 shut down，最新检查点之后却还有日志。启动不会重放它们，会丢掉已确认的写入。不要执行 U8，不要重启主机，按「停库后仍有日志」处理" ;;
  *) fail "读不到控制文件或日志，无法判断停库是否干净。不要启动，data 不在原位时先续做 R2，否则核对数据盘、pg_controldata 与 pg_waldump 后重跑" ;;
  esac
}
DATA=/srv/lpmm/data
test -s "$DATA/PG_VERSION" || fail "$DATA 不是主库数据目录。核对数据盘是否已挂好"
(cd "$B" && sha256sum -c --quiet SHA256SUMS) || fail "备份摘要不符。先核对 B 是否为本次备份，确实损坏时停止升级并从 U3 重做"
clean
test ! -e "$B/data" || fail "冷备已存在，不要重做。接着执行 U6"
test ! -e "$B/data.partial" ||
  fail "上次冷备中断，留下不完整的副本。执行 mv $B/data.partial $B/data.bad-$(date -u +%Y%m%dT%H%M%SZ) 后重跑 U5"
cp -a "$DATA" "$B/data.partial" || fail "复制失败，主库数据没有改动。查明原因后重跑 U5，按提示处理残留"
sync
mv "$B/data.partial" "$B/data"
echo "冷备完成"
```

**U6 恢复核对**（lpmm，须设 `B`）

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
B="${B:?先设为 U3 打印的备份目录}"
case "$B" in /srv/lpmm/backup-?*) ;; *) fail "B 不是备份目录：$B。改用 U3 打印的 B= 一行" ;; esac
test -d "$B" || fail "备份目录 $B 不存在。改用 U3 打印的 B= 一行"
CHECK=/opt/octoport/backup_check.sql
test -s "$CHECK" || fail "缺少 $CHECK。先从仓库 deploy/seoul 传到节点"
test -s "$B/data/PG_VERSION" || fail "还没有冷备。先执行 U5"
(cd "$B" && sha256sum -c --quiet SHA256SUMS) || fail "备份摘要不符。先核对 B 是否为本次备份，确实损坏时停止升级并从 U3 重做"
R="$B/restore"
aside="mv $R $R.bad-$(date -u +%Y%m%dT%H%M%SZ)"
test ! -e "$R" || fail "恢复目录已存在。上次打印「两份备份均与原库一致」时接着执行 U7，否则执行 $aside 后重跑 U6"
D="$R/cold"
ok=
finish() {
  if [ -z "$ok" ]; then echo "U6 未完成，不得迁移，备份与主库没有改动。查明原因，执行 $aside 后重跑 U6" >&2; fi
  if [ -e "$D/data/postmaster.pid" ]; then pg_ctl -w -D "$D/data" -m fast stop; fi
}
trap finish EXIT
mkdir -p "$R/cold" "$R/dump"
cp -a "$B/data" "$R/cold/data"
initdb -D "$R/dump/data" --encoding=UTF8 --locale=C -U lpmm_test --auth-local=trust --auth-host=reject
for kind in cold dump; do
  D="$R/$kind"
  pg_ctl -w -D "$D/data" -l "$D/log" \
    -o "-c listen_addresses='' -c unix_socket_directories=$D -c unix_socket_permissions=0700 -c port=59872" start
  if [ "$kind" = dump ]; then
    grep -v ' ROLE lpmm_test' "$B/globals.sql" | psql -X -q -v ON_ERROR_STOP=1 -h "$D" -p 59872 -U lpmm_test -d postgres
    pg_restore --exit-on-error --single-transaction -h "$D" -p 59872 -U lpmm_test -d postgres "$B/lpmm.dump"
  fi
  psql -X -qAt -v ON_ERROR_STOP=1 -h "$D" -p 59872 -U lpmm_test -d postgres -f "$CHECK" > "$D/actual"
  pg_ctl -w -D "$D/data" -m fast stop
  diff "$B/expected" "$D/actual" || fail "$kind 恢复后与原库不一致，这份备份不能用。取消本次迁移，查明原因后从 U3 重做"
done
ok=1
echo "两份备份均与原库一致"
```

核对只在副本上进行，`$B/data` 保持原样。

**U7 迁移**（lpmm，须设 `B`、`NEW` 新程序的绝对路径、`WANT` 迁移数）

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
B="${B:?先设为 U3 打印的备份目录}"
case "$B" in /srv/lpmm/backup-?*) ;; *) fail "B 不是备份目录：$B。改用 U3 打印的 B= 一行" ;; esac
test -d "$B" || fail "备份目录 $B 不存在。改用 U3 打印的 B= 一行"
# 停库是否干净。控制文件写着 shut down 还不够：最新检查点之后若还有日志，启动时不会重放。
ending() {
  control=$(LC_ALL=C pg_controldata /srv/lpmm/data) || return 1
  if [ "$(echo "$control" | sed -n 's/^Database cluster state: *//p')" != "shut down" ]; then echo recover; return; fi
  at=$(echo "$control" | sed -n 's/^Latest checkpoint location: *//p')
  first=$(echo "$control" | sed -n "s/^Latest checkpoint's REDO WAL file: *//p")
  # 起止段都要写明：只给目录时它会任取一段判断段大小，遇到预分配的空段就报错。
  last=$(ls /srv/lpmm/data/pg_wal | grep -E "^${first%????????????????}[0-9A-F]{16}$" | tail -n 1) || return 1
  # 读到日志末尾时 pg_waldump 总会报错退出，只看它读出的记录。
  records=$(pg_waldump -p /srv/lpmm/data/pg_wal -s "$at" "$first" "$last" 2>/dev/null || true)
  case "$records" in *$'\n'*) echo lost ;; *CHECKPOINT_SHUTDOWN*) echo clean ;; *) return 1 ;; esac
}
clean() {
  if [ -n "$(grep -lx postgres /proc/[0-9]*/comm 2>/dev/null || true)" ]; then fail "仍有 postgres 进程。执行 U4 停库后再继续"; fi
  case "$(ending || echo unreadable)" in
  clean) ;;
  recover) fail "主库没有正常停止。先执行 U8 让它恢复，再执行 U4，然后继续。启动不了时交负责人，回滚中改用换快照卷" ;;
  lost) fail "控制文件写着 shut down，最新检查点之后却还有日志。启动不会重放它们，会丢掉已确认的写入。不要执行 U8，不要重启主机，按「停库后仍有日志」处理" ;;
  *) fail "读不到控制文件或日志，无法判断停库是否干净。不要启动，data 不在原位时先续做 R2，否则核对数据盘、pg_controldata 与 pg_waldump 后重跑" ;;
  esac
}
NEW="${NEW:?新程序的绝对路径，取自已核对的 lpmm-linux-amd64.tar}"
WANT="${WANT:?本次程序的迁移数}"
DATA=/srv/lpmm/data
clean
test ! -e "$B/migrate.log" ||
  fail "U7 已经用这份备份执行过，不要重试。上次打印「已迁移到」时接着执行 W4 与 U8，否则按「回滚」从 U2 开始恢复"
test -x "$NEW" || fail "$NEW 不可执行。核对路径、权限与摘要"
test -s "$DATA/PG_VERSION" || fail "$DATA 不是主库数据目录。核对数据盘是否已挂好"
# 两份备份都核对过才允许迁移。
for kind in cold dump; do
  cmp "$B/expected" "$B/restore/$kind/actual" || fail "$kind 没有通过恢复核对。先完成 U6"
done
# 备份之后又启动过主库，备份就已过期。
cmp -s "$DATA/global/pg_control" "$B/data/global/pg_control" || fail "备份之后启动过主库，备份已过期。从 U3 重做"
ok=
finish() {
  if [ -z "$ok" ]; then echo "U7 未完成。不要重试，不要手工改库，按「回滚」从 U2 开始恢复" >&2; fi
  if [ -e "$DATA/postmaster.pid" ]; then pg_ctl -w -D "$DATA" -m fast stop; fi
}
trap finish EXIT
pg_ctl -w -D "$DATA" -l "$B/migrate.log" -o "-c listen_addresses=''" start
"$NEW" --runtime /srv/lpmm --action migrate
version=$(PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=5s' timeout -k 5 15 \
  psql -X -qAt -h /srv/lpmm -p 59871 -U lpmm_test -d postgres \
  -c "SELECT count(*) || ' ' || max(version) FROM lpmm_runtime_versions") || fail "迁移后读不到版本，或 15 秒内没有应答"
if [ "$version" != "$WANT $WANT" ]; then fail "迁移后版本为 $version，应为 $WANT $WANT。核对 NEW 与 WANT 是否同一提交"; fi
ok=1
echo "已迁移到 $WANT"
```

**U8 启动主库**（root）

```sh
set -eu
fail() { echo "停止：$1" >&2; exit 1; }
# 停库是否干净。控制文件写着 shut down 还不够：最新检查点之后若还有日志，启动时不会重放。
ending() {
  control=$(LC_ALL=C pg_controldata /srv/lpmm/data) || return 1
  if [ "$(echo "$control" | sed -n 's/^Database cluster state: *//p')" != "shut down" ]; then echo recover; return; fi
  at=$(echo "$control" | sed -n 's/^Latest checkpoint location: *//p')
  first=$(echo "$control" | sed -n "s/^Latest checkpoint's REDO WAL file: *//p")
  # 起止段都要写明：只给目录时它会任取一段判断段大小，遇到预分配的空段就报错。
  last=$(ls /srv/lpmm/data/pg_wal | grep -E "^${first%????????????????}[0-9A-F]{16}$" | tail -n 1) || return 1
  # 读到日志末尾时 pg_waldump 总会报错退出，只看它读出的记录。
  records=$(pg_waldump -p /srv/lpmm/data/pg_wal -s "$at" "$first" "$last" 2>/dev/null || true)
  case "$records" in *$'\n'*) echo lost ;; *CHECKPOINT_SHUTDOWN*) echo clean ;; *) return 1 ;; esac
}
clean() {
  if [ -n "$(grep -lx postgres /proc/[0-9]*/comm 2>/dev/null || true)" ]; then fail "仍有 postgres 进程。执行 U4 停库后再继续"; fi
  case "$(ending || echo unreadable)" in
  clean) ;;
  recover) fail "主库没有正常停止。先执行 U8 让它恢复，再执行 U4，然后继续。启动不了时交负责人，回滚中改用换快照卷" ;;
  lost) fail "控制文件写着 shut down，最新检查点之后却还有日志。启动不会重放它们，会丢掉已确认的写入。不要执行 U8，不要重启主机，按「停库后仍有日志」处理" ;;
  *) fail "读不到控制文件或日志，无法判断停库是否干净。不要启动，data 不在原位时先续做 R2，否则核对数据盘、pg_controldata 与 pg_waldump 后重跑" ;;
  esac
}
stopped() {
  for unit in octo-edge octo-login octo-metrics; do
    state=$(systemctl is-active "$unit.service" || true)
    case "$state" in inactive | failed | unknown) ;; *) fail "$unit 为 $state，不应在此时运行。执行 U2 停下，此前的备份可能已过期" ;; esac
  done
}
stopped
if [ -z "$(grep -lx postgres /proc/[0-9]*/comm 2>/dev/null || true)" ]; then
  # 没有正常停止的主库可以启动，它会先重放日志。
  case "$(ending || echo unreadable)" in clean | recover) ;; *) clean ;; esac
fi
systemctl start octo-pg.service || fail "主库启动失败。查 journalctl -u octo-pg，执行过 W4 时先核对证书、监听与 HBA"
[ "$(systemctl is-active octo-pg.service)" = active ] || fail "主库没有保持运行。查 journalctl -u octo-pg"
stopped
echo "主库已启动"
```

### 回滚

**界线是「发布新作业之前」。**

- **还没有发布新作业**：备份之后没有业务写入，恢复备份没有业务损失。
- **已经发布新作业**：即使没有恢复公网入口、没有任何请求，也已有新写入。新 worker 启动后每分钟写 `recon_cuts` 和 `recon_runs`，验证时的实际登录也会写会话与审计。恢复备份会**丢失备份之后的全部写入**，包括成交、收付、用户与停用操作，须由负责人确认。
- **已有钱包账户或分录**：只允许前滚修复，不得恢复到升级前。

**任何时刻只能有一套库和一个 worker 在线。** worker 的单实例锁在数据库里，只能拒绝同一套库的第二个 worker，管不到另一套库。实测两套库各带一个 worker 会同时运行，可能对同一笔外部订单重复处理。以下顺序不能调换：

1. **停新作业**：执行 U2。它不要求主库在运行：主库可读时确认连接为 0，已停时确认没有残留进程。新作业还在部署、部署失败或反复崩溃时同样适用。
2. **确认已停并留下比对资料**：以 root 建立数据盘以外的目录 `install -d -o lpmm -g lpmm -m 0700 /var/lib/octoport-compare`，再执行 R1，`PHASE` 设为 `upgraded`，从新库导出全部外部单与客户成交，供第 5 步使用。

   **主库不可读时**（U2 报「主库已停」或「读不到」，或 R1 报读不到主库。进程被挂起时不会报错，各段最多等 15 秒即按读不到处理）：
   - U7 失败，并且没有发布过新作业：备份之后没有业务写入，可以跳过导出，记录原因后直接做第 3 步。第 5 步没有可比较的导出，仍执行 R1 的 `restored`，按其中的未决单核对。
   - 其他任何情形：先用 U8 启动主库，再执行 R1。仍然读不到时停在这里，**由负责人决定是否放弃导出**。无论如何决定都保留原卷，不删除、不改写、不重新初始化，它是事后找出丢失订单的唯一依据。
3. **停主库**：执行 U4。
4. **换回旧库**，两条路径选一条，不要混用。原数据**保留，不删除**，也不再启动：

   | 路径 | 适用 | 做法 |
   | --- | --- | --- |
   | 改名隔离 | 数据盘完好 | 执行 R2。它先把冷备完整复制一份，再把原目录改名为 `isolated-<时间>`，最后把副本改名为 `data`。复制失败时原目录仍在原位。中断后见[残留](#中断后的残留)。不卸卷 |
   | 换快照卷 | 数据盘损坏，或冷备不可用 | 停 `octoport-nomad.service`，卸载 `/srv/lpmm`，分离原卷并保留。由第 4 步的加密快照建立新卷，挂到同一位置，用 EBS 卷 ID 核对挂上的不是原卷。快照里的 `data` 就是升级前的数据，**不改名、不复制、不执行 R2**。Terraform 状态须另行核对，不得让它重建或换回原卷。**Nomad 服务保持停止，到第 5 步核对完成、第 6 步发布旧作业之前才启动**：`systemctl start octoport-nomad.service`，再用 `timeout -k 5 30 nomad node status -namespace=default -self` 确认节点就绪，`timeout -k 5 30 nomad job status -namespace=default -short octoport-test` 应为 `dead (stopped)` 或查无此作业 |

   两条路径都接着执行 R3，核对通过后用 U8 启动主库。此时不启动任何业务进程。
5. **按原订单号核对外部订单**：再次执行 R1，`PHASE` 设为 `restored`，用 `diff -r /var/lib/octoport-compare/upgraded /var/lib/octoport-compare/restored` 逐号比较，有差异时退出 1 属正常。备份之后新增或状态变化的外部单，用原订单号到场所查询结果，登记成交与未决，不换号、不重发、不释放占用。备份里仍是 `PENDING_SEND` 或 `SENDING`、但场所已受理的单，旧 worker 会继续发送或查询，**须先由负责人确定处理办法，否则不得启动 worker**。当前合成行情没有外部场所，差异只会来自模拟单，仍须留下比较结果。
6. **最后启动旧程序**：换快照卷时先按上表启动 Nomad 服务。plan 同样会显示 `Stop: "true" => "false"` 与各组 `1 create`，属正常。用旧镜像和旧作业文件，先启动 worker 并确认就绪，再启动其余角色和登录服务。核对登录、原单与余额后才恢复公网入口。

**R1 导出比对资料**（lpmm，须设 `PHASE`）

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
PHASE="${PHASE:?upgraded 或 restored}"
case "$PHASE" in upgraded | restored) ;; *) fail "PHASE 无效。换库之前填 upgraded，恢复之后填 restored" ;; esac
test -d /var/lib/octoport-compare || fail "缺少 /var/lib/octoport-compare。先按「回滚」第 2 步以 root 建立"
OUT="/var/lib/octoport-compare/$PHASE"
aside="mv $OUT $OUT.bad-$(date -u +%Y%m%dT%H%M%SZ)"
test ! -e "$OUT" || fail "$OUT 已存在。上次打印「导出完成」时不要重做，否则执行 $aside 后重跑 R1"
clients=$(PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=5s' timeout -k 5 15 \
  psql -X -qAt -h /srv/lpmm -p 59871 -U lpmm_test -d postgres \
  -c "SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()") ||
  fail "读不到主库，或 15 秒内没有应答。按「回滚」第 2 步的「主库不可读时」处理"
if [ "$clients" != 0 ]; then fail "还有 $clients 个连接。先执行 U2 停全部写入"; fi
trap 'echo "R1 未完成，导出不完整。查明原因，执行 $aside 后重跑 R1" >&2' EXIT
mkdir "$OUT"
cd "$OUT"
PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=300s' timeout -k 5 600 \
  psql -X -q -v ON_ERROR_STOP=1 -h /srv/lpmm -p 59871 -U lpmm_test -d postgres <<'SQL' || fail "导出失败，或超过 10 分钟"
\copy (SELECT id, venue, venue_account, client_order_id, external_id, state, quantity, filled, created_at, sending_at FROM venue_orders ORDER BY id) TO 'venue_orders.csv' CSV HEADER
\copy (SELECT id, institution_id, client_order_id, pair, side, quantity, price, created_at FROM customer_trades ORDER BY id) TO 'customer_trades.csv' CSV HEADER
SQL
wc -l venue_orders.csv customer_trades.csv
trap - EXIT
echo "导出完成"
```

**R2 改名隔离**（lpmm，须设 `B`，只用于第一条路径）

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
B="${B:?先设为 U3 打印的备份目录}"
case "$B" in /srv/lpmm/backup-?*) ;; *) fail "B 不是备份目录：$B。改用 U3 打印的 B= 一行" ;; esac
test -d "$B" || fail "备份目录 $B 不存在。改用 U3 打印的 B= 一行"
DATA=/srv/lpmm/data
PART=/srv/lpmm/data.copying
NEXT=/srv/lpmm/data.restoring
now=$(date -u +%Y%m%dT%H%M%SZ)
ISOLATED="/srv/lpmm/isolated-$now"
if [ -e "$DATA" ] && [ -e "$ISOLATED" ]; then fail "$ISOLATED 已存在。等一秒后重跑 R2"; fi
test -s "$B/data/PG_VERSION" || fail "冷备 $B/data 不可用。核对 B，确实缺失时改用换快照卷"
(cd "$B" && sha256sum -c --quiet SHA256SUMS) || fail "备份摘要不符。先核对 B，确实损坏时改用换快照卷"
if [ ! -e "$NEXT" ]; then
  test -s "$DATA/PG_VERSION" || fail "$DATA 不在原位，也没有可续做的 $NEXT。先查明数据盘是否挂好，不要新建 data"
  if cmp -s "$DATA/global/pg_control" "$B/data/global/pg_control"; then fail "当前数据与冷备是同一时点，不需要改名。直接执行 R3"; fi
  test ! -e "$PART" || fail "上次复制中断，原数据仍在原位。执行 mv $PART $PART.bad-$now 后重跑 R2"
  LC_ALL=C pg_controldata "$DATA" | grep -q '^Database cluster state: *shut down$' ||
    fail "主库未停或上次没有正常停止。执行 U4，仍如此时先 U8 再 U4，启动不了则改用换快照卷"
  used=$(du -sk "$B/data" | cut -f1)
  free=$(df -Pk /srv/lpmm | awk 'NR == 2 { print $4 }')
  if [ "$free" -le "$used" ]; then fail "空间不足，需要多于 $used KiB，剩余 $free KiB。先扩容，再重跑 R2"; fi
  # 复制完成后才改名，中途失败时原目录还在原位。
  cp -a "$B/data" "$PART" || fail "复制失败，原数据仍在原位。查明原因后重跑 R2，按提示处理残留"
  sync
  mv -T "$PART" "$NEXT"
fi
# 从这里起可以重复执行：$NEXT 只在复制完整后才存在。
cmp -s "$NEXT/global/pg_control" "$B/data/global/pg_control" ||
  fail "$NEXT 与这份冷备不是同一时点。先核对 B 是否为上次所用的备份，不要改动 /srv/lpmm"
if [ -e "$DATA" ]; then
  LC_ALL=C pg_controldata "$DATA" | grep -q '^Database cluster state: *shut down$' || fail "主库未停。执行 U4 后重跑 R2"
  mv -T "$DATA" "$ISOLATED" || fail "改名失败，原数据仍在原位。查明原因后重跑 R2，会从这里续做"
else
  ISOLATED=$(ls -d /srv/lpmm/isolated-* 2>/dev/null | tail -n 1)
  test -n "$ISOLATED" || fail "没有找到隔离的原数据。先查明 data 的去向，不要新建 data"
  echo "上次停在两次改名之间，从第二次改名续做"
fi
mv -T "$NEXT" "$DATA" || fail "第二次改名失败，原数据在 $ISOLATED。不要启动主库或新建 data，查明原因后重跑 R2 续做"
sync
echo "原数据保留在 $ISOLATED"
```

**R3 核对恢复结果**（lpmm，须设 `B`，两条路径都要做）

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
B="${B:?先设为 U3 打印的备份目录}"
case "$B" in /srv/lpmm/backup-?*) ;; *) fail "B 不是备份目录：$B。改用 U3 打印的 B= 一行" ;; esac
test -d "$B" || fail "备份目录 $B 不存在。改用 U3 打印的 B= 一行"
# 停库是否干净。控制文件写着 shut down 还不够：最新检查点之后若还有日志，启动时不会重放。
ending() {
  control=$(LC_ALL=C pg_controldata /srv/lpmm/data) || return 1
  if [ "$(echo "$control" | sed -n 's/^Database cluster state: *//p')" != "shut down" ]; then echo recover; return; fi
  at=$(echo "$control" | sed -n 's/^Latest checkpoint location: *//p')
  first=$(echo "$control" | sed -n "s/^Latest checkpoint's REDO WAL file: *//p")
  # 起止段都要写明：只给目录时它会任取一段判断段大小，遇到预分配的空段就报错。
  last=$(ls /srv/lpmm/data/pg_wal | grep -E "^${first%????????????????}[0-9A-F]{16}$" | tail -n 1) || return 1
  # 读到日志末尾时 pg_waldump 总会报错退出，只看它读出的记录。
  records=$(pg_waldump -p /srv/lpmm/data/pg_wal -s "$at" "$first" "$last" 2>/dev/null || true)
  case "$records" in *$'\n'*) echo lost ;; *CHECKPOINT_SHUTDOWN*) echo clean ;; *) return 1 ;; esac
}
clean() {
  if [ -n "$(grep -lx postgres /proc/[0-9]*/comm 2>/dev/null || true)" ]; then fail "仍有 postgres 进程。执行 U4 停库后再继续"; fi
  case "$(ending || echo unreadable)" in
  clean) ;;
  recover) fail "主库没有正常停止。先执行 U8 让它恢复，再执行 U4，然后继续。启动不了时交负责人，回滚中改用换快照卷" ;;
  lost) fail "控制文件写着 shut down，最新检查点之后却还有日志。启动不会重放它们，会丢掉已确认的写入。不要执行 U8，不要重启主机，按「停库后仍有日志」处理" ;;
  *) fail "读不到控制文件或日志，无法判断停库是否干净。不要启动，data 不在原位时先续做 R2，否则核对数据盘、pg_controldata 与 pg_waldump 后重跑" ;;
  esac
}
CHECK=/opt/octoport/backup_check.sql
DATA=/srv/lpmm/data
ACTUAL="$B/rollback-actual"
aside="mv $ACTUAL $ACTUAL.bad-$(date -u +%Y%m%dT%H%M%SZ)"
test -s "$CHECK" || fail "缺少 $CHECK。先从仓库 deploy/seoul 传到节点"
test -s "$DATA/PG_VERSION" || fail "$DATA 不是主库数据目录。第一条路径先完成 R2，第二条路径核对新卷是否挂好"
(cd "$B" && sha256sum -c --quiet SHA256SUMS) || fail "备份摘要不符。先核对 B，确实损坏时改用换快照卷"
clean
test ! -e "$ACTUAL" || fail "已核对过。上次打印「已回到」时接着执行 U8，否则执行 $aside 后重跑 R3"
ok=
finish() {
  if [ -z "$ok" ]; then echo "R3 未完成，不要启动业务。中断时先执行 U4，再执行 $aside 后重跑 R3" >&2; fi
  if [ -e "$DATA/postmaster.pid" ]; then pg_ctl -w -D "$DATA" -m fast stop; fi
}
trap finish EXIT
pg_ctl -w -D "$DATA" -l "$B/rollback.log" -o "-c listen_addresses=''" start
PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=300s' timeout -k 5 600 \
  psql -X -qAt -v ON_ERROR_STOP=1 -h /srv/lpmm -p 59871 -U lpmm_test -d postgres -f "$CHECK" > "$ACTUAL" ||
  fail "读取核对结果失败，或超过 10 分钟"
diff "$B/expected" "$ACTUAL" || fail "恢复结果与升级前不一致。保留现场，改用换快照卷，仍不一致时交负责人"
ok=1
echo "已回到 $(cat "$B/taken-at")"
```

#### 停库后仍有日志

核对停库时提示「最新检查点之后却还有日志」，说明停库期间还有已确认的写入。**这时启动主库就会丢掉它们，并且随后的写入会覆盖这段日志。**目前没有 WAL 归档，能找回的只有原数据目录 `pg_wal` 中的部分。

- **U4 第一次发现时还没有冷备**，U5 在它之后。此时能比对的只有 U3 的导出（`$B/lpmm.dump` 与 `$B/expected`），R2 也用不了，因为它要用冷备。
- **由旧单元停下的主库**，也就是停库时还没有 `KillMode=mixed` 的，不论核对结果如何，都先做快照，再用 R4 从副本导出，与 U3 的导出或业务记录比对一致后才执行 U8。

1. 不启动主库，不重启主机。以 root 执行 `systemctl disable octo-pg.service octo-login.service octo-metrics.service`，防止开机自启。后两个单元依赖主库，只停用主库单元时，开机仍会被它们带起来。
2. 立即为数据盘建立加密快照，原卷保留，不删除、不改写。
3. 执行 R4，在副本上重放剩余日志，导出后与 U3 的导出、R1 或业务记录逐号比对。**副本只供只读导出比对，不得当主库**，也不得让任何业务程序连接。
4. 由负责人决定后续：放弃这些写入，或另行制定补录办法。已有冷备时按[回滚](#回滚)从第 4 步继续，R2 只改名、不启动原数据，可以在这种状态下执行。没有冷备时只能用快照或 U3 的导出恢复，步骤另行批准。
5. 换回可用的数据并通过 R3 之后，以 root 执行 `systemctl enable octo-pg.service octo-login.service octo-metrics.service` 恢复开机自启，再继续后面的步骤。

**R4 从副本导出停库期间的写入**（lpmm，须设 `SRC` 原数据目录、`WORK` 尚不存在的工作目录。`SRC` 可以是 `/srv/lpmm/data`、`isolated-<时间>`，或由快照建立的卷上的同一目录）

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
SRC="${SRC:?原数据目录}"
WORK="${WORK:?尚不存在的工作目录，所在磁盘须放得下一份数据}"
CHECK=/opt/octoport/backup_check.sql
test -s "$CHECK" || fail "缺少 $CHECK。先从仓库 deploy/seoul 传到节点"
test -s "$SRC/PG_VERSION" || fail "$SRC 不是主库数据目录。填停库后保留的原目录"
test ! -e "$WORK" || fail "$WORK 已存在。换一个新的 WORK，不要覆盖上次的结果"
SRC=$(realpath "$SRC")
WORK=$(realpath -m "$WORK")
case "$WORK" in "$SRC"/*) fail "WORK 在原数据目录之内，会改动原数据。改到原数据目录以外" ;; esac
# 复制只带走符号链接本身，副本会改写它指向的原数据。
if [ -L "$SRC/pg_wal" ] || [ -n "$(ls -A "$SRC/pg_tblspc")" ]; then
  fail "pg_wal 是符号链接，或另有表空间，本段不能隔离它们。不要执行，由管理员在快照建立的卷上处理"
fi
used=$(du -sk "$SRC" | cut -f1)
free=$(df -Pk "$(dirname "$WORK")" | awk 'NR == 2 { print $4 }')
if [ "${free:-0}" -lt "$((used * 2))" ]; then fail "空间不足，至少需要 $((used * 2)) KiB，剩余 ${free:-0} KiB。把 WORK 放到别的磁盘，或先扩容"; fi
main=$(head -n 1 "$SRC/postmaster.pid" 2>/dev/null || true)
if [ -n "$main" ] && [ "$(cat "/proc/$main/comm" 2>/dev/null || true)" = postgres ]; then fail "原数据仍有进程在使用。先执行 U4"; fi
D="$WORK/data"
ok=
finish() {
  if [ -z "$ok" ]; then echo "R4 未完成，原数据没有改动。查明原因后换一个新的 WORK 重跑" >&2; fi
  if [ -e "$D/postmaster.pid" ]; then pg_ctl -w -D "$D" -m fast stop; fi
}
mkdir "$WORK" || fail "建不了 $WORK。核对上级目录与权限"
cp -a "$SRC" "$D" || fail "复制失败，原数据没有改动。多为空间不足，换一个新的 WORK 重跑"
rm -f "$D/postmaster.pid"
trap finish EXIT
# recovery.signal 让它从最新检查点继续重放。没有归档，restore_command 只能是 false。
touch "$D/recovery.signal"
pg_ctl -w -t 900 -D "$D" -l "$WORK/log" -o "-c listen_addresses='' -c ssl=off -c port=59873 -c unix_socket_directories=$WORK \
  -c unix_socket_permissions=0700 -c restore_command=false -c default_transaction_read_only=on" start
sql() {
  PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=300s' timeout -k 5 600 \
    psql -X -qAt -v ON_ERROR_STOP=1 -h "$WORK" -p 59873 -U lpmm_test -d postgres "$@"
}
state=t
for _ in $(seq 900); do
  state=$(sql -c "SELECT pg_is_in_recovery()") || fail "读不到副本。查 $WORK/log"
  if [ "$state" = f ]; then break; fi
  sleep 1
done
if [ "$state" != f ]; then fail "副本 15 分钟内没有重放完。查 $WORK/log"; fi
sql -f "$CHECK" > "$WORK/actual" || fail "读取核对结果失败。查 $WORK/log"
cd "$WORK"
sql <<'SQL' || fail "导出失败，或超过 10 分钟"
\copy (SELECT id, venue, venue_account, client_order_id, external_id, state, quantity, filled, created_at, sending_at FROM venue_orders ORDER BY id) TO 'venue_orders.csv' CSV HEADER
\copy (SELECT id, institution_id, client_order_id, pair, side, quantity, price, created_at FROM customer_trades ORDER BY id) TO 'customer_trades.csv' CSV HEADER
SQL
ok=1
echo "副本已导出到 $WORK，只供比对，不得当主库"
```

- **原地降级目前不可用**。仓库没有受控的降级命令，降级 SQL 不会更新 `lpmm_runtime_versions`，也不会恢复旧版检查函数。禁止手工执行降级 SQL 或修改版本表。
- 需要原地降级时，最小方案是给新程序增加一个维护动作：全部进程停止后取得维护锁，确认版本与程序完全一致，在同一事务内按逆序执行全部新增迁移的降级 SQL、删除对应版本行、恢复上一版检查函数并复核。演练已证明三项齐全后旧程序恢复，且成交保留。该命令需单独立项、评审并在 PG19 上测试。

只关闭钱包不涉及数据库：`wallet_enabled` 改回 false 重新发布，机构端各组不重启。

## 钱包私有预览

**钱包业务接口尚未开放**，登录与全部业务请求返回 503 `UNAVAILABLE`。预览只能看页面、网络和证书是否正确，不能注册、登录或查看资产。变量 `wallet_enabled` 缺省 false，单独开关，不影响机构端。

1. 签发证书（W1），装入 `/etc/octoport/wallet-api` 与 `/etc/octoport/wallet-site` 两个只读目录（W2），建立 internal 网桥 octoport-wallet（W3）。网段 172.28.24.0/24，网关 .1，动态地址段 .128/25。
2. 主库增加监听 172.28.24.1，HBA 只增加一行 `hostssl postgres lpmm_app 172.28.24.21/32 cert`（W4）。主库服务证书的 SAN 须先增加该 IP。重启主库会中断机构端，应放在升级窗口内一次完成。
3. 主机防火墙只放行 172.28.24.21 到 172.28.24.1:59871，拒绝钱包站点到主库、钱包与其他网桥互访、管理端口和 IMDS。
4. agent.hcl 的变更需重启 Nomad 客户端，先在升级窗口完成，重启前两个只读目录须已建好。然后用 `-var wallet_enabled=true` 执行 validate 和 plan。计划应当只新增 wallet-api 与 wallet-site，出现其他组变化即停止。
5. 管理员用 SSM 的 AWS-StartPortForwardingSessionToRemoteHost，远端主机填 172.28.24.31、远端端口 8443、本机端口 15175，打开 https://wallet.localhost:15175/app 并核验私有签发链。TLS 由钱包站点终止，节点上不增加监听，不写入 Caddyfile，不加公网域名。本机端口必须是 15175，否则站点按错误来源返回 403。
6. 预期结果：页面 200，`/wallet/v1/session` 503 `UNAVAILABLE`，`/v1/session` 404，错误 Host 403，公网入口访问不到钱包。

**W1 签发证书**（隔离端，须设 `CA`、`CLIENT_CA`、`PG_IPS`、`OUT`）

`CA` 目录含 `ca` 与 `ca.key`，签发站点、API 与主库的服务证书。`CLIENT_CA` 是主库 `ssl_ca_file` 信任的签发者，格式相同。现有环境分开签发时，逐张改用对应的签发者。`PG_IPS` 是主库现有的全部网关地址，以空格分隔。私钥只经受控通道传到节点，不入库。

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
CA="${CA:?服务证书签发目录}"
CLIENT_CA="${CLIENT_CA:?客户端证书签发目录}"
PG_IPS="${PG_IPS:?主库现有网关地址，例如 172.28.20.1 172.28.21.1 172.28.22.1}"
OUT="${OUT:?尚不存在的输出目录}"
for dir in "$CA" "$CLIENT_CA"; do
  for name in ca ca.key; do test -s "$dir/$name" || fail "$dir 缺少 $name。改为签发者所在目录，证书名 ca，私钥名 ca.key"; done
done
test ! -e "$OUT" || fail "$OUT 已存在。换一个新的输出目录，不要覆盖已签发的私钥"
trap 'echo "W1 未完成，弃用 $OUT。查明原因后换一个新的 OUT 重跑 W1" >&2' EXIT
mkdir "$OUT" "$OUT/wallet-api" "$OUT/wallet-site" "$OUT/pg"
issue() { # 签发目录 输出前缀 CN 用途 SAN
  openssl req -new -newkey rsa:2048 -nodes -sha256 -subj "/CN=$3" -keyout "$2key" -out "$2csr"
  printf 'basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature,keyEncipherment\nextendedKeyUsage=%s\nsubjectAltName=%s\n' "$4" "$5" > "$2ext"
  openssl x509 -req -in "$2csr" -CA "$1/ca" -CAkey "$1/ca.key" -set_serial "0x01$(openssl rand -hex 15)" \
    -days 90 -sha256 -extfile "$2ext" -out "$2crt"
  openssl verify -CAfile "$1/ca" "$2crt" || fail "$2crt 不能由 $1/ca 验证。核对签发证书是否过期、与私钥是否配对"
  rm "$2csr" "$2ext"
}
san="IP:172.28.24.1"
for ip in $PG_IPS; do san="$san,IP:$ip"; done
issue "$CA" "$OUT/pg/" octo-pg serverAuth "$san"
issue "$CA" "$OUT/wallet-api/" wallet-api serverAuth IP:172.28.24.21
issue "$CA" "$OUT/wallet-site/" wallet.localhost serverAuth DNS:wallet.localhost
issue "$CLIENT_CA" "$OUT/wallet-api/client." lpmm_app clientAuth DNS:wallet-api.invalid
cp "$CA/ca" "$OUT/wallet-api/ca"
cp "$CA/ca" "$OUT/wallet-site/ca"
trap - EXIT
echo "证书已签发到 $OUT"
```

**W2 装入只读目录**（root，须设 `SRC`，即 W1 的输出目录）

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
SRC="${SRC:?W1 输出目录在节点上的位置}"
test -d /etc/octoport || fail "缺少 /etc/octoport。先完成「节点配置」第 4 步"
test -s /srv/lpmm/keys.json || fail "缺少 /srv/lpmm/keys.json。核对数据盘是否已挂好"
for path in wallet-api/ca wallet-api/crt wallet-api/key wallet-api/client.crt wallet-api/client.key wallet-site/ca wallet-site/crt wallet-site/key; do
  test -s "$SRC/$path" || fail "$SRC 缺少 $path。重新传送完整的 W1 输出目录"
done
for role in wallet-api wallet-site; do
  # 目录可以已经建好，但必须是空的。
  if [ -n "$(ls -A "/etc/octoport/$role" 2>/dev/null)" ]; then
    fail "/etc/octoport/$role 已有内容。上次打印「已装入」时跳过 W2，否则执行 mv /etc/octoport/$role /etc/octoport/$role.bad-$(date -u +%Y%m%dT%H%M%SZ) 后重跑 W2"
  fi
done
trap 'echo "W2 未完成，目录内容不全。查明原因后重跑 W2，按提示处理残留" >&2' EXIT
put() { install -o 65532 -g 65532 -m 0600 "$1" "$2"; }
for role in wallet-api wallet-site; do
  install -d -o 65532 -g 65532 -m 0700 "/etc/octoport/$role"
  for name in ca crt key; do put "$SRC/$role/$name" "/etc/octoport/$role/$name"; done
done
for name in client.crt client.key; do put "$SRC/wallet-api/$name" "/etc/octoport/wallet-api/$name"; done
put /srv/lpmm/keys.json /etc/octoport/wallet-api/keys.json
put /dev/null /etc/octoport/wallet-api/db
printf '%s\n' 'postgresql://lpmm_app@172.28.24.1:59871/postgres?sslmode=verify-full&sslrootcert=/srv/lpmm/ca&sslcert=/srv/lpmm/client.crt&sslkey=/srv/lpmm/client.key' \
  > /etc/octoport/wallet-api/db
ls -ln /etc/octoport/wallet-api /etc/octoport/wallet-site
trap - EXIT
echo "已装入"
```

**W3 建钱包网络**（root）

```sh
set -eu
fail() { echo "停止：$1" >&2; exit 1; }
found=$(timeout -k 5 15 docker network ls --quiet --filter 'name=^octoport-wallet$') || fail "docker 报错，或 15 秒内没有应答。查 docker.service 后重跑 W3"
if [ -n "$found" ]; then
  fail "网络已存在。用 timeout -k 5 15 docker network inspect octoport-wallet 核对，与下列参数一致时跳过 W3，不一致时人工处理"
fi
timeout -k 5 60 docker network create --driver bridge --internal --subnet 172.28.24.0/24 --gateway 172.28.24.1 \
  --ip-range 172.28.24.128/25 octoport-wallet || fail "建网失败，或 60 秒内没有应答。重跑 W3 可看出是否已经建成。提示网段重叠时，先确认 check_container.py 已结束并清理"
timeout -k 5 15 docker network inspect octoport-wallet --format '{{.Internal}} {{json .IPAM.Config}}' ||
  fail "网络已建但读不到配置。查 docker.service，恢复后人工核对"
```

**W4 主库接入钱包**（lpmm，在 U7 之后、U8 之前执行，此时主库已停。须设 `SERVER_CA`。先把原证书和私钥改名留存，再把 W1 的 `pg` 证书和私钥装到 `ssl_cert_file` 与 `ssl_key_file` 指向的位置，属主 lpmm，权限 0600）

`SERVER_CA` 是签发主库服务证书的 CA 证书在节点上的位置，须 lpmm 可读，内容与各 API 只读目录中的 `ca` 相同。本段先核对证书，任一项不符即拒绝，不改主库配置：地址覆盖全部监听、与私钥配对、签发链完整且用途为服务端，证书与签发者都至少还有 30 天有效期（已认可）。

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
# 停库是否干净。控制文件写着 shut down 还不够：最新检查点之后若还有日志，启动时不会重放。
ending() {
  control=$(LC_ALL=C pg_controldata /srv/lpmm/data) || return 1
  if [ "$(echo "$control" | sed -n 's/^Database cluster state: *//p')" != "shut down" ]; then echo recover; return; fi
  at=$(echo "$control" | sed -n 's/^Latest checkpoint location: *//p')
  first=$(echo "$control" | sed -n "s/^Latest checkpoint's REDO WAL file: *//p")
  # 起止段都要写明：只给目录时它会任取一段判断段大小，遇到预分配的空段就报错。
  last=$(ls /srv/lpmm/data/pg_wal | grep -E "^${first%????????????????}[0-9A-F]{16}$" | tail -n 1) || return 1
  # 读到日志末尾时 pg_waldump 总会报错退出，只看它读出的记录。
  records=$(pg_waldump -p /srv/lpmm/data/pg_wal -s "$at" "$first" "$last" 2>/dev/null || true)
  case "$records" in *$'\n'*) echo lost ;; *CHECKPOINT_SHUTDOWN*) echo clean ;; *) return 1 ;; esac
}
clean() {
  if [ -n "$(grep -lx postgres /proc/[0-9]*/comm 2>/dev/null || true)" ]; then fail "仍有 postgres 进程。执行 U4 停库后再继续"; fi
  case "$(ending || echo unreadable)" in
  clean) ;;
  recover) fail "主库没有正常停止。先执行 U8 让它恢复，再执行 U4，然后继续。启动不了时交负责人，回滚中改用换快照卷" ;;
  lost) fail "控制文件写着 shut down，最新检查点之后却还有日志。启动不会重放它们，会丢掉已确认的写入。不要执行 U8，不要重启主机，按「停库后仍有日志」处理" ;;
  *) fail "读不到控制文件或日志，无法判断停库是否干净。不要启动，data 不在原位时先续做 R2，否则核对数据盘、pg_controldata 与 pg_waldump 后重跑" ;;
  esac
}
SERVER_CA="${SERVER_CA:?签发主库服务证书的 CA 证书文件}"
DATA=/srv/lpmm/data
LINE='hostssl postgres lpmm_app 172.28.24.21/32 cert'
test -s "$DATA/PG_VERSION" || fail "$DATA 不是主库数据目录。核对数据盘是否已挂好"
test -s "$SERVER_CA" || fail "SERVER_CA 指向的文件不存在或读不到。填 CA 证书的绝对路径，lpmm 须可读"
test -s "$DATA/pg_hba.conf" || fail "$DATA/pg_hba.conf 不存在或为空。先查明主库实际使用的 HBA 文件"
clean
for name in pg_hba.conf postgresql.conf; do
  test ! -e "$DATA/$name.before-wallet" || fail "$name.before-wallet 已存在，W4 执行过。上次打印「已加入」时接着执行 U8，否则按下面的说明还原后重跑 W4"
done
if grep -q '^ *listen_addresses' "$DATA/postgresql.auto.conf"; then fail "监听由 ALTER SYSTEM 设置，会盖过本段的修改。先由管理员移到 postgresql.conf"; fi
if grep -qxF "$LINE" "$DATA/pg_hba.conf"; then fail "HBA 条目已存在，但不是本段加入的。先查明来源，再决定是否手工补监听地址"; fi
# HBA 以第一条匹配的规则为准。列出会先于追加条目匹配 172.28.24.21 的规则，不论写成
# 网段、掩码、all、samenet、samehost、主机名还是引用文件，拿不准的也列出。
earlier=$(awk '
  function number(ip, part) { split(ip, part, "."); return ((part[1] * 256 + part[2]) * 256 + part[3]) * 256 + part[4] }
  function named(list, name) { return list !~ /^[a-z0-9_,-]+$/ || "," list "," ~ "," name "," || "," list "," ~ /,(all|sameuser|samerole|samegroup),/ }
  function covers(address, mask, size) {
    if (address ~ /^[0-9.]+\/[0-9]+$/) { split(address, cidr, "/"); address = cidr[1]; size = 2 ^ (32 - cidr[2]) }
    else if (address ~ /^[0-9.]+$/ && mask ~ /^[0-9.]+$/) size = 2 ^ 32 - number(mask)
    else return address !~ /^[0-9a-f:]+\/128$/
    return int(number(address) / size) == int(number("172.28.24.21") / size)
  }
  /\\$/ || /^[ \t]*"?include/ { print NR ": " $0; next }
  $1 !~ /^"?(host|hostssl|hostnogssenc)"?$/ { next }
  named($2, "postgres") && named($3, "lpmm_app") && covers($4, $5) { print NR ": " $0 }
' "$DATA/pg_hba.conf") || fail "读不懂 pg_hba.conf。人工核对后再决定"
if [ -n "$earlier" ]; then
  echo "$earlier"
  fail "以上规则会先于新条目匹配。由管理员把「$LINE」放到它们之前，并手工补监听地址"
fi
listen=$(postgres -D "$DATA" -C listen_addresses)
case "$listen" in '' | *'*'* | *172.28.24.1*) fail "listen_addresses 当前为 '$listen'，不能直接追加。人工核对后再决定" ;; esac
cd "$DATA"
cert=$(postgres -D "$DATA" -C ssl_cert_file)
key=$(postgres -D "$DATA" -C ssl_key_file)
for ip in $(echo "$listen,172.28.24.1" | tr ',' ' '); do
  case "$ip" in 127.0.0.1 | localhost) continue ;; esac
  openssl x509 -in "$cert" -noout -checkip "$ip" | grep -q 'does match' || fail "主库证书没有 $ip。先安装 W1 的 pg 证书，PG_IPS 须含全部现有地址"
done
public=$(openssl pkey -in "$key" -passin pass: -pubout) || fail "读不了私钥 $key。核对属主 lpmm、权限 0600，且没有口令"
[ "$(openssl x509 -in "$cert" -noout -pubkey)" = "$public" ] || fail "主库证书与私钥不配对。重新安装同一次 W1 输出的 pg/crt 与 pg/key"
# 证书文件可以附带中间证书，根只认 SERVER_CA。
chain() { openssl verify -purpose sslserver -no-CApath -no-CAstore -CAfile "$SERVER_CA" -untrusted "$cert" "$@" "$cert"; }
chain || fail "主库证书不能由 SERVER_CA 验证，签发者不符、链不完整、用途不符或已过期。用各 API 信任的签发者重新执行 W1"
chain -attime "$(($(date +%s) + 30 * 86400))" || fail "主库证书或签发者 30 天内到期。重新签发后再执行 W4"
trap 'echo "W4 未完成，不要启动主库。按下面的说明还原后重跑 W4" >&2' EXIT
cp -a "$DATA/pg_hba.conf" "$DATA/pg_hba.conf.before-wallet"
cp -a "$DATA/postgresql.conf" "$DATA/postgresql.conf.before-wallet"
printf '%s\n' "$LINE" >> "$DATA/pg_hba.conf"
printf "listen_addresses = '%s,172.28.24.1'\n" "$listen" >> "$DATA/postgresql.conf"
test "$(postgres -D "$DATA" -C listen_addresses)" = "$listen,172.28.24.1" || fail "监听地址没有生效。查 postgresql.conf 末尾是否另有 include 或重复设置"
trap - EXIT
echo "已加入监听与 HBA，启动主库后生效"
```

W4 只在两份 `.before-wallet` 都存好之后才改动配置。中断后先核对：两份都在时，以 lpmm 把它们逐个 `cp -a` 回原文件名，再改名为 `.before-wallet.bad-<时间>` 后重跑。只有一份或内容不全时，原文件没有改动过，只需把残留改名。

**W5 初始化停发开关**（lpmm，主库运行时执行，须设 `WHO`）

`WITHDRAWAL` 管新建提现，`PAYOUT` 管领取付款发送权。**缺行即停用**，两行都不写时提现与付款均不能进行。这张表在 OC02 第二批合入后才有，在此之前本段会拒绝执行。首次部署是否写入须先裁定，这里只给出方法：两行都以停用状态写入，留下操作人与原因，效果与缺行相同，但有记录可查。

```sh
set -eu
fail() { echo "停止：$1" >&2; exit 1; }
WHO="${WHO:?操作人标识}"
sql() {
  PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=5s' timeout -k 5 15 \
    psql -X -qAt -v ON_ERROR_STOP=1 -v who="$WHO" -h /srv/lpmm -p 59871 -U lpmm_test -d postgres
}
found=$(echo "SELECT to_regclass('public.wallet_controls') IS NOT NULL" | sql) || fail "读不到主库，或 15 秒内没有应答。已停时执行 U8，没有应答时先查 octo-pg.service"
if [ "$found" != t ]; then fail "没有 wallet_controls 表，当前版本不含停发开关。跳过 W5，缺行即停用"; fi
rows=$(echo "SELECT count(*) FROM wallet_controls WHERE entity_id = 'issuer'" | sql) || fail "读不到 wallet_controls。核对库版本"
if [ "$rows" != 0 ]; then fail "已有 $rows 行，不重复写入。先查询现状，需要改动时另行批准后用 UPDATE"; fi
sql <<'SQL' || fail "写入没有确认，结果未知。先查询 wallet_controls 现有的行，不要直接重跑"
INSERT INTO wallet_controls (entity_id, control, halted, changed_by, reason)
VALUES ('issuer', 'WITHDRAWAL', true, :'who', '首次部署，保持停用'),
       ('issuer', 'PAYOUT', true, :'who', '首次部署，保持停用');
SELECT control, version, halted FROM wallet_controls WHERE entity_id = 'issuer' ORDER BY control;
SQL
```

以后开放或再次停用须另行批准，用 `UPDATE` 改 `halted`、`changed_by`、`reason`，并把 `version` 加 1，变更历史由数据库自动保存。

**容量限制**：钱包站点与 API 各 112 MiB，与机构端 3328 MiB、监控 1216 MiB 合计 4768 MiB。Nomad 预留 3072 MiB，节点可见内存须不少于 7840 MiB，以 `timeout -k 5 30 nomad node status -namespace=default -self` 的实际值为准。不足时计划会报告无法放置，不要压缩机构端。

附件在登录之前就会读入，所以站点和 API 各自最多同时处理 4 个，超出立即返回 503 和 `Retry-After: 10`，不读正文并断开。其他请求不占名额。站点另设 `NODE_OPTIONS=--max-semi-space-size=1`，让转发过的数据尽早回收。

用发布镜像复测。脚本需要 Nomad 2.1.1，先用它解析作业，再按其中的地址、参数、用户、只读根、权限和内存限额启动容器，网络为 internal，禁用交换区。镜像名取自 `images.py` 的输出：

```sh
python3 -B deploy/seoul/check_container.py --backend <backend 镜像> --wallet <wallet 镜像>
```

每个客户端连续反复上传 5 MiB，先发到只差一个字节再等 0.3 秒。下表是 linux/arm64 本机执行时 cgroup `memory.peak` 的多轮范围，单位 MiB，限额均为 112，**没有 OOM**：

| 未登录并发 | 站点 | API（经站点） | API（直连） |
| --- | --- | --- | --- |
| 0 | 74～88 | 31～35 | 31～35 |
| 10 | 97～105 | 77～95 | 82～97 |
| 20 | 96～106 | 77～94 | 88～101 |
| 40 | 98～103 | 73～89 | 89～107 |

- **判定标准（已裁定）：没有 OOM，且不可回收部分距限额至少留 25%，即不超过 84 MiB。** 峰值含可回收的程序文件缓存，不作为标准，节点预留不变。
- 不可回收部分取匿名、内核、网络缓冲与共享内存之和，每 10 毫秒采样一次。112 限额下站点最高 42，API 最高 71，占限额 38% 与 63%。
- 内核有一部分计费不列入上述分类，实测最多约 16 MiB，只看采样可能偏低。脚本因此再把两个限额降到四分之三（84）重跑 10、20、40 并发，出现 OOM 即失败。arm64 两轮均存活，此时频繁触顶、变慢属正常。
- 站点限额压到 56 仍没有 OOM，API 压到 72 和 64 时被系统终止。真正怕超限的是 API，不要从 API 匀内存给站点。
- **linux/amd64 在本机只能模拟执行，API 在 112 下被系统终止，不能代表原生 amd64。** 放宽到 256 后，空闲时的不可回收部分仍比 arm64 多约 50。原生 amd64 已在 PR #130 的 CI 中达标，API 最高 63，站点最高 39。该结果由 `staging-release` 检查的最后一步给出，每次 PR 都在 GitHub 的 amd64 运行器上构建镜像并运行本脚本，不达标即失败。运行器不是首尔节点，**开启钱包前仍须在节点上重跑本脚本**，并在建立 octoport-wallet 网络之前进行，两者网段相同。

没有容器时可用 `LPMM_TEST_PG_BIN=/absolute/path/to/pg19/bin python3 -B deploy/seoul/check_memory.py` 测本机进程的驻留内存。去掉 4 个的上限后，40 并发时 API 直连峰值从 91 升到 448。

4 个名额由全部访客共用，占满时其他人的附件要等，最长约 10 秒。对外开放前须按来源限流，或先登录再收附件，已裁定由 OC06 完成。

## worker 受控出网

worker 接在 internal 网络上，没有外网路由。行情域名在容器内由 `extra_hosts` 指向网关 172.28.22.1，由节点上的 [octo-egress.service](egress/octo-egress.service) 接收，按 TLS 握手中的域名（SNI）放行后原样转发，**不解密**，证书仍由 worker 核对。平台、运营、钱包与各站点没有 `extra_hosts`，仍完全无外网。安全组、公网入站和 DNS 都不改。

| `market` | 放行的域名，均为 TCP 443 |
| --- | --- |
| `multi` | `data-stream.binance.vision`、`www.bitstamp.net`、`api.kraken.com`、`api.exchange.coinbase.com` |
| `testnet` | 上述四个，另加 `stream.testnet.binance.vision`、`testnet.binance.vision`。worker 还需要只读目录中的 `testnet.json`，仅限测试网授权文件 |

使用 Amazon Linux 源中的 HAProxy 3.0 LTS，配置见 [haproxy.cfg](egress/haproxy.cfg)。以下情形一律拒绝：来源不是 172.28.22.23，域名不在名单内，没有 SNI，明文，以及解析结果是私网、链路本地、回环、保留或 IPv6 地址。单元另以 `IPAddressDeny` 封住全部私网地址，只留 worker 与 VPC 的 DNS，配置写错时仍有一层。内存上限 64 MiB，从节点为主机预留的 3072 MiB 中出，**不增加 Nomad 预留**。32 路并发各下载 20 MiB 时峰值约 24 MiB，空闲约 19 MiB（linux/amd64 容器，在 arm64 本机模拟执行，原生 amd64 由 CI 给出）。

**局限**：

- SNI 由发起方填写，可以伪造。但目的地址由代理自行解析名单内的域名得到，伪造 SNI 仍只能到达这几个域名的服务器，不能借此访问别的地址。
- 这些域名多在共用的内容分发网络上，代理看不到加密后的内容，不能排除有人经同一网络访问其他站点（域前置），也不能限制请求的路径或次数。
- DNS 应答没有签名校验。应答被篡改到另一个公网地址时，由 worker 的证书核对拦下。

### 安装与切换

以 root 执行。第 1～4 步不影响现有服务，第 5～8 步须在停机窗口内，公网入口与 worker 会短暂中断。

1. 预览 `dnf install --assumeno haproxy-3.0.31-1.amzn2023.0.2.x86_64`。只能有新装，出现任何升级、降级、重装或删除即停下，尤其是 `docker`、`containerd`、`systemd` 与 `postgresql19`。无误后执行 `dnf install haproxy-3.0.31-1.amzn2023.0.2.x86_64`，用 `rpm -q haproxy` 核对版本。软件包自带的 `haproxy.service` 不使用，`systemctl is-enabled haproxy.service` 须为 `disabled`。
2. 安装 [haproxy.cfg](egress/haproxy.cfg) 与 [market](egress/market) 到 `/etc/octo-egress/`，单元到 `/etc/systemd/system/`，属主 root，目录 0755，文件 0644，核对摘要，执行 `systemctl daemon-reload`。`market` 中的值须与作业变量 `market` 相同。
3. 用 `resolvectl dns` 或 `/etc/resolv.conf` 核对节点的 DNS 是 10.20.0.2，即 VPC 网段的第二个地址。不同时停下，`haproxy.cfg` 的 `nameserver` 与单元的 `IPAddressAllow` 要一起改并复核。
4. 执行 `OCTO_EGRESS_MARKET=multi haproxy -c -f /etc/octo-egress/haproxy.cfg`，须退出 0。把 `OCTO_EDGE_ADDRESS=<节点私网地址>` 写入 `/etc/octo-edge/address`，地址取自 `ip -4 addr`，在 10.20.10.0/24 内。它不是秘密，但不要写回仓库。
5. 停 `octo-edge.service`。**现有公网入口监听全部地址的 443，出网服务与它冲突，不能启动。** 换上新的 [Caddyfile](edge/Caddyfile) 与 [octo-edge.service](edge/octo-edge.service)，旧文件另存，执行 `systemctl daemon-reload`，再以同一个 `OCTO_EDGE_ADDRESS` 环境变量运行 `caddy validate --config /etc/octo-edge/Caddyfile --adapter caddyfile`。
6. 执行 `systemctl enable --now octo-egress.service`。用 `ss -ltnp` 核对它只监听 172.28.22.1:443，`journalctl -u octo-egress` 没有报错。主机防火墙放行 172.28.22.23 到 172.28.22.1:443，其他来源仍拒绝。
7. 更新 `/opt/octo-monitor/exporter.py` 与 [采集单元](monitor/octo-metrics.service)，后者要用 `haproxy` 用户组，**须先完成第 1 步**，否则采集服务不能启动。监控作业按[私网监控与恢复](#私网监控与恢复)重新渲染发布，以带上新的采集项与告警。
8. 发布带 `market` 的新作业，worker 就绪后再启动登录、采集与公网入口。两个公网域名各登录一次，`lpmm_egress_up` 四个来源均为 1，平台能看到真实盘口与报价。

### 中断与恢复

来源中断时 worker 收不到新盘口，已有盘口与汇率数秒内过期，随即停止报价和成交。它不会改用别的数据，恢复后自动重连，不需要重启 worker。

| 情形 | 表现 | 处理 |
| --- | --- | --- |
| 出网服务停止 | 四个来源的 `lpmm_egress_up` 均为 0，30 秒后告警 `LPEgressDown`，随后告警 `LPMarketUnavailable` | 单元会每 5 秒自动重启。仍起不来时查 `journalctl -u octo-egress`，提示地址被占用时查谁在监听 443 |
| 某个域名不可达 | 该来源为 0，其他来源照常。三家盘口仍有一家可用时继续报价，只缺 USDT/USD 汇率时盘口照常而不报价 | 核对该来源的公告与节点出站，不要改名单绕行 |
| DNS 失败 | 全部来源为 0，日志中 `ip=-` | 核对 VPC 的 DNS，不要换成公共 DNS |
| 解析到私网地址 | 该来源被拒绝，日志中 `ip=` 为该地址 | 按安全事件处理，先查 DNS，不要放宽规则 |
| `market` 两处不一致 | 作业为 `testnet` 而服务为 `multi` 时，测试网域名被拒绝 | 改为一致后 `systemctl restart octo-egress.service` |

`lpmm_egress_up` 由出网服务每 10 秒与各来源做一次 TCP 连接得出，只说明网络可达，不代表行情有效，后者看 `lpmm_market_up`。`coinbase` 只供 USDT/USD 汇率。

### 回滚

1. 只想立即断开外网：`systemctl disable --now octo-egress.service`。worker 随即停报停成，其他服务不受影响。
2. 退回旧作业：先按[回滚](#回滚)的界线判断能否换回旧镜像。`--market multi` 是新 worker 的必填参数，**不能只把作业文件换回旧版而保留新镜像**。
3. 退回旧的公网入口配置：必须先停用出网服务，再换回旧 Caddyfile 与单元，执行 `systemctl daemon-reload` 后重启 `octo-edge.service`。顺序反了公网入口会因 443 被占用而起不来。
4. 采集单元退回旧版后才可卸载 `haproxy`，否则缺少用户组。

改动 `egress/` 后运行 `python3 -B deploy/seoul/check_egress.py`。它在自建容器网络里用同版本的 HAProxy 与真实 systemd 核对放行、拦截、中断恢复和内存，来源与 DNS 都是替身，不访问交易所。需要 Docker，每次 PR 由 `staging-release` 检查运行。

## 外部测试

公网入口示例为交易平台 `https://octo-test.example.test/app` 和运营后台 `https://octo-ops.example.test/app`。Cloudflare 只做 DNS，A 记录指向测试 EIP。使用 Caddy 2.11.9 和 [octo-edge.service](edge/octo-edge.service)，通过 TLS-ALPN-01 续期。保留 /var/lib/octo-edge。按 [Caddyfile](edge/Caddyfile) 安装上游 CA 和运营入口证书。另保留仅绑定回环地址的运营入口，由 SSM 转发到本机 15174，使用 https://ops.localhost:15174/app 并核验私有签发链。两个公网域名使用独立会话，交易平台不能访问运营入口或管理表单。

### 单层登录，仅限本环境

- 访问 /app 时，缺少会话的请求跳转 /access。用站内账号登录，浏览器无需另输入口密码。原始 POST /v1/session/login 和 /ops/v1/session/login 不通过边缘代理。既有 API 继续核验会话、CSRF、权限和版本。钱包不经过公网入口，边缘配置中没有它的域名和地址。
- [登录单元](access/octo-login.service) 设置 `OCTOPORT_SEOUL_LOGIN=simulation-password-only`，所有测试角色仅用账号和密码。不得将该开关用于生产。去掉开关时恢复原有验证器规则，切换策略后应撤销旧会话。原有验证器资料仍加密保留。
- 交易站支持 buyer、viewer、dealer。运营站支持 finance 和 observer。账号区分大小写，不能跨角色使用。平台和运营登录页有相互跳转链接，所有测试者独立登录。授权范围只限模拟站，AWS、监控、Nomad 和数据库不对公众开放。
- 指定管理员 finance 使用运营账号和密码登录，在页首「测试用户管理」创建用户。模拟客户和只读客户共用 client 的模拟资产及历史，不能用于隔离真实客户。临时密码只在操作成功时显示，24 小时有效，首次登录修改。停用、重置和角色切换均撤销已有会话。免动态码期间隐藏并拒绝重置 MFA。管理表单不创建管理员。三次错误锁定，核实身份后由管理员解锁。不要将测试者凭据、AWS 权限或签发私钥写入仓库。
- [登录服务](access/main.go) 是独立测试部署模块。用本地 PG19 与同版 Go 执行 `bash deploy/seoul/access/test.sh`。运行 web 检查生成两个站点，从 access 目录以 linux/amd64 和 CGO_ENABLED=0 编译。用 [打包工具](access/package.py) 传入二进制文件和新归档路径，核验摘要后装入新站点镜像。测试站点标记仅控制展示，授权在服务端完成。
- 首装前备份数据库。仅对本模拟库执行一次 [install.sql](access/install.sql)。octologin 采用本机同名 peer 身份，仅需要遍历 /srv/lpmm 和连接 PG socket 的 ACL，重启由 [PG 附加单元](access/socket.conf) 重新赋予。将该测试实例的 Auth 包装密钥以二进制写入 /etc/octo-login/auth，仅 octologin 可读。按 [服务单元](access/octo-login.service) 安装。独立 Unix socket 仅开放给 octoauthsock 组。该服务在 Nomad 外由 systemd 管理。
- 先验证两个私有预览入口、站点清单、真实会话和停用，再切换公网。故障时先关闭公网入口，保留账号版本及审计数据，修复后再放行。不可通过恢复旧密码或旧数据库取消停用。登录限流使用边缘传入的直连 IP，原业务 API 仍按代理地址记录来源。

## 私网监控与恢复

- 使用独立 Docker internal 网络 octoport-monitor，172.28.23.0/24，网关 .1，动态地址段 .128/25。由 [采集单元](monitor/octo-metrics.service) 运行 [exporter](monitor/exporter.py)。在 /opt/octo-monitor 同目录放置仓库 scripts 下的 metrics.py、services.py 和 local_demo.py。只接收 .10 请求，走本机 PG socket，以 lpmm_app 做只读查询。pg_ident 添加 `telemetry lpmm lpmm_app`，pg_hba 添加 `local postgres lpmm_app peer map=telemetry`，重载并检查生效。
- 在仓库根目录用带 PyYAML 的 Python 执行 `python3 -B deploy/seoul/monitor/render.py > "$BASE/monitor.json"`，复用 [监控配置](../monitoring/compose.yml)。核对锁定镜像，传至节点依次执行 `timeout -k 5 30 nomad job validate -namespace=default -json`、`timeout -k 5 30 nomad job plan -namespace=default -json` 和 `nomad job run -namespace=default -json -check-index <计划索引>`。Collector .10:8889、Prometheus .11:9090、Alertmanager .12:9093、Grafana .13:3000 都不映射公网。核对仪表盘和数据源实际查询。钱包不改变采集指标和告警规则：采集只读数据库，没有按容器设置目标。钱包站点或 API 停止时**不会产生告警**，由 Nomad 状态人工核对。库内检查函数失败时 `lpmm_database_up` 为 0，迁移后采集正常。仅本机告警，监控数据随分配重建可能丢失。行情来源的状态见[worker 受控出网](#worker-受控出网)。
- 首次基线使用 pg_dump 自定义归档和单独的加密数据盘快照。一次性快照不覆盖系统盘、证书、Nomad 状态、后续写入，也不代表已演练恢复。快照在 Terraform 外管理，退役时单独核对。恢复只在另一个隔离卷上验证。单机禁止实盘或真实客户资料。
