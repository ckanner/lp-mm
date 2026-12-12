# WebSocket 与前端选型

**2026-12-12 · V1.2 工程补充**　[版本基线](01-技术栈与版本基线.md) · [后端接口](02-后端模块与接口.md) · [前端交互](03-前端与UI设计.md) · [任务](../MASTER.md)

| 问题 | 当前决策 | 何时复核 |
|---|---|---|
| Hertz 能否承载 WebSocket | 可以。机构接入用 Hertz HTTP Adaptor + Gorilla。首发只由 Go 主动接交易所行情 | T08 验证行情，T50 确认机构协议 |
| 是否换 Next.js | 两个登录后使用的 Web 应用继续用 React + Vite 静态发布，Go 统一鉴权和交易 | 有独立的公开内容、服务端渲染或服务端聚合需求时再评估 |
| 是否换 shadcn/ui | 保留一套 Ant Design 基础控件。交易台单独做小型价格梯，运营加载完整表单和列表。保留 shadcn/ui 作为备选 | T02 复核严格类型，T29 对比真实首屏和运营工作量 |

## 1. 同是 WebSocket，先看谁发起连接

[CloudWeGo 迁移指南](https://www.cloudwego.io/zh/docs/hertz/tutorials/third-party/protocol/websocket/)已将 [hertz-contrib/websocket](https://github.com/hertz-contrib/websocket) 标为弃用。新的接入方式复用 Hertz 路由和 [HTTP Adaptor](https://www.cloudwego.io/zh/docs/hertz/tutorials/basic-feature/http-adaptor/)，由 [Gorilla WebSocket](https://pkg.go.dev/github.com/gorilla/websocket@v1.5.3) 完成升级、读写和关闭。首发与二期可共用这一套协议实现。

| 连接方向 | 实施路径 | 交易边界 |
|---|---|---|
| G1 · Go → 交易所 | 场所适配器用 `websocket.Dialer.DialContext` 拨出 WSS，读取获准币对的有限档完整快照 | 版本、时效和来源校验后入主库。断流、会话切换或写入失败，停用相应源。交易、查单走各自的 REST 通道 |
| G1 · 自有网页 → Go | Hertz HTTP/JSON 获取报价、提交指令、查询回执。对未决意图按原号有界轮询 | 对客锁定价与滚动参考盘独立。首发不要求浏览器直连场所或持续推价 |
| G4 · 机构 → Hertz，待确认 | T50 先问目标机构对 WebSocket、FIX 的要求。若选 WebSocket，在已有监听器挂载经授权的升级路由 | 建议首版用于状态通知。交易命令仍走受理服务，按已认证主体和原号查证。客户可直接成交的流式报价另由 T57 评审 |
| G5 · 场所流升级 | T54 分别处理增量深度与私有回报 | 增量按场所规则衔接快照和更新区间，丢失更新就重建。私有成交与主动查证共用成交去重和记账入口 |

外汇商的 FIX 会话按 C2 单独接入。机构选择 FIX 不会让客户复用外汇商会话。首发完整盘口允许版本向前跳跃，不能套用增量连续性判定。参见[币安盘口协议](https://developers.binance.com/docs/binance-spot-api-docs/web-socket-streams)。

**接口落点**　以下只展示调用关系。`serveEvents` 是经授权的标准 HTTP 处理器，在校验主体和来源后才调用 `websocket.Upgrader.Upgrade`。路由名为示意。

```go
// 出站，在场所适配器内传入带超时的上下文和已核验的场所地址。
conn, resp, err := dialer.DialContext(ctx, venueURL, headers)

// 入站，只有 T50 确认采用 WebSocket 后才注册到 Hertz。
h.GET("/v1/events", adaptor.HertzHandler(http.HandlerFunc(serveEvents)))
```

### 连接增加时如何保护交易

- **先限制单条连接。** 设握手和读写期限、消息长度上限、心跳及断线退避。每连接一个读取循环、一个串行写入者，持续读以处理控制帧。限制每个主体的连接、订阅和消息速率。参见 [Gorilla 并发约定](https://pkg.go.dev/github.com/gorilla/websocket#hdr-Concurrency)。
- **隔离慢端。** 推送和行情处理各用独立的有限队列。可替换的参考盘口按标的保留最新版本。订单状态通知遇积压时标记需要重同步或关闭连接，客户端按主体补查。禁止静默丢弃原始成交、把网络发送放进成交事务或用队列内容裁定额度。
- **连接不可延续旧权限。** 生产使用 WSS。浏览器校验精确来源与会话，机构程序按签约方式认证。每次订阅校验主体与资源，失效、撤权或切换主体时终止旧订阅。禁止在 URL、日志中携带凭证。见 [OWASP WebSocket 安全指南](https://cheatsheetseries.owasp.org/cheatsheets/WebSocket_Security_Cheat_Sheet.html)。
- **先量后拆。** 分开记录活跃连接、消息年龄、队列深度、丢弃的参考快照、慢端断开、重同步时间、主库延迟及下单和熔断耗时。按 C4 注入慢读、断流和集中重连。若推送影响交易与停发时限，先收紧配额、隔离资源，再独立部署推送进程。权威订单与持仓写入口保持唯一。

**已验证范围**　macOS arm64、Go 1.27.5、Hertz 0.10.6、Gorilla 1.5.3。通过 `go mod verify`，在回环地址启动真实 Hertz 监听器并用 Gorilla 客户端连接。`go test -race -count=3` 连跑三轮。每轮分别验证订阅后读取字符串价格 `"70090.00"` 并正常关闭、缺模拟角色返回 403、来源不符返回 403、下单消息以 1008 关闭、关闭后可重新拨号。这里的模拟角色只用于测试。尚未验证真实身份、TLS、网关、场所协议、断点续传和容量。

## 2. 哪种 UI 最适合这个项目

[Next.js](https://nextjs.org/docs/app/getting-started/server-and-client-components) 解决路由、渲染和服务端集成，也支持[静态导出](https://nextjs.org/docs/app/guides/static-exports)。[shadcn/ui](https://ui.shadcn.com/docs) 分发可修改的组件源码，支持 [Vite](https://ui.shadcn.com/docs/installation/vite)。另一个名称相近的 [NextUI 已改名 HeroUI](https://v2.heroui.com/blog/introducing-heroui)。选择 UI 控件与决定是否增加服务端渲染可以分别进行。

首发的交易和运营页面都要求登录。价格、额度、回执和权限必须来自 Go。频繁输入、确认、查证、键盘操作都在浏览器完成。现有两个静态入口满足交付方式。引入另一套服务端会话、数据加载和缓存规则会增加验证面。

| 场景 | Ant Design | shadcn/ui | 本项目取舍 |
|---|---|---|---|
| 交易价格梯与确认 | 主题、输入、按钮、弹窗可直接复用。通用表格功能超过 1～5 档所需 | 源码可逐行调整，样式和结构自由，小样更轻 | 保留基础控件。价格梯用带表头的原生表格，档位按钮、金额、焦点、失效和回执由交易组件控制 |
| 内网配置与核查 | [Form](https://ant.design/components/form/) 和 [Table](https://ant.design/components/table/) 覆盖联动校验、筛选、排序和固定列等通用需求 | [数据表指南](https://ui.shadcn.com/docs/components/radix/data-table)通过组合表格与 TanStack Table 支持复杂行为，需要团队维护组合代码 | 两人优先用现有能力。配置、分页、权限、审计和核销仍须按业务测试 |
| 维护与质量 | 大部分通用实现由上游维护。本次存在第三方声明兼容问题 | 控件一旦复制进产品并由团队维护，需自行跟踪上游、无障碍与依赖变化 | 用一组[主题变量](https://ant.design/docs/react/customize-theme/)和一致的交互契约。自有组件和引入后自行维护的源码都要求 100% 单测 |

### 同一张买入确认单的三版实测

三个独立构建入口共用同一份 React 状态、三档报价、整数金额算法、输入校验和同步防连点逻辑。只替换展示层。表内为生产构建各 JS 和 CSS 文件分别用 gzip 级别 9 压缩后按类求和，单位 KiB，包含 React。Ant Design 的部分样式随 JS 交付。

| 版本 | JS | CSS | 全量 TypeScript 检查 | 交互断言 |
|---|---:|---:|---|---:|
| Ant Design 输入、按钮、弹窗、主题 + 通用 Table | 267.6 | 0.35 | 6 条第三方声明错误 | 48/48 |
| **Ant Design 同一组控件 + 原生三档表格** | **159.3** | **0.35** | **同样 6 条** | **48/48** |
| shadcn/ui 的 Input、Button、Dialog、Table | 92.4 | 5.09 | 0 条 | 48/48 |

替换通用 Table 节省约 108.3 KiB JS。shadcn/ui 小样在专用表格方案基础上再少约 66.9 KiB JS。这次未装复杂数据表、路由、身份、查询和完整业务模块，未测运营表单的研发成本。结果只适用于这张票据，不能推出产品首屏、交易延迟或整体开发效率。

**复核方法与边界**

1. 固定 Node 26.15.0、pnpm 12.29.0、Vite 8.4.2、React 19.3.1、TypeScript 7.0.2。Ant Design 6.7.3。备选从 shadcn/ui 的 `new-york-v4` 注册表取 [Button](https://ui.shadcn.com/r/styles/new-york-v4/button.json)、[Input](https://ui.shadcn.com/r/styles/new-york-v4/input.json)、[Dialog](https://ui.shadcn.com/r/styles/new-york-v4/dialog.json)、[Table](https://ui.shadcn.com/r/styles/new-york-v4/table.json)，适配本地导入路径，使用 Radix UI 1.8.4 和 Tailwind CSS 4.3.5。未运行 Next.js 或 HeroUI。
2. 同一临时锁文件按严格同行依赖离线重装，重建后三版压缩字节数和诊断数一致。开启 `strict`、`noUncheckedIndexedAccess` 和 `exactOptionalPropertyTypes`。手写代码检查通过，全量作业仍暴露 `@rc-component/cascader`、`image`、`menu` 的诊断。按[版本基线 §5](01-技术栈与版本基线.md)逐条处理，构建完成不代表类型门禁通过。
3. 本地 Chrome 158，用 Playwright 在 390 和 1360 px 宽各检 24 项。验证三档、无横向溢出、0.10 BTC 应付 7,009.00 USDT、六类无效输入及禁用、五组档位边界、回车打开、Esc 取消、双击后模拟提交计数为 1。三版合计 144 项通过。无真实下单、认证、人工读屏或正式覆盖率证据。
4. 以上为一次选型实验，临时样例与产品工程分离。T02 和 T29 以仓库锁文件、注册表源码摘要、同一构建及测量脚本、接口夹具、浏览器记录和原始诊断重新取证。现有 [desk.html](ui/desk.html) 用于业务评审，独立于这三版小样。

### 何时重新选型

T29 用真实的客户报价确认、交易员价格梯和运营配置表各测一条完整路径。按入口统计首屏全部必需 JS，包含同步依赖及首屏立即请求的异步块，按资源去重。建议目标为 gzip ≤350 KiB，点击后本地反馈 P95 ≤100 毫秒，待 C4 确认。分包后再检，不能把必需模块改为立即异步加载来规避预算。

若类型诊断无法按 T02 收敛、首屏或反馈超预算、或甲方要求的交互难以通过主题与基础控件实现，才扩大 shadcn/ui 对照。对两组实现使用相同的 X10、X11、键盘与读屏检查、单测分母和运营任务。记录实现工时、回归用例数、升级差异及剩余问题，再决定是否替换。默认不长期并行维护两套控件体系。

## 3. 如何让模型参与前端开发

- 把已核定的金额与报价样例、角色权限、正常及异常状态、设计变量和键盘行为交给模型。让它先写可验证的组件示例和反例，再实现视图。业务裁决留在可测试的领域代码中。
- [Ant Design MCP](https://ant.design/docs/react/mcp/) 和 [shadcn MCP](https://ui.shadcn.com/docs/mcp) 都能辅助检索组件资料。需要时在开发环境启用，核对资料与锁定版本。引入外部源码前先看 [CLI 的预览和差异](https://ui.shadcn.com/docs/cli)，核对来源、许可、依赖和写入范围。
- 只提供虚构或脱敏数据，禁止向外部工具提交客户资料、真实订单或密钥。模型生成的金额处理、权限和提交逻辑执行同样的审查、反例和浏览器验证。模型不参与线上定价、额度判定、下单和记账。
