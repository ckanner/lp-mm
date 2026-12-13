# T38 · 两人改同一版配置

[验收项 OB12](./BG15-T45.md) 原有的参数联校继续运行。本例单独验证两名有权人员同时修改同一资源。另见[候选替换与重新审批](./T43-materials.md#第二阶段验收步骤)和[同笔资金并发](./BG15-contention.md)。

## 场景与预期

在完成 00001～00033 的临时 PostgreSQL 19 上，先导入批准的规则。两名具备交易负责人资格的运营操作者分别登录，以独立身份、会话、数据库连接和操作编号读取同一条做空持仓带。双方都看到第 1 版、值 0。甲提交 0.1，乙提交 0.2。两项均在可选范围内，不能依靠拒绝越权或同号防重来通过本例。

| 检查时点 | 验收证据 |
|---|---|
| 提交前 | 第三条连接暂缓写入回执。PostgreSQL 先报告甲等第三条连接，再报告乙等甲，并确认两人都已进入规则更新路径。此时可见两条准入记录，规则仍为 1 版，未见业务命令和回执 |
| 解除等待 | 甲得到成功回执，记录主体、规则键、0 → 0.1、版本 2 与原因。乙收到 `VERSION_CONFLICT` 和当前版本 2，没有业务回执 |
| 冲突后 | 乙重新读取看到甲的变更、时间、2 版及值 0.1。甲同号重放和查询均得到原回执。乙以两个操作号分别查询，都拿不到甲的私有回执或未提交结果 |
| 交叉复核 | 两人分别有各自的请求号、地址、准入与终态。配置日志仅一条成功变更，操作日志能按乙筛出一次拒绝。数据库只有一份新增规则版本、一个业务命令和一张回执 |

这里用阻塞关系固定先后顺序。真实业务没有人员优先级，先提交者以实际事务顺序为准。冲突后应取回当前值，再由人决定是否重新提交。

## 复跑

[集成用例](../../backend/tests/integration/ops_config_contention_test.go)使用真实会话与运营应用入口。准备好 [Go、PG19 和工具](./T04-T06.md) 后，在仓库根目录执行。

```sh
set -eu
sh scripts/with_pg19.sh sh -ec 'cd backend && go test -tags=integration -race -shuffle=on -count=2 -run "^TestOpsAcceptanceConcurrentConfig$" ./tests/integration'
sh scripts/with_pg19.sh env PYTHONPATH=scripts python3 -B -c 'import mutate_postgres as m; m.simultaneous_rules()'
sh scripts/with_pg19.sh sh scripts/check_ops.sh
```

这组证据没有两个浏览器经 HTTP 同时提交。正式账号、负责人范围、操作分工、规则值和现场试用仍待甲方确认。演示数字不作为交易参数。
