# LP-MM 两个 Web 入口

平台与内网运营分别构建、发布和校验会话。两个正式站点都从 `/app` 进入，必须通过同源会话校验。未登录时输入账号、密码和六位动态口令。服务端决定角色、授权范围和可用账户。URL 参数无法切换角色。会话过期、撤权、回执损坏或网络失败时停止当前操作，禁止自动切换模拟数据。

## 运行

在 `web/` 使用 Node.js 26.15.0 和 pnpm 12.29.0。先验证版本，再按锁文件安装。下面两条开发命令可在不同终端分别运行，监听本机 5173 和 5174。前端开发服务器不会自动绑定业务后端。

```sh
node --version
pnpm --version
pnpm install --frozen-lockfile --strict-peer-dependencies
pnpm run check
pnpm run dev:platform
pnpm run dev:ops
```

`pnpm run check` 依次校验工具版本、Biome、模块边界、类型、单测覆盖、失败反例和生产打包。两份产物分别位于 `apps/platform/dist` 和 `apps/ops/dist`，分别部署于独立站点根路径。禁止将运营资源复制到交易站点。每个构建的模块、制品摘要和 gzip 字节数记录在 `artifacts/build`。

## 线下评审和本地联调

`pnpm run build` 只生成正式包，`pnpm run build:demo` 独立生成离线演示包 `artifacts/demo-platform` 和 `artifacts/demo-ops`。质量命令分别构建两套包并检查模块归属。演示产物只供开发与离线评审，禁止发布。仅演示入口提供样例切换器，所有状态只保存在当前本地样例中。可用 `pnpm run dev:demo-platform` 和 `pnpm run dev:demo-ops` 预览，与正式开发服务器端口互斥。

联调时先构建正式包，再运行 `pnpm run serve:platform` 与 `pnpm run serve:ops`。本地端口分别为 `https://platform.localhost:5173/app` 和 `https://ops.localhost:5174/app`。只允许 HTTPS 回环上游，保留原 Host 和 Origin 并验证证书。两个前端站点使用不同主机名，后端须允许对应的精确来源和主机名。浏览器需信任本地联调 CA。

| 本机环境变量                        | 用途                                                                                 |
| ----------------------------------- | ------------------------------------------------------------------------------------ |
| `LPMM_PLATFORM_API`、`LPMM_OPS_API` | 对应平台 `/v1/` 和运营 `/ops/v1/`，格式为 `https://127.0.0.1:端口`，也接受 IPv6 回环 |
| `LPMM_LOCAL_CERT`、`LPMM_LOCAL_KEY` | 浏览器入口证书和私钥文件路径，证书 SAN 覆盖两个本地主机名                            |
| `LPMM_LOCAL_CA`                     | 验证后端 HTTPS 的 CA 文件路径，上游证书 SAN 覆盖目标 IP                              |

`pnpm run test:loopback` 使用 OpenSSL 生成临时证书，验证两个正式入口的 HTTPS 转发、Host 限制与跨入口隔离，结束后删除临时材料。需先构建正式包并释放 5173、5174 端口。这个测试仅启动独立的本机测试服务，无需登录凭据或后端交易接口。禁止把证书、私钥、账号或环境文件提交到仓库。

## 复验生产构建

浏览器测试使用本机 4173、4174 演示端口与 4175、4176 正式包预览端口，运行前完成 `pnpm run check`。Linux CI 安装锁定的无头浏览器。macOS 使用同版本完整 Chromium，以避免部分无头环境没有绘制帧。若本地另外检查已安装的 Chrome，显式执行 `LPMM_CHROME=1 pnpm run e2e` 并记录实际浏览器版本。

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
