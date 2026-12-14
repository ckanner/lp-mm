# BG06～07　法币开通前的只读体检

[流程复核](./BG-recheck.md)要求在开通前检查。法币停用本身就会令依赖它的产品不能报价。[现状检查](./BG06-anchor.md)继续报告这个事实。运营可以另选一个法币，单看打开这一项后仍会遇到什么问题。预演不会提交变更，也不构成授权。

## 怎么走

1. 使用有全法人读取范围的运营账号打开「体检结果」。核实检查时点、配置版本和当前红黄项。候选只来自本法人已有版本且处于关闭状态的法币。没有候选时只能检查现状。
2. 选择「EUR · 模拟启用」。标题和返回来源显示模拟币种。检查的是该法人的全部客户，其他币种的阻断仍保留。启用一个币种无法同时修复另一个币种。详情按红黄项筛选，先核客户、主体和品种，再进入对应配置。
3. 若目标没有任何可检查的锚定产品，单独给出含币种的 `NO_ROUTE` 红项。此时不能猜客户，也不能定位到任意首行。按币种查找[已批准的首配](./BG05-setup.md)，由经办人核对匹配项。无匹配时可回到「新开法币」向导。向导单独显示「现状体检」，从步骤返回时保留原检查的币种和定位。
4. 从配置页返回后按原条件重新读取。原始项消失时说明已变化。主动换币或切回现状时丢弃原定位。续页失效或授权不完整会清空明细和版本。只能手动重查或返回现状。
5. 「模拟结果无红项」仅表明这组已配置产品在检查时没有配置阻断。仍须核 PAIR-07、负责人审批及开通时版本。客户实际询价与成交继续检查开关、时段、停发、余额、库存、授权及当时的行情。

## 接口与不变条件

[运营契约](../../contracts/operations.openapi.json)的 `GET /ops/v1/checkup` 保持无参数默认行为。添加 `currency=EUR` 时，服务端用原有 `OPS_CONTEXT`、`CHECKS_READ`、`CONFIG_READ`、`REGISTRY_READ`、`BENEFICIARY_READ` 和全法人范围鉴权。空值、重复或私加法人参数在 HTTP 层拒绝。未支持、尚未配置或已开启的目标返回 `422 INVALID_CONFIG`。同目标在翻页间退出候选或变更配置，返回 `409 VERSION_CONFLICT`。不得回落到现状。

- [服务端](../../backend/internal/adapters/postgres/checkup.go)用同一条数据库查询读配置、权限范围内的事实与时点。[检查逻辑](../../backend/internal/app/checkup/check.go)保留真实快照，从中生成严格升序 `candidates`，只在复制的切片内模拟该币开关。`simulatedCurrency` 在现状为空串，预演时必须回显候选。真实配置号不变，预演摘要另绑定原快照和目标。分页还绑定问题集合、范围、页长和筛选。
- [页面](../../web/apps/ops/src/live/Checkup.tsx)按 [逐页核验](../../web/apps/ops/src/live/inspection.ts)收齐完整报告后展示。每页币种、候选、配置号、摘要、计数一致，时间不得回退，切换后拒绝迟到包。保持原账户与登录权限限制。检查接口不写策略、开关、操作回执、报价和账务。正常访问审计继续保留。

## 本地验证

| 证据 | 正反对照 |
|---|---|
| [数据库联验](../../backend/tests/integration/checkup_preview_test.go) | 同库 EUR 现状阻断，模拟后红项清零，重查现状及真实报价仍被拒。JPY 缺产品同时保留 EUR 阻断。跨币、换版、开关被他人更改及权限减少分别拒绝。复查资金摘要、报价行数、真实开关历史与操作回执 |
| 多客户与银行 | 第二客户的普通主体和代客主体逐项检查结算账户，修好后不吞原黄项。银行实户、同币绑定和报价批准范围独立验证。缺持仓带为黄，缺持仓上限为红。最后一项使用历史设置投影模拟，未宣称现行审批入口可写出残缺版本 |
| [前端单测](../../web/apps/ops/test/unit/previewCheckup.test.tsx)与[浏览器](../../web/test/e2e/previewCheckupLive.spec.ts) | 合成 HTTP，390 和 1280 像素键盘切换、翻页失效、重试、跳转再返、撤权。原有锚定、向导与跨页定位按六档宽度回归。浏览器样例与正式登录联验分开 |
| 异常复盘 | 前端回归与其他进程并发时，首次 `TestCheckupPreviewRisk` 在清理 `DROP SCHEMA` 的 10 秒时限处失败，保留该次结果。没有放宽超时。隔离 PG19 将此例单独跑 7 次，再按原顺序 `-shuffle=1797202996475113000` 把 11 个顶层体检用例跑两轮。两批采样分别 69 和 96 次，未观察到锁等待。每批末尾均无临时 schema、其他客户连接或未提交事务。采样不能倒推首次超时原因。后续本机重负载检查分开执行 |

复跑使用仓库锁定版本和一次性 PostgreSQL 19。以下命令在仓库根执行，前端先按 [T02](./T02.md) 准备工具。

```sh
sh scripts/with_pg19.sh sh -ec 'cd backend && go test -race -count=2 -shuffle=1797202996475113000 -tags=integration,pgrestart -run "^TestCheckup" ./tests/integration'
sh scripts/with_pg19.sh python3 -B -c 'from scripts import mutate_postgres as m; m.preview_fiat(m.probe)'
(cd web && pnpm run check && pnpm run e2e test/e2e/anchorCheckupLive.spec.ts test/e2e/checkupLive.spec.ts test/e2e/previewCheckupLive.spec.ts test/e2e/targetingLive.spec.ts --workers=1)
```

[原件、授权与人工验收](../01-甲方资料与确认清单.md)仍单列。未接真实银行与交易账户，未执行真实开通或下单。BG16 的事务内自动拦截保留独立边界。
