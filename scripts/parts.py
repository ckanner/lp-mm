"""Receipts that tie parallel CI jobs to one revision and one work list."""
import hashlib
import json
import os
from pathlib import Path
import re


def split(items, names, name):
    """Round robin in registration order, so neighbours never share a job."""
    return tuple(items[names.index(name)::len(names)])


def digest(sha, part, *work):
    if not re.fullmatch("[0-9a-f]{40}", sha):
        raise ValueError("missing checkout revision")
    raw = json.dumps([sha, part, *work], separators=(",", ":")).encode()
    return hashlib.sha256(raw).hexdigest()


def emit(part, *work):
    """Only GitHub Actions collects receipts. Call this after all work passed."""
    if "GITHUB_OUTPUT" not in os.environ:
        return
    result = digest(os.environ["GITHUB_SHA"], part, *work)
    with Path(os.environ["GITHUB_OUTPUT"]).open("a", encoding="utf-8") as out:
        print(f"{part}={result}", file=out)


def check(sha, receipts, expected):
    """Compare every receipt with the work listed in this checkout."""
    if set(receipts) != set(expected):
        raise ValueError("missing or unknown part")
    for part, work in expected.items():
        if receipts[part] != digest(sha, part, *work):
            raise ValueError(f"incomplete or mismatched part: {part}")


def collected(expected):
    return {part: os.environ[part.upper()] for part in expected}
