import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
import services as svc


class TestMarketLaunch(unittest.TestCase):
    def test_no_implicit_grant_or_environment_change(self):
        with tempfile.TemporaryDirectory() as td, patch.dict(os.environ, {"LPMM_TESTNET_FILE": ""}):
            db = Path(td).resolve()
            with self.assertRaises(svc.LocalError):
                svc.market_flags(db, "testnet")
            file = db / "not-a-credential"
            file.touch()
            os.environ["LPMM_TESTNET_FILE"] = str(file)
            with self.assertRaises(svc.LocalError):
                svc.market_flags((ROOT / ".local/services").resolve(), "testnet")
            with self.assertRaises(svc.LocalError):
                svc.market_flags(db, "production")
            self.assertEqual(svc.market_flags(db, "testnet"), ["--market", "testnet", "--testnet-file", file])
            self.assertEqual(svc.market_flags(db, "binance"), ["--market", "binance"])
            with patch.object(svc, "running", return_value=True), self.assertRaises(svc.LocalError):
                svc.execute(db, "dev", "binance")

    def test_public_market_only_reaches_worker(self):
        with tempfile.TemporaryDirectory() as td, patch.object(svc, "running", return_value=False), \
                patch.object(svc, "build_web"), patch.object(svc, "backend"), patch.object(svc, "tls"), \
                patch.object(svc, "database"), patch.object(svc, "maintenance") as maintain, \
                patch.object(svc, "start") as start:
            root = Path(td).resolve()
            for mode in ("binance", "bitstamp", "kraken", "multi", None):
                with self.subTest(mode=mode):
                    start.reset_mock()
                    svc.execute(root, "dev", mode)
                    maintain.assert_called_with(root, "seed", flags=())
                    start.assert_called_once_with(root, svc.ROLES, flags=["--market", mode or "multi"])
