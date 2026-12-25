# LP-MM 三个 Web 入口

平台与内网运营分别构建、发布和校验会话。两个正式站点都从 `/app` 进入，必须通过同源会话校验。未登录时输入账号、密码和六位动态口令。服务端决定角色、授权范围和可用账户。URL 参数无法切换角色。会话过期、撤权、回执损坏或网络失败时停止当前操作，禁止自动切换模拟数据。

客户钱包 `apps/wallet` 是第三个独立站点，使用自己的域名、会话 Cookie 与 `/wallet/v1/` 接口。[OC16](../docs/delivery/OC16.md) 只交付框架：登录后按邮箱、开户、恢复与暂停状态落到对应页面，业务页写明「尚未开放」。页面放在地址片段（`/app#/assets`），片段不会发往服务器。文案与品牌只取 `contracts/i18n` 和 `contracts/brand.json`，写死的文案会被 `pnpm run lint` 拒绝。

## 本地启动与实操

在仓库根目录执行 `mise run dev`，等两个站点就绪后另开终端执行 `mise run dev:browser`。前置安装、账号和证书见[运行手册](../deploy/README.md)，进程关系见 [T43 常驻运行](../docs/delivery/T43-services.md)。默认取三家公开盘口之一，配合测试商户，操作会写入本机数据库，重启后保留。

**查看 BTC/USDT 订单簿**　先停止原服务，任选 `mise run dev:binance`、`mise run dev:bitstamp`、`mise run dev:kraken` 读取单一场所的公开行情，或用 `mise run dev:multi` 由服务端从三家中选择一份完整订单簿。再执行 `mise run dev:browser`。以上模式都无需交易所账号，客户成交只记在本地。币安现货测试网须按运行手册单独配置和授权。

使用交易员角色 `dealer` 登录平台，在「报价工作台」选择 BTC/USDT，展开「BTC/USDT 订单簿」。核对「行情来源」、UTC 采集时间和买卖两侧最多各五档的单档价量。多场所模式下，来源标注本次快照所属的场所，买卖档位随来源一起切换。不能据此推断对冲场所。展开期间约每秒读取一次，收起或切到后台暂停。读取失败或过期会隐去档位并自动重试。

下方市场价格梯按选定交易主体另行核价，盘口更新会保留正在编辑的报价草稿。行情来源切换后，请点击「刷新参考盘」重新核对报价，再确认成交。客户只看自己的报价和成交条件。

**以下金额和凭据来自自动测试注入的固定材料，由 `scripts/check_services.py` 自动走完。** `mise run dev` 使用公开行情，没有场所账户，只能看盘，询价会提示「场所账户余额未知」。用 `mise run dev:testnet` 可以按实际价格完成第 1 至 3 步，数量填 `0.001`。初始化不预置收款方和凭据，第 4、5 步须另行导入真实凭据。已用过的凭据不得重复登记。已有其他成交时，以当前持仓、授信和回执为准。登记代表核对已发生的收付，系统不会因此转账。

1. 在平台站 `https://platform.localhost:5173/app` 用客户角色 `customer` 登录。选 BTC/USDT，数量填 `0.05`，点「获取报价」。测试买价 `70070`，应付 `3503.5 USDT`。在报价有效期内点「确认买入 BTC」。保留「订单号」和「客户订单号」。
2. 进「成交记录」，填**客户订单号**，点「查询原单」核对成交。若确认后断线或结果未知，仍按该号查询，切勿换号重下。
3. 在运营站 `https://ops.localhost:5174/app` 用可写角色 `operator` 登录。进「订单穿透」，用第一步的**订单号**「查询链路」。核对成交金额，记下「查看履约」后的履约单号。
4. 在「资金业务登记」分别点「新增登记」，按下表分两次填写。若切换登记类型后登记号为空，点「生成」。客户机构均选 `client`，账户选 `alpha-demo`。填写操作原因，点「预览登记」，核对金额、净额、凭据和警告，无误再「确认登记」，核对凭证编号。

| 登记类型        | 币种 / 网络     | 登记金额 | 来源编号或收款方       | 流水号                                                             | 凭据编号   |
| --------------- | --------------- | -------- | ---------------------- | ------------------------------------------------------------------ | ---------- |
| 客户收款 · 结算 | USDT / ETHEREUM | `3503.5` | 来源编号 `user-credit` | `aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa` | `payment`  |
| 客户付款 · 结算 | BTC / BITCOIN   | `-0.05`  | 收款方 `wallet`        | `bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb` | `delivery` |

5. 在「履约核销」输入履约单号，点「查询履约单号」。先选 `payment`，核销 `3503.5 USDT`。再选 `delivery`，核销 **正数** `0.05 BTC`。分别填操作原因，点「复核核销」「确认核销」。仅收款时仍占用 `3503.5`，双边齐全后该单占用归零，当日累计仍为 `3503.5`。
6. 若需验证配置写入，进「对手方管理」，点 `client` 的「授信额度」，将测试授信从 `200000` 调至 `150000`。填写操作原因，点「复核变更」「确认变更」，核对回执。这会影响后续订单。

## 分机独立构建与启动

构建机在 `web/` 使用 Node.js 26.15.0 和 pnpm 12.29.0，先执行 `pnpm install --frozen-lockfile --strict-peer-dependencies`。只构建需要的站点。部署时原样复制对应目录即可，运行机只需要相同版本的 Node.js、本站证书和上游 CA。各站点必须使用不同主机名，运营站仅对内网开放。

| 站点 | 独立构建                  | 复制目录                    | 在复制后的目录内启动     | 代理路径      |
| ---- | ------------------------- | --------------------------- | ------------------------ | ------------- |
| 平台 | `pnpm run build:platform` | `artifacts/sites/platform/` | `node site.mjs platform` | `/v1/`        |
| 运营 | `pnpm run build:ops`      | `artifacts/sites/ops/`      | `node site.mjs ops`      | `/ops/v1/`    |
| 钱包 | `pnpm run build:wallet`   | `artifacts/sites/wallet/`   | `node site.mjs wallet`   | `/wallet/v1/` |

平台与运营只转发 `GET` 和 `POST`。钱包只转发契约登记的动词与路径，请求体上限逐路由取自构建时写入 `site.json` 的生成表：附件 5 MiB、开户草稿 256 KiB、其余 64 KiB，超限返回 413。

为每个进程分别配置以下环境变量。在源码目录 `web/` 中也可用 `pnpm run start:platform` 或 `pnpm run start:ops` 启动已构建的对应包。

| 变量                                 | 含义与本机默认值                                                                  |
| ------------------------------------ | --------------------------------------------------------------------------------- |
| `LPMM_SITE_CERT`、`LPMM_SITE_KEY`    | 必填，本站 PEM 证书链与私钥文件路径。证书 SAN 包含浏览器使用的本站域名            |
| `LPMM_SITE_CA`                       | 必填，签发本站 API 证书的 CA 文件路径。API 证书 SAN 须覆盖上游域名或 IP           |
| `LPMM_SITE_LISTEN`、`LPMM_SITE_PORT` | 本机监听 IP 和端口。默认 `127.0.0.1`，平台 `5173`，运营 `5174`，钱包 `5175`       |
| `LPMM_SITE_ORIGIN`                   | 浏览器访问本站的 HTTPS 源。默认 `https://<站点>.localhost:<端口>`，随监听端口调整 |
| `LPMM_SITE_API`                      | 对应 Go API 的 HTTPS 源。默认 `https://127.0.0.1:8080`、`8081`，钱包为 `8082`     |
| `LPMM_SITE_ENVIRONMENT`              | 只影响钱包的合成资料提示。默认 `sandbox`，可设 `production`，其他值拒绝启动       |

分机运行时同时显式设置 `LPMM_SITE_ORIGIN` 和 `LPMM_SITE_API`，均不含路径、尾斜杠或凭据。Go API 配置的浏览器来源须等于本站 `LPMM_SITE_ORIGIN`。HTTPS 使用 TLS 1.3，浏览器需信任本站证书。服务启动校验包内站点标识和静态资源摘要。API 不可达或证书验证失败时，`/app` 仍可加载，但接口返回 502，代理不会自动重发或跟随重定向。证书或资源更新后重启对应站点。

## 开发服务器

在 `web/` 使用 Node.js 26.15.0 和 pnpm 12.29.0。先验证版本，再按锁文件安装。下面三条开发命令可在不同终端分别运行，监听本机 5173、5174 和 5175。前端开发服务器不会自动绑定业务后端。

```sh
node --version
pnpm --version
pnpm install --frozen-lockfile --strict-peer-dependencies
pnpm run check
pnpm run dev:platform
pnpm run dev:ops
pnpm run dev:wallet
```

`pnpm run check` 依次校验工具版本、Biome、模块边界、类型、单测覆盖、失败反例、生产打包、独立站点测试和演示打包。三份静态资源分别位于 `apps/platform/dist`、`apps/ops/dist` 和 `apps/wallet/dist`，带有独立 HTTPS 服务的交付包位于 `artifacts/sites`。禁止将运营资源复制到交易站点。`pnpm run test:product` 在构建后扫描产物文字，发现其他站点的源码文字或接口前缀即失败。每个构建的模块、制品摘要和 gzip 字节数记录在 `artifacts/build`。先执行 `pnpm run build` 后可单独执行 `pnpm run test:site`，用 OpenSSL 临时证书和随机本机端口验证单站部署、跨站拒绝及上游故障。服务代码四项覆盖报告位于 `artifacts/unit/site`。

## 线下评审和本地联调

`pnpm run build` 只生成正式包，`pnpm run build:demo` 独立生成离线演示包 `artifacts/demo-platform`、`artifacts/demo-ops` 和 `artifacts/demo-wallet`。质量命令分别构建两类包并检查模块归属。演示产物只供开发与离线评审，禁止发布。仅演示入口提供样例切换器，所有状态只保存在当前本地样例中。可用 `pnpm run dev:demo-platform` 和 `pnpm run dev:demo-ops` 预览，与正式开发服务器端口互斥。钱包用 `pnpm run dev:demo-wallet`，以 `/app?case=` 选择 `unverified`、`onboarding`、`recovery`、`suspended`、`offline` 或 `active`，缺省为未登录。

联调时先构建正式包，再运行 `pnpm run serve:platform` 与 `pnpm run serve:ops`，钱包为 `pnpm run serve:wallet`（5175）。本地端口分别为 `https://platform.localhost:5173/app` 和 `https://ops.localhost:5174/app`。只允许 HTTPS 回环上游，保留原 Host 和 Origin 并验证证书。两个前端站点使用不同主机名，后端须允许对应的精确来源和主机名。浏览器需信任本地联调 CA。

| 本机环境变量                                           | 用途                                                                                                     |
| ------------------------------------------------------ | -------------------------------------------------------------------------------------------------------- |
| `LPMM_PLATFORM_API`、`LPMM_OPS_API`、`LPMM_WALLET_API` | 对应平台 `/v1/`、运营 `/ops/v1/` 和钱包 `/wallet/v1/`，格式为 `https://127.0.0.1:端口`，也接受 IPv6 回环 |
| `LPMM_LOCAL_CERT`、`LPMM_LOCAL_KEY`                    | 浏览器入口证书和私钥文件路径，证书 SAN 覆盖所用的本地主机名                                              |
| `LPMM_LOCAL_CA`                                        | 验证后端 HTTPS 的 CA 文件路径，上游证书 SAN 覆盖目标 IP                                                  |

`pnpm run test:loopback` 使用 OpenSSL 生成临时证书，验证三个正式入口的 HTTPS 转发、Host 限制与跨入口隔离，结束后删除临时材料。需先构建正式包并释放 5173、5174、5175 端口。这个测试仅启动独立的本机测试服务，无需登录凭据或后端交易接口。禁止把证书、私钥、账号或环境文件提交到仓库。

## 复验生产构建

浏览器测试使用本机 4173、4174 演示端口、4175、4176 正式包预览端口，以及钱包的 4177（演示）与 4178（正式包），运行前完成 `pnpm run check`。Linux CI 安装锁定的无头浏览器。macOS 使用同版本完整 Chromium，以避免部分无头环境没有绘制帧。若本地另外检查已安装的 Chrome，显式执行 `LPMM_CHROME=1 pnpm run e2e` 并记录实际浏览器版本。

```sh
# Linux
pnpm exec playwright install --with-deps --only-shell chromium
# macOS
pnpm exec playwright install --no-shell chromium
# 执行适用于当前平台的安装命令后
pnpm run e2e
```

在每个入口检查 360、390、768、1024、1280、1440 像素宽度和键盘流程，阻断跨站请求，正式入口只连接浏览器测试拦截器。390 和 1280 像素另存截图并执行 axe 检查。报告位于 `artifacts/browser`，自动检查不代替人工读屏、身份和真实接口联调。

## 质量与诊断

- `pnpm run typecheck` 先检查业务源码，再全量检查声明、测试和工程配置。TS 7.0.2 与 Ant Design 6.7.3 的 6 条上游声明诊断按[版本基线 §5](../docs/engineering/01-技术栈与版本基线.md)逐字比对 `scripts/known-antd-diagnostics.txt`，实际原文在 `artifacts/tsc-full.txt`。新增、消失或变化均失败。前端负责人在每次依赖升级和 G1 复估时复核。禁止将业务声明加入该清单。
- `pnpm run unit` 先在应用和包中清点手写文件并生成摘要，清空旧报告后运行 Vitest。覆盖包含入口、所有组件与逻辑。按原始命中数复算每个文件、包和全仓四项覆盖指标。报告位于 `artifacts/unit/web`，分母见 `artifacts/unit/verified.json`。零分支文件按实际分母 0 登记。
- `pnpm run test:guards` 在临时副本注入未导入文件、未命中分支、反向依赖、循环、额外生成代码和伪造计数，另验正式包与样例混用、联调上游越界，确认失败后清理。
- 生产代码放在各包 `src`。测试、纯声明、第三方依赖、CSS、HTML 和编译产物单独验证。T03 接入 Protobuf-ES 时，纯生成物限于 `packages/contracts/gen/**/*_pb.ts`。协议负责人复核 `packages/contracts/generation.json`，键为相对该包目录的路径，值为文件 SHA-256 小写十六进制。每次变更另从 IDL 重建并逐字比对。手写映射放在同包 `src`，纳入单测。
