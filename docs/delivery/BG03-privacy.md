# BG03、BG04　历史银行资料、业务编号与查号

[操作流程](./BG03-04.md)适用于新登记。这里补充旧数据的读取和复核规则，覆盖 EXT-02、ACC-03、BNF-09、WHT-02 以及 SYS-02～03 的相关展示。以下编号和金额均为合成示例。

## 经办人怎么核对

1. 普通列表只展示银行尾号。旧名称、户名或银行名可能显示“已隐藏”，银行别名和相应子账户可能显示 `BANK-HIDDEN`。这个字符串本身也是合法别名，不能据此判断两户是否相同。用外部账户编号、账本键、币种和尾号核对，同名行可分别查看。缺少外部绑定时保留账本键，不从名称推断外部账户。
2. 在外部账户页，名称或编号片段走 `search`，精确编号走 `id`。切换方式清空查询值。带字母的 `BR-2026_1213` 可按完整编号定位。手填 `2026_1213` 等仅由数字和分隔符组成的长号时，页面会拦截，请从授权目录核对，或按公开业务编号的一段查找。已按体检或历史记录限定的编号须先明确清除。银行原号绝不能填进查询栏。
3. 按名称检索可能在数据库命中旧内容。服务端删除只靠隐藏内容命中的行，仍按原有扫描位置提供下一页。当前页为空且仍有游标时需要继续翻页，不能据此认定没有账户。按编号筛过的空结果也不能触发“需要开户”的判断。
4. 核对收款账号仍要求获权经办人主动发起。付款原因有分隔的长数字时，表单提示修改并禁用查号，保留付款金额。查号成功后核对原件和尾号，返回时清除明文。相同操作号的回执不会再次提供银行号。链上收款地址保持原文。

## 服务端和界面各负责什么

| 位置 | 规则 |
|---|---|
| [写入校验](../../backend/internal/app/registry/validation.go)与[公开字段](../../backend/internal/app/registry/privacy.go) | 名称、户名、银行名、登记与白名单原因、名称检索、银行别名及银行子账户检查至少 8 个 Unicode 十进制数字。即使数字间有空白分隔、破折号、英文点、下划线、英文冒号、斜线或格式字符，也按长数字处理。原长度、控制字符及非银行标识约束继续执行。 |
| [登记与核验](../../backend/internal/app/registry/prepare.go) | 同笔申请有银行号时，另核对去除常用分隔符后是否把这个号抄到了其他明文字段。新提交按新规则校验。历史 `target/v1` 的核验使用原始数据和对应格式约束，防止正常旧凭据因显示规则变化而无法复核。 |
| [目录](../../backend/internal/adapters/postgres/registry_read.go)、[回执](../../backend/internal/adapters/postgres/ops.go)、[审计](../../backend/internal/adapters/postgres/ops_trade_audit.go) | 在返回副本上遮盖，不改已保存的原件、目标指纹、账本和业务编号。改价与登记相关备注明确显示已隐藏。仅字典变动的前后值按名称处理。金额、拒绝码、权限配置不能按备注处理。 |
| [网页契约](../../web/packages/contracts/src/registry.ts)与[操作记录](../../web/packages/contracts/src/opsFields.ts) | 再核对响应中对应字段，遇到未按约定处理的长数字停止显示该响应。历史普通付款的读取格式保持兼容。查银行收款账号这一动作提前套用登记格式。 |

**上线前要核对的范围**　编号、凭据索引和渠道编码是可公开给获权操作员的业务字段。任意历史编号若误用了真实银行号，需要由资料责任方先清查和处置。不能靠显示层改写编号或重算旧凭据解决。长数字规则也无法识别所有自由文本中的敏感资料。不得将这些数据录入无关字段。

## 升级前的原请求

[#82 的评审](https://github.com/ckanner/lp-mm/pull/82#discussion_r4905634143)指出，旧申请中含有 `1234-5678` 一类文本时，直接执行新准入规则会在核对成功回执前返回 `INVALID_CONFIG`。按号查询仍可用，原请求重试会失败。

[写入入口](../../backend/internal/adapters/postgres/ops_registry.go)先识别请求。符合旧版格式的申请可以重建原 `registry/v1` 指纹。仍由同一事务检查法人、操作员、权限、范围、操作号和完整报文。已成功的请求从保存的回执生成脱敏副本，银行揭示重放不会再返回账号。换报文返回 `OPERATION_MISMATCH`，失去权限或授权版本变化不返回旧回执。新编号必须通过当前准入校验，否则暂占的操作号随事务回滚。直接登记和本地初始化仍只接受当前规则。

[升级回归](../../backend/tests/integration/registry_upgrade_replay_test.go)的三个预期指纹来自在 `445d09b` 上成功写入的合成字典、银行户、收款人。测试在隔离库装载旧命令和回执，分别重试两遍，逐项核对原编号、动作、对象和公开字段，另查旧数据未变。还要拒绝换名称、换账号和另起新编号。[第一次揭示与重放](../../backend/internal/adapters/postgres/ops_registry_test.go)分开核验相同会话、不同会话、授权换版、范围收窄与其他操作员。

## 本地复验

[隔离库回归](../../backend/tests/integration/registry_privacy_test.go)写入旧字典、外部银行账户和收款方，核对有限授权、读目录、银行绑定、配置与操作审计、按原号重读、改名后旧值和显式查号。再次从保留的原件计算目标，与历史值相同。

- PostgreSQL 19 的 77 个顶层回归在 `-race -shuffle=on` 下通过。手写 Go 193 个文件、13,726 条语句全覆盖。13 个 Go 及 3 个数据库变异都命中对应断言。
- 前端 776 个用例、135 个手写源文件，语句、分支、函数和行均为 100%。22 个定向变异均检出。复核查号资格时先复现“复核 2026_1213”仍可点击的问题，再把校验提前到银行付款草稿。异常输入不会发起查号，改正后可继续原付款，普通入账仍可预览。
- [首轮远端完整变异](https://github.com/ckanner/lp-mm/actions/runs/49148413506/job/151189405803)在第 436 项漏检。旧测试改了银行户归属，名称仍带原归属，解码时已被拒绝，即使移除归属核对断言仍能通过。在相同提交的干净副本复现后，[先构造自洽名称并独立解码](../../web/apps/ops/test/unit/registry.test.ts)，再要求业务层拒绝归属、别名或币种不符的记录。新增别名与法币检查的反例。这组 6 项均已单独检出，未降低原门禁。
- 浏览器使用合成样例。首轮同名账户测试遗漏了首页字典请求，补上精确路径。再跑时 38 项通过，另 6 项付款场景在第二次填写已带值的文本框时定位失败。改用角色和完整无障碍名称定位，保留禁用、金额、错误提示与原号断言，6 项全部复跑通过。另看 390 px 下两个同名账户的选择和详情。同名样本不能代替正式名册。

```sh
sh scripts/with_pg19.sh sh -ec 'cd backend && go test -v -count=1 -race -shuffle=on -tags=integration,pgrestart -run "^(TestRegistry.*|TestOpsTradeAudit.*|TestQuoteAuditJourney|TestPayment.*|TestBoard.*|TestRecipient.*|TestDeposit.*)$" ./tests/integration'
PYTHONPATH=scripts python3 -B -c 'import mutate_go; mutate_go.bank_privacy()'
sh scripts/with_pg19.sh python3 -B -c 'from scripts import mutate_postgres as m; m.bank_privacy(m.probe)'
(cd web && pnpm run check && pnpm run e2e test/e2e/registryLive.spec.ts test/e2e/recipientsLive.spec.ts test/e2e/anchorCheckupLive.spec.ts test/e2e/targetingLive.spec.ts test/e2e/tradeAuditLive.spec.ts test/e2e/movementsLive.spec.ts --workers=1)
```
