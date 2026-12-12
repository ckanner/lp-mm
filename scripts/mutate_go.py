"""Run exact negative witnesses without writing to any production package."""
import json
from pathlib import Path
import subprocess
import tempfile

BASE = Path(__file__).resolve().parents[1] / "backend"
AMOUNT = [
    ('decimal.go','len(fraction) > scale','len(fraction) > scale+1','TestStrictInput'),
    ('decimal.go','case "JPY":\n\t\treturn 0, nil','case "JPY":\n\t\treturn 2, nil','TestFiatUnits'),
    ('decimal.go','d.Sign() == 0','d.Sign() < 0','TestStrictInput'),
    ('decimal.go','len(whole)+len(fraction) > MaxDigits','len(whole)+len(fraction) > MaxDigits+1','TestStrictInput'),
    ('rounding.go','Ceiling: apd.RoundCeiling','Ceiling: apd.RoundFloor','TestArithmeticAndBounds'),
    ('rounding.go','HalfEven: apd.RoundHalfEven','HalfEven: apd.RoundHalfUp','TestDivAndRound'),
    ('rounding.go','x.Negative != y.Negative','x.Negative || y.Negative','TestDivAndRound'),
    ('rounding.go','rem.Mul(&rem, apd.NewBigInt(2))','rem.Mul(&rem, apd.NewBigInt(1))','TestDivAndRound'),
    ('decimal.go','(*apd.Context).Sub','(*apd.Context).Add','TestFiatUnits'),
]


def detect(package, file, old, new, test):
    path = BASE / package / file
    original = path.read_text()
    if original.count(old) != 1:
        raise ValueError(f"{path}: review obsolete mutation {old}")
    with tempfile.TemporaryDirectory() as work:
        edit = Path(work) / file
        edit.write_text(original.replace(old, new))
        overlay = Path(work) / "overlay.json"
        overlay.write_text(json.dumps({"Replace": {str(path): str(edit)}}))
        process = subprocess.run(["go", "test", "-count=1", f"-overlay={overlay}",
                                  "-run", f"^{test}$", "./" + package],
                                 cwd=BASE, capture_output=True, text=True, timeout=60)
        output = process.stdout + process.stderr
        if process.returncode != 1 or f"--- FAIL: {test} " not in output or "[build failed]" in output or "panic:" in output:
            raise ValueError(f"Mutation was not caught by {test}: {old!r} -> {new!r}\n{output}")
        print(f"detected {test}: {old!r} -> {new!r}")


if __name__ == "__main__":
    for case in AMOUNT:
        detect("internal/domain/amount", *case)
    detect("internal/adapters/wire", "trading.go", "limit.Cmp(last) <= 0", "limit.Cmp(last) < 0", "TestQuoteBands")
