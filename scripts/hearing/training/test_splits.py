import tempfile
import unittest
from pathlib import Path

from splits import recordings


class TestRecordings(unittest.TestCase):
    def test_holdout_stays_available_for_evaluation(self):
        with tempfile.TemporaryDirectory() as root:
            data = Path(root) / "data"
            data.mkdir()
            for name in ("en-cv-train", "fr-cv-train", "fr-cv-test", "de-cv-train", "en-mix-noise", "sdm-ami-test"):
                (data / (name + ".json")).touch()

            def selected(split, **options):
                return [Path(f).stem for f in recordings(root, split, **options)]

            self.assertEqual(selected("train"), ["de-cv-train", "en-cv-train", "fr-cv-train"])
            self.assertEqual(selected("train", only={"en", "fr"}, hold={"fr"}), ["en-cv-train"])
            self.assertEqual(selected("test", only={"en", "fr"}, hold={"fr"}), ["fr-cv-test"])
