# T39 · 以外部成交号反查原单

## 要解决的问题

对账人员从交易回报复制一条成交号，应该能按原文查到获授权的订单、未决余量和入账凭证。原来入账允许 128 个字符，运营入口只接受 64 位短号，还会把斜杠当成路径。用本地合成的 128 位成交号复现了入口拒绝以及 HTTPS 查询返回 404。

## 如何使用

1. 在运营站打开「订单穿透」，粘贴完整编号，按回车。首位为英文字母或数字，其后还接受 `_ . / : -`，总计 1～128 个字符。保留大小写。不得附加空格、预先转义或自行截短。
2. 查到同名成交涉及多个客户单时，用外单编号或凭证编号进一步确定。不要用币对、时间或金额猜测订单。多页数据按[大单追溯](./T39-trace-pages.md)核对，未收齐时不展示。
3. 成交号、分录号或凭证号命中明细时，可按「定位首个匹配项」跳转到高亮位置。查询本身不移动输入焦点。编辑编号即撤下旧结果。授权改变后须重新读取。
4. 追溯只读。查不到记录、回报冲突或外单未决时，保持原占用，按原号核查。不得凭查询页面重发或释放。

## 接口与可见范围

普通短号保留 `GET /ops/v1/traces/{id}`。长号或带分隔符的编号走 `GET /ops/v1/traces?reference=…`。例如 `AB.9:x/7` 在查询串写作 `reference=AB.9%3Ax%2F7`。前端按单个参数编码，[入口](../../backend/internal/adapters/httpapi/ops_console.go)只解码一次，两个入口共用同一查询和审计。未改变资金登记、核销和外单写操作的编号规则。

| 条件 | 结果 |
|---|---|
| 运营或只读运营，具备 `RISK_READ`、`OPS_ALL_PARTIES` 和 `OPS_ALL_ACCOUNTS` | 可在本法人范围内查询客户订单和交易腿 |
| 另有 `EXTERNAL_READ` | 可查外单、成交及其凭证 |
| 另有 `CASH_READ` | 可查客户分录、收付凭证。外单分录还需 `EXTERNAL_READ` |
| 另有 `RECON_READ` | 可查关联对账批次 |
| 缺号、重号参数、二次转义、超长、非法字符或混用两个入口 | 400。不得退回模糊搜索 |
| 有基础权限但授权范围内没有对应事实 | 404。不能借明细号探知受限记录 |
| 多单同名或续页换号、换版本 | 409。检查原号或从首页重新查询。即使两个编号对应同一张单也不能交替续页 |

## 回归与边界

- [契约](../../contracts/operations.openapi.json)和[离线断言](../../tests/test_ops_trace_contract.py)分别保留 `readTrace` 与 `readTraceByReference`，核对授权、参数、游标与响应。复审发现只写基础授权容易误导接入方，已在两处操作说明中补全法人范围及分项授权。
- [PG19 与 HTTPS](../../backend/tests/integration/ops_trace_reference_test.go)从空库生成 560 笔分批成交，第一笔含点号、冒号和斜杠，正好 128 个字符。核验原文、首页与次页、同单换号拒绝、少一位未找到、多一位不合法、受限账号不可反查及逐页访问审计。0.1944 BTC 仍在途。
- [前端用例](../../web/test/e2e/traceReferencesLive.spec.ts)以 390 像素的只读账号和 1280 像素的操作账号，验证 400 笔分三页、非法输入不发请求、原文续页、键盘定位和收回授权。另有 4 个 Go、9 个前端定向变异，覆盖必填、原文与编码、角色、游标及定位等边界。
- 本机临时夹具另外导出 6 份上述合成 HTTPS 响应，逐份按契约校验。最大 50,648 字节，共 2,242 条明细。正式页面用测试会话回放这 6 页响应，390 和 1280 像素均按原号查到 560 笔成交、1,122 对分录和 560 份凭证。键盘定位长号后页面无横向溢出。临时数据不进入仓库，未接入真实账号或场所。

复验时按 [T02](./T02.md) 与 [数据库准备](./T04-T06.md) 使用锁版工具。

```sh
python3 -B scripts/operations.py
python3 -B -m unittest discover -s tests -p test_ops_trace_contract.py
(cd backend && go test -race -count=1 -run '^TestOpsListener$' ./internal/adapters/httpapi)
sh scripts/with_pg19.sh sh -c 'cd backend && go test -race -count=1 -tags=integration -run "^TestOpsTrace(Large|Reference)?$" ./tests/integration'
(cd web && pnpm run check && pnpm run e2e --workers=1 test/e2e/traceReferencesLive.spec.ts)
```
