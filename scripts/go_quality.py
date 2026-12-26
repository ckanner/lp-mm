"""Run clean unit tests and enforce file, architecture and raw Go statement budgets."""
from collections import defaultdict
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

MODULE = "github.com/ckanner/lp-mm/backend"
ROOT = Path(__file__).resolve().parents[1] / "backend"
LAYERS = {
    "domain": {"domain"},
    "ports": {"domain", "ports"},
    "app": {"domain", "app", "ports"},
    "adapters": {"domain", "app", "ports", "adapters", "gen"},
    "db": set(),
    "bootstrap": {"db", "domain", "app", "ports", "adapters", "bootstrap", "gen"},
    "cmd": {"bootstrap"},
    "gen": {"gen"},
    "netguard": set(),
}
DOMAIN_STD = {"bytes", "cmp", "encoding/hex", "errors", "fmt", "hash", "hash/fnv", "maps",
              "math", "math/big", "math/bits", "regexp", "slices", "sort", "strconv",
              "strings", "time", "unicode", "unicode/utf8", "crypto/sha256"}
DECIMAL = "github.com/cockroachdb/apd/v3"
# ERC-55 requires original Keccak-256, not the FIPS SHA3-256 padding.
KECCAK = "golang.org/x/crypto/sha3"
# Every adapter package, by its complete path below adapters/. A new one, also
# one below a listed package, fails until somebody has decided which it is.
PRODUCTION = {"cex", "clamd", "fx", "httpapi", "pageimage", "pageimage/render", "passhash", "password", "postgres", "s3store", "smtp", "statement", "sumsub", "wire"}
# Wired into the local mode of the trading system, which only the test program has.
LOCAL_VENUE = {"simvenue"}
# The test program is built with this tag. A release is built without any tag.
SIMULATION = "simulation"
TAGGED = re.compile(r"//go:build " + SIMULATION + r"( \|\| integration)?\n")
# Local counterparties of the wallet channels. No assembly package exists yet, so
# nothing that ships may import one.
SIMULATED = {"localdocstore", "simcobo", "simkyc", "simmail", "simva"}
SIMULATOR = re.compile(r"(adapters/(" + "|".join(sorted(SIMULATED)) + r")|ports/simkit)(/|$)")
VENUE = re.compile(r"adapters/(" + "|".join(sorted(LOCAL_VENUE)) + r")(/|$)")
# The login of the institutions is built a second time by deploy/seoul/access, a
# module of its own that pins only what these packages need.
ACCESS = {"internal/adapters/password": {"internal/domain/identity"}, "internal/app/authn": {"internal/domain/identity"},
          "internal/domain/identity": set()}
# What opens the files of customers is a program of its own. Neither the services
# nor any other package links PDF code, and that program reaches nothing else.
PAGE, RENDER = "cmd/lpmm-page", "adapters/pageimage/render"
PDF = re.compile(r"github\.com/(klippa-app|tetratelabs)/")
TEST_KIT = re.compile(r"(ports/porttest|app/inbox/inboxtest|app/inbox/inboxmem|netguard)(/|$)")
# Unit tests import it for its effect: a real host name ends the test program.
NETGUARD = MODULE + "/internal/netguard"


def require(ok, msg):
    if not ok:
        raise ValueError(msg)


def go(root, *args):
    return subprocess.check_output(["go", *args], cwd=root, text=True).strip()


def local_path(pkg):
    require(pkg.startswith(MODULE + "/"), "unexpected package " + pkg)
    return pkg[len(MODULE) + 1:]


def check_adapter(source):
    layer, _, name = source.partition("/")
    # A package in the root of adapters has an empty name, which is never listed.
    require(layer != "adapters" or name in PRODUCTION | LOCAL_VENUE | SIMULATED,
            "unregistered adapter " + source + ": list it as production or simulated in go_quality.py")


def check_layer(pkg, imports, *, simulation=False):
    """What a package may import. Only the test program may reach the simulated venue."""
    path = local_path(pkg)
    source = path.removeprefix("internal/")
    local = source.split("/")
    layer = local[0]
    require(layer in LAYERS, "unknown layer " + path)
    check_adapter(source)
    for edge in imports:
        if edge.startswith(MODULE + "/"):
            target = local_path(edge).removeprefix("internal/")
            check_adapter(target)
            dest = target.split("/")
            allowed = dest[0] in LAYERS[layer]
            if layer == dest[0] == "adapters":
                allowed = local[1:2] == dest[1:2]
            for restricted in (SIMULATOR, TEST_KIT, *([] if simulation else [VENUE])):
                allowed = allowed and (not restricted.match(target) or bool(restricted.match(source)))
            if PAGE == path or RENDER == target:
                allowed = PAGE == path and RENDER == target
            allowed = allowed and ("internal/" + target in ACCESS.get(path, {"internal/" + target}))
        elif layer == "domain":
            allowed = (edge in DOMAIN_STD or (edge == DECIMAL and path == "internal/domain/amount")
                       or (edge == KECCAK and path == "internal/domain/address"))
        elif layer in {"app", "ports"}:
            top = edge.split("/")[0]
            allowed = "." not in top and top not in {"database", "net", "syscall", "os", "unsafe"}
        else:
            allowed = source == RENDER or not PDF.match(edge)
        require(allowed, f"forbidden dependency {path} -> {edge}")


def tagged(path):
    """Whether a file exists only in the test program."""
    return bool(TAGGED.match(path.read_text()))


def listing(root, tags="", fields="GoFiles,CgoFiles,Imports,TestGoFiles,XTestGoFiles", *flags):
    # Go returns a stream of objects. Keep only the source packages in this module.
    raw = go(root, "list", "-tags=" + tags, "-deps", *flags, "-json=ImportPath," + fields, "./...")
    packages, cursor, decoder = [], 0, json.JSONDecoder()
    while cursor < len(raw):
        item, end = decoder.raw_decode(raw, cursor)
        if item["ImportPath"].startswith(MODULE + "/"):
            packages.append(item)
        cursor = end
        while cursor < len(raw) and raw[cursor].isspace():
            cursor += 1
    return packages


def check_guard(root):
    """Every unit test program that contains package net also contains the guard against real host names."""
    for tags in ("", SIMULATION):
        for program in listing(root, tags, "Deps", "-test"):
            # A package built again for a test is listed as "path [path.test]".
            parts = {name.split(" ")[0] for name in program.get("Deps", [])}
            if program["ImportPath"].endswith(".test") and "net" in parts:
                require(NETGUARD in parts, "unit tests without a network guard " + program["ImportPath"].removesuffix(".test")
                        + ": import internal/netguard in a test file")


def inventory(root):
    """What both programs are made of, what the release is, and the packages in which the test program differs."""
    require(go(root, "list", "-m") == MODULE, "wrong module")
    require(list(root.rglob("go.mod")) == [root / "go.mod"], "unexpected nested module")
    packages, other = listing(root), listing(root, SIMULATION)
    release = {p["ImportPath"]: p for p in packages}
    differs = sorted(p["ImportPath"] for p in other if p != release.get(p["ImportPath"]))
    sources, released, tested, generated = {}, {}, set(), set()
    for manifest in (root / "internal/gen.sha256", root / "internal/sqlc.sha256"):
        if not manifest.is_file():
            continue
        for line in manifest.read_text().splitlines():
            digest, name = line.split("  ")
            require(name.startswith("internal/gen/") and not Path(name).is_absolute()
                    and ".." not in Path(name).parts, "invalid generated path")
            require((manifest.name == "sqlc.sha256") == name.startswith("internal/gen/db/")
                    and name not in generated, "wrong or repeated generation source " + name)
            require(hashlib.sha256((root / name).read_bytes()).hexdigest() == digest,
                    "modified generated source " + name)
            generated.add(name)
    for p, simulation in [(p, False) for p in packages] + [(p, True) for p in other]:
        pkg = p["ImportPath"]
        files = p.get("GoFiles", []) + p.get("CgoFiles", [])
        if not files:
            continue
        check_layer(pkg, p.get("Imports", []), simulation=simulation)
        for file in files:
            name = local_path(pkg) + "/" + file
            if name.startswith("internal/gen/"):
                require(name in generated, "unverified generated source " + name)
                continue
            require(p.get("TestGoFiles") or p.get("XTestGoFiles"), "no unit tests " + name)
            sources[name] = pkg
            if not simulation:
                released[name] = pkg
            tested.add(pkg)
    disk = set()
    for file in root.rglob("*.go"):
        name = file.relative_to(root).as_posix()
        require(not file.is_symlink(), "symlink in source " + name)
        if name.endswith("_test.go"):
            continue
        disk.add(name)
    require(sources and disk == set(sources) | generated,
            "source inventory mismatch " + str(sorted(disk ^ (set(sources) | generated))))
    check_guard(root)
    return packages, sources, released, sorted(tested), differs


def counts(profile, sources, program="both programs"):
    lines = profile.splitlines()
    require(lines and lines[0] == "mode: atomic", "invalid coverage header")
    blocks = {}
    for line in lines[1:]:
        match = re.fullmatch(r"(.+\.go):(\d+\.\d+,\d+\.\d+) (\d+) (\d+)", line)
        require(match, "unknown coverage format " + line)
        path, span, size, count = match.groups()
        name = local_path(path)
        require(name in sources, "unaccounted file " + name)
        key = (name, span)
        weight, hit = blocks.get(key, (int(size), False))
        require(weight == int(size), "inconsistent block " + line)
        blocks[key] = weight, hit or int(count) > 0
    missing = sorted(set(sources) - {key[0] for key in blocks})
    require(not missing, "missing coverage " + str(missing))
    totals = defaultdict(int)
    gaps = []
    for (path, span), (weight, hit) in blocks.items():
        totals[sources[path]] += weight
        if not hit and weight:
            gaps.append(f"{path}:{span} ({weight})")
    require(not gaps, "uncovered statements in " + program + "\n" + "\n".join(gaps))
    require(totals and all(totals.values()), "empty coverage")
    return dict(sorted(totals.items()))


def suite(root, out, name, tags, packages, covered):
    """Run the unit tests of one program. Return the lines of its profile."""
    profile, events = out / f"{name}.out", out / f"{name}-tests.jsonl"
    with events.open("w") as log:
        rc = subprocess.run(["go", "test", "-tags=" + tags, "-count=1", "-shuffle=on", "-covermode=atomic",
                             "-coverpkg=" + ",".join(covered), "-coverprofile=" + str(profile),
                             "-json", *packages], stdout=log, cwd=root).returncode
    passed = set()
    for line in events.read_text().splitlines():
        event = json.loads(line)
        if rc and root == ROOT and event.get("Output"):
            print(event["Output"], end="")
        require(event["Action"] != "skip", "skipped unit test " + line)
        if event["Action"] == "pass" and "Test" in event:
            passed.add(event["Package"])
    require(not rc and passed == set(packages), f"unit suite failed or missing package tests in {name}")
    return profile.read_text().splitlines()


def run(root, out):
    packages, sources, released, tested, differs = inventory(root)
    (out / "packages.json").write_text(json.dumps(packages, indent=2))
    (out / "sources.json").write_text(json.dumps(sources, indent=2, sort_keys=True))
    profile = out / "go.out"
    # The whole suite tests what is released, and has to reach every statement of
    # it. What only the test program reached would hide what nobody has tried in a
    # release. The test program follows where it differs, for its own files.
    lines = suite(root, out, "release", "", tested, tested)
    shipped = sum(counts("\n".join(lines), released, "the release").values())
    if differs:
        lines += suite(root, out, SIMULATION, SIMULATION, differs, tested)[1:]
    profile.write_text("\n".join(lines) + "\n")
    by_package = counts(profile.read_text(), sources)
    (out / "statements.json").write_text(json.dumps(by_package, indent=2))
    (out / "functions.txt").write_text(go(root, "tool", "cover", "-func=" + str(profile)) + "\n")
    go(root, "tool", "cover", "-html=" + str(profile), "-o", str(out / "go.html"))
    for package, num in by_package.items():
        print(f"{local_path(package)} {num}/{num}")
    total = sum(by_package.values())
    print(f"Go release alone | {len(released)} files | {shipped}/{shipped} statements")
    print(f"Go unit | {len(sources)} files | {total}/{total} statements")


def main():
    out = ROOT / "artifacts/unit"
    out.mkdir(parents=True, exist_ok=True)
    # A failed run must leave no successful summary from a prior commit.
    for file in ("go.out", "release.out", SIMULATION + ".out", "functions.txt", "go.html", "statements.json",
                 "release-tests.jsonl", SIMULATION + "-tests.jsonl", "packages.json", "sources.json"):
        (out / file).unlink(missing_ok=True)
    with tempfile.TemporaryDirectory(dir=out) as temp:
        try:
            run(ROOT, Path(temp))
        finally:
            for file in Path(temp).iterdir():
                file.replace(out / file.name)


if __name__ == "__main__":
    os.environ.update(GOWORK="off", GOFLAGS="")
    try:
        main()
    except (ValueError, subprocess.CalledProcessError) as error:
        sys.exit(str(error))
