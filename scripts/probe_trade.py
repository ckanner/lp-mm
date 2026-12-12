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
]


def run(vitest, root, filename):
    report = root / "artifacts/unit/tests.json"
    report.unlink(missing_ok=True)
    result = subprocess.run(
        [str(vitest), "run", "--config", "vitest.unit.config.ts", "packages/trading/test/unit/" + filename],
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
        for name in ("packages", "test"):
            shutil.copytree(base / name, root / name, ignore=shutil.ignore_patterns("dist", "node_modules"))
        for name in ("package.json", "vitest.unit.config.ts", "tsconfig.json"):
            shutil.copy(base / name, root / name)
        for node in [base / "node_modules", *(base / "packages").glob("*/node_modules")]:
            (root / node.relative_to(base)).symlink_to(node, target_is_directory=True)

        for test in sorted({case[3] for case in CASES}):
            if run(vitest, root, test) != (0, []):
                raise RuntimeError("原始测试失败 " + test)
        for module, old, new, test, expected in CASES:
            path = root / "packages/trading/src" / module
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
        raise SystemExit("存在未拦截的交易变异")


if __name__ == "__main__":
    main()
