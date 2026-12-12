"""Run from the repository root or web/. Mutate a disposable copy, never the checkout."""

import json
import shutil
import subprocess
import tempfile
from pathlib import Path


CASES = [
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
            (root / node.relative_to(base)).symlink_to(node, target_is_directory=True)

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
