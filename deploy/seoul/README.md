# 首尔单机测试环境

这是同一 AWS 账号中的独立测试 VPC。行情、余额与下单使用币安现货测试网的虚拟资产，USDT/USD 取三家真实公开盘口，没有真实资金。`seed` 与 `worker` 都要带 `--market testnet --testnet-file`。数据库从空库初始化，不沿用旧数据。worker 只能经出网服务访问[行情来源](../README.md#行情来源与出网)所列域名的 443 端口。与[多机环境](../terraform/README.md)分开管理，不复用生产身份、密钥、数据库或状态。单机不能提供故障转移，也不能替代 T43 的多机隔离、恢复演练及外部验收。

## 资源和状态

| 目录 | 管理范围 | 边界 |
| --- | --- | --- |
| [free](free/main.tf) | 10.20.0.0/16、节点与预留隔离子网、路由、IGW、安全组及 SSM 身份 | 无实例、卷、地址、NAT、负载均衡或付费端点。收紧新 VPC 自带的默认安全组 |
| [host](host/main.tf) | 1 台 t3a.large、20 GiB 系统盘、40 GiB 独立 PG 盘、EIP 及关联 | 收费。独立 [edge 安全组](host/edge.tf) 只放行 IPv4 TCP 443，只有节点子网有默认互联网路由 |
| [nomad](nomad/lpmm.nomad.hcl) | 两个站点、两个 API 和一个 worker，另有缺省关闭的钱包站点与 API | 单节点、每个面各用一个内部 Docker 网络、只读独立配置。数据库由 systemd 单独管理 |

账号级 S3 公共访问阻止、首尔默认 EBS 加密与 IMDSv2 强制设置独立于这两套 Terraform。即使退役测试环境也应保留。管理员登录使用 AWS CLI profile `octoport`，实例角色只有五项 SSM 会话权限。不要把管理员凭据复制到节点。基础安全组无入站，只允许发起 TCP 443 连接，不能限制具体域名。变量 `smtp_egress` 缺省 false，打开后另放行 TCP 465，供[发信出网](#发信出网)使用，须另行批准。应用网络禁止外连，只有 worker 能经节点上的[出网服务](#worker-受控出网)访问名单内的行情域名，接入发信后钱包 API 另能访问一个发信服务器。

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
   | `postgresql19-contrib` | 与 server 相同 | `pg_waldump`。停库的核对要用它 |

2. 根据 EBS 卷 ID 核对 NVMe 映射。数据盘专用挂载点为 `/srv/lpmm`，数据在其下的 `data`。只允许首次确认空卷后初始化，已有卷必须恢复原状态。主库单元配置 `RequiresMountsFor=/srv/lpmm` 和 `ConditionPathIsMountPoint=/srv/lpmm`。建库执行 [N1、N2](#建新库与换版)，禁止自动格式化。
3. 准备下列 Docker internal bridge，手工核对与主机网络不重叠，固定网关为每段 .1，保留 .128/25 作动态分配。各网桥均不发布宿主机端口。主库只监听各网关上的 59871，证书 SAN 覆盖这些 IP。[主机防火墙](#主机防火墙)和 HBA 只允许各自 API 或 worker 的单一源地址使用 `lpmm_app` 客户端证书连接。站点到 PG、跨网桥、宿主机管理端口及 IMDS 的容器访问由主机防火墙拒绝。先建立网桥再启动主库。

| Docker 网络 | 子网 | 站点 | API / worker |
| --- | --- | --- | --- |
| octoport-platform | 172.28.20.0/24 | .31:8443 | .21:8080 |
| octoport-ops | 172.28.21.0/24 | .32:8443 | .22:8081 |
| octoport-worker | 172.28.22.0/24 | 无 | .23 |
| octoport-wallet | 172.28.24.0/24 | .31:8443 | .21:8082 |

172.28.23.0/24 归监控使用。钱包网络只在开启钱包时需要，步骤见[钱包私有预览](#钱包私有预览)。

4. 准备 [agent.hcl](nomad/agent.hcl) 中的只读目录。机构端用五个，`wallet-site` 和 `wallet-api` 也须先建好，目录不存在时 Nomad 不能启动。各目录按[镜像说明](../docker/README.md)拆分角色，属主 65532:65532，目录 0700、私有文件 0600。API 证书 SAN 与 API IP 匹配，站点证书匹配 `octo-test.example.test` 和 `ops.localhost`。每个后端的 db 使用本桥网关 IP、verify-full 和独立客户端证书。只导入模拟配置。
5. 在隔离端签发 Nomad 专用 CA、server.global.nomad 服务证书和 CLI 客户端证书。服务证书包含 127.0.0.1，私钥不得提交或写入 Terraform。按 agent 配置安装 TLS 文件。经 SSM 在本机执行 `timeout -k 5 30 nomad config validate /etc/nomad.d/agent.hcl`，核对 PG 和 Docker，加载并启动 octoport-nomad.service。配置 CLI 双向 TLS 后首次执行 ACL bootstrap，独立保管管理令牌，发布使用受限令牌。禁止公网开放 4646～4648。
6. 按[镜像说明](../docker/README.md)核对 linux/amd64 的四个发布镜像，用 `images` 对象提供 backend、platform、ops 和 wallet 四个带 sha256 摘要的引用。钱包关闭时也要填写 wallet，缺一个即拒绝。另须填 `market`，取 `multi` 或 `testnet`，没有缺省值，不填或写错时校验失败，且须与出网服务的取值相同。仅运营 API 需独立修补时，可在同一变量文件中另传 `ops_backend` 的完整镜像摘要。该值仅覆盖 ops-api，交易 API 和 worker 保持原摘要。新旧程序内嵌的迁移不同时，旧摘要的运营 API 会拒绝启动，因此**凡是带迁移的升级都必须先清空 `ops_backend`**。backend 与 `ops_backend` 的每个引用在发布前都要用[清单第 2 条](#首次发布清单)的命令核对镜像内的程序。镜像须预装或经授权从私有仓库拉取。先在节点运行 `timeout -k 5 30 nomad job validate -namespace=default -var-file=images.vars /opt/octoport/lpmm.nomad.hcl` 和 `timeout -k 5 30 nomad job plan -namespace=default -var-file=images.vars /opt/octoport/lpmm.nomad.hcl`，确认驱动、容量和差异。再经批准发布。带迁移的版本按[建新库与换版](#建新库与换版)重建。从没有特性开关的版本升级时，**先更新节点上的作业文件，再换镜像**。作业文件须为 platform-api 设置 `LPMM_ENABLE_OTC_DESK` 与 `LPMM_ENABLE_INSTITUTION_CREDIT`，各设一次，只换镜像会按关闭启动，机构客户与交易员无法登录。发布后查看 platform-api 日志中的「特性开关」一行，并在站内请求平台 `/v1/session`，未登录应为 401。返回 503 `DESK_DISABLED` 即为漏配，先改作业文件再重新发布。worker 仅一份，禁止金丝雀。更新前停旧 worker，确认退出且数据库锁释放，未决外单保留原编号和占用。
7. 管理员也可通过 SSM 的 AWS-StartPortForwardingSessionToRemoteHost 文档，转发到节点 127.0.0.1 的 15174，使用本机 15174。按对应 HTTPS origin 测试。核验两站 API 健康、任务就绪、错误 Host 拒绝、交叉访问失败、停机重启、备份还原与告警。行情取自真实来源，按[worker 受控出网](#worker-受控出网)接入，不得把任何网桥改为可联网。

## 首次发布清单

用于在首尔环境以新库发布含钱包的版本。命令段见[建新库与换版](#建新库与换版)和[钱包私有预览](#钱包私有预览)。域名均为示例，构建前按[测试域名和构建](#测试域名和构建)替换。逐条执行并记录时间与结果，任何一条不符即停止。

**窗口之前，不影响现有服务**

- [ ] 0. 核对主库单元与工具，以 root 依次执行：
  1. 备份后以仓库的 [octo-pg.service](octo-pg.service) 覆盖 `/etc/systemd/system/octo-pg.service`，执行 `systemctl daemon-reload`，不需要重启主库。已换过的核对摘要即可。**保留附加单元 `/etc/systemd/system/octo-pg.service.d/socket.conf`**，内容与 [access/socket.conf](access/socket.conf) 相同，缺了它登录服务连不上主库。
  2. 执行 `systemctl show -p Type,KillMode,DropInPaths,ExecStartPost octo-pg.service`。`Type` 须为 `exec`，`KillMode` 须为 `mixed`，`DropInPaths` 须含 `socket.conf`，`ExecStartPost` 须同时有 `pg_isready` 与 `setfacl` 两条。
  3. 执行 `rpm -q postgresql19 postgresql19-server`，两包须同为 `19.0-1.amzn2023.0.1.x86_64`，不同时停下。
  4. 预览 `dnf install --assumeno postgresql19-contrib-19.0-1.amzn2023.0.1.x86_64`。它不安装，以非零退出属正常。**只能有新装，出现任何升级、降级、重装或删除即停下**，尤其是 `docker`、`containerd`、`systemd` 与 `postgresql19`。找不到该版本时也停下，不要加 `--allowerasing`。
  5. 预览无误后执行 `dnf install postgresql19-contrib-19.0-1.amzn2023.0.1.x86_64`，再核对 `pg_waldump --version` 为 19.0。
- [ ] 1. 候选提交的 CI 全部通过，记下提交、四个镜像摘要、`SHA256SUMS` 摘要与迁移文件数（目前 44，以该提交为准）。
- [ ] 2. 传到节点并核对摘要：新作业文件、`agent.hcl`、`images.vars`、四个镜像，[install.sql](access/install.sql) 与 [release.py](../release.py)（放到 `/opt/octoport/`，权限 0644）。`images.vars` 填四个带摘要的镜像与 `market = "testnet"`，不设 `ops_backend`，`wallet_enabled` 为 false。对 backend 镜像执行 `timeout -k 5 90 python3 -B /opt/octoport/release.py image <引用>`，须打印「镜像内发布程序核对通过」。它只创建容器取出 `/lpmm`，不启动，拒绝带 `simulation` 标签或含模拟场所的程序。N1 建库前会再核对一次。
- [ ] 3. 第 6 条的核对脚本按仓库内的相对路径读取另外 4 个文件，须从候选提交原样导出、保持目录结构：`deploy/seoul/check_container.py`、`scripts/local_demo.py`、`deploy/seoul/access/ci.sh`、`deploy/docker/site.Dockerfile`、`deploy/seoul/nomad/lpmm.nomad.hcl`。
- [ ] 4. 核对两套签发者的指纹后执行 W1，得到主库服务证书、钱包 API 与钱包站点的服务证书，以及钱包 API 的客户端证书。
- [ ] 5. 执行 W2，建好两个只读目录。`wallet-api` 有 `ca`、`crt`、`key`、`client.crt`、`client.key`、`keys.json`、`db` 共 7 个文件，`wallet-site` 有 `ca`、`crt`、`key` 共 3 个，属主 65532，目录 0700，文件 0600。
- [ ] 6. 选低峰时段，在节点上从第 3 条导出的目录用本次镜像运行 `python3 -B deploy/seoul/check_container.py --native --subnet 172.28.25.0/24 --backend <backend 镜像> --wallet <wallet 镜像>`，未通过不得开启钱包。节点上须有 Python 3.11 以上、`openssl`、`docker` 与 Nomad 2.1.1，并已装好本次的 backend、wallet 镜像，以及 `ci.sh` 中的 postgres 与 `site.Dockerfile` 中的 node 两个带摘要的镜像。缺后两个时脚本会从公开仓库拉取。它临时使用 172.28.25.0/24，结束时删除，**W3 之前或之后都能运行**。不带 `--subnet` 时用作业自己的 172.28.24.0/24，建网后会因网段重叠而失败。
- [ ] 7. 执行 W3，建立 172.28.24.0/24 的 internal 网络。按[主机防火墙](#主机防火墙)安装并核对。
- [ ] 8. 用 `timeout -k 5 30 nomad node status -namespace=default -self` 核对节点可见内存不少于 7840 MiB，不足先扩容。
- [ ] 9. 按[worker 受控出网](#worker-受控出网)第 1～4 步安装出网服务，**先不启动**。测试网授权文件放在 `/etc/octoport/worker/spot-testnet.json`，属主 65532，权限 0600，单笔上限 `maxUSDT` 为 100（已批准），`allowOrders` 为 `false`，`batch` 从未下过单，包括在别的环境。平台、运营、钱包与各站点的目录里不得有它。

**窗口之内**

- [ ] 10. 执行 U2 停全部写入，看到「业务进程已全部停止」才继续。执行 U3，看到「没有未决委托」才继续，唯一例外见 U3 的负责人裁定。再执行 U4 停主库。
- [ ] 11. 原主库证书与私钥改名留存，把 W1 的 `pg/crt`、`pg/key` 装到 `/srv/lpmm/postgres.crt`、`/srv/lpmm/postgres.key`，客户端证书签发者（W1 的 `DB_CA/ca`）装到 `/srv/lpmm/clients.crt`，属主 lpmm，权限 0600。
- [ ] 12. 按[worker 受控出网](#worker-受控出网)第 5、6 步换上只监听节点私网地址的公网入口配置，启动出网服务并核对。公网入口此时仍停着。N1 要经它查询测试网。
- [ ] 13. 执行 N1 建新库，打印的迁移数须等于第 1 条记下的文件数。撤回上限由迁移写入（连续 5 次、2 分钟，待业务确认），法人建账时自动得到一行，不在初始数据里，核对表 `hedge_stall_limits` 有 `issuer` 一行。再执行 N2 分发密钥并启动。
- [ ] 14. 停发开关按裁定处理：要写入则执行 W5，不写入则记录「缺行，保持停用」。
- [ ] 15. 换上新的 `agent.hcl`，重启 `octoport-nomad.service`，核对节点就绪。
- [ ] 16. 换上新作业文件，validate、plan。作业在 U2 停过，所以 plan 会显示 `Stop: "true" => "false"`，五个机构端组各为 `1 create`，**属正常**。`timeout -k 5 30 nomad job plan -namespace=default` 退出 1 表示有变化，不是失败，退出 124 才是没有应答。不应出现钱包组。`images.vars` 中的 backend 须是第 2 条核对过的同一引用。核对后按计划索引发布。
- [ ] 17. 按[worker 受控出网](#worker-受控出网)第 7 步更新采集。逐组确认：worker 的标准输出有 `LPMM_WORKER_READY`，platform-api 日志的「特性开关」两项为 true，平台 `/v1/session` 未登录为 401，ops-api 与两个站点正常。启动登录与采集服务，用新账号登录并询价一次。此时 `allowOrders` 仍为 `false`，应返回 `NO_QUOTE`，盘口照常更新。健康检查不能代替。
- [ ] 18. 启动公网入口，从 `https://octo-test.example.test/app` 与 `https://octo-ops.example.test/app` 各登录一次。

**允许测试网下单**

- [ ] 19. 核对只读与双向预检。`allowOrders` 为 `false` 时，worker 首轮会核对时钟、账户、余额、规则与费率，并对买卖两侧各做一次不撮合的下单校验，**任一项不通过就退出，不打印 `LPMM_WORKER_READY`**。用 `timeout -k 5 30 nomad alloc logs -namespace=default <分配编号> run` 确认该行已出现，再确认平台显示「币安现货测试网」且盘口在更新、`lpmm_egress_up` 全部为 1、测试网账户没有新增委托。**这条判据只对刚建好的新库成立**：库里有未决的委托、未处理的预留，或有未经确认的撤销、被拒委托时，程序跳过下单校验而仍会就绪，所以沿用旧库换版以 U3 的结果为准。
- [ ] 20. 以 `ORDERS=true` 执行 N3，再重启 worker。先用 `timeout -k 5 30 nomad job allocs -namespace=default octoport-test` 查到 worker 的分配编号，执行 `timeout -k 5 30 nomad alloc restart -namespace=default <分配编号>`。它在原分配内先等旧进程退出再启动新进程，不会同时有两个 worker。旧进程最长 60 秒退出，所以退出 124 不代表失败，用 `timeout -k 5 30 nomad alloc status -namespace=default <分配编号>` 核对已重启一次并在运行。随后以客户账号分别询 0.001 BTC 和不填数量，两次都应报出价格，超过 0.001 BTC 仍为 `NO_QUOTE`。
- [ ] 21. 做一笔最小金额的客户成交，核对测试网只出现一笔对应委托，金额不超过 100 USDT，订单号、成交、费用与余额逐项一致。有任何不符即以 `ORDERS=false` 执行 N3 并重启 worker，保留原单查证，不补单。委托被拒、撤销或只部分成交后，worker 会停止发出新委托，直到交易台负责人在运营台外单核查页确认原单终态，做法见[复核后恢复](../../docs/delivery/T64-terminal.md)。确认后按当时持仓另算新单，不必重建。系统查不到一致的终态时须靠人工凭据，测试网还没有导入入口，这时才换新批次的授权文件重建新库。

**稳定之后**

- [ ] 22. 另作一次变更，以 `-var wallet_enabled=true` 重新 validate、plan，只应新增 wallet-api 与 wallet-site，核对后发布。
- [ ] 23. 按[钱包私有预览](#钱包私有预览)第 5、6 条核对页面、状态码、错误 Host 与公网不可达。需要登录时另行批准，依次执行[启用钱包配置](#启用钱包配置)与[发信出网](#发信出网)，两步各发布一次。
- [ ] 24. **不得对外开放钱包。** 附件已改为先登录再接收，并按来源与客户限流（[OC05](../../docs/delivery/OC05.md#b-批)）。仍缺的见[公开之前](#公开之前)：传递真实来源地址，否则全部客户算同一来源，以及按来源的请求量上限。附件另需[存储与病毒扫描](../README.md#附件存储与病毒扫描)。
- [ ] 25. 验收后按 N1 打印的完整路径删除旧数据目录。

## 建新库与换版

**仅限没有真实客户与资金的测试阶段。** 用户已决定旧测试数据可以丢弃，数据库不做兼容。带迁移的换版一律重建，不升级旧库，也不恢复旧库。对外开放或接入真实资金之前，必须另行制定保留数据的升级与回滚方案。

主线：U2 停作业 → U3 确认没有未决委托 → U4 停主库 → 出网服务运行 → N1 移走旧数据、建库、迁移、写入初始数据 → N2 分发密钥并启动 → 换作业与镜像 → 逐组确认 → 预检通过后 N3 允许测试网下单。

- **失败时直接重跑 N1、N2**，不修补半成品，不手工改库。N1 每次都把现有数据改名移到 `/srv/lpmm/old-<时间>`，不删除。磁盘不够时，经批准后按完整路径删除其中不要的目录。
- **退回旧版本**：以旧 backend 镜像作 `IMAGE` 重跑 U2、U3、U4、N1、N2，再发布旧作业文件与旧镜像。程序只接受与自身迁移完全一致的库，只换镜像不能启动。三个后端角色必须同时换。**退回模拟场所移出之前的版本（`3f469e2` 及更早）时，N1 会拒绝旧镜像**，因为旧程序含模拟场所。此时改用该旧提交自己的部署手册执行 N1，不要改动或跳过现行 N1 的核对。停作业之前先按[清单第 2 条](#首次发布清单)核对镜像，就能提前知道该用哪一份。
- **重建与换版都必须先通过 U3。** 重建会丢掉订单记录，之后无从核对。U3 失败时不停库、不重建、不换版，先按原订单号到测试网查清，唯一例外见 U3 的负责人裁定。不换号、不重发。重建后以测试网当时的实际余额建立期初。
- **允许过下单的批次不能再用来建库。** 每次重建都先备好新批次的授权文件，`allowOrders` 为 `false`。从未允许下单的批次可以沿用。
- 重建会更换 `keys.json`，全部会话与测试账号随之作废。新的初始账号在 `/srv/lpmm/users.json` 与 `/srv/lpmm/wallet-staff.json`，经受控通道交给使用人，不要打印或入库。后者是三个合成的钱包人员，**首尔的登录服务没有登记他们，目前登录不了**，见[单层登录](#单层登录仅限本环境)。
- 不带迁移的换版执行 U2 停作业、U3 确认没有未决委托、换作业文件与镜像、逐组确认，不必重建。它不经过 N1，所以停作业之前先对新 backend 镜像执行 `timeout -k 5 90 python3 -B /opt/octoport/release.py image <引用>`，未通过不得继续。**就绪标志不能代替 U3**：库里有未决的委托、未处理的预留，或有未经确认的撤销、被拒委托时，worker 跳过预检而仍会打印 `LPMM_WORKER_READY`。撤销与被拒的委托在运营台确认后恢复自动下单，撤回的预留不需要确认，都不必重建。**worker 只能有一个实例，一律先停旧的，确认退出后再起新的。**

### 命令段的用法

- 每段标题写明编号和执行用户，存成文件后单独执行，例如 `sudo env MARKET=testnet IMAGE=<backend 镜像> SERVER_CA=<证书> bash N1.sh`。**不要逐行粘贴到交互终端**，否则某行失败后，余下各行仍会在外层终端继续执行。
- 每段先核对变量、文件和主库状态，再改动数据。条件不符时立即失败，并打印「停止：」加原因与下一步。U2 例外：它把每一项都停一遍，再逐项列出没有停下的。
- 本文的 Nomad 作业与节点命令，包括只写作 validate、plan、run 的步骤，一律带 `-namespace=default`，避免 `NOMAD_NAMESPACE` 把命令引到别处。除发布用的 run 以外一律由 `timeout` 限定时间，退出 124 或 137 表示没有应答，不能当作成功或已停。各命令的上限如下，由单测核对：

  | 命令 | 上限（秒） |
  | --- | --- |
  | `nomad` | 30 |
  | `docker` | 15 |
  | `docker network create` | 60 |
  | `docker run` | 120 |
  | `psql` | 15 |
  | `statement_timeout` | 5 |

- 改动本文的命令后运行 `python3 -B deploy/seoul/check_steps.py`，它从本文取出各段，在一次性 PG19 容器中按原文执行，并核对各种拒绝情形。改动 `octo-pg.service` 或停库核对后再运行 `python3 -B deploy/seoul/check_stop.py`，它在一次性特权容器内用真实 systemd 停库并核对已确认的写入。两者都需要 Docker，每次 PR 由 `staging-release` 检查运行。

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

**U3 核对未决委托**（root，U2 之后、U4 之前，主库仍在运行）

只读。停作业之后可能还有委托没有结论：已发出而没有最终回报，或已预留、既没有发出也没有撤回，或终态之后又收到对不上的回报，正在重新查单或须人工核查。**有任何一笔就不能停库重建，也不能换版**，否则丢掉核对依据，或让新进程带着旧委托启动。本段列出它们的原订单号并失败。处理方法是用原来的镜像重新发布作业，由 worker 按原订单号到测试网查清，再从 U2 重来。不换号、不重发、不手工改库。测试网已查不到原单，或标为「需人工处理」时停下，交负责人裁定。

负责人裁定后不改库，也不增加跳过本段的开关。先保存本段输出，以及测试网按原订单号查得的委托、成交和账户余额，记入发布登记。只有连接的是测试网、旧库确定不再需要，该委托在测试网已不会再成交，并由项目负责人书面批准放弃旧库时，才可以带着这份登记执行 U4 和 N1 重建。沿用本库换版时没有例外，须等该委托了结。

已撤销、被拒或撤回的委托已有结论，只列出数量。**其中撤销与被拒的，在运营台确认终态之前，worker 跳过下单校验而仍会打印 `LPMM_WORKER_READY`，并且不发出新委托**，所以不带迁移的换版以本段的结果为准，就绪标志不能代替。

`ORDERS_ABSENT` 平时不设。旧库没有这些表时本段退出 1，因为连错库也是同样的结果。只有核对过连接的是本节点的主库，并确认该版本从未有过下单功能时，才以 `ORDERS_ABSENT=confirmed` 重跑。只缺一部分表时一律失败。

```sh
set -eu
ORDERS_ABSENT="${ORDERS_ABSENT:-}"
fail() { echo "停止：$1" >&2; exit 1; }
sql() {
  PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=5s' timeout -k 5 15 \
    runuser -u lpmm -- psql -X -qAt -F ' ' -v ON_ERROR_STOP=1 -h /srv/lpmm -p 59871 -U lpmm_test -d postgres
}
left=$(timeout -k 5 15 docker ps --quiet --filter name=^run-) || fail "docker 报错，或 15 秒内没有应答。查 docker.service 后重跑 U3"
if [ -n "$left" ]; then fail "仍有业务容器，核对结果会变化。先执行 U2"; fi
tables=$(echo "SELECT count(to_regclass(name)) FROM unnest(ARRAY['public.venue_orders','public.hedge_plans','public.hedge_withdrawals',
  'public.hedge_dispatches','public.hedge_recovery_queue','public.hedge_reports']) name" | sql) ||
  fail "读不到主库，或 15 秒内没有应答，不能认定没有未决委托。执行 systemctl start octo-pg.service 后重跑 U3，仍读不到时交负责人"
if [ "$tables" = 0 ] && [ "$ORDERS_ABSENT" = confirmed ]; then
  echo "库中没有委托相关的表，操作者已确认该版本从未下单"
  exit 0
fi
[ "$tables" = 6 ] || fail "库中 6 张委托相关的表只有 $tables 张，不能认定没有未决委托。先核对连接的是本节点的主库。一张都没有，且确认该版本从未下单时，再以 ORDERS_ABSENT=confirmed 重跑 U3。只缺一部分时交负责人"
open=$(sql <<'SQL'
SELECT o.client_order_id, CASE WHEN q.manual OR r.review THEN '需人工处理' ELSE '已发出未结束' END, o.state
FROM venue_orders o LEFT JOIN hedge_recovery_queue q ON (q.entity_id, q.order_id) = (o.entity_id, o.id)
LEFT JOIN LATERAL (SELECT n.review FROM hedge_reports n WHERE (n.entity_id, n.order_id) = (o.entity_id, o.id) ORDER BY n.id DESC LIMIT 1) r ON true
WHERE NOT q.closed OR r.review OR o.plan_id IS NOT NULL AND o.state NOT IN ('FILLED', 'CANCELED', 'REJECTED')
UNION ALL
SELECT p.client_order_id, '已预留未发出', '' FROM hedge_plans p
WHERE NOT EXISTS (SELECT FROM hedge_withdrawals w WHERE (w.entity_id, w.plan_id) = (p.entity_id, p.id))
  AND NOT EXISTS (SELECT FROM hedge_dispatches d WHERE (d.entity_id, d.plan_id) = (p.entity_id, p.id))
ORDER BY 1;
SQL
) || fail "读不出委托，不能认定没有未决委托。查 octo-pg.service 后重跑 U3"
if [ -n "$open" ]; then
  echo "$open"
  fail "还有未决委托，原订单号见上。先到测试网按原订单号查清，做法见 U3 的说明，不要停库、重建或换版"
fi
ended=$(sql <<'SQL'
SELECT (SELECT count(*) FROM venue_orders WHERE plan_id IS NOT NULL AND state IN ('CANCELED', 'REJECTED')) + (SELECT count(*) FROM hedge_withdrawals);
SQL
) || fail "读不出委托的结果。查 octo-pg.service 后重跑 U3"
echo "没有未决委托"
if [ "$ended" != 0 ]; then echo "注意：有 $ended 笔委托已撤销、被拒或撤回。沿用本库换版时，撤销与被拒的须先在运营台确认终态，否则 worker 不做下单校验也会就绪，并且不发出新委托"; fi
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
  recover) fail "主库没有正常停止。要保留数据时执行 systemctl start octo-pg.service 让它重放日志，再执行 U4。U3 已通过且旧数据不再需要时直接执行 N1" ;;
  lost) fail "控制文件写着 shut down，最新检查点之后却还有日志。启动不会重放它们，会丢掉已确认的写入。要保留数据时不要启动，交负责人。U3 已通过且旧数据不再需要时直接执行 N1" ;;
  *) fail "读不到控制文件或日志，无法判断停库是否干净。要保留数据时不要启动，先核对数据盘、pg_controldata 与 pg_waldump。U3 已通过且旧数据不再需要时直接执行 N1" ;;
  esac
}
# 旧单元没有 KillMode=mixed，停库时可能丢掉已确认的写入。
mode=$(systemctl show -p KillMode --value octo-pg.service)
if [ "$mode" != mixed ]; then
  fail "octo-pg.service 的 KillMode 为 $mode，不是 mixed。按首次发布清单第 0 条换上新单元后重跑 U4"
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
  fail "仍有 postgres 进程，多为中断的 N1 留下。用 ps -C postgres -o pid,stat,args 找到数据目录，以 lpmm 执行 pg_ctl -w -D <数据目录> -m fast stop 后重跑 U4。状态为 T 时先对主进程执行 kill -CONT"
fi
clean
echo "主库已停"
```

**停库为什么会丢数据。** systemd 缺省的 `KillMode=control-group` 把 `SIGINT` 同时发给主库的每个进程。主进程收到后先断开会话，再让 checkpointer 写关闭检查点。checkpointer 直接收到 `SIGINT` 时会立刻写关闭检查点，这时其他会话还能提交。控制文件于是写着 `shut down`，下次启动不重放之后的日志，客户端已经收到成功的提交就此丢失。这**不需要主库挂起或超时，普通停库就会发生**。单元加上 `KillMode=mixed` 后只有主进程收到 `SIGINT`。

| 停库方式，持续写入时 | 缺 `KillMode=mixed` | 有 `KillMode=mixed` |
| --- | --- | --- |
| 普通停库，PR #133 评审实测 | 126 次中 6 次丢失 | 120 次 0 丢失 |
| 主进程始终不响应，到时限后被强制结束 | 可能丢失。一次实测已确认 9911 条，启动后剩 173 条 | 控制文件不是 `shut down`，U4 据此失败。重新启动会重放日志，不丢失 |

主库进程只是被挂起（`SIGSTOP`）时，systemd 会让它继续运行，随后正常停库。被挂起但不归 systemd 管的实例，`pg_ctl stop` 会一直等到失败，须先 `kill -CONT`。残留的 `postmaster.pid` 不作依据。

单元与 [PostgreSQL 19 官方示例](https://www.postgresql.org/docs/19/server-start.html)的差异：

| 参数 | 官方 | 本单元 | 取舍 |
| --- | --- | --- | --- |
| `KillMode`、`KillSignal`、`Restart` | `mixed`、`SIGINT`、`on-failure` | 相同 | 另设 `RestartSec=10`，避免连续重启 |
| `Type` | `notify` | `exec` 加 `ExecStartPost` | `notify` 要求服务端以 `--with-systemd` 编译，节点安装的包尚未核对。改为等 `pg_isready` 成功才算启动完成。**不能用 `simple`**：它不等主进程切换到 lpmm 就执行 `ExecStartPost`，节点繁忙时 `kill -0` 会因无权限失败，把正常的启动判为失败，依赖它的登录与采集也随之不启动 |
| `TimeoutSec` | `infinity` | 启动 900 秒，停止 120 秒 | 启动原为 50 秒，崩溃恢复较久时会被中途结束，反复从头恢复。停止到时后强制结束，在 `mixed` 下由下次启动重放日志，不丢数据，所以不无限等待，以免重启主机时卡住 |
| `ExecReload` | `kill -HUP` | 不设 | 改配置都在停库后进行，需要时用 `pg_ctl reload` |
| `After` | `network-online.target` | `docker.service` | 主库监听 docker 网桥地址，须等网桥建立 |

**N1 建新库**（root，主库与作业都已停。须设 `MARKET`、`IMAGE`、`SERVER_CA`，先完成清单第 11、12 条）

`MARKET` 与作业变量 `market` 相同，首尔取 `testnet`。`IMAGE` 是 backend 镜像，与 `images.vars` 中带摘要的引用相同，须已装到节点。`SERVER_CA` 是签发主库服务证书的 CA 证书，内容与各 API 只读目录中的 `ca` 相同，lpmm 须可读。

**一个授权批次只要允许过下单，就不能再用来建库。** 订单号由账户、批次和持仓版本决定，新库的版本从头计数，沿用旧批次会重复使用旧订单号。N3 在允许下单之前把批次登记到 `/etc/octoport/used-batches`，本段见到已登记的批次即拒绝，这时换一份新批次的授权文件（`batch` 换成没有用过的名称）。从未允许下单的批次可以反复重跑本段。授权文件中的 `allowOrders` 必须是 `false`。登记文件不在数据盘上，也不随旧库移走。**重建节点或系统盘时要一并保留，丢失后一律换新批次**，在别处下过单的批次同样不能用。

本段先核对证书：地址覆盖全部监听、与私钥配对、签发链完整且用途为服务端，证书与签发者都至少还有 30 天有效期。主库配置与 HBA 全部由本段写出，不沿用旧配置。旧配置里另有调过的参数时，先加进本段并复核。

迁移与初始数据由一次性容器执行，程序与作业完全相同。`testnet` 的初始数据要查询测试网的余额、交易规则与费率，所以该容器临时使用 worker 的网络与地址，只能经[出网服务](#worker-受控出网)访问 `testnet.binance.vision`。迁移没有网络。授权文件只认运行用户自己的文件，本段把它复制到内存盘供这一次使用，结束后立即删除。新库从此绑定这份授权的账户与批次。

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
MARKET="${MARKET:?testnet 或 multi，与作业变量 market 相同}"
IMAGE="${IMAGE:?带摘要的 backend 镜像，与 images.vars 相同}"
SERVER_CA="${SERVER_CA:?签发主库服务证书的 CA 证书文件}"
DATA=/srv/lpmm/data
LISTEN=172.28.20.1,172.28.21.1,172.28.22.1,172.28.24.1
GRANT=/etc/octoport/worker/spot-testnet.json
COPY=/run/octo-seed/spot-testnet.json
USED=/etc/octoport/used-batches
# 取授权文件中的一项，须恰好出现一次。
one() { [ "$(grep -oiE "\"$1\"[[:space:]]*:" "$GRANT" | wc -l)" = 1 ] && sed -nE "s/.*\"$1\"[[:space:]]*:[[:space:]]*$2[[:space:]]*([,}].*)?\$/\1/p" "$GRANT" | grep .; }
as() { runuser -u lpmm -- "$@"; }
case "$MARKET" in
multi) ;;
testnet)
  [ "$(LC_ALL=C stat -c '%u %a %h %F' "$GRANT" 2>/dev/null)" = "65532 600 1 regular file" ] ||
    fail "$GRANT 不符合要求。须是属主 65532、权限 0600、没有其他硬链接的普通文件"
  [ "$(one allowOrders '(true|false)')" = false ] || fail "$GRANT 中 allowOrders 须恰好一处且为 false。以 ORDERS=false 执行 N3，或换新批次的授权文件"
  # 订单号由账户与批次决定，这里只记二者的摘要。
  { uid=$(one uid '([0-9]{1,19})') && name=$(one batch '"([A-Za-z0-9_-]{1,32})"'); } || fail "$GRANT 中 uid 与 batch 不是各恰好一处。重新生成授权文件"
  batch=$(printf '%s/%s' "$uid" "$name" | sha256sum | cut -d ' ' -f 1)
  used=0
  if [ -e "$USED" ] || [ -L "$USED" ]; then
    [ "$(LC_ALL=C stat -c '%u %a %h %F' "$USED")" = "0 600 1 regular file" ] || fail "$USED 不符合要求。须是属主 root、权限 0600 的普通文件，不要删除，先查明原因"
    used=$(grep -cxF "$batch" "$USED") || [ "$used" = 0 ] || fail "读不了 $USED。先查明原因"
  fi
  [ "$used" = 0 ] || fail "这个授权批次已经允许过下单，用它建库会重复使用旧订单号。换新批次的授权文件后重跑 N1" ;;
*) fail "MARKET 为 $MARKET。填 testnet 或 multi，与作业变量 market 相同" ;;
esac
case "$IMAGE" in *@sha256:*) ;; *) fail "IMAGE 没有摘要。填 images.vars 中 backend 的完整引用" ;; esac
timeout -k 5 15 docker image inspect "$IMAGE" >/dev/null || fail "节点上没有这个 backend 镜像，或 docker 在 15 秒内没有应答。先装好镜像"
test -s /opt/octoport/release.py || fail "/opt/octoport/release.py 不存在。先完成清单第 2 条"
timeout -k 5 90 python3 -B /opt/octoport/release.py image "$IMAGE" || fail "镜像里的 /lpmm 不是发布程序，或 90 秒内没有核对完。原因见上一行，换成由发布包构建的镜像后重跑 N1"
grep -qx "OCTO_EGRESS_MARKET=$MARKET" /etc/octo-egress/market || fail "出网服务的模式与 MARKET 不同。改 /etc/octo-egress/market 并重启 octo-egress.service"
[ "$(systemctl is-active octo-egress.service)" = active ] || fail "出网服务没有运行。先完成「worker 受控出网」第 1～6 步"
if [ -n "$(grep -lx postgres /proc/[0-9]*/comm 2>/dev/null || true)" ]; then fail "仍有 postgres 进程。执行 U2 与 U4 停下后再重跑 N1"; fi
left=$(timeout -k 5 15 docker ps --quiet --filter name=^run-) || fail "docker 报错，或 15 秒内没有应答。查 docker.service 后重跑 N1"
if [ -n "$left" ]; then fail "仍有业务容器。先执行 U2"; fi
cd /srv/lpmm
cert=/srv/lpmm/postgres.crt
key=/srv/lpmm/postgres.key
for file in "$cert" "$key" /srv/lpmm/clients.crt "$SERVER_CA"; do
  as test -s "$file" || fail "$file 不存在，或 lpmm 读不到。先完成清单第 11 条，并核对数据盘已挂到 /srv/lpmm"
done
for ip in $(echo "$LISTEN" | tr ',' ' '); do
  openssl x509 -in "$cert" -noout -checkip "$ip" | grep -q 'does match' || fail "主库证书没有 $ip。用 W1 重新签发，PG_IPS 须含全部网关地址"
done
public=$(as openssl pkey -in "$key" -passin pass: -pubout) || fail "读不了私钥 $key。核对属主 lpmm、权限 0600，且没有口令"
[ "$(openssl x509 -in "$cert" -noout -pubkey)" = "$public" ] || fail "主库证书与私钥不配对。重新安装同一次 W1 输出的 pg/crt 与 pg/key"
# 证书文件可以附带中间证书，根只认 SERVER_CA。
chain() { as openssl verify -purpose sslserver -no-CApath -no-CAstore -CAfile "$SERVER_CA" -untrusted "$cert" "$@" "$cert"; }
chain || fail "主库证书不能由 SERVER_CA 验证，签发者不符、链不完整、用途不符或已过期。用各 API 信任的签发者重新执行 W1"
chain -attime "$(($(date +%s) + 30 * 86400))" || fail "主库证书或签发者 30 天内到期。重新签发后再执行 N1"
OLD="/srv/lpmm/old-$(date -u +%Y%m%dT%H%M%SZ)"
test ! -e "$OLD" || fail "$OLD 已存在。等一秒后重跑 N1"
trap 'timeout -k 5 15 docker rm --force octo-once >/dev/null 2>&1 || true
rm -f "$COPY"
as pg_ctl -w -D "$DATA" -m fast stop >/dev/null 2>&1 || true
echo "N1 未完成，新库不可用。查明上面的报错后直接重跑 N1，残留会一并移走。这次移走的数据在 $OLD" >&2' EXIT
as mkdir "$OLD"
# 新库会生成新的 keys.json、users.json 与 wallet-staff.json，程序不覆盖已有的文件。
for path in "$DATA" /srv/lpmm/keys.json /srv/lpmm/users*.json /srv/lpmm/wallet-staff.json; do
  if [ -e "$path" ]; then as mv "$path" "$OLD/"; fi
done
# 程序要求目录恰为 0700。登录服务的 ACL 会让它变成 0710，由 N2 重新加上。
chmod 0700 /srv/lpmm
as initdb -D "$DATA" --encoding=UTF8 --locale=C -U lpmm_test --auth-local=peer --auth-host=reject >/dev/null
as tee "$DATA/pg_hba.conf" >/dev/null <<'END'
local   postgres lpmm_test                 peer map=owner
local   postgres lpmm_app                  peer map=telemetry
local   postgres octologin                 peer
hostssl postgres lpmm_app  172.28.20.21/32 cert
hostssl postgres lpmm_app  172.28.21.22/32 cert
hostssl postgres lpmm_app  172.28.22.23/32 cert
hostssl postgres lpmm_app  172.28.24.21/32 cert
END
as tee "$DATA/pg_ident.conf" >/dev/null <<'END'
owner     lpmm lpmm_test
telemetry lpmm lpmm_app
END
as tee -a "$DATA/postgresql.conf" >/dev/null <<'END'
port = 59871
unix_socket_directories = '/srv/lpmm'
unix_socket_permissions = 0700
lpmm.runtime = '/srv/lpmm'
listen_addresses = ''
# 不加这一行，写入失败时日志会带上整行数据。
log_error_verbosity = terse
END
# 迁移与初始数据只接受本机套接字，完成后才开放监听。
as pg_ctl -w -D "$DATA" -l /srv/lpmm/server.log start >/dev/null || fail "新库启动失败。查 /srv/lpmm/server.log"
once() {
  timeout -k 5 120 docker run --rm --pull never --name octo-once --user "$(id -u lpmm):$(id -g lpmm)" --read-only --cap-drop ALL \
    --security-opt no-new-privileges --mount type=bind,src=/srv/lpmm,dst=/srv/lpmm --entrypoint /lpmm "$@"
}
once --network none "$IMAGE" --runtime /srv/lpmm --action migrate || fail "迁移失败，或 120 秒内没有完成。核对 IMAGE 是本次发布的镜像"
if [ "$MARKET" = testnet ]; then
  install -d -o lpmm -g lpmm -m 0700 "${COPY%/*}"
  install -o lpmm -g lpmm -m 0600 "$GRANT" "$COPY"
  once --network octoport-worker --ip 172.28.22.23 --add-host testnet.binance.vision:172.28.22.1 \
    --mount "type=bind,src=${COPY%/*},dst=${COPY%/*},readonly" "$IMAGE" \
    --runtime /srv/lpmm --action seed --market testnet --testnet-file "$COPY" ||
    fail "写入初始数据失败，或 120 秒内没有完成。查 journalctl -u octo-egress 看是否连上测试网，再核对授权文件的有效期、账户与 BTC、USDT 余额"
  rm "$COPY"
else
  once --network none "$IMAGE" --runtime /srv/lpmm --action seed || fail "写入初始数据失败，或 120 秒内没有完成。查 /srv/lpmm/server.log"
fi
count=$(PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=5s' timeout -k 5 15 \
  runuser -u lpmm -- psql -X -qAt -h /srv/lpmm -p 59871 -U lpmm_test -d postgres -c 'SELECT count(*) FROM lpmm_runtime_versions') || fail "读不到迁移记录。查 /srv/lpmm/server.log"
as pg_ctl -w -D "$DATA" -m fast stop >/dev/null || fail "新库停不下。用 ps -C postgres -o pid,stat,args 查看"
as tee -a "$DATA/postgresql.conf" >/dev/null <<END
listen_addresses = '$LISTEN'
ssl = on
ssl_cert_file = '$cert'
ssl_key_file = '$key'
ssl_ca_file = '/srv/lpmm/clients.crt'
ssl_min_protocol_version = 'TLSv1.3'
END
trap - EXIT
echo "新库已建成，迁移 $count 个。旧数据在 $OLD，接着执行 N2"
```

**N2 分发密钥并启动**（root，紧接 N1 执行，可以重跑）

新库的 `keys.json` 须装到每个后端的只读目录，登录服务的包装密钥取自同一文件。漏装的后端会拒绝启动。

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
KEYS=/srv/lpmm/keys.json
LOGIN=/opt/octoport/install.sql
test -s "$KEYS" || fail "缺少 $KEYS。先完成 N1"
test -s "$LOGIN" || fail "缺少 $LOGIN。从仓库 deploy/seoul/access 传到节点"
id octologin >/dev/null || fail "没有 octologin 用户。先完成「外部测试」中登录服务的安装"
for role in platform-api ops-api worker; do
  test -d "/etc/octoport/$role" || fail "缺少 /etc/octoport/$role。先完成「节点配置」第 4 步"
done
for role in platform-api ops-api platform-site ops-site wallet-api wallet-site; do
  test ! -e "/etc/octoport/$role/spot-testnet.json" || fail "/etc/octoport/$role 里有测试网授权文件。它只能在 worker 目录，移走后重跑 N2"
done
for role in platform-api ops-api worker wallet-api; do
  # 钱包目录由 W2 装入，还没有装时不在这里建。
  if [ "$role" = wallet-api ] && [ ! -e /etc/octoport/wallet-api/keys.json ]; then continue; fi
  install -o 65532 -g 65532 -m 0600 "$KEYS" "/etc/octoport/$role/keys.json"
done
install -d -o octologin -m 0700 /etc/octo-login
install -o octologin -m 0400 /dev/null /etc/octo-login/auth.new
sed -n 's/^{"Auth":"\([A-Za-z0-9+/=]*\)".*/\1/p' "$KEYS" | base64 -d > /etc/octo-login/auth.new
[ "$(wc -c < /etc/octo-login/auth.new)" = 32 ] || fail "取不出登录密钥。$KEYS 的格式与程序不符，不要启动登录服务"
mv -T /etc/octo-login/auth.new /etc/octo-login/auth
setfacl -m u:octologin:x /srv/lpmm || fail "不能给登录服务授权目录。核对 acl 软件包与文件系统"
systemctl start octo-pg.service || fail "主库启动失败。查 journalctl -u octo-pg，核对证书、监听与 HBA"
[ "$(systemctl is-active octo-pg.service)" = active ] || fail "主库没有保持运行。查 journalctl -u octo-pg"
sql() {
  PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=5s' timeout -k 5 15 \
    runuser -u "$1" -- psql -X -qAt -v ON_ERROR_STOP=1 -h /srv/lpmm -p 59871 -U "$2" -d postgres
}
for ip in 172.28.20.1 172.28.21.1 172.28.22.1 172.28.24.1; do
  timeout -k 5 5 bash -c "</dev/tcp/$ip/59871" || fail "主库没有监听 $ip。先建好对应的 Docker 网络，再执行 systemctl restart octo-pg.service 并重跑 N2"
done
wrong=$(echo "SELECT count(*) FROM pg_hba_file_rules WHERE error IS NOT NULL" | sql lpmm lpmm_test) || fail "读不到主库，或 15 秒内没有应答。查 octo-pg.service"
[ "$wrong" = 0 ] || fail "HBA 有 $wrong 行错误。不要手工修改，核对 N1 后重建"
present=$(echo "SELECT to_regnamespace('seoul_login') IS NOT NULL" | sql lpmm lpmm_test) || fail "读不到主库，或 15 秒内没有应答。查 octo-pg.service"
if [ "$present" = f ]; then sql lpmm lpmm_test < "$LOGIN" || fail "安装登录服务的表失败。重跑 N1、N2"; fi
accounts=$(echo "SELECT count(*) FROM seoul_login.accounts" | sql octologin octologin) || fail "登录服务的用户连不上主库。核对 socket.conf 附加单元"
[ "$accounts" -ge 5 ] || fail "登录服务只有 $accounts 个账号，应至少 5 个。重跑 N1、N2"
echo "主库已启动，密钥已分发"
```

**N3 切换测试网下单**（root，须设 `ORDERS` 为 `true` 或 `false`）

只改授权文件中的 `allowOrders`，不显示文件内容。改为 `true` 之前，或现在已经是 `true` 时，先把批次登记到 `/etc/octoport/used-batches`，登记没有落盘就不改授权文件。该批次从此不能再用来建库。因登记失败而关不掉下单时，按 U2 停作业。不要手工改授权文件，也不要同时执行两个 N3。worker 只在启动时读取，所以改完必须重启它。关闭后只停止发出新委托，已发出的仍按原订单号查询。

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
ORDERS="${ORDERS:?true 或 false}"
GRANT=/etc/octoport/worker/spot-testnet.json
USED=/etc/octoport/used-batches
# 取授权文件中的一项，须恰好出现一次。
one() { [ "$(grep -oiE "\"$1\"[[:space:]]*:" "$GRANT" | wc -l)" = 1 ] && sed -nE "s/.*\"$1\"[[:space:]]*:[[:space:]]*$2[[:space:]]*([,}].*)?\$/\1/p" "$GRANT" | grep .; }
case "$ORDERS" in true | false) ;; *) fail "ORDERS 为 $ORDERS。填 true 或 false" ;; esac
# 同时改写会把授权文件写坏，后到的一个停下。
exec 9< /etc/octoport
flock -n 9 || fail "另一个 N3 正在执行。等它结束后重跑"
[ "$(LC_ALL=C stat -c '%u %a %h %F' "$GRANT" 2>/dev/null)" = "65532 600 1 regular file" ] ||
  fail "$GRANT 不符合要求。须是属主 65532、权限 0600、没有其他硬链接的普通文件"
now=$(one allowOrders '(true|false)') || fail "$GRANT 中 allowOrders 不是恰好一处。重新生成授权文件"
# 现在就是 true 时，可能是手工改成的，已经下过单，所以关闭之前也要登记。
if [ "$ORDERS" = true ] || [ "$now" = true ]; then
  # 订单号由账户与批次决定，这里只记二者的摘要。
  { uid=$(one uid '([0-9]{1,19})') && name=$(one batch '"([A-Za-z0-9_-]{1,32})"'); } || fail "$GRANT 中 uid 与 batch 不是各恰好一处。重新生成授权文件"
  batch=$(printf '%s/%s' "$uid" "$name" | sha256sum | cut -d ' ' -f 1)
  used=0
  if [ -e "$USED" ] || [ -L "$USED" ]; then
    [ "$(LC_ALL=C stat -c '%u %a %h %F' "$USED")" = "0 600 1 regular file" ] || fail "$USED 不符合要求。须是属主 root、权限 0600 的普通文件，不要删除，先查明原因"
    used=$(grep -cxF "$batch" "$USED") || [ "$used" = 0 ] || fail "读不了 $USED。先查明原因"
  fi
  # 先登记，再改授权文件。重复执行不重复登记。
  if [ "$used" = 0 ]; then
    { echo "$batch" >> "$USED" && sync "$USED" /etc/octoport; } || fail "批次没有登记成功，授权文件没有改动。查 /etc/octoport 所在磁盘后重跑 N3"
    [ "$(grep -cxF "$batch" "$USED")" = 1 ] || fail "批次登记后读不回来，授权文件没有改动。查 $USED 后重跑 N3"
  fi
fi
install -o 65532 -g 65532 -m 0600 /dev/null "$GRANT.new"
sed -E 's/("allowOrders"[[:space:]]*:[[:space:]]*)(true|false)/\1'"$ORDERS/" "$GRANT" > "$GRANT.new"
mv -T "$GRANT.new" "$GRANT"
echo "allowOrders 已由 $now 改为 $ORDERS，重启 worker 后生效"
```

## 钱包私有预览

**首次发布只开预览**，登录与全部业务请求返回 503 `UNAVAILABLE`，只能看页面、网络和证书是否正确。变量 `wallet_enabled` 缺省 false，单独开关，不影响机构端。登录与注册另由 `wallet_file` 与 `wallet_smtp_host` 打开，都缺省关闭，见[启用钱包配置](#启用钱包配置)与[发信出网](#发信出网)。

1. 签发证书（W1），装入 `/etc/octoport/wallet-api` 与 `/etc/octoport/wallet-site` 两个只读目录（W2），建立 internal 网桥 octoport-wallet（W3）。网段 172.28.24.0/24，网关 .1，动态地址段 .128/25。
2. 主库对 172.28.24.1 的监听和钱包 API 的 HBA 条目由 [N1](#建新库与换版) 建库时写好，主库服务证书的 SAN 须含该 IP。
3. [主机防火墙](#主机防火墙)只放行 172.28.24.21 到 172.28.24.1:59871，填了发信域名后另放行 465，拒绝钱包站点到主库、钱包与其他网桥互访、管理端口和 IMDS。
4. agent.hcl 的变更需重启 Nomad 客户端，先在停机窗口完成，重启前两个只读目录须已建好。然后用 `-var wallet_enabled=true` 执行 validate 和 plan。计划应当只新增 wallet-api 与 wallet-site，出现其他组变化即停止。
5. 管理员用 SSM 的 AWS-StartPortForwardingSessionToRemoteHost，远端主机填 172.28.24.31、远端端口 8443、本机端口 15175，打开 https://wallet.localhost:15175/app 并核验私有签发链。TLS 由钱包站点终止，节点上不增加监听，不写入 Caddyfile，不加公网域名。本机端口必须是 15175，否则站点按错误来源返回 403。
6. 预期结果：页面 200，`/wallet/v1/session` 503 `UNAVAILABLE`，`/v1/session` 404，错误 Host 403，公网入口访问不到钱包。

**W1 签发证书**（隔离端，须设 `DB_CA`、`WEB_CA`、`PG_IPS`、`OUT`）

两个签发目录各含 `ca` 与 `ca.key`，**须与现有环境的两套签发者一致**，只有一套时填同一个目录。

`DB_CA` 签发主库的服务证书和 API 连主库用的客户端证书。各 API 与 worker 目录中的 `ca`、主库的 `clients.crt`、N1 的 `SERVER_CA` 都是它。`WEB_CA` 签发 API 与站点的服务证书。各站点目录中的 `ca` 是它。

执行前用 `openssl x509 -noout -fingerprint -sha256 -in` 核对：`DB_CA/ca` 与节点上 `/etc/octoport/platform-api/ca` 相同，`WEB_CA/ca` 与 `/etc/octoport/platform-site/ca` 相同。`PG_IPS` 是主库现有的全部网关地址，以空格分隔。私钥只经受控通道传到节点，不入库。

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
DB_CA="${DB_CA:?主库与客户端证书的签发目录}"
WEB_CA="${WEB_CA:?API 与站点证书的签发目录}"
PG_IPS="${PG_IPS:?主库现有网关地址，例如 172.28.20.1 172.28.21.1 172.28.22.1}"
OUT="${OUT:?尚不存在的输出目录}"
for dir in "$DB_CA" "$WEB_CA"; do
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
issue "$DB_CA" "$OUT/pg/" octo-pg serverAuth "$san"
issue "$WEB_CA" "$OUT/wallet-api/" wallet-api serverAuth IP:172.28.24.21
issue "$WEB_CA" "$OUT/wallet-site/" wallet.localhost serverAuth DNS:wallet.localhost
issue "$DB_CA" "$OUT/wallet-api/client." lpmm_app clientAuth DNS:wallet-api.invalid
# API 用它核对主库，站点用它核对 API。
cp "$DB_CA/ca" "$OUT/wallet-api/ca"
cp "$WEB_CA/ca" "$OUT/wallet-site/ca"
trap - EXIT
echo "证书已签发到 $OUT"
```

**W2 装入只读目录**（root，须设 `SRC`，即 W1 的输出目录）

只用于首次装入。证书 90 天到期，更换时重新执行 W1，再执行 W8，不要重跑 W2。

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
# 里面的密钥移走后客户资料就读不出来，先于其他提示。
if [ -e /etc/octoport/wallet-api/wallet.json ] || [ -L /etc/octoport/wallet-api/wallet.json ]; then
  fail "/etc/octoport/wallet-api 已有 wallet.json，内含客户资料的密钥。不要移走这个目录，也不要重跑 W2。只换证书执行 W8"
fi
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
  --ip-range 172.28.24.128/25 octoport-wallet || fail "建网失败，或 60 秒内没有应答。重跑 W3 可看出是否已经建成。提示网段重叠时，查是否有不带 --subnet 的 check_container.py 正在运行"
timeout -k 5 15 docker network inspect octoport-wallet --format '{{.Internal}} {{json .IPAM.Config}}' ||
  fail "网络已建但读不到配置。查 docker.service，恢复后人工核对"
```

**W5 初始化停发开关**（lpmm，主库运行时执行，须设 `WHO`）

`WITHDRAWAL` 管新建提现，`PAYOUT` 管领取付款发送权。**缺行即停用**，两行都不写时提现与付款均不能进行。首次部署是否写入须先裁定，这里只给出方法：两行都以停用状态写入，留下操作人与原因，效果与缺行相同，但有记录可查。

```sh
set -eu
fail() { echo "停止：$1" >&2; exit 1; }
WHO="${WHO:?操作人标识}"
sql() {
  PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=5s' timeout -k 5 15 \
    psql -X -qAt -v ON_ERROR_STOP=1 -v who="$WHO" -h /srv/lpmm -p 59871 -U lpmm_test -d postgres
}
found=$(echo "SELECT to_regclass('public.wallet_controls') IS NOT NULL" | sql) || fail "读不到主库，或 15 秒内没有应答。先查 octo-pg.service"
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

**W6 生成钱包配置**（root，W2 之后，须设 `SUPPORT`，即信中写给客户的客服邮箱）

生成 `/etc/octoport/wallet-api/wallet.json`，含 32 字节随机密钥与客服邮箱，不含发信参数。**客户资料全部用这把密钥加密，丢失后无法恢复，也不能换一把了事**，所以已存在时一律拒绝，不覆盖。移走的旧目录里还有 `wallet.json`，或库中已有钱包客户时，同样拒绝，须找回原来的密钥。主库须在运行，读不到时也拒绝。不打印内容。写入后立即经受控通道另存一份加密备份，与主库备份分开保管。重建新库不影响它，不必重做。

```sh
set -eu
umask 077
export LC_ALL=C
fail() { echo "停止：$1" >&2; exit 1; }
SUPPORT="${SUPPORT:?客服邮箱}"
DIR=/etc/octoport/wallet-api
FILE=$DIR/wallet.json
case "$SUPPORT" in *[!A-Za-z0-9._+@-]*) fail "SUPPORT 只能是一个邮箱地址，不带名称、空格或引号" ;; esac
printf '%s\n' "$SUPPORT" | grep -qxE '[^@]+@[A-Za-z0-9-]+([.][A-Za-z0-9-]+)+' || fail "SUPPORT 不是完整的邮箱地址。改正后重跑 W6"
test -s "$DIR/db" || fail "$DIR 还没有装好。先执行 W2"
if [ -e "$FILE" ] || [ -L "$FILE" ]; then
  fail "$FILE 已存在，不覆盖。其中的密钥丢失后客户资料无法读取。改发信参数执行 W7，换密钥按「启用新密钥分两步」"
fi
for old in "$DIR".bad-*/wallet.json; do
  if [ -e "$old" ] || [ -L "$old" ]; then
    fail "$old 是以前的密钥，不能另生成一把同版本的。沿用时把它移回 $FILE。确认从未有过客户时，把它移出 /etc/octoport 另行保管后重跑 W6"
  fi
done
# 新密钥读不出旧客户的资料。没有这张表的旧版本也不能启用钱包配置。
users=$(cd / && echo 'SELECT count(*) FROM wallet_users' | PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=5s' timeout -k 5 15 \
  runuser -u lpmm -- psql -X -qAt -v ON_ERROR_STOP=1 -h /srv/lpmm -p 59871 -U lpmm_test -d postgres) ||
  fail "读不到主库中的钱包客户，不能确认有没有旧资料。查 octo-pg.service 与库版本后重跑 W6"
[ "$users" = 0 ] || fail "库中已有 $users 个钱包客户，资料由原来的密钥加密。从备份找回 wallet.json，不要生成新的"
NEW=
trap '[ -z "$NEW" ] || rm -f "$NEW"' EXIT
trap 'exit 1' HUP INT TERM
NEW=$(mktemp "$DIR/.wallet.json.XXXXXX") || fail "$DIR 不能写入。查数据盘是否已满或只读"
secret=$(openssl rand -base64 32) || fail "openssl 没有给出随机数。查 openssl 后重跑 W6"
printf '%s\n' "$secret" | grep -qxE '[A-Za-z0-9+/]{43}=' || fail "随机数不是 32 字节。查 openssl 后重跑 W6"
printf '{\n  "currentKey": 1,\n  "keys": [{"version": 1, "secret": "%s"}],\n  "supportEmail": "%s"\n}\n' "$secret" "$SUPPORT" > "$NEW"
chown 65532:65532 "$NEW"
sync "$NEW"
# 硬链接在目标已存在时失败，两次同时执行也只有一次成功。
ln -T "$NEW" "$FILE" || fail "$FILE 刚被另一次执行写入，本次没有改动。核对后不要重跑"
rm "$NEW"
sync "$DIR"
stat -c '%n %u:%g %a' "$FILE"
echo "钱包配置已生成，没有发信参数。立即另存加密备份"
```

**W7 写入发信参数**（root，W6 之后，须设 `SMTP`，即参数文件的路径）

参数文件由操作者经受控通道放到节点，属主 root，权限 0600，UTF-8 编码。恰好五行，形如 `名称=值`，名称依次为 `host`（发信服务器域名）、`username`、`password`、`sender`（发件地址）与 `senderName`（发件人名称）。值按原样填写，不加引号。

端口固定 465，全程 TLS，不能改。`host` 须与 `/etc/octo-egress/mail` 相同。可以重跑，以新参数替换旧参数，密钥不变。接入附件存储时手工加入的 `documents` 须写成一行，放在 `keys` 与 `supportEmail` 之间，W7 会原样保留。写入后**删除参数文件**，并重启 wallet-api 才生效。

```sh
set -eu
umask 077
export LC_ALL=C
fail() { echo "停止：$1" >&2; exit 1; }
SMTP="${SMTP:?发信参数文件}"
DIR=/etc/octoport/wallet-api
FILE=$DIR/wallet.json
exec 9< "$DIR" || fail "缺少 $DIR。先执行 W2 与 W6"
flock -n 9 || fail "另一个 W7 或 W8 正在执行。等它结束后重跑"
[ "$(stat -c '%u:%g %a %h %F' "$FILE" 2>/dev/null)" = "65532:65532 600 1 regular file" ] || fail "$FILE 不存在，或属主、权限、链接数不符。没有时先执行 W6，否则人工核对"
# 只改 W6 与 W7 写出的样子，手工改过的不碰。
[ "$(sed -e '/^  "smtp": {.*},$/d' -e '/^  "documents": {.*},$/d' -e 's/^  "currentKey": [0-9]*,$/A/' -e 's/^  "keys": \[{.*}\],$/B/' -e 's/^  "supportEmail": "[^"]*"$/C/' "$FILE" | tr '\n' ' ')" = "{ A B C } " ] ||
  fail "$FILE 不是 W6 写出的格式，没有改动。人工核对后手工填写 smtp 一段"
[ "$(stat -c '%u %a %h %F' "$SMTP" 2>/dev/null)" = "0 600 1 regular file" ] || fail "$SMTP 须是 root 所有、权限 0600 的普通文件"
[ "$(tr -d '\n' < "$SMTP" | tr -cd '[:cntrl:]' | wc -c)" -eq 0 ] || fail "$SMTP 含控制字符，例如 Windows 换行。改正后重跑 W7"
iconv -f UTF-8 -t UTF-8 "$SMTP" > /dev/null 2>&1 || fail "$SMTP 不是 UTF-8 编码。改正后重跑 W7"
[ "$(grep -ac '' "$SMTP")" -eq 5 ] || fail "$SMTP 须恰好五行，没有空行或注释"
for name in host username password sender senderName; do
  [ "$(grep -ac "^$name=." "$SMTP")" -eq 1 ] || fail "$SMTP 中 $name= 须恰好一行，且有值"
done
value() { sed -n "s/^$1=//p" "$SMTP"; }
[ "$(value host)" = "$(sed -n 's/^OCTO_EGRESS_SMTP_HOST=//p' /etc/octo-egress/mail 2>/dev/null)" ] || fail "host 与 /etc/octo-egress/mail 不同。先按「发信出网」第 2 步改为一致"
value sender | grep -qxE '[A-Za-z0-9._+-]+@[A-Za-z0-9-]+([.][A-Za-z0-9-]+)+' || fail "sender 只能是一个邮箱地址，名称填在 senderName"
quoted() { value "$1" | sed 's/[\\"]/\\&/g'; }
NEW=
trap '[ -z "$NEW" ] || rm -f "$NEW"' EXIT
trap 'exit 1' HUP INT TERM
NEW=$(mktemp "$DIR/.wallet.json.XXXXXX") || fail "$DIR 不能写入。查数据盘是否已满或只读"
{
  sed -n '1,/^  "keys": /p' "$FILE"
  printf '  "smtp": {"host": "%s", "port": 465, "security": "tls", "username": "%s", "password": "%s", "sender": "%s", "senderName": "%s"},\n' \
    "$(quoted host)" "$(quoted username)" "$(quoted password)" "$(quoted sender)" "$(quoted senderName)"
  sed -e '1,/^  "keys": /d' -e '/^  "smtp": /d' "$FILE"
} > "$NEW"
[ "$(sed '/^  "smtp": /d' "$NEW")" = "$(sed '/^  "smtp": /d' "$FILE")" ] || fail "新文件除发信参数外与原文件不同，没有改动。人工核对 $FILE"
chown 65532:65532 "$NEW"
sync "$NEW"
mv -T "$NEW" "$FILE"
sync "$DIR"
echo "发信参数已写入。删除 $SMTP，再重启 wallet-api"
```

**中断后的残留**：W6 与 W7 先写同目录下的临时文件 `.wallet.json.*`，正常失败、Ctrl-C、断开会话或被 `TERM` 终止时都会删除它。断电或被 `KILL` 终止时可能留下，**里面同样有密钥**。用 `ls -lA /etc/octoport/wallet-api` 核对：

- 没有 `wallet.json`：W6 没有完成，密钥从未启用。删除临时文件，重跑 W6。
- `wallet.json` 存在：它是完整的，不论停在哪一步。只删除临时文件，不动 `wallet.json`。停在 W6 时两个名字指向同一个文件，删掉临时文件才能执行 W7。停在 W7 时重跑 W7。
- W8 留下的是 `*.new`，重跑 W8 即可。

**W8 更换钱包证书**（root，须设 `SRC`，即重新执行 W1 得到的输出目录）

只替换 `wallet-api` 的 `crt`、`key`、`client.crt`、`client.key` 与 `wallet-site` 的 `crt`、`key`。`wallet.json`、`keys.json`、`db` 与两个 `ca` 都不动。签发者须与原来相同，更换签发者会影响主库与监控，须另行评审。运行中的进程继续用旧证书，完成后依次重启 wallet-api、wallet-site。W1 同时签发的 `pg` 证书不在这里使用。`wallet-documents` 的客户端证书也不在这里更换，见[附件存储与病毒扫描](../README.md#附件存储与病毒扫描)的启用步骤第 8 条。

```sh
set -eu
umask 077
fail() { echo "停止：$1" >&2; exit 1; }
SRC="${SRC:?W1 输出目录在节点上的位置}"
API=/etc/octoport/wallet-api
SITE=/etc/octoport/wallet-site
for path in wallet-api/ca wallet-api/crt wallet-api/key wallet-api/client.crt wallet-api/client.key wallet-site/ca wallet-site/crt wallet-site/key; do
  test -s "$SRC/$path" || fail "$SRC 缺少 $path。重新传送完整的 W1 输出目录"
  test -s "/etc/octoport/$path" || fail "/etc/octoport/$path 不存在，还没有装好。首次装入执行 W2"
done
exec 9< "$API" || fail "读不到 $API。核对权限"
flock -n 9 || fail "另一个 W7 或 W8 正在执行。等它结束后重跑"
for role in wallet-api wallet-site; do
  cmp -s "$SRC/$role/ca" "/etc/octoport/$role/ca" || fail "$SRC/$role/ca 与现有的不同，签发者已变。用原来的签发者重新执行 W1"
done
pair() { # 证书与私钥的前缀 签发证书 用途 名称
  openssl verify -CAfile "$2" -purpose "$3" "$4" "$5" "$1crt" > /dev/null 2>&1 || fail "$1crt 已过期，或签发者、用途、名称不符。重新执行 W1"
  [ "$(openssl x509 -in "$1crt" -noout -pubkey)" = "$(openssl pkey -in "$1key" -pubout)" ] || fail "$1crt 与 $1key 不是一对。重新传送完整的 W1 输出目录"
}
pair "$SRC/wallet-api/" "$SITE/ca" sslserver -verify_ip 172.28.24.21
pair "$SRC/wallet-api/client." "$API/ca" sslclient -verify_hostname wallet-api.invalid
pair "$SRC/wallet-site/" "$SITE/ca" sslserver -verify_hostname wallet.localhost
trap 'echo "W8 未完成，新旧证书可能混在一起。先不要重启钱包，查明原因后以同一个 SRC 重跑 W8" >&2' EXIT
trap 'exit 1' HUP INT TERM
swap() {
  install -o 65532 -g 65532 -m 0600 "$SRC/$1" "/etc/octoport/$1.new"
  sync "/etc/octoport/$1.new"
  mv -T "/etc/octoport/$1.new" "/etc/octoport/$1"
}
for path in wallet-api/crt wallet-api/key wallet-api/client.crt wallet-api/client.key wallet-site/crt wallet-site/key; do swap "$path"; done
sync "$API" "$SITE"
trap - EXIT
openssl x509 -in "$API/crt" -noout -enddate
echo "证书已更换。依次重启 wallet-api 与 wallet-site"
```

**容量限制**：钱包站点与 API 各 112 MiB，与机构端 3328 MiB、监控 1216 MiB 合计 4768 MiB。以后启用 `wallet-documents`、`wallet-channels` 各另加 112 MiB，后者以 `GOMEMLIMIT=64MiB` 运行。Nomad 预留 3072 MiB，节点可见内存须不少于 7840 MiB，以 `timeout -k 5 30 nomad node status -namespace=default -self` 的实际值为准。不足时计划会报告无法放置，不要压缩机构端。

附件须先登录，API 只凭请求头就拒绝未登录的请求。站点和 API 各自最多同时处理 4 个附件，每个来源（IPv4 单地址、IPv6 的 /64）最多 2 个，每个客户 1 个，超出立即返回 503 和 `Retry-After: 10`，不读正文并断开。其他请求不占名额。站点另设 `NODE_OPTIONS=--max-semi-space-size=1`，让转发过的数据尽早回收。

用发布镜像复测。脚本需要 Nomad 2.1.1，先用它解析作业，再按其中的地址、参数、用户、只读根、权限和内存限额启动容器，网络为 internal，禁用交换区。镜像名取自 `images.py` 的输出：

```sh
python3 -B deploy/seoul/check_container.py --subnet 172.28.25.0/24 --backend <backend 镜像> --wallet <wallet 镜像>
```

脚本先注册 4 个测试客户，附件经 API 加密后写入脚本自带的存储替身。每个客户端连续反复上传 5 MiB，先发到只差一个字节再等 0.3 秒。

**下表与表后的占用数字测于附件改为先登录之前，当时 API 读完即丢弃。** 现在多了加密与写入存储，以 PR 的 `staging-release` 与节点复测为准。本机进程的驻留内存复测见下文。下表是 linux/arm64 本机执行时 cgroup `memory.peak` 的多轮范围，单位 MiB，限额均为 112，**没有 OOM**：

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
- **linux/amd64 在本机只能模拟执行，API 在 112 下被系统终止，不能代表原生 amd64。** 放宽到 256 后，空闲时的不可回收部分仍比 arm64 多约 50。原生 amd64 已在 PR #130 的 CI 中达标，API 最高 63，站点最高 39。该结果由 `staging-release` 检查的最后一步给出，每次 PR 都在 GitHub 的 amd64 运行器上构建镜像并运行本脚本，不达标即失败。运行器不是首尔节点，**开启钱包前仍须在节点上重跑本脚本**，带 `--subnet 172.28.25.0/24`，与 octoport-wallet 是否已建无关。启用钱包配置后散列另占 19 MiB，须以 `--accounts` 另测，同一检查先运行它，再按作业限额测附件。实测大于 112 时，先提高 `wallet_api_memory` 的缺省值，未启用钱包配置的作业不受影响。见[启用钱包配置](#启用钱包配置)。
- **172.28.25.0/24 不在[主机防火墙](#主机防火墙)的规则内。** 检查期间，这个网段的容器能访问节点上监听全部地址或 172.28.25.1 的端口。网络是 internal，没有外网。容器只有本仓库的镜像、锁定摘要的 PostgreSQL 与 Node 镜像和脚本自带的替身，结束即删。只在维护时段运行，不要把长期服务放进这个网段。

没有容器时可用 `LPMM_TEST_PG_BIN=/absolute/path/to/pg19/bin python3 -B deploy/seoul/check_memory.py` 测本机进程的驻留内存。它同样使用已登录客户与存储替身。macOS arm64 上 40 并发时站点最高 94，API 最高 92，均低于 112。去掉 4 个的上限后，40 并发时 API 直连峰值从 91 升到 448（改为先登录之前的数据）。

负载脚本给每个请求设了时限：附件 35 秒，登录与普通请求 15 秒，都长于程序自己的时限。**超时单独计数，出现一个即失败**，不重试、不换更大的限额，报出直连的服务、限额、并发、哪类请求停在哪一步、各容器状态、`memory.events`、`memory.pressure`、`memory.stat` 的缺页与回填，以及数据库连接按状态与等待的计数，不含查询文本。取现场的每条命令限 10 秒，取不到的写「读不到」，其余照报。准备测试客户超过 120 秒也失败，并报出停在第几位客户的哪个请求。只有容器被 `OOMKilled` 时才算内存不足。

一个来源占满 2 个名额只影响自己。**目前首尔入口只报一个地址，全部客户算同一来源，全站同时只能传 2 个附件**，须先让入口传递真实地址。

### 启用钱包配置

预览通过后另作一次变更，须另行批准。只改 wallet-api，其他各组、钱包站点与数据库都不动。

1. 实测内存。在节点上从清单第 3 条导出的目录运行，它用临时网段，octoport-wallet 已建好也能运行：

   ```sh
   python3 -B deploy/seoul/check_container.py --native --accounts --subnet 172.28.25.0/24 --backend <backend 镜像> --wallet <wallet 镜像>
   ```

   它以合成密钥启动 API，让陌生人登录与已登录客户上传附件同时进行，附件经加密写入脚本自带的存储替身，**一个值同时覆盖登录散列与附件**。从 112 MiB 起每次加 16，打印每档实测与够用的最小值。**够用的值大于 112 时，节点可见内存须比 7840 MiB 多出同样的差额**，不足先扩容。定下后加 `--api-memory <该值>` 再跑一次，须通过。CI 用 `--api-memory job` 只核对作业的缺省值，不足即失败，不会换更大的值通过。
2. 执行 W6，另存加密备份。
3. `images.vars` 加 `wallet_file = true` 与 `wallet_api_memory = <该值>`，不设 `wallet_smtp_host`。validate、plan，只应改动 wallet-api，核对后发布。
4. 核对：未登录的 `/wallet/v1/session` 由 503 变为 401，任意邮箱登录答 401 `INVALID_CREDENTIALS`，注册仍为 503 `UNAVAILABLE`。注册、重发、找回密码、换邮箱与恢复都要发信，**没有发信参数时一律 `UNAVAILABLE`，登录与修改密码可用**。此时库中没有客户，没有人能登录成功。
5. 打开告警：把 `/etc/octoport/wallet-site/ca` 复制为 `/opt/octo-monitor/wallet-ca`，属主 root，权限 0644。它是公开证书，不是私钥。更新 `exporter.py` 与 [采集单元](monitor/octo-metrics.service)，重启采集服务，重新渲染发布监控作业。`lpmm_wallet_up` 为 0 持续 30 秒告警 `LPWalletDown`。没有这个文件时不探测、不告警。

关闭时把 `wallet_file` 改回 false 重新发布，并删除 `/opt/octo-monitor/wallet-ca`。`wallet.json` 保留，不要删除。

### 发信出网

wallet-api 接在 internal 网络上，没有外网路由。发信域名在容器内指向网关 172.28.24.1，由 [octo-egress-mail.service](egress/octo-egress-mail.service) 接收，按 TLS 握手中的域名放行后原样转发到该域名的 465，**不解密**，证书仍由 wallet-api 核对。它与 worker 的出网服务分开监听，只接受 172.28.24.21，只放行一个域名，解析到私网、链路本地或 IPv6 地址即拒绝。没有填域名时不监听，防火墙也不放行。

**只用 465，不用 587。** 程序两种都支持，但 587 先明文后加密，代理在加密之前看不到域名，只能按地址放行，名单就失去作用。服务商须提供 465 的全程 TLS，只有 587 时另行评审，不放宽证书校验。

1. **基础安全组目前只放行 TCP 443 出站，465 不通。** 须另行批准，在 [free](free/main.tf) 以 `smtp_egress = true` 重新 plan，只应多出一条 TCP 465 出站，应用后 host 应为零差异。安全组不能限制域名，这一层由出网服务负责。
2. 安装 [mail.cfg](egress/mail.cfg) 与 [mail](egress/mail) 到 `/etc/octo-egress/`，单元到 `/etc/systemd/system/`，属主 root，文件 0644。在 `/etc/octo-egress/mail` 填 `OCTO_EGRESS_SMTP_HOST=<发信服务器域名>`，小写，不带端口。同时更新 [octo-firewall.service](firewall/octo-firewall.service)，执行 `systemctl daemon-reload`。
3. 执行 `systemctl reload octo-firewall.service`，`iptables -t mangle -S OCTO-INPUT` 中恰有一条 172.28.24.21 到 172.28.24.1 的 465。再执行 `systemctl enable --now octo-egress-mail.service`，用 `ss -ltnp` 核对只监听 172.28.24.1:465。
4. 执行 W7 写入发信参数，删除参数文件。
5. `images.vars` 加 `wallet_smtp_host`，与第 2 步相同。validate、plan，只应改动 wallet-api，核对后发布。
6. 用自己的邮箱注册一次，确认收到验证邮件。失败时查 wallet-api 日志的「钱包邮件未送出」与 `journalctl -u octo-egress-mail`。**发信失败没有告警**：采集不探测发信服务器，邮件积压的监控由 `OC20` 承接。

更换服务商时按第 2～5 步重做。停用时清空域名，重载防火墙，停用该单元，去掉 `wallet_smtp_host` 后重新发布。

### 公开之前

本次不开放公网，边缘配置中仍没有钱包的域名与地址。以后开放须另行批准，并至少完成：

- **传递真实来源地址。** 登录、注册与找回密码按来源限流。现在站点看到的对端是网关，来源相同时全部客户共用一份次数，任何人 15 分钟内 30 次失败就能让所有人登录不了。做法用现有机制：钱包站点设 `LPMM_SITE_PROXY` 为公网入口连接站点所用的单个地址，入口以 `header_up X-Lpmm-Client-IP {remote_host}` 覆盖浏览器提交的同名头，规则见[部署说明](../README.md)。开放前从两个不同网络各登录失败一次，核对记下的来源不同。
- 启用附件时，先接好[存储与病毒扫描](../README.md#附件存储与病毒扫描)及其出网。附件已按客户与来源限流（OC05），但没有真实来源地址时全站同时只能传 2 个。
- 按来源的请求量上限，成功登录也计入，由 OC20、OC22 完成。每个进程同时只算一次散列、另有 8 个排队，一个持有账户的人反复登录就能占满。

## worker 受控出网

worker 接在 internal 网络上，没有外网路由。行情域名在容器内由 `extra_hosts` 指向网关 172.28.22.1，由节点上的 [octo-egress.service](egress/octo-egress.service) 接收，按 TLS 握手中的域名（SNI）放行后原样转发，**不解密**，证书仍由 worker 核对。平台、运营与各站点没有 `extra_hosts`，仍完全无外网。钱包 API 缺省也没有，只在接入发信服务器时有一个，见[发信出网](#发信出网)。安全组、公网入站和 DNS 都不改。

| `market` | 放行的域名，均为 TCP 443 |
| --- | --- |
| `testnet`，首尔现用 | `stream.testnet.binance.vision`、`testnet.binance.vision`，以及 USDT/USD 汇率来源 `www.bitstamp.net`、`api.kraken.com`、`api.exchange.coinbase.com` |
| `multi`，只看公开行情 | `data-stream.binance.vision`，以及同样三个汇率来源 |

两种模式互斥，测试网模式下正式网行情域名同样被拒绝。

使用 Amazon Linux 源中的 HAProxy 3.0 LTS，配置见 [haproxy.cfg](egress/haproxy.cfg)。以下情形一律拒绝：来源不是 172.28.22.23，域名不在名单内，没有 SNI，明文，以及解析结果是私网、链路本地、回环、保留或 IPv6 地址。单元另以 `IPAddressDeny` 封住全部私网地址，只留 worker 与 VPC 的 DNS，配置写错时仍有一层。内存上限 64 MiB，从节点为主机预留的 3072 MiB 中出，**不增加 Nomad 预留**。32 路并发各下载 20 MiB 时峰值约 24 MiB，空闲约 19 MiB（linux/amd64 容器，在 arm64 本机模拟执行，原生 amd64 由 CI 给出）。

**局限**：

- SNI 由发起方填写，可以伪造。但目的地址由代理自行解析名单内的域名得到，伪造 SNI 仍只能到达这几个域名的服务器，不能借此访问别的地址。
- 这些域名多在共用的内容分发网络上，代理看不到加密后的内容，不能排除有人经同一网络访问其他站点（域前置），也不能限制请求的路径或次数。
- DNS 应答没有签名校验。应答被篡改到另一个公网地址时，由 worker 的证书核对拦下。

### 安装与切换

以 root 执行。第 1～4 步不影响现有服务，第 5～8 步须在停机窗口内，第 6 步须在 N1 之前，公网入口与 worker 会短暂中断。

1. 预览 `dnf install --assumeno haproxy-3.0.31-1.amzn2023.0.2.x86_64`。只能有新装，出现任何升级、降级、重装或删除即停下，尤其是 `docker`、`containerd`、`systemd` 与 `postgresql19`。无误后执行 `dnf install haproxy-3.0.31-1.amzn2023.0.2.x86_64`，用 `rpm -q haproxy` 核对版本。软件包自带的 `haproxy.service` 不使用，`systemctl is-enabled haproxy.service` 须为 `disabled`。
2. 安装 [haproxy.cfg](egress/haproxy.cfg) 与 [market](egress/market) 到 `/etc/octo-egress/`，单元到 `/etc/systemd/system/`，属主 root，目录 0755，文件 0644，核对摘要，执行 `systemctl daemon-reload`。`market` 中的值须与作业变量 `market` 相同。
3. 用 `resolvectl dns` 或 `/etc/resolv.conf` 核对节点的 DNS 是 10.20.0.2，即 VPC 网段的第二个地址。不同时停下，`haproxy.cfg` 的 `nameserver` 与单元的 `IPAddressAllow` 要一起改并复核。
4. 执行 `OCTO_EGRESS_MARKET=testnet haproxy -c -f /etc/octo-egress/haproxy.cfg`，须退出 0。把 `OCTO_EDGE_ADDRESS=<节点私网地址>` 写入 `/etc/octo-edge/address`，地址取自 `ip -4 addr`，在 10.20.10.0/24 内。它不是秘密，但不要写回仓库。
5. 停 `octo-edge.service`。**现有公网入口监听全部地址的 443，出网服务与它冲突，不能启动。** 换上新的 [Caddyfile](edge/Caddyfile) 与 [octo-edge.service](edge/octo-edge.service)，旧文件另存，执行 `systemctl daemon-reload`，再以同一个 `OCTO_EDGE_ADDRESS` 环境变量运行 `caddy validate --config /etc/octo-edge/Caddyfile --adapter caddyfile`。
6. 执行 `systemctl enable --now octo-egress.service`。用 `ss -ltnp` 核对它只监听 172.28.22.1:443，`journalctl -u octo-egress` 没有报错。[主机防火墙](#主机防火墙)须已加载，它只放行 172.28.22.23 到 172.28.22.1:443。
7. 更新 `/opt/octo-monitor/` 下的 `exporter.py`、`metrics.py` 与 [采集单元](monitor/octo-metrics.service)，后者要用 `haproxy` 用户组，**须先完成第 1 步**，否则采集服务不能启动。监控作业按[私网监控与恢复](#私网监控与恢复)重新渲染发布，以带上新的采集项与告警。
8. 发布带 `market` 的新作业，worker 打印 `LPMM_WORKER_READY` 后再启动登录、采集与公网入口。两个公网域名各登录一次，`lpmm_egress_up` 全部为 1。`allowOrders` 为 `false` 时平台能看到真实盘口，询价返回 `NO_QUOTE`，打开下单权限后才有报价。

### 中断与恢复

来源中断时 worker 收不到新盘口，已有盘口与汇率数秒内过期，随即停止报价和成交，不会改用别的数据。按情形恢复：

- **只断行情连接**：worker 进程不退出，自动重连。
- **测试网限流（429 或 418）**：worker 进程不退出，停报停成，等到对方给出的时刻自动继续，日志有「测试网要求停顿」与截止时刻。重启后仍等到同一时刻，**重启不能缩短等待**。首轮遇到时不打印 `LPMM_WORKER_READY`。对方没有给出可用时长时按 10 分钟处理。`LPTestnetPaused` 告警写明停到何时。停顿期间另有三项告警属正常，停顿结束后自行消失：`LPMarketUnavailable`；约 90 秒后的 `LPReconciliationMissing`，因为账户余额停止更新；有未决外单时的 `LPProbeBacklog`，因为停顿期间不能查单。**未决外单仍须关注**：停顿超过几分钟时，用测试网账户的其他途径按原单号核对，不得换号重发，停顿结束后确认该告警已消失。其他告警照常处理。
- **告警 `LPTestnetPauseInvalid`，日志为「测试网停顿截止时刻超过 72 小时」**：主库中的该行不是交易所给出的，不会自动继续，重启 worker 不能解除。先核对节点时钟，再以 lpmm 用户执行 `timeout -k 5 15 psql -h /srv/lpmm -p 59871 -U lpmm_test -d postgres -c "DELETE FROM lpmm_runtime_signals WHERE name = 'testnet-pause'"`，worker 随即自动继续。
- **日志持续为「测试网盘口编号倒退」**：可能是落后的服务器，会自行追上，也可能是测试网已重置。先核对测试网公告与测试账户的委托、余额，确认重置后执行 U2 停发，换新批次的授权文件，按[建新库与换版](#建新库与换版)重建。不能只靠重启：有未决外单时重启后仍会打印 `LPMM_WORKER_READY`，详见[测试网重置](../../docs/delivery/REAL-data.md#测试网重置)。
- **`LPReconciliationMismatch`**：worker 每分钟向测试网取一次对账证据，一致后告警自行消失。偶发一批取不到，下一分钟会重来。持续存在时看 worker 日志：「没有取得与截点一致的测试网证据」附有原因，未决外单须先终结。没有该日志就是真实差异，保留证据并逐项核对。发出超过 3 分钟仍未终结的委托，日志另列当时看到的全部差异，据此判断是否还有别的问题。**「超过分页上限」不会自行恢复**，重启也没有用，须执行 U2 停发，换新批次授权并按[建新库与换版](#建新库与换版)重建。规则见[测试网对账证据](../../docs/delivery/REAL-data.md#11-测试网对账证据2026-12-24)。
- **`LPReconciliationUnsteady`**：一小时内至少 3 批对账看到过差异，但没有入库。按批次查 worker 日志「对账看到差异，本次不入库」，每行有编号、字段、账面值、交易所值与证据摘要。之后为「差异已消失」且编号每次不同，多半是交易所列表滞后，持续观察。**同一编号或同一余额反复出现时按真实差异处理**，保留日志并逐项核对。日志带「本批曾看到差异」表示没能复核，先排除取证失败的原因。没有新的同类批次时，约一小时后自行消失。**本方委托长期未决也会连带触发它**：发出超过 3 分钟后，每分钟的比对都会看到该委托自身的差异，约 3 分钟后告警。此时应同时有 `LPProbeBacklog`，先处理该委托，再看有没有与它无关的差异。
- **`LPReconciliationRecurring`**：24 小时内至少 5 批，用来发现每隔几小时出现一次、达不到上一条的差异。按编号汇总一天的日志，处理同上。前一条触发过后，它通常也会触发，并在最近一批之后最长保留 24 小时。
- **启动后短暂的 `LPReconciliationMissing` 属正常**：首批取证在 worker 就绪之后才开始，至多约 25 秒，停机较久时此前已没有 90 秒内的截点。首批入库后自行消失。就绪后 2 分钟仍在，按 worker 日志「对账读写主库失败」查原因。
- **运行中一次读不到测试网账户**（连不上、超时、正文中断或 5xx）：worker 进程不退出，立即停报停成，约 0.5 秒后重开并重新核对账户，日志有「测试网账户读取失败，停报并重新核对账户」，5xx 与正文中断另有「测试网没有给出完整答复」和状态码。重开后仍读不到就退出，按下一条处理。
- **查原单失败**：worker 进程不退出，原单保持未决并按退避再查，看 `LPProbeBacklog`。
- **首轮读不到账户、账户被拒绝或内容不合规**：worker 进程退出。Nomad 在原分配内重新启动它，始终只有一个实例。每 10 分钟最多重启 3 次，用完后等这 10 分钟结束再继续，**不会永久停止**，所以来源恢复后最迟约 10 分钟自动恢复。其他各组仍是 3 次后停下等人处理。等待期间 `timeout -k 5 30 nomad alloc restart -namespace=default <分配编号>` 返回 0 却不起作用，急需恢复时按 U2 停作业再重新发布。

| 情形 | 表现 | 处理 |
| --- | --- | --- |
| 出网服务停止 | 全部来源的 `lpmm_egress_up` 均为 0，30 秒后告警 `LPEgressDown`，随后告警 `LPMarketUnavailable` | 单元会每 5 秒自动重启。仍起不来时查 `journalctl -u octo-egress`，提示地址被占用时查谁在监听 443 |
| 主机防火墙没有加载 | `lpmm_firewall_up` 为 0，30 秒后告警 `LPFirewallDown` | 查 `journalctl -u octo-firewall`，按[主机防火墙](#主机防火墙)恢复。此前不得开放钱包 |
| 某个域名不可达 | 该来源为 0，其他来源照常。`binance` 不可达时测试网没有盘口，停报停成。`binance-api` 不可达时不能查余额、预检和下单，已发委托保持未决。三个汇率来源有一家可用即可，全缺时盘口照常而不报价 | 核对该来源的公告与节点出站，不要改名单绕行 |
| DNS 失败 | 全部来源为 0，日志中 `ip=-` | 核对 VPC 的 DNS，不要换成公共 DNS |
| 解析到私网地址 | 该来源被拒绝，日志中 `ip=` 为该地址 | 按安全事件处理，先查 DNS，不要放宽规则 |
| `market` 两处不一致 | 测试网域名被拒绝，worker 不能就绪 | 改为一致后 `systemctl restart octo-egress.service` |

`lpmm_egress_up` 由出网服务每 10 秒与各来源做一次 TCP 连接得出，只说明网络可达，不代表行情有效，后者看 `lpmm_market_up`。测试网模式下只有 `venue="binance"` 一路，表示现货测试网盘口，另两路恒为 0。`binance` 是行情，`binance-api` 是测试网的账户与下单接口，只在 `testnet` 模式出现，其余三个供 USDT/USD 汇率。

### 将来切换正式网

部署侧只改三处配置，不改结构：

| 位置 | 测试网 | 正式网 |
| --- | --- | --- |
| 市场模式：`images.vars` 的 `market` 与 `/etc/octo-egress/market` | `testnet` | 新增一个模式名，两处相同 |
| 域名清单：[haproxy.cfg](egress/haproxy.cfg) 与[作业](nomad/lpmm.nomad.hcl)的 `sources` | 上表 | 为该模式各加一段，检查脚本核对两边一致 |
| 密钥文件：worker 只读目录 | `spot-testnet.json` | 另一个文件名，同样只给 worker |

**现在还不能切换。** 程序的下单通道只接受 `BINANCE_SPOT_TESTNET` 授权，地址固定为测试网，须先完成正式网通道的开发与评审，并取得 [D1、D2 授权与 D5 放行](../../docs/01-甲方资料与确认清单.md)。两套环境的密钥、数据库和订单不得混用，切换时用新库，不从测试网回退或顺延到正式网。

### 回滚

1. 只想立即断开外网：`systemctl disable --now octo-egress.service`。worker 随即停报停成，其他服务不受影响。
2. 退回旧作业：按[建新库与换版](#建新库与换版)以旧程序重建。`--market` 是新 worker 的必填参数，**不能只把作业文件换回旧版而保留新镜像**。
3. 退回旧的公网入口配置：必须先停用出网服务，再换回旧 Caddyfile 与单元，执行 `systemctl daemon-reload` 后重启 `octo-edge.service`。顺序反了公网入口会因 443 被占用而起不来。
4. 采集单元退回旧版后才可卸载 `haproxy`，否则缺少用户组。

改动 `egress/` 后运行 `python3 -B deploy/seoul/check_egress.py`。它在自建容器网络里用同版本的 HAProxy 与真实 systemd 核对放行、拦截、中断恢复和内存，来源与 DNS 都是替身，不访问交易所。需要 Docker，每次 PR 由 `staging-release` 检查运行。

## 主机防火墙

由 [octo-firewall.service](firewall/octo-firewall.service) 加载 [rules](firewall/rules)。网段是 172.28.20.0/24 到 172.28.24.0/24，**没有写在下表的一律丢弃**，包括 22、4646～4648、15000、15174、节点自身的其他地址、网桥之间的互访、外网和 169.254.169.254。

| 来源 | 目的 | 用途 |
| --- | --- | --- |
| 172.28.20.21、172.28.21.22、172.28.22.23、172.28.24.21 | 各自网关的 59871 | 主库 |
| 172.28.22.23 | 172.28.22.1:443 | worker 受控出网 |
| 172.28.24.21 | 172.28.24.1:465 | 钱包发信，**只在 `/etc/octo-egress/mail` 填了域名时才有** |
| 172.28.23.0/24 | 172.28.23.1:9464 | 监控采集 |
| 同一网段内 | 同一网段内 | 站点访问自己的 API |

- 只有 `OCTO-INPUT` 与 `OCTO-FORWARD` 两条自己的链，放在 `mangle` 表，先于 `filter` 表生效。Docker 只用 `filter` 与 `nat`，两边互不改动，谁先启动都一样，重启 Docker 也不受影响。
- 本机发起的连接不受限：公网入口与 SSM 转发访问站点、登录服务和本机访问主库照常，容器的回包按已建立连接放行。ICMP 只放行与已有连接相关的差错报文，容器不能 ping 主机。
- 只管 IPv4。这些网络没有 IPv6 地址，不要给它们启用 IPv6。
- 单元失败或停用时容器不受本规则限制，只剩 Docker 的网桥隔离与 HBA。**重启节点后要核对它在运行。** 采集项 `lpmm_firewall_up` 为 0 持续 30 秒即告警 `LPFirewallDown`。它取自单元状态，看不出有人手工清空了链，所以改动过 iptables 后仍要按下面「核对」第 1 条查看。

**安装**（root，不影响现有连接）

1. 核对 `iptables --version` 有输出。它随 docker 安装，不需要 `nft` 命令。执行 `iptables -t mangle -S` 并留存，正常只有五条 `-P … ACCEPT`。已有别的规则时停下核对。
2. 把 `rules` 装到 `/etc/octo-firewall/rules`，单元装到 `/etc/systemd/system/`，属主 root，目录 0755，文件 0644，核对摘要。执行 `iptables-restore --test --noflush /etc/octo-firewall/rules`，须退出 0。
3. 执行 `systemctl daemon-reload` 与 `systemctl enable --now octo-firewall.service`。

**核对**

1. `systemctl is-active octo-firewall.service` 为 `active`。`iptables -t mangle -S INPUT` 与 `iptables -t mangle -S FORWARD` 中，跳到 `OCTO-INPUT`、`OCTO-FORWARD` 的规则各恰好一条，且在最前。
2. 从真实容器的网络内核对。用 `timeout -k 5 15 docker ps` 找到 worker 容器，`timeout -k 5 15 docker inspect --format '{{.State.Pid}}' <容器>` 取得进程号，再执行 `nsenter -t <进程号> -n timeout 3 bash -c '</dev/tcp/172.28.22.1/59871'`，须退出 0。把端口换成 22、4646，地址换成 172.28.20.1（端口 59871）和 169.254.169.254（端口 80），均须失败。平台 API 容器对 172.28.20.1:59871 须退出 0，平台站点容器对它须失败。
3. 平台、运营、登录与监控照常，worker 没有重启。采集更新后 `lpmm_firewall_up` 为 1。

**修改与恢复**

- 改了 `rules` 后先用第 2 步的 `--test` 核对，再执行 `systemctl reload octo-firewall.service`，整体替换，没有空档，可重复执行。
- 误伤业务时执行 `systemctl disable --now octo-firewall.service`，立即只去掉这两条链，其他规则不动。**停用后执行 `iptables -t mangle -S` 核对残留**，输出中不得再有 `OCTO-`，与安装前留存的内容相同。还有残留时按下一条手工去掉。查明后改正 `rules` 重新启用。停用期间不得开放钱包。
- 单元起不来时查 `journalctl -u octo-firewall`。手工去掉时依次对 INPUT 与 FORWARD 执行 `iptables -t mangle -D <链> -j OCTO-<链>`、`iptables -t mangle -F OCTO-<链>`、`iptables -t mangle -X OCTO-<链>`。

改动后运行 `python3 -B deploy/seoul/check_firewall.py`。它在一次性的 Amazon Linux 节点内用真实 systemd、Docker 与五个 internal 网络核对放行、拦截和先后次序，并核对去掉规则后确实能够访问。需要 Docker，每次 PR 由 `staging-release` 检查运行。

## 外部测试

公网入口示例为交易平台 `https://octo-test.example.test/app` 和运营后台 `https://octo-ops.example.test/app`。Cloudflare 只做 DNS，A 记录指向测试 EIP。使用 Caddy 2.11.9 和 [octo-edge.service](edge/octo-edge.service)，通过 TLS-ALPN-01 续期。保留 /var/lib/octo-edge。按 [Caddyfile](edge/Caddyfile) 安装上游 CA 和运营入口证书。另保留仅绑定回环地址的运营入口，由 SSM 转发到本机 15174，使用 https://ops.localhost:15174/app 并核验私有签发链。两个公网域名使用独立会话，交易平台不能访问运营入口或管理表单。

### 单层登录，仅限本环境

- 访问 /app 时，缺少会话的请求跳转 /access。用站内账号登录，浏览器无需另输入口密码。原始 POST /v1/session/login 和 /ops/v1/session/login 不通过边缘代理。既有 API 继续核验会话、CSRF、权限和版本。钱包不经过公网入口，边缘配置中没有它的域名和地址。
- [登录单元](access/octo-login.service) 设置 `OCTOPORT_SEOUL_LOGIN=simulation-password-only`，所有测试角色仅用账号和密码。不得将该开关用于生产。去掉开关时恢复原有验证器规则，切换策略后应撤销旧会话。原有验证器资料仍加密保留。
- 交易站支持 buyer、viewer、dealer。运营站支持 finance 和 observer。`compliance-a`、`compliance-b`、`wallet-viewer` 不在登录服务中，密码正确也登录不了。本环境只验密码，两名合规人员的初始密码又在同一个文件里，拿到文件的人就能凑齐两人复核。启用钱包配置前，须先定好密码分开交付与第二因素。账号区分大小写，不能跨角色使用。平台和运营登录页有相互跳转链接，所有测试者独立登录。授权范围只限模拟站，AWS、监控、Nomad 和数据库不对公众开放。
- 指定管理员 finance 使用运营账号和密码登录，在页首「测试用户管理」创建用户。模拟客户和只读客户共用 client 的模拟资产及历史，不能用于隔离真实客户。临时密码只在操作成功时显示，24 小时有效，首次登录修改。停用、重置和角色切换均撤销已有会话。免动态码期间隐藏并拒绝重置 MFA。管理表单不创建管理员。三次错误锁定，核实身份后由管理员解锁。不要将测试者凭据、AWS 权限或签发私钥写入仓库。
- [登录服务](access/main.go) 是独立测试部署模块。用本地 PG19 与同版 Go 执行 `bash deploy/seoul/access/test.sh`。运行 web 检查生成两个站点，从 access 目录以 linux/amd64 和 CGO_ENABLED=0 编译。用 [打包工具](access/package.py) 传入二进制文件和新归档路径，核验摘要后装入新站点镜像。测试站点标记仅控制展示，授权在服务端完成。
- 库内的角色与表由 [install.sql](access/install.sql) 建立，包装密钥 `/etc/octo-login/auth` 仅 octologin 可读，两者都由 [N2](#建新库与换版) 完成。octologin 采用本机同名 peer 身份，仅需要遍历 /srv/lpmm 和连接 PG socket 的 ACL，前者由 N2 设置，后者每次启动由 [PG 附加单元](access/socket.conf) 重新赋予。按 [服务单元](access/octo-login.service) 安装。独立 Unix socket 仅开放给 octoauthsock 组。该服务在 Nomad 外由 systemd 管理。
- 先验证两个私有预览入口、站点清单、真实会话和停用，再切换公网。故障时先关闭公网入口，保留账号版本及审计数据，修复后再放行。不可通过恢复旧密码或旧数据库取消停用。登录限流使用边缘传入的直连 IP，原业务 API 仍按代理地址记录来源。

## 私网监控与恢复

- 使用独立 Docker internal 网络 octoport-monitor，172.28.23.0/24，网关 .1，动态地址段 .128/25。由 [采集单元](monitor/octo-metrics.service) 运行 [exporter](monitor/exporter.py)。在 /opt/octo-monitor 同目录放置仓库 scripts 下的 metrics.py、services.py 和 local_demo.py。只接收 .10 请求，走本机 PG socket，以 lpmm_app 做只读查询。所需的 HBA 与身份映射由 N1 写好。
- 在仓库根目录用带 PyYAML 的 Python 执行 `python3 -B deploy/seoul/monitor/render.py > "$BASE/monitor.json"`，复用 [监控配置](../monitoring/compose.yml)。核对锁定镜像，传至节点依次执行 `timeout -k 5 30 nomad job validate -namespace=default -json`、`timeout -k 5 30 nomad job plan -namespace=default -json` 和 `nomad job run -namespace=default -json -check-index <计划索引>`。Collector .10:8889、Prometheus .11:9090、Alertmanager .12:9093、Grafana .13:3000 都不映射公网。核对仪表盘和数据源实际查询。钱包 API 停止时，只有放了 `/opt/octo-monitor/wallet-ca` 才会告警 `LPWalletDown`，见[启用钱包配置](#启用钱包配置)。它只说明进程在应答，不代表能登录或发信。**钱包站点停止仍不会告警**，由 Nomad 状态人工核对。库内检查函数失败时 `lpmm_database_up` 为 0，迁移后采集正常。仅本机告警，监控数据随分配重建可能丢失。行情来源的状态见[worker 受控出网](#worker-受控出网)。
- **`LPHaltLost`**：有急停在 60 秒内没有写入主库。立即重新急停，在两站核对控制状态与各发送端应答。站点日志「急停未生效」给出编号与到达时刻。数据库完全不可用时审计写不进去，只有该日志与 `LPDatabaseDown`。`stopping=true` 表示发生在进程退出时，可能没有本告警。
- **主库异常期间重启过平台、运营或合并站点的，须重新急停并核对。** 重启前按下的急停可能没有写入，进程也不再替它重试，审计和告警都可能没有。重启后还没有会话经主库核实过，急停只有 2 个等待名额，答 429 时立即重试或由他人急停。
- **站点日志「急停未受理」** 表示等待名额已满，或同一会话已有另一笔急停在等待，这次急停没有执行。它没有单独的告警。`command` 与 `request` 给出编号，立即重试或由他人急停。
- **`LPHaltLate`**：急停在到达 10 秒之后才写入，说明其间仍可能外发或成交。按审计的 `arrived_at` 与 `occurred_at` 核对这段时间的委托与成交，再查主库为何停顿。两项告警都统计最近一小时，之后自行消失。
- **恢复交易前**，从最后一次按下急停起等满 60 秒，两站都算，再核对控制状态与上述两项告警。规则见[急停在数据库停顿时](../../docs/engineering/02-后端模块与接口.md#23-失败语义)。
- `metrics.py` 读取新库才有的列。先建新库，再更新 `/opt/octo-monitor/metrics.py`，次序相反时 `lpmm_database_up` 会变为 0。
- 首次基线使用 pg_dump 自定义归档和单独的加密数据盘快照。一次性快照不覆盖系统盘、证书、Nomad 状态、后续写入，也不代表已演练恢复。快照在 Terraform 外管理，退役时单独核对。恢复只在另一个隔离卷上验证。单机禁止实盘或真实客户资料。
