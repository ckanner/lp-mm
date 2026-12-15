# T43 · AWS 隔离测试网络

默认只描述新建的测试 VPC。传入可选的 `staging` 后可分阶段准备[隔离应用与发布审批](../../docs/delivery/T43-cloud.md)。先按[分机运行手册](../README.md)核对各进程职责。各阶段均不配置交易所凭据。网络计划通过后仍需完成 [T43](../../docs/MASTER.md#7-当前执行记录) 的云端验收。

## 本地复核

使用 [Terraform 1.17.3](https://releases.hashicorp.com/terraform/1.17.3/) 和 [AWS provider 6.75.0](https://releases.hashicorp.com/terraform-provider-aws/6.75.0/)。在仓库根目录执行以下命令。初始化需要下载锁定的 provider。七项网络和八项隔离环境测试均为 [mock plan](https://developer.hashicorp.com/terraform/language/tests/mocking)，不读取个人 AWS 配置或创建云资源。

```sh
(
  set -eu
  cd deploy/terraform
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  env -i HOME="$tmp" PATH="$PATH" TF_DATA_DIR="$tmp/data" CHECKPOINT_DISABLE=1 \
    AWS_EC2_METADATA_DISABLED=true sh -eu -c '
      terraform fmt -recursive -check
      terraform init -input=false -backend=false -lockfile=readonly
      terraform validate
      terraform test
    '
)
```

## 锁文件维护

首次 Linux CI 中，安装包校验通过，但只读初始化无法补写缺少的 Linux 解包摘要，随后校验失败。维护版本时用下列命令从发布方获取签名校验信息，同时生成 Linux 和 macOS 的两种架构摘要。审查锁文件差异后再按上面的只读方式复验。

```sh
cd deploy/terraform
terraform providers lock -platform=linux_amd64 -platform=linux_arm64 -platform=darwin_arm64 -platform=darwin_amd64
```

## 联调前确认

| 变量 | 取值与边界 |
|---|---|
| `staging_account_id` | C3 确认的独立测试账号 ID。provider 限定账号，VPC 再校验调用身份。仍须由账号方核对账号用途，避免误填生产账号 |
| `region`、`zones` | 显式选定获准区域和同区两个可用的标准可用区。测试用名称仅作夹具 |
| `vpc_cidr` | 未与计划内网重叠的 RFC 1918 IPv4 /16。每区各有应用、任务、数据库三个 /24 私网子网 |
| `reserve_nat` | 默认关闭。启用会在首个可用区额外建专用公有子网、互联网网关、单区 NAT 和 EIP，有固定及流量费用，存在单区故障风险。关闭后会释放地址，再次启用须重核白名单 |

两个网页仅能分别访问对应 API 的 TCP 8080、8081。两个 API 和 worker 可访问数据库 TCP 59871。默认安全组清空，六个角色各自使用专用安全组。数据库和应用子网始终没有公网路由。预留 [NAT](https://docs.aws.amazon.com/vpc/latest/userguide/vpc-nat-gateway.html) 时只有 worker 子网添加出口路由，worker [安全组](https://docs.aws.amazon.com/vpc/latest/userguide/security-group-rules.html) 仍只放行数据库端口。云端联调前另行核对批准的测试目标、限制外连并验证生产地址不可达。

真实环境准备前，按 [C3](../../docs/01-甲方资料与确认清单.md) 确认账号、域名、入口信任链、出口和密钥责任。先配置隔离的加密远端状态、锁和访问权限，再审查真实计划。账号输入、计划、状态和固定 IP 留在受控环境中。
