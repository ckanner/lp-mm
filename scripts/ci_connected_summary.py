"""Validate all seven synthetic browser tests and export fixed counts only."""
import json
from pathlib import Path
import re
import sys

EXPECTED = {
    "TestConnectedPairSetup": ("首配复核", "法币禁报"),
    "TestConnectedCustomerLimit": ("客户限额拒绝与原号重试",),
    "TestConnectedCustomer": ("客户连续成交与会话恢复",),
    "TestConnectedDealer": ("代客改价", "客户回看", "改价审计", "客户隔离"),
    "TestConnectedDesk": ("客户交易", "客户只读", "运营操作", "内部只读", "交易员"),
    "TestConnectedInvestigation": ("触发对冲", "外单核查"),
    "TestConnectedFXRecon": ("外汇对账",),
}
FILES = {
    "TestConnectedPairSetup": "connected_pair_setup_test.go",
    "TestConnectedCustomerLimit": "connected_limit_test.go",
    "TestConnectedCustomer": "connected_customer_test.go",
    "TestConnectedDealer": "connected_dealer_test.go",
    "TestConnectedDesk": "connected_test.go",
    "TestConnectedInvestigation": "connected_review_test.go",
    "TestConnectedFXRecon": "connected_fx_recon_test.go",
}
ROLE = re.compile(r"\s+(connected(?:_review|_fx_recon|_dealer|_customer|_limit|_pair_setup)?_test\.go):\d+: passed · (.+?) · 注销、清理与跨站检查 · \d+ ms\s*")
PASS = re.compile(r"--- PASS: (\w+) \(\d+\.\d+s\)")
OK = re.compile(r"ok\s+github\.com/ckanner/lp-mm/backend/tests/integration\s+\d+\.\d+s")


def summary(log):
    lines = log.splitlines()
    if len(lines) < 2 or lines[-2] != "PASS" or not OK.fullmatch(lines[-1]):
        raise ValueError("missing package success")
    current = None
    checked, roles = set(), []
    for line in lines[:-2]:
        if line.startswith("=== RUN   "):
            name = line.removeprefix("=== RUN   ")
            if current or name not in EXPECTED or name in checked:
                raise ValueError("unexpected test")
            current = name
        elif match := ROLE.fullmatch(line):
            file, role = match.groups()
            if not current or file != FILES[current] or role not in EXPECTED[current] or role in roles:
                raise ValueError("unexpected role")
            roles.append(role)
        elif match := PASS.fullmatch(line):
            if current != match.group(1) or tuple(roles) != EXPECTED[current]:
                raise ValueError("incomplete test")
            checked.add(current)
            roles.clear()
            current = None
        elif line.startswith(("--- ", "=== ", "FAIL", "PASS")) or " · " in line:
            raise ValueError("invalid browser result")
    if current or checked != set(EXPECTED):
        raise ValueError("incomplete run")
    return {"scope": "SYNTHETIC_CONNECTED", "deskRoles": 5, "hedgeTrigger": 1, "investigation": 1,
            "fxReconciliation": 1, "dealerOrder": 1, "customerReview": 1,
            "priceAudit": 1, "partyIsolation": 1, "customerRecovery": 1,
            "customerLimit": 1, "pairSetup": 1, "fiatClosed": 1, "releaseApproved": False}


if __name__ == "__main__":
    try:
        path = Path(__file__).resolve().parents[1] / "backend/artifacts/connected/connected.log"
        print(json.dumps(summary(path.read_text(encoding="utf-8")), sort_keys=True))
    except (OSError, ValueError):
        sys.exit("Incomplete synthetic browser checks.")
