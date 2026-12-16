import datetime as dt
import json
from pathlib import Path
import runpy
import tempfile
import unittest

sampler = runpy.run_path(str(Path(__file__).with_name("orca-node-sample.py")))


class SampleTest(unittest.TestCase):
    def test_health_and_expiry(self):
        with tempfile.TemporaryDirectory() as root:
            path = Path(root)
            (path / "stat").write_text("cpu 50 0 10 140 0 0 0 0\n")
            (path / "meminfo").write_text("MemAvailable: 8192 kB\n")
            source = path / "load"
            data = dict(processes=2, threads=5, active=3, waiting=1, tests=0,
                        model="fixture", model_ready=False, rpm=6,
                        at=dt.datetime.now(dt.timezone.utc).isoformat())
            source.write_text(json.dumps(data))
            value = sampler["sample"](path, path, source, (100, 70))
            self.assertEqual(value["cpu_percent"], 30)
            self.assertFalse(value["model_ready"])
            self.assertEqual(value["free_mb"], 8)
            sampler["publish"](path / "metrics", value)
            self.assertEqual(json.loads((path / "metrics").read_text()), value)
            for bad in (dict(at="2000-01-01T00:00:00Z"), dict(threads=-1), dict(model_ready="yes")):
                source.write_text(json.dumps({**data, **bad}))
                with self.assertRaises(ValueError):
                    sampler["sample"](path, path, source, (100, 70))


if __name__ == "__main__":
    unittest.main()
