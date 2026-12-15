# T40、T63　独立收付、逐笔对账与分次核销

本机模拟环境沿用 [BG09 的独立签名、授权、撤权与查回](./BG09-import.md)。凭据描述**已经发生**的一笔收款或付款。导入只登记原件，运营核对后才能入账。对账追加本次观察，不发起转账、不自动核销、不给客户放额。B4、B6 和 ORDER-14 回签前，继续以[双侧履行](./T13-T60.md)为释放条件。

## 先核原件，再核履约单

用新版服务执行常驻环境迁移。在本机 0700 目录准备只含公钥的 0600 策略文件。先按 [BG09](./BG09-import.md#常驻本机如何接入已有原件) 校验实例、来源公钥与账户，使用独立签发的原件。一次只启用一个策略，换方向、币种或目标前须替换策略并重新授权。

```sh
runtime="${LPMM_DEV_ROOT:-$PWD/.local/services}"
digest="$(shasum -a 256 < "$SIGNED_ENVELOPE" | awk '{print $1}')"
"$runtime/lpmm" --runtime "$runtime" --action receipt-authorize
"$runtime/lpmm" --runtime "$runtime" --action receipt-import < "$SIGNED_ENVELOPE"
printf '%s\n' "$digest" | "$runtime/lpmm" --runtime "$runtime" --action receipt-lookup
printf '%s\n' "$digest" | "$runtime/lpmm" --runtime "$runtime" --action receipt-reconcile
```

最后一条按顺序返回**状态、信封 SHA-256、原币剩余金额、候选履约单、核对号**。剩余金额为正数或零，方向以原件为准。没有唯一可提示的候选时用 `-`。不存在者只返回 `NOT_FOUND` 与摘要。查回不明须先核原文件、摘要和审计，不能换号补录。已导入原件在撤权或重启后仍可反复对账。

| 状态 | 运营下一步 |
|---|---|
| `PENDING` | 进入「资金业务登记 → 待核对」，用完整的 `P-` 核对号核实同一组。核对客户、方向、账户、币种、网络、金额和时点。回到「查看已登记 → 新增登记」，从独立原件填写流水和凭据号。错额时返回核对，不能改签或强行提交 |
| `UNMATCHED`、`AMBIGUOUS` | 已入账，当前无匹配或不止一笔。核对预收、分次收付或同额订单，按「订单穿透」取得真实履约单。未收足的应收侧不会产生对应付款建议 |
| `READY`、`PARTIAL` | `READY` 给出唯一等额候选。`PARTIAL` 为已核销一部分，余款恰好唯一匹配才附候选。先比对原订单，再进入「履约核销」，选择凭据、填本次金额和原因，复核确认。每次都用原摘要重查并核对占用 |
| `ALLOCATED`、`SETTLED` | 前者仅此凭据已用完。后者要求相关履约单双边付清且实际已释放。不能把一侧余款为零当作客户已结清 |
| `REVIEW`、`REVERSED`、`MISMATCH` | 分别核查复核或待冲正、已冲正、登记链路或分录不一致。停止照此核销，按[原凭证与更正记录](./BG08-rebook.md)追查。按原摘要重查保留旧结果。更正原件和授权另取，不自动生成 |

[对账查询](../../backend/internal/bootstrap/receipt_reconcile.go)按签名导入索引核对两类凭据，再在同一数据库快照核对收付方向、客户、精确金额、登记凭证、逐币借贷两行、分次核销与冲正。仅对同一法人、同一机构、同币同方向、未逾期且无复核标记的履约单给提示。金额必须等于该侧剩余值，付款还须已收齐。正式核销仍执行服务端权限、原凭据、版本和可分配额检查。每次有效对账向 `lpmm_receipt_checks` 追加独立记录。页面的经办记录与操作号仍由原登记和核销接口留存。

## 原件协议

无 `Route` 的旧策略只允许 v1 的 `RECEIPT / USDT / ETHEREUM`。v2 保留原件和信封字段，在策略的 `ValidUntil` 后追加非空对象 `Route`。按下表顺序提供全部六个字符串，策略与原件仍采用[严格紧凑 JSON](../../backend/internal/app/receipts/verify.go)。签名输入改为 ASCII 的 `lpmm/receipt/v2`、一个 LF 和原件 JSON 字节。原件的 `Policy` 必须是完整新策略原文的 SHA-256，旧签名不能跨版本复用。

| Route 字段顺序 | 收款 | 已付款 |
|---|---|---|
| Kind | RECEIPT，原件 Amount 为正 | DELIVERY，原件 Amount 为负 |
| Currency、Network | BTC/BITCOIN、ETH/ETHEREUM、USDT/ETHEREUM | 同左，仍须已开通账户和网络 |
| RecipientID、RecipientVersion、TargetRef | 均为空串，策略顶层 Source 为 user-credit | 启用的客户收款方 ID、版本、独立核对的[目标摘要](../../backend/internal/app/registry/prepare.go)，策略顶层 Source 为空串 |

不要把链上原始地址或银行账号写进信封。付款还在注册表共享锁内检查收款人、客户归属、渠道、网络、币种、版本及生效时间。导入角色只读必要的白名单字段，不读完整地址、余额或分录。默认环境只配置 BTC 和 USDT，协议支持 ETH 不表示本地已为 ETH 开户。本次未接生产资金来源、银行原件、自动链上认领或真实付款。

## 隔离验收

执行 `mise run dev:receipt-check`。使用一次性 PostgreSQL 19，回环端口 8480、8481、5474 和本地合成报价。先按 [并发脚本](../../scripts/check_receipt_races.py) 验证授权、撤权、防重、并发查回和有效期。随后[独立签名与主库复核](../../scripts/check_receipts.py)及[运营浏览器](../../web/test/receipt-browser.mjs)验证以下同一条链路。

1. 客户经平台 API 成交 0.05 BTC，应收 3,503.5 USDT。另一个商户收到 1.25 USDT。付款策略更换目标摘要或收款人版本即使独立签名正确仍被拒。新增 BTC 收款原件始终保持未登记。
2. 对照 `P-` 核对号。运营把 1.25 误填成 1.26 的预览必须被拒。按原额确认后，登记客户收款和已付 BTC，两笔均有凭证。核销前先检查付款侧没有提前匹配。
3. 按 1,000 和 2,503.5 分两次核收，再按 0.02 和 0.03 分两次核付。前三次保持全部占用，第四次才释放，日累计不回退。重启后按原摘要核对两笔 `SETTLED`、一笔独立未匹配余额、另一笔 BTC 仍待登记，核实逐账户净变化、核销事件、唯一释放和审计。
4. 首次联验时客户退出沿用了交易专用请求头，服务按契约拒绝。脚本已移除退出请求的 `X-Account-ID` 并重跑。本批仍需真实外部账单、正式授权和财务验收。
