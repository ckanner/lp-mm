# 首尔单机测试环境

这是同一 AWS 账号中的独立测试 VPC。使用模拟资产及合成行情。与[多机环境](../terraform/README.md)分开管理，不复用生产身份、密钥、数据库或状态。单机不能提供故障转移，也不能替代 T43 的多机隔离、恢复演练及外部验收。

## 资源和状态

| 目录 | 管理范围 | 边界 |
| --- | --- | --- |
| [free](free/main.tf) | 10.20.0.0/16、节点与预留隔离子网、路由、IGW、安全组及 SSM 身份 | 无实例、卷、地址、NAT、负载均衡或付费端点。收紧新 VPC 自带的默认安全组 |
| [host](host/main.tf) | 1 台 t3a.large、20 GiB 系统盘、40 GiB 独立 PG 盘、EIP 及关联 | 收费。独立 [edge 安全组](host/edge.tf) 只放行 IPv4 TCP 443，只有节点子网有默认互联网路由 |
| [nomad](nomad/lpmm.nomad.hcl) | 两个站点、两个 API 和一个 worker，另有缺省关闭的钱包站点与 API | 单节点、每个面各用一个内部 Docker 网络、只读独立配置。数据库由 systemd 单独管理 |

账号级 S3 公共访问阻止、首尔默认 EBS 加密与 IMDSv2 强制设置独立于这两套 Terraform。即使退役测试环境也应保留。管理员登录使用 AWS CLI profile `octoport`，实例角色只有五项 SSM 会话权限。不要把管理员凭据复制到节点。基础安全组无入站，只允许发起 TCP 443 连接，不能限制具体域名。应用网络默认禁止外连。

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

1. [cloud-init](host/bootstrap.tf) 仅预置配置、任务和单元文本。EIP 绑定后核对 SSM 在线与出站访问。安装 Docker、Nomad 2.1.1 与 Amazon Linux 的 postgresql19-server 19.0，使用 [octo-pg.service](octo-pg.service)。Nomad Linux amd64 官方 ZIP 的 SHA256 为 `073084f7690fdaea756ff1eff8b669b25c3a6c17778f19ae0c47606973ed3f39`。不要使用开发模式。更新已有主机时显式比较文件摘要，cloud-init 不会在每次重启重新分发。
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
5. 在隔离端签发 Nomad 专用 CA、server.global.nomad 服务证书和 CLI 客户端证书。服务证书包含 127.0.0.1，私钥不得提交或写入 Terraform。按 agent 配置安装 TLS 文件。经 SSM 在本机执行 `nomad config validate /etc/nomad.d/agent.hcl`，核对 PG 和 Docker，加载并启动 octoport-nomad.service。配置 CLI 双向 TLS 后首次执行 ACL bootstrap，独立保管管理令牌，发布使用受限令牌。禁止公网开放 4646～4648。
6. 按[镜像说明](../docker/README.md)核对 linux/amd64 的四个发布镜像，用 `images` 对象提供 backend、platform、ops 和 wallet 四个带 sha256 摘要的引用。钱包关闭时也要填写 wallet，缺一个即拒绝。仅运营 API 需独立修补时，可在同一变量文件中另传 `ops_backend` 的完整镜像摘要。该值仅覆盖 ops-api，交易 API 和 worker 保持原摘要。新旧程序内嵌的迁移不同时，旧摘要的运营 API 会拒绝启动，因此**凡是带迁移的升级都必须先清空 `ops_backend`**。镜像须预装或经授权从私有仓库拉取。先在节点运行 `nomad job validate -var-file=images.vars /opt/octoport/lpmm.nomad.hcl` 和 `nomad job plan -var-file=images.vars /opt/octoport/lpmm.nomad.hcl`，确认驱动、容量和差异。再经批准发布。带迁移的版本另按[升级与回滚](#升级与回滚)执行。从没有特性开关的版本升级时，**先更新节点上的作业文件，再换镜像**。作业文件须为 platform-api 设置 `LPMM_ENABLE_OTC_DESK` 与 `LPMM_ENABLE_INSTITUTION_CREDIT`，各设一次，只换镜像会按关闭启动，机构客户与交易员无法登录。发布后查看 platform-api 日志中的「特性开关」一行，并在站内请求平台 `/v1/session`，未登录应为 401。返回 503 `DESK_DISABLED` 即为漏配，先改作业文件再重新发布。worker 仅一份，禁止金丝雀。更新前停旧 worker，确认退出且数据库锁释放，未决外单保留原编号和占用。
7. 管理员也可通过 SSM 的 AWS-StartPortForwardingSessionToRemoteHost 文档，转发到节点 127.0.0.1 的 15174，使用本机 15174。按对应 HTTPS origin 测试。核验两站 API 健康、任务就绪、错误 Host 拒绝、交叉访问失败、停机重启、备份还原与告警。合成行情与交易所连接分开验收。接公开行情前需要单独设计 worker 受控出站，不能直接把各网桥都改为可联网。

## 升级与回滚

以下结论来自 [check_rollback.py](check_rollback.py) 的实测，使用真实 PostgreSQL 19.0、旧版本真实程序和本机一次性库，没有接触本环境。发布前用当前运行版本重跑：

```sh
LPMM_TEST_PG_BIN=/absolute/path/to/pg19/bin python3 -B deploy/seoul/check_rollback.py --previous <当前运行版本的提交>
```

| 情形 | 实测结果 |
| --- | --- |
| 先换新程序、后迁移 | 新 worker 与两个 API 都拒绝启动 |
| 旧进程未停就迁移 | 迁移照样成功。旧连接上仍能查单和成交，约数秒内旧 worker 退出，之后不再报价。连接重建后业务一律 503。**健康检查始终 200，看不出异常** |
| 迁移后换回旧程序 | 全部角色拒绝启动，提示核对「数据库、版本」。`ops_backend` 指向旧摘要同样如此 |
| 只执行 00037 的降级 SQL | 账务不变，但版本记录和库内检查函数仍是新版，**新旧程序都无法启动** |
| 已有任何钱包账户时降级 | 数据库拒绝（LP007），余额为零也一样 |
| 恢复升级前的冷备 | 旧程序完全可用，**升级后的写入全部丢失** |

因此**单独换回旧镜像不是回滚**，三个后端角色必须同时换到新镜像。

### 升级顺序

1. 预先核对四个新镜像的摘要、作业文件中 platform-api 的两个开关，并清空 `ops_backend`。预先记录成交、分录和各账户余额供升级后比对。
2. **停全部写入**：先关公网入口，再停 Nomad 中的 API 和 worker，确认 worker 退出且锁已释放。然后停 `octo-login.service` 和 `octo-metrics.service`。登录服务不受 Nomad 管理，也不检查库版本，不停就会继续写入会话和用户。未决外单保留原编号和占用。
3. **备份**：干净停库后为数据盘建立独立加密快照，另做 pg_dump。同一时点的 `keys.json`、证书和登录服务密钥一并保管。记录备份时间，它就是回滚能回到的时点。
4. **迁移**：维护命令只接受本机套接字模式。临时设 `listen_addresses=''` 启动主库，以 lpmm 用户运行新程序 `lpmm --runtime /srv/lpmm --action migrate`，确认返回成功且 `lpmm_runtime_versions` 的最大版本为 37，再恢复网关监听并重启。不要重跑 seed。
5. **先更新节点上的作业文件，再换镜像**。`wallet_enabled` 保持 false，此时五个组与旧作业逐字段相同，只有镜像和开关按计划变化。先 validate、plan，再发布。
6. **逐组确认**：worker 就绪后看 platform-api 的「特性开关」日志，再看 ops-api 与两个站点。重启登录和采集服务。用实际登录、查原单、余额和第 1 步的记录核对，不以健康检查代替。全部通过后恢复公网入口。
7. 观察稳定后，另作一次变更开启钱包。

### 回滚边界

- **尚未恢复写入**：在另一个隔离卷上恢复第 3 步的备份，核对版本为 36 和账务后换上旧镜像与旧作业文件。此时没有业务损失。
- **已恢复写入**：同样只能恢复备份，**备份之后的成交、收付、用户与停用操作全部丢失**。须由负责人确认，并先导出这些记录，沿原编号核对外部事实。
- **已有钱包账户或分录**：只允许前滚修复，不得恢复到升级前。
- **原地降级目前不可用**。仓库没有受控的降级命令，降级 SQL 不会更新 `lpmm_runtime_versions`，也不会恢复旧版检查函数。禁止手工执行降级 SQL 或修改版本表。
- 需要原地降级时，最小方案是给新程序增加一个维护动作：全部进程停止后取得维护锁，确认版本与程序完全一致，在同一事务内执行最后一个迁移的降级 SQL、删除对应版本行、恢复上一版检查函数并复核。演练已证明三项齐全后旧程序恢复，且成交保留。该命令需单独立项、评审并在 PG19 上测试。

只关闭钱包不涉及数据库：`wallet_enabled` 改回 false 重新发布，机构端各组不重启。

## 钱包私有预览

**钱包业务接口尚未开放**，登录与全部业务请求返回 503 `UNAVAILABLE`。预览只能看页面、网络和证书是否正确，不能注册、登录或查看资产。变量 `wallet_enabled` 缺省 false，单独开关，不影响机构端。

1. 建立 internal 网桥 octoport-wallet，172.28.24.0/24，网关 .1，动态地址段 .128/25。主库增加监听 172.28.24.1，服务证书 SAN 增加该 IP，重启后确认。重启主库会中断机构端，应放在升级窗口内一次完成。
2. HBA 只增加一行 `hostssl postgres lpmm_app 172.28.24.21/32 cert`。主机防火墙只放行 172.28.24.21 到 172.28.24.1:59871，拒绝钱包站点到主库、钱包与其他网桥互访、管理端口和 IMDS。
3. `/etc/octoport/wallet-api` 放 `keys.json`、`ca`、`client.crt`、`client.key`、`db`、`crt`、`key`。`db` 使用 172.28.24.1，API 证书 SAN 为 172.28.24.21，客户端证书单独签发，CN 为 `lpmm_app`。`/etc/octoport/wallet-site` 只放 `crt`、`key` 和上游 `ca`，站点证书匹配 `wallet.localhost`。权限与其他目录相同。
4. agent.hcl 的变更需重启 Nomad 客户端，先在升级窗口完成。然后用 `-var wallet_enabled=true` 执行 validate 和 plan。计划应当只新增 wallet-api 与 wallet-site，出现其他组变化即停止。
5. 管理员用 SSM 的 AWS-StartPortForwardingSessionToRemoteHost，远端主机填 172.28.24.31、远端端口 8443、本机端口 15175，打开 https://wallet.localhost:15175/app 并核验私有签发链。TLS 由钱包站点终止，节点上不增加监听，不写入 Caddyfile，不加公网域名。本机端口必须是 15175，否则站点按错误来源返回 403。
6. 预期结果：页面 200，`/wallet/v1/session` 503 `UNAVAILABLE`，`/v1/session` 404，错误 Host 403，公网入口访问不到钱包。

**容量限制**：钱包站点 96 MiB、API 128 MiB，与机构端 3328 MiB、监控 1216 MiB 合计 4768 MiB。Nomad 预留 3072 MiB，节点可见内存须不少于 7840 MiB，以 `nomad node status -self` 的实际值为准。不足时计划会报告无法放置，不要压缩机构端。本机容器实测，10 个 5 MiB 附件并发可承受，20 个会使站点内存超限退出。请求在登录之前就会读入正文，所以对外开放前必须扩容或限制并发上传。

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
- 在仓库根目录用带 PyYAML 的 Python 执行 `python3 -B deploy/seoul/monitor/render.py > "$BASE/monitor.json"`，复用 [监控配置](../monitoring/compose.yml)。核对锁定镜像，传至节点执行 nomad job validate、plan 和按计划索引 run，均使用 -json。Collector .10:8889、Prometheus .11:9090、Alertmanager .12:9093、Grafana .13:3000 都不映射公网。核对仪表盘和数据源实际查询。钱包不改变采集指标和告警规则：采集只读数据库，没有按容器设置目标。钱包站点或 API 停止时**不会产生告警**，由 Nomad 状态人工核对。库内检查函数失败时 `lpmm_database_up` 为 0，迁移到 00037 后采集正常。仅本机告警，监控数据随分配重建可能丢失。合成行情不提供场所心跳或外部账单，保留行情和对账告警。
- 首次基线使用 pg_dump 自定义归档和单独的加密数据盘快照。一次性快照不覆盖系统盘、证书、Nomad 状态、后续写入，也不代表已演练恢复。快照在 Terraform 外管理，退役时单独核对。恢复只在另一个隔离卷上验证。单机禁止实盘或真实客户资料。
