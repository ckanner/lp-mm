# T43 · 隔离环境部署准备和本地监控

沿用[运行手册](../../deploy/README.md)、[T43 分机约束](T43-services.md)及 [C3、D4](../01-甲方资料与确认清单.md)。这是新账号的隔离测试方案。本批仅做本地验证，无云资源、外部通知或下单授权。所有实例和存储规格都是工程初值，区域、预算、入口及恢复目标需另批。

## 从空账号到可审查的版本

1. 由账号方建立独立的非生产账号。明确允许区域、两个可用区、账单上限、登录身份、独立评审和运维人。确认 VPC 不重叠、隔离 DNS 与内网到站点的路由。地区许可和交易所账户许可需逐家确认。不要把本机公网出口测试等同于云端白名单。
2. 在受控机配置加密、版本化、限制访问并带锁的 S3 远端状态。首次真实计划前由平台方给 [Terraform 根模块](../../deploy/terraform/staging.tf) 配置 `backend "s3"` 与独立状态键。仓库不含账号参数、状态、计划、密钥或实际部署动作。实际配置须在受控副本中另审。任何阶段都应先审查计划和费用，尤其是 EC2、EBS、快照、PrivateLink、NLB 和日志留存。
3. 按[网络输入](../../deploy/terraform/README.md)确定基础变量。省略 `staging` 时只有网络，`reserve_nat` 默认关闭。即使预留 NAT，安全组也不会允许访问任何交易所。各阶段保留先前输入，再增加下表内容。

| 阶段 | 追加的 staging 属性 | 放行前检查 |
|---|---|---|
| 准备 | `sites.platform`、`sites.ops` 各有独立的小写 `host` 和私网 `clients` 网段，限两个互异的 /24 | 六个角色的私有 Secret 容器、日志组、实例身份、两个私有接口端点和审批流水线就绪。无应用和数据库实例 |
| 主库 | `database_ami` 和 `database_snapshot` | 仅启动主库。确认数据代次、迁移摘要、证书、停发和备份恢复。禁止新建空库替代已有状态 |
| 分机 | `release.commit`、`release.digest` 与 `release.images` 的 `backend`、`platform`、`ops` 三个 AMI ID | 再启动两站、两个 API 和一个 worker。只读检查主库、未知单和真实客户来源地址后才安排测试 |

实例固定在首个可用区。双区[内网 NLB](https://docs.aws.amazon.com/elasticloadbalancing/latest/network/edit-target-group-attributes.html)开启跨区转发及保留 IPv4 源地址，TCP 8443 直达对应站点。浏览器和 API 的 origin 均带 `:8443`。内网 DNS 需分别指向 `private_entries` 中的结果。受控网络须验证来源网段经实际路由后仍正确。TCP 探针只证明端口连通。单机站点、单主库和单 worker 都有停机风险，首批不承诺高可用或滚动升级。

## 镜像、主库和凭据

- 只接受同账号、私有、可用的 x86_64 EBS AMI。镜像标签为 `Environment=lpmm-staging`，`Package` 取 database、backend、platform、ops。应用另需 `Commit` 和 `ReleaseDigest`，数据库及其加密快照需 `PostgreSQL=19.0`。由构建方独立验证镜像签名与来源。标签只能做筛选。
- 受控镜像中预装 cloud-init、systemd、Python 3.11+、AWS CLI v2 和无登录权限的 `lpmm` 用户。将[入口程序](../../deploy/staging/launch.py)安装到 `/opt/lpmm/launch.py`，将[单元文件](../../deploy/staging/lpmm.service)放入 `/etc/systemd/system`。预建 `/srv/lpmm`。使用[分机发布包](../../deploy/release.md)，按角色仅解开本机分包到 `/opt/lpmm`。应用的 `release.sha256` 存发布清单的独立摘要，Web 机在 `/usr/bin/node` 安装锁版 Node，数据库机使用 `/opt/pgsql/bin/postgres`。程序、启动材料和发布摘要由 root 维护，不允许业务用户写入。
- 现有后端[校验 PostgreSQL 19.0、维护路径和版本摘要](../../backend/internal/bootstrap/runtime_database.go)。数据库机独立自管。先由授权人员在隔离维护机按[初始化与维护流程](../../deploy/README.md#主库和制品)建库，使用相同的 UID、路径 `/srv/lpmm`、模拟数据和全卷 ext4 的 100 GiB 加密卷。安全转存初装文件后移除开户凭据，干净停库，卸载后取得专属快照。需验证 AMI 的 NVMe 设备路径与卷 ID 匹配。服务只挂载指定快照还原的卷，不格式化、不重做 seed。缺卷、版本不符或凭据缺失应拒启。
- 机密由责任人另行写入 Secrets Manager 中 `lpmm/staging/<角色>` 的当前版本。SecretString 是文件名到原始字节标准 Base64 的严格 JSON 映射。两站及数据库各需 `ca`、`crt`、`key`，worker 需 `ca`、`client.crt`、`client.key`、`keys.json`，两个 API 在 worker 文件集合上各加本站 `crt`、`key`。三个后端使用相同种子摘要和各自的客户端证书。SAN 和客户端 CN 按分机手册。拒绝开户资料和任何交易所授权。实例只经[私有端点](https://docs.aws.amazon.com/secretsmanager/latest/userguide/vpc-endpoint-overview.html)取本角色材料，写入 0700 的运行时目录，文件 0600。轮换时分机停启并验证。
- 主库 HBA 只接受三个指定地址的 `lpmm_app` 客户端证书。API 只信任各自站点代理的私网 IP。加密数据卷和备份库受删除保护。[AWS Backup 角色](https://docs.aws.amazon.com/aws-backup/latest/devguide/iam-service-roles.html)使用 AWS 管理的备份策略，仅在本账号信任备份服务。备份选择限定一个数据卷，账号方需进一步审查 PassRole 和服务策略权限。每天 03:00 UTC 做卷备份，保留 35 天。云上须另做还原、WAL 归档与[定点恢复](T43-pitr.md)演练。

## 独立复核、切换和回退

[流水线](../../deploy/terraform/pipeline.tf)采用 V2 队列、固定版本化 S3 来源和[人工批准](https://docs.aws.amazon.com/codepipeline/latest/userguide/approvals.html)。仅归档元数据，无应用角色、数据库权限或执行 Terraform 的能力。账号方分别指定候选上传人、审批人和受控部署人，禁止自审或绕过审批直接写入归档前缀。

在受控环境冻结已审查提交、linux/amd64 发布包、独立发布摘要和二进制计划 SHA256。首次创建流水线及其配套资源使用外部双人审批。其余阶段采用同一套核对步骤。

```sh
python3 -B deploy/staging/review.py create "$BUNDLE" "$CANDIDATE" \
  --commit "$COMMIT" --digest "$RELEASE_DIGEST" --plan "$PLAN_SHA256"
python3 -B deploy/staging/review.py compare "$BUNDLE" "$APPROVED" \
  --commit "$COMMIT" --digest "$RELEASE_DIGEST" --plan "$PLAN_SHA256"
```

两条命令分别在审批前和审批后运行。第一条只生成含 `review.json` 的 ZIP。上传到 `incoming/staging.zip` 后按[指定来源版本](https://docs.aws.amazon.com/codepipeline/latest/userguide/action-reference-S3.html)启动。审批人独立核对版本号、计划实际差异、费用、备份、停发状态和制品来源。审批后从 `approved/<执行 ID>.zip` 取回对应归档，核验审批历史及对象版本，重新计算本地计划摘要，再执行第二条。字节相同只能证明内容匹配。部署权限由受控环境另行限制，任何计划变化必须重审。

切换前停接新单、停发、核对未决单，备份原卷和版本。先完成数据库维护及兼容性检查，再启动单 worker 与各 API、Web，核验内网域名、证书、客户端来源、越权、登录、重连和停发。异常时保持停发并隔离入口，只允许兼容旧版读取当前数据，按原号查单。涉及数据回退须独立恢复并对账，禁止直接覆盖原库。成功后保留脱敏证据并另审后续放行。

## 监控与验证边界

[本地启动](../../deploy/README.md#本机运行看板)使用锁版镜像。OpenTelemetry Collector 每 5 秒读取本机指标，Prometheus 每 5 秒采集并保留 24 小时。Grafana 十个视图显示三个场所状态和最近在线年龄、停发、待查、人工处理、待归属、主库、对账、客户与场所累计成交。最近在线年龄为 -1 表示未观察到，超过 4 秒视作过期。只启用一个来源时，其余离线不单独触发故障。对账 -1 表示最近 90 秒无有效截点。主库不可读时其余状态未知，旧样本可能短暂残留，禁止依据旧值解除停发。

九条[本地规则](../../deploy/monitoring/rules.yml)按 warning 和 critical 路由到本机 Alertmanager。AWS 侧按角色保留 30 天日志，入口程序仅写无敏感字段的配置准备事件。实例状态、NLB 健康目标、[备份完成数](https://docs.aws.amazon.com/aws-backup/latest/devguide/cloudwatch.html)告警指向 SNS。D4 前不设外部接收人。须另验订阅、升级、真实恢复、进程就绪、云端业务指标采集和端到端追踪。

```sh
python3 -B -m unittest discover -s tests -p 'test_cloud*.py'
python3 -B deploy/monitoring/smoke.py
```

另按 [Terraform 离线命令](../../deploy/terraform/README.md)验证。执行 `terraform validate` 和 15 项 mock plan，覆盖默认关闭、错误账号和区域、六个身份、专用端点、入口隔离、快照缺失、版本错配与流水线审批。Python 用例覆盖启动参数、越权材料、摘要错配和仪表板约定。监控冒烟脚本需要支持 `!override` 的 Docker Compose，首次会下载固定镜像。它在临时项目内使用合成输入，执行 [promtool 规则测试](https://prometheus.io/docs/prometheus/latest/configuration/unit_testing_rules/)，测试后清理自己的容器和卷。上述结果不代替 AWS 账号内的真实部署、值班送达或交易授权。

本机实测通过 15 项 mock plan、5 项 Python 用例和九条规则。合成的三个场所样本经 Collector 和 Prometheus 后可由 Grafana 数据源查询，十个面板加载成功，Alertmanager 分别收到人工处理和对账截点过期告警。停止输入后旧序列失效，触发采集中断告警。另用本机回环临时服务验证 Docker Desktop 的桥接路径，未读取云端凭据。
