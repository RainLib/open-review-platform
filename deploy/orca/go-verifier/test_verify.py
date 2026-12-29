from pathlib import Path
import tempfile
import unittest

import verify


class TestOfflineSources(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.repo = self.root / "source"
        self.repo.mkdir()
        self.git("init", "-q")
        self.files = ["cmd/demo/main.go", "cmd/demo/main_test.go"]
        (self.repo / "cmd/demo").mkdir(parents=True)
        (self.repo / "go.mod").write_text("module example.com/demo\n\ngo 1.23.0\n")
        (self.repo / self.files[0]).write_text("package main\nfunc main() {}\n")
        self.base = self.commit()
        self.task = {"files": self.files, "base": self.base}

    def git(self, *args):
        return verify.git(self.repo, "-c", "commit.gpgsign=false", "-c", "user.name=Fixture",
                          "-c", "user.email=fixture@example.invalid", *args).strip().decode()

    def commit(self):
        self.git("add", ".")
        self.git("commit", "-q", "-m", "fixture")
        return self.git("rev-parse", "HEAD")

    def test_frozen_base_and_overlay(self):
        impl, test = [self.repo / f for f in self.files]
        impl.write_text("package main\nfunc main() { print(1) }\n")
        test.write_text("package main\n")
        head = self.commit()
        impl.write_text("local edit")
        (self.repo / "cmd/demo/untracked.go").write_text("untracked")
        base = self.root / "base"
        verify.export_base(self.repo, self.base, base)
        self.assertNotIn("print", (base / self.files[0]).read_text())
        self.assertEqual([f.name for f in (base / "cmd/demo").iterdir()], ["main.go"])
        folder = self.root / "work"
        verify.checkout(self.repo, self.task, head, folder, False)
        self.assertIn("print", (folder / self.files[0]).read_text())
        self.assertFalse((folder / ".git").exists())
        self.assertEqual(impl.read_text(), "local edit")

    def test_unexpected_changes_or_base(self):
        (self.repo / "extra").write_text("unapproved")
        head = self.commit()
        with self.assertRaisesRegex(SystemExit, "changed files"):
            verify.checkout(self.repo, self.task, head, self.root / "work", False)
        (self.repo / "extra").write_text("extra commit")
        with self.assertRaisesRegex(SystemExit, "exactly one commit"):
            verify.checkout(self.repo, self.task, self.commit(), self.root / "work", False)

    def test_no_local_module_imports(self):
        with (self.repo / "go.mod").open("a") as f:
            f.write("replace example.com/other => ../other\n")
        with self.assertRaisesRegex(SystemExit, "Local module"):
            verify.export_base(self.repo, self.commit(), self.root / "base")

    def test_reject_base_symlink(self):
        (self.repo / "cmd/demo/link").symlink_to("../../go.mod")
        with self.assertRaisesRegex(SystemExit, "base entry"):
            verify.export_base(self.repo, self.commit(), self.root / "base")


if __name__ == "__main__":
    unittest.main()
