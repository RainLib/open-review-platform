import json
from pathlib import Path
import os
import stat
import subprocess
from unittest.mock import patch
import zipfile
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
        with self.assertRaisesRegex(SystemExit, "retained and new external imports"):
            verify.prepare_modules(base, self.root / "missing", delta, [], [self.files[0]], self.files)
        replacement = [self.files[0] + "="]
        verify.prepare_modules(base, self.root / "without", delta, [], replacement, self.files)
        self.assertEqual(source.read_bytes(), before)
        self.assertEqual((self.root / "without/go.mod").read_bytes(), next_mod)
        self.assertFalse((self.root / "without/vendor/example.org/old").exists())
        with self.assertRaisesRegex(SystemExit, "changed Go file"):
            verify.prepare_modules(base, self.root / "other", delta, [], replacement, [])
        with self.assertRaisesRegex(SystemExit, "reviewed module change"):
            verify.prepare_modules(base, self.root / "code", {}, [], [self.files[0]], self.files)

    def test_underscore_import_component(self):
        name = "example.org/lib/_generated"
        self.assertEqual(verify.import_lines([name]), 'import _ "' + name + '"\n')
        for invalid in ("../lib", "./_generated", "/_generated", "example.org/../lib", "example.org//lib"):
            with self.assertRaisesRegex(SystemExit, "Invalid dependency import"):
                verify.import_lines([invalid])

    def test_infrastructure_failure_cannot_be_a_failing_baseline(self):
        task = {"criterion": ["check"]}
        failed = b'OPENREVIEW_CRITERION_RESULT {"criterion":"check","status":"failed"}\n'
        for code in (2, 125, -9):
            with self.assertRaisesRegex(SystemExit, "did not complete"):
                verify.completed_results(subprocess.CompletedProcess([], code, failed), task)
        with self.assertRaisesRegex(SystemExit, "Inconsistent"):
            verify.completed_results(subprocess.CompletedProcess([], 0, failed), task)
        completed = subprocess.CompletedProcess([], 1, failed)
        self.assertEqual(verify.completed_results(completed, task)[0]["status"], "failed")

    def test_optional_packages_match_go_omitempty(self):
        job = dict(self.task, package="./cmd/demo", repository="team/demo", criterion=["Check tool"])
        file = self.root / "task.json"
        for packages in (None, [], ["./internal/helper"]):
            file.write_text(json.dumps(dict(job, additional_packages=packages)))
            expected = dict(job, additional_packages=packages) if packages else job
            self.assertEqual(verify.read_task(file), expected)

    def test_imported_single_file_package_remains_visible(self):
        base = self.root / "base"
        verify.export_base(self.repo, self.base, base)
        (base / self.files[0]).write_text(
            'package main\nimport _ "example.com/demo/internal/helper"\nfunc main() {}\n')
        name = "internal/helper/helper.go"
        source = base / name
        source.parent.mkdir(parents=True)
        source.write_text('package helper\nimport _ "example.org/old"\n')
        updated = (base / "go.mod").read_bytes()
        (base / "go.mod").write_bytes(updated + b"require example.org/old v1.0.0\n")
        verify.prepare_modules(base, self.root / "only", {"go.mod": updated}, [], [name + "="], [name])
        self.assertIn("example.org/old", source.read_text())
        self.assertEqual((self.root / "only/go.mod").read_bytes(), updated)

    def test_replaced_generator_keeps_build_constraint(self):
        base = self.root / "base"
        verify.export_base(self.repo, self.base, base)
        folder = base / "internal/demo"
        folder.mkdir(parents=True)
        (folder / "library.go").write_text("package demo\n")
        name = "internal/demo/generate.go"
        header = b"//go:build ignore\n\n/* package misleading */\npackage main\n"
        src = header + b'import _ "example.org/obsolete"\nfunc main() {}\n'
        self.assertEqual(verify.package_header(src), header)
        (base / name).write_bytes(src)
        updated = (base / "go.mod").read_bytes() + b"// reviewed\n"
        verify.prepare_modules(base, self.root / "generator", {"go.mod": updated}, [], [name + "="], [name])
        self.assertEqual((base / name).read_bytes(), src)
        with self.assertRaisesRegex(SystemExit, "Invalid dependency import"):
            verify.prepare_modules(base, self.root / "bad", {"go.mod": updated}, [], [name + "=../bad"], [name])

    def test_replaced_file_keeps_its_only_retained_import(self):
        # Build a local file proxy and cache so this exercises actual offline vendoring.
        proxy = self.root / "proxy"
        version = proxy / "example.com/demo/cmd/internal/keep/@v"
        version.mkdir(parents=True)
        module = "module example.com/demo/cmd/internal/keep\n\ngo 1.23.0\n"
        (version / "v1.0.0.mod").write_text(module)
        (version / "v1.0.0.info").write_text('{"Version":"v1.0.0","Time":"2025-02-01T00:00:00Z"}')
        with zipfile.ZipFile(version / "v1.0.0.zip", "w") as archive:
            archive.writestr("example.com/demo/cmd/internal/keep@v1.0.0/go.mod", module)
            archive.writestr("example.com/demo/cmd/internal/keep@v1.0.0/keep.go", "package keep\n")
        base = self.root / "base"
        verify.export_base(self.repo, self.base, base)
        updated = (base / "go.mod").read_bytes() + b"require example.com/demo/cmd/internal/keep v1.0.0\n"
        (base / "go.mod").write_bytes(updated)
        # A real package may already use the name once reserved for the import seed.
        existing = base / "orcaverifierimports"
        existing.mkdir()
        (existing / "existing.go").write_text("package existing\n")
        with patch.dict(os.environ, GOMODCACHE=str(self.root / "cache"), GOFLAGS="", GOENV="off",
                        GOTOOLCHAIN="local", GOPROXY=proxy.as_uri(), GOSUMDB="off", GOWORK="off",
                        GONOPROXY="none", GOVCS="*:off"):
            subprocess.run(["go", "mod", "download", "example.com/demo/cmd/internal/keep"], cwd=base, check=True)
            (base / "go.mod").write_bytes(updated + b"require example.org/old v1.0.0\n")
            (base / self.files[0]).write_text(
                'package main\nimport _ "example.org/old"\nimport _ "example.com/demo/cmd/internal/keep"\nfunc main() {}\n')
            verify.prepare_modules(base, self.root / "mixed", {"go.mod": updated}, ["fmt"],
                                   [self.files[0] + "=example.com/demo/cmd/internal/keep"], self.files)
            extra = "cmd/demo/added.go"
            verify.prepare_modules(base, self.root / "added", {"go.mod": updated}, [],
                                   [self.files[0] + "=", extra + "=example.com/demo/cmd/internal/keep"],
                                   [*self.files, extra])
            (base / self.files[0]).write_text("//go:build ignore\n\npackage main\nfunc main() {}\n")
            verify.prepare_modules(base, self.root / "activated", {"go.mod": updated}, [],
                                   [self.files[0] + "=example.com/demo/cmd/internal/keep"], self.files)
        self.assertTrue((self.root / "activated/vendor/example.com/demo/cmd/internal/keep/keep.go").is_file())
        self.assertTrue((self.root / "added/vendor/example.com/demo/cmd/internal/keep/keep.go").is_file())
        self.assertTrue((self.root / "mixed/vendor/example.com/demo/cmd/internal/keep/keep.go").is_file())
        self.assertFalse((self.root / "mixed/vendor/example.org/old").exists())

    def test_unexpected_files_and_empty_import_scope(self):
        with self.assertRaises(SystemExit):
            verify.bind_modules(self.task, None, ["example.org/dependency"])
        with self.assertRaises(SystemExit):
            verify.bind_modules({"files": ["go.mod"]}, self.repo, [])


if __name__ == "__main__":
    unittest.main()
