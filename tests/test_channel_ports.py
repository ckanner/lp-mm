"""The channel ports, the inbox and the simulators stay free of network access and binary floats."""
from pathlib import Path
import re
import sys
import unittest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
from go_quality import LOCAL_VENUE, MODULE, PRODUCTION, SIMULATED, check_layer  # noqa: E402

INTERNAL = ROOT / "backend/internal"
PORTS = ["ports", "ports/kyc", "ports/fiatrail", "ports/custody", "ports/mail", "ports/docstore", "ports/simkit", "ports/porttest"]
INBOX = ["app/inbox", "app/inbox/inboxtest", "app/inbox/inboxmem"]
SIMULATORS = ["adapters/simkyc", "adapters/simva", "adapters/simcobo", "adapters/simmail", "adapters/localdocstore"]


def sources(package):
    return [path for path in sorted((INTERNAL / package).glob("*.go")) if not path.name.endswith("_test.go")]


def imports(text):
    block = re.search(r"^import \((.*?)^\)", text, re.M | re.S)
    body = block.group(1) if block else "\n".join(re.findall(r"^import .*$", text, re.M))
    return re.findall(r'"([^"]+)"', body)


def networked(edges):
    return [edge for edge in edges if edge.split("/")[0] == "net" or edge == "crypto/tls" or "websocket" in edge or "hertz" in edge]


class ChannelPorts(unittest.TestCase):
    def test_layer_gate_covers_every_port(self):
        for package in [*PORTS, *INBOX]:
            files = sources(package)
            self.assertTrue(files, package)
            for file in files:
                check_layer(f"{MODULE}/internal/{package}", imports(file.read_text()))
            for edge in ("net", "net/http", "os", "database/sql"):
                with self.subTest(package=package, edge=edge), self.assertRaisesRegex(ValueError, "forbidden dependency"):
                    check_layer(f"{MODULE}/internal/{package}", [edge])

    def test_simulators_never_reach_a_network(self):
        for package in SIMULATORS:
            files = sources(package)
            self.assertTrue(files, package)
            for file in files:
                self.assertEqual(networked(imports(file.read_text())), [], file)
        self.assertEqual(networked(imports('import (\n\t"net/http"\n\t"os"\n)\n')), ["net/http"])
        self.assertEqual(networked(imports('import "crypto/tls"\n')), ["crypto/tls"])

    def test_nothing_that_ships_imports_a_simulator(self):
        for package in ("app/inbox", "app/payout", "bootstrap", "bootstrap/localwallet", "cmd/lpmm", "ports", "ports/custody", "adapters/cex", "adapters/httpapi", "adapters/simvenue"):
            for simulator in ["ports/simkit", "ports/porttest", "app/inbox/inboxtest", "app/inbox/inboxmem", "netguard", *SIMULATORS]:
                for simulation in (False, True):
                    with self.subTest(package=package, simulator=simulator), self.assertRaisesRegex(ValueError, "forbidden dependency"):
                        check_layer(f"{MODULE}/internal/{package}", [f"{MODULE}/internal/{simulator}"], simulation=simulation)
        for package, edge in (("adapters/simcobo", "ports/simkit"), ("app/inbox/inboxtest", "app/inbox")):
            check_layer(f"{MODULE}/internal/{package}", [f"{MODULE}/internal/{edge}"])

    def test_only_the_test_program_reaches_the_simulated_venue(self):
        venue = [f"{MODULE}/internal/adapters/simvenue"]
        check_layer(f"{MODULE}/internal/bootstrap", venue, simulation=True)
        for package in ("bootstrap", "bootstrap/localwallet", "adapters/cex", "app/hedge"):
            with self.subTest(package=package), self.assertRaisesRegex(ValueError, "forbidden dependency"):
                check_layer(f"{MODULE}/internal/{package}", venue)

    def test_institution_login_stays_apart_from_the_wallet(self):
        for package in ("adapters/password", "app/authn", "domain/identity"):
            for file in sources(package):
                check_layer(f"{MODULE}/internal/{package}", imports(file.read_text()))
            for edge in ("app/walletauth", "adapters/passhash", "ports", "domain/amount"):
                with self.subTest(package=package, edge=edge), self.assertRaisesRegex(ValueError, "forbidden dependency"):
                    check_layer(f"{MODULE}/internal/{package}", [f"{MODULE}/internal/{edge}"])

    def test_only_its_own_program_opens_documents(self):
        for package, edges in (("cmd/lpmm-page", ["adapters/pageimage/render"]), ("adapters/pageimage/render", ["adapters/pageimage"]), ("bootstrap", ["adapters/pageimage"])):
            name = package if package.startswith("cmd/") else "internal/" + package
            check_layer(f"{MODULE}/{name}", [f"{MODULE}/internal/{edge}" for edge in edges])
        check_layer(f"{MODULE}/internal/adapters/pageimage/render", ["github.com/klippa-app/go-pdfium", "github.com/tetratelabs/wazero"])
        for name, edge in (("cmd/lpmm-page", MODULE + "/internal/bootstrap"), ("cmd/lpmm", MODULE + "/internal/adapters/pageimage/render"),
                           ("internal/bootstrap", MODULE + "/internal/adapters/pageimage/render"), ("internal/adapters/pageimage", MODULE + "/internal/adapters/pageimage/render"),
                           ("internal/bootstrap", "github.com/tetratelabs/wazero/api"), ("internal/adapters/pageimage", "github.com/klippa-app/go-pdfium")):
            with self.subTest(name=name, edge=edge), self.assertRaisesRegex(ValueError, "forbidden dependency"):
                check_layer(f"{MODULE}/{name}", [edge])

    def test_every_adapter_is_production_or_simulated(self):
        present = {path.parent.relative_to(INTERNAL / "adapters").as_posix() for path in (INTERNAL / "adapters").rglob("*.go")}
        self.assertEqual(present, PRODUCTION | LOCAL_VENUE | SIMULATED)
        self.assertEqual(len(present), len(PRODUCTION) + len(LOCAL_VENUE) + len(SIMULATED))
        self.assertEqual({"adapters/" + name for name in SIMULATED}, set(SIMULATORS))
        for name in ("cobo", "simnew", "simvenue/fork", "simvenuefork", "simva/live", "wire/mock", ""):
            name = f"adapters/{name}".rstrip("/")
            with self.subTest(source=name), self.assertRaisesRegex(ValueError, "unregistered adapter"):
                check_layer(f"{MODULE}/internal/{name}", [])
            with self.subTest(target=name), self.assertRaisesRegex(ValueError, "unregistered adapter"):
                check_layer(f"{MODULE}/internal/bootstrap", [f"{MODULE}/internal/{name}"])

    def test_amounts_are_exact(self):
        pattern = re.compile(r"\bfloat(32|64)\b|\bParseFloat\b")
        self.assertTrue(pattern.search("var amount float64"))
        for package in [*PORTS, *INBOX, *SIMULATORS]:
            for file in sources(package):
                self.assertIsNone(pattern.search(file.read_text()), file)


if __name__ == "__main__":
    unittest.main()
