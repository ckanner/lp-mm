# BG10 · 换汇的本金和跨币手续费

[后台原稿](../../assets/PRD-LP-MM后台.md) TRF-02～05 要求登记已经完成的换汇，费用有自己的币种。原先页面只列可以转账的币种。若场所可以在账户内收 BTC 费用，但暂时关停 BTC 充提，财务就无法照实登记。

## 如何核对

- [登记页面](../../web/apps/ops/src/live/MovementEditor.tsx)先选转出和转入账户。两边本金仍要有有效通道。费用只能选本次的实际扣费账户，再按该户启用的[账本和币种](../../web/apps/ops/src/live/movementDraft.ts)列出支持精度的选项。换扣费账户重选币种和金额，换币种重填金额。
- 汇率按收到的本金除以转出的本金，明确显示方向，不含手续费。预览列出市场参考与偏差阈值，缺依据时显示未知。`5 bp` 仅为单测值。缺资料或余额不足须核对提示，不能靠确认跳过凭据与授权。
- 只登记和更正账务。系统不会发起银行转账、链上交易或场所付款。B6 同链两侧共用同一哈希时的防重范围、正式汇率偏差阈值仍待对方确认，TRF-02、TRF-04 保留待定。

## 复现与验收

在同一个模拟场所，USDT 收款用新账本，BTC 手续费用已有账本。停用 BITCOIN 网络，保留 ETHEREUM 网络。转出 20 USD、到账 19.98 USDT，另外扣 0.00001 BTC。页面显示 1 USD = 0.999 USDT。

| 币种 | 借方 | 贷方 |
|---|---|---|
| USD | 交易户 20 | 银行户 20 |
| USDT | 场所收款户 19.98 | 交易户 19.98 |
| BTC | 费用户 0.00001 | 场所原扣费户 0.00001 |

1. [浏览器](../../web/test/e2e/movementsLive.spec.ts)在 360、390、768、1024、1280、1440 宽度下用键盘核对收款方、两笔账本键、六行分录和确认限制，再取消登记。这里用模拟接口，浏览器路径到预览为止。
2. [PG19 集成](../../backend/tests/integration/movements_test.go)以独立凭据核实。把费用账本换成收款账本，预览返回 `EVIDENCE_MISMATCH`。正确登记后六行与预览一致，手续费只归 `spot` 的 BTC 项。按另一场所或 USDT 筛选均为空。
3. [OB05](../../backend/tests/integration/ops_funds_acceptance_test.go)原有同币四行核对继续保留。跨币场景另存更正依据，冲正逐行交换借贷、反转符号，原件分录不变，两单互链。原申请重试返回相同回执，换号再冲返回 `ALREADY_REVERSED`。各户余额复原。费用同日净额为零，跨日保留正负记录。
4. 分别注入错选账本、错误费用币种、反向扣费、漏掉场所或币种筛选、忽略冲正方向。验证定向测试能拒绝错误。独立浏览器冲正与外部账单复核仍需另行验收。

`sh scripts/with_pg19.sh` 使用本地 PostgreSQL 19 一次性库。按 [T04～T06](T04-T06.md) 准备环境后从仓库根目录运行。

```sh
sh scripts/with_pg19.sh sh -c 'cd backend && go test -race -count=1 -shuffle=on -tags=integration -run "^Test(PaymentBankToVenueWithFeeAsset|OpsAcceptance(Concurrent)?TransferReversal|BooksFee.*)$" ./tests/integration'
(cd web && pnpm run check && pnpm run e2e test/e2e/movementsLive.spec.ts --workers=1)
```
