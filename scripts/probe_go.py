"""Inject one fault per throwaway Go module. The real source tree is never modified."""
from pathlib import Path
from tempfile import TemporaryDirectory
import os
import sys

from go_quality import MODULE, check_layer, counts, run, require

SOURCE = "internal/domain/guard/value.go"
BASE = 'package guard\nfunc Allows(n int) bool { return n > 0 }\n'
TEST = '''package guard
import "testing"
func TestLimit(t *testing.T) {
    if Allows(0) || !Allows(1) { t.Error("boundary mismatch") }
}
'''


def probe(change=None, expected=""):
    with TemporaryDirectory() as directory:
        root = Path(directory)
        for name, value in {
            "go.mod": f"module {MODULE}\n\ngo 1.27.5\n",
            SOURCE: BASE,
            "internal/domain/guard/value_test.go": TEST,
            **(change or {}),
        }.items():
            dest = root / name
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_text(value)
        artifacts = root / "artifacts"
        artifacts.mkdir()
        try:
            run(root, artifacts)
        except ValueError as exc:
            require(expected and expected in str(exc), "wrong rejection " + str(exc))
            if expected == "unit suite failed":
                require("boundary mismatch" in (artifacts / "release-tests.jsonl").read_text(),
                        "mutation did not reach the assertion")
            print("blocked:", expected)
            return
        require(not expected, "missed: " + expected)


def main():
    for layer in ("app/quote", "app/inbox", "app/inbox/inboxtest", "app/inbox/inboxmem", "ports", "ports/kyc", "ports/fiatrail", "ports/custody", "ports/mail", "ports/docstore", "ports/scan",
                  "ports/simkit", "ports/porttest", "domain/amount", "domain/address"):
        for edge in ("net", "net/http", "net/http/httputil", "database/sql", "database/sql/driver", "os", "os/exec", "golang.org/x/crypto/sha3", "golang.org/x/crypto/bcrypt"):
            if layer == "domain/address" and edge == "golang.org/x/crypto/sha3":
                continue
            try:
                check_layer(f"{MODULE}/internal/{layer}", [edge])
            except ValueError as error:
                require("forbidden dependency" in str(error), str(error))
            else:
                raise ValueError("unrestricted dependency " + edge)
    line = MODULE + "/" + SOURCE + ":1.1,2.3 1 "
    require(sum(counts("mode: atomic\n" + line + "1\n" + line + "0", {SOURCE: MODULE}).values()) == 1,
            "repeated blocks counted twice")
    probe()
    probe({"internal/domain/unseen/extra.go": "package unseen\nfunc Run() {}\n"}, "no unit tests")
    probe({"internal/domain/guard/untested.go": "package guard\nfunc Lost() int { return 9 }\n"},
          "uncovered statements")
    probe({"internal/domain/guard/hidden.go": "//go:build other\n\n" + BASE}, "source inventory mismatch")
    probe({"internal/gen/custom.go": "package gen\nfunc Handwritten() int {return 1}\n"},
          "unverified generated source")
    probe({SOURCE: BASE.replace("func Allows", f'import _ "{MODULE}/internal/adapters/wire"\nfunc Allows'),
           "internal/adapters/wire/file.go": "package wire\nfunc Bad() {}\n",
           "internal/adapters/wire/file_test.go": "package wire\n"}, "forbidden dependency")
    probe({"internal/ports/kyc/provider.go": 'package kyc\nimport "net/http"\nfunc Status() int { return http.StatusOK }\n',
           "internal/ports/kyc/provider_test.go": 'package kyc\nimport "testing"\nfunc TestStatus(t *testing.T) { Status() }\n'},
          "forbidden dependency")
    # A simulator must not become the fallback of a missing provider configuration.
    for name, simulator in (("app/payout", "ports/simkit"), ("bootstrap", "adapters/simcobo"), ("bootstrap", "ports/simkit"), ("bootstrap", "app/inbox/inboxmem"), ("bootstrap", "adapters/simvenue")):
        probe({f"internal/{name}/use.go": f'package use\nimport _ "{MODULE}/internal/{simulator}"\nfunc Use() {{}}\n',
               f"internal/{name}/use_test.go": 'package use\nimport "testing"\nfunc TestUse(t *testing.T) { Use() }\n',
               f"internal/{simulator}/sim.go": "package sim\nfunc Sim() {}\n",
               f"internal/{simulator}/sim_test.go": 'package sim\nimport "testing"\nfunc TestSim(t *testing.T) { Sim() }\n'},
              f"forbidden dependency internal/{name} -> {MODULE}/internal/{simulator}")
    # A test program that can resolve a name needs the guard, whichever of the two
    # programs it belongs to and whether the test or the code brings the network.
    online = {"internal/adapters/wire/dial.go": 'package wire\nimport "net"\nfunc Port(a string) string { _, p, _ := net.SplitHostPort(a); return p }\n',
              "internal/adapters/wire/dial_test.go": 'package wire\nimport "testing"\nfunc TestPort(t *testing.T) { Port("a:1") }\n',
              "internal/netguard/guard.go": "package netguard\nfunc Guard() int { return 5 }\n",
              "internal/netguard/guard_test.go": 'package netguard\nimport "testing"\nfunc TestGuard(t *testing.T) { Guard() }\n'}
    guard = f'package PACKAGE\nimport _ "{MODULE}/internal/netguard"\n'
    probe(online, "unit tests without a network guard " + MODULE + "/internal/adapters/wire")
    probe({**online, "internal/adapters/wire/guard_test.go": guard.replace("PACKAGE", "wire")})
    client = 'package guard\nimport ("net/http"; "testing")\nfunc TestClient(t *testing.T) { _ = http.StatusOK }\n'
    for tag in ("", "//go:build simulation\n\n"):
        probe({"internal/domain/guard/client_test.go": tag + client}, "unit tests without a network guard " + MODULE + "/internal/domain/guard")
    probe({**online, "internal/adapters/wire/dial.go": guard.replace("PACKAGE", "wire") + "func Port(a string) string { return a }\n"}, "forbidden dependency")
    # The test program alone reaches the simulated venue, and both programs are tested.
    use = f'//go:build simulation\n\npackage use\nimport _ "{MODULE}/internal/adapters/simvenue"\nfunc Use() int {{ return 1 }}\n'
    both = {"internal/bootstrap/local.go": use, "internal/bootstrap/release.go": "//go:build !simulation\n\npackage use\nfunc Use() int { return 2 }\n",
            "internal/bootstrap/use_test.go": 'package use\nimport "testing"\nfunc TestUse(t *testing.T) { Use() }\n',
            "internal/adapters/simvenue/sim.go": "package simvenue\nfunc Sim() int { return 3 }\n",
            "internal/adapters/simvenue/sim_test.go": 'package simvenue\nimport "testing"\nfunc TestSim(t *testing.T) { Sim() }\n'}
    probe(both)
    for file, expected in (("local.go", "uncovered statements in both programs"), ("release.go", "uncovered statements in the release")):
        name = "internal/bootstrap/" + file
        probe({**both, name: both[name] + "func Lost() int { return 9 }\n"}, expected)
    # A released statement that only a test of the test program reaches. Together both look complete.
    shared = {**both, "internal/bootstrap/shared.go": "package use\nfunc Shared() int { return 4 }\n"}
    reach = 'package use\nimport "testing"\nfunc TestShared(t *testing.T) { Shared() }\n'
    probe({**shared, "internal/bootstrap/shared_test.go": reach})
    probe({**shared, "internal/bootstrap/shared_test.go": "//go:build simulation\n\n" + reach}, "uncovered statements in the release")
    # A tag that nobody builds hides a file from both.
    probe({**both, "internal/bootstrap/local.go": use.replace("simulation", "simulated", 1)}, "source inventory mismatch")
    # Nobody has decided yet whether these may ship.
    for name in ("adapters", "adapters/mystery", "adapters/simvenue/fork", "adapters/wire/mock"):
        probe({f"internal/{name}/new.go": "package fresh\nfunc New() {}\n",
               f"internal/{name}/new_test.go": 'package fresh\nimport "testing"\nfunc TestNew(t *testing.T) { New() }\n'},
              "unregistered adapter " + name + ":")
    probe({SOURCE: BASE.replace("> 0", ">= 0")}, "unit suite failed")
    probe()


if __name__ == "__main__":
    os.environ.update(GOWORK="off", GOFLAGS="")
    try:
        main()
    except ValueError as error:
        sys.exit(str(error))
