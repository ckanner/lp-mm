# BG03、BG05～07　已开户客户的法币币对首配

[运营 PRD §5.4](../../assets/PRD-LP-MM后台.md)要求先配置、再检查、最后开通。[流程复核](./BG-recheck.md)把已获批准的建品与开通拆成两次有依据、可复验的操作。这里核对 [T38、T39、T45](../MASTER.md#41-运营后台子任务与验收顺序) 的本地行为。示例使用合成银行、账户、时段和行情。

## 经办人怎么走

1. 在「新开法币」向导核对币种、银行实户和同币绑定。进入获批首配，按客户和币对找对应项。单币预演报 `NO_ROUTE` 时也可按币种查找，不能用无关客户填补空结果。已有任何产品或策略历史的对象仍按原有版本流程处理。
2. 负责人单查[获准组合](../../web/apps/ops/src/live/PairSetup.tsx)，核对受影响的主体、执行腿与计价方向、各腿场所和账号别名、数量和价格精度、金额小数位、营业窗口、档位、限额、锚定条款和最早到期时间。缺少前置条件或授权时不能提交。
3. 选择组合，核对差异，填写理由并再次确认。结果未知时查原申请。成功只建立配置，法人法币开关仍为关。按原办理人、申请号和资源号查本次实际保存的选择。
4. 做[开通前体检](./BG06-preview.md)。模拟没有红项仍不能报价。开通要另获批准、重查开关原值和当前版本、单独办理。保留对手方、真实银行和场所实测、PAIR-07 及签收。第二批 BG16 的事务内统一拦截不计入本次。

## 后端和协议

| 核对点 | 约束与证据 |
|---|---|
| 独立批准 | [批准材料](../../backend/internal/app/policyboard/setup.go)仅由可信导入提供。按法人、客户与币对校验批准范围、独立核验人、法币仅准关闭、银行绑定、主体和完整执行腿。最多 16 个模板，每个最多 8 个主体，每主体最多 16 条路由、4 档。受现有身份授权条数上限进一步约束。审批来源和正式核验程序待甲方确认。 |
| 读写分开 | [规则查询和首配](../../backend/internal/adapters/postgres/policy_setup.go)要求原有配置可见范围及 `REGISTRY_READ`。缺此权限时不列出，指定首配历史返回 `FORBIDDEN`。提交要有负责人身份、`RULE_MANAGE`、客户产品、所有主体策略和关联资源权限。缺法币开关时还须有对应开关权限。审批核验人不能兼任经办人。 |
| 一次意图 | [OpenAPI](../../contracts/operations.openapi.json)沿用 `RuleChange` 的 `operationId`、`resourceId`、`expectedVersion`、`oldValue`、`value`、`reason`、`detailFingerprint`。由 `UNCONFIGURED` 选择一个批准编号，不能上传自定执行参数。摘要绑定本次范围和批准内容。同号成功重放重查办理资格。同号异参拒绝，换版或同名替换后需重读。 |
| 锁和提交 | [数据读取](../../backend/db/queries/policy_board.sql)和[提交](../../backend/internal/adapters/postgres/policy_apply.go)按当前法人和对象重新核对开关、历史、额度、账户、银行绑定与有效期。在一个事务内写首版产品、各主体策略、必要时新建关闭的法币开关、总表改版、回执和审计。取最早截止时间，保存时再次校验。普通风险参数的独立修改也会令旧确认失效。 |
| 事后核对 | 原始授权和来源归服务端保存。[历史](../../backend/internal/adapters/postgres/rule_history.go)展示产品版本 `0 → 1` 和独立的总表前后版本，只核对原时点生效的选择。首配没有 `LEGACY_UNAVAILABLE` 旧件。客户和主体沿用原编号规则，批准编号沿用 `ValidID`。含 `.` 或 `:` 的主体编号不等同可登录的平台账户。 |

### 首配详情的容量检查

同一法人、客户和币对的所有候选组合共用一份详情。单个模板最多 128 个营业窗口，仍须在[受信导入](../../backend/internal/adapters/postgres/policy_setup.go)时按资源分组，复用[详情序列化与容量检查](../../backend/internal/adapters/postgres/policy_detail.go)。计算包含全部公开选项、说明、指纹及版本，按较长的不可用提示和最大版本位数预留空间。任一组超过 56 KiB 就整批拒绝，保留原审批和已核对的内容。不同资源分开计算，同一组不能截断或省略部分选择。如旧环境已导入超限组合，须精简后按新版本重新审批与导入。没有自动删减或改写旧审批。

[隔离库回归](../../backend/tests/integration/pair_setup_guard_test.go)以 16 个组合各含 128 段营业时间重现旧版导入成功、打开详情却返回 `REPORT_TOO_LARGE` 的问题。修复后导入返回 `ErrInvalid`，原版本仍可读取和提交。[单测](../../backend/internal/adapters/postgres/policy_setup_test.go)另验 4 个客户交错使用同名组合，以及选项本身放得下、完整详情超限的边界。

## 本地结果

[三种计价](../../backend/tests/integration/pair_setup_test.go)独立导入模拟开通批准后才请求新币对报价。买卖均为客户视角，成交和交收另据[已有联验](./W01-W05.md)。以下不是充值量或真实市场报价。

| 客户币对 | 数量 | 汇率腿 | 买入应付 | 卖出应收 | 更新盘口后的买价 |
|---|---:|---|---:|---:|---:|
| BTC/USD | 0.1 | 无 | 7007 | 6992.4 | 72872.8 |
| BTC/EUR | 0.2 | 除以 EUR/USD | 12512.5 | 12475.29 | 65065 |
| BTC/JPY | 0.1 | 乘以 USD/JPY | 1051050 | 1048790 | 10930920 |

JPY 金额必须为整数。新行情返回新的报价号，先前报价的快照不改。三组分别核对批准后的原记录、换版重放、法币关闭时客户不可见、独立开通后最新产品精度。

### 哪些问题能被检查发现

- [导入与既有配置](../../backend/tests/integration/pair_setup_guard_test.go)。缺客户、重复主体、错银行、审批同时允许开启、历史停用或任一主体遗留策略都不能建第一版。另验首配前后分别修改既有持仓带，旧确认失效，更新后可继续。批准组合只随原始审批保存，日常风险参数读取不附带私有模板。
- [并发、失效和原子性](../../backend/tests/integration/pair_setup_atomic_test.go)。开关变更、银行停用、授信与方向额度变化、批准撤回、同号重试、两个不同申请、入口放行后撤权、过期、写到一半或归档后失败分别取证。首轮故意跳过“已开启不再提供首配”的判断，旧摘要仍会因开关版本变化而失效，单验旧申请不能发现该错误。新增全权用户重读列表与准确编号，反例已能被识别。
- [接口样例](../../web/test/fixtures/pair-setup.json)由两端共同核对。收窄批准编号，保留客户与主体原编号范围。补齐读取权限、原值、别名和历史快照的 [OpenAPI 反例](../../tests/test_ops_approval_contract.py)。首次移除逐主体路线完整性检查时，单主体用例失败而指定的组合用例仍通过。补充客户双腿完整、交易员分别缺一腿，详情和历史都须拒绝。
- [浏览器](../../web/test/e2e/pairSetupLive.spec.ts)检查同名换版、未知结果与原号。另用[真实本地服务](../../backend/tests/integration/connected_pair_setup_test.go)和[两端页面](../../web/test/connected/pairSetup.spec.ts)核对同一组事实。审批只提交一次，核对历史后预演，再返回现状。BTC/USDT 可询价，BTC/EUR 在列表中不可选，客户直询买卖均返回 `422 NO_QUOTE`，各留一条拒绝审计。没有创建客户成交或改变已有资金和风险事实。

联验初次未完整读取浏览器拒绝响应，现先读完再核状态、错误码和请求号。第二次资金摘要变化，逐表比对 25 张表后定位到 BTC/USDT 首次询价创建空仓。夹具先断言原来无仓，再走正常锁仓入口并核零仓位，随后固定 25 张表的完整基线。没有删除持仓检查。当时六组共 15 条路径，按[步骤](../../web/scripts/connected.test.mjs)核对 78 步，外汇另核 6 步。[汇总反例](../../tests/test_ci_connected_summary.py)遍历 720 种组间执行顺序。[客户限额联验](./S12-X06.md)增加一组后共 16 条路径、93 步，遍历 5,040 种顺序。验收限合成数据，`releaseApproved=false`。

### 复验入口

按 [T02](./T02.md) 与 [T04～T06](./T04-T06.md) 准备锁定版本。仓库根执行，PG19 和浏览器重负载分开运行。

```sh
python3 -B scripts/operations.py
python3 -B -m unittest discover -s tests -p 'test_ops_*.py'
sh scripts/with_pg19.sh sh -ec 'cd backend && go test -count=2 -race -shuffle=on -tags=integration,pgrestart -run "^(TestPairSetup.*|TestFiatLegs.*|TestRuleHistory|TestBoardRulesAndRealQuotes|TestBoardAuthorityAndLegacyRace|TestCheckupPreview.*|TestFiatBooksAfterHours)$" ./tests/integration'
sh scripts/with_pg19.sh python3 -B -c 'from scripts import mutate_postgres as m; m.approved_pair(m.probe)'
(cd web && pnpm run check && pnpm run e2e test/e2e/pairSetupLive.spec.ts test/e2e/previewCheckupLive.spec.ts --workers=1)
LPMM_CHROME=1 sh scripts/with_pg19.sh sh scripts/check_connected.sh
```
