from pathlib import Path
import stat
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

    def test_replay_permissions_for_manifest_and_nested_package(self):
        nested = "internal/a/b/c/test.go"
        src = self.repo / nested
        src.parent.mkdir(parents=True)
        src.write_text("package c\n")
        with (self.repo / "go.mod").open("a") as f:
            f.write("// reviewed\n")
        stage = self.root / "private"
        stage.mkdir(mode=0o700)
        folder = stage / "work"
        task = {"files": ["go.mod", nested], "base": self.base}
        verify.checkout(self.repo, task, self.commit(), folder, False)
        self.assertEqual(stat.S_IMODE(stage.stat().st_mode), 0o700)
        self.assertEqual(stat.S_IMODE(folder.stat().st_mode), 0o777)
        for parent in (folder / nested).parents:
            if parent == folder:
                break
            self.assertEqual(stat.S_IMODE(parent.stat().st_mode), 0o755)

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

    def test_reviewed_manifests_are_frozen(self):
        reviewed = self.root / "approved"
        reviewed.mkdir()
        task = {"files": ["go.mod"]}
        with self.assertRaises(SystemExit):
            verify.bind_modules(task, None, [])
        with self.assertRaises(SystemExit):
            verify.bind_modules(self.task, reviewed, [])
        manifest = reviewed / "go.mod"
        desired = (self.repo / "go.mod").read_bytes() + b"// reviewed\n"
        manifest.write_bytes(desired)
        snapshot = verify.bind_modules(task, reviewed, [])
        self.assertEqual(len(task["module_files"]["go.mod"]), 64)
        manifest.write_bytes(b"changed")
        base = self.root / "base"
        verify.export_base(self.repo, self.base, base)
        original = (base / "go.mod").read_bytes()
        verify.prepare_modules(base, self.root / "result", snapshot, [])
        self.assertEqual((self.root / "result/go.mod").read_bytes(), desired)
        self.assertEqual((base / "go.mod").read_bytes(), original)
        with self.assertRaisesRegex(SystemExit, "did not change"):
            verify.prepare_modules(base, self.root / "same", {"go.mod": original}, [])
        with self.assertRaisesRegex(SystemExit, "module identity"):
            verify.prepare_modules(base, self.root / "other", {"go.mod": b"module example.com/x\n"}, [])
        with self.assertRaisesRegex(SystemExit, "Local module"):
            verify.prepare_modules(base, self.root / "local",
                                   {"go.mod": desired + b"replace example.org/pkg => ../other\n"}, [])
        with self.assertRaisesRegex(SystemExit, "Invalid dependency"):
            verify.prepare_modules(base, self.root / "invalid", snapshot, ["../pkg"])
        manifest.unlink()
        manifest.symlink_to(self.repo / "go.mod")
        with self.assertRaisesRegex(SystemExit, "Invalid module file"):
            verify.bind_modules(task, reviewed, [])

    def test_removed_imports_only_from_approved_files(self):
        base = self.root / "base"
        # A frozen base that used a module absent from the new graph.
        verify.export_base(self.repo, self.base, base)
        next_mod = (base / "go.mod").read_bytes()
        (base / "go.mod").write_bytes(next_mod + b"require example.org/old v1.0.0\n")
        source = base / self.files[0]
        source.write_text('package main\nimport _ "example.org/old"\nfunc main() {}\n')
        before = source.read_bytes()
        delta = {"go.mod": next_mod}
        verify.prepare_modules(base, self.root / "without", delta, [], [self.files[0]], self.files)
        self.assertEqual(source.read_bytes(), before)
        self.assertEqual((self.root / "without/go.mod").read_bytes(), next_mod)
        self.assertFalse((self.root / "without/vendor/example.org/old").exists())
        with self.assertRaisesRegex(SystemExit, "changed Go file"):
            verify.prepare_modules(base, self.root / "other", delta, [], [self.files[0]], [])
        with self.assertRaisesRegex(SystemExit, "reviewed module change"):
            verify.prepare_modules(base, self.root / "code", {}, [], [self.files[0]], self.files)

    def test_unexpected_files_and_empty_import_scope(self):
        with self.assertRaises(SystemExit):
            verify.bind_modules(self.task, None, ["example.org/dependency"])
        with self.assertRaises(SystemExit):
            verify.bind_modules({"files": ["go.mod"]}, self.repo, [])


if __name__ == "__main__":
    unittest.main()
