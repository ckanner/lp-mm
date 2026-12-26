# Octoport 钱包客户端与 LP-MM 融合设计方案

**V2.1（独立复核定稿）　·　2026-12-19　·　第一性原理架构与实施基线**　｜　[原始 Octo 说明](../../assets/Octo产品说明文档20261217.docx)　[原 LP-MM 技术方案](../02-系统技术方案.md)　[运营后台实施方案](./07-运营后台实施方案.md)　[融合任务与里程碑](./09-Octoport任务拆解与里程碑.md)

> **独立复核说明**：本稿已结合 2026-12-19 独立代码级架构评审结论，逐项修正了 `CUSTODY` 全链路兼容、钱包与机构账户归属隔离、`WALLET` 风险事实接入 `position_lots`、模式 B 可执行市场、退汇/异币 Gas/部分成功/退汇后补账分录、四级提现幂等与崩溃恢复、四层自动放行锁序、报价切换与库存并发、`00016` 对账边界、三层充值身份、端口零 `net` 依赖及原始 PRD 字段矩阵等 **10 项 P0、12 项 P1、4 项 P2** 问题，作为 `M0` 编码前定稿基线。

**本文把「Octoport 双币种合规钱包（个人/企业自助开户、三段 KYC、真实电汇/链上充提、一键兑换）」与现有「LP-MM 机构做市报价、自动对冲、复式总账与内网运营后台」融合为同一套系统。** 既有 LP-MM 58 项本地技术复核成果、36 个数据库迁移及 100% 单测门禁全部保留作为资金与流动性底座；两者共享账务与风险基础，但分别建立严格的资金事实、执行授权、恢复与对账边界。

---

## 1. 第一性原理与系统边界

从金融系统本质出发，无论是个人/企业钱包充提兑换，还是机构 OTC 询价做市，底层的数学与风险问题都可以还原为 **5 条不可妥协的公理**：

| 公理 | 不可违反的不变量 | 工程落点 |
|---|---|---|
| **A1 · 账本唯一事实源与业务归属隔离** | 任何余额变化只能经由逐币种借贷配平的复式凭证提交，严禁直接修改余额列；钱包托管负债子账在数据库层禁止透支；**钱包业务与机构 OTC 业务在账本维度严格隔离，永不隐式净抵** | 复用 `00001_facts.sql`、`00004_ledger.sql` 触发器；以强类型 `CHECK` 约束托管子账 `balance <= 0`；全部 OTC 开户/交收/净额/导出查询显式限定业务归属 |
| **A2 · 五态资金与三层外部身份隔离** | 严禁混淆「客户可用余额」「客户提现冻结」「合规隔离挂账」「平台自有库存」「外部在途资金」五类资金状态；Webhook 投递、外部资金明细与内部入账凭证三层身份独立去重 | 客户未过审无余额账户；提现先冻结再出款；非同名电汇与 KYT 高风险充币只进合规隔离挂账；迟到银行撤回/链上回滚走独立冻结与追偿流程，禁借负余额绕过 |
| **A3 · 事务与外部发送分离（最多一次授权发送）** | 所有动真钱的外部调用（电汇出款、链上打币、异常退回、交易所对冲）一律在数据库提交后于事务外以唯一发送权最多发一次；超时/未知绝不自动退款、绝不换号重发 | 提现建立四级身份（`client_withdrawal_id` / `withdrawal_id` / `payout_id` / `provider_event_id`）；同步响应、回调与查证共用带版本条件的事实归并器；仅凭权威终态核销或退回 |
| **A4 · 单一风险源与显式可执行市场** | 钱包兑换与机构 OTC 共享同一套风险投影与一键熔断底线，但**禁止绕过风险事件直接写 `position_lots`**，也**禁止在无真实可执行市场时把锚定路径当成自动对冲** | 扩展 `risk_events(kind='WALLET') → risk_legs → position_heads → project_position_lots()`；模式 B 必须绑定真实或测试网可执行 `USD/USDT` 市场（模拟市场仅限测试）且禁止静默降级为模式 A |
| **A5 · 攻击面物理隔离与默认安全关闭** | 面向公网的自助钱包客户端、机构/交易员平台、内网运营后台三端显式枚举、独立构建、独立监听与会话域；未知服务面拒绝启动；公网不注册内网路由与默认关闭的机构路由 | 显式三端枚举（`Wallet` / `Platform` / `Operations`）；首期生产默认仅公网暴露 `wallet`、`ops` 仅内网、`platform` 与机构授信开关默认关闭；零售认证表与内部特权表物理分离 |

### 1.1 口径分层：已确认规则、工程最佳实践与待确认项

| 分类 | 内容 | 依据与变更条件 |
|---|---|---|
| **已确认规则** | 1. 两个 PRD 合并；经 George 拍板，**首期对外先推「Octoport 钱包 + 底层账本/兑换闭环 + 一个对外用户前端（`web/apps/wallet` 网页版）」+ 内网运营后台（`web/apps/ops`）**；原有**机构价格梯、深度下单与授信/预存模块全部按特性开关并行保留**（默认对公网关闭、随时可按开关启用，回归常绿）<br>2. 品牌暂定 `Octoport`（双端共享配置源；旧品牌清理仅限生产源码、邮件模板与发布产物，保留 `assets/` 原始稿与历史归档）<br>3. 提现采用「小额自动、大额人工」，大小额度后台可配置<br>4. 站内转账一期不做，移入后续扩展<br>5. 兑换定价与对冲「两种模式都做」（固定/锚定库存模式 + 实时行情自动对冲模式），可按币对配置切换<br>6. KYC 服务商、Virtual Account Provider、Cobo 尚未定稿，先按抽象端口 + 本地模拟器跑通全链路 | 2026-12-19 委托方与 George 确认 |
| **工程最佳实践（默认设计）** | 1. 首期聚焦 `USD`（2 位小数，美国 ABA Routing / 非美国 SWIFT）+ `USDT`（现金输入 6 位小数，ERC20 / TRC20 / SOL），底层全配置化支持后续扩 `USDC` 及 `PKR/INR/VND` 等法币<br>2. 提现强校验「资金密码 + TOTP 2FA」，高危安全变更触发 24h 提现冷静期；登录对外采用统一错误提示（内部审计保留精确原因）<br>3. 小额自动放行采用 4 层联合防线（单笔上限 ∧ 单客 24h 滑动自动累计上限 ∧ 全局 1h/24h 自动熔断池 ∧ 收款白名单非首笔且无冷静期与合规硬阻断）<br>4. 提现费用默认前台内扣并明示三栏（申请额 / 费用 / 预计到账），后端账本严格拆分为客户本金、平台费收、实际通道成本（含异币种 Gas）独立科目<br>5. 非同名电汇与 KYT 高风险充币默认隔离挂账，人工核查原路退回或特批释放（二者互斥）<br>6. 首期客户端支持中英双语（`zh-CN` / `en-US`）与桌面/375px 移动端响应式布局，包含断线/超时查单与多标签页恢复体验 | 金融托管最佳实践，参数均配置化，上线前由业务与合规签认 |
| **待确认项（P1～P6 及既有 C/D 项）** | 三家外部服务商最终厂家与 API/字段契约（`P1`～`P3`）、生产四层自动阈值/费率/退汇费用承担口径/真实 USD-USDT 对冲市场（`P4`）、异常入金合规 SOP/中间行条款/品牌域名（`P5`）、云端三端基础设施与放行（`P6`），以及 M5 实盘放行须衔接既有 `T42`、`C3`、`D1～D5` | 详见 [甲方确认清单 §7](../01-甲方资料与确认清单.md#7-octoport-融合新增待确认项厂商与参数) |

---

## 2. 融合全局架构与现有模块复用矩阵

```mermaid
flowchart TB
    subgraph Clients["前店三端（显式三面枚举：首期公网仅开放 wallet；ops 仅内网；platform 开关保留）"]
        W["web/apps/wallet\nOctoport 唯一对外用户前端（首期必开）\n注册/KYC/双币充提/一键兑换/中英双语"]
        P["web/apps/platform\n机构 OTC 与交易员工作台（特性开关并行保留）\n深度下单/价格梯/改价/授信/熔断"]
        O["web/apps/ops\n内网运营后台（公网不可达）\n原七组 + KYC初审 + 提现审批/阈值 + 异常挂账"]
    end

    subgraph API["Go / CloudWeGo Hertz 单体服务（独立监听与白名单路由，未知面拒启）"]
        WAPI["/wallet/v1/* + 独立附件上传端点\n钱包认证/KYC/余额/充提/兑换/流水"]
        PAPI["/v1/*（受 LPMM_ENABLE_OTC_DESK 控制）\n原机构报价/订单/交易员接口"]
        OAPI["/ops/v1/*（仅内网监听）\n原运营接口 + KYC审核/提现审批/挂账处置/阈值"]
        WH["/webhooks/v1/{kyc,va,cobo}\n独立验签 + 持久化收件箱"]
    end

    subgraph Core["统一领域与用例内核（Go，零框架/零 net 依赖）"]
        WAUTH["walletauth\n独立零售认证/资金密/TOTP/冷静期"]
        KYC["kyc\n完整字段矩阵/三段状态机/分步开户恢复"]
        FUND["walletfund\n三层入金身份/4层统一锁序提现/事实归并出款"]
        EXCH["convert → 桥接 pricing/risk\n模式A锚定库存 + 模式B可执行市场对冲"]
        LEDGER["ledger\n统一复式子账 + CUSTODY全链兼容 + OTC/WALLET隔离"]
        HEDGE["hedge + risk_events(WALLET) → position_lots\n统一净敞口/反向抵消/自动对冲/熔断"]
        RECON["recon\n原RECON-01~09兼容 + 独立钱包对账批次W1~W3"]
    end

    subgraph Storage["持久化与加密隔离存储"]
        PG[("PostgreSQL 19 主库\n原 00001～00036 + 新增 00037～00043")]
        OBJ[("加密隔离对象存储（localdocstore / S3 KMS）\nKYC 扫描件：隔离检测 + 绑定版本 + 水印代理")]
    end

    subgraph Ports["外部通道抽象端口（纯领域 SignedPayload，无 net 依赖）"]
        PKYC["ports/kyc\nsimkyc → 第三方 KYC"]
        PVA["ports/fiatrail\nsimva → Virtual Account Provider"]
        PCOBO["ports/custody\nsimcobo → Cobo 托管"]
        PMAIL["ports/mail\nsimmail → 事务邮件"]
        PVENUE["ports/venue & ports/fx（已有）\nBinance / Bitstamp / Kraken / FIX + 模拟 USD/USDT"]
    end

    W --> WAPI
    P --> PAPI
    O --> OAPI

    WAPI --> WAUTH & KYC & FUND & EXCH
    PAPI --> EXCH & HEDGE
    OAPI --> KYC & FUND & RECON & HEDGE
    WH --> KYC & FUND

    EXCH --> LEDGER & HEDGE
    FUND --> LEDGER
    RECON --> LEDGER

    WAUTH & KYC & FUND & EXCH & LEDGER & HEDGE & RECON --> PG
    KYC --> OBJ

    WAUTH -.-> PMAIL
    KYC -.-> PKYC
    FUND -.-> PVA & PCOBO
    HEDGE -.-> PVENUE
    RECON -.-> PVA & PCOBO & PVENUE
```

### 2.1 现有 LP-MM 资产复用、兼容改造与新增映射

| 层次 | 现有可复用资产 | 必须同步改造的既有触点（评审 P0/P1 核查清单） | 融合新增包/资产 |
|---|---|---|---|
| **领域层 `backend/internal/domain/`** | `amount`、`catalog`、`pricing`、`orders`、`legs`、`risk`、`recon`、`address` | 1. `address/network.go` 扩展支持 `TRC20`（Base58Check）与 `SOL`（32B Base58）<br>2. `catalog`/`legs` 支持可执行 `USD/USDT` 市场路由定义（不破坏既有锚定零腿规则）<br>3. `risk` 接受 `WALLET` 来源风险腿与净仓投影 | `walletauth`、`kyc`（完整字段矩阵与状态机）、`payout`（4 层裁决与事实归并）、`convert`（双模式报价与脱锚保护） |
| **端口层 `backend/internal/ports/`** | `ports/venue`、`ports/fx` | 严守 `scripts/go_quality.py` 规则：`ports` 与 `app` **禁止导入 `net` / `net/http` / `os` / `database`** | `ports/kyc`、`ports/fiatrail`、`ports/custody`、`ports/mail`、`ports/docstore`（验签统一传纯领域 `SignedPayload`） |
| **存储与迁移 `backend/db/` & `adapters/postgres/`** | `00001`～`00036`、`Facts`、`TrialBalance`、`position_lots` 触发器 | 1. `ledger.go` `Account.valid()`、`books/model.go`、`ops_risk.sql`、`currency_exposures`、`00027_registry.sql`、`00030_policy_board.sql` 全链路支持 `CUSTODY` 与 `WALLET` 业务域隔离<br>2. `client_opening.sql`、`ops_movements.sql`、`00032_ops_ledger.sql`、`settlement.sql` 显式过滤业务归属，防止钱包与 OTC 互相污染<br>3. `infra_restart_test.go` 同步 `managedMigrationCount` 与全量升级/回退指纹<br>4. 不修改 `00016_recon.sql` 的 12 项定长数组约束，新建独立钱包对账批次表 | 迁移 `00037`～`00043` 与对应 sqlc 查询、钱包认证/KYC/充提/兑换/收件箱/对账适配器 |
| **运行与构建 `bootstrap` & `scripts/`** | `persistent.go`、`scripts/contracts.py`、`web/scripts/site-server.mjs`、`web/scripts/boundaries.mjs` | 1. `persistent.go` 扩展为显式三面枚举（`Platform` / `Operations` / `Wallet`），未知面拒启；加入 `LPMM_ENABLE_OTC_DESK` 与 `LPMM_ENABLE_INSTITUTION_CREDIT` 特性开关<br>2. `scripts/contracts.py` 扩展钱包契约生成与 `PUT`/`DELETE` 路由解析；附件上传走独立受控端点（不放大全站 Hertz body 上限）<br>3. `site-server.mjs` 与 `boundaries.mjs` 扩展三端代理与边界校验 | `adapters/{simkyc,simva,simcobo,simmail,localdocstore}`、钱包与 Webhook HTTP 处理器、OC 计划自动校验脚本 |
| **前端 `web/`** | `apps/platform`、`apps/ops`、`packages/{contracts,ui,session,trading,operations}` | `packages/contracts/src/books.ts` 同步 `CUSTODY` 与业务归属字段；`apps/ops` 按独立权限矩阵扩展 KYC、提现审批、挂账处置、阈值与对账页 | `apps/wallet`（Octoport 独立网页版）、`packages/wallet`（含双端共享品牌/i18n 配置消费） |

---

## 3. 复式子账扩展、全链路兼容与资金守恒模型

### 3.1 账户分类与业务归属隔离（解决 P0-01、P0-02、P1-03）

现有 `ledger_accounts` 采用 `D = +amount`、`C = -amount` 符号约定，`check_and_post_journal()` 强制逐币种配平，`guard_account_balances()` 禁止绕过凭证改余额。融合遵循三条硬约束：

1. **全链路扩展 `CUSTODY` 分类**：在 `00037` 迁移将 `ledger_accounts.category` 从 8 类扩至 9 类（新增 `'CUSTODY'`，核算 Cobo 链上热/冷托管池），并同步更新：
   - Go：`backend/internal/adapters/postgres/ledger.go`（`Account.valid()`）、`backend/internal/app/books/model.go`、`backend/internal/app/registry/`、`backend/internal/app/policyboard/`；
   - SQL：`currency_exposures`（`00008_risk.sql` 视图升级）、`backend/db/queries/ops_risk.sql`（纳入 `CUSTODY` 资产，使客户充值 100 USDT 时 `CUSTODY +100` 与 `CLIENT -100` 抵消后**经济净敞口恒为 0**）；
   - TS：`web/packages/contracts/src/books.ts` 及运营账本展示与导出。
2. **钱包与机构 OTC 账户业务归属物理隔离**：
   - 在 `ledger_accounts`（或显式业务作用域约束与账户命名域）严格区分 `business_scope IN ('OTC', 'WALLET')`（老数据迁移全部为 `'OTC'`，钱包账户键一律以 `wallet:` 开头，新增钱包客户账户归属 `'WALLET'`，并使同一企业同时拥有法律主体 ID `legal_party_id` 与相互独立的业务账户标识 `otc_institution_id`、`wallet_account_id`）；
   - **全部既有机构查询**（`client_opening.sql` `ClientOpeningState`、`ops_movements.sql` `MovementAccounts`、`00032_ops_ledger.sql` `ops_book_customers`、`settlement.sql`、账龄与导出）显式限定 `business_scope = 'OTC'`，**彻底杜绝同一企业 OTC 应收 `+100 USD` 与钱包可用 `-100 USD` 被误净抵成 `0 USD` 或导致开户不兼容**；
   - 禁止通过机构资金登记/冲正入口操作钱包资金，也不允许隐式跨业务抵扣。
3. **托管负债子账非透支守卫（`CHECK` + 统一预锁）**：
   - 对 `category = 'CLIENT' AND subaccount IN ('wallet_available', 'wallet_withdraw_frozen', 'wallet_compliance_hold')` 直接施加数据库级表约束 `CHECK (balance <= 0)`（会计上贷方余额不可转正），保留原有 `LP002` / `LP003` / `LP004` / `LP005` / `LP007` 语义并区分「余额透支（新错误码 `LP011`）」与「直接改余额（`LP003`）」；
   - 钱包与机构混记、非 `WALLET_` 事件触达钱包账户、交易策略引用钱包账户均报新错误码 `LP012`。冲正按原凭证的事件判断。编号登记见 [OC02 交付记录](../delivery/OC02.md#错误码)；
   - 同一事务内多张凭证按 `account_key, currency` 升序预锁 `ledger_accounts`，锁级别为 `FOR NO KEY UPDATE`，与入账触发器一致，消除延迟凭证提交时的跨账户锁死锁；非空账本拒绝 `Down` 破坏性回退（`LP007`）。

| category | business_scope | owner_key | subaccount | 正常方向 | 约束与用途 |
|---|---|---|---|---|---|
| `CLIENT` | `WALLET` | `<wallet_account_id>` | `wallet_available` | 贷方（`balance <= 0`） | 客户可用余额（对外显示 `-balance`），`CHECK (balance <= 0)` |
| `CLIENT` | `WALLET` | `<wallet_account_id>` | `wallet_withdraw_frozen` | 贷方（`balance <= 0`） | 客户提现冻结余额，`CHECK (balance <= 0)` |
| `CLIENT` | `WALLET` | `<wallet_account_id>` 或 `unmatched` | `wallet_compliance_hold` | 贷方（`balance <= 0`） | 非同名电汇 / KYT 高风险隔离挂账，`CHECK (balance <= 0)` |
| `BANK` | `WALLET` | `<provider_account>`（与外部明细、付款所记的渠道账户一致） | `va_pool` | 借方（`balance >= 0`） | VA Provider 法币托管池（独立于机构手工银行户，不污染 `RECON-09`） |
| `CUSTODY` | `WALLET` | `<provider_account>`（同上） | `hot_vault:<chain>` / `cold_vault:<chain>` | 借方（`balance >= 0`） | Cobo 分链分库位链上托管资产（含 `ETH`/`TRX`/`SOL` Gas 池）。充值与付款只走热库位，`<chain>` 须等于该笔的网络 |
| `TRADING` | `WALLET` | `<entity_id>` | `wallet_inventory` | 双向（独立追踪可交付库存上限） | 钱包兑换库存户（与机构 `TRADING` 户分列，不污染原 `RECON-05`） |
| `FEE` | `WALLET` | `<entity_id>` | `convert_fee_revenue` / `withdraw_fee_revenue` / `return_fee_recovery` | 贷方 | 兑换费、提现费与退汇收费收入 |
| `FEE` | `WALLET` | `<entity_id>` | `channel_cost_wire` / `channel_cost_gas` | 借方 | 实际支付给银行/Cobo 的电汇费与链上 Gas 成本。电汇只用前者，链上只用后者，累计不超过付款事实报告的成本 |

### 3.2 完整十类核心复式分录矩阵（修正 P0-05 并补齐全部边界分录）

每张凭证均逐币种严格满足 `sum(D) == sum(C)`，且与 `audit_events` 同事务提交：

| # | 场景 | `event_kind` | 借方 `D` | 贷方 `C` | 资金不变量与边界 |
|---|---|---|---|---|---|
| **1** | **合规充值上账**（同名 USD 电汇 / KYT 通过 USDT） | `WALLET_DEPOSIT` | `BANK:<va>:va_pool` 或 `CUSTODY:<cobo>:hot_vault:<chain>`（实到净额） | `CLIENT:<wid>:wallet_available`（实到净额） | 按外部资金明细键幂等去重；净敞口变化为 0 |
| **2a** | **异常入金隔离挂账**（非同名电汇 / KYT 高风险） | `WALLET_DEPOSIT_HOLD` | `BANK:<va>:va_pool` 或 `CUSTODY:<cobo>:hot_vault:<chain>` | `CLIENT:<wid或unmatched>:wallet_compliance_hold` | 绝不进入 `wallet_available`；写合规挂账队列 |
| **2b-1** | **异常入金原路退回（客户承担退汇费）**（例：挂账 100 USD，实退 98，银行扣平台 2） | `WALLET_HOLD_RETURN` | ① `CLIENT:wallet_compliance_hold` 100 USD<br>② `FEE:channel_cost_wire` 2 USD | ① `BANK:<va>:va_pool` 100 USD<br>② `FEE:return_fee_recovery` 2 USD | 银行实减 100、费用借方 2、收回贷方 2、挂账归零（102=102）；若按代扣代付净额核算（P4 确认）则借挂账 100 贷银行 100 并留 98+2 证据 |
| **2b-2** | **异常入金原路退回（平台承担退汇费）**（例：实退 100，银行另扣平台 2） | `WALLET_HOLD_RETURN` | ① `CLIENT:wallet_compliance_hold` 100 USD<br>② `FEE:channel_cost_wire` 2 USD | `BANK:<va>:va_pool` 102 USD | 支持部分退回：维护 `original_hold = returned + released + remaining_hold`，绝不拿整体 `Reverse()` 处理部分退回 |
| **2b-3** | **异常入金退回并收取退回费**（例：挂账 100 USD，实退 98，收费 2） | `WALLET_HOLD_RETURN` | `CLIENT:wallet_compliance_hold` 100 USD | ① `BANK:<va>:va_pool` 98 USD<br>② `FEE:return_fee_recovery` 2 USD | 实付 98 须等于付款事实，收费 2 单列；通道成本另按 2b-1 借贷 |
| **2c** | **合规挂账特批释放**（合规审核确认可入可用） | `WALLET_HOLD_RELEASE` | `CLIENT:<wid或unmatched>:wallet_compliance_hold` 100 USD | `CLIENT:<wid>:wallet_available` 100 USD | 与 `2b` 互斥（CAS 锁挂账行）；若原为 `unmatched` 须附认领审批凭据 |
| **2d** | **入金撤回冲正**（已入账后银行撤回或链上回滚） | `WALLET_DEPOSIT_REVERSAL` / `WALLET_HOLD_REVERSAL` | `CLIENT:<wid>:wallet_available` 或 `wallet_compliance_hold`（原额） | `BANK:<va>:va_pool` 或 `CUSTODY:<cobo>:hot_vault:<chain>`（原额） | 只能整笔冲正；余额不足时不记，单据保留原态并记待追偿，该账户停止提现 |
| **3** | **钱包一键兑换**（例：卖 200.00 USD 买 199.60 USDT，费 0.40 USDT） | `WALLET_CONVERT` | ① `CLIENT:<wid>:wallet_available` 200.00 USD<br>② `TRADING:wallet_inventory` 200.00 USDT | ① `TRADING:wallet_inventory` 200.00 USD<br>② `CLIENT:<wid>:wallet_available` 199.60 USDT<br>③ `FEE:convert_fee_revenue` 0.40 USDT | USD `200=200`、USDT `200=199.60+0.40`；同事务写 `risk_events(kind='WALLET')`（不建机构 `obligations`/`capacity_holds`） |
| **4a** | **提现提交冻结**（例：提现 1,000 USDT，内扣费 2，预计到账 998） | `WALLET_WITHDRAW_FREEZE` | `CLIENT:<wid>:wallet_available` 1,000 USDT | `CLIENT:<wid>:wallet_withdraw_frozen` 1,000 USDT | 仅冻结，不动外部资产池；受 `balance <= 0` 约束保护 |
| **4b-1** | **提现出款成功核销（同币通道成本）**（例：USD 电汇或同币扣费，实付 998，通道成本 0.8） | `WALLET_WITHDRAW_SETTLE` | ① `CLIENT:wallet_withdraw_frozen` 1,000<br>② `FEE:channel_cost_*` 0.8 | ① `BANK/CUSTODY` 998.8<br>② `FEE:withdraw_fee_revenue` 2.0 | 客户本金、费收、通道成本三科目独立核算 |
| **4b-2** | **提现出款成功核销（异币种链上 Gas）**（例：提 1,000 USDT，费 2 USDT，链上实耗 0.0004 ETH） | `WALLET_WITHDRAW_SETTLE` | ① `CLIENT:wallet_withdraw_frozen` 1,000 USDT<br>② `FEE:channel_cost_gas` 0.0004 ETH | ① `CUSTODY:hot_vault:ERC20` 998 USDT<br>② `FEE:withdraw_fee_revenue` 2 USDT<br>③ `CUSTODY:hot_vault:ERC20` 0.0004 ETH | **USDT 与 ETH 各自独立配平**；绝不将 ETH Gas 折算成 USDT 而漏记真实 ETH 资产减少；TRC20（TRX）/ SOL 同理 |
| **4b-3** | **提现部分出款成功**（例：冻结 1,000，外部仅确认已付 600） | `WALLET_WITHDRAW_PARTIAL` | 仅核销已确认的 600 及对应比例/分摊费用 | 对应 `BANK/CUSTODY` 与 `FEE` | 维护守恒 `original_frozen = settled + charged_fee + released + remaining_frozen`（`settled` 为付给收款方的金额、不含费用，`charged_fee` 为实收费用）；例中 600 之外未核销的部分保持冻结待查证 |
| **4c** | **提现拒绝或外部权威终态失败（确认未扣款）** | `WALLET_WITHDRAW_RELEASE` | `CLIENT:<wid>:wallet_withdraw_frozen`（剩余冻结额） | `CLIENT:<wid>:wallet_available`（剩余冻结额） | 超时/未知态禁止触发；迟到费用另行独立记账 |
| **4d** | **已成功出款后的银行退汇**（`COMPLETED` 后收到退汇通知，例：原付 998，退回 980，退汇扣费 18；每笔退汇在 `wallet_payout_bounces` 单独立账，凭证单号为退汇号） | `WALLET_PAYOUT_BOUNCE` | ① `BANK:<va>:va_pool` 980 USD<br>② `FEE:channel_cost_wire` 18 USD（或按承担方拆分） | `CLIENT:<wid>:wallet_compliance_hold`（或经审核进 `wallet_available`）998 USD | **只追加新凭证，保留原 `COMPLETED` 事实，严禁把 `COMPLETED` 改写成 `FAILED_REFUNDED`** |

### 3.3 独立钱包对账批次与原 RECON 兼容性（解决 P0-09）

- **不破坏既有 `00016_recon.sql` 约束**：`recon_runs.result.Checks` 固定 12 项（8 RECON + 4 SETTLE）保持不变；为钱包业务新建版本化 `wallet_recon_runs` 表并统一展示在运营对账看板中。
- **既有 RECON 兼容边界**：
  - `RECON-01`（持仓重建）：扩展读取 `risk_events(kind IN ('CLIENT','VENUE','WALLET'))` 与对应执行证据；
  - `RECON-05`（交易账户余额）：仅统计 `business_scope = 'OTC'` 的交易户，钱包 `TRADING:wallet_inventory` 在钱包对账批次独立核对；
  - `RECON-07`（定价与费用重建）：钱包兑换由 `wallet_convert_orders` 的锁定汇率、费率与锚定版本独立重建；
  - `RECON-09`（银行余额核对）：仅统计机构手工银行户，`BANK:<va>:va_pool` 归入 `RECON-W1`。
- **三项钱包专项零容差对账（禁止汇总掩盖同额反向差异）**：
  - **`RECON-W1`（VA Provider 法币池对账）**：同一业务截点与外部游标下，明确区分供应商「已过账余额 / 供应商侧冻结 / 在途出款」（严禁重复累加在途），按供应商账户 + 币种逐户核对账面与外部实测，并逐笔核对电汇流水；
  - **`RECON-W2`（Cobo 托管分链分库对账）**：按 `(provider_account, chain, asset, vault_type)` 四维逐项比对（例如 ERC20 热钱包与 TRC20 热钱包一正一负抵消为 0 时**必须分别报红**），并独立核对原生 Gas 币（ETH/TRX/SOL）余额；
  - **`RECON-W3`（三指标分离核验）**：独立输出 ① 钱包总账逐币借贷平衡、② 外部资产存在性（W1+W2）、③ **客户负债覆盖率**：客户总托管负债 `-sum(wallet_available + wallet_withdraw_frozen + wallet_compliance_hold)` 对比「经 W1/W2 验证的合格外部资产（`BANK:va_pool + CUSTODY:* + 已核对 CEX 可支配资产`）」，**绝不把未经外部资产背书的 `TRADING` 账面余额直接视为可交付现金**；超 SLA 未终态冻结单独立告警。

---

## 4. 核心状态机、并发锁序与故障恢复设计

### 4.1 钱包独立认证、安全与恢复闭环（解决 P1-04、PRD 冲突）

- **统一数据命名**：零售钱包认证独立建表 `wallet_users`、`wallet_email_tokens`（分 `VERIFY_EMAIL` / `RESET_PASSWORD` / `CHANGE_EMAIL` / `VERIFY_BENEFICIARY` 用途、一次性消费与失效策略）、`wallet_login_credentials`、`wallet_fund_passwords`、`wallet_totp_factors`（记录 `last_step` 严格防同一 30s 窗口重复消费）、`wallet_sessions`（带 `identity_revision`、独立 Cookie 域与 CSRF 防护）、`wallet_security_cooldowns`、`wallet_security_events`（只追加不可篡改）。
- **登录与错误口径**：对外统一返回「邮箱或密码错误」（防止邮箱枚举攻击，解决原 Octo 文档正文与原型图冲突），内部 `wallet_security_events` 精确记录失败原因、IP 与连续失败次数；触发阈值锁定并告警。
- **两处 PRD 冲突的处理**：注册不采用 PRD 的「邮箱已被占用」提示，无论邮箱是否存在都返回同一 `MailAccepted`，不直接换发会话，客户随后登录（OC04 起，待甲方确认，见[交付说明](../delivery/OC04.md#待裁定)）；登录与忘记密码同样不采用 PRD 的分别报错和「校验邮箱是否已注册」，一律统一答复以防枚举（登录为「邮箱或密码错误」，忘记密码无论邮箱是否存在都返回同一 `MailAccepted`）。
- **敏感操作与丢失恢复闭环**：

| 客户操作 | 登录态 | 登录密码 | 资金密码 | TOTP 2FA | 邮箱确认 | 附加风控与冷静期 |
|---|---|---|---|---|---|---|
| 注册 / 邮箱验证 / 登录 | 否 | 注册设/登录验 | — | 可选（推荐开启） | 注册必发（60s 重发冷却） | 连续失败锁定 + 限流；未验邮箱可登但阻断开户 |
| 忘记登录密码 | 否 | 重置新值 | — | — | 必验一次性邮件链接 | 吊销全部旧会话（`identity_revision+1`）+ **24h 提现冷静期** |
| 忘记资金密码 / 丢失 2FA 设备 | 是 | 必验 | 重置新值 | 丢失 2FA 走人工合规复核+活体/证件核验 | 必验 | 审核通过后吊销旧会话/旧因子 + **强制 24h 提现冷静期** |
| 修改登录密 / 资金密 / 换绑邮箱 | 是 | 必验 | 改资金密验旧值 | 已绑则必验 | 换邮箱必验新旧邮箱 | 旧邮件链接立即作废 + **24h 提现冷静期** |
| 新增收款银行或链上地址 | 是 | — | 必验 | 必验 | 必验 | 冷静期内拒绝；确认邮件绑定所填目标，写明由申请人填写的标签，以及完整链上地址或户名、银行与账号尾号（8 位及以上露四位，不足 8 位露两位）；仅支持新增与删除（禁直接编辑，删后保留历史引用）；新增标「未核验新目标」，删后再加不继承旧核验资格 |
| **发起 USD / USDT 提现** | 是 | — | **必验** | **必验（防重放）** | — | 未设资金密或未绑 2FA 拒绝；走 4 层统一锁序裁决 |
| 钱包一键兑换 | 是 | — | — | — | — | 15 秒服务端强校验 + 单笔上限 + 策略与熔断联动 |

### 4.2 KYC / KYB 三段串联、分步开户恢复与字段矩阵（解决 P1-01、P1-02、P1-05、§6）

```mermaid
stateDiagram-v2
    [*] --> UNSUBMITTED: 邮箱注册完成
    UNSUBMITTED --> PENDING_INTERNAL: 邮箱已验证并提交不可变申请版本vN
    PENDING_INTERNAL --> APPROVED_INTERNAL: 运营初审通过(CAS版锁)
    PENDING_INTERNAL --> REJECTED_INTERNAL: 运营初审拒绝(必填原因)

    APPROVED_INTERNAL --> PENDING_KYC_VENDOR: 异步派发 KYCProviderPort
    PENDING_KYC_VENDOR --> APPROVED_KYC_VENDOR: 向 KYC 商查证通过(回调只提前查证)
    PENDING_KYC_VENDOR --> REJECTED_KYC_VENDOR: 向 KYC 商查证拒绝

    APPROVED_KYC_VENDOR --> PENDING_VA_PROVIDER: 异步派发 FiatRailPort 开虚拟户
    PENDING_VA_PROVIDER --> VA_OPENED: VA 审核通过并持久化专属银行号
    PENDING_VA_PROVIDER --> REJECTED_VA_PROVIDER: VA 商回调拒绝

    VA_OPENED --> ALLOCATING_ADDRESSES: 逐链幂等分配 ERC20/TRC20/SOL 地址
    VA_OPENED --> PROVISIONING_REVIEW: 合规要求暂缓
    ALLOCATING_ADDRESSES --> PROVISIONING_REVIEW: 任一链重试耗尽或冲突(保留已开VA，人工/定时续配)
    PROVISIONING_REVIEW --> ALLOCATING_ADDRESSES: 恢复续配(只补缺链，不重开VA)
    ALLOCATING_ADDRESSES --> ACTIVE: 三链齐全→单事务建账本户并激活

    ACTIVE --> SUSPENDED: 事后合规复核暂停(冻结新充提兑，保留查证)
    SUSPENDED --> ACTIVE: 合规复核解除

    REJECTED_INTERNAL --> PENDING_INTERNAL: 保留草稿修改重提(vN+1)
    REJECTED_KYC_VENDOR --> PENDING_INTERNAL: 保留草稿修改重提(vN+1)，最终拒绝须先由合规解锁(待业务确认)
    REJECTED_VA_PROVIDER --> PENDING_INTERNAL: 保留草稿修改重提(vN+1)

    APPROVED_INTERNAL --> CLOSED: 运营终止
    PENDING_KYC_VENDOR --> CLOSED: 运营终止(没有结果未知的请求)
    APPROVED_KYC_VENDOR --> CLOSED: 运营终止
    VA_OPENED --> CLOSED: 运营终止(须先关闭银行账户)
    PROVISIONING_REVIEW --> CLOSED: 运营终止(须先关闭银行账户)
    CLOSED --> PENDING_INTERNAL: 保留草稿修改重提(vN+1)
```

- **分步开户恢复不变量**：外部 VA 开户成功后无法由本地事务回滚，因此持久化 `VA_OPENED` 与 `ALLOCATING_ADDRESSES`，每条链以稳定请求号幂等分配地址并分别落库；任一链失败进入 `PROVISIONING_REVIEW`，续配只补缺链不重复开户；仅最终建账本户与置 `ACTIVE` 在单一本地事务提交。若 `VA_OPENED` 后、完全激活前已有真实入金，入金先落 `wallet_compliance_hold` 并在激活后按合规流转，绝不丢单。
- **并发与版本保护**：每次提交创建不可变 `kyc_applications(application_id, version)`；同一用户最多一个在途申请；运营审核与外部回调均带 `WHERE version = $v AND status = $expected` 条件更新，旧版本迟到回调一律忽略并记审计。
- **原始 PRD + 原型全量 KYC 字段矩阵（OC01/OC05 正式落地基线）**：
  - **个人账户（明确拆分「居住国家 `residence_country`」「国籍 `nationality`」「证件签发国 `id_issuing_country`」，解决跨国居住建模缺口）**：
    - 身份与联系：名字、中间名（选填）、姓氏、中文名/母语姓名（非英语必填）、手机号、邮箱、街道地址、城市、州/省（美国为下拉框）与邮编（两项仅在居住国为美国、中国时必填）、性别、出生日期、`residence_country`、`nationality`、`id_issuing_country`、护照号；中国加填身份证号，美国加填 SSN；
    - 职业与合规：个人简介/职业经历/LinkedIn、主要收入与财富来源、PEP 声明、受限制地区关联声明、本人开户真实性承诺勾选；
    - 证明附件：护照资料页、居住地址证明、财富来源证明、手持证件+当前配置品牌字条+当日日期（`MM/DD/YYYY`）照片；中国个人额外要求身份证正反面。
  - **企业账户**：
    - 注册与经营：公司全称（含 DBA）、公司母语全称、注册国、注册州（美国必填）、注册时间、组织机构代码/注册号（美国填 EIN，香港填 CI/BR 号）、实际营业国家、主要营业地址（街道/城市/州省，州省仅在营业国为美国、中国时必填）、公司网站；
    - 负责人与 UBO：法定代表人/CEO 姓名、职位、手机、邮箱；动态增删受益人列表（所有直接/间接持股或控制 ≥ 25% 自然人及直接负责人，含姓名、持股比例/控制关系与证件）；授权填表人姓名与职位；
    - 业务与合规：公司业务详述、交易资金/资产来源、开户主要用途、客户群体（服务司法辖区与客户类型）、是否受监管调查/传唤/处罚声明、受限制地区声明、授权声明勾选；
    - 证明附件：公司注册证书（CI/等价文件）、治理文件（章程/经营协议）、营业地址证明（租赁协议等）、公司财富来源证明、反洗钱（AML）政策文件、完整所有权树状组织结构图、负责人与 UBO 身份证明。
- **附件与 PII 保护**：支持 JPEG/PNG/PDF（单文件上限按规格 5MB，兼容原型 2MB 提示并显式留配置，魔数校验防伪造）；上传先入隔离态做安全检测，审核前强制绑定 `(wallet_user_id, application_id, version)` 防止越权跨户引用；身份证/护照/SSN/EIN/UBO 密文存库，运营按分层权限脱敏读取，附件预览仅走服务端短时水印流并逐次记审计，同时定义密钥轮换、合规留存期与到期清理策略。

### 4.3 充值三层身份与持久化状态机（解决 P0-10）

严格分离三类身份，消除多明细、乱序、回调与对账并发冲突：
1. **Webhook 投递身份**：`(provider, delivery_event_id)` 存入持久化收件箱 `channel_webhook_events`（防重放并校同号异内容冲突）；
2. **外部资金明细身份**：`(environment, provider_account, asset, network, external_tx_id, line_index)` 唯一确定一笔真实资金转移（兼容同链交易哈希含多笔转账，以及 Webhook 与账单补拉并发发现同一笔钱）。通知只触发查询，明细只由我方查询或对账单写入；美元电汇另按 `(environment, provider_account, external_tx_id, line_index)` 唯一，防止同一笔以两种网络各记一次；
3. **内部入账身份**：`deposit_id` 及对应复式凭证 `journal_id`。

```mermaid
stateDiagram-v2
    [*] --> OBSERVED: 首次收到通知或账单扫描(不入可用)
    OBSERVED --> CONFIRMING: 链上待足额确认或电汇待清算
    CONFIRMING --> KYT_PENDING: 确认数达标，等待 KYT/同名核验
    OBSERVED --> KYT_PENDING: 同步已确认，待合规结论(支持KYT先到乱序归并)
    KYT_PENDING --> AVAILABLE: 确认+资产合约+同名+KYT全过→记 WALLET_DEPOSIT
    KYT_PENDING --> COMPLIANCE_HOLD: 非同名或 KYT 高风险→记 WALLET_DEPOSIT_HOLD
    COMPLIANCE_HOLD --> RETURNING: 运营审批原路退回(走共用出款防重器)
    RETURNING --> RETURNED: 外部权威确认退回终态→记 WALLET_HOLD_RETURN
    COMPLIANCE_HOLD --> AVAILABLE: 合规特批释放(互斥CAS)→记 WALLET_HOLD_RELEASE
    RETURNING --> COMPLIANCE_HOLD: 退回付款确认失败，钱仍在挂账
    OBSERVED --> REVERSED: 未入账即被撤回(无凭证)
    CONFIRMING --> REVERSED: 未入账即被撤回(无凭证)
    KYT_PENDING --> REVERSED: 未入账即被撤回(无凭证)
    COMPLIANCE_HOLD --> REVERSED: 记 WALLET_HOLD_REVERSAL 等额冲正
    AVAILABLE --> REVERSED: 迟到银行撤回/链上回滚→记 WALLET_DEPOSIT_REVERSAL 等额冲正
```

客户余额不足以冲正时不转 `REVERSED`，也不产生负余额：单据保留 `AVAILABLE`，记待追偿金额、案件号与时间，追回前该账户不得新建提现或发送提现付款。未识别收款方的钱只能先挂在 `unmatched`，认领后经处置单释放。

退回、释放、付款与发送权按来源（一张充值单或一笔退汇）判定，不看单张处置单。先锁来源，再看它名下的全部付款：有在途、有争议，或已付而未入账时，不得新建处置单、释放、新建付款或领取发送权。取消处置单只看它自己的付款，不移动资金。处置单取消后才收到的已付回报，按以下两条之一处理：

- 判定为已付：新建一张绑定原付款的退回处置单，只记账、不再付款，金额等于原付款尚未入账的部分。记账后剩余金额才可继续处理。
- 判定为未付：须指明在已付回报之后取得的查询或对账单回报作为凭据。该付款已经入账或钱已退回时不能这样判定。

### 4.4 提现四级身份、四层统一锁序与崩溃恢复（解决 P0-06、P0-07）

**四级业务身份**：
- `client_withdrawal_id`（客户稳定意图号：同主体、同意图、同内容重放返回原单，异内容冲突拒绝，彻底防断线双击建双单）。收款方式、提现与兑换的客户编号只收字母、数字、`_`、`-`，最长 64 位，不含斜线；
- `withdrawal_id`（内部提现主单号）；
- `payout_id`（外部付款业务号，发送权唯一标识）；
- `provider_event_id`（外部回调事件号）。

```mermaid
stateDiagram-v2
    [*] --> FROZEN_EVALUATING: 验资金密+2FA+地址格式，不在冷静期，统一锁序冻结
    FROZEN_EVALUATING --> PENDING_PAYOUT: 命中4层自动放行(同事务预约全局额度)
    FROZEN_EVALUATING --> PENDING_REVIEW: 触发大额/累计/全局/新地址(人工审，记全部原因，不占全局额度)

    PENDING_REVIEW --> PENDING_PAYOUT: 运营主管审批通过(复核无硬阻断)
    PENDING_REVIEW --> REJECTED_REFUNDED: 运营拒绝(同事务解冻)

    PENDING_PAYOUT --> DISPATCHING: 复核状态/冷静期/控制版本→持久化唯一发送权
    PENDING_PAYOUT --> REJECTED_REFUNDED: 命中硬阻断且从未占用发送权(解冻退回，释放已有的额度预约)
    DISPATCHING --> SENT_PROCESSING: 事务外单次调 VA/Cobo API 已受理
    DISPATCHING --> COMPLETED: 可信 Webhook 先于 HTTP 到达直接终态核销
    DISPATCHING --> PARTIAL_SETTLED: 回报先到，确认部分成功
    DISPATCHING --> FAILED_REFUNDED: 回报先到，权威失败且未扣款
    DISPATCHING --> UNKNOWN_RECONCILING: 超时/5xx/发单前崩溃重启(保持冻结与占用，禁重发)

    SENT_PROCESSING --> PARTIAL_SETTLED: 外部确认部分成功(核销已付，余量保持冻结)
    PARTIAL_SETTLED --> COMPLETED: 余量全部确认核销
    PARTIAL_SETTLED --> FAILED_REFUNDED: 余量确认权威失败退回
    SENT_PROCESSING --> COMPLETED: 外部权威终态成功(核销+拆记成本)
    SENT_PROCESSING --> FAILED_REFUNDED: 外部权威终态失败且未扣款(解冻退回)
    SENT_PROCESSING --> UNKNOWN_RECONCILING: 超 SLA 未终态(轮询查证)

    UNKNOWN_RECONCILING --> COMPLETED: 查证或独立凭据证实成功
    UNKNOWN_RECONCILING --> PARTIAL_SETTLED: 查证证实部分成功
    UNKNOWN_RECONCILING --> FAILED_REFUNDED: 查证证实权威失败未扣款

    COMPLETED --> BOUNCED_RECORDED: 事后银行退汇→追加 WALLET_PAYOUT_BOUNCE 凭证(不改原终态)
```

对客投影：内部 `PARTIAL_SETTLED → FAILED_REFUNDED` 且已付大于 0 时，对客状态为 `PARTIAL_REFUNDED`（展示 `COMPLETED`，文案「部分到账，其余已退回余额」）。部分退回时按已付比例收费，已付、实收费用与退回三项之和等于申请额；按比例是对客口径，具体分摊算法由 `OC11` 实现时按分录验证。部分退回后已付部分又被银行退汇时，状态仍为 `PARTIAL_REFUNDED`，另记大于 0 且不超过已付额的 `returned_amount`。

终态以付款事实为准：结束时 `settled` 必须等于全部付款事实的已付合计，付款仍在途或有争议时不得结束或退款。同一付款先后收到矛盾的回报时，两条事实都保留，付款转 `MANUAL_REVIEW`，由人附案件号作结。

同一提现的两笔付款都已付时，提现按应付金额完成，多付部分自动登记待追偿（来源付款、金额、币种）。提现已全额退款后又报已付，同样登记。待追偿未结清前，该账户不得新建提现，也不得发送提现付款，挂账退回不受限。之后退回的钱先冲抵待追偿，余下的才按退汇立账。

- **四层自动放行与统一锁序（杜绝死锁与并发超发）**：
  1. 全部相关事务严格遵循同一锁序：`wallet_users（只有客户发起的事务需要） → control_version → global_auto_quota(currency) → client_auto_quota(wallet_account_id, currency) → beneficiary → 来源（withdrawal、充值单或退汇） → 处置单 → 付款 → wallet_account → ledger_accounts(按 account_key, currency 升序)`。不需要的对象可以跳过，不得倒序。`control_version` 指停发开关，先 `WITHDRAWAL` 后 `PAYOUT`，与两级额度一样以事务级锁排队，费率锁排在开关与额度之间，见 [OC12](../delivery/OC12.md#取锁)。所有写钱包账的路径（提现冻结、领取付款发送权、充值入账、核销与退回）对 `wallet_accounts` 直接取 `FOR NO KEY UPDATE`，不先取共享锁再升级：两笔事务各持共享锁时，谁也升不上去。读额度阈值前同样直接取独占锁；冷静期内提交提现与新增收款方式都直接拒绝，不转人工；
  2. 冻结与裁定在同一事务完成，依次判断 4 层（单笔上限 ∧ 数据库权威时钟滑动 24h 单客累计 ∧ 全局 1h/24h 熔断池 ∧ 收款目标已首次人工核验且满冷却、无冷静期/告警）。4 层都通过才预约全局额度，单客累计按提现单本身计算；转人工的单不预约，审批通过后也不补。裁定事件写明依据的阈值版本和全部转人工原因，没有阈值时写明 `NO_LIMITS` 与 `GLOBAL_NOT_ASSESSED`。数据库在预约时逐项复核四层，超出即拒，由程序重新裁定转人工；去向是否为本平台自己的地址只由程序判断，见 [OC09](../delivery/OC09.md#提现表的约束)。自动放行的单在 `PENDING_PAYOUT`、`DISPATCHING`、`SENT_PROCESSING`、`UNKNOWN_RECONCILING` 均持续保留自动配额占用；
  3. **执行前二次复核与硬阻断区分**：在人工审批通过及执行器领取发送权（`PENDING_PAYOUT → DISPATCHING`）前，重新核验账户状态、合规禁付、安全冷静期、控制版本与收款快照；明确区分「升级人工审条件（如超额/新地址）」与「硬阻断条件（账户合规冻结/强制停发/收款目标被撤）」，硬阻断下即便人工审批亦不得放行出款；
  4. **事实归并器不变量**：同步 HTTP 响应、异步 Webhook 与定时查证共用同一带版本条件的事实归并器，已终态单据拒绝被迟到旧响应回退；发单前崩溃重启默认转 `UNKNOWN_RECONCILING` 走查证，保证**最多一次授权外部发送（0 或 1 次）**，绝不自动重发、绝不凭“查空”擅自退款。

### 4.5 双模式一键兑换、可执行市场与 `WALLET` 风险投影（解决 P0-03、P0-04、P0-08）

- **报价全绑定与严格失效**：
  - `wallet_convert_quotes` 固化 `entity_id`、`wallet_account_id`、`pair`、`side`、`from_amount`、`to_amount`、`fee_amount`、`pricing_mode`、`policy_version`、`market_version`、`halt_version`、`expires_at`（默认 15s）与 `consumed_by_order_id`；
  - 同一报价严格**单次消费**；已成功订单用同 `client_order_id` 重放优先返回原回执（即使报价已过期）；
  - **成交事务锁序**：锁定最新币对策略、全局熔断控制、平台可交割库存、风险持仓与客户 `wallet_available` 账户后，再以数据库 `clock_timestamp()` 复核未过期、归属匹配、`policy_version` 与 `halt_version` 未发生破坏性切换；**一旦模式切换或发生脱锚/熔断，未消费旧报价立即失效并要求重报价**。行情恢复后旧报价也不复活，由只增不减的围栏版本保证，见 [`OC13` 13A](../delivery/OC13.md#13a-围栏)。
- **两种模式的完整执行语义（严禁静默降级）**：
  - **模式 A（`ANCHORED_FIXED` 固定/锚定库存模式）**：
    - 绑定独立外部锚定观察源（USDT/USD 实时市场参考价）、平台可交割库存上限与持有风险限额；
    - 锚定观察缺失、过期、来源失联或偏离超阈（如 ±50 bps）时，**同时停止新报价与旧报价成交**；
    - 并发成交锁定平台可交割库存余额，库存不足明确拒绝（绝不靠双向 `TRADING` 账面超卖）。
  - **模式 B（`LIVE_HEDGE` 实时行情 + 自动对冲模式）**：
    - 明确配置真实可执行 `USD/USDT` 交易市场（如 Bitstamp / Kraken 的 `USDT/USD` 现货盘口）。独立 `simvenue` `USDT/USD` 市场**仅限测试**，由测试编排注入，不得用于任何运行环境的报价或成交，见[真实来源设计](../delivery/REAL-data.md)。不再误用零风险腿的旧锚定路径；
    - 场所不可用或深度不足时直接拒绝新增风险，**严禁静默降级为模式 A**；
    - **正式风险投影链路**：`wallet_convert_orders` 同事务写入 `WALLET_CONVERT` 复式分录 + 钱包执行证据 + `risk_events(kind='WALLET')` → `risk_legs` → `position_heads` → 数据库触发器自动维护 `position_lots` + 持久化风险重算任务，与机构单共享净仓反向抵消、持仓带、带内到期与自动对冲（绝不创建机构 `capacity_holds` 或 `obligations`）。
- **熔断双指标**：服务端控制版本提交后**立即**拒绝全部新报价与新成交（0 穿透）；跨节点与前端 UI 状态传播目标 ≤ 1 秒。

---

## 5. 三大外部通道端口、精度矩阵与权限/接口契约

### 5.1 无 `net` 依赖的领域端口草图（解决 P1-06）

遵守 `scripts/go_quality.py` 分层规则（`ports`/`app` 禁止导入 `net`/`net/http`），HTTP 适配层提取原始报文与签名头后，以纯值对象 `SignedPayload` 传入端口验签：

```go
// backend/internal/ports/webhook.go (纯标准库，零 net 依赖)
type SignedPayload struct {
    Provider   string
    KeyVersion string
    Timestamp  int64
    Signature  string
    Headers    map[string]string // 白名单提取的不可变签名头
    RawBody    []byte
}

// backend/internal/ports/kyc/provider.go
type Provider interface {
    SubmitApplication(ctx context.Context, req Submission) (VendorReceipt, error)
    QueryStatus(ctx context.Context, vendorRef string) (Decision, error)
    VerifyWebhook(payload ports.SignedPayload) (WebhookEvent, error)
}

// backend/internal/ports/fiatrail/provider.go (Virtual Account Provider)
type Provider interface {
    OpenVirtualAccount(ctx context.Context, req AccountRequest) (VirtualAccount, error)
    QueryAccount(ctx context.Context, vendorRef string) (VirtualAccount, error)
    InitiateWirePayout(ctx context.Context, req WirePayoutRequest) (PayoutObservation, error)
    QueryPayout(ctx context.Context, payoutID string) (PayoutObservation, error)
    ListBalancesAndTransfers(ctx context.Context, cursor Cursor) (StatementPage, error)
    VerifyWebhook(payload ports.SignedPayload) (WebhookEvent, error)
}

// backend/internal/ports/custody/provider.go (Cobo)
type Provider interface {
    AllocateDepositAddress(ctx context.Context, req AddressRequest) (DepositAddress, error)
    InitiateCryptoPayout(ctx context.Context, req CryptoPayoutRequest) (PayoutObservation, error)
    QueryPayout(ctx context.Context, payoutID string) (PayoutObservation, error)
    ListBalancesAndTransfers(ctx context.Context, cursor Cursor) (StatementPage, error)
    VerifyWebhook(payload ports.SignedPayload) (WebhookEvent, error)
}
```

端口、模拟 Webhook 协议、付款结果口径与收件箱接口已在 `OC03` 第一批落地，以代码为准；持久化收件箱为 `OC03` 第二批，须先于 `OC06` 合入，说明见 [OC03 交付记录](../delivery/OC03.md)。超时、5xx 与查空一律为未知；「部分成功」须区分余量未决与余量权威失败。

### 5.2 首期币种、网络、地址与精度矩阵（解决 P1-09）

| 资产 | 通道/网络 | 地址/账户校验规则 | 金额输入精度 | 手续费精度与币种 | 最小/最大与舍入规则 |
|---|---|---|---|---|---|
| `USD` | 美国电汇（ABA） | 9 位 ABA Routing Number 校验和 + 户主/银行名/账号 | 2 位小数（与 `00004` 一致） | 2 位小数（`USD`） | 服务端按可配置上下限裁决；内扣 `net = req - fee >= min_payout` |
| `USD` | 国际电汇（SWIFT） | 8/11 位 ISO 9362 SWIFT/BIC + 户主/银行名/账号 | 2 位小数 | 2 位小数（`USD`） | 显式标注中间行费承担方式（`SHA`/`OUR`） |
| `USDT` | `ERC20` | `0x` + 40 位十六进制（EIP-55 校验和） | 6 位小数（与现实现金输入一致） | 对客 `USDT`（6 位）；成本 `ETH`（18 位） | 绑定链上资产合约白名单，防假代币事件 |
| `USDT` | `TRC20` | Base58Check `T` 开头 34 位校验和（扩展 `domain/address`） | 6 位小数 | 对客 `USDT`（6 位）；成本 `TRX`（6 位） | 同上，独立链库存与地址池 |
| `USDT` | `SOL` | 规范 Base58，恰好 32 字节，拒绝全零；不要求在 Ed25519 曲线上，程序派生地址可收款（扩展 `domain/address`） | 6 位小数 | 对客 `USDT`（6 位）；成本 `SOL`（9 位） | 同上，独立链库存与地址池 |

### 5.3 三端监听、契约生成与运营权限矩阵（解决 P1-07、P1-08、P1-10）

- **显式三面启动与特性开关**：
  - `persistent.go` 将 `id.Surface` 扩展为 `Wallet`、`Platform`、`Operations` 三枚举，任何未知面启动即报错退出；
  - 特性开关 `LPMM_ENABLE_OTC_DESK`（默认生产 `false`）与 `LPMM_ENABLE_INSTITUTION_CREDIT`（默认生产 `false`）：关闭时不向公网注册 `/v1/*` 机构/交易员路由，显式返回受控不可用；开启时保留完整既有 `T01`～`T67` 回归能力；
  - `scripts/contracts.py` 扩展钱包契约生成，支持 `GET / POST / PUT / DELETE` 路由校验；KYC 附件上传走独立受控流式/分块端点（限制单文件 5MB、魔数与 MIME 双检），**不放大全站 Hertz 普通 JSON 请求体上限**。
- **交易记录完整投影契约（对齐原 Octo PRD）**：
  - `/wallet/v1/transactions` 每条记录明确映射：`transaction_id`、`transaction_type`（`DEPOSIT` / `WITHDRAWAL` / `CONVERT`）、`requested_amount` / `requested_currency`、`actual_amount` / `actual_currency`、`fee_amount` / `fee_currency`、`created_at`、`completed_at`、`display_status`（`PROCESSING` / `COMPLETED` / `FAILED`）、`detail_status`（含 `UNKNOWN_RECONCILING`、`PARTIAL_SETTLED`、`COMPLIANCE_HOLD`）、`failure_reason_code`；
  - 另带提现的实收手续费、退回余额，提现与充值的已退回金额，兑换的汇率。规则、排序与导出口径见[后端模块与接口](02-后端模块与接口.md)，页面见 [OC19 交付记录](../delivery/OC19.md)；
  - **关键前端铁律**：`UNKNOWN_RECONCILING` 对客户展示「处理中 / 核查中」，**严禁展示为失败或引导重新提交**。
- **运营后台独立权限矩阵（与既有人工记账权限严格分离）**：

| 运营角色 / 权限码 | KYC 初审与 PII/附件查看 | 大额提现审批 | 修改 4 层阈值与兑换模式 | 异常入金挂账退回/释放 | 未知出款凭据核查 |
|---|---|---|---|---|---|
| 内部只读（`ops-reader`） | 仅脱敏列表（禁看原始 PII/附件） | 仅查看 | 仅查看 | 仅查看 | 仅查看 |
| 合规专员（`WALLET_COMPLIANCE`） | 可初审 + 审计水印查看附件 | 不可审批 | 不可修改 | 可发起挂账退回/合规冻结 | 不可核销 |
| 资金审批主管（`WALLET_PAYOUT_APPROVER`） | 不可审核 KYC | 可按金额权限审批大额提现 | 不可修改 | 不可单独释放 | 须附外部权威凭据双核 |
| 运营/风控负责人（`WALLET_POLICY_ADMIN`） | 不可绕过合规 | 独立复核（G5 支持双人异人） | 可版本化修改阈值/费率/模式与熔断 | 需独立合规依据复核 | 需独立外部凭据复核 |
| 出款只读（`WALLET_PAYOUT_READ`） | 不可查看 | 仅查看 | 仅查看 | 不可查看 | 仅查看 |
| 停发值班（`WALLET_STOP`） | 不可查看 | 不可审批 | 仅查看，可单人立即停用，不可重新开启 | 不可释放 | 不可核销 |

阈值、费率与开关的修改须一人提议、另一人批准，两人都是运营/风控负责人。同一人不得兼任资金审批主管与合规专员，也不得兼任资金审批主管与运营/风控负责人。停用由一名值班人员立即生效，并作废该序列此前未决的提议，恢复须重新提议并由两人批准。提议人自提出起失去过权限的，提议永久作废。

### 5.4 数据库迁移增量（`00037`～`00043`）与前端恢复矩阵

- **迁移清单**：
  - `00037_wallet_ledger.sql`：`CUSTODY` 分类、`business_scope` 业务域列与索引、托管子账 `CHECK (balance <= 0)`、`currency_exposures` 视图升级；
  - `00038_wallet_auth.sql`：`wallet_users`、`wallet_email_tokens`、`wallet_login_credentials`、`wallet_fund_passwords`、`wallet_totp_factors`、`wallet_sessions`、`wallet_security_cooldowns`、`wallet_security_events`；
  - `00039_wallet_kyc.sql`：`kyc_applications`（不可变版本）、`kyc_beneficial_owners`、`kyc_attachments`（含隔离检测状态）、`kyc_review_events`、`wallet_provisioning_steps`；
  - `00040_wallet_channels.sql`：`wallet_virtual_accounts`、`wallet_crypto_addresses`、`wallet_beneficiaries`（逻辑删除保留历史引用）、`channel_webhook_events`（持久化收件箱）、`channel_facts` 与 `channel_fact_seals`（按主题的最新事实与内容封印）、`channel_accounts`（供应商账号）、`channel_own_receivers`（公司自有位置）、`channel_cases`（两人决定的矛盾与异常案件）；
  - `00041_wallet_cashflows.sql`：`wallet_deposits`（三层身份与全生命周期）、`wallet_deposit_policies`（各网络的到账认定与最低金额）、`wallet_withdrawals`（四级身份与双轨状态机）、`wallet_policy_proposals`（阈值、费率与开关的提议和决定）、`withdraw_auto_policies`、`withdraw_fee_policies`、`withdraw_quota_reservations`；
  - `00038`～`00041` 的完整表清单、错误码 `LP013`～`LP016` 以及与第 4 节状态图的差异见 [OC02 交付记录](../delivery/OC02.md#第二批钱包业务表)，状态名以契约为准；
  - `00042_wallet_convert.sql`：`wallet_convert_policies`、`wallet_convert_quotes`、`wallet_convert_orders`、`risk_events` 扩展 `kind='WALLET'` 与风险腿/任务触发兼容；
  - `00043_wallet_recon.sql`：`wallet_recon_runs` 与逐项明细（独立于 `00016` 12 项数组）、外部余额及其当前值与日终截点、通道健康与异常挂账追踪视图，见 [OC15](../delivery/OC15.md#b-批)；同步更新 `infra_restart_test.go` 的 `managedMigrationCount = 43` 与恢复指纹。
- **双端共享品牌与 i18n 配置源**：放在 `contracts/brand.json`（暂定 `Octoport`）与 `contracts/i18n/{zh-CN,en-US}.json`，同时供 Go 邮件模板/错误码与 `web/apps/wallet` 前端消费。
- **前端异常恢复矩阵（解决 P2-04）**：
  - **提现提交断线/超时**：客户端提交前先生成并持久化 `client_withdrawal_id` 至浏览器本地存储（键名用客户号的摘要，值只有编号；关掉标签页或重新登录后仍须查回原单，会话存储做不到），超时锁定按钮并展示「查询原提现单」，禁止静默换号重提；
  - **兑换 15 秒锁价过期/切模式**：前端倒计时归零自动禁用确认按钮并引导重新询价，服务端双重校验过期/版本冲突返回明确可恢复提示；
  - **多标签页与刷新恢复**：个人中心、KYC 草稿、提现待查单与会话变更通过 `storage` 事件或轮询同步状态，改密/登出即时清空全部标签页敏感视图。

---

## 6. 质量门禁与三阶段取证放行边界

- **逐 PR 门禁（自首个代码 PR 起强制执行，绝不留到最后集中补测）**：
  - Go 新增手写生产代码逐包与整体语句覆盖 **100%**，关键资金/风控/状态机规则配变异反例测试；
  - `web/apps/wallet`、`web/packages/wallet` 与 `web/apps/ops` 新增手写代码逐文件语句、分支、函数、行均 **100%**；`boundaries.mjs` 强制校验 `wallet` 构建物零引用 `trading`/`operations`；
  - 每次资金反例验收均同步核对：业务状态、外部发送次数、复式分录、冻结余额、配额占用、恢复任务、审计记录与对账结果。
- **M5 三阶段生产放行（衔接既有 `T42`、`C3`、`D1～D5`）**：
  1. **厂商沙盒独立认证**：KYC、VA Provider、Cobo 分别完成独立沙盒契约、验签与故障查证留档；
  2. **授权小额真实资金验证**：取得书面小额实盘授权（对应 `D1`/`D2`），完成真实电汇/链上充提、兑换对冲与异常恢复核验；
  3. **连续 5 日零差异观察与公开发布放行**：完成独立安全渗透高危清零、公网路由收敛校验（`ops` 不可达、`platform` 默认关）及连续 5 个业务日 `RECON-W1～W3` 零未解释差异后，凭书面放行令（对应 `D5`）对外开放。
