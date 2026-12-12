"""Run from the repository root or web/. Mutate a disposable copy, never the checkout."""

import json
import shutil
import subprocess
import tempfile
from pathlib import Path


CASES = [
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
    ('apps/ops/src/live/transactions.ts', 'units(row.amount, 18) === units(command.input.amount, 18)', 'true', 'apps/ops/test/unit/transactions.test.ts', '资金回执'),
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
    ('apps/ops/src/live/Cash.tsx', 'matchesAmount(row, value) && proof === row.proof', 'proof === row.proof', 'apps/ops/test/unit/liveFlow.test.tsx', '资金登记只接受'),
    ('apps/ops/src/live/Cash.tsx', 'proof === row.correction}', 'true}', 'apps/ops/test/unit/liveFlow.test.tsx', '资金登记只接受'),
    ('apps/ops/src/live/Reconciliation.tsx', 'row.findingCount === String(row.findings.length)', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '对账差异必须'),
    ('apps/ops/src/live/Reconciliation.tsx', 'item.batch === id', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '对账差异必须'),
    ('apps/ops/src/live/Review.tsx', 'confirmed + exact(row.held, 18) + exact(row.released, 18) === requested', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '外单占用'),
    ('apps/ops/src/live/Review.tsx', 'proof === item.proof', 'true', 'apps/ops/test/unit/liveFlow.test.tsx', '告警到穿透'),
    ('apps/ops/src/live/Settlement.tsx', 'maximum <= remaining', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '核销上限'),
    ('apps/ops/src/live/Settlement.tsx', 'exact(row.maximum, 18) <= exact(side.open, 18)', 'true', 'apps/ops/test/unit/livePolicy.test.ts', '核销上限'),
    ('apps/ops/src/live/Settlement.tsx', 'order.policyVersion === policy.policyVersion', 'true', 'apps/ops/test/unit/liveFlow.test.tsx', '能力按返回币种'),
    ('apps/ops/src/live/Settlement.tsx', 'order.cashVersion === policy.cashVersion', 'true', 'apps/ops/test/unit/liveFlow.test.tsx', '能力按返回币种'),
    ('apps/ops/src/live/Settlement.tsx', 'canSubmit={allowed(row, value)}', 'canSubmit={true}', 'apps/ops/test/unit/liveFlow.test.tsx', '订单直接查看履约'),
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
    ('apps/ops/src/live/auditQueries.ts', 'matches.size === 1', 'matches.size >= 1', 'apps/ops/test/unit/auditLog.test.tsx', '营业时区分钟双向校验'),
    ('apps/ops/src/live/auditQueries.ts', 'sections.has(row.section)', 'true', 'apps/ops/test/unit/auditLog.test.tsx', '配置仅含已生效'),
    ('apps/ops/src/live/auditQueries.ts', 'row.result === "SUCCESS"', 'true', 'apps/ops/test/unit/auditLog.test.tsx', '配置仅含已生效'),
    ('apps/ops/src/live/auditQueries.ts', 'row.at < query.until', 'row.at <= query.until', 'apps/ops/test/unit/auditLog.test.tsx', '配置仅含已生效'),
    ('apps/ops/src/live/auditQueries.ts', 'row.kind === query.action', 'true', 'apps/ops/test/unit/auditLog.test.tsx', '配置仅含已生效'),
    ('apps/ops/src/live/AuditLog.tsx', 'scope === "configuration" &&', 'true &&', 'apps/ops/test/unit/auditLog.test.tsx', '首屏可看登录前失败'),
# BG14 只读健康快照与诊断最小披露
    ('apps/ops/src/live/Health.tsx', 'snapshot.entity === access.profile.organization', 'true', 'apps/ops/test/unit/health.test.tsx', '检查项拒绝错法人'),
    ('apps/ops/src/live/Health.tsx', 'snapshot.asOf >= previous.asOf', 'true', 'apps/ops/test/unit/health.test.tsx', '检查项拒绝错法人'),
    ('apps/ops/src/live/Health.tsx', 'BigInt(snapshot.revision) >= BigInt(previous.revision)', 'true', 'apps/ops/test/unit/health.test.tsx', '检查项拒绝错法人'),
    ('apps/ops/src/live/Health.tsx', 'item.lastHealthyAt <= snapshot.asOf', 'true', 'apps/ops/test/unit/health.test.tsx', '检查项拒绝错法人'),
    ('apps/ops/src/live/Health.tsx', 'item.state !== "ONLINE" || !!item.lastHealthyAt', 'true', 'apps/ops/test/unit/health.test.tsx', '检查项拒绝错法人'),
    ('apps/ops/src/live/Health.tsx', 'authorized(access, "HEALTH_DETAIL")', 'true', 'apps/ops/test/unit/health.test.tsx', '诊断字段与值分别限制'),
    ('apps/ops/src/live/Health.tsx', 'distinct(item.diagnostics.map((entry) => entry.label));', '', 'apps/ops/test/unit/health.test.tsx', '诊断字段与值分别限制'),
    ('apps/ops/src/live/Health.tsx', '^[A-Z][A-Z0-9_]{0,31}$', '^.+$', 'apps/ops/test/unit/health.test.tsx', '诊断字段与值分别限制'),
    ('apps/ops/src/live/Health.tsx', '^\\d{1,18}$', '^.+$', 'apps/ops/test/unit/health.test.tsx', '诊断字段与值分别限制'),
    ('apps/ops/src/live/Health.tsx', 'if (signal.aborted) return;', '', 'apps/ops/test/unit/health.test.tsx', '旧检测分别迟到'),
    ('apps/ops/src/live/Health.tsx', 'if (!signal.aborted) show("failed");', 'show("failed");', 'apps/ops/test/unit/health.test.tsx', '旧检测分别迟到'),
    ('apps/ops/src/live/Health.tsx', 'checkHealth(verified, access, last.current);', 'checkHealth(verified, access);', 'apps/ops/test/unit/health.test.tsx', '手动快照先撤下旧绿灯'),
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
    ('apps/ops/src/live/RegistryPanel.tsx', 'id: desk.origin ? desk.target : ""', 'id: ""', 'apps/ops/test/unit/checkup.test.tsx', '受控跳转传递'),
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
    ('apps/ops/src/live/BankResult.tsx', 'import { useLayoutEffect,', 'import { useEffect as useLayoutEffect,', 'apps/ops/test/unit/directory.test.tsx', '首次渲染的失焦事件'),
    ('apps/ops/src/live/Operations.tsx', 'privacy.current !== opened', 'false', 'apps/ops/test/unit/directory.test.tsx', '揭示在途切离或隐藏后'),
    ('apps/ops/src/live/Operations.tsx', 'document.hidden ? -1 : privacy.current', 'privacy.current', 'apps/ops/test/unit/directory.test.tsx', '揭示在途切离或隐藏后'),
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
    ('apps/ops/src/live/Checkup.tsx', 'returnTarget: filter', 'returnTarget: "ALL"', 'apps/ops/test/unit/checkup.test.tsx', '按体检项进入规则分区'),
    ('apps/ops/src/live/Checkup.tsx', 'returnTarget: guide.id', 'returnTarget: ""', 'apps/ops/test/unit/checkup.test.tsx', '受控跳转传递'),
    ('apps/ops/src/live/PolicyBoard.tsx', 'desk.origin?.ruleSection ?? ""', '""', 'apps/ops/test/unit/checkup.test.tsx', '按体检项进入规则分区'),
    ('apps/ops/src/live/inspection.ts', ': !!row.venue', ': true', 'apps/ops/test/unit/checkup.test.tsx', '七红五黄与告警定位'),
    ('apps/ops/src/live/inspection.ts', ': !!row.venue', ': false', 'apps/ops/test/unit/checkup.test.tsx', '场所尚未开户'),
# BG26-log 场所开关历史和银行揭示分区
    ('apps/ops/src/live/auditQueries.ts', '"venues",', '', 'apps/ops/test/unit/auditLog.test.tsx', '场所开关修改'),
    ('apps/ops/src/live/auditQueries.ts', '"registry",', '', 'apps/ops/test/unit/auditLog.test.tsx', '配置仅含已生效'),
    ('apps/ops/src/live/auditQueries.ts', '"beneficiaries",', '', 'apps/ops/test/unit/auditLog.test.tsx', '配置仅含已生效'),
    ('apps/ops/src/live/auditQueries.ts', 'row.kind !== "BANK_REVEAL" &&', '', 'apps/ops/test/unit/auditLog.test.tsx', '查阅银行原号'),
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


def main():
    base = Path.cwd()
    if (base / "web/package.json").is_file():
        base = base / "web"
    vitest = base / "node_modules/.bin/vitest"
    if not vitest.is_file():
        raise SystemExit("请在 web 中安装锁定依赖并配置项目 Node.js 环境")
    folder = base / "artifacts/unit"
    folder.mkdir(parents=True, exist_ok=True)
    report = folder / "trade-probes.json"
    report.unlink(missing_ok=True)
    results = []
    with tempfile.TemporaryDirectory(prefix="mutation-", dir=base.parent) as temp:
        root = Path(temp)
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
                if child.name != "@lpmm":
                    (dest / child.name).symlink_to(child, target_is_directory=child.is_dir())
                    continue
                scope = dest / child.name
                scope.mkdir()
                for package in child.iterdir():
                    target = root / package.resolve(strict=True).relative_to(base)
                    (scope / package.name).symlink_to(target.resolve(strict=True), target_is_directory=True)

        for test in sorted({case[3] for case in CASES}):
            if run(vitest, root, test) != (0, []):
                raise RuntimeError("原始测试失败 " + test)
        for module, old, new, test, expected in CASES:
            path = root / module if "/" in module else root / "packages/trading/src" / module
            source = path.read_text(encoding="utf-8")
            if old not in source:
                raise RuntimeError("变异位置需复核 " + module + " " + old)
            path.write_text(source.replace(old, new, 1), encoding="utf-8")
            code, failures = run(vitest, root, test)
            path.write_text(source, encoding="utf-8")
            rejected = code == 1 and any(expected in title for title in failures)
            print(module, expected, "已拦截" if rejected else "未拦截", flush=True)
            results.append(dict(module=module, mutation=old, failed=failures, rejected=rejected))
    report.write_text(json.dumps(results, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    if not all(item["rejected"] for item in results):
        raise SystemExit("存在未拦截的交易或运营变异")


if __name__ == "__main__":
    main()
