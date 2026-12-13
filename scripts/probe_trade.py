"""Run from the repository root or web/. Mutate a disposable copy, never the checkout."""

import argparse
import json
import shutil
import subprocess
import tempfile
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
from pathlib import Path
from threading import Event


CASES = [
    ("apps/ops/src/live/policy.ts", "!!row.actor === !!row.updatedAt", "true", "apps/ops/test/unit/policy.test.tsx", "真实规则快照"),
    ("apps/ops/src/live/policy.ts", "!!row.bookInvalid === row.legs.some((leg) => !!leg.bookInvalid)", "true", "apps/ops/test/unit/policy.test.tsx", "在用币对分别"),
    ("apps/ops/src/live/policy.ts", "!leg.bookInvalid || leg.blocked", "true", "apps/ops/test/unit/policy.test.tsx", "在用币对分别"),
    ("apps/ops/src/live/inspection.ts", "if (row.code === \"BOOK_INVALID\")", "if (false)", "apps/ops/test/unit/checkup.test.tsx", "盘口异常精确"),
    ("apps/ops/src/live/ruleTargets.ts", "target.code === \"BOOK_INVALID\"", "false", "apps/ops/test/unit/ruleTargets.test.tsx", "在用币对跨页"),
    ("apps/ops/src/live/Checkup.tsx", "BOOK_INVALID: { page: \"activePairs\" }", "BOOK_INVALID: { page: \"settings\" }", "apps/ops/test/unit/checkup.test.tsx", "盘口异常精确"),
    ("apps/ops/src/live/PolicyBoard.tsx", "leg.bookInvalid ? \"盘口异常，报价受阻\"", "false ? \"盘口异常，报价受阻\"", "apps/ops/test/unit/policyBoard.test.tsx", "有健康场所"),
    ("apps/ops/src/live/PolicyBoard.tsx", "row.actor.startsWith(\"ACTOR-REF-\")", "false", "apps/ops/test/unit/policyBoard.test.tsx", "旧版来源引用"),
    ('apps/ops/src/live/transactions.ts', 'issue.code === "REPORT_TOO_LARGE"', 'false', 'apps/ops/test/unit/approvedValues.test.tsx', '超长变更只凭'),
    ('apps/ops/src/live/transactions.ts', 'issue.operationId === pointer.operationId', 'true', 'apps/ops/test/unit/approvedValues.test.tsx', '超长变更只凭'),
    ('apps/ops/src/live/transactions.ts', 'command.row.detail &&', 'true &&', 'apps/ops/test/unit/approvedValues.test.tsx', '超长变更只凭'),
    ('apps/ops/src/live/transactions.ts', 'reply.status === 422 &&\n          issue.code === "REPORT_TOO_LARGE"', 'issue.code === "REPORT_TOO_LARGE"', 'apps/ops/test/unit/approvedValues.test.tsx', '超长变更只凭'),
    ("apps/ops/src/live/ruleTargets.ts", "!venue || row.venue === venue", "true", "apps/ops/test/unit/ruleTargets.test.tsx", "结构化体检定位"),
    ("apps/ops/src/live/ruleTargets.ts", "!venue || row.venue === venue", "row.venue === venue", "apps/ops/test/unit/ruleTargets.test.tsx", "结构化体检定位"),
    ("packages/contracts/src/approvedValues.ts", "row.always === (row.sessions.length === 0)", "(!row.always || !row.sessions.length)", "apps/ops/test/unit/approvedValues.test.tsx", "营业和暂停"),
    ("apps/ops/src/live/selectionFacts.ts", "if (zone === \"UTC\") return label;", "if (zone) return label;", "apps/ops/test/unit/approvedValues.test.tsx", "夏令时回拨时区分"),
    ("packages/contracts/src/approvedValues.ts", "^[a-f0-9]{64}$", "^[a-fA-F0-9]{64}$", "apps/ops/test/unit/approvedValues.test.tsx", "整笔核对"),
    ("packages/contracts/src/approvedValues.ts", "&& data.current.value === value", "&& true", "apps/ops/test/unit/approvedValues.test.tsx", "整笔核对"),
    ("packages/contracts/src/approvedValues.ts", "data.options.length === options.length && ", "", "apps/ops/test/unit/approvedValues.test.tsx", "整笔核对"),
    ("packages/contracts/src/approvedValues.ts", "data.options.length === options.length && options.length <=", "data.options.length === options.length || options.length <=", "apps/ops/test/unit/approvedValues.test.tsx", "整笔核对"),
    ("packages/contracts/src/approvedValues.ts", "? 128 : 32", "? 129 : 32", "apps/ops/test/unit/approvedValues.test.tsx", "整笔核对"),
    ("packages/contracts/src/approvedValues.ts", "sameKind(kind, entry) && ", "", "apps/ops/test/unit/approvedValues.test.tsx", "整笔核对"),
    ("packages/contracts/src/approvedValues.ts", "id(entry.value) === options[i]", "options.includes(entry.value)", "apps/ops/test/unit/approvedValues.test.tsx", "整笔核对"),
    ("packages/contracts/src/approvedValues.ts", "next > previous", "next >= previous", "apps/ops/test/unit/approvedValues.test.tsx", "旧五档"),
    ("packages/contracts/src/approvedValues.ts", "extra >= bps", "extra >= 0n", "apps/ops/test/unit/approvedValues.test.tsx", "旧五档"),
    ("packages/contracts/src/approvedValues.ts", "extra < 10000n", "extra <= 10000n", "apps/ops/test/unit/approvedValues.test.tsx", "旧五档"),
    ("packages/contracts/src/approvedValues.ts", "entry.tiers.length <= 4", "entry.tiers.length <= 5", "apps/ops/test/unit/approvedValues.test.tsx", "旧五档"),
    ("packages/contracts/src/approvedValues.ts", "data.tiers.length >= 1", "data.tiers.length >= 0", "apps/ops/test/unit/approvedValues.test.tsx", "旧五档"),
    ("packages/contracts/src/approvedValues.ts", "multiplier: positive", "multiplier: amount", "apps/ops/test/unit/approvedValues.test.tsx", "旧五档"),
    ("packages/contracts/src/approvedValues.ts", "row.start > \"1970", "row.start >= \"1970", "apps/ops/test/unit/approvedValues.test.tsx", "营业和暂停"),
    ("packages/contracts/src/approvedValues.ts", "end <= row.start && ", "", "apps/ops/test/unit/approvedValues.test.tsx", "营业和暂停"),
    ("packages/contracts/src/approvedValues.ts", "row.start < row.end", "row.start <= row.end", "apps/ops/test/unit/approvedValues.test.tsx", "营业和暂停"),
    ("packages/contracts/src/approvedValues.ts", "row.always === (row.sessions.length === 0)", "true", "apps/ops/test/unit/approvedValues.test.tsx", "营业和暂停"),
    ("packages/contracts/src/approvedValues.ts", "row.zone === \"UTC\" && ", "", "apps/ops/test/unit/approvedValues.test.tsx", "营业和暂停"),
    ("packages/contracts/src/approvedValues.ts", "value > 0 && value <= 1000", "value >= 0 && value <= 1000", "apps/ops/test/unit/approvedValues.test.tsx", "营业和暂停"),
    ("packages/contracts/src/approvedValues.ts", "value <= 1000", "value <= 1001", "apps/ops/test/unit/approvedValues.test.tsx", "营业和暂停"),
    ("packages/contracts/src/policyboard.ts", "!!checked.detailFingerprint ===", "true || !!checked.detailFingerprint ===", "apps/ops/test/unit/approvedValues.test.tsx", "旧配置写入口"),
    ("apps/ops/src/live/policy.ts", "!!row.detail === (!!filter.id && w.needsDetail(row.kind))", "true", "apps/ops/test/unit/approvedValues.test.tsx", "整笔核对"),
    ("apps/ops/src/live/policy.ts", "&& !data.nextCursor", "&& true", "apps/ops/test/unit/approvedValues.test.tsx", "整笔核对"),
    ("apps/ops/src/live/policy.ts", "(!w.needsDetail(row.kind) || !!row.detail)", "true", "apps/ops/test/unit/approvedValues.test.tsx", "旧配置写入口"),
    ("apps/ops/src/live/policy.ts", "detailFingerprint: row.detail.fingerprint", "detailFingerprint: \"f\".repeat(64)", "apps/ops/test/unit/approvedValues.test.tsx", "旧配置写入口"),
    ("apps/ops/src/live/policy.ts", "row.sensitive && row.source", "row.source", "apps/ops/test/unit/approvedValues.test.tsx", "具名配置必须"),
    ("apps/ops/src/live/policy.ts", "!!row.subject && row.pair.includes(\"/\")", "!!row.subject", "apps/ops/test/unit/approvedValues.test.tsx", "具名配置必须"),
    ("apps/ops/src/live/policy.ts", "!!row.venue && row.instrument.includes(\"/\")", "!!row.venue", "apps/ops/test/unit/approvedValues.test.tsx", "具名配置必须"),
    ("apps/ops/src/live/transactions.ts", "!/^(?:RATING|QUOTE_TEMPLATE|SCHEDULE)-/.test(command.input.resourceId)", "true", "apps/ops/test/unit/approvedValues.test.tsx", "旧配置写入口"),
    ("apps/ops/src/live/Catalogue.tsx", "!governed &&", "true &&", "apps/ops/test/unit/liveAdmin.test.tsx", "机构评级和报价模板旧"),
    ("apps/ops/src/live/Catalogue.tsx", "context.open(\"rules\", row.resourceId)", "context.open(\"rules\", \"\")", "apps/ops/test/unit/liveAdmin.test.tsx", "机构评级和报价模板旧"),
    ("apps/ops/src/live/PolicyBoard.tsx", "(w.needsDetail(row.kind) && !row.detail)", "false", "apps/ops/test/unit/approvedValues.test.tsx", "具名列表选中"),
    ("apps/ops/src/live/PolicyBoard.tsx", "section: row.section,", "section: \"venues\",", "apps/ops/test/unit/approvedValues.test.tsx", "具名列表选中"),
    ("apps/ops/src/live/PolicyBoard.tsx", "evidenceScope={value}", "evidenceScope={\"\"}", "apps/ops/test/unit/approvedValues.test.tsx", "复核页同时"),
    ("apps/ops/src/live/selectionFacts.ts", "${tier.extraBps} 基点", "${tier.through} 基点", "apps/ops/test/unit/approvedValues.test.tsx", "复核页同时"),
    ("apps/ops/src/live/selectionFacts.ts", "${option.multiplier} 倍", "1 倍", "apps/ops/test/unit/approvedValues.test.tsx", "复核页同时"),
    ("apps/ops/src/live/selectionFacts.ts", "boundary(period.end)", "boundary(period.start)", "apps/ops/test/unit/approvedValues.test.tsx", "复核页同时"),
    ("apps/ops/src/live/BooksPanel.tsx", "!!row.linkCount && reverse &&", "false &&", "apps/ops/test/unit/journalLinks.test.tsx", "大单关联翻组"),
    ("apps/ops/src/live/BooksPanel.tsx", "row.reverses ? \"查看原凭证\"", "false ? \"查看原凭证\"", "apps/ops/test/unit/journalLinks.test.tsx", "大单关联翻组"),
    ("apps/ops/src/live/BooksPanel.tsx", "referenceType: \"JOURNAL\", reference: reverse", "referenceType: \"JOURNAL\", reference: row.id", "apps/ops/test/unit/journalLinks.test.tsx", "大单关联翻组"),
    ("apps/ops/src/live/BooksPanel.tsx", "const reverse = row.reverses || row.reversedBy", "const reverse = row.reverses", "apps/ops/test/unit/journalLinks.test.tsx", "大单关联翻组"),
    ("packages/operations/src/settlement.ts", "scale >= 0 &&\n    !fiat.has(source.asset)", "!fiat.has(source.asset)", "packages/operations/test/unit/settlementPanel.test.tsx", "精度尾款只能"),
    ("packages/operations/src/settlement.ts", "!fiat.has(source.asset) &&", "", "packages/operations/test/unit/settlementPanel.test.tsx", "精度尾款只能"),
    ("packages/operations/src/settlement.ts", "!!source.journal &&\n    !source.correction &&", "!source.correction &&", "packages/operations/test/unit/settlementPanel.test.tsx", "精度尾款只能"),
    ("packages/operations/src/settlement.ts", "!source.correction &&\n    !!units", "!!units", "packages/operations/test/unit/settlementPanel.test.tsx", "精度尾款只能"),
    ("packages/operations/src/settlement.ts", "!!units(source.maximum, source.scale) &&", "", "packages/operations/test/unit/settlementPanel.test.tsx", "精度尾款只能"),
    ("packages/operations/src/settlement.ts", "units(source.maximum, scale) === undefined &&", "", "packages/operations/test/unit/settlementPanel.test.tsx", "精度尾款只能"),
    ("packages/operations/src/settlement.ts", "/[1-9]$/.test(source.maximum)", "true", "packages/operations/test/unit/settlementPanel.test.tsx", "精度尾款只能"),
    ("packages/operations/src/settlement.ts", "hasExactRemainder(source) || (scale", "(scale", "packages/operations/test/unit/settlementPanel.test.tsx", "精度尾款只能"),
    ("apps/ops/src/live/Settlement.tsx", "maximum === remaining || row.maximum === side.open", "true", "apps/ops/test/unit/fundingPages.test.tsx", "微量尾款必须"),
    ("apps/ops/src/live/Settlement.tsx", "maximum === remaining || row.maximum === side.open", "row.maximum === side.open", "apps/ops/test/unit/fundingPages.test.tsx", "微量尾款必须"),
    ("apps/ops/src/live/Settlement.tsx", "full ? row.maximum : typed", "typed", "apps/ops/test/unit/fundingPages.test.tsx", "微量尾款必须"),
    ("apps/ops/src/live/Settlement.tsx", "readOnly={full}", "readOnly={false}", "apps/ops/test/unit/fundingPages.test.tsx", "微量尾款必须"),
    ("apps/ops/src/live/Settlement.tsx", "full || allowed(row, value)", "allowed(row, value)", "apps/ops/test/unit/fundingPages.test.tsx", "微量尾款必须"),
    ("apps/ops/src/live/MovementEditor.tsx", "customer(form.kind) && allParties && listed", "customer(form.kind) && listed", "apps/ops/test/unit/movementViews.test.tsx", "全域客户可"),
    ("apps/ops/src/live/MovementEditor.tsx", "!Object.hasOwn(clients, form.party)", "false", "apps/ops/test/unit/movementViews.test.tsx", "全域客户可"),
    ("apps/ops/src/live/MovementEditor.tsx", "change(clear(form.kind));", "", "apps/ops/test/unit/movementViews.test.tsx", "全域客户可"),
    ("apps/ops/src/live/MovementEditor.tsx", "allParties && (manual || !listed)", "allParties && !listed", "apps/ops/test/unit/movementViews.test.tsx", "全域客户可"),
    ('packages/operations/src/settlement.ts', '!!units(amount, inputScale(source)) &&', '', 'packages/operations/test/unit/settlementPanel.test.tsx', '核销不能借历史读精度'),
    ('packages/operations/src/settlement.ts', 'if (currency === "USDT") return 6', 'if (currency === "USDT") return 18', 'apps/ops/test/unit/fundingPages.test.tsx', '同凭据多页不拼账'),
    ('packages/operations/src/settlement.ts', 'if (currency === "BTC") return 8', 'if (currency === "BTC") return 18', 'packages/operations/test/unit/settlementPanel.test.tsx', '核销不能借历史读精度'),
    ('apps/ops/src/live/reconChecks.ts', '&& row.field === "FROZEN"', '&& false', 'apps/ops/test/unit/reconChecks.test.tsx', '同额收款不能核实冻结差异'),
    ('apps/ops/src/live/reconWrites.ts', 'action.input.journalId === undefined || acceptsPosting(row)', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '同额收款不能核实冻结差异'),
    ('apps/ops/src/live/reconChecks.ts', '!row.verification.journalId || acceptsPosting(row)', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '同额收款不能核实冻结差异'),
    ('apps/ops/src/live/ReconRows.tsx', '(bank || posting) &&', 'true &&', 'apps/ops/test/unit/reconViews.test.tsx', '冻结差异只能提交独立依据'),
    ('apps/ops/src/live/PolicyBoard.tsx', 'instant(at, row.lastHealthyAt)', 'instant(at, row.lastMarketAt)', 'apps/ops/test/unit/policyBoard.test.tsx', '在用币对保留'),
    ('apps/platform/src/live/DealerHost.tsx', 'blocked && !item', 'false', 'apps/platform/test/unit/dealerHost.test.tsx', '停发后刷新页面'),
    ("trade.ts", "journal(subject).reject(id);", "void id;", "trade.test.ts", "卸载后只解除"),
    ("pricing.ts", "denominator - 1n", "0n", "pricing.test.ts", "精确累计分档"),
    ("trade.ts", "if (abort.signal.aborted) return;", "", "trade.test.ts", "用户撤销时中止读取"),
    ("trade.ts", "BigInt(response.revision) < BigInt(previous.quote.revision)",
     "false", "trade.test.ts", "过时询价与刷新回滚"),
    ("trade.ts", "if (!isLive(secondsLeft(clock))) return;", "", "trade.test.ts", "到期瞬间"),
    ("trade.ts", 'if (stage.kind !== "ready" || current.current !== stage) return;',
     'if (stage.kind !== "ready") return;', "trade.test.ts", "发单前在同一批次锁定主体"),
    ("trade.ts", "if (active.current) unknown(id);",
     'if (active.current) change({ kind: "draft" });', "trade.test.ts", "超时、查空"),
    ("Dealer.tsx", "trade.clear();", "", "workbench.test.tsx", "询价流授权范围更新"),
    ("archive.ts", "const checked = decodeReceipt(JSON.stringify(receipt), { quantity: 18, price: 18, amount: 18 });",
     "const checked = receipt;", "orders.test.tsx", "客户确认单固定十个字段"),
    ("archive.ts", "content !== csv && content !== csv.slice(1)", "false", "orders.test.tsx", "客户确认单固定十个字段"),
    ("Orders.tsx", "if (signal.aborted) return;", "", "orders.test.tsx", "授权版本更换取消在途文件"),
    ("Orders.tsx", "if (receipt.clientOrderId !== id)", "if (false)", "orders.test.tsx", "查空、错号和限频"),
    ("Orders.tsx", "if (receipt.orderId === orderId)", "if (true)", "orders.test.tsx", "只读无导出权限"),
    ("Orders.tsx", 'value.code === "FORBIDDEN"', "false", "orders.test.tsx", "下载时重新请求"),
    ("archive.ts", "value.toISOString().slice(0, 10) !== day", "false", "orders.test.tsx", "日历使用 UTC"),
    ("trade.ts", ' || stage.kind === "loading"', "", "trade.test.ts", "用户撤销时中止读取"),
    # T32
    ('manual.ts', 'offered < limit', 'false', 'trader.test.tsx', '两方向成本红线'),
    ('manual.ts', 'distance * 10000n > base', 'distance * 10000n >= base', 'trader.test.tsx', '偏离闭区间'),
    ('manual.ts', 'received.expiresAt <= original.expiresAt', 'true', 'trader.test.tsx', '不延长原有效期'),
    ('trade.ts', '(derive && !derive.valid(response))', 'false', 'trader.test.tsx', '异常派生价失效'),
    ('control.ts', '!required.every((id) => ids.has(id))', 'false', 'trader.test.tsx', '全部必需执行端回执'),
    ('control.ts', 'current.commandId !== next.commandId', 'false', 'trader.test.tsx', '正确指令'),
    ('control.ts', 'Date.parse(node.at) >= Date.parse(control.requestedAt)', 'true', 'trader.test.tsx', '全部必需执行端回执'),
    ('TraderDesk.tsx', 'BigInt(snapshot.revision) <= revision.current', 'false', 'trader.test.tsx', '风险快照保留最后可信时点'),
    ('Dealer.tsx', 'if (blocked)', 'if (false)', 'trader.test.tsx', '停发响应丢失后立刻阻止新增'),
    # T38
    ('packages/operations/src/configuration.ts', 'if (row.disabled) return row.disabled;', '', 'packages/operations/test/unit/configuration.test.tsx', '许可范围校验'),
    ('packages/operations/src/Console.tsx', 'identity.write.includes(item.id)', 'true', 'packages/operations/test/unit/configuration.test.tsx', '角色与动作同时校验'),
    ('packages/operations/src/Console.tsx', 'BigInt(result.current.revision) < BigInt(current.revision)', 'false', 'packages/operations/test/unit/configuration.test.tsx', '服务端旧版响应'),
    ('packages/operations/src/useOperation.tsx', 'if (pending.current) return;', '', 'packages/operations/test/unit/configuration.test.tsx', '两次读取只派发一次'),
    ('packages/operations/src/useOperation.tsx', 'if (reply?.operationId !== id)', 'if (!reply)', 'packages/operations/test/unit/configuration.test.tsx', '未知只按原操作号查'),
    ('apps/ops/src/localOperations.ts', '!identity.write.includes(row.id)', 'false', 'apps/ops/test/unit/operations.test.tsx', '资源清单分别拦截'),
    ('apps/ops/src/localOperations.ts', 'row.version !== command.expectedVersion', 'false', 'apps/ops/test/unit/operations.test.tsx', '两人写同版本'),
    ('apps/ops/src/localOperations.ts', 'memo.command.value === command.value', 'true', 'apps/ops/test/unit/operations.test.tsx', '同号异参拒绝'),
    # T39
    ('packages/operations/src/queries.ts', 'BigInt(snapshot.revision) <= version.current', 'false', 'packages/operations/test/unit/queries.test.tsx', '版本回退'),
    ('packages/operations/src/queries.ts', 'snapshot.asOf < asOf.current', 'false', 'packages/operations/test/unit/queries.test.tsx', '版本回退'),
    ('packages/operations/src/queries.ts', 'if (request.signal.aborted) return;', '', 'packages/operations/test/unit/queries.test.tsx', '晚到的旧读'),
    ('packages/operations/src/queries.ts', 'if (error instanceof NoReadAccess)', 'if (false)', 'packages/operations/test/unit/queries.test.tsx', '撤读权立即清空'),
    ('packages/operations/src/Trace.tsx', 'report && contains(report, reference)', 'report', 'packages/operations/test/unit/queries.test.tsx', '返回错误目标'),
    ('apps/ops/src/monitoring.ts', 'sendable: due ? "30.00" : "0.00"', 'sendable: due ? "50.00" : "0.00"', 'apps/ops/test/unit/monitoring.test.tsx', '带内原期限'),
    ('apps/ops/src/traces.ts', 'held: "0.06"', 'held: "0.00"', 'apps/ops/test/unit/monitoring.test.tsx', '外部证据缺失'),
    # T40
    ('apps/ops/src/localCash.ts', '!identity.write.includes(cashGrant[request.kind])', 'false', 'apps/ops/test/unit/localCash.test.ts', '每项权限鉴别'),
    ('apps/ops/src/localCash.ts', 'fingerprint(source) !== fingerprint(request.source)', 'false', 'apps/ops/test/unit/localCash.test.ts', '同一流水换操作号'),
    ('apps/ops/src/localCash.ts', 'sameExternal(source, row)', 'false', 'apps/ops/test/unit/localCash.test.ts', '同一流水换操作号'),
    ('apps/ops/src/localCash.ts', 'original.version !== request.expectedVersion', 'false', 'apps/ops/test/unit/localCash.test.ts', '凭据不符和版本冲突'),
    ('apps/ops/src/localCash.ts', 'booking(current, original.source).reversal', 'false', 'apps/ops/test/unit/localCash.test.ts', '并发冲正只追加一份'),
    ('apps/ops/src/localCash.ts', 'debit: original.credit', 'debit: original.debit', 'apps/ops/test/unit/localCash.test.ts', '并发冲正只追加一份'),
    ('apps/ops/src/localCash.ts', 'finding.state !== "OPEN"', 'false', 'apps/ops/test/unit/localCash.test.ts', '差异跟进保留'),
    ('packages/operations/src/CheckEntries.tsx', '[row.journal, row.asset]', '[row.journal]', 'packages/operations/test/unit/ledger.test.tsx', '逐币、逐凭证验算'),
    ('packages/operations/src/CheckEntries.tsx', '[row.journal, row.asset]', '[row.asset]', 'packages/operations/test/unit/ledger.test.tsx', '逐币、逐凭证验算'),
    # T41
    ('apps/ops/src/localReview.ts', 'expectedVersion !== previous.revision', 'false', 'apps/ops/test/unit/localReview.test.ts', '迟到成交抢先'),
    ('apps/ops/src/localReview.ts', 'identity.write.includes("EXTERNAL_REVIEW")', 'true', 'apps/ops/test/unit/localReview.test.ts', '核查必须有授权'),
    ('apps/ops/src/localReview.ts', 'prior.quantity === fill.quantity', 'true', 'apps/ops/test/unit/localReview.test.ts', '分笔成交从未决扣减'),
    ('apps/ops/src/localReview.ts', 'cancelled === decimal(amount, 2)', '!!cancelled', 'apps/ops/test/unit/localReview.test.ts', '撤单累计先到'),
    ('apps/ops/src/localReview.ts', 'amount > hundredths(pendingCancel)', 'false', 'apps/ops/test/unit/localReview.test.ts', '撤单累计先到'),
    ('apps/ops/src/localReview.ts', 'fill && amount !== target', 'false', 'apps/ops/test/unit/localReview.test.ts', '分笔成交从未决扣减'),
    ('apps/ops/src/localReview.ts', 'saved.proof === input.proof', 'true', 'apps/ops/test/unit/localReview.test.ts', '查证查空与回执遗失'),
    ('apps/ops/src/localReview.ts', 'held: state === "UNVERIFIED" ? open : zero', 'held: zero', 'apps/ops/test/unit/localReview.test.ts', '撤单累计先到'),
    ('apps/ops/src/monitoring.ts', 'sendable: review?.sendable ?? "0.00"', 'sendable: "0.00"', 'apps/ops/test/unit/localReview.test.ts', '撤余先到只释放'),
    ('packages/operations/src/ExternalReview.tsx', 'next.id !== order.id', 'false', 'packages/operations/test/unit/externalReview.test.tsx', '异单回执和旧版本'),
    # T63
    ('apps/ops/src/localSettlement.ts', 'scope.post(command, row);', '', 'apps/ops/test/unit/localCash.test.ts', '分配按本次净额重分类'),
    ('apps/ops/src/localCash.ts', '...corrections,', '', 'apps/ops/test/unit/localCash.test.ts', '分配按本次净额重分类'),
    ('apps/ops/src/localCash.ts', 'row.direction === "IN"', 'false', 'apps/ops/test/unit/localCash.test.ts', '分配按本次净额重分类'),
    ('apps/ops/src/monitoring.ts', '.filter((row) => !row.allocationOf)', '', 'apps/ops/test/unit/localCash.test.ts', '分配按本次净额重分类'),
    ('apps/ops/src/settlementFacts.ts', 'used >= near', 'used > near', 'apps/ops/test/unit/localSettlement.test.ts', 'S01 临近线'),
    ('apps/ops/src/settlementFacts.ts', 'verified - withdrawal - offset', 'verified - withdrawal', 'apps/ops/test/unit/localSettlement.test.ts', 'S02 S03'),
    ('apps/ops/src/settlementFacts.ts', 'mode === "lower" ? "1"', 'mode === "lower" ? "4"', 'apps/ops/test/unit/localSettlement.test.ts', 'S02 S03'),
    ('apps/ops/src/settlementFacts.ts', 'obligation.state === "CLOSED" ? 0n', 'obligation.state === "DELIVERY" ? 0n', 'apps/ops/test/unit/localSettlement.test.ts', 'S05 两边归零'),
    ('apps/ops/src/settlementFacts.ts', 'if (frozen) return "REVIEW";', 'if (false) return "REVIEW";', 'apps/ops/test/unit/localSettlement.test.ts', 'S05 两边归零'),
    ('apps/ops/src/settlementFacts.ts', 'open < remaining ? decimal(open, scale) : row.remaining', 'row.remaining', 'apps/ops/test/unit/localSettlement.test.ts', 'S06 两笔各认领'),
    ('apps/ops/src/localSettlement.ts', 'command.expectedVersion !== book.version', 'false', 'apps/ops/test/unit/localSettlement.test.ts', 'S06 两笔各认领'),
    ('apps/ops/src/localSettlement.ts', 'command.cashVersion !== book.cashVersion', 'false', 'apps/ops/test/unit/localSettlement.test.ts', '分配同时验证'),
    ('apps/ops/src/localSettlement.ts', 'command.policyVersion !== book.policyVersion', 'false', 'apps/ops/test/unit/localSettlement.test.ts', '分配同时验证'),
    ('apps/ops/src/localSettlement.ts', 'scope.identity.write.includes("SETTLEMENT_ALLOCATE")', 'true', 'apps/ops/test/unit/localSettlement.test.ts', '分配同时验证'),
    ('apps/ops/src/localSettlement.ts', 'key === previous.key', 'true', 'apps/ops/test/unit/localSettlement.test.ts', '回执中断后只查原操作号'),
    ('packages/operations/src/settlement.ts', 'value <= maximum', 'true', 'packages/operations/test/unit/settlementPanel.test.tsx', '允许金额取证据'),
    # Tlogin
    ('packages/session/src/http.ts', 'redirect: "error"', 'redirect: "follow"', 'packages/session/test/unit/identity.test.ts', '只发送同源凭据'),
    ('packages/session/src/http.ts', 'if (session) headers["X-CSRF-Token"] = session.csrf;', 'if (session) headers["X-CSRF-Token"] = "ignored";', 'packages/session/test/unit/identity.test.ts', '只发送同源凭据'),
    ('packages/session/src/http.ts', 'row.id === input.account', 'true', 'packages/session/test/unit/identity.test.ts', '只发送同源凭据'),
    ('packages/session/src/http.ts', 'bytes > 65536', 'false', 'packages/session/test/unit/identity.test.ts', '响应必须是受限 UTF-8'),
    ('packages/session/src/identity.ts', 'view === "readonly" && options.body !== undefined', 'false', 'packages/session/test/unit/identity.test.ts', '禁止异常路径'),
    ('packages/session/src/identity.ts', 'view === "denied"', 'false', 'packages/session/test/unit/identity.test.ts', '禁止异常路径'),
    ('packages/session/src/identity.ts', 'previous.principal !== user.principal', 'false', 'packages/session/test/unit/identity.test.ts', '续期不能变更主体'),
    ('packages/session/src/identity.ts', 'if (error instanceof SignInRequired) revoke();', 'if (false) revoke();', 'packages/session/test/unit/identity.test.ts', '临期和撤权'),
    ('packages/contracts/src/session.ts', 'first.id === id', 'true', 'packages/contracts/test/unit/session.test.ts', '会话字段'),
    ('packages/contracts/src/session.ts', 'role !== "dealer" || !!first', '!!first', 'packages/contracts/test/unit/session.test.ts', '会话只允许五种角色'),
    ('packages/contracts/src/session.ts', 'role !== "dealer" || !!first', 'true', 'packages/contracts/test/unit/session.test.ts', '会话只允许五种角色'),
    ('packages/contracts/src/session.ts', '[AEIMQUYcgkosw048]', '[A-Za-z0-9_-]', 'packages/contracts/test/unit/session.test.ts', '会话字段'),
    ('packages/contracts/src/session.ts', 'new Set(grants).size === grants.length', 'true', 'packages/contracts/test/unit/session.test.ts', '会话字段'),
    ('packages/session/src/AccessGate.tsx', 'if (pending.current) return;', 'if (false) return;', 'packages/session/test/unit/accessGate.test.tsx', '退出操作互斥'),
    # Tplatform
    ('apps/platform/src/live/platformApi.ts', '!validID(id)', 'false', 'apps/platform/test/unit/platformApi.test.ts', '平台接口绑定'),
    ('apps/platform/src/live/platformApi.ts', 'account: subject.account', 'account: "unscoped"', 'apps/platform/test/unit/platformApi.test.ts', '平台接口绑定'),
    ('apps/platform/src/live/platformApi.ts', 'input.pair !== pair(market)', 'false', 'apps/platform/test/unit/platformApi.test.ts', '平台接口绑定'),
    ('apps/platform/src/live/platformApi.ts', 'receipt.clientOrderId === id', 'true', 'apps/platform/test/unit/platformApi.test.ts', '下单回执未知'),
    ('apps/platform/src/live/platformApi.ts', 'csv: true', 'csv: false', 'apps/platform/test/unit/platformApi.test.ts', '记录查询使用过滤条件'),
    ('packages/contracts/src/orders.ts', 'return decodeReceipt(body, historical)', 'return decodeReceipt(body, { ...historical, quantity: 4 })', 'packages/contracts/test/unit/ordersWire.test.ts', '成交历史保留成交时精度'),
    ('apps/platform/src/live/dealerApi.ts', 'if (quantity) query.set("quantity", quantity);', '', 'apps/platform/test/unit/dealerHost.test.tsx', '无完整首档'),
    ('apps/platform/src/live/DealerHost.tsx', 'disabled={blocked || invalid}', 'disabled={blocked}', 'apps/platform/test/unit/dealerHost.test.tsx', '无完整首档'),
    ('packages/contracts/src/orders.ts', 'nextCursor === query.cursor', 'false', 'packages/contracts/test/unit/ordersWire.test.ts', '非法分页'),
    ('packages/contracts/src/orders.ts', 'filledAt >= query.to', 'filledAt > query.to', 'packages/contracts/test/unit/ordersWire.test.ts', '非法分页'),
    ('packages/contracts/src/orders.ts', 'orders.has(orderId)', 'false', 'packages/contracts/test/unit/ordersWire.test.ts', '非法分页'),
    ('apps/platform/src/live/PlatformDesk.tsx', 'role === "customer" &&', 'true &&', 'apps/platform/test/unit/platformDesk.test.tsx', '空目录不展示可写下单'),
    ('packages/contracts/src/session.ts', 'new TextEncoder().encode(password).length > 256', 'password.length > 256', 'packages/contracts/test/unit/session.test.ts', '流程只接受六位'),
    ('packages/contracts/src/session.ts', '!validID(username.trim())', '!username.trim()', 'packages/contracts/test/unit/session.test.ts', '流程只接受六位'),
    # Tdealer
    ('apps/platform/src/live/dealerApi.ts', 'ladder.manualAllowed && !internal', 'ladder.manualAllowed', 'apps/platform/test/unit/dealerApi.test.ts', '真实交易员行情'),
    ('apps/platform/src/live/dealerApi.ts', 'BigInt(next.revision) < revision', 'false', 'apps/platform/test/unit/dealerApi.test.ts', '停发未知结果'),
    ('apps/platform/src/live/dealerApi.ts', '!initial.required.every((node) => next.required.includes(node))', 'false', 'apps/platform/test/unit/dealerApi.test.ts', '停发未知结果'),
    ('apps/platform/src/live/dealerApi.ts', 'record.reserve(commandId, "halt")', 'void 0', 'apps/platform/test/unit/dealerApi.test.ts', '停发未知结果'),
    ('apps/platform/src/live/dealerApi.ts', 'state.commandId !== expected', 'false', 'apps/platform/test/unit/dealerApi.test.ts', '停发未知结果'),
    ('apps/platform/src/live/dealerApi.ts', 'phaseOf(next, initial.required) === "STOPPED"', 'true', 'apps/platform/test/unit/dealerApi.test.ts', '全局控制和持仓'),
    ('packages/contracts/src/trader.ts', 'targetId === account', 'true', 'packages/contracts/test/unit/trader.test.ts', '手工派生报价'),
    ('packages/contracts/src/trader.ts', 'size > previous', 'size >= previous', 'packages/contracts/test/unit/trader.test.ts', '买卖梯逐侧'),
    ('packages/contracts/src/trader.ts', 'rate >= last', 'true', 'packages/contracts/test/unit/trader.test.ts', '买卖梯逐侧'),
    ('packages/contracts/src/trader.ts', 'nodes.every((node) => required.includes(node.id))', 'true', 'packages/contracts/test/unit/trader.test.ts', '控制指令与执行端'),
    ('packages/contracts/src/trader.ts', 'value === undefined ? null : signed(value)', 'value === undefined ? "0" : signed(value)', 'packages/contracts/test/unit/trader.test.ts', '持仓保留'),
    ('packages/contracts/src/trader.ts', 'value === undefined ? null : amount(value)', 'value === undefined ? "0" : amount(value)', 'packages/contracts/test/unit/trader.test.ts', '缺少风控事实'),
    ('packages/contracts/src/trader.ts', '!!dueAt && unavailable', '!!dueAt', 'packages/contracts/test/unit/trader.test.ts', '持仓保留'),
    ('packages/session/src/pending.ts', 'profile.organization, profile.principal,', 'profile.organization,', 'packages/session/test/unit/pending.test.ts', '只存原操作号'),
    ('packages/session/src/pending.ts', 'read()?.operationId === operationId', 'true', 'packages/session/test/unit/pending.test.ts', '只存原操作号'),
    ('packages/session/src/pending.ts', 'parsed.length !== 2', 'false', 'packages/session/test/unit/pending.test.ts', '控制指令与运营操作'),
    # Toperations
    ('apps/ops/src/live/transactions.ts', 'access.profile.role === "operator"', 'true', 'apps/ops/test/unit/transactions.test.ts', '缺少角色'),
    ('apps/ops/src/live/transactions.ts', 'authorized(access, read)', 'true', 'apps/ops/test/unit/transactions.test.ts', '缺少角色'),
    ('apps/ops/src/live/transactions.ts', 'authorized(access, grant)', 'true', 'apps/ops/test/unit/transactions.test.ts', '缺少角色'),
    ('apps/ops/src/live/transactions.ts', 'record.reserve(operationId, page)', 'void 0', 'apps/ops/test/unit/transactions.test.ts', '超时、查空'),
    ('apps/ops/src/live/transactions.ts', 'receipt.audit.actor === access.profile.principal', 'true', 'apps/ops/test/unit/transactions.test.ts', '超时、查空'),
    ('apps/ops/src/live/transactions.ts', '(issue.operationId && issue.operationId !== pointer.operationId)', 'false', 'apps/ops/test/unit/transactions.test.ts', '明确冲突'),
    ('apps/ops/src/live/transactions.ts', 'result.current.externalId === command.externalId', 'true', 'apps/ops/test/unit/transactions.test.ts', '资金回执'),
    ('apps/ops/src/live/transactions.ts', 'row.id === command.input.obligationId', 'true', 'apps/ops/test/unit/transactions.test.ts', '资金回执'),
    ('apps/ops/src/live/transactions.ts', 'receipt.status === "EXECUTION_MISMATCH"', 'false', 'apps/ops/test/unit/transactions.test.ts', '外单核查冲突'),
    ('apps/ops/src/live/transactions.ts', '!command ||', 'false ||', 'apps/ops/test/unit/transactions.test.ts', '超时、查空'),
    ('packages/contracts/src/opsFields.ts', 'fields === 0', 'true', 'packages/contracts/test/unit/operations.test.ts', '所有层级拒绝'),
    ('packages/contracts/src/opsFields.ts', 'checked.replace(/[.-]/g, "").length <= 38', 'true', 'packages/contracts/test/unit/operations.test.ts', '资金数量'),
    ('packages/contracts/src/opsFields.ts', 'requireShape(!checked.startsWith("-"));', 'requireShape(true);', 'packages/contracts/test/unit/operations.test.ts', '资金数量'),
    ('apps/ops/src/live/Catalogue.tsx', 'groups[row.kind] === section', 'true', 'apps/ops/test/unit/liveCatalogue.test.tsx', '目录受模块'),
    ('apps/ops/src/live/Catalogue.tsx', 'value <= max', 'true', 'apps/ops/test/unit/liveCatalogue.test.tsx', '目录受模块'),
    ('packages/contracts/src/trader.ts', 'value === undefined ? null : amount(value)', 'value === undefined ? "0" : amount(value)', 'packages/contracts/test/unit/trader.test.ts', '缺少风控事实'),
    ('packages/contracts/src/trader.ts', 'if (reason === "UNVERIFIED") requireWire(unavailable);', 'if (reason === "UNVERIFIED") requireWire(true);', 'packages/contracts/test/unit/trader.test.ts', '持仓保留'),
    # Tworkbench
    ('apps/ops/src/live/transactions.ts', 'grants.includes("OPS_ALL_PARTIES")', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '授权必须兼顾'),
    ('apps/ops/src/live/transactions.ts', 'grants.includes("OPS_ALL_ACCOUNTS")', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '授权必须兼顾'),
    ('apps/ops/src/live/monitoring.ts', 'units(row.pending, 18) !== 0n', 'false', 'apps/ops/test/unit/livePolicy.test.ts', '无评估'),
    ('apps/ops/src/live/monitoring.ts', 'wire.requireShape(!!dueAt)', 'wire.requireShape(true)', 'apps/ops/test/unit/livePolicy.test.ts', '无评估'),
    ('apps/ops/src/live/monitoring.ts', 'if (!cash) wire.requireShape(!report.entries.length);', 'if (!cash) wire.requireShape(true);', 'apps/ops/test/unit/livePolicy.test.ts', '订单穿透'),
    ('apps/ops/src/live/monitoring.ts', 'voucher.id.startsWith("J-CASH-")', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '订单穿透'),
    ('apps/ops/src/live/Cash.tsx', 'row.entity === entity', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '收付列表'),
    ('apps/ops/src/live/Cash.tsx', 'exact(line.amount, row.scale) === amount', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '收付列表'),
    ('apps/ops/src/live/Cash.tsx', 'line.proof === row.correction', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '收付列表'),
    ('apps/ops/src/live/Cash.tsx', 'proof === row.correction}', 'true}', 'apps/ops/test/unit/liveFlow.test.tsx', '资金登记只接受'),
    ('apps/ops/src/live/Reconciliation.tsx', 'row.findingCount === String(row.findings.length)', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '对账差异必须'),
    ('apps/ops/src/live/Reconciliation.tsx', 'item.batch === id', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '对账差异必须'),
    ('apps/ops/src/live/reviewPages.ts', 'confirmed + exact(row.held, 18) + exact(row.released, 18) === requested', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '外单占用'),
    ('apps/ops/src/live/Review.tsx', 'proof === item.proof', 'true', 'apps/ops/test/unit/liveFlow.test.tsx', '告警到穿透'),
    ('apps/ops/src/live/Settlement.tsx', 'maximum <= remaining', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '核销上限'),
    ('apps/ops/src/live/Settlement.tsx', 'exact(row.maximum, 18) <= exact(side.open, 18)', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '核销上限'),
    ('apps/ops/src/live/Settlement.tsx', 'order.policyVersion === policy.policyVersion', 'true', 'apps/ops/test/unit/liveFlow.test.tsx', '能力按返回币种'),
    ('apps/ops/src/live/Settlement.tsx', 'order.cashVersion === policy.cashVersion', 'true', 'apps/ops/test/unit/liveFlow.test.tsx', '能力按返回币种'),
    ('apps/ops/src/live/Settlement.tsx', 'canSubmit={full || allowed(row, value)}', 'canSubmit={true}', 'apps/ops/test/unit/liveFlow.test.tsx', '订单直接查看履约'),
    ('apps/ops/src/live/Cash.tsx', 'line.debit === original.credit', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '收付列表'),
    # Tadmin
    ('apps/ops/src/live/transactions.ts', 'return access.profile.role === "operator" && authorized(access, "USER_ADMIN")', 'return authorized(access,"USER_ADMIN")', 'apps/ops/test/unit/liveAdmin.test.tsx', '用户管理只向'),
    ('apps/ops/src/live/transactions.ts', 'authorized(access, "USER_ADMIN")', 'true', 'apps/ops/test/unit/liveAdmin.test.tsx', '用户管理只向'),
    ('apps/ops/src/live/transactions.ts', '!account.internal', 'true', 'apps/ops/test/unit/liveAdmin.test.tsx', '用户管理只向'),
    ('apps/ops/src/live/transactions.ts', 'command.input.principal === access.profile.principal', 'false', 'apps/ops/test/unit/liveAdmin.test.tsx', '用户管理只向'),
    ('apps/ops/src/live/transactions.ts', '!managed(access).some((row) => row.id === command.input.party)', 'false', 'apps/ops/test/unit/liveAdmin.test.tsx', '用户管理只向'),
    ('apps/ops/src/live/transactions.ts', 'row.kind === "USER_ADMIN"', 'true', 'apps/ops/test/unit/liveAdmin.test.tsx', '用户回执核对'),
    ('apps/ops/src/live/transactions.ts', 'if (command?.kind === "user")\n        wire.requireShape(\n          row.resourceId === command.input.principal &&\n            BigInt(row.version) > BigInt(command.input.expectedVersion)', 'if (command?.kind === "user")\n        wire.requireShape(\n          true &&\n            BigInt(row.version) > BigInt(command.input.expectedVersion)', 'apps/ops/test/unit/liveAdmin.test.tsx', '用户回执核对'),
    ('apps/ops/src/live/transactions.ts', 'if (command?.kind === "user")\n        wire.requireShape(\n          row.resourceId === command.input.principal &&\n            BigInt(row.version) > BigInt(command.input.expectedVersion)', 'if (command?.kind === "user")\n        wire.requireShape(\n          row.resourceId === command.input.principal &&\n            true', 'apps/ops/test/unit/liveAdmin.test.tsx', '用户回执核对'),
    ('apps/ops/src/live/Customers.tsx', 'row.party === party', 'true', 'apps/ops/test/unit/liveAdmin.test.tsx', '客户读写字段'),
    ('apps/ops/src/live/Customers.tsx', 'row.principal !== operator', 'true', 'apps/ops/test/unit/liveAdmin.test.tsx', '客户读写字段'),
    ('apps/ops/src/live/Customers.tsx', 'canSubmit={changed}', 'canSubmit={true}', 'apps/ops/test/unit/liveAdmin.test.tsx', '客户开通需变更'),
    ('apps/ops/src/live/Customers.tsx', 'expectedVersion: row.version', 'expectedVersion: "1"', 'apps/ops/test/unit/liveAdmin.test.tsx', '客户开通需变更'),
    ('apps/ops/src/live/Customers.tsx', '              unlock,', '              unlock:false,', 'apps/ops/test/unit/liveAdmin.test.tsx', '切机构清空'),
    ('apps/ops/src/live/navigation.ts', 'section !== "positions" || authorized(access, "RISK_READ")', 'true', 'apps/ops/test/unit/liveAdmin.test.tsx', '用户管理只向'),
    ('apps/ops/src/live/Catalogue.tsx', 'row.resourceId.startsWith(`${row.kind}-`)', 'true', 'apps/ops/test/unit/liveAdmin.test.tsx', '资源号、审批名单'),
    ('apps/ops/src/live/Catalogue.tsx', 'row.mode === "DEPOSIT"', 'true', 'apps/ops/test/unit/liveAdmin.test.tsx', '资源号、审批名单'),
    ('apps/ops/src/live/Catalogue.tsx', 'new Set(row.options).size === row.options.length', 'true', 'apps/ops/test/unit/liveAdmin.test.tsx', '资源号、审批名单'),
    ('apps/ops/src/live/Catalogue.tsx', 'next !== row.value && row.options.includes(next)', 'next !== row.value', 'apps/ops/test/unit/liveAdmin.test.tsx', '资源号、审批名单'),
# T45 bound reads, cross-tab invalidation, foreground and control freshness
    ('packages/session/src/http.ts', 'if (session) headers["X-CSRF-Token"]', 'if (session && write) headers["X-CSRF-Token"]', 'packages/session/test/unit/identity.test.ts', '受保护 GET 和下载'),
    ('packages/session/src/identity.ts', 'JSON.stringify({ ...fresh, expiresAt: user.expiresAt }) !== JSON.stringify(user)', 'false', 'packages/session/test/unit/identity.test.ts', '回到前台必须复核授权快照'),
    ('packages/session/src/AccessGate.tsx', 'channel.onmessage = invalidate;', 'channel.onmessage = null;', 'packages/session/test/unit/accessGate.test.tsx', '另一标签更换角色'),
    ('packages/session/src/AccessGate.tsx', 'if (!request.signal.aborted) conceal(false);', 'conceal(false);', 'packages/session/test/unit/accessGate.test.tsx', '核验完成但渲染前'),
    ('apps/platform/src/live/dealerApi.ts', 'next.commandId !== initial.commandId', 'false', 'apps/platform/test/unit/dealerApi.test.ts', '停发未知结果'),
    ('apps/platform/src/live/dealerApi.ts', 'item.at === row.at', 'true', 'apps/platform/test/unit/dealerApi.test.ts', '停发未知结果'),
    ('apps/platform/src/live/dealerApi.ts', 'if (ack) follows(ack, next);', '', 'apps/platform/test/unit/dealerApi.test.ts', '历史原号与最新状态'),
    ('apps/platform/src/live/dealerApi.ts', 'if (ack && ack.commandId !== next.commandId) record.release(ack.commandId);', '', 'apps/platform/test/unit/dealerApi.test.ts', '历史停发已确认'),
    ('apps/platform/src/live/DealerHost.tsx', 'active.urgent || kind === "background"', 'true', 'apps/platform/test/unit/dealerHost.test.tsx', '停发可抢占首屏慢读'),
    ('apps/platform/src/live/DealerHost.tsx', 'if (!document.hidden) refresh("background");', '', 'apps/platform/test/unit/dealerHost.test.tsx', '同一标签周期刷新'),
    ('apps/platform/src/live/DealerHost.tsx', 'if (signal.aborted) return;', '', 'apps/platform/test/unit/dealerHost.test.tsx', '控制端旧读取即使已成功解析'),
    ('packages/trading/src/Dealer.tsx', 'if (blocked && (stage.kind === "ready" || stage.kind === "loading"))', 'if (false)', 'packages/trading/test/unit/fresh.test.tsx', '跨停发边界恢复后'),
    ('apps/platform/src/live/dealerApi.ts', 'initial.phase === "STOPPED" && next.phase !== "STOPPED"', 'false', 'apps/platform/test/unit/dealerApi.test.ts', '同版本停发确认'),
    ('apps/platform/src/live/dealerApi.ts', 'phaseOf(state, state.required) === "UNKNOWN"', 'false', 'apps/platform/test/unit/dealerApi.test.ts', '同版本停发确认'),
    ('packages/session/src/identity.ts', 'Date.parse(fresh.expiresAt) < Date.parse(user.expiresAt)', 'false', 'packages/session/test/unit/identity.test.ts', '仅服务端闲置截止后移时允许继续使用'),
    ('packages/trading/src/Dealer.tsx', 'if (blocked && (stage.kind === "ready" || stage.kind === "loading"))', 'if (blocked && stage.kind === "ready")', 'packages/trading/test/unit/fresh.test.tsx', '跨停发边界丢弃在途核价'),
# BG01 七组导航、上下文与原号写锁
    ('apps/ops/src/live/navigation.ts', 'if (access.profile.role !== "operator" && access.profile.role !== "ops-reader")', 'if (false)', 'apps/ops/test/unit/business.test.tsx', '七组结构'),
    ('apps/ops/src/live/navigation.ts', 'if (next) visit(next, target);', 'visit(next ?? routes[0],target);', 'apps/ops/test/unit/business.test.tsx', '七组结构'),
    ('apps/ops/src/live/business.ts', 'snapshot.entity === entity', 'true', 'apps/ops/test/unit/business.test.tsx', '同一法人使用单一业务时区'),
    ('apps/ops/src/live/business.ts', 'snapshot.asOf >= previous.asOf', 'true', 'apps/ops/test/unit/business.test.tsx', '同一法人使用单一业务时区'),
    ('apps/ops/src/live/business.ts', 'BigInt(snapshot.revision) >= BigInt(previous.revision)', 'true', 'apps/ops/test/unit/business.test.tsx', '同一法人使用单一业务时区'),
    ('apps/ops/src/live/business.ts', 'snapshot.zone === previous.zone', 'true', 'apps/ops/test/unit/business.test.tsx', '同一法人使用单一业务时区'),
    ('apps/ops/src/live/business.ts', 'if (signal.aborted) return;', '', 'apps/ops/test/unit/business.test.tsx', '同主体旧请求'),
    ('apps/ops/src/live/business.ts', 'if (!signal.aborted) show("failed");', 'show("failed");', 'apps/ops/test/unit/business.test.tsx', '同主体旧请求'),
    ('apps/ops/src/live/monitoring.ts', 'zone: batch.zone', 'zone: "Asia/Hong_Kong"', 'apps/ops/test/unit/business.test.tsx', '对账和穿透的原批次'),
    ('apps/ops/src/live/Reconciliation.tsx', 'item.entity === entity', 'item.entity === entity && item.zone === "UTC"', 'apps/ops/test/unit/business.test.tsx', '对账和穿透的原批次'),
    ('apps/ops/src/live/Reconciliation.tsx', 'data.zone === row.zone', 'true', 'apps/ops/test/unit/business.test.tsx', '对账和穿透的原批次'),
    ('apps/ops/src/live/Reconciliation.tsx', 'data.asOf === row.asOf', 'true', 'apps/ops/test/unit/business.test.tsx', '对账和穿透的原批次'),
    ('apps/ops/src/live/Operations.tsx', '          grants,', '          [],', 'apps/ops/test/unit/business.test.tsx', '只收回授权'),
    ('apps/ops/src/live/Operations.tsx', '<PendingWrite value={pending}>', '<PendingWrite value={false}>', 'apps/ops/test/unit/business.test.tsx', '未决普通操作'),
    ('apps/ops/src/live/Remote.tsx', 'commit(note, operationId)', 'commit(note, crypto.randomUUID())', 'apps/ops/test/unit/business.test.tsx', '二次确认默认焦点'),
    ('apps/ops/src/live/Remote.tsx', 'button?.focus();', '', 'apps/ops/test/unit/business.test.tsx', '二次确认默认焦点'),
    ('apps/ops/src/live/Remote.tsx', 'Math.min(limit, 200)', 'limit', 'apps/ops/test/unit/business.test.tsx', '列表强制每页'),
    ('apps/ops/src/live/Remote.tsx', '("items" in row ? row.items : row.sources).length <= size', 'true', 'apps/ops/test/unit/business.test.tsx', '列表强制每页'),
# BG02 人员岗位、审计和配置变更
    ('apps/ops/src/live/transactions.ts', '!grants.includes("OPS_CONTEXT")', 'false', 'apps/ops/test/unit/staff.test.tsx', '内部人员和审计须同时'),
    ('apps/ops/src/live/transactions.ts', 'row.editable &&', 'true &&', 'apps/ops/test/unit/staff.test.tsx', '内部人员不改自己'),
    ('apps/ops/src/live/transactions.ts', '!row.tradingLead &&', 'true &&', 'apps/ops/test/unit/staff.test.tsx', '内部人员不改自己'),
    ('apps/ops/src/live/transactions.ts', 'row.principal !== access.profile.principal', 'true', 'apps/ops/test/unit/staff.test.tsx', '内部人员不改自己'),
    ('apps/ops/src/live/transactions.ts', 'input.principal === current.principal', 'true', 'apps/ops/test/unit/staff.test.tsx', '人员命令与列表原版本'),
    ('apps/ops/src/live/transactions.ts', 'input.expectedVersion === current.version', 'true', 'apps/ops/test/unit/staff.test.tsx', '人员命令与列表原版本'),
    ('apps/ops/src/live/transactions.ts', '(current.role === "dealer") === (input.role === "dealer")', 'true', 'apps/ops/test/unit/staff.test.tsx', '人员命令与列表原版本'),
    ('apps/ops/src/live/transactions.ts', '(!input.unlock || current.locked)', 'true', 'apps/ops/test/unit/staff.test.tsx', '人员命令与列表原版本'),
    ('apps/ops/src/live/transactions.ts', 'row.kind === "STAFF_ADMIN"', 'true', 'apps/ops/test/unit/staff.test.tsx', '内部账号最小字段'),
    ('apps/ops/src/live/transactions.ts', 'if (command?.kind === "staff")\n        wire.requireShape(\n          row.resourceId === command.input.principal &&\n            BigInt(row.version) > BigInt(command.input.expectedVersion)', 'if (command?.kind === "staff")\n        wire.requireShape(\n          true &&\n            BigInt(row.version) > BigInt(command.input.expectedVersion)', 'apps/ops/test/unit/staff.test.tsx', '内部账号最小字段'),
    ('apps/ops/src/live/transactions.ts', 'if (command?.kind === "staff")\n        wire.requireShape(\n          row.resourceId === command.input.principal &&\n            BigInt(row.version) > BigInt(command.input.expectedVersion)', 'if (command?.kind === "staff")\n        wire.requireShape(\n          row.resourceId === command.input.principal &&\n            true', 'apps/ops/test/unit/staff.test.tsx', '内部账号最小字段'),
    ('apps/ops/src/live/AuditLog.tsx', '成交不符，已隔离', '成功', 'apps/ops/test/unit/auditLog.test.tsx','外单核查冲突和待核实'),
    ('apps/ops/src/live/filterTime.ts', 'matches.size === 1', 'matches.size >= 1', 'apps/ops/test/unit/auditLog.test.tsx', '营业时区分钟双向校验'),
    ('apps/ops/src/live/auditQueries.ts', 'sections.has(row.section)', 'true', 'apps/ops/test/unit/auditLog.test.tsx', '配置仅含已生效'),
    ('apps/ops/src/live/auditQueries.ts', 'row.result === "SUCCESS"', 'true', 'apps/ops/test/unit/auditLog.test.tsx', '配置仅含已生效'),
    ('apps/ops/src/live/auditQueries.ts', 'row.at < query.until', 'row.at <= query.until', 'apps/ops/test/unit/auditLog.test.tsx', '配置仅含已生效'),
    ('apps/ops/src/live/auditQueries.ts', 'row.kind === query.action', 'true', 'apps/ops/test/unit/auditLog.test.tsx', '配置仅含已生效'),
    ('apps/ops/src/live/AuditLog.tsx', 'scope === "configuration" &&', 'true &&', 'apps/ops/test/unit/auditLog.test.tsx', '首屏可看登录前失败'),
# BG14 只读健康快照与诊断最小披露
    ('apps/ops/src/live/Health.tsx', 'snapshot.entity === access.profile.organization', 'true', 'apps/ops/test/unit/health.test.tsx', '检查项拒绝错法人'),
    ('apps/ops/src/live/Health.tsx', 'snapshot.asOf >= previous.asOf', 'true', 'apps/ops/test/unit/health.test.tsx', '检查项拒绝错法人'),
    ('apps/ops/src/live/Health.tsx', 'BigInt(snapshot.revision) > BigInt(previous.revision)', 'BigInt(snapshot.revision) >= BigInt(previous.revision)', 'apps/ops/test/unit/health.test.tsx', '检查项拒绝错法人'),
    ('apps/ops/src/live/Health.tsx', 'item.lastHealthyAt <= snapshot.asOf', 'true', 'apps/ops/test/unit/health.test.tsx', '检查项拒绝错法人'),
    ('apps/ops/src/live/Health.tsx', 'item.state !== "ONLINE" || !!item.lastHealthyAt', 'true', 'apps/ops/test/unit/health.test.tsx', '检查项拒绝错法人'),
    ('apps/ops/src/live/Health.tsx', 'authorized(access, "HEALTH_DETAIL")', 'true', 'apps/ops/test/unit/health.test.tsx', '诊断字段与值分别限制'),
    ('apps/ops/src/live/Health.tsx', 'distinct(item.diagnostics.map((entry) => entry.label));', '', 'apps/ops/test/unit/health.test.tsx', '诊断字段与值分别限制'),
    ('apps/ops/src/live/Health.tsx', 'Object.hasOwn(status, code)', 'true', 'apps/ops/test/unit/health.test.tsx', '过期上报可保留原采样状态'),
    ('apps/ops/src/live/Health.tsx', '^\\d{1,18}$', '^.+$', 'apps/ops/test/unit/health.test.tsx', '诊断字段与值分别限制'),
    ('apps/ops/src/live/Health.tsx', 'if (signal.aborted) return;', '', 'apps/ops/test/unit/health.test.tsx', '旧检测分别迟到'),
    ('apps/ops/src/live/Health.tsx', 'if (!signal.aborted) show("failed");', 'show("failed");', 'apps/ops/test/unit/health.test.tsx', '旧检测分别迟到'),
    ('apps/ops/src/live/Health.tsx', 'checkHealth(verified, access, last.current);', 'checkHealth(verified, access);', 'apps/ops/test/unit/health.test.tsx', '手动快照先撤下旧绿灯'),
    ('apps/ops/src/live/Health.tsx', 'authorized(access, "HEALTH_READ")', 'true', 'apps/ops/test/unit/health.test.tsx', '检查项拒绝错法人'),
    ('apps/ops/src/live/Health.tsx', 'snapshot.items.length === sensors.size', 'snapshot.items.length > 0', 'apps/ops/test/unit/health.test.tsx', '仅接受十二个固定检查对象'),
    ('apps/ops/src/live/Health.tsx', 'sensors.get(item.id) === item.kind', 'true', 'apps/ops/test/unit/health.test.tsx', '仅接受十二个固定检查对象'),
    ('apps/ops/src/live/Health.tsx', 'distinct(snapshot.items.map((item) => item.id));', '', 'apps/ops/test/unit/health.test.tsx', '仅接受十二个固定检查对象'),
    ('apps/ops/src/live/Health.tsx', 'item.lastHealthyAt === snapshot.asOf', 'true', 'apps/ops/test/unit/health.test.tsx', '仅接受十二个固定检查对象'),
    ('apps/ops/src/live/Health.tsx', 'item.diagnostics.length === 0', 'true', 'apps/ops/test/unit/health.test.tsx', '诊断字段与值分别限制'),
    ('apps/ops/src/live/Health.tsx', 'item.state === code', 'true', 'apps/ops/test/unit/health.test.tsx', '过期上报可保留原采样状态'),
    ('apps/ops/src/live/Health.tsx', 'item.state === "TIMEOUT" && age !== undefined', 'age !== undefined', 'apps/ops/test/unit/health.test.tsx', '过期上报可保留原采样状态'),
    ('apps/ops/src/live/Health.tsx', 'BigInt(lag) <= BigInt(age)', 'true', 'apps/ops/test/unit/health.test.tsx', '过期上报可保留原采样状态'),
    ('apps/ops/src/live/Health.tsx', 'delta === 0n || delta === 1n', 'true', 'apps/ops/test/unit/health.test.tsx', '过期上报可保留原采样状态'),
    ('apps/ops/src/live/Health.tsx', 'delta === 0n || delta === 1n', 'delta === 0n', 'apps/ops/test/unit/health.test.tsx', '过期上报可保留原采样状态'),
    ('apps/ops/src/live/Health.tsx', '上次采样已过期', '最近一次采样正常', 'apps/ops/test/unit/health.test.tsx', '健康详情按最近采样'),
    ('apps/ops/src/live/Accounts.tsx', '导入开户请按原始开户凭据核查', '开户均查后台', 'apps/ops/test/unit/directory.test.tsx', '受限只读账户提示导入来源'),
# BG03 字典、外部账户、账本和单次查号
    ('apps/ops/src/live/registry.ts', 'data.entity === entity', 'true', 'apps/ops/test/unit/registry.test.ts', '字典项编码'),
    ('apps/ops/src/live/registry.ts', '!filter.currency || row.currency === filter.currency', 'true', 'apps/ops/test/unit/registry.test.ts', '同一账本键'),
    ('apps/ops/src/live/registry.ts', 'account.externalId === row.id', 'true', 'apps/ops/test/unit/registry.test.ts', '外部账户关联合同要求法人'),
    ('apps/ops/src/live/registry.ts', 'account.status === row.status', 'true', 'apps/ops/test/unit/registry.test.ts', '外部账户关联合同要求法人'),
    ('apps/ops/src/live/registry.ts', 'account.owner === row.provider', 'true', 'apps/ops/test/unit/registry.test.ts', '外部账户关联合同要求法人'),
    ('apps/ops/src/live/registry.ts', 'roles.size === expected.length', 'true', 'apps/ops/test/unit/registry.test.ts', '外部账户关联合同要求法人'),
    ('apps/ops/src/live/registry.ts', 'row.currency === input.currency', 'true', 'apps/ops/test/unit/registry.test.ts', '机构权限与手工账户维度'),
    ('apps/ops/src/live/registry.ts', 'owner === access.profile.organization', 'true', 'apps/ops/test/unit/registry.test.ts', '机构权限与手工账户维度'),
    ('apps/ops/src/live/registry.ts', '(input.expectedVersion === "0") === create', 'true', 'apps/ops/test/unit/registry.test.ts', '字典与外部写严格限定版本'),
    ('apps/ops/src/live/registry.ts', '(row.kind === "BANK") === !!row.bank);', 'true);', 'apps/ops/test/unit/registry.test.ts', '字典与外部写严格限定版本'),
    ('apps/ops/src/live/registry.ts', 'validReference(input.proof)', 'true', 'apps/ops/test/unit/registry.test.ts', '字典与外部写严格限定版本'),
    ('apps/ops/src/live/registry.ts', 'current.version === input.expectedVersion', 'true', 'apps/ops/test/unit/registry.test.ts', '字典与外部写严格限定版本'),
    ('apps/ops/src/live/registry.ts', 'disclosure.revealId === receipt.operationId', 'true', 'apps/ops/test/unit/registry.test.ts', '银行揭示仅首次本号本资源'),
    ('apps/ops/src/live/registry.ts', 'disclosure.number.slice(-4) === command.row?.bank?.last4', 'true', 'apps/ops/test/unit/registry.test.ts', '银行揭示仅首次本号本资源'),
    ('apps/ops/src/live/registry.ts', 'disclosure.expiresAt > row.effectiveAt', 'true', 'apps/ops/test/unit/registry.test.ts', '银行揭示仅首次本号本资源'),
    ('apps/ops/src/live/registry.ts', 'row.resourceId === keyOf(command)', 'true', 'apps/ops/test/unit/registry.test.ts', '银行揭示仅首次本号本资源'),
    ('apps/ops/src/live/BankResult.tsx', '"blur",', '', 'apps/ops/test/unit/directory.test.tsx', '查阅原号仅限一次'),
    ('apps/ops/src/live/BankResult.tsx', 'remaining > 0', 'true', 'apps/ops/test/unit/directory.test.tsx', '查阅原号仅限一次'),
    ('apps/ops/src/live/Accounts.tsx', 'zeroBalance(row.balance)', 'true', 'apps/ops/test/unit/directory.test.tsx', '限制账户只能选授权机构'),
    ('apps/ops/src/live/Externals.tsx', 'zeroBalance(account.balance)', 'true', 'apps/ops/test/unit/directory.test.tsx', '停用时关联账本同行'),
# BG04 白名单归属、校验和与证据隔离
    ('apps/ops/src/live/address.ts', 'return sum === 1;', 'return true;', 'apps/ops/test/unit/recipients.test.tsx', '比特币仅小写主网'),
    ('apps/ops/src/live/address.ts', '(word & 15) !== 0', 'false', 'apps/ops/test/unit/recipients.test.tsx', '比特币仅小写主网'),
    ('apps/ops/src/live/address.ts', 'upper !== (char === char.toUpperCase())', 'false', 'apps/ops/test/unit/recipients.test.tsx', '以太坊只允许'),
    ('apps/ops/src/live/address.ts', 'if (!networkAllowed(asset, network)) return false;', '', 'apps/ops/test/unit/recipients.test.tsx', '以太坊只允许'),
    ('apps/ops/src/live/address.ts', 'state[5] = 1n;', 'state[5] = 6n;', 'apps/ops/test/unit/recipients.test.tsx', '以太坊只允许'),
    ('apps/ops/src/live/recipient.ts', 'page.entity === access.profile.organization', 'true', 'apps/ops/test/unit/recipients.test.tsx', '收款白名单强制客户'),
    ('apps/ops/src/live/recipient.ts', 'row[key] === filter[key]', 'true', 'apps/ops/test/unit/recipients.test.tsx', '收款白名单强制客户'),
    ('apps/ops/src/live/recipient.ts', '!party && whole(access)', '!party', 'apps/ops/test/unit/recipients.test.tsx', '收款白名单强制客户'),
    ('apps/ops/src/live/recipient.ts', 'partyAllowed(access, party)', 'true', 'apps/ops/test/unit/recipients.test.tsx', '收款白名单强制客户'),
    ('apps/ops/src/live/recipient.ts', 'row.channel === row.network', 'true', 'apps/ops/test/unit/recipients.test.tsx', '收款白名单强制客户'),
    ('apps/ops/src/live/recipient.ts', 'row.address === undefined', 'true', 'apps/ops/test/unit/recipients.test.tsx', '收款白名单强制客户'),
    ('apps/ops/src/live/recipient.ts', 'access.profile.grants.includes("REGISTRY_READ")', 'true', 'apps/ops/test/unit/recipients.test.tsx', '写网关逐项复核'),
    ('apps/ops/src/live/recipient.ts', 'row.status === "ACTIVE"', 'true', 'apps/ops/test/unit/recipients.test.tsx', '写网关逐项复核'),
    ('apps/ops/src/live/recipient.ts', 'row.version === input.expectedVersion', 'true', 'apps/ops/test/unit/recipients.test.tsx', '写网关逐项复核'),
    ('apps/ops/src/live/recipient.ts', 'row.resourceId === command.input.id', 'true', 'apps/ops/test/unit/recipients.test.tsx', '收款方原号回查'),
    ('apps/ops/src/live/recipient.ts', 'BigInt(row.version) === BigInt(command.input.expectedVersion) + 1n', 'true', 'apps/ops/test/unit/recipients.test.tsx', '收款方原号回查'),
    ('apps/ops/src/live/recipient.ts', 'row.newValue === (command.input.action === "CREATE" ? "ACTIVE" : "DISABLED")', 'true', 'apps/ops/test/unit/recipients.test.tsx', '收款方原号回查'),
    ('apps/ops/src/live/Remote.tsx', 'if (scope !== draft.scope)', 'if (false)', 'apps/ops/test/unit/recipients.test.tsx', '客户银行原号输入'),
# BG06-07 配置体检和向导
    ('apps/ops/src/live/navigation.ts', 'whole(access) &&', 'true &&', 'apps/ops/test/unit/checkup.test.tsx', '体检和向导要求'),
    ('apps/ops/src/live/navigation.ts', '["CHECKS_READ", "CONFIG_READ", "REGISTRY_READ", "BENEFICIARY_READ"].every', '["CHECKS_READ", "CONFIG_READ", "REGISTRY_READ", "BENEFICIARY_READ"].some', 'apps/ops/test/unit/checkup.test.tsx', '体检和向导要求'),
    ('apps/ops/src/live/inspection.ts', 'page.complete === (page.red === 0)', 'true', 'apps/ops/test/unit/checkup.test.tsx', '七红五黄与告警定位'),
    ('apps/ops/src/live/inspection.ts', '!page.complete || !!page.settingsRevision', 'true', 'apps/ops/test/unit/checkup.test.tsx', '七红五黄与告警定位'),
    ('apps/ops/src/live/inspection.ts', 'row.revision === page.revision', 'true', 'apps/ops/test/unit/checkup.test.tsx', '七红五黄与告警定位'),
    ('apps/ops/src/live/inspection.ts', 'row.asOf === page.asOf', 'true', 'apps/ops/test/unit/checkup.test.tsx', '七红五黄与告警定位'),
    ('apps/ops/src/live/inspection.ts', '(row.severity === "RED") === Object.hasOwn(red, row.code)', 'true', 'apps/ops/test/unit/checkup.test.tsx', '七红五黄与告警定位'),
    ('apps/ops/src/live/inspection.ts', '(routes[row.code] as readonly string[]).includes(row.section)', 'true', 'apps/ops/test/unit/checkup.test.tsx', '七红五黄与告警定位'),
    ('apps/ops/src/live/inspection.ts', 'validObjectId(row.resourceId)', 'true', 'apps/ops/test/unit/checkup.test.tsx', '七红五黄与告警定位'),
    ('apps/ops/src/live/inspection.ts', 'requireShape(!!row.party);', 'requireShape(true);', 'apps/ops/test/unit/checkup.test.tsx', '七红五黄与告警定位'),
    ('apps/ops/src/live/inspection.ts', 'distinct(page.guides.map((guide) => guide.id));', '', 'apps/ops/test/unit/checkup.test.tsx', '向导固定五种'),
    ('apps/ops/src/live/inspection.ts', 'guide.steps.map((step) => step.section).join(" ") === sequences[guide.id]', 'true', 'apps/ops/test/unit/checkup.test.tsx', '向导固定五种'),
    ('apps/ops/src/live/inspection.ts', 'page.asOf >= asOf', 'true', 'apps/ops/test/unit/checkup.test.tsx', '跨页校验同版'),
    ('apps/ops/src/live/inspection.ts', 'page.revision === snapshot.revision', 'true', 'apps/ops/test/unit/checkup.test.tsx', '跨页校验同版'),
    ('apps/ops/src/live/inspection.ts', 'page.settingsRevision === snapshot.settingsRevision', 'true', 'apps/ops/test/unit/checkup.test.tsx', '跨页校验同版'),
    ('apps/ops/src/live/inspection.ts', 'page.red === snapshot.red', 'true', 'apps/ops/test/unit/checkup.test.tsx', '跨页校验同版'),
    ('apps/ops/src/live/inspection.ts', 'page.yellow === snapshot.yellow', 'true', 'apps/ops/test/unit/checkup.test.tsx', '跨页校验同版'),
    ('apps/ops/src/live/inspection.ts', 'requireShape(key > order);', '', 'apps/ops/test/unit/checkup.test.tsx', '七红五黄与告警定位'),
    ('apps/ops/src/live/inspection.ts', 'distinct(items.map((row) => row.id));', '', 'apps/ops/test/unit/checkup.test.tsx', '七红五黄与告警定位'),
    ('apps/ops/src/live/inspection.ts', '!seen.has(cursor)', 'true', 'apps/ops/test/unit/checkup.test.tsx', '跨页校验同版'),
    ('apps/ops/src/live/inspection.ts', 'page.items.length <= 50', 'true', 'apps/ops/test/unit/checkup.test.tsx', '跨页校验同版'),
    ('apps/ops/src/live/inspection.ts', 'result.status === 200', 'true', 'apps/ops/test/unit/checkup.test.tsx', '重查先移除旧绿灯'),
    ('apps/ops/src/live/inspection.ts', 'signal.throwIfAborted();', '', 'apps/ops/test/unit/checkup.test.tsx', '被替换的请求'),
    ('apps/ops/src/live/Checkup.tsx', 'if (!signal.aborted) show', 'show', 'apps/ops/test/unit/checkup.test.tsx', '被替换的请求'),
    ('apps/ops/src/live/Checkup.tsx', 'party: row.party', 'party: undefined', 'apps/ops/test/unit/checkup.test.tsx', '受控跳转传递'),
    ('apps/ops/src/live/RegistryPanel.tsx', '...registryLocation(page, desk.target)', '...registryLocation(page, "")', 'apps/ops/test/unit/checkup.test.tsx', '受控跳转传递'),
# BG05 负责人开关与独立停发
    ('apps/ops/src/live/policy.ts', 'whole(access) &&', 'true &&', 'apps/ops/test/unit/policy.test.tsx', '开关与在用列表'),
    ('apps/ops/src/live/policy.ts', 'profile.role === "operator" &&', 'true &&', 'apps/ops/test/unit/policy.test.tsx', '开关与在用列表'),
    ('apps/ops/src/live/policy.ts', 'profile.tradingLead &&', 'true &&', 'apps/ops/test/unit/policy.test.tsx', '开关与在用列表'),
    ('apps/ops/src/live/policy.ts', 'profile.grants.includes(action)', 'true', 'apps/ops/test/unit/policy.test.tsx', '四种控制命令'),
    ('apps/ops/src/live/policy.ts', 'access.profile.grants.includes(resource)', 'true', 'apps/ops/test/unit/policy.test.tsx', '开关与在用列表'),
    ('apps/ops/src/live/policy.ts', 'access.profile.grants.includes(row.resourceId)', 'true', 'apps/ops/test/unit/policy.test.tsx', '开关与在用列表'),
    ('apps/ops/src/live/policy.ts', 'n < 10000n * 10n ** 18n', 'n <= 10000n * 10n ** 18n', 'apps/ops/test/unit/policy.test.tsx', '开关与在用列表'),
    ('apps/ops/src/live/policy.ts', 'row.options.includes(value)', 'true', 'apps/ops/test/unit/policy.test.tsx', '开关与在用列表'),
    ('apps/ops/src/live/policy.ts', '(w.domains[row.section] as readonly string[]).includes(row.kind)', 'true', 'apps/ops/test/unit/policy.test.tsx', '真实规则快照'),
    ('apps/ops/src/live/policy.ts', 'stop === (row.positionVersion !== undefined)', 'true', 'apps/ops/test/unit/policy.test.tsx', '真实规则快照'),
    ('apps/ops/src/live/policy.ts', 'row.updatedAt <= data.asOf', 'true', 'apps/ops/test/unit/policy.test.tsx', '真实规则快照'),
    ('apps/ops/src/live/policy.ts', 'BigInt(row.version) >= BigInt(minimum)', 'true', 'apps/ops/test/unit/policy.test.tsx', '真实规则快照'),
    ('apps/ops/src/live/policy.ts', 'leg.blocked || leg.venues.length > 0', 'true', 'apps/ops/test/unit/policy.test.tsx', '在用币对分别'),
    ('apps/ops/src/live/policy.ts', '!leg.blocked || row.blocked', 'true', 'apps/ops/test/unit/policy.test.tsx', '在用币对分别'),
    ('apps/ops/src/live/policy.ts', 'row.lastHealthyAt <= data.asOf', 'true', 'apps/ops/test/unit/policy.test.tsx', '在用币对分别'),
    ('apps/ops/src/live/policy.ts', 'requireShape(!pending(access.profile, "controls").read());', '', 'apps/ops/test/unit/policy.test.tsx', '四种控制命令'),
    ('apps/ops/src/live/policy.ts', 'expectedVersion: row.version', 'expectedVersion:"3"', 'apps/ops/test/unit/policy.test.tsx', '四种控制命令'),
    ('apps/ops/src/live/policy.ts', 'positionVersion: row.positionVersion', 'positionVersion: row.version', 'apps/ops/test/unit/policy.test.tsx', '四种控制命令'),
    ('apps/ops/src/live/policy.ts', 'row.kind === "HALT" && validProof(command.input.proof)', 'validProof(command.input.proof)', 'apps/ops/test/unit/policy.test.tsx', '四种控制命令'),
    ('apps/ops/src/live/policy.ts', 'row.reason === command.input.reason', 'true', 'apps/ops/test/unit/policy.test.tsx', '控制回执拒绝'),
    ('apps/ops/src/live/policy.ts', 'BigInt(row.version) > BigInt(command.row.version)', 'true', 'apps/ops/test/unit/policy.test.tsx', '控制回执拒绝'),
    ('apps/ops/src/live/policy.ts', 'row.oldValue === command.row.value', 'true', 'apps/ops/test/unit/policy.test.tsx', '控制回执拒绝'),
    ('apps/ops/src/live/policy.ts', 'row.newValue === command.input.value', 'true', 'apps/ops/test/unit/policy.test.tsx', '控制回执拒绝'),
    ('apps/ops/src/live/policy.ts', 'row.currency === command.row.unit', 'true', 'apps/ops/test/unit/policy.test.tsx', '控制回执拒绝'),
    ('apps/ops/src/live/policy.ts', 'row.newValue === "HALTED"', 'true', 'apps/ops/test/unit/policy.test.tsx', '控制回执拒绝'),
    ('apps/ops/src/live/policy.ts', 'row.newValue === "RESTORED"', 'true', 'apps/ops/test/unit/policy.test.tsx', '控制回执拒绝'),
    ('apps/ops/src/live/transactions.ts', 'BigInt(receipt.audit.version) >= BigInt(minimum)', 'true', 'apps/ops/test/unit/policy.test.tsx', '两条待查互不'),
    ('apps/ops/src/live/transactions.ts', '!rulePermission(access, grant)', 'false', 'apps/ops/test/unit/policy.test.tsx', '开关与在用列表'),
    ('apps/ops/src/live/Emergency.tsx', 'if (inFlight.current) return;', '', 'apps/ops/test/unit/policyBoard.test.tsx', '紧急停发独立'),
    ('apps/ops/src/live/Emergency.tsx', 'transactions(access, "controls", minimum)', 'transactions(access, "operations", minimum)', 'apps/ops/test/unit/policyBoard.test.tsx', '紧急停发独立'),
    ('apps/ops/src/live/Emergency.tsx', 'stamp(result.controlVersion)', 'stamp("0")', 'apps/ops/test/unit/policyBoard.test.tsx', '紧急停发独立'),
    ("packages/contracts/src/registry.ts", "Array.from(label).length <= 228", "Array.from(label).length <= 120", "apps/ops/test/unit/registry.test.ts", "账本派生名称按完整维度解码，手工预览、外部绑定与停用历史键保持可追溯"),
# BG08-11 流水、原动作冲正、余额与导出
    ('apps/ops/src/live/books.ts', 'whole(access) &&', 'true &&', 'apps/ops/test/unit/books.test.tsx', '流水按法人和账户'),
    ('apps/ops/src/live/books.ts', 'access.profile.grants.includes("OPS_CONTEXT")', 'true', 'apps/ops/test/unit/books.test.tsx', '流水按法人和账户'),
    ('apps/ops/src/live/books.ts', 'access.profile.role === "operator"', 'true', 'apps/ops/test/unit/books.test.tsx', '流水按法人和账户'),
    ('apps/ops/src/live/books.ts', 'grants.includes("CASH_REVERSE")', 'true', 'apps/ops/test/unit/books.test.tsx', '流水按法人和账户'),
    ('apps/ops/src/live/bookActions.ts', 'access.profile.grants.includes("REGISTRY_READ")', 'true', 'apps/ops/test/unit/books.test.tsx', '流水按法人和账户'),
    ('apps/ops/src/live/bookActions.ts', '&& row.reversible', '', 'apps/ops/test/unit/books.test.tsx', '流水按法人和账户'),
    ('apps/ops/src/live/books.ts', '!!party && validID(key)', 'validID(key)', 'apps/ops/test/unit/books.test.tsx', '账务筛选核对时区'),
    ('apps/ops/src/live/books.ts', '<= 9223372036854775807n', '<= 9999999999999999999n', 'apps/ops/test/unit/books.test.tsx', '账务筛选核对时区'),
    ('apps/ops/src/live/books.ts', 'out.from >= out.until', 'out.from > out.until', 'apps/ops/test/unit/books.test.tsx', '账务筛选核对时区'),
    ('apps/ops/src/live/books.ts', 'row.reversible === (row.blockedReason === "")', 'true', 'apps/ops/test/unit/books.test.tsx', '动作按币种严格配平'),
    ('apps/ops/src/live/books.ts', 'row.reverses !== row.id', 'true', 'apps/ops/test/unit/books.test.tsx', '动作按币种严格配平'),
    ('apps/ops/src/live/books.ts', 'row.reversedBy !== row.id', 'true', 'apps/ops/test/unit/books.test.tsx', '动作按币种严格配平'),
    ('apps/ops/src/live/books.ts', '(entry.side === "C") === entry.amount.startsWith("-")', 'true', 'apps/ops/test/unit/books.test.tsx', '动作按币种严格配平'),
    ('apps/ops/src/live/books.ts', '[...totals.values()].every((value) => value === 0n)', 'true', 'apps/ops/test/unit/books.test.tsx', '动作按币种严格配平'),
    ('apps/ops/src/live/books.ts', 'distinct(keys);\n    return;', 'return;', 'apps/ops/test/unit/books.test.tsx', '动作按币种严格配平'),
    ('apps/ops/src/live/books.ts', 'row.at < query.until', 'row.at <= query.until', 'apps/ops/test/unit/books.test.tsx', '动作按币种严格配平'),
    ('apps/ops/src/live/books.ts', 'entry.ledgerKey === query.ledgerKey', 'true', 'apps/ops/test/unit/books.test.tsx', '动作按币种严格配平'),
    ('apps/ops/src/live/books.ts', 'String((dayOf(asOf, clock) - dayOf(row.oldestAt, clock)) / 86400000) === row.ageDays', 'true', 'apps/ops/test/unit/books.test.tsx', '三页签按快照绑定'),
    ('apps/ops/src/live/books.ts', '(row.shadowState === "PREVIEW") === (row.shadowRelease !== null)', 'true', 'apps/ops/test/unit/books.test.tsx', '三页签按快照绑定'),
    ('apps/ops/src/live/books.ts', '!/[1-9]/.test(row.unallocated)', 'true', 'apps/ops/test/unit/books.test.tsx', '三页签按快照绑定'),
    ('apps/ops/src/live/books.ts', 'twice > cap', 'twice >= cap', 'apps/ops/test/unit/books.test.tsx', '三页签按快照绑定'),
    ('apps/ops/src/live/books.ts', 'whole % 2n === 1n', 'false', 'apps/ops/test/unit/books.test.tsx', '三页签按快照绑定'),
    ('apps/ops/src/live/books.ts', 'data.tab === query.tab', 'true', 'apps/ops/test/unit/books.test.tsx', '三页签按快照绑定'),
    ('apps/ops/src/live/bookActions.ts', 'current.kind === command.row.kind', 'true', 'apps/ops/test/unit/books.test.tsx', '冲正回单同时'),
    ('apps/ops/src/live/bookActions.ts', 'current.journalId === journal.id', 'true', 'apps/ops/test/unit/books.test.tsx', '冲正回单同时'),
    ('apps/ops/src/live/bookActions.ts', 'audit.reason === command.input.reason', 'true', 'apps/ops/test/unit/books.test.tsx', '冲正回单同时'),
    ('apps/ops/src/live/bookActions.ts', 'journal.proof === command.input.proof', 'true', 'apps/ops/test/unit/books.test.tsx', '冲正回单同时'),
    ('apps/ops/src/live/bookActions.ts', 'journal.operationId === result.operationId', 'true', 'apps/ops/test/unit/books.test.tsx', '冲正回单同时'),
    ('apps/ops/src/live/bookActions.ts', 'audit.oldValue === journal.amount', 'true', 'apps/ops/test/unit/books.test.tsx', '冲正回单同时'),
    ('apps/ops/src/live/bookActions.ts', '!(input.party && input.venue)', 'true', 'apps/ops/test/unit/books.test.tsx', '导出请求只带原筛选'),
    ('apps/ops/src/live/bookActions.ts', 'download.sha256 === audit.newValue', 'true', 'apps/ops/test/unit/books.test.tsx', '导出请求只带原筛选'),
    ('apps/ops/src/live/bookActions.ts', 'hash === file.sha256', 'true', 'apps/ops/test/unit/books.test.tsx', 'CSV 仅接受标准'),
    ('apps/ops/src/live/bookActions.ts', 'btoa(raw) === file.data', 'true', 'apps/ops/test/unit/books.test.tsx', 'CSV 仅接受标准'),
    ('apps/ops/src/live/bookActions.ts', 'file.rows === lines.length', 'true', 'apps/ops/test/unit/books.test.tsx', 'CSV 仅接受标准'),
    ('apps/ops/src/live/bookActions.ts', "cells[0] === `'${entity}`", 'true', 'apps/ops/test/unit/books.test.tsx', 'CSV 仅接受标准'),
    ('apps/ops/src/live/BooksPanel.tsx', '!stamp.current || stamp.current === token', 'true', 'apps/ops/test/unit/bookViews.test.tsx', '流水筛选与早截页'),
    ('apps/ops/src/live/BooksPanel.tsx', 'prior?.ledgerKey === entry.ledgerKey', 'true', 'apps/ops/test/unit/bookViews.test.tsx', '明细对照动作编号'),
    ('apps/ops/src/live/BooksPanel.tsx', 'record.id === row.id', 'true', 'apps/ops/test/unit/bookViews.test.tsx', '明细对照动作编号'),
    ('apps/ops/src/live/BooksPanel.tsx', 'returnTarget: tab', 'returnTarget: "fees"', 'apps/ops/test/unit/bookViews.test.tsx', '余额按账户'),
    ('apps/ops/src/live/bookActions.ts', 'URL.revokeObjectURL(url);', '', 'apps/ops/test/unit/bookViews.test.tsx', '导出二次确认'),
    ('apps/ops/src/live/BankResult.tsx', 'import { useLayoutEffect,', 'import { useEffect as useLayoutEffect,', 'apps/ops/test/unit/directory.test.tsx', '首次渲染的失焦事件'),
    ('apps/ops/src/live/Operations.tsx', 'privacy.current !== opened', 'false', 'apps/ops/test/unit/directory.test.tsx', '揭示在途切离或隐藏后'),
    ('apps/ops/src/live/Operations.tsx', 'document.hidden ? -1 : privacy.current', 'privacy.current', 'apps/ops/test/unit/directory.test.tsx', '揭示在途切离或隐藏后'),
# BG12-13 分层对账与核实
    ('apps/ops/src/live/reconChecks.ts', 'whole(access) &&', 'true &&', 'apps/ops/test/unit/reconChecks.test.tsx', '对账要同时有'),
    ('apps/ops/src/live/reconChecks.ts', 'grants.includes("OPS_CONTEXT")', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '对账要同时有'),
    ('apps/ops/src/live/reconChecks.ts', 'grants.includes("RECON_READ")', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '对账要同时有'),
    ('apps/ops/src/live/reconWrites.ts', 'page.items.includes(row)', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '对账要同时有'),
    ('apps/ops/src/live/reconWrites.ts', 'page.entity === access.profile.organization', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '对账要同时有'),
    ('apps/ops/src/live/reconWrites.ts', 'bankable(row) &&', 'true &&', 'apps/ops/test/unit/reconChecks.test.tsx', '对账要同时有'),
    ('apps/ops/src/live/reconWrites.ts', '&& !row.verification', '&& true', 'apps/ops/test/unit/reconChecks.test.tsx', '对账要同时有'),
    ('apps/ops/src/live/reconChecks.ts', 'page.owner === cut.owner', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', 'PG19 五层十三项'),
    ('apps/ops/src/live/reconChecks.ts', 'Date.parse(page.asOf) === Date.parse(cut.asOf)', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', 'PG19 五层十三项'),
    ('apps/ops/src/live/reconChecks.ts', 'clock.at(page.asOf).slice(0, 10) === page.day', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', 'PG19 五层十三项'),
    ('apps/ops/src/live/reconChecks.ts', 'row.code === codes[index]', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', 'PG19 五层十三项'),
    ('apps/ops/src/live/reconChecks.ts', 'page.state === state(all)', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', 'PG19 五层十三项'),
    ('apps/ops/src/live/reconChecks.ts', 'row[k] === String(sums[k])', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', 'PG19 五层十三项'),
    ('apps/ops/src/live/reconChecks.ts', 'key > prior', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', 'PG19 五层十三项'),
    ('apps/ops/src/live/reconChecks.ts', 'BigInt(page.items.length) === size', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', 'PG19 五层十三项'),
    ('apps/ops/src/live/reconChecks.ts', 'count > 0n', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '银行范围未签'),
    ('apps/ops/src/live/reconChecks.ts', 'row.reason === page.bankScope && !row.account', 'row.reason === page.bankScope', 'apps/ops/test/unit/reconChecks.test.tsx', '银行范围未签'),
    ('apps/ops/src/live/reconChecks.ts', '!row.observed', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '银行范围未签'),
    ('apps/ops/src/live/reconChecks.ts', 'row.recordedAt >= page.asOf', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '银行范围未签'),
    ('apps/ops/src/live/reconChecks.ts', 'row.difference !== null,', 'true,', 'apps/ops/test/unit/reconChecks.test.tsx', '银行范围未签'),
    ('apps/ops/src/live/reconChecks.ts', 'row.id.startsWith(head)', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '银行范围未签'),
    ('apps/ops/src/live/reconChecks.ts', 'delta === signedUnits(row.observed) - signedUnits(row.expected)', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '逐分量核对方向'),
    ('apps/ops/src/live/reconChecks.ts', 'magnitude <= exact(row.tolerance, 18)', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '逐分量核对方向'),
    ('apps/ops/src/live/reconChecks.ts', 'if (!allowed) requireShape(row.code === "RECON-03")', 'if (!allowed) requireShape(true)', 'apps/ops/test/unit/reconChecks.test.tsx', '逐分量核对方向'),
    ('apps/ops/src/live/reconChecks.ts', 'BigInt(open.length) <= BigInt(check.unexplained)', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '逐分量核对方向'),
    ('apps/ops/src/live/reconChecks.ts', 'row.verification.at >= page.asOf', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '逐分量核对方向'),
    ('apps/ops/src/live/reconChecks.ts', '!(value.startsWith("-") && n === 0n)', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '银行观测保留原微秒'),
    ('apps/ops/src/live/reconChecks.ts', 'asset === "JPY" ? 0 : 2', '2', 'apps/ops/test/unit/reconChecks.test.tsx', '银行观测保留原微秒'),
    ('apps/ops/src/live/reconWrites.ts', 'expectedVersion: row.version', 'expectedVersion: "0"', 'apps/ops/test/unit/reconChecks.test.tsx', '银行观测保留原微秒'),
    ('apps/ops/src/live/reconWrites.ts', 'audit.reason === action.input.reason', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '回执绑定动作'),
    ('apps/ops/src/live/reconWrites.ts', 'audit.version === String(BigInt(action.row.version) + 1n)', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '回执绑定动作'),
    ('apps/ops/src/live/reconWrites.ts', 'audit.oldValue === action.row.observed', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '回执绑定动作'),
    ('apps/ops/src/live/reconWrites.ts', 'audit.version === action.row.version', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '回执绑定动作'),
    ('apps/ops/src/live/reconWrites.ts', 'audit.newValue === "VERIFIED"', 'true', 'apps/ops/test/unit/reconChecks.test.tsx', '回执绑定动作'),
    ('apps/ops/src/live/reconWrites.ts', 'w.note(audit.reason);', '', 'apps/ops/test/unit/reconChecks.test.tsx', '银行观测、核实凭据与原因'),
    ('apps/ops/src/live/ReconBoard.tsx', '!token.current || next === token.current', 'true', 'apps/ops/test/unit/reconViews.test.tsx', '批次按原时区展示'),
    ('apps/ops/src/live/ReconRows.tsx', 'authorized(access, "EXTERNAL_READ")', 'true', 'apps/ops/test/unit/reconViews.test.tsx', '按真实线索跳转'),
    ('apps/ops/src/live/ReconRows.tsx', 'evidenceScope={JSON.stringify([value, proof])}', 'evidenceScope={value}', 'apps/ops/test/unit/reconViews.test.tsx', '录入银行观测与核实分'),
    ('apps/ops/src/live/ReconRows.tsx', '&& safeAlias(proof)', '&& true', 'apps/ops/test/unit/reconViews.test.tsx', '录入银行观测与核实分'),
    ('apps/ops/src/live/ReconRows.tsx', 'checkReason={safeName}', 'checkReason={undefined}', 'apps/ops/test/unit/reconViews.test.tsx', '录入银行观测与核实分'),
# BG09-10 收付、结算、划转和换汇
    ('apps/ops/src/live/movementWrites.ts', 'journal.amount === leg.amount.replace(/^-/, "")', 'true', 'apps/ops/test/unit/movements.test.tsx', '资金回执逐项核对'),
    ('apps/ops/src/live/movements.ts', 'value.startsWith("-") === (side === "out")', 'true', 'apps/ops/test/unit/movements.test.tsx', '收正付负'),
    ('apps/ops/src/live/movements.ts', 'access.profile.role === "operator"', 'true', 'apps/ops/test/unit/movements.test.tsx', '权限区分客户范围'),
    ('apps/ops/src/live/movements.ts', 'grants.includes("CASH_REGISTER")', 'grants.includes("CASH_READ")', 'apps/ops/test/unit/movements.test.tsx', '权限区分客户范围'),
    ('apps/ops/src/live/movements.ts', 'grants.includes("BANK_REVEAL")', 'grants.includes("CASH_READ")', 'apps/ops/test/unit/movements.test.tsx', '权限区分客户范围'),
    ('apps/ops/src/live/movements.ts', 'grants.includes("BENEFICIARY_READ")', 'grants.includes("CASH_READ")', 'apps/ops/test/unit/movements.test.tsx', '权限区分客户范围'),
    ('apps/ops/src/live/movements.ts', 'partyAllowed(access, party)', 'true', 'apps/ops/test/unit/movements.test.tsx', '权限区分客户范围'),
    ('apps/ops/src/live/movements.ts', 'customer(kind) || whole(access)', 'true', 'apps/ops/test/unit/movements.test.tsx', '权限区分客户范围'),
    ('apps/ops/src/live/movements.ts', 'row.at <= page.asOf', 'true', 'apps/ops/test/unit/movements.test.tsx', '登记列表只收'),
    ('apps/ops/src/live/movements.ts', 'leg.occurredAt <= row.at', 'true', 'apps/ops/test/unit/movements.test.tsx', '登记列表只收'),
    ('apps/ops/src/live/movements.ts', 'compact(leg.amount) === leg.amount', 'true', 'apps/ops/test/unit/movements.test.tsx', '收正付负'),
    ('apps/ops/src/live/movements.ts', 'account.version === line.externalVersion', 'true', 'apps/ops/test/unit/movements.test.tsx', '收正付负'),
    ('apps/ops/src/live/movements.ts', 'row.version === leg.recipientVersion', 'true', 'apps/ops/test/unit/movements.test.tsx', '收正付负'),
    ('apps/ops/src/live/movements.ts', '!leg.recipientVersion && !leg.revealId', 'true', 'apps/ops/test/unit/movements.test.tsx', '收正付负'),
    ('apps/ops/src/live/movements.ts', 'a.amount === `-${b.amount}`', 'true', 'apps/ops/test/unit/movements.test.tsx', '划转及换汇'),
    ('apps/ops/src/live/movements.ts', 'a.currency !== b.currency', 'true', 'apps/ops/test/unit/movements.test.tsx', '划转及换汇'),
    ('apps/ops/src/live/movements.ts', 'a.proof !== b.proof', 'true', 'apps/ops/test/unit/movements.test.tsx', '划转及换汇'),
    ('apps/ops/src/live/movements.ts', 'normalize(a.reference) !== normalize(b.reference)', 'true', 'apps/ops/test/unit/movements.test.tsx', '划转及换汇'),
    ('apps/ops/src/live/movements.ts', 'requireShape(!!b.network);', '', 'apps/ops/test/unit/movements.test.tsx', '划转及换汇'),
    ('apps/ops/src/live/movements.ts', 'phase === "preview"', 'true', 'apps/ops/test/unit/movements.test.tsx', '经纪商凭据'),
    ('apps/ops/src/live/movements.ts', 'Date.parse(expiresAt) > Date.now()', 'true', 'apps/ops/test/unit/movements.test.tsx', '银行揭示与登记号'),
    ('apps/ops/src/live/movementPlan.ts', 'q % 2n !== 0n', 'true', 'apps/ops/test/unit/movements.test.tsx', '换汇显示'),
    ('apps/ops/src/live/movementPlan.ts', 'difference * 10000n * scale > projected', 'difference * 10000n * scale >= projected', 'apps/ops/test/unit/movements.test.tsx', '换汇显示'),
    ('apps/ops/src/live/movementPlan.ts', 'after === netAfter(netBefore, checked(legs[0]).amount)', 'true', 'apps/ops/test/unit/movements.test.tsx', '净额精确到'),
    ('apps/ops/src/live/movementPlan.ts', 'before * payment < 0n', 'false', 'apps/ops/test/unit/movements.test.tsx', '净额精确到'),
    ('apps/ops/src/live/movementPlan.ts', 'absolute(payment) > absolute(before)', 'absolute(payment) >= absolute(before)', 'apps/ops/test/unit/movements.test.tsx', '净额精确到'),
    ('apps/ops/src/live/movementPlan.ts', 'plan.operationId === input.operationId', 'true', 'apps/ops/test/unit/movements.test.tsx', '净额精确到'),
    ('apps/ops/src/live/movementPlan.ts', '!!plan.snapshot === plan.canSubmit', 'true', 'apps/ops/test/unit/movements.test.tsx', '净额精确到'),
    ('apps/ops/src/live/movementPlan.ts', 'actual[key] === checked(input.legs[i])[key]', 'true', 'apps/ops/test/unit/movements.test.tsx', '分录顺序'),
    ('apps/ops/src/live/movementPlan.ts', 'ext.amount === amount', 'true', 'apps/ops/test/unit/movements.test.tsx', '分录顺序'),
    ('apps/ops/src/live/movementPlan.ts', 'other.category === counter', 'true', 'apps/ops/test/unit/movements.test.tsx', '分录顺序'),
    ('apps/ops/src/live/movementPlan.ts', 'other.side !== ext.side', 'true', 'apps/ops/test/unit/movements.test.tsx', '分录顺序'),
    ('apps/ops/src/live/movementPlan.ts', 'other.amount === render(-signed(amount))', 'true', 'apps/ops/test/unit/movements.test.tsx', '分录顺序'),
    ('apps/ops/src/live/movementPlan.ts', 'i === entries.length', 'true', 'apps/ops/test/unit/movements.test.tsx', '分录顺序'),
    ('apps/ops/src/live/movementWrites.ts', 'operationId !== request.operationId', 'true', 'apps/ops/test/unit/movements.test.tsx', '银行揭示与登记号'),
    ('apps/ops/src/live/movementWrites.ts', 'disclosure.revealId === receipt.operationId', 'true', 'apps/ops/test/unit/movements.test.tsx', '银行揭示与登记号'),
    ('apps/ops/src/live/movementWrites.ts', 'disclosure.number.slice(-4) === target?.bank?.last4', 'true', 'apps/ops/test/unit/movements.test.tsx', '银行揭示与登记号'),
    ('apps/ops/src/live/movementWrites.ts', 'operationId === request.operationId', 'true', 'apps/ops/test/unit/movements.test.tsx', '预览没有认领号'),
    ('apps/ops/src/live/movementWrites.ts', '!plan.warnings.length || confirmed', 'true', 'apps/ops/test/unit/movements.test.tsx', '预览没有认领号'),
    ('apps/ops/src/live/movementWrites.ts', 'journal.proof === leg.proof', 'true', 'apps/ops/test/unit/movements.test.tsx', '资金回执逐项核对'),
    ('apps/ops/src/live/movementWrites.ts', 'journal.debit === debit?.ledgerKey', 'true', 'apps/ops/test/unit/movements.test.tsx', '资金回执逐项核对'),
    ('apps/ops/src/live/movementWrites.ts', 'audit.resourceId === operationId', 'true', 'apps/ops/test/unit/movements.test.tsx', '资金回执逐项核对'),
    ('apps/ops/src/live/movementWrites.ts', 'current.kind === request.kind', 'true', 'apps/ops/test/unit/movements.test.tsx', '资金回执逐项核对'),
    ('apps/ops/src/live/MovementEditor.tsx', 'if (controller.current) return;', '', 'apps/ops/test/unit/movementViews.test.tsx', '切离前双击预览'),
    ('apps/ops/src/live/MovementEditor.tsx', 'plan.warnings.length > 0 && !confirmed', 'false', 'apps/ops/test/unit/movementViews.test.tsx', '新增收款先预览'),
    ('apps/ops/src/live/MovementEditor.tsx', '!w.label(form.proof)', 'false', 'apps/ops/test/unit/movementViews.test.tsx', '银行付款在白名单'),
    ('apps/ops/src/live/MovementEditor.tsx', 'Date.parse(expiresAt) - Date.now()', '120000', 'apps/ops/test/unit/movementViews.test.tsx', '银行查阅响应前失焦'),
    ('apps/ops/src/live/MovementsPanel.tsx', '!cursors.has(data.nextCursor)', 'true', 'apps/ops/test/unit/movementViews.test.tsx', '账户和白名单逐页校验'),
# BG09-10 历史冲正权限
    ('apps/ops/src/live/Cash.tsx', 'correctionPermission(desk.access)', 'true', 'apps/ops/test/unit/liveFlow.test.tsx', '历史冲正缺任意'),
    ('apps/ops/src/live/transactions.ts', '!correctionPermission(access)) ||', 'false) ||', 'apps/ops/test/unit/transactions.test.ts', '旧冲正缺权'),
    ('apps/ops/src/live/transactions.ts', 'return correctionPermission(access);', 'return true;', 'apps/ops/test/unit/transactions.test.ts', '旧冲正缺权'),
    ('apps/ops/src/live/transactions.ts', 'if (!canInspect(access, pointer))', 'if (false)', 'apps/ops/test/unit/transactions.test.ts', '旧冲正缺权'),
    ('apps/ops/src/live/transactions.ts', 'receipt.audit.kind !== "CASH_REVERSE" || correctionPermission(access)', 'true', 'apps/ops/test/unit/transactions.test.ts', '旧冲正缺权'),
    ('apps/ops/src/live/transactions.ts', 'issue.code === "MOVEMENT_REQUIRED"', 'false', 'apps/ops/test/unit/transactions.test.ts', '旧冲正缺权'),
    ('apps/ops/src/live/Operations.tsx', 'canInspect(access, result.pointer) ?', 'true ?', 'apps/ops/test/unit/liveFlow.test.tsx', '历史冲正缺任意'),
# BG26-routing 体检和向导按实际规则分区定位
    ('apps/ops/src/live/Checkup.tsx', 'ANCHOR_RATE: { page: "rules", ruleSection: "settings" }', 'ANCHOR_RATE: { page: "settings" }', 'apps/ops/test/unit/checkup.test.tsx', '体检定位'),
    ('apps/ops/src/live/Checkup.tsx', 'DEPEG_THRESHOLD: { page: "rules", ruleSection: "settings" }', 'DEPEG_THRESHOLD: { page: "settings" }', 'apps/ops/test/unit/checkup.test.tsx', '体检定位'),
    ('apps/ops/src/live/Checkup.tsx', 'POSITION_BAND: { page: "rules", ruleSection: "risk" }', 'POSITION_BAND: { page: "risk" }', 'apps/ops/test/unit/checkup.test.tsx', '体检定位'),
    ('apps/ops/src/live/Checkup.tsx', 'POSITION_LIMIT: { page: "rules", ruleSection: "risk" }', 'POSITION_LIMIT: { page: "risk" }', 'apps/ops/test/unit/checkup.test.tsx', '体检定位'),
    ('apps/ops/src/live/Checkup.tsx', 'VENUE_FEE: { page: "rules", ruleSection: "venues" }', 'VENUE_FEE: { page: "settings" }', 'apps/ops/test/unit/checkup.test.tsx', '体检定位'),
    ('apps/ops/src/live/Checkup.tsx', 'STALE_SPEC: { page: "rules", ruleSection: "venues" }', 'STALE_SPEC: { page: "settings" }', 'apps/ops/test/unit/checkup.test.tsx', '体检定位'),
    ('apps/ops/src/live/Checkup.tsx', 'MISSING_SPREAD: { page: "rules", ruleSection: "prices" }', 'MISSING_SPREAD: { page: "prices" }', 'apps/ops/test/unit/checkup.test.tsx', '体检定位'),
    ('apps/ops/src/live/Checkup.tsx', 'TIER_LIMIT: { page: "rules", ruleSection: "prices" }', 'TIER_LIMIT: { page: "prices" }', 'apps/ops/test/unit/checkup.test.tsx', '体检定位'),
    ('apps/ops/src/live/Checkup.tsx', 'row.code === "NO_ROUTE" && row.instrument', 'false', 'apps/ops/test/unit/checkup.test.tsx', '场所尚未开户'),
    ('apps/ops/src/live/Checkup.tsx', 'id={row.resourceId}', 'id=""', 'apps/ops/test/unit/checkup.test.tsx', '体检定位'),
    ('apps/ops/src/live/Checkup.tsx', 'guide.id === "VENUE" && index === 2', 'false', 'apps/ops/test/unit/checkup.test.tsx', '受控跳转传递'),
    ('apps/ops/src/live/Checkup.tsx', 'returnTarget: `${filter}@${row.id}`', 'returnTarget: "ALL"', 'apps/ops/test/unit/checkup.test.tsx', '按体检项进入规则分区'),
    ('apps/ops/src/live/Checkup.tsx', 'returnTarget: guide.id', 'returnTarget: ""', 'apps/ops/test/unit/checkup.test.tsx', '受控跳转传递'),
    ('apps/ops/src/live/PolicyBoard.tsx', 'desk.origin?.ruleSection ?? ""', '""', 'apps/ops/test/unit/checkup.test.tsx', '按体检项进入规则分区'),
    ('apps/ops/src/live/inspection.ts', ': !!row.venue', ': true', 'apps/ops/test/unit/checkup.test.tsx', '七红五黄与告警定位'),
    ('apps/ops/src/live/inspection.ts', ': !!row.venue', ': false', 'apps/ops/test/unit/checkup.test.tsx', '场所尚未开户'),
# BG26-log 场所开关历史和银行揭示分区
    ('apps/ops/src/live/auditQueries.ts', '"venues",', '', 'apps/ops/test/unit/auditLog.test.tsx', '场所开关修改'),
    ('apps/ops/src/live/auditQueries.ts', '"registry",', '', 'apps/ops/test/unit/auditLog.test.tsx', '配置仅含已生效'),
    ('apps/ops/src/live/auditQueries.ts', '"beneficiaries",', '', 'apps/ops/test/unit/auditLog.test.tsx', '配置仅含已生效'),
    ('apps/ops/src/live/auditQueries.ts', 'row.kind !== "BANK_REVEAL" &&', '', 'apps/ops/test/unit/auditLog.test.tsx', '查阅银行原号'),
# BG15-zone 对账截点和核实时点的业务日与微秒
    ('apps/ops/src/live/reconChecks.ts', 'stamp.slice(23, 26)', '"000"', 'apps/ops/test/unit/reconViews.test.tsx', '已核实保留红项'),
    ('apps/ops/src/live/ReconBoard.tsx', 'batchTime(page.zone, page.asOf)', 'page.asOf', 'apps/ops/test/unit/reconViews.test.tsx', '已核实保留红项'),
    ('apps/ops/src/live/ReconRows.tsx', 'batchTime(page.zone, row.recordedAt)', 'row.recordedAt', 'apps/ops/test/unit/reconViews.test.tsx', '已核实保留红项'),
    ('apps/ops/src/live/ReconRows.tsx', 'batchTime(page.zone, v.at)', 'v.at', 'apps/ops/test/unit/reconViews.test.tsx', '已核实保留红项'),
    ('apps/ops/src/live/ReconRows.tsx', 'batchTime(page.zone, page.asOf)', 'page.asOf', 'apps/ops/test/unit/reconViews.test.tsx', '录入银行观测与核实'),
# BG15-confirm 历史冲正和履约核销二次核对
    ('apps/ops/src/live/Cash.tsx', '!!line.debit.trim() && !!line.credit.trim()', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '收付列表按法人'),
    ('apps/ops/src/live/Cash.tsx', '["原借方", journal.debit]', '["原借方", journal.credit]', 'apps/ops/test/unit/liveFlow.test.tsx', '资金登记只接受新版路径'),
    ('apps/ops/src/live/Cash.tsx', '["冲正借方", journal.credit]', '["冲正借方", journal.debit]', 'apps/ops/test/unit/liveFlow.test.tsx', '资金登记只接受新版路径'),
    ('apps/ops/src/live/Cash.tsx', '["冲正贷方", journal.debit]', '["冲正贷方", journal.credit]', 'apps/ops/test/unit/liveFlow.test.tsx', '资金登记只接受新版路径'),
    ('apps/ops/src/live/Settlement.tsx', '["核销方向", row.direction === "IN" ? "收款" : "交付"]', '["核销方向", "收款"]', 'apps/ops/test/unit/liveFlow.test.tsx', '交付核销复核'),
    ('apps/ops/src/live/Settlement.tsx', '["来源流水", row.id]', '["来源流水", row.journal]', 'apps/ops/test/unit/liveFlow.test.tsx', '订单直接查看履约'),
    ('apps/ops/src/live/Settlement.tsx', '["客户机构", order.party]', '["客户机构", order.id]', 'apps/ops/test/unit/liveFlow.test.tsx', '订单直接查看履约'),
# BG15-move 跨页面客户和筛选
    ('apps/ops/src/live/MovementEditor.tsx', '!Object.hasOwn(clients, preset)', 'false', 'apps/ops/test/unit/movementViews.test.tsx', '全域待结算'),
    ('apps/ops/src/live/MovementsPanel.tsx', 'search.form !== draft', 'false', 'apps/ops/test/unit/movementViews.test.tsx', '只读历史'),
    ('apps/ops/src/live/BooksPanel.tsx', 'label: `${row.party}\u3000·\u3000${money(row.amount, row.currency)}`', 'label: money(row.amount,row.currency)', 'apps/ops/test/unit/movementViews.test.tsx', '全域待结算'),
# BG15-view 受阻腿的对冲影响
    ('apps/ops/src/live/PolicyBoard.tsx', '该腿无可用场所，币对敞口无法对冲', '无可用场所', 'apps/ops/test/unit/policyBoard.test.tsx', '在用币对保留'),
    ('apps/ops/src/live/PolicyBoard.tsx', '<span data-warn="true">该腿无可用场所', '<span data-warn="false">该腿无可用场所', 'apps/ops/test/unit/policyBoard.test.tsx', '在用币对保留'),
    ('apps/ops/src/live/reconChecks.ts', 'const placeholder = bank && row.field === "MAPPING" && !row.account;', 'const placeholder = false;', 'apps/ops/test/unit/reconChecks.test.tsx', '未绑定外部银行'),
    ('apps/ops/src/live/reconChecks.ts', '!row.expected && !!row.venue && !!row.reference', '!!row.venue && !!row.reference', 'apps/ops/test/unit/reconChecks.test.tsx', '未绑定外部银行'),
    ('apps/ops/src/live/reconChecks.ts', '!row.expected && !!row.venue && !!row.reference', '!row.expected', 'apps/ops/test/unit/reconChecks.test.tsx', '未绑定外部银行'),
    ('apps/ops/src/live/reconChecks.ts', 'row.reason === "UNMAPPED" && row.version === "0"', 'row.version === "0"', 'apps/ops/test/unit/reconChecks.test.tsx', '未绑定外部银行'),
    ('apps/ops/src/live/ReconRows.tsx', '(row.code !== "RECON-09" || !!row.account) &&', '', 'apps/ops/test/unit/reconViews.test.tsx', '缺少账本时'),
    ('apps/ops/src/live/ReconRows.tsx', 'const external = row.code === "RECON-09" ? row.reference : "";', 'const external = "";', 'apps/ops/test/unit/reconViews.test.tsx', '缺少账本时'),
# BG15-time 读取时点与批次原截点
    ('packages/contracts/src/operations.ts', 'export const users = object({\n  asOf: timestamp,', 'export const users = object({\n  asOf: optional(text),', 'apps/ops/test/unit/liveAdmin.test.tsx', '用户列表、外单核查'),
    ('packages/contracts/src/operations.ts', 'const reviewFields = {\n  asOf: timestamp,', 'const reviewFields = {\n  asOf: optional(text),', 'apps/ops/test/unit/liveAdmin.test.tsx', '用户列表、外单核查'),
    ('apps/ops/src/live/Customers.tsx', '<ReadTime label="客户用户快照" asOf={data.asOf} />', 'null', 'apps/ops/test/unit/liveAdmin.test.tsx', '切机构清空待确认'),
    ('apps/ops/src/live/Review.tsx', 'asOf={item.asOf}', 'asOf={item.lastEvent}', 'apps/ops/test/unit/liveFlow.test.tsx', '告警到穿透再到外单'),
    ('apps/ops/src/live/Reconciliation.tsx', 'asOf={page.asOf}', 'asOf={page.items[0].asOf}', 'apps/ops/test/unit/liveFlow.test.tsx', '对账差异按批次编号'),
    ('apps/ops/src/live/Reconciliation.tsx', 'businessTime(row.zone).at(row.asOf)', 'businessTime(row.zone).at(row.asOf).slice(0,10)', 'apps/ops/test/unit/liveFlow.test.tsx', '对账差异按批次编号'),
    ('apps/ops/src/live/ReconBoard.tsx', '<ReadTime label="批次列表快照" asOf={page.asOf} />', 'null', 'apps/ops/test/unit/reconViews.test.tsx', '批次按原时区展示'),
# BG15-options 分次读取时间和试算口径
    ('apps/ops/src/live/RegistryControls.tsx', 'reads.push(page.asOf);', 'reads.splice(0,reads.length,page.asOf);', 'apps/ops/test/unit/registry.test.ts', '只使用启用字典页'),
    ('apps/ops/src/live/MovementsPanel.tsx', 'reads.push(page.asOf);', 'reads.splice(0,reads.length,page.asOf);', 'apps/ops/test/unit/movementViews.test.tsx', '账户和白名单逐页'),
    ('apps/ops/src/live/MovementsPanel.tsx', 'checkRecipients(page, access, status);\n        reads.push(page.asOf);', 'checkRecipients(page, access, status);', 'apps/ops/test/unit/movementViews.test.tsx', '新增收款先预览'),
    ('apps/ops/src/live/Items.tsx', 'others.at(-1)', 'undefined', 'apps/ops/test/unit/movementViews.test.tsx', '新增收款先预览'),
    ('apps/ops/src/live/PaymentLeg.tsx', '<ReadTime label="净额快照" asOf={data.asOf} />', '', 'apps/ops/test/unit/movementViews.test.tsx', '余额穿透预填方向'),
    ('apps/ops/src/live/Settlement.tsx', '<ReadTime label="客户能力快照" asOf={policy.asOf} />', '<ReadTime label="客户能力快照" asOf={order.asOf} />', 'apps/ops/test/unit/liveFlow.test.tsx', '订单直接查看履约'),
# BG15-pages 跨页核销快照、复核操作号与限定回执
    ('apps/ops/src/live/Remote.tsx', 'prior.snapshot === current.snapshot', 'true', 'apps/ops/test/unit/fundingPages.test.tsx', '同一核销号不可跨页'),
    ('apps/ops/src/live/Remote.tsx', '!prior.ids.some((key) => keys.has(key))', 'true', 'apps/ops/test/unit/fundingPages.test.tsx', '同一核销号不可跨页'),
    ('apps/ops/src/live/Remote.tsx', 'read(issue, result.body).code === "VERSION_CONFLICT"', 'false', 'apps/ops/test/unit/fundingPages.test.tsx', '收付翻页发生版本冲突'),
    ('apps/ops/src/live/Cash.tsx', '[data.revision, data.asOf]', '[data.asOf]', 'apps/ops/test/unit/fundingPages.test.tsx', '收付拒绝跨页重复'),
    ('apps/ops/src/live/Settlement.tsx', 'order.allocations.length + sources.size - allocated.size <= fundingLimit', 'order.allocations.length <= fundingLimit', 'apps/ops/test/unit/fundingPages.test.tsx', '履约正常页面要求核销'),
    ('apps/ops/src/live/Settlement.tsx', 'row.allocations.map((item) => item.journal)', 'row.allocations.map((item) => item.operationId)', 'apps/ops/test/unit/fundingPages.test.tsx', '核销凭证区分重名操作号'),
    ('apps/ops/src/live/Settlement.tsx', 'order.allocations.map((item) => item.journal)', 'order.allocations.map((item) => item.operationId)', 'apps/ops/test/unit/fundingPages.test.tsx', '核销凭证区分重名操作号'),
    ('apps/ops/src/live/Settlement.tsx', 'row.allocations.map((item) => item.journal)', 'row.sources.map((item) => item.id)', 'apps/ops/test/unit/fundingPages.test.tsx', '同凭据多页不拼账'),
    ('packages/contracts/src/operations.ts', 'export const obligation = object(terms);', 'export const obligation = object({...terms, allocationOnly:optional(boolean)});', 'apps/ops/test/unit/fundingPages.test.tsx', '履约正常页面要求核销'),
    ('apps/ops/src/live/transactions.ts', 'row.allocations.length === 1', 'true', 'apps/ops/test/unit/fundingPages.test.tsx', '拒绝串单'),
    ('apps/ops/src/live/transactions.ts', 'audit.resourceId === row.id', 'true', 'apps/ops/test/unit/fundingPages.test.tsx', '拒绝串单'),
    ('apps/ops/src/live/transactions.ts', 'source?.journal === command.input.journal', 'true', 'apps/ops/test/unit/fundingPages.test.tsx', '拒绝串单'),
    ('apps/ops/src/live/transactions.ts', 'exact(claim.amount, 18) === exact(command.input.amount, 18)', 'true', 'apps/ops/test/unit/fundingPages.test.tsx', '拒绝串单'),
    ('apps/ops/src/live/transactions.ts', 'return writable(access, "SETTLEMENT_READ", "SETTLEMENT_ALLOCATE");', 'return true;', 'apps/ops/test/unit/fundingPages.test.tsx', '核销读权或经办权撤销'),
    ('apps/ops/src/live/transactions.ts', '!command && row.allocationOnly === true && row.sources.length === 0', 'false', 'apps/ops/test/unit/fundingPages.test.tsx', '新核销回执仅含本次'),
# BG15-history 原号查证、单项定位与分段批次
    ('apps/ops/src/live/transactions.ts', '["rules", "journals", "balances", "review", "differences"]', '["rules", "journals", "balances", "differences"]', 'apps/ops/test/unit/history.test.tsx', '查回历史核查结果'),
    ('apps/ops/src/live/transactions.ts', '["rules", "journals", "balances", "review", "differences"]', '["rules", "journals", "balances", "review"]', 'apps/ops/test/unit/history.test.tsx', '查回跟进后只看该项'),
    ('apps/ops/src/live/transactions.ts', 'result.audit.resourceId === result.current.externalId', 'true', 'apps/ops/test/unit/history.test.tsx', '回查外单或跟进必须'),
    ('apps/ops/src/live/transactions.ts', 'result.audit.resourceId === row.id', 'true', 'apps/ops/test/unit/history.test.tsx', '回查外单或跟进必须'),
    ('apps/ops/src/live/transactions.ts', 'return writable(access, "EXTERNAL_READ", "EXTERNAL_REVIEW");', 'return true;', 'apps/ops/test/unit/history.test.tsx', '回查外单或跟进必须'),
    ('apps/ops/src/live/transactions.ts', 'return writable(access, "RECON_READ", "RECON_FOLLOWUP");', 'return true;', 'apps/ops/test/unit/history.test.tsx', '回查外单或跟进必须'),
    ('apps/ops/src/live/transactions.ts', '/^H-[1-9]\\d{0,18}$/.test(result.current.externalId)', 'true', 'apps/ops/test/unit/history.test.tsx', '外单编号即便与审计相符'),
    ('apps/ops/src/live/transactions.ts', 'row.batch === row.id.replace(/^D-(\\d+)-\\d+$/, "B-$1")', 'true', 'apps/ops/test/unit/history.test.tsx', '原号查询不能用串批'),
    ('apps/ops/src/live/navigation.ts', 'target = command.input.findingId;', 'target = command.batch;', 'apps/ops/test/unit/history.test.tsx', '跨页跟进后精确重读'),
    ('apps/ops/src/live/Reconciliation.tsx', 'groups.has(finding)', 'true', 'apps/ops/test/unit/history.test.tsx', '按差异直查后拒绝错对象'),
    ('apps/ops/src/live/Reconciliation.tsx', 'row.cursors.length === 0', 'true', 'apps/ops/test/unit/history.test.tsx', '按差异直查后拒绝错对象'),
    ('apps/ops/src/live/Reconciliation.tsx', 'prior.signature === signature', 'true', 'apps/ops/test/unit/history.test.tsx', '分段差异的截点'),
    ('apps/ops/src/live/Reconciliation.tsx', 'note.at <= oldest', 'true', 'apps/ops/test/unit/history.test.tsx', '分段差异的截点'),
    ('apps/ops/src/live/Reconciliation.tsx', 'BigInt(unique.size) === count', 'true', 'apps/ops/test/unit/history.test.tsx', '分段差异的截点'),
    ('apps/ops/src/live/Reconciliation.tsx', 'row.nextCursor.length <= 128', 'true', 'apps/ops/test/unit/history.test.tsx', '按差异直查后拒绝错对象'),
    ('apps/ops/src/live/Reconciliation.tsx', 'data.findingCount === row.findingCount', 'true', 'apps/ops/test/unit/history.test.tsx', '分段差异拒绝漏明细'),
    ('apps/ops/src/live/monitoring.ts', 'batch.summaryOnly && !batch.findings.length && !batch.cursors.length', 'true', 'apps/ops/test/unit/history.test.tsx', '穿透摘要禁止混载'),
    ('apps/ops/src/live/Workbench.tsx', 'desk.open("differences", batch.id)', 'desk.open("differences")', 'apps/ops/test/unit/history.test.tsx', '穿透大批次仅展示摘要'),
    ('apps/ops/src/live/monitoring.ts', '!differenceSummary && !differences.length', 'true', 'apps/ops/test/unit/history.test.tsx', '风险页拒绝无权'),
    ('apps/ops/src/live/monitoring.ts', '!differences.length && batchPattern.test(differenceSummary.batch)', 'batchPattern.test(differenceSummary.batch)', 'apps/ops/test/unit/history.test.tsx', '风险页拒绝无权'),
    ('apps/ops/src/live/monitoring.ts', 'differences.length <= 100', 'true', 'apps/ops/test/unit/history.test.tsx', '风险页拒绝无权'),
    ('packages/contracts/src/operations.ts', 'asset: blank(reconSymbol)', 'asset: blank(asset)', 'apps/ops/test/unit/history.test.tsx', '风险差异过大'),
    ('packages/contracts/src/operations.ts', 'asset: reconSymbol', 'asset: asset', 'apps/ops/test/unit/history.test.tsx', '原批次同场所同币对'),
    ('apps/ops/src/live/Reconciliation.tsx', 'item.asset.includes("/")', 'false', 'apps/ops/test/unit/history.test.tsx', '风险差异过大'),
    ('packages/operations/src/Supervision.tsx', 'row.asset.includes("/")', 'false', 'apps/ops/test/unit/history.test.tsx', '原批次同场所同币对'),
    ('packages/operations/src/Supervision.tsx', '${key}/${count}', '${row.source}/${row.asset}', 'apps/ops/test/unit/history.test.tsx', '原批次同场所同币对'),
    ('apps/ops/src/live/Workbench.tsx', 'desk.open("differences", id)', 'desk.open("differences")', 'apps/ops/test/unit/history.test.tsx', '风险差异过大'),
# BG15-account BNF-04 核销所选账户、跨页一致性与历史回执
    ('packages/contracts/src/operations.ts', '{ ...source, account: ref }', '{ ...source, account: optional(ref) }', 'apps/ops/test/unit/fundingPages.test.tsx', '来源账户只接受可信别名'),
    ('packages/contracts/src/operations.ts', '{ ...source, account: optional(ref) }', '{ ...source, account: ref }', 'apps/ops/test/unit/fundingPages.test.tsx', '读取历史核销允许缺来源账户'),
    ('apps/ops/src/live/Settlement.tsx', '["来源账户别名", row.account]', '["来源账户别名", row.id]', 'apps/ops/test/unit/liveFlow.test.tsx', '订单直接查看履约'),
    ('apps/ops/src/live/Settlement.tsx', '["来源账户", row.account]', '["来源账户", row.asset]', 'apps/ops/test/unit/liveFlow.test.tsx', '交付核销复核展示所属机构'),
    ('apps/ops/src/live/Settlement.tsx', 'prior === undefined || prior === signature', 'true', 'apps/ops/test/unit/fundingPages.test.tsx', '核销同一来源跨页'),
    ('apps/ops/src/live/Settlement.tsx', 'sourceAccount: row.account', 'sourceAccount: row.id', 'apps/ops/test/unit/liveFlow.test.tsx', '订单直接查看履约'),
    ('apps/ops/src/live/transactions.ts', 'new Set(row.sources.map((item) => item.id)).size === row.sources.length', 'true', 'apps/ops/test/unit/fundingPages.test.tsx', '当前核销缺来源账户'),
    ('apps/ops/src/live/transactions.ts', 'row.sources.every((item) => item.account !== undefined)', 'true', 'apps/ops/test/unit/fundingPages.test.tsx', '当前核销缺来源账户'),
    ('apps/ops/src/live/transactions.ts', 'source.account === command.sourceAccount', 'true', 'apps/ops/test/unit/fundingPages.test.tsx', '当前核销缺来源账户'),
    ('apps/ops/src/live/transactions.ts', 'source && !source.account', 'false', 'apps/ops/test/unit/fundingPages.test.tsx', '读取历史核销允许缺来源账户'),
# BG15 JRN-04 关联分组、分录水位校验与 RCN-05 精确跳转
    ('packages/contracts/src/books.ts', 'value > linkLimit', 'value >= linkLimit', 'apps/ops/test/unit/journalLinks.test.tsx', '长关联清点'),
    ('packages/contracts/src/books.ts', 'value <= 2147483647', 'true', 'apps/ops/test/unit/journalLinks.test.tsx', '长关联清点'),
    ('packages/contracts/src/books.ts', 'Number.isInteger(value)', 'true', 'apps/ops/test/unit/journalLinks.test.tsx', '长关联清点'),
    ('packages/contracts/src/books.ts', '[a-f0-9]{64}$/.test(cursor)', '[a-f0-9]{64,65}$/.test(cursor)', 'apps/ops/test/unit/journalLinks.test.tsx', '长关联清点'),
    ('apps/ops/src/live/books.ts', 'links.length <= w.linkLimit', 'true', 'apps/ops/test/unit/journalLinks.test.tsx', '旧动作单页'),
    ('apps/ops/src/live/books.ts', 'links.length === Math.min(w.linkLimit, linkCount - offset)', 'true', 'apps/ops/test/unit/journalLinks.test.tsx', '长关联清点'),
    ('apps/ops/src/live/books.ts', 'nextLinkCursor.startsWith(`L.${end}.`)', 'true', 'apps/ops/test/unit/journalLinks.test.tsx', '长关联清点'),
    ('apps/ops/src/live/books.ts', 'if (end === linkCount) requireShape(nextLinkCursor === undefined);', 'if (end === linkCount) requireShape(true);', 'apps/ops/test/unit/journalLinks.test.tsx', '分组按字段'),
    ('apps/ops/src/live/books.ts', 'priorKey < key', 'priorKey <= key', 'apps/ops/test/unit/journalLinks.test.tsx', '长关联清点'),
    ('apps/ops/src/live/books.ts', 'priorKey < key', 'true', 'apps/ops/test/unit/journalLinks.test.tsx', '关联续页的授权'),
    ('apps/ops/src/live/books.ts', '[link.type, link.reference, link.party]', '[link.type, link.reference]', 'apps/ops/test/unit/journalLinks.test.tsx', '分组按字段'),
    ('apps/ops/src/live/BooksPanel.tsx', 'checkJournal(record, desk.access, offset, prior?.last)', 'checkJournal(record, desk.access, offset, "")', 'apps/ops/test/unit/journalLinks.test.tsx', '关联续页的授权'),
    ('apps/ops/src/live/BooksPanel.tsx', 'record.linkCount === row.linkCount', 'true', 'apps/ops/test/unit/journalLinks.test.tsx', '关联续页的授权'),
    ('apps/ops/src/live/BooksPanel.tsx', 'record.blockedReason === row.blockedReason', 'true', 'apps/ops/test/unit/journalLinks.test.tsx', '初次详情严格'),
    ('apps/ops/src/live/BooksPanel.tsx', 'record.nextLinkCursor === row.nextLinkCursor', 'true', 'apps/ops/test/unit/journalLinks.test.tsx', '初次详情严格'),
    ('apps/ops/src/live/BooksPanel.tsx', 'record.links.every((link) => keys.has(linkKey(link)))', 'true', 'apps/ops/test/unit/journalLinks.test.tsx', '初次详情严格'),
    ('apps/ops/src/live/BooksPanel.tsx', 'current={record.links}', 'current={row.links}', 'apps/ops/test/unit/journalLinks.test.tsx', '上下游分组翻页'),
    ('apps/ops/src/live/BooksPanel.tsx', 'cursor: prior.cursor', 'cursor: "list"', 'apps/ops/test/unit/journalLinks.test.tsx', '上下游分组翻页'),
    ('apps/ops/src/live/BooksPanel.tsx', 'desk.submit({ kind: "correct", row, input: { reason, proof } }', 'desk.submit({ kind: "correct", row: { ...row, links: current }, input: { reason, proof } }', 'apps/ops/test/unit/journalLinks.test.tsx', '冲正依据仍核对'),
    ('apps/ops/src/live/ReconRows.tsx', 'return { referenceType: "HEDGE", reference };', 'return { referenceType: "ORDER", reference };', 'apps/ops/test/unit/reconViews.test.tsx', '按真实线索'),
    ('apps/ops/src/live/ReconRows.tsx', 'referenceType: "ORDER", reference: row.reference', 'referenceType: "HEDGE", reference: row.reference', 'apps/ops/test/unit/reconViews.test.tsx', '按真实线索'),
    ('apps/ops/src/live/ReconRows.tsx', 'if (ledgerKey || currency)', 'if (true)', 'apps/ops/test/unit/reconViews.test.tsx', '缺少账本时不按单一币种'),
    ('apps/ops/src/live/ReconRows.tsx', 'validID(external) ?', 'true ?', 'apps/ops/test/unit/reconViews.test.tsx', '按真实线索'),
    ('apps/ops/src/live/ReconRows.tsx', 'bookReference("HEDGE", reference, undefined)', 'true', 'apps/ops/test/unit/reconViews.test.tsx', '缺少账本时不按单一币种'),
    ('apps/ops/src/live/ReconRows.tsx', 'bookReference("ORDER", row.reference, undefined)', 'true', 'apps/ops/test/unit/reconViews.test.tsx', '缺少账本时不按单一币种'),
    ('apps/ops/src/live/BooksPanel.tsx', 'document.activeElement === document.body', 'true', 'apps/ops/test/unit/journalLinks.test.tsx', '关联明细迟到时'),
    ('apps/ops/src/live/BooksPanel.tsx', 'requested.current = "next"', 'requested.current = null', 'apps/ops/test/unit/journalLinks.test.tsx', '上下游分组翻页'),
    ('apps/ops/src/live/BooksPanel.tsx', 'tabIndex={row.linkCount ? 0 : undefined}', 'tabIndex={undefined}', 'apps/ops/test/unit/journalLinks.test.tsx', '上下游分组翻页'),
    ('packages/contracts/src/reconboard.ts', 'else blank(ref)(row.reference);', 'else text(row.reference);', 'apps/ops/test/unit/reconTargets.test.tsx', '缺失履约的原始'),
    ('packages/contracts/src/reconboard.ts', 'BigInt(id) <= 9223372036854775807n', 'true', 'apps/ops/test/unit/reconTargets.test.tsx', '缺失履约的原始'),
    ('packages/contracts/src/reconboard.ts', 'row.code === "SETTLE-04"', 'true', 'apps/ops/test/unit/reconTargets.test.tsx', '缺失履约的原始'),
    ('packages/contracts/src/reconboard.ts', 'row.field === "HOLD"', 'true', 'apps/ops/test/unit/reconTargets.test.tsx', '缺失履约的原始'),
    ('packages/contracts/src/reconboard.ts', 'row.reason === "DIFFERENCE"', 'true', 'apps/ops/test/unit/reconTargets.test.tsx', '缺失履约的原始'),
    ('apps/ops/src/live/ReconRows.tsx', 'row.observed === "NO_OBLIGATION"', 'false', 'apps/ops/test/unit/reconTargets.test.tsx', '缺失履约的原始'),
    ('apps/ops/src/live/ReconRows.tsx', 'row.reason === "MISSING_INTERNAL"', 'false', 'apps/ops/test/unit/reconTargets.test.tsx', '仅外部资料'),
    ('apps/ops/src/live/ReconRows.tsx', 'row.code === "RECON-04" && row.field === "ENTRIES"', 'false', 'apps/ops/test/unit/reconTargets.test.tsx', '分录、核销'),
    ('apps/ops/src/live/ReconRows.tsx', 'party: row.reference, currency', 'party: "other", currency', 'apps/ops/test/unit/reconTargets.test.tsx', '分录、核销'),
    ('apps/ops/src/live/ReconRows.tsx', 'referenceType: "JOURNAL", reference: `J-${journal}`', 'referenceType: "JOURNAL", reference: "J-1"', 'apps/ops/test/unit/reconTargets.test.tsx', '分录、核销'),
    ('apps/ops/src/live/ReconRows.tsx', 'numbered(settlement, /^[1-9]\\d{0,18}$/)', 'true', 'apps/ops/test/unit/reconTargets.test.tsx', '占用核对只按'),
# BG15 按原对象定位、权限、快照和回执重读
    ('apps/ops/src/live/ruleTargets.ts', 'row.party === party && row.pair === pair', 'row.party === party', 'apps/ops/test/unit/ruleTargets.test.tsx', '结构化体检定位'),
    ('apps/ops/src/live/ruleTargets.ts', 'row.party === party && row.pair === pair', 'row.pair === pair', 'apps/ops/test/unit/ruleTargets.test.tsx', '结构化体检定位'),
    ('apps/ops/src/live/ruleTargets.ts', 'customer && row.subject === subject', 'customer', 'apps/ops/test/unit/ruleTargets.test.tsx', '结构化体检定位'),
    ('apps/ops/src/live/ruleTargets.ts', 'policy && row.instrument === instrument && priced', 'policy && priced', 'apps/ops/test/unit/ruleTargets.test.tsx', '结构化体检定位'),
    ('apps/ops/src/live/ruleTargets.ts', 'policy && row.instrument === instrument && priced', 'policy && row.instrument === instrument', 'apps/ops/test/unit/ruleTargets.test.tsx', '结构化体检定位'),
    ('apps/ops/src/live/ruleTargets.ts', 'row.venue === venue &&\n        row.instrument === instrument', 'row.instrument === instrument', 'apps/ops/test/unit/ruleTargets.test.tsx', '结构化体检定位'),
    ('apps/ops/src/live/ruleTargets.ts', 'target.subject === row.subject', 'true', 'apps/ops/test/unit/ruleTargets.test.tsx', '在用币对跨页定位'),
    ('apps/ops/src/live/ruleTargets.ts', 'leg.instrument === target.instrument', 'true', 'apps/ops/test/unit/ruleTargets.test.tsx', '在用币对跨页定位'),
    ('apps/ops/src/live/ruleTargets.ts', 'cursors.size < 40', 'cursors.size <= 40', 'apps/ops/test/unit/ruleTargets.test.tsx', '同版分页查找严格验证'),
    ('apps/ops/src/live/ruleTargets.ts', '!revision || revision === page.revision', 'true', 'apps/ops/test/unit/ruleTargets.test.tsx', '同版分页查找严格验证'),
    ('apps/ops/src/live/ruleTargets.ts', 'page.asOf >= asOf', 'true', 'apps/ops/test/unit/ruleTargets.test.tsx', '同版分页查找严格验证'),
    ('apps/ops/src/live/ruleTargets.ts', '!seen.has(id)', 'true', 'apps/ops/test/unit/ruleTargets.test.tsx', '同版分页查找严格验证'),
    ('apps/ops/src/live/ruleTargets.ts', 'row.version === target.settingsRevision', 'true', 'apps/ops/test/unit/ruleTargets.test.tsx', '同版分页查找严格验证'),
    ('apps/ops/src/live/ruleTargets.ts', 'JSON.stringify(selected[key]) === JSON.stringify(row[key])', 'true', 'apps/ops/test/unit/ruleTargets.test.tsx', '详情必须按唯一编号'),
    ('apps/ops/src/live/ruleTargets.ts', 'page.asOf >= after', 'true', 'apps/ops/test/unit/ruleTargets.test.tsx', '详情必须按唯一编号'),
    ('apps/ops/src/live/policy.ts', 'data.items.length <= 1 && !data.nextCursor', 'data.items.length <= 1', 'apps/ops/test/unit/ruleTargets.test.tsx', '详情必须按唯一编号'),
    ('apps/ops/src/live/ruleTargets.ts', 'page.asOf >= after', 'page.asOf > after', 'apps/ops/test/unit/ruleTargets.test.tsx', '详情必须按唯一编号'),
    ('apps/ops/src/live/PolicyBoard.tsx', 'id: row.resourceId,', 'id: "other",', 'apps/ops/test/unit/ruleTargets.test.tsx', '受阻腿只读入口'),
    ('apps/ops/src/live/PolicyBoard.tsx', 'desk.origin?.scope?.code !== "STALE_SPEC"', 'true', 'apps/ops/test/unit/ruleTargets.test.tsx', '同一场所不同腿'),
    ('apps/ops/src/live/Items.tsx', 'rows.find((row) => row.id === id)', '(rows.find((row) => row.id === id) ?? rows[0])', 'apps/ops/test/unit/targeting.test.tsx', '内部用户查回后'),
    ('apps/ops/src/live/Items.tsx', 'BigInt(item.version ?? "0") < BigInt(pin.version)', 'false', 'apps/ops/test/unit/targeting.test.tsx', '客户原机构被撤权'),
    ('apps/ops/src/live/Customers.tsx', 'desk.target || explicit', 'desk.target', 'apps/ops/test/unit/targeting.test.tsx', '原号查回客户用户'),
    ('apps/ops/src/live/Catalogue.tsx', 'model.items.find((item) => item.resourceId === id)', '(model.items.find((item) => item.resourceId === id) ?? model.items[0])', 'apps/ops/test/unit/targeting.test.tsx', '旧配置回执定位'),
    ('apps/ops/src/live/transactions.ts', 'lead(access, kind)', 'true', 'apps/ops/test/unit/targeting.test.tsx', '规则原号回查'),
    ('apps/ops/src/live/transactions.ts', 'access.profile.grants.includes(resourceId)', 'true', 'apps/ops/test/unit/targeting.test.tsx', '规则原号回查'),
    ('apps/ops/src/live/registry.ts', 'key.lastIndexOf(":")', 'key.indexOf(":")', 'apps/ops/test/unit/targeting.test.tsx', '目录复合键'),
    ('apps/ops/src/live/registry.ts', 'key.indexOf(":")', 'key.lastIndexOf(":")', 'apps/ops/test/unit/targeting.test.tsx', '目录复合键'),
    ('apps/ops/src/live/Externals.tsx', 'row.accountAlias === venue.account', 'true', 'apps/ops/test/unit/targeting.test.tsx', '场所跳外部户'),
    ('apps/ops/src/live/Externals.tsx', 'row.version === venue.version', 'true', 'apps/ops/test/unit/targeting.test.tsx', '场所跳外部户'),
    ('apps/ops/src/live/Externals.tsx', 'page.asOf >= venue.asOf.slice(0, 23) + "Z"', 'true', 'apps/ops/test/unit/targeting.test.tsx', '场所跳外部户'),
    ('apps/ops/src/live/transactions.ts', 'row.source === command.sourceId', 'true', 'apps/ops/test/unit/transactions.test.ts', '资金回执、分配和审批'),
    ('apps/ops/src/live/Items.tsx', 'BigInt(row.version) >= BigInt(pin.version)', 'true', 'apps/ops/test/unit/targeting.test.tsx', '配置和规则查回'),
    ('apps/ops/src/live/Items.tsx', 'row.resourceId !== pin.id ||', 'false ||', 'apps/ops/test/unit/targeting.test.tsx', '旧配置回执定位'),
    ('apps/ops/src/live/PolicyBoard.tsx', 'requireCurrent(data.items, desk.pin);', '', 'apps/ops/test/unit/targeting.test.tsx', '配置和规则查回'),
    ('apps/ops/src/live/Catalogue.tsx', 'requireCurrent(data.items, context.pin);', '', 'apps/ops/test/unit/targeting.test.tsx', '配置和规则查回'),
    ('apps/ops/src/live/transactions.ts', 'result.pin = { id: result.resource, version: receipt.audit.version };', '', 'apps/ops/test/unit/targeting.test.tsx', '配置和规则查回'),
    ('apps/ops/src/live/transactions.ts', 'result.pin = { id: resourceId, version: receipt.audit.version };', '', 'apps/ops/test/unit/targeting.test.tsx', '配置和规则查回'),
    ('apps/ops/src/live/Checkup.tsx', 'rows.findIndex((row) => row.id === returning)', '0', 'apps/ops/test/unit/checkup.test.tsx', '体检跨页往返按原诊断'),
# SYS-03 / SWT-06 仅查原操作留存的变更时参数
    ('packages/contracts/src/ruleHistory.ts', 'row.section === sections[kind]', 'true', 'packages/contracts/test/unit/ruleHistory.test.ts', '历史明细绑定成功规则'),
    ('packages/contracts/src/ruleHistory.ts', 'kind !== "SCHEDULE" && row.kind === kind', 'row.kind === kind', 'packages/contracts/test/unit/ruleHistory.test.ts', '历史明细绑定成功规则'),
    ('packages/contracts/src/ruleHistory.ts', '/^[0-9a-f]{24}$/', '/^[0-9a-f]{23,25}$/', 'packages/contracts/test/unit/ruleHistory.test.ts', '历史明细绑定成功规则'),
    ('packages/contracts/src/ruleHistory.ts', 'detail === undefined', 'true', 'packages/contracts/test/unit/ruleHistory.test.ts', '历史明细绑定成功规则'),
    ('packages/contracts/src/ruleHistory.ts', 'row.kind === "RULE_MANAGE" &&', 'true &&', 'packages/contracts/test/unit/ruleHistory.test.ts', '历史明细绑定成功规则'),
    ('packages/contracts/src/ruleHistory.ts', 'detail.resourceId === row.resourceId', 'true', 'packages/contracts/test/unit/ruleHistory.test.ts', '变更版本逐一递增'),
    ('packages/contracts/src/ruleHistory.ts', 'detail.kind === kind', 'true', 'packages/contracts/test/unit/ruleHistory.test.ts', '变更版本逐一递增'),
    ('packages/contracts/src/ruleHistory.ts', 'BigInt(detail.boardAfter) === BigInt(detail.boardBefore) + 1n', 'true', 'packages/contracts/test/unit/ruleHistory.test.ts', '变更版本逐一递增'),
    ('packages/contracts/src/ruleHistory.ts', 'row.version === detail.boardAfter', 'true', 'packages/contracts/test/unit/ruleHistory.test.ts', '变更版本逐一递增'),
    ('packages/contracts/src/ruleHistory.ts', 'row.oldValue !== row.newValue', 'true', 'packages/contracts/test/unit/ruleHistory.test.ts', '变更版本逐一递增'),
    ('packages/contracts/src/ruleHistory.ts', 'row.currency === (kind === "SCHEDULE" ? "模板" : "")', 'true', 'packages/contracts/test/unit/ruleHistory.test.ts', '变更版本逐一递增'),
    ('packages/contracts/src/ruleHistory.ts', '!detail.sourceBefore && !detail.sourceAfter', 'true', 'packages/contracts/test/unit/ruleHistory.test.ts', '报价阶梯与评级必须绑定'),
    ('packages/contracts/src/ruleHistory.ts', 'BigInt(detail.sourceAfter) === BigInt(detail.sourceBefore) + 1n', 'true', 'packages/contracts/test/unit/ruleHistory.test.ts', '报价阶梯与评级必须绑定'),
    ('packages/contracts/src/ruleHistory.ts', '!!detail.venue && !!detail.instrument && !!detail.account', '!!detail.venue && !!detail.instrument', 'packages/contracts/test/unit/ruleHistory.test.ts', '报价阶梯与评级必须绑定'),
    ('packages/contracts/src/ruleHistory.ts', '!!detail.subject && !!detail.pair', '!!detail.pair', 'packages/contracts/test/unit/ruleHistory.test.ts', '报价阶梯与评级必须绑定'),
    ('packages/contracts/src/ruleHistory.ts', 'verifyDetail(kind, row.oldValue, [row.newValue],', 'verifyDetail(kind, detail.current.value, [row.newValue],', 'packages/contracts/test/unit/ruleHistory.test.ts', '变更版本逐一递增'),
    ('packages/contracts/src/ruleHistory.ts', 'verifyDetail(kind, row.oldValue, [row.newValue],', 'verifyDetail(kind, row.oldValue, [detail.selected.value],', 'packages/contracts/test/unit/ruleHistory.test.ts', '变更版本逐一递增'),
    ('apps/ops/src/live/AuditLog.tsx', '!authorized(desk.access, "AUDIT_READ")', 'false', 'apps/ops/test/unit/ruleHistory.test.tsx', '移除任一全域'),
    ('apps/ops/src/live/AuditLog.tsx', '            authorizationVersion,', '            "1",', 'apps/ops/test/unit/ruleHistory.test.tsx', '身份或授权版本变更'),
    ('apps/ops/src/live/AuditLog.tsx', '            principal,', '            "viewer",', 'apps/ops/test/unit/ruleHistory.test.tsx', '身份或授权版本变更'),
    ('apps/ops/src/live/AuditLog.tsx', 'if (!event.currentTarget.open) setOpen(false);', 'if (false) setOpen(false);', 'apps/ops/test/unit/ruleHistory.test.tsx', '翻页与返回必须重读'),
    ('apps/ops/src/live/History.tsx', 'kind === "QUOTE_TEMPLATE" ? "自定义阶梯" : "未设置"', '"未设置"', 'apps/ops/test/unit/ruleHistory.test.tsx', '自定义模板不应标为'),
    ('apps/ops/src/live/History.tsx', 'authorized(access, "CONFIG_READ")', 'true', 'apps/ops/test/unit/ruleHistory.test.tsx', '移除任一全域'),
    ('apps/ops/src/live/History.tsx', 'new URLSearchParams({ operationId, actor, resourceId })', 'new URLSearchParams({ operationId, resourceId })', 'apps/ops/test/unit/ruleHistory.test.tsx', '逐笔历史明细只查询'),
    ('apps/ops/src/live/History.tsx', 'a.actor === row.actor', 'true', 'apps/ops/test/unit/ruleHistory.test.tsx', '错误身份、事件'),
    ('apps/ops/src/live/History.tsx', 'a.operationId === row.operationId', 'true', 'apps/ops/test/unit/ruleHistory.test.tsx', '错误身份、事件'),
    ('apps/ops/src/live/History.tsx', 'a.resourceId === row.resourceId', 'true', 'apps/ops/test/unit/ruleHistory.test.tsx', '错误身份、事件'),
    ('apps/ops/src/live/History.tsx', 'a.kind === row.kind', 'true', 'apps/ops/test/unit/ruleHistory.test.tsx', '错误身份、事件'),
    ('apps/ops/src/live/History.tsx', 'a.effectiveAt === row.at', 'true', 'apps/ops/test/unit/ruleHistory.test.tsx', '错误身份、事件'),
    ('apps/ops/src/live/History.tsx', 'a.reason === row.reason', 'true', 'apps/ops/test/unit/ruleHistory.test.tsx', '错误身份、事件'),
    ('apps/ops/src/live/History.tsx', 'a.oldValue === row.oldValue', 'true', 'apps/ops/test/unit/ruleHistory.test.tsx', '错误身份、事件'),
    ('apps/ops/src/live/History.tsx', 'a.newValue === row.newValue', 'true', 'apps/ops/test/unit/ruleHistory.test.tsx', '错误身份、事件'),
    ('apps/ops/src/live/History.tsx', '[entity, kind, party, subject, symbol]', '[entity, kind, party, party, symbol]', 'apps/ops/test/unit/ruleHistory.test.tsx', '同号错客户、主体'),
    ('apps/ops/src/live/History.tsx', '[instrument, venue, account].join("@")', '[instrument, venue].join("@")', 'apps/ops/test/unit/ruleHistory.test.tsx', '逐笔历史明细只查询'),
    ('apps/ops/src/live/History.tsx', 'if (!verified.ok)', 'if (false)', 'apps/ops/test/unit/ruleHistory.test.tsx', '同号错客户、主体'),
    ('apps/ops/src/live/History.tsx', 'selectionFacts("改后", detail.selected', 'selectionFacts("改后", detail.current', 'apps/ops/test/unit/ruleHistory.test.tsx', '逐笔历史明细只查询'),
    ('apps/ops/src/live/History.tsx', '${detail.sourceBefore} → ${detail.sourceAfter}', '${detail.boardBefore} → ${detail.boardAfter}', 'apps/ops/test/unit/ruleHistory.test.tsx', '逐笔历史明细只查询'),
    ('apps/ops/src/live/History.tsx', 'clock.at(record.audit.effectiveAt)', 'record.audit.effectiveAt', 'apps/ops/test/unit/ruleHistory.test.tsx', '逐笔历史明细只查询'),
    ('apps/ops/src/live/History.tsx', '旧记录没有完整的历史快照', '按当前规则展示', 'apps/ops/test/unit/ruleHistory.test.tsx', '旧审批没有精确快照'),
# SYS-03 审计截点、时间边界与原始申请身份
    ('apps/ops/src/live/AuditLog.tsx', 'mark={(data, history) => auditMark(data, scope, history)}', '', 'apps/ops/test/unit/auditLog.test.tsx', '配置审计拒绝跨页'),
    ('apps/ops/src/live/AuditLog.tsx', 'auditMark(data, scope, history)', 'auditMark(data, scope, [])', 'apps/ops/test/unit/auditLog.test.tsx', '配置审计拒绝跨页'),
    ('apps/ops/src/live/AuditLog.tsx', '审计记录已变化', '资金记录已变化', 'apps/ops/test/unit/auditLog.test.tsx', '操作日志保留重复登录'),
    ('apps/ops/src/live/auditQueries.ts', 'snapshot: data.asOf', 'snapshot: ""', 'apps/ops/test/unit/auditLog.test.tsx', '配置审计拒绝跨页'),
    ('apps/ops/src/live/auditQueries.ts', '!!first || !data.nextCursor', 'true', 'apps/ops/test/unit/auditLog.test.tsx', '续页必须提供上页末行边界'),
    ('apps/ops/src/live/auditQueries.ts', 'first.at <= boundary', 'true', 'apps/ops/test/unit/auditLog.test.tsx', '配置审计拒绝跨页'),
    ('apps/ops/src/live/auditQueries.ts', 'first.at <= boundary', 'first.at < boundary', 'apps/ops/test/unit/auditLog.test.tsx', '配置审计同毫秒'),
    ('apps/ops/src/live/auditQueries.ts', 'data.items.at(-1)?.at ?? data.asOf', 'data.items.at(0)?.at ?? data.asOf', 'apps/ops/test/unit/auditLog.test.tsx', '配置审计拒绝跨页'),
    ('apps/ops/src/live/auditQueries.ts', 'const first = data.items[0]', 'const first = data.items.at(-1)', 'apps/ops/test/unit/auditLog.test.tsx', '配置审计拒绝跨页'),
    ('apps/ops/src/live/auditQueries.ts', '[row.actor, row.operationId, row.resourceId]', '[row.actor, row.operationId]', 'apps/ops/test/unit/auditLog.test.tsx', '配置审计同毫秒'),
    ('apps/ops/src/live/auditQueries.ts', '[row.actor, row.operationId, row.resourceId]', '[row.operationId, row.resourceId]', 'apps/ops/test/unit/auditLog.test.tsx', '配置审计同毫秒'),
    ('apps/ops/src/live/auditQueries.ts', '[row.actor, row.operationId, row.resourceId]', '[row.actor, row.resourceId]', 'apps/ops/test/unit/auditLog.test.tsx', '配置审计同毫秒'),
    ('apps/ops/src/live/auditQueries.ts', 'new Set(ids).size === ids.length', 'true', 'apps/ops/test/unit/auditLog.test.tsx', '配置审计首页同号'),
    ('apps/ops/src/live/auditQueries.ts', 'scope === "configuration"\n      ? data.items.map', 'true\n      ? data.items.map', 'apps/ops/test/unit/auditLog.test.tsx', '操作日志保留重复登录'),
    ('apps/ops/src/live/auditQueries.ts', '    ids,', '    ids: [],', 'apps/ops/test/unit/auditLog.test.tsx', '配置审计拒绝跨页'),
    ('apps/ops/src/live/History.tsx', '上方时间为申请时间', '上方时间为生效时间', 'apps/ops/test/unit/ruleHistory.test.tsx', '旧审批没有精确快照'),
    ('apps/ops/src/live/ReviewDetails.tsx', 'fill.comparison === "DIFFERENT" ||', 'false ||', 'apps/ops/test/unit/venuePreview.test.tsx', '同一毫秒内的差异'),
    ('apps/ops/src/live/reviewPages.ts', 'verifyTotal(snapshot.fills, filled);', '', 'apps/ops/test/unit/venuePreview.test.tsx', '场所累计量按十进制'),
    ('apps/ops/src/live/Review.tsx', '(item.state === "OPEN" && exact(item.held, 18) > 0n)', 'false', 'apps/ops/test/unit/venuePreview.test.tsx', '部分成交在途遇新凭据'),
    ('apps/ops/src/live/ReviewDetails.tsx', '["手续费", money(fill.fee, fill.feeAsset)]', '["手续费", "0"]', 'apps/ops/test/unit/venuePreview.test.tsx', '核查确认前完整对照'),
    ('packages/contracts/src/operations.ts', '(entry.fee === "0") === (entry.feeAsset === "")', 'true', 'apps/ops/test/unit/venuePreview.test.tsx', '场所累计量按十进制'),
    ('apps/ops/src/live/transactions.ts', 'result.current.clientId === command.clientId', 'true', 'apps/ops/test/unit/transactions.test.ts', '本次外单回执须关联场所原号'),
    ('apps/ops/src/live/transactions.ts', 'BigInt(result.current.revision) > BigInt(command.input.expectedVersion)', 'BigInt(result.current.revision) >= BigInt(command.input.expectedVersion)', 'apps/ops/test/unit/transactions.test.ts', '本次外单回执须关联场所原号'),
    ('apps/ops/src/live/transactions.ts', 'result.audit.newValue === result.current.state', 'true', 'apps/ops/test/unit/transactions.test.ts', '本次外单回执须关联场所原号'),
    ('apps/ops/src/live/transactions.ts', 'result.current.preview === null', 'true', 'apps/ops/test/unit/transactions.test.ts', '本次外单回执须关联场所原号'),
    ('apps/ops/src/live/ReviewDetails.tsx', '[index % perGroup]?.focus()', '[0]?.focus()', 'apps/ops/test/unit/reviewGroups.test.tsx', '同号只差原始费用'),
    ('apps/ops/src/live/reviewPages.ts', 'status === 422 && code === "REPORT_TOO_LARGE"', 'false', 'apps/ops/test/unit/reviewPages.test.ts', '单条记录过大要人工核查'),
    ('apps/ops/src/live/transactions.ts', 'if (reviews) checkDelivery(reply.status, issue.code, !command);', '', 'apps/ops/test/unit/reviewPages.test.ts', '单条记录过大要人工核查'),
    ('packages/contracts/src/operations.ts', 'page.source === source', 'true', 'apps/ops/test/unit/reviewPages.test.ts', '每页双侧条数'),
    ('packages/contracts/src/operations.ts', 'input <= 2_147_483_647', 'true', 'apps/ops/test/unit/reviewPages.test.ts', '每页双侧条数'),
    ('packages/contracts/src/operations.ts', 'take <= 50', 'take <= 51', 'apps/ops/test/unit/reviewPages.test.ts', '每页双侧条数'),
    ('packages/contracts/src/operations.ts', 'booked === expected(bookedCount)', 'true', 'apps/ops/test/unit/reviewPages.test.ts', '每页双侧条数'),
    ('packages/contracts/src/operations.ts', 'previewCount === 0 : observed === expected(previewCount)', 'true : observed === expected(previewCount)', 'apps/ops/test/unit/reviewPages.test.ts', '每页双侧条数'),
    ('packages/contracts/src/operations.ts', 'cursor[2] === String(end)', 'true', 'apps/ops/test/unit/reviewPages.test.ts', '每页双侧条数'),
    ('apps/ops/src/live/reviewPages.ts', 'page.offset === 0', 'true', 'apps/ops/test/unit/reviewPages.test.ts', '版本、同版换件'),
    ('apps/ops/src/live/reviewPages.ts', 'part.page.offset === page.offset + page.take', 'true', 'apps/ops/test/unit/reviewPages.test.ts', '版本、同版换件'),
    ('apps/ops/src/live/reviewPages.ts', 'part.asOf >= asOf', 'true', 'apps/ops/test/unit/reviewPages.test.ts', '版本、同版换件'),
    ('apps/ops/src/live/reviewPages.ts', 'header(next) === key', 'true', 'apps/ops/test/unit/reviewPages.test.ts', '版本、同版换件'),
    ('apps/ops/src/live/reviewPages.ts', 'JSON.stringify(access.profile) === scope', 'true', 'apps/ops/test/unit/reviewPages.test.ts', '授权、主体、角色、到期'),
    ('apps/ops/src/live/reviewPages.ts', 'signal.throwIfAborted();', '', 'apps/ops/test/unit/reviewPages.test.ts', '授权、主体、角色、到期'),
    ('apps/ops/src/live/reviewPages.ts', '(f.comparison !== "NEW") === posted.has(f.fillId)', 'true', 'apps/ops/test/unit/reviewPages.test.ts', '版本、同版换件'),
    ('apps/ops/src/live/reviewPages.ts', 'observed.push(...evidence.fills)', 'observed.unshift(...evidence.fills)', 'apps/ops/test/unit/reviewPages.test.ts', '双侧各自保留原始顺序'),
    ('apps/ops/src/live/transactions.ts', 'result.review = await reviews.archive(receipt.archive);', 'result.review = receipt.archive;', 'apps/ops/test/unit/reviewPages.test.ts', '换主体或回执身份'),
    ('apps/ops/src/live/transactions.ts', 'issue.code === "EXECUTION_MISMATCH"', 'false', 'apps/ops/test/unit/reviewPages.test.ts', '归档 409 核查冲突'),
    ('apps/ops/src/live/ReviewDetails.tsx', 'rows.slice(start, start + perGroup)', 'rows', 'apps/ops/test/unit/reviewGroups.test.tsx', '只在收齐两侧后开放凭据'),
    ('apps/ops/src/live/ReviewDetails.tsx', 'fill.comparison === "DIFFERENT"', 'false', 'apps/ops/test/unit/reviewGroups.test.tsx', '同号只差原始费用'),
    ('apps/ops/src/live/Operations.tsx', 'request.current?.abort();\n              request.current = null;', 'request.current = null;', 'apps/ops/test/unit/reviewGroups.test.tsx', '主动停止续读'),
]


def run(vitest, root, filename):
    report = root / "artifacts/unit/tests.json"
    report.unlink(missing_ok=True)
    result = subprocess.run(
        [str(vitest), "run", "--config", "vitest.unit.config.ts", filename if "/" in filename else "packages/trading/test/unit/" + filename],
        capture_output=True, text=True, cwd=root, timeout=90, check=False,
    )
    if not report.is_file():
        raise RuntimeError(result.stdout[-1200:] + result.stderr[-1200:])
    data = json.loads(report.read_text(encoding="utf-8"))
    if data["numTotalTests"] < 1:
        raise RuntimeError("没有执行测试")
    return result.returncode, [
        case["title"] for row in data["testResults"]
        for case in row["assertionResults"] if case["status"] == "failed"
    ]


def copy_workspace(base, root):
    for name in ("packages", "apps", "test"):
        shutil.copytree(base / name, root / name, ignore=shutil.ignore_patterns("dist", "node_modules"))
    for name in ("package.json", "vitest.unit.config.ts", "tsconfig.json"):
        shutil.copy(base / name, root / name)
    for node in [base / "node_modules", *(base / "packages").glob("*/node_modules"),
                 *(base / "apps").glob("*/node_modules")]:
        # pnpm 的工作区链接必须落到副本，否则跨包测试会读取未变异的源文件。
        dest = root / node.relative_to(base)
        dest.mkdir()
        for child in node.iterdir():
            if child.name in {".vite", ".vite-temp", ".cache"}:
                continue  # Vitest/Vite 必须写各自的本地缓存。
            if child.name != "@lpmm":
                (dest / child.name).symlink_to(child, target_is_directory=child.is_dir())
                continue
            scope = dest / child.name
            scope.mkdir()
            for package in child.iterdir():
                target = root / package.resolve(strict=True).relative_to(base)
                (scope / package.name).symlink_to(target.resolve(strict=True), target_is_directory=True)


def partition(cases, jobs):
    """Keep each test with its mutations, balancing Vitest calls including baselines."""
    groups = {}
    for index, case in enumerate(cases):
        groups.setdefault(case[3], []).append(index)
    lanes = [[] for _ in range(min(jobs, len(groups)))]
    loads = [0] * len(lanes)
    for test in sorted(groups, key=lambda name: (-len(groups[name]), name)):
        lane = min(range(len(lanes)), key=loads.__getitem__)
        lanes[lane].extend(groups[test])
        loads[lane] += 1 + len(groups[test])
    return [sorted(lane) for lane in lanes]


def phase(pool, roots, queues, action):
    # Only one loop may write each root's sources and artifacts/unit/tests.json.
    stop = Event()

    def worker(root, queue):
        rows = []
        try:
            for item in queue:
                if stop.is_set():
                    break
                rows.append(action(root, item))
        except BaseException:
            stop.set()
            raise
        return rows

    try:
        futures = [pool.submit(worker, root, queue) for root, queue in zip(roots, queues, strict=True)]
        return [row for future in futures for row in future.result()]
    finally:
        # A later submit can fail while another queue is already running.
        stop.set()


def mutate(vitest, root, index, case):
    module, old, new, test, expected = case
    path = root / module if "/" in module else root / "packages/trading/src" / module
    source = path.read_text(encoding="utf-8")
    if not old or old == new or old not in source or not expected:
        raise RuntimeError("变异位置需复核 " + module + " " + old)
    try:
        path.write_text(source.replace(old, new, 1), encoding="utf-8")
        code, failures = run(vitest, root, test)
    finally:
        path.write_text(source, encoding="utf-8")
    print(index + 1, module, expected, "已拦截" if blocked(code, failures, expected) else "未拦截", flush=True)
    return index, case, code, failures


def blocked(code, failures, expected):
    return code == 1 and any(expected in title for title in failures)


def ordered(cases, rows):
    # Compare the full case, including replacement and test title. Some CASES are identical.
    results = [None] * len(cases)
    for index, case, code, failures in rows:
        if (type(index) is not int or not 0 <= index < len(cases) or results[index] is not None
                or case != cases[index] or type(code) is not int or not isinstance(failures, list)
                or not all(isinstance(title, str) for title in failures)):
            raise RuntimeError("变异结果编号重复或内容不符")
        module, old, _, _, expected = case
        results[index] = dict(module=module, mutation=old, failed=failures,
                              rejected=blocked(code, failures, expected))
    if not results or None in results:
        raise RuntimeError("缺少变异结果")
    return results


def execute(base, vitest, cases, jobs):
    lanes = partition(cases, jobs)
    indices = [index for lane in lanes for index in lane]
    if (not cases or not all(lanes) or any(type(i) is not int for i in indices)
            or sorted(indices) != list(range(len(cases)))):
        raise RuntimeError("变异调度编号不完整或重复")
    expected = sorted({case[3] for case in cases})
    baselines = [sorted({cases[index][3] for index in lane}) for lane in lanes]
    if len(lanes) != min(jobs, len(expected)) or sorted(test for lane in baselines for test in lane) != expected:
        raise RuntimeError("测试文件分组不符")

    def baseline(root, test):
        if run(vitest, root, test) != (0, []):
            raise RuntimeError("原始测试失败 " + test)
        return test

    with ExitStack() as stack:
        roots = []
        for _ in lanes:
            root = Path(stack.enter_context(tempfile.TemporaryDirectory(prefix="mutation-", dir=base.parent)))
            copy_workspace(base, root)
            roots.append(root)
        with ThreadPoolExecutor(max_workers=len(lanes)) as pool:
            completed = phase(pool, roots, baselines, baseline)
            if sorted(completed) != expected:
                raise RuntimeError("基线执行缺失或重复")
            rows = phase(pool, roots, lanes, lambda root, i: mutate(vitest, root, i, cases[i]))
            return ordered(cases, rows)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--jobs", type=int, choices=(1, 2), default=1, help="并发工作目录数，默认 1")
    args = parser.parse_args(argv)
    base = Path.cwd().resolve(strict=True)
    if (base / "web/package.json").is_file():
        base = base / "web"
    report = base / "artifacts/unit/trade-probes.json"
    report.unlink(missing_ok=True)
    vitest = base / "node_modules/.bin/vitest"
    if not vitest.is_file():
        raise SystemExit("请在 web 中安装锁定依赖并配置项目 Node.js 环境")
    results = execute(base, vitest, tuple(CASES), args.jobs)
    report.parent.mkdir(parents=True, exist_ok=True)
    report.write_text(json.dumps(results, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    if not all(item["rejected"] for item in results):
        raise SystemExit("存在未拦截的交易或运营变异")


if __name__ == "__main__":
    main()
