# BG09 本机签名收款导入与登记

对应 T40、T43、T63。一个独立来源提交收款凭据，运营人员在「资金业务登记 → 待核对」核对后再入账。导入、重放、撤权和查回都不改变余额。已登记的凭据不再出现在待核对清单。撤权不会删除历史记录，也不会冲正已登记分录。

## 自行复验

在仓库根目录按[常驻环境](../../deploy/README.md)准备 Go、Node、pnpm、锁定依赖、PostgreSQL 19.0 工具和本机 Chrome 或 Playwright Chromium。执行 `mise run dev:receipt-check`。若 PG 工具在其他目录，请设置 `LPMM_TEST_PG_BIN` 为该版本 bin 的绝对路径。两项检查都用一次性私有目录和 Unix socket。浏览器检查占用回环端口 5474、8481，重建运营前端，避免同时构建同一份前端。

- [并发验收](../../scripts/check_receipt_races.py)从空策略开始，同时发起授权与撤权。撤权后新原件被拒绝。重新授权时并发查回必须等待同摘要事务结束。持有审计锁直到授权过期，验证新原件、重放和替换授权都回滚。
- [登记验收](../../scripts/check_receipts.py)在临时库重复迁移、开通测试商户、签名导入、撤权、重启并查回。随后用[真实运营页](../../web/test/receipt-browser.mjs)核对。1.26 与原件不符，预览返回 422 `EVIDENCE_MISMATCH`。改成 1.25 后必须确认 `EXCESS` 才能登记。只新增一笔，库存增加 1.25 USDT，商户待分配户减少 1.25 USDT，逐户核对其他余额未变。
- 两项都接入 [connected](../../scripts/ci_materials.sh)。首次过期测试沿用了预置流水而触发防重，现用独立流水。移除管理员互斥会重现空表撤权遗漏，移除摘要锁会重现并发回查过早返回。

## 常驻本机如何接入已有原件

仅适用于本地模拟集群。先由 `mise run dev` 完成迁移、初始化并保持数据库运行。已运行旧版本时按[服务说明](../../deploy/README.md)正常停服并以新版启动。导入端只接受该实例的 Unix socket，拒绝远端数据库参数、PG 环境变量、行情和测试网参数。请勿将验收签名当作真实到账证明。

```sh
runtime="${LPMM_DEV_ROOT:-$PWD/.local/services}"
"$runtime/lpmm" --runtime "$runtime" --action receipt-scope
```

1. `INSTANCE` 后的十六进制值是实例标识。独立核实来源公钥、客户、外部账户与版本、收款库存和该客户对应的待分配户。把**只含公钥的策略**放到该实例的 `receipt-policy.json`，目录 0700、文件 0600。一次只生效一份，替换后旧策略签发的原件不能再导入。签名方私钥不进入应用。
2. 设置 `SIGNED_ENVELOPE` 指向收到的签名文件。在私有终端执行下列命令。导入前自行计算摘要，便于命令被打断时查回。文件必须原样保存，不能自动在末尾添加换行。

```sh
"$runtime/lpmm" --runtime "$runtime" --action receipt-authorize
digest="$(shasum -a 256 < "$SIGNED_ENVELOPE" | awk '{print $1}')"
"$runtime/lpmm" --runtime "$runtime" --action receipt-import < "$SIGNED_ENVELOPE"
printf '%s\n' "$digest" | "$runtime/lpmm" --runtime "$runtime" --action receipt-lookup
```

3. 确认 `AUTHORIZED` 的摘要等于独立核过的策略摘要。`IMPORTED` 表示首次导入，`REPLAY` 表示同一原件已存在。`RECORDED` 仅确认两份可信凭据已入库。`NOT_FOUND` 表示该次查询未见已提交凭据。提交状态不明时先核原件、原摘要和审计，禁止换号重发或据此手工入账。
4. 用 `operator` 在[待核对收付](./BG09-pending.md)逐项复核后登记。如需停止接收，执行 `"$runtime/lpmm" --runtime "$runtime" --action receipt-disable`。确认 `DISABLED` 后仍可按原摘要查回。

## 来源协议与事务

按[签名校验实现](../../backend/internal/app/receipts/verify.go)的字段顺序编码为 UTF-8 紧凑 JSON，标量均为字符串。策略和信封各不超过 4096 字节。时间用 UTC 毫秒，形如 `2026-12-15T12:00:00.000Z`。十六进制一律小写。

| 对象 | 字段顺序与要求 |
| --- | --- |
| 策略 | `Instance, Entity, Verifier, Party, ExternalID, ExternalVersion, LedgerKey, Counter, Source, PublicKey, ValidFrom, ValidUntil`。固定 `issuer / receipt-source / user-credit`。公钥为 32 字节 Ed25519 原始值的十六进制。有效期含起点、不含终点。 |
| 原件 | `Policy, Kind, Currency, Network, Proof, Reference, Amount, OccurredAt, IssuedAt`。Policy 是策略原文 SHA-256。仅 `RECEIPT / USDT / ETHEREUM`。Proof 为凭据号，Reference 为 32 字节链上流水的十六进制。金额用精确十进制文本。发生时间不早于生效，签发时间不早于发生且不得超前。 |
| 信封 | `Receipt, Signature`。Receipt 是上行对象。签名输入为 `lpmm/receipt/v1`、一个 LF 和原件 JSON 依次拼接的字节。Signature 为 64 字节 Ed25519 签名的十六进制。回查使用完整信封原文的 SHA-256。 |

管理操作先取得策略表写锁，含首次空表。导入和回查共用同摘要事务锁。导入只读锁定策略，校验签名、主库时间、客户、账户归属、版本、渠道和冻结状态。成功审计、信封摘要、策略摘要及两份凭据在同一事务提交。业务拒绝先回滚至保存点再留拒绝记录。授权、首次导入和重放均在可能的审计等待之后复核主库时间。查回时不要求策略仍然有效。

导入角色 `lpmm_receipt` 不能登记账务，站点角色 `lpmm_app` 不能新增两类可信凭据。本机各进程由同一开发者管理，角色分工仅供联验。真实来源身份、密钥托管与轮换、账单原件和客户签收仍按[甲方清单](../01-甲方资料与确认清单.md)另验。本批没有向链上或交易所发起充提，也未启用生产通道。
