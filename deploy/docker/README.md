# T43 隔离测试环境运行镜像

沿用[分包与复核](../release.md)及[分机部署约定](../README.md)。同一个 Go 镜像分别启动平台 API、运营 API、钱包 API 和单实例 worker。三个站点按角色单独构建，各带本站资源、Node 26.15.0 和必需运行库。Go 运行层保留系统 CA、时区和静态程序。两个基础镜像均按多架构索引的 SHA256 固定。运行机无需 mise、Git 或源码。

## 构建与复核

从受信发布记录取得 `COMMIT`、`ARCH`（`arm64` 或 `amd64`）和 `DIGEST`（`SHA256SUMS` 的 SHA256），将收到的制品目录设为 `BUNDLE`。摘要必须经独立渠道核对，单独收到一份清单无法证明来源。使用与该版本一致的工具锁文件。在仓库根目录运行下列命令。需要 Python 3.11+、本机 Docker Buildx，首次需联网拉取基础镜像。加 `--smoke` 还需 OpenSSL 支持 `req -addext` 及能运行目标架构。

```sh
python3 -B -m unittest discover -s tests -p 'test_staging*.py'
PREFIX="lpmm-check-$(python3 -c 'import secrets; print(secrets.token_hex(6))')"
python3 -B deploy/docker/images.py "$BUNDLE" --commit "$COMMIT" --digest "$DIGEST" \
  --arch "$ARCH" --prefix "$PREFIX" --smoke
```

脚本对副本校验摘要、提交、架构、工具版本和归档内容，四个分包全部通过才启动构建。每个构建上下文只含通过校验的单个分包文件。请为每次构建选用新前缀，重复标签会覆盖本地旧标签。镜像只加载到本机，留供核对。记录输出的四个标签和 `docker image inspect` 的镜像 ID，后续分发另记录注册表返回的镜像摘要。

`--smoke` 核对装载镜像的架构、提交、制品摘要和非 root 身份，并从装载的镜像取出 `/lpmm` 与 `/page`，按发布规则再核对一次，带测试标签或含模拟场所即失败。再使用无网络、只读、无额外能力的临时容器，检查 Go 帮助入口及 worker、平台、运营、钱包四个角色缺私有配置时拒启，三个站点缺证书时同样拒启。amd64 镜像另在同样的容器里运行 `/page/lpmm-page`，在真实限额与隔离下画一页 PDF 和一张 8192×4352 的 PNG（所收图片的内存上限），核对尺寸与像素，因此只能在 amd64 主机上做。它用一次性测试证书在容器内请求三站的 HTTPS 页面和全部资源，核对源码路径 404、错误 Host 403、上游不可用 502、其他站点的接口 404。容器与临时证书验后清理。此检查没有连接数据库、外部场所或云环境，不能签收迁移、API 就绪、交易链路或云上发布。

## 独立运行示例

以下使用已隔离的私网示例。先按分机部署约定完成数据库初始化和证书分发。预先配置 `lpmm-stage` 网络及访问控制，仅放通对应站点到 API 和后端到主库。各角色配置分别位于 `$CONFIG_ROOT/<角色>`，在容器中由 UID/GID 65532 读取，目录权限 0700，私钥、`db`、`keys.json` 权限 0600。连接文件使用容器内绝对路径。站点只挂载本站的 `crt`、`key` 与上游 `ca`。后端只挂载分机部署约定的数据库连接和密钥文件，两个 API 另需各自的 `crt`、`key`。禁止挂载整个开发目录、开户文件或交易授权。站点源地址必须与浏览器实际入口及对应 API 的 origin 一致。

```sh
TAG="$COMMIT-$ARCH"
run_lpmm_role() {
  role=$1
  address=$2
  shift 2
  docker run --rm --pull=never --read-only --cap-drop=ALL --security-opt=no-new-privileges \
    --network lpmm-stage --ip "$address" \
    --mount "type=bind,src=$CONFIG_ROOT/$role,dst=/srv/lpmm,readonly" "$@"
}

# 各行在独立终端或进程管理器下运行，按实际网络调整 IP、域名和监听地址。
run_lpmm_role worker 10.20.0.23 "$PREFIX-backend:$TAG" --action worker --market multi
# 两个机构开关缺省为关闭，沿用机构端须显式开启，见分机部署约定。
# 不要再用 --env-file 传同名开关，与 -e 并用时须人工核对没有重复。
run_lpmm_role platform-api 10.20.0.21 -e LPMM_ENABLE_OTC_DESK=true -e LPMM_ENABLE_INSTITUTION_CREDIT=true \
  "$PREFIX-backend:$TAG" --action platform \
  --platform 10.20.0.21:8080 --platform-origin https://platform.example.test:8443 --platform-proxy 10.20.0.31
run_lpmm_role ops-api 10.20.0.22 "$PREFIX-backend:$TAG" --action ops \
  --ops 10.20.0.22:8081 --ops-origin https://ops.example.test:8443 --ops-proxy 10.20.0.32
# 钱包可以不启动，不影响其他角色。业务接口尚未开放，只作私有预览。
run_lpmm_role wallet-api 10.20.0.24 "$PREFIX-backend:$TAG" --action wallet \
  --wallet 10.20.0.24:8082 --wallet-origin https://wallet.example.test:8443 --wallet-proxy 10.20.0.34

run_lpmm_site() {
  run_lpmm_role "$1-site" "$2" -e LPMM_SITE_LISTEN="$2" -e LPMM_SITE_PORT=8443 \
    -e LPMM_SITE_CERT=/srv/lpmm/crt -e LPMM_SITE_KEY=/srv/lpmm/key -e LPMM_SITE_CA=/srv/lpmm/ca \
    -e LPMM_SITE_ORIGIN="https://$1.example.test:8443" -e LPMM_SITE_API="https://$3" "$PREFIX-$1:$TAG"
}
run_lpmm_site platform 10.20.0.31 10.20.0.21:8080
run_lpmm_site ops 10.20.0.32 10.20.0.22:8081
run_lpmm_site wallet 10.20.0.34 10.20.0.24:8082
```

示例没有映射主机端口。浏览器需经允许的私网路径到达站点，运营站仅限运营内网。worker 示例取真实公开盘口和 USDT/USD，所需域名见[行情来源](../README.md#行情来源与出网)。worker 需要可控的出站访问才可接收外部行情。基础镜像、Node 或运行库更新后应在每种目标架构重跑隔离验证。
