from pathlib import Path
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import film  # noqa: E402
from local_demo import LocalError  # noqa: E402


class Film(unittest.TestCase):
    def test_keep_all_clicks_and_trim_waits(self):
        events = [(i, i * 100000 + n) for i in range(1, 10) for n in (0, 3, 60000)]
        result = film.timeline(events)
        self.assertEqual([i for i, _, _ in result], list(range(27)))
        self.assertEqual([x[2] for x in result], [1, 15, 104] * 9)
        with tempfile.TemporaryDirectory() as temp:
            film.playlist(Path(temp), "timeline", [("0.jpg", 1), ("1.jpg", 24)])
            self.assertEqual((Path(temp) / "timeline").read_text().splitlines(),
                             ["ffconcat version 1.0", "file '0.jpg'", "duration 0.04",
                              "file '1.jpg'", "duration 0.96", "file '1.jpg'"])

    def test_no_partial_or_overwritten_export(self):
        facts = [(i, 0) for i in range(1, 10)]
        for sample in ([], facts[1:], facts[::-1], facts + [(1, 0)], facts * 200):
            with self.assertRaises(LocalError):
                film.timeline(sample)
        with tempfile.TemporaryDirectory() as temp:
            out = Path(temp).resolve() / "exists.mp4"
            out.touch()
            for dest in (out, film.PROJECT / "private.mp4", Path("local.mp4"), out.with_suffix(".avi")):
                with self.assertRaises(LocalError):
                    film.render(out.parent, dest)
