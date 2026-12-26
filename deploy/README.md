# LP-MM 运行手册

云端联调准备见 [Linux 分机发布包](release.md)、[两种架构的运行镜像](docker/README.md)、[AWS 隔离测试网络](terraform/README.md)、[分机实例与受控发布](../docs/delivery/T43-cloud.md)和[本轮验收范围](../docs/delivery/T43-T64-ready.md)。

同账号的[首尔单机 Nomad 测试环境](seoul/README.md)独立管理免费网络和收费主机，交易平台和运营后台各有独立 HTTPS 域名，按角色使用测试密码登录。

## 首次准备

这是可保存数据的测试环境。网页、Go 服务和数据库可分机运行，共用同一套交易事实。默认提供测试身份，行情取真实公开盘口。**公开行情没有场所账户，只能看盘，报价和下单返回 `INVENTORY_UNKNOWN`。要走通成交和对冲，请用 `mise run dev:testnet`。** 本机须能访问[行情来源](#行情来源与出网)。`mise run dev` 与 [`mise run dev:multi`](../docs/delivery/T36-T65-live.md) 相同，从三家公开行情选取一份参考盘。也可用 `dev:binance`、`dev:bitstamp`、`dev:kraken` 固定来源。`mise run dev:testnet` 必须使用独立库与专用授权文件，显式允许后才可能发出虚拟委托。参见[三阶段操作说明](../docs/delivery/T34-live.md)。不支持实盘、充提、转账或生产放行。详见 [T43 设计和验收](../docs/delivery/T43-services.md)。

在 macOS 或 Linux 上使用普通用户，安装 mise、Python 3.11 以上版本、OpenSSL 和 PostgreSQL **19.0**。在项目根目录执行一次。

```sh
mise trust ./mise.toml
mise install
(cd backend && mise exec -- go mod download)
(cd web && mise exec -- pnpm install --frozen-lockfile --strict-peer-dependencies)
```

- 版本由 [mise.toml](../mise.toml) 固定。若 PostgreSQL 的 `initdb`、`postgres`、`pg_ctl` 没放在 `.local/pg19/bin`，在每个终端设置 `export LPMM_TEST_PG_BIN=/absolute/path/to/pg19/bin`。分机联验还需 PostgreSQL 支持 OpenSSL，`psql` 位于同目录或 PATH。
- 日常访问使用系统默认浏览器。macOS 使用 `open`，Linux 需要 `xdg-open`。账号工具需要 `psql`。只有自动联验或独立演练需要 Chrome 或 `(cd web && mise exec -- pnpm exec playwright install chromium)`。
- 默认数据在 `.local/services`，权限 0700。可在各终端统一设置 `LPMM_DEV_ROOT` 指向一个尚不存在的短绝对路径，最多 84 字节，不经过符号链接。首次自动创建。不要移动目录或复用现有库。更换测试场景时另选目录，保留旧库。

## 日常使用

在一个终端执行 `mise run dev`，首次会构建、迁移、创建测试身份并启动下表全部进程。待两站就绪，首次按下节核对证书，在第二个终端执行 `mise run dev:browser`。命令打开浏览器后即退出。再次执行 `mise run dev` 会检查已运行的服务并列出地址，原终端继续托管。部分进程单独运行时会提示冲突，避免重复初始化。没有演示计时器，登录过期需重新登录。Ctrl-C 停止本次启动的进程，数据保留。下次同一条命令即可恢复。一次性 `mise run demo` 和自动联验占用相同端口，请错开运行。

| 页面 | 账号文件中的角色 | 用途 |
|---|---|---|
| `https://platform.localhost:5173/app` | `customer`、`platform-reader`、`dealer` | 客户询价成交、只读查询、交易员操作 |
| `https://ops.localhost:5174/app` | `operator`、`ops-reader` | 运营写入、运营只读 |

## 本机证书和登录

macOS 初次访问先执行 `mise run dev:cert` 核对站点证书指纹和信任状态。确认是自己的本机测试站点后执行 `mise run dev:cert trust`，在系统弹窗里自行授权。只运行单站时可用 `mise run dev:cert trust platform` 或 `mise run dev:cert trust ops`。两站共用一张叶子证书，命令核验所选站点与本机证书一致，将该公钥证书加入当前用户的登录钥匙串，限定为 SSL 信任，不安装 CA。日常启动和打开浏览器都不会自动更改信任。

需要提前生成文件时执行 `mise run dev:cert init`，正常启动会自动完成。停止使用或更换证书前用 `mise run dev:cert remove` 移除当前证书的用户信任，钥匙串可以保留公钥证书。证书更新后需重新核对和授权。若已换证，请在系统钥匙串按原指纹移除旧项。Linux 或使用独立信任库的浏览器须在用户证书管理器中核对本机站点证书 `.local/services/crt`。`status` 只反映 macOS 的 SSL 检查。Dia 可能仍提示 `NET::ERR_CERT_AUTHORITY_INVALID`。重新打开浏览器后如有警告，请核对站点域名和完整 SHA-256，存在不符时停止登录。切勿关闭 HTTPS 校验。

```sh
mise run dev:browser
mise run dev:accounts
mise run dev:password customer
mise run dev:otp customer
mise run dev:password operator
mise run dev:otp operator
```

平台客户账号为 `buyer`，运营可写账号为 `finance`。按角色分别查询，准备登录时再取动态码。新商户可用 `mise run dev:accounts test-alpha`、`mise run dev:password customer test-alpha`、`mise run dev:otp customer test-alpha`。账号工具要求本机库正在运行，只接受本地初始化产生且与开户回执一致的私有文件。动态码为 SHA-256、6 位、30 秒，最后 5 秒自动等下一期。同一期有效码只能使用一次。不要共享终端、账号文件、截图或动态口令。不同角色使用独立浏览器配置或先退出。

本机便利工具把两项材料放在同一设备，仅供合成测试账号。生产仍要求独立的第二因素。没有新增网页取码接口、固定口令或跳过登录校验的开关。部署机不分发账号文件或上述脚本。

## 首笔交易与开户

1. 用测试网模式启动后，按[首次成交](../web/README.md#本地启动与实操)买入 0.0002、0.0005 或 0.001 BTC，查回原单并核对对冲。初始化不预置收款方和收付凭据，核销要先导入真实凭据。收付与核销的完整流程由 `scripts/check_services.py` 用注入材料的测试二进制覆盖。
2. 执行 `mise run db:onboard test-alpha` 新建另一家测试商户。服务运行中或停止后均可用。商户号为 `test-` 加 2～16 位小写字母或数字，首位字母，避免连续八位数字。专属客户及只读账号位于 `users-test-alpha.json`。同号重跑只复核原记录，不重复开户、不重发密码。
3. 中断或超时后用原客户订单号查证。**停发指令会持久化**，重启不会解除。新建模拟安装可按[独立复核](../docs/delivery/Operational.md#停发后的独立复核)签署快照，由负责人在运营站恢复。旧库不会自动增权。请用隔离命令验证，不要在日常库中试停发或直接改表。

## 六个进程分别启动

首次先依次执行 `mise run db:migrate` 和 `mise run db:seed`。两者完成后会关闭自己启动的数据库。已有环境升级前先备份，关闭业务进程并重跑迁移，重复初始化仅复核既有记录。升级 [00036 持仓引擎](../docs/delivery/T44-engine.md) 要独占锁和历史回放。先在恢复副本计时，维护窗口内运行 `mise run db:migrate`，完成对账后再启动新版本。升级 [00037 钱包账本](../docs/delivery/OC02.md) 只增加账户范围和约束，不改写既有余额，但会独占账户表与凭证表，须在同一维护窗口完成。以下各行分别占用一个终端，与 `mise run dev` 二选一。

| 进程 | 单独启动 | 依赖和检查 |
|---|---|---|
| 主库 | `mise run db:start` | 本机专属 Unix 套接字，端口号 59871，无 TCP 监听 |
| 任务 | `mise run worker` | 主库与外网，三家公开行情、风险扫描与对账。首次任务成功后才就绪，只允许一个实例 |
| 平台 API | `mise run api:platform` | 主库，HTTPS 8080，`/healthz` |
| 运营 API | `mise run api:ops` | 主库，HTTPS 8081，`/ops/healthz` |
| 钱包 API | `mise run api:wallet` | 主库，HTTPS 8082，`/wallet/healthz`。此命令不带钱包配置，客户接口一律返回 `UNAVAILABLE` |
| 平台站点 | `mise run web:platform` | 只构建本站，HTTPS 5173，业务请求需要平台 API |
| 运营站点 | `mise run web:ops` | 只构建本站，HTTPS 5174，业务请求需要运营 API |
| 钱包站点 | `mise run web:wallet` | 只构建本站，HTTPS 5175，业务请求需要钱包 API |

钱包 API 与站点不随 `mise run dev` 启动，也不影响其他进程。早于钱包站点签发的本机证书不含 `wallet.localhost`，启动时会提示重新签发。

主库就绪后各 API 和任务可并行启动。网页可先起，上游不可用时接口返回 502。单站访问用 `mise run dev:browser platform` 或 `mise run dev:browser ops`。仅查单可只开主库、平台 API 和平台站点。询价还要任务进程。停机先关网页、API 和任务，最后关主库。若复用了已独立启动的数据库，由它自己的终端负责关闭。

## 分机部署到隔离测试网

用进程管理器分别托管前台命令，每台只复制所需制品。下面是示例内网拓扑，域名、地址、证书均须按环境配置。两个站点使用不同主机名。只允许各站点访问对应 API，只让 API 与任务连接主库。运营站限制为运营内网访问。

### 主库和制品

```sh
(cd backend && mise exec -- go build -trimpath -o bin/lpmm ./cmd/lpmm)
(cd web && mise exec -- pnpm run build:platform)
(cd web && mise exec -- pnpm run build:ops)
```

按目标系统构建 `backend/bin/lpmm`，迁移随二进制分发。复制前执行 `python3 -B deploy/release.py program backend/bin/lpmm`，确认它是不含模拟场所的发布版。带 `simulation` 标签的测试程序会被拒绝，不得部署。数据库机可用上面的 `db:migrate` 和 `db:seed` 完成初装。仅使用二进制时，在新建的 0700 私有目录初始化专用 PostgreSQL 19.0，数据子目录名为 `data`，初始用户 `lpmm_test`，库 `postgres`，UTF8、C locale。设置 `lpmm.runtime` 和 `unix_socket_directories` 为该目录真实绝对路径，`unix_socket_permissions=0700`，`port=59871`，`listen_addresses=''`。本机仅允许该私有套接字上的受控维护。启动主库后执行下列命令。

```sh
lpmm --runtime /srv/lpmm --action migrate
lpmm --runtime /srv/lpmm --action seed
```

测试网模式须在 `seed` 同时给出 `--market testnet --testnet-file <授权文件>`，任务进程使用同一文件。初始化查询一次真实账户，把余额作为期初，把费率和授权到期时间写入 `keys.json`。不带参数时只建空账户，之后只能看盘，不能改成测试网，须另建新库。

维护完成后，配置 PostgreSQL 的私网监听、服务端证书和客户端 CA，限制 `pg_hba.conf` 为各后端地址的 `hostssl postgres lpmm_app <单机地址/32> cert`，移除宽泛规则，禁止网络 trust。数据库证书 SAN 包含数据库 IP，客户端证书 CN 为 `lpmm_app`。重启主库。之后如需迁移、初始化或运行 `lpmm --runtime /srv/lpmm --action onboard --merchant test-alpha`，须停业务进程，恢复本机专用套接字模式再维护。

#### 钱包换密钥登记

首次部署不登记任何版本，新写入的行直接使用当前密钥。以后更换摘要或加密密钥时，服务只能把已有行换到属主登记过的版本。流程见[带密钥摘要的换密钥](../docs/delivery/OC02.md#带密钥摘要的换密钥)，登记与关闭由数据库属主在本机专用套接字上执行，不用 `lpmm_app`，两人复核。

**客户认证与开户资料的表**（用户、换邮箱单、邮件链接、动态码、发件箱，草稿、申请、受益人、两人复核单、审核备注、附件数据密钥）与**收款方式**（含已删除的）用一条命令完成登记、替换与关闭。先按下文“启用新密钥分两步”让全部钱包进程**和运营端**改用新版本，运营端用重新派生的[复核密钥](#运营端开户复核密钥)，再在数据库所在主机上执行：

```sh
lpmm --runtime /srv/lpmm --action wallet-rekey --wallet-file /srv/lpmm/wallet.json --operator <登记人> --reference <工单号>
```

- 配置文件须同时含新旧密钥，`currentKey` 为新版本。只在执行期间放在数据库主机上，权限 0600，用后删除。钱包可以继续服务。
- 全部分组结束后，命令在同一个事务里再核对一次所有表。仍有行停在旧版本时以失败结束，并列出真实的 `left`。
- 第二人核对输出：每张表 `left=0`。`kept` 是仍用旧密钥的历史行。移除旧密钥后，已结束的换邮箱单不能再读取，接口答 `NOT_FOUND`；登录与其他操作不受影响。
- 开户资料要保存多年，六张表的 `kept` 恒为 0。附件只重新加密数据密钥，对象不动。
- 其余表只要有其他密钥版本的行，命令就列出表名与行数并以失败结束，此时旧密钥必须保留。已接入的表已经替换并关闭登记，不必重做；其余表接入后再跑一次，直到命令成功。
- 报告有行没有替换时，该组登记保持打开。先查明，再用同一条命令重跑。报告替换记录与本次行数不符，说明期间有别的程序替换过，须按安全事件处理。
- **移除旧密钥之前**，先确认全部钱包进程的 `currentKey` 与运营端的复核密钥都已是新版本并已重启，并等满 30 分钟（确认链接的有效期），再原样跑一次命令。须退出 0，且每张表 `replaced=0`、`left=0`。命令核对之后才写入的行只有这一次能发现，不要省略。
- 命令报「登记已关闭」，说明关闭之后又有进程写了旧版本的行。先找出并停掉该进程，再启用更高的版本：按下文分两步发到全部进程，然后重跑。登记不得重开，也不得手工改写；完成之前旧密钥一直保留。
- 登录计数在 15 分钟后不再用到旧密钥。`kept` 不为 0，或仍要核对安全事件里的旧来源摘要时，旧密钥须另行保管，不要销毁。

**其余表**由启用它的版本接入同一命令；接入之前由属主逐表登记，每个表与版本列各一行。以银行收款账户的摘要密钥升到版本 2 为例：

```sql
INSERT INTO wallet_key_versions (table_name, key_column, key_version, registered_by, reference)
VALUES ('wallet_virtual_accounts', 'account_hmac_key_version', 2, '<登记人>', '<工单号>');
-- 该表替换完成后立即关闭，再核对行数。关闭后不能重新打开。
UPDATE wallet_key_versions SET closed_at = now()
WHERE table_name = 'wallet_virtual_accounts' AND key_column = 'account_hmac_key_version' AND key_version = 2;
SELECT table_name, count(*) FROM wallet_rekeys GROUP BY table_name;
```

登记打开期间不发布其他变更。登记未关闭时，低版本的行仍可被服务替换一次。

### API 和任务

各后端主机独立创建 0700 的 `/srv/lpmm`。通过受控通道分别配置该测试库的 `keys.json`、本站数据库客户端证书及私钥、数据库 CA、连接文件 `db`。私钥、连接文件和 `keys.json` 权限 0600。每个 API 还需 `crt`、`key`，证书 SAN 对应网页代理连接的 API 地址。任务机无须 API 证书。`users*.json` 与 `wallet-staff.json` 保留在开户机上，不分发给服务。不要设置 `PG*` 环境变量。连接文件示意如下。

```text
postgresql://lpmm_app@10.20.0.10:59871/postgres?sslmode=verify-full&sslrootcert=/srv/lpmm/ca&sslcert=/srv/lpmm/client.crt&sslkey=/srv/lpmm/client.key
```

每行可在各自主机独立执行。API 的 origin 必须与其浏览器入口完全一致。

平台 API 有两个开关，只接受 `true` 或 `false`，其他值（含空值）拒绝启动，缺省为 `false`。**沿用机构端的环境升级时必须在平台 API 进程显式设为 `true`，否则机构端升级后不可用。**

| 开关 | 关闭时影响 | 不受影响 |
|---|---|---|
| `LPMM_ENABLE_OTC_DESK` | 机构面全部 `/v1/*`（登录、行情、询价、下单、原单查询、交易员接口与 WebSocket 握手）返回 503 `DESK_DISABLED`，不访问数据库 | `/healthz`、运营端、任务进程、钱包 |
| `LPMM_ENABLE_INSTITUTION_CREDIT` | 按授信额度（`CREDIT`）交易的机构不能新增询价、阶梯、改价和下单，返回 422 `LIMIT_EXCEEDED` | 预存（`DEPOSIT`）机构、同号重放、原单与历史查询、停发控制、已有占用与交收、运营端 |

机构端关闭时机构信用开关不起作用。两个开关只在启动时读取，修改后重启平台 API。

- 平台 API（含 `--action serve` 与本地演示）启动时在标准错误输出一行「特性开关」，列出两个开关的实际取值。漏配时显示 `false`。运营、任务、钱包与维护进程不使用开关，也不输出。
- 每个开关只设置一次。Go 运行时只保留同名环境变量的第一个，进程无法发现重复，`true` 之后再写 `false` 或非法值都会按 `true` 启动。
- `tests/test_services.py` 静态检查 `deploy/`、`scripts/` 下全部文本文件与 `docs/` 中 Markdown 的命令块，按文件或命令块核对每个开关只写一次。它只看单个文件的文字，**查不出以下情况，发布前须人工核对**：`docker run` 的 `--env-file` 与 `-e` 并用（同样适用于 systemd 的 `EnvironmentFile` 与 `Environment`）、运行时拼接的变量名，以及仓库外的部署文件。启动日志只显示最终取值，不能证明没有重复。
- 升级须先更新带开关的作业文件，再换镜像。发布后检查平台 `/v1/session` 不是 503 `DESK_DISABLED`，未登录时应为 401。

```sh
lpmm --runtime /srv/lpmm --database-file /srv/lpmm/db --action worker --market multi
LPMM_ENABLE_OTC_DESK=true LPMM_ENABLE_INSTITUTION_CREDIT=true lpmm --runtime /srv/lpmm --database-file /srv/lpmm/db --action platform --platform 10.20.0.21:8080 --platform-origin https://platform.example.test --platform-proxy 10.20.0.31
lpmm --runtime /srv/lpmm --database-file /srv/lpmm/db --action ops --ops 10.20.0.22:8081 --ops-origin https://ops.example.test --ops-proxy 10.20.0.32
```

绑定非回环地址时必须配置对应站点的代理源 IP，以 API 实际看到的 TCP 对端为准。单个 API 仅信任一个指定内网地址，网络策略也要限制为该站点专用。站点覆盖浏览器提交的来源头，用 HTTPS 连接的直连 IP 填入 `X-Lpmm-Client-IP`。API 核验来源与单值地址后用于登录限流和审计。站点前另有入口（负载均衡或反代）时，用 `LPMM_SITE_PROXY` 指定该入口连接站点所用的单个 IP。此时站点只接受这个对端的接口请求，且每个请求必须恰有一个 `X-Lpmm-Client-IP`，值为单个 IP；缺少、多个、列表或来自其他对端一律 403。入口必须以自己看到的对端地址**覆盖**浏览器提交的同名头，例如 Caddy 的 `header_up X-Lpmm-Client-IP {remote_host}`，不能追加或透传。未配置时站点只填直连对端，忽略请求头；若此时前面有入口，记录与限流用的都是入口地址，全部客户共用一份额度。回环直连默认忽略转发头。

### 行情来源与出网

`--action worker` 与 `--action serve` 必须带 `--market`，可选 `multi`、`binance`、`bitstamp`、`kraken`，`worker` 另可用 `testnet`。缺少或写错时以「常驻配置无效」退出，不会改用固定盘口。

| 用途 | 域名，均为 TCP 443 | 凭据 |
|---|---|---|
| BTC/USDT 公开盘口 | `data-stream.binance.vision`、`www.bitstamp.net`、`api.kraken.com` | 无 |
| USDT/USD 汇率，各模式都需要 | `www.bitstamp.net`、`api.kraken.com`、`api.exchange.coinbase.com` | 无 |
| 币安现货测试网的账户、BTC/USDT 与 USDT/USD 盘口，仅 `testnet`，`seed` 与 `worker` 都要 | `stream.testnet.binance.vision`、`testnet.binance.vision` | 专用授权文件 |

除测试网初始化外，只有任务进程需要出网，平台、运营和钱包 API 不需要。USDT/USD 三家都不可用、互差超过 50 bps、超过 5 秒未更新或偏离 1 美元超过 50 bps 时，**停止报价和成交**，平台仍显示盘口。两个 50 bps 是默认值，待甲方回签。

升级到本版本须同时更换任务、平台和运营三个进程，并先在作业文件加上 `--market multi`。旧程序不能读取带汇率的盘口，新程序不读取没有来源的旧盘口，任务写入新盘口后恢复。

`--action serve` 可将平台、运营两个 API 和任务放入一个进程（不含钱包），不能与现有任务实例并用。裸运行 `lpmm` 只开探针。钱包 API 只能单独运行，监听默认 `127.0.0.1:8082`：

```sh
lpmm --runtime /srv/lpmm --database-file /srv/lpmm/db --action wallet --wallet 10.20.0.24:8082 --wallet-origin https://wallet.example.test --wallet-proxy 10.20.0.34
```

不带 `--wallet-file` 时，钱包的客户接口一律答 `UNAVAILABLE`。要开放注册与登录，把它指向一份仅属主可读（0600）的 JSON。以下均为占位，`secret` 是 32 字节以上随机数的 base64：

```json
{
  "currentKey": 1,
  "keys": [{"version": 1, "secret": "<base64>"}],
  "supportEmail": "help@example.test",
  "smtp": {"host": "mail.example.test", "port": 465, "security": "tls", "username": "<账号>", "password": "<密码>",
           "sender": "no-reply@example.test", "senderName": "<发件人名称>", "authorityFile": ""},
  "tokenContracts": {"ERC20": "<该网络的 USDT 合约地址>", "TRC20": "<同上>", "SOL": "<铸币地址>"}
}
```

- 密钥丢失后，客户邮箱无法解密，也无法再登录。须与数据库备份分开保管。旧版本密钥在换密钥完成并关闭登记之前不得从文件中移除。
- 移除旧密钥前，还须等满 30 分钟：从**最后一个**钱包进程改用新的 `currentKey` 并重启算起。这是收款方式确认链接的有效期，提前移除会让客户手里未用的链接答 `TOKEN_INVALID`。
- 启用新密钥分两步，**每一步都包含运营端**，它的文件须[重新派生](#运营端开户复核密钥)。先在每个钱包进程的 `keys` 里加入新版本，`currentKey` 不变，全部重启。确认没有遗漏后，再把 `currentKey` 改为新版本并逐个重启。跳过第一步时，读不到新版本的进程对注册答 `UNAVAILABLE`，用新密钥登记的客户在那里也登录不了。
- `security` 只能是 `tls`（通常 465）或 `starttls`（通常 587），没有明文方式。`authorityFile` 为空时使用系统信任的证书机构。缺少整段 `smtp` 时，注册、重发、找回密码、换邮箱与恢复不可用，已有客户仍可登录和修改密码。
- 钱包 API 需能访问发信服务器。它必须能取得真实的客户来源地址，否则按来源的限流会由全部客户共用。
- `tokenContracts` 供保存收款方式时拒绝合约地址，测试网与正式网不同，须向部署方核实后填写。缺少某个网络时，该网络的收款方式答 `UNAVAILABLE`，银行收款方式不受影响；全部缺少时启动日志提示「钱包未配置代币合约地址」。ERC20 地址须为 EIP-55 大小写，照抄全小写的地址也会被拒绝。地址与网络不符则拒绝启动，报错写明是哪个网络，例如 `tokenContracts.TRC20`。
- 换密钥完成之前，日志出现「已撤销的收款方式属于另一密钥版本，无法核对」时，提现的审批与付款会停住。执行 `wallet-rekey` 成功后自行恢复，不要绕过。
- 停用钱包策略或停发答 `STOP_NOT_TAKEN`，说明**没有停用**：等锁超过了两次各 3.5 秒。用原操作号立即重发；连续失败时查是哪条数据库会话长时间持有停发锁。提现提交的事务最长 3 秒，不会是原因。
- 旧密钥撤得过早时，日志出现「收款方式所用的密钥版本读不到」或「提现单所用的密钥版本读不到」，`wallet_security_events` 出现原因 `KEY_UNREADABLE`。此时把旧版本加回文件并重启，再重跑换密钥命令。
- 日志出现「收款方式的密文打不开」，说明密钥在、内容却对不上，加回密钥没有用。按日志里的记录编号 `record` 核对该行是否被改动或搬动过。
- 除钱包 API、`wallet-documents`、`wallet-channels` 与换密钥命令外，其他进程带上这个参数会拒绝启动。

### 附件存储与病毒扫描

**默认关闭。** 配置文件没有 `documents` 时，上传接口答 `UPLOADS_CLOSED`，钱包其余功能不变，启动日志提示「钱包未配置附件存储，上传接口不可用」。程序不会改用本地文件或内存。以下资源仓库不会创建，**须先取得用户授权**。

附件由两个身份不同的进程处理：

| 进程 | 对存储的权限 | 配置文件中的部分 |
|---|---|---|
| 钱包 API | 只写隔离区 `quarantine/` | `documents` |
| `--action wallet-documents`，不监听端口 | 读、删隔离区，写、删已放行区 `clean/`，列出两区 | `documents` 与 `scanner` |

钱包 API 的文件加入 `documents`。`wallet-documents` 另用一份 0600 文件，`keys` 与钱包 API 相同，凭据换成自己的，不需要 `smtp`。均为占位：

```json
{
  "currentKey": 1,
  "keys": [{"version": 1, "secret": "<base64>"}],
  "documents": {"endpoint": "https://<桶名>.s3.<区域>.amazonaws.com", "region": "<区域>",
                "accessKey": "<本进程的访问标识>", "secretKey": "<本进程的访问密钥>", "authorityFile": ""},
  "scanner": {"address": "<扫描机私网地址>:3311", "authorityFile": "/srv/lpmm/scanner-ca"}
}
```

```sh
lpmm --runtime /srv/lpmm --database-file /srv/lpmm/db --action wallet-documents --wallet-file /srv/lpmm/wallet.json
```

- `endpoint` 只收 `https`，桶名写在域名里。`authorityFile` 为空时使用系统信任的证书机构。
- `scanner.address` 是 TLS 地址，或本机套接字的绝对路径。clamd 自身没有 TLS，跨机时须在扫描机上用 stunnel 之类终止。明文 TCP 不支持。
- **没有 `scanner`、扫描器连不上、病毒库超过 7 天未更新或结论不明时，附件一律停在隔离区**，不会放行，也没有跳过开关。日志只有编号，如 `DOCUMENT_SCANNER_UNAVAILABLE`、`DOCUMENT_STORE_DENIED`，不含文件名与内容。
- 日志不写附件、客户或对象的编号。要找出是哪一件，用只读账号查库，结果只在库内核对，不要外传：

  ```sql
  -- 仍在隔离区的件。等待远超一轮检测的，就是反复告警的那些。
  SELECT uid, attachment_id, slot, object_key, created_at FROM kyc_attachments
  WHERE scan_status = 'QUARANTINED' AND deleted_at IS NULL ORDER BY created_at;
  -- 已撤下、对象却还没有删掉的件。
  SELECT uid, attachment_id, slot, object_key, deleted_at FROM kyc_attachments
  WHERE deleted_at IS NOT NULL AND purged_at IS NULL ORDER BY deleted_at;
  -- 检出病毒、对象还留在隔离区的件。7 天内属正常，已提交的会一直保留。
  -- 其余超过 7 天仍在的，就是删除失败的那些。
  SELECT uid, attachment_id, slot, object_key, scanned_at FROM kyc_attachments
  WHERE scan_status = 'REJECTED' AND purged_at IS NULL ORDER BY scanned_at;
  ```

  `object_key` 就是对象在 `quarantine/` 或 `clean/` 下的名字，据此到存储端查看该对象的权限与是否存在。以上都查不出异常时，告警来自没有登记的对象，须在存储端按写入时间查找满 24 小时的对象。
- 对象在写入前已由程序加密，存储方看不到明文。扫描器收到的是明文，须视同证件库管理：不落日志、不留样本。
- 自动删除的只有对象，登记行保留：客户撤下或替换的附件随即删除，检出病毒的件 7 天后删除，没有登记的对象满 24 小时后删除。**已提交的资料一律不自动删除，检出病毒的也不删。**

#### 最小权限策略样例

尖括号内均为占位。两个身份分开发放，不要合用，也不要给控制台登录。

钱包 API：

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {"Effect": "Allow", "Action": "s3:PutObject", "Resource": "arn:aws:s3:::<桶名>/quarantine/*",
     "Condition": {"IpAddress": {"aws:SourceIp": "<钱包 API 的公网出口>/32"}}},
    {"Effect": "Allow", "Action": "kms:GenerateDataKey", "Resource": "<KMS 密钥 ARN>",
     "Condition": {"StringEquals": {"kms:ViaService": "s3.<区域>.amazonaws.com"}}}
  ]
}
```

`wallet-documents`：

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {"Effect": "Allow", "Action": ["s3:GetObject", "s3:DeleteObject"], "Resource": "arn:aws:s3:::<桶名>/quarantine/*",
     "Condition": {"IpAddress": {"aws:SourceIp": "<检测进程的公网出口>/32"}}},
    {"Effect": "Allow", "Action": ["s3:PutObject", "s3:DeleteObject"], "Resource": "arn:aws:s3:::<桶名>/clean/*",
     "Condition": {"IpAddress": {"aws:SourceIp": "<检测进程的公网出口>/32"}}},
    {"Effect": "Allow", "Action": "s3:ListBucket", "Resource": "arn:aws:s3:::<桶名>",
     "Condition": {"StringLike": {"s3:prefix": ["quarantine/*", "clean/*"]},
                   "IpAddress": {"aws:SourceIp": "<检测进程的公网出口>/32"}}},
    {"Effect": "Allow", "Action": ["kms:GenerateDataKey", "kms:Decrypt"], "Resource": "<KMS 密钥 ARN>",
     "Condition": {"StringEquals": {"kms:ViaService": "s3.<区域>.amazonaws.com"}}}
  ]
}
```

- 来源限制只加在 S3 的语句上。经 S3 使用 KMS 的请求来自 AWS 服务，不能按来源地址限制，改由 `kms:ViaService` 限定。经 VPC 网关端点访问桶时没有公网来源，把 `aws:SourceIp` 换成 `aws:SourceVpce`。
- 两个身份的访问密钥每 90 天轮换一次，步骤见下文第 7 步。KMS 密钥开启自动轮换。
- `s3:ListBucket` 按前缀授权时，读取不存在的对象不带前缀，S3 因此答 403 而不是 404。日志此时是 `DOCUMENT_STORE_DENIED`，不是 `DOCUMENT_STORE_MISSING`。只有个别附件反复报告时先查对象是否存在，全部附件都报告时再查权限。以上策略没有在真实账户上验证，启用时须实测。

运营端在 `OC07` 接入时另发第三个身份，只给 `clean/*` 的 `s3:GetObject` 与 `kms:Decrypt`。桶须关闭全部公开访问，用桶策略拒绝非 TLS 请求，默认 SSE-KMS，开启版本控制，非当前版本保留 30 天。因此程序删除后，旧版本仍会留 30 天。

#### clamd 的资源与出网

- **内存至少 1 GiB，建议 2 GiB**，病毒库更新重载时会短时翻倍。首尔测试节点可见内存 7840 MiB 已排满，须另用小节点，不能挤进现有节点。
- `clamd.conf` 须设 `StreamMaxLength 6M`、`AlertExceedsMax yes`、`AlertEncrypted yes`，否则超限或加密的文件会被当作没有病毒。
- `freshclam` 须能访问 `database.clamav.net` 的 TCP 443，每天更新。停更超过 7 天即全部停在隔离区。
- 钱包 API 与 `wallet-documents` 须能访问桶域名的 TCP 443，后者还须访问扫描机。首尔的钱包网络是 internal，**目前没有这两条出口**，启用前须按 worker 的受控出网方式各加一条，只放行指定域名。

#### 启用步骤

1. 取得授权后，由负责人建桶、KMS 密钥与两个身份，装好扫描机并核对病毒库日期。
2. 用 `wallet-documents` 的身份试写 `quarantine/`，用钱包 API 的身份试读任一对象，两者都须被拒绝。
3. 首尔另需：为 172.28.24.22 签发数据库客户端证书，并加入 `pg_hba.conf` 与主机防火墙；建 `/etc/octoport/wallet-documents`（属主 65532，目录 0700，文件 0600），再在 `agent.hcl` 加同名只读 `host_volume` 并重启 Nomad 客户端。目录须先建好，否则客户端不能启动。
4. `wallet-documents` 另需 112 MiB 内存。首尔节点预留后只余约 1 MiB，**须先扩容节点**，否则计划无法放置。
5. 先启动 `wallet-documents`。首尔用 `-var wallet_enabled=true -var wallet_documents_enabled=true`，计划只应新增 `wallet-documents`。
6. 钱包 API 的文件加入 `documents` 后重启。用合成的 PDF 与 EICAR 测试文件各传一份，核对前者变为 `CLEAN`、后者变为 `REJECTED`。
7. 更换访问密钥时，先发新密钥并重启对应进程，确认日志没有 `DOCUMENT_STORE_DENIED`，再停用旧密钥。
8. **数据库客户端证书按 90 天签发，到期前更换。** 首尔的 W1 与 W8 只管钱包 API 与站点，不含 `wallet-documents`，须单独更换：
   - 在隔离端用签发主库客户端证书的同一套 CA 签发新的 `client.crt` 与 `client.key`，CN 仍为 `lpmm_app`，用途仅为客户端认证。先以该目录的 `ca` 核对新证书，并核对它与私钥配对。
   - 在 `/etc/octoport/wallet-documents` 中各写成 `.new` 文件，属主 65532，权限 0600，再依次改名替换。`wallet.json`、`db` 与 `ca` 不动，不要移走或重建目录，里面有客户资料的密钥。
   - 只重启 `wallet-documents`，确认它连上主库且没有报错。运行中的进程继续用旧证书，中断时先补齐两个文件再重启。更换期间新附件停在隔离区，不会放行。
9. 停用时从钱包 API 的文件移除 `documents` 并重启，已存附件不受影响。

### 身份核验送审

**默认关闭，且没有连接过真实账号。** `--action wallet-channels` 是独立进程，不监听端口，把初审通过的个人申请送往 Sumsub 并查回结论，做法与未验证项见 [OC06](../docs/delivery/OC06.md#b-批)。没有凭据时它照常运行，但不送审，运营端健康页显示「未配置渠道凭据，已停止送审」。

它另用一份 0600 文件，`keys` 与钱包 API 相同。均为占位：

```json
{
  "currentKey": 1,
  "keys": [{"version": 1, "secret": "<base64>"}],
  "documents": {"endpoint": "https://<桶名>.s3.<区域>.amazonaws.com", "region": "<区域>",
                "accessKey": "<本进程的访问标识>", "secretKey": "<本进程的访问密钥>", "authorityFile": ""},
  "facts": {"currentKey": 1, "keys": [{"version": 1, "secret": "<另一个 base64>"}]},
  "kyc": {"environment": "sandbox", "token": "<沙盒令牌，以 sbx: 开头>", "secret": "<令牌的密钥>",
          "level": "<验证级别名称>", "webhooks": []}
}
```

```sh
lpmm --runtime /srv/lpmm --database-file /srv/lpmm/db --action wallet-channels --wallet-file /srv/lpmm/wallet.json
```

- `facts` 与 `kyc` 须同时提供，并须有 `documents`。只给一部分、令牌与 `environment` 不符或字段写错时拒绝启动，不会当作没有配置。含 `kyc` 的文件，其他进程一律拒绝。
- `facts` 的密钥用来比对厂商前后的结论，**须长期保留旧版本**，见 [OC03](../docs/delivery/OC03.md)。它不得与 `keys` 的任一版本相同，否则拒绝启动。
- `environment` 目前只用 `sandbox`，**只送合成资料与官方证件模板**。沙盒与生产是同一地址，由令牌决定去向，切换生产须另行授权。
- 验证级别在 Sumsub 后台建立，类型为个人，须含护照、自拍与申请人资料，视频要求为关闭。采集方式只能是文件上传（`fileUpload`）。要求活体、现场拍摄、电话或其他资料的级别会报 `LEVEL_UNSUITABLE`。
- **更换级别只影响之后首次送审的申请。** 已送过的仍按送审时的级别续传与核对，所以旧级别须保留到这些申请都有结论。不要在 Sumsub 后台把申请人移到别的级别，移动后的结论一律不采用，该申请停下等人处理。
- **令牌须有以下权限**，缺一项就会报 `ACCESS_DENIED` 或 `APPLICANT_HIDDEN`：`View applicants`、`View applicant's personal data`、`View approved applicants`、`Create applicants`、`Change applicant's personal data`。其中 `View approved applicants` 最容易漏：没有它时，申请人一旦通过就答 404，结论永远取不回来。
- **令牌不要设 Source key。** 设了以后只看得见同一来源的申请人，也只收到它们的通知，其余一律像不存在。换令牌时新旧令牌的设置须一致。
- 令牌建好后不能改设置，连续 90 天未用会自动停用。设了到期日或 IP 白名单的，须同时登记到期提醒与出口地址。
- 存储身份与另两个进程分开，只给 `clean/*` 的 `s3:GetObject` 与 `kms:Decrypt`，来源限制同上。
- 须能访问 `api.sumsub.com` 与桶域名的 TCP 443。首尔目前没有这两条出口。
- `webhooks` 是通知的签名密钥。收件入口还没有开放，留空即可。

首尔启用时另需：为 172.28.24.23 签发数据库客户端证书并加入 `pg_hba.conf` 与主机防火墙；先建 `/etc/octoport/wallet-channels`，再在 `agent.hcl` 加同名只读 `host_volume`；按 worker 的受控出网方式加出口；节点另留 112 MiB。发布加 `-var wallet_channels_enabled=true`，计划只应新增 `wallet-channels`。以上均须先取得用户授权。

| 健康页或日志中的原因 | 处理 |
|---|---|
| `NOT_CONFIGURED` | 文件里没有 `kyc`，补上后重启 |
| `CREDENTIALS`、`ACCESS_DENIED` | 核对令牌与密钥是否成对、是否已停用、权限是否足够 |
| `CLOCK_SKEW` | 校准主机时钟 |
| `LEVEL_MISSING`、`LEVEL_UNSUITABLE` | 核对级别名称与内容。只出现在单张申请上时，是它送审时的旧级别已删除或改动 |
| `APPLICANT_HIDDEN` | 健康页列张数，通道不降级。厂商不再显示已有编号的申请。核对上述权限与 Source key，并在 Sumsub 后台按请求号查该申请人。程序只继续查询，**不会重送**，修好后自动继续 |
| `REFERENCE_LOST` | 健康页列张数，通道不降级。申请人已在 Sumsub 删除，或编号已换。不会重送，须人工核实后终止申请 |
| `LEVEL_CHANGED` | 申请人被移到别的级别。结论不采用，申请停下，须人工核实 |
| `VERDICT_UNCLEAR` | 审核已结束，但没有可识别的结论或拒绝类型。在 Sumsub 后台补全结论，程序会继续查询 |
| `DOCUMENT_STORE_DENIED`、`DOCUMENT_STORE_TIMEOUT`、`DOCUMENT_STORE_FAILED` | 健康页显示时，读不到附件，已暂停送审，结论照常查询，不消耗申请的次数。每次停满 1 至 5 分钟后放行一张申请探测，读到即自动恢复。只在日志中出现时，是个别附件读不到。**身份只有 `s3:GetObject`、没有 `s3:ListBucket` 时，对象不存在也可能答 403，即 `DOCUMENT_STORE_DENIED`**，因此先查该对象是否存在，再查权限 |
| `BUSY` | 自动恢复，持续出现时核对是否有其他程序共用令牌 |
| `KYC_STEP_LOST` | 步骤已由另一进程接手，不需处理 |

凭据修好后不必改动申请，进程最迟 5 分钟内自动继续。

### 运营端开户复核密钥

运营端打开[开户申请](../docs/delivery/OC07.md#运营端的密钥文件)只需要开户资料的密钥，**不要把钱包配置文件交给运营端**。在持有钱包配置的主机上派生，不连接数据库，也不覆盖已有文件：

```sh
lpmm --runtime /srv/lpmm --action wallet-review-keys --wallet-file /srv/lpmm/wallet.json --review-file /srv/lpmm/review-2.json
```

要能预览附件，再在该文件里手工加入 `documents`，凭据用运营端专用的只读身份。均为占位：

```json
"documents": {"endpoint": "https://<桶名>.s3.<区域>.amazonaws.com", "region": "<区域>",
              "accessKey": "<运营端的访问标识>", "secretKey": "<运营端的访问密钥>", "authorityFile": ""}
```

该身份只给已放行区 `clean/*` 的 `GetObject` 与对应密钥的 `kms:Decrypt`，不能列举、写入或删除，也不能读隔离区。**桶与身份须先取得用户授权后创建。** 重新派生得到的是新文件，不含 `documents`，每次都要再加。

文件权限为 0600，经受控通道送到运营 API 主机，启动时加 `--review-file /srv/lpmm/review-2.json`。文件仍能打开全部开户资料，按密钥保管。

- 预览附件另需 `--preview-dir`，指向发布包的 `page` 目录，镜像里是 `/page`。可选参数：`--preview-pages`（页数上限，默认 20，待业务确认）、`--views-per-hour` 与 `--views-per-day`（每人查看次数，默认 60 与 200，待合规确认）。每小时上限不得超过每天上限，每天上限不得超过 10000，否则拒绝启动。只改每天上限且低于 60 时，须同时改每小时上限。启用前先完成[部署须知](../docs/delivery/OC07.md#部署须知)里的实测。
- 缺少 `documents`、`--preview-dir`，或转换程序核对失败时，运营端照常启动，日志有一行「附件预览不可用」并写明原因。
- 不带该参数时运营端照常启动，日志有一行「运营端未配置开户复核密钥」。名单可看，申请内容、通过、拒绝与两人放行不可用。
- 带了参数但文件无效、权限过宽或误用钱包配置时，拒绝启动。
- **换密钥时运营端跟着走**，每次用新文件名重新派生：
  1. 钱包配置加入新版本、`currentKey` 不变之后，派生并重启运营端，使它先能读新版本。
  2. 全部钱包进程切换 `currentKey` 后，再派生并重启一次，使运营端也用新版本加密备注与理由。
  3. 执行 `wallet-rekey`。旧密钥移除后，再派生一次，去掉旧版本，删除旧文件。
- 通过初审与放行丢失动态码的申请，都要求复核人本人看过全部附件。进程不能转换附件时这两项不可用，其余功能照常，见[说明](../docs/delivery/OC07.md#通过与同意的条件)。`--approve-unviewed` 已删除，启动参数里还有它时须去掉，否则不能启动。
- 离职的复核人只停用，不删除，编号不得再分配给别人。

### 网页

分别复制 `web/artifacts/sites/platform/` 和 `web/artifacts/sites/ops/` 到各自机器。只需锁定版本的 Node.js、本站证书和上游 CA。以下命令在平台包目录执行。

```sh
export LPMM_SITE_CERT=/srv/web/crt LPMM_SITE_KEY=/srv/web/key LPMM_SITE_CA=/srv/web/api-ca
export LPMM_SITE_ORIGIN=https://platform.example.test LPMM_SITE_API=https://10.20.0.21:8080
export LPMM_SITE_LISTEN=10.20.0.31 LPMM_SITE_PORT=443
node site.mjs platform
```

钱包包为 `web/artifacts/sites/wallet/`，用 `node site.mjs wallet` 启动，上游指向钱包 API，源地址示例 `https://wallet.example.test`。发布包为 `wallet.tar`。业务接口开放前只作私有预览，不要对外发布。`LPMM_SITE_ENVIRONMENT` 默认 `sandbox`，开户页显著提示只能用合成资料；获准接收真实资料后才设为 `production`，其他值拒绝启动。

运营机换用独立证书、`https://ops.example.test`、`https://10.20.0.22:8081`、`10.20.0.32` 和 `node site.mjs ops`。如运行用户不能绑定低端口，可改用 8443，并在网页源和 Go origin 都写上 `:8443`。参见[站点配置](../web/README.md#分机独立构建与启动)。

## 验收和故障恢复

- 执行 `mise run dev:check`。日常站点可保持运行，验收端口和分机端口见[隔离验收与定点恢复](../docs/delivery/T43-pitr.md)。它使用独立临时库，验证重启、进程中断、双向 TLS、分站制品和浏览器实操。不会清空日常库。随后可执行 `mise run dev:recovery-check`，从冷备回放归档到收款登记前后两个时点。两项在同一台主机完成，跨机网络与生产高可用另验。
- 主库释放任务租约后，旧行情即使尚在有效期内也不能用于新报价。查单仍可用。先确认旧进程退出，再重启任务并等待首轮完成。连接中断的发现受数据库和网络超时影响。
- 首次初始化或开户中断，文件可能早于数据库提交。保留现场，核对 `lpmm_runtime_seed` 或 `lpmm_runtime_merchants` 的提交记录和文件摘要。回执不明、缺文件或摘要不符时停用并从同一批备份恢复。不要覆盖凭据、清库或换号重试。备份需同时保护数据库和私有文件，恢复后先查原单、核余额和停发状态。
- `/healthz`、`/ops/healthz` 和 `/wallet/healthz` 只说明进程在监听，不查数据库，不能当作就绪证明。升级后以实际登录、查原单和余额为准。
- 程序只接受与自身迁移完全一致的库。升级先停全部写入再迁移，三个后端角色同时换到新版本。换回旧程序不是回滚，首尔测试环境不升级旧库，每次带迁移的换版都重建，步骤见[建新库与换版](seoul/README.md#建新库与换版)。
- 启动失败先核对端口、依赖、文件权限和私有目录下 `postgres.log`。禁止上传未脱敏日志。

## T43 本机隔离检查与值班演练

以下内容供隔离演练。脚本没有云端地址、场所发单接口或发布命令。表中的时限、账户别名、响应人均为模拟值。T42、C3、D4 及 S16 的测试网和云端证据仍需单独核实。完成此演练不能签收 T43、替代 D1、D2 或 D5，也不能证明符合 C4 或通过 G5 冷备切换。

## 在仓库根目录复核

```sh
python3 -B -m unittest discover -s tests -p test_infra.py
python3 -B scripts/check_infra.py
LPMM_TEST_PG_BIN=/absolute/path/to/postgresql-19.0/bin python3 -B scripts/check_infra.py --pg
python3 -B scripts/check_infra.py --require-cloud
```

- 前两条仅使用 Python 标准库。报告中的 `LOCAL_SIMULATION_ONLY` 表示进程内回放，`postgres=NOT_RUN` 明确没有主库证据。
- 第三条需要 Go 1.27.5、已缓存的依赖、可用的竞态检测工具链和本机 PostgreSQL 19.0 的 `initdb`、`postgres`、`pg_ctl`。使用普通用户、短路径私有临时目录。请在独立进程运行，不传入 `PG*`、任何 `*_DSN` 或数据库 URL。若发现已有连接输入会在启动工具前拒绝，避免接入任何现有数据库。运行中同一台机器只需一个独立临时实例，原目录、备份和恢复副本均在结束时清理。失败排查可在 backend 下以同一二进制目录运行 `go test -tags=integration,pgrestart -race -count=1 -v -run '^TestInfra' ./tests/integration`。
- 第四条预期退出码为 3，表示缺少外部证据。检查失败或输入不安全时返回 1。脚本只输出脱敏 JSON，不接收真实密钥、账号或既有库的位置。可按批次将标准输出保存到受控的验收档案，另记候选版哈希、执行时间和见证人。

## 探针与告警

[模拟配置](local-drill.json) 固定单活、冷备零写者、禁生产出口和提交。仅允许读行情、查原单、投递模拟收件箱三项进程内动作。每次运行各自生成临时凭据，验证越权、目的地变更、轮换后旧凭据失效。此检查不改变主机网络策略。

断线立即关闭对应场所。换代后须匹配配置版号和连接代次，同时有完整行情、接口健康、可用余额与未决查证结果。人工停用优先，迟到消息或仅重连均不得恢复。其他场所独立判断。

每条本地告警带责任角色、关联号和处置提示。手动时钟分别验证超时前应答、到达时限升级到第二人。没有向群机器人或电话发消息。MON-03 的指标包括报价失败率、平台请求和错误、登录失败、场所行情与接口状态、余额、净敞口、均价、浮盈亏、限额使用比例、超带时长和待对冲量及停留时间。零样本率返回 null。金额与精度按十进制文本处理。

| 值班角色 | 触发情况 | 第一动作 |
| --- | --- | --- |
| 交易台 | 持续无价、未确认订单、强制对冲、持仓或美元触限、批次将到期或逾期、熔断 | 核查原持仓与到期点。停增险，逐发送端确认停发 |
| 场所接口 | 断流、接口异常 | 停用相关通道。保留占用，沿原号查证，勿重发 |
| 财务运营 | 对账差异、资金不足、结算临近线、降级缺口、逾期未收或未交 | 保留截点和已核验证据，核对双边余额，拒绝手改账或提前释放 |
| 身份管理员 | 登录锁定 | 复核主体身份、解除权限与审计记录 |
| 值班运维 | 主库不可用 | 停新报价、受理和发送，保护回报来源，启动恢复检查 |

D4 须明确两名轮值人员、轮换时间、应答时限、超时升级人和恢复权限。收到告警记录 UTC 时间、关联号、当前影响、处置人和确认时间。超时升级，故障消除后复查证据并交班。真实渠道需逐项保留独立投递、接收、升级和复测记录。

## 主库恢复和回退边界

每次带 `--pg` 都要求两个独立的临时库恢复。下面四步对应历史订单样例 `historical_order_fixture`。

1. 用真实下单用例在专属 Unix socket 临时库成交，确认熔断和发送端应答，逐表记录业务快照。使用完整持久化配置，拒绝连着 TCP 的主库和运行中的目录副本。
2. 干净停机后复制本机物理备份。校验 SHA-256，拒绝链接、共享目录、文件变化和已有目标。旧实例目录先隔离，恢复到新目录。默认只读启动，实测拒写 SQLSTATE 25006，并逐行核对 15 张交易、义务、持仓、占用、凭证和审计表。
3. 恢复可写连接后继续停发，同号查询验证没有新增成交。拒绝过期恢复版号。更换写者与行情代次、补全新盘口后才允许第二笔本地交易。生产恢复前另核恢复点之后的所有外部事实、账户余额、未决单及占用，未知时仅沿原单查证。
4. 演练候选查询视图回退。验证仍有交易时危险的降级被 LP007 拒绝，仅切回兼容查询视图。重启并保留停发，两笔成交、回执和账务一致。禁止用早于第二笔成交的备份覆盖新的业务事实。

另一套 `managed_00044` 临时库使用全部 44 个迁移，包含开户、受管规则、一笔成交、两笔收付、两笔核销、对账、停发和[共享限额](../docs/delivery/T21-window.md)。恢复时逐仓比较批次、原始风险腿与持仓头。恢复后还要核对冷却、稳定编号和未归还票据能继续阻止重发。停机前、只读恢复和重开后逐表核对数据及序列摘要。缺独立审批时恢复操作必须被拒。重放开户和成交后核对所有业务行不变，允许发生冲突的插入已消耗序列值。该样例未降级任何表。[核对命令和两条压测路径](../docs/delivery/T44-local.md)单列。

`copyAndVerifyMs` 从停机后开始计时，到只读恢复核对结束，不能推算生产 RPO 或 RTO。此次只演练本机物理复制和查询投影回退。分区故障、日志归档、时间点恢复、跨机冷备、正式制品回退、外部回报补查及双机写入隔离仍需独立验证。恢复副本的默认只读设置也不能替代生产角色权限隔离。

## 云端验收仍需补充

- T42、S16 须对齐同一候选版，依次保留本地、指定沙盒、隔离云端各自的时间、独立账号别名、凭据引用、出口、目的与结果。禁止复用生产密钥或以模拟结果代替场所证明。
- C3 需确认环境归属、运维责任、网络与固定出口白名单、域名证书、内网访问、密钥托管与轮换、独立数据库、备份保留和监控平台。由指定人员验证禁止访问生产、密钥跨环境拒绝、只读与恢复权限隔离。外部账号或云厂商尚未确定时保持关闭。
- D4、X12 需确认值班制度和角色，见证并记录告警、熔断、重启、FIX 重连、休市、停发、备份恢复和回退。真实证据缺项则保留待验，不自动升至下一阶段。

## 本机运行看板

先按上文启动本地服务。在两个终端分别运行以下两条命令。采集器适用于 Docker Desktop 能通过 `host.docker.internal` 访问宿主回环的环境。请保持采集脚本只监听 `127.0.0.1:9464`。如切换了本地目录，在首个终端使用相同的 `LPMM_DEV_ROOT`。

```sh
mise exec -- python3 -B scripts/metrics.py
docker compose -p lpmm-monitoring -f deploy/monitoring/compose.yml up -d
```

打开 [Grafana](http://127.0.0.1:13000/d/lpmm)、[Prometheus 告警](http://127.0.0.1:19090/alerts) 或 [Alertmanager](http://127.0.0.1:19093/)。三个入口仅供本机自查，同一电脑的其他用户也能访问。面板为匿名只读，本地 Alertmanager 不发送外部通知。停用时在首个终端按 Ctrl+C，另执行以下命令，保留本地监控卷。

```sh
docker compose -p lpmm-monitoring -f deploy/monitoring/compose.yml down
```

[采集和 AWS 验收](../docs/delivery/T43-cloud.md)说明各状态的含义。Linux 没有 Docker Desktop 回环桥接时，可先用独立的 `python3 -B deploy/monitoring/smoke.py` 验证采集链路，合成样本不会连接业务库。
