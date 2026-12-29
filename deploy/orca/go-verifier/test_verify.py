import json
from pathlib import Path
import os
import shlex
import stat
import subprocess
from types import SimpleNamespace
from unittest.mock import patch
import zipfile
import tempfile
import unittest

import verify


FEATURE_OVERRIDES = dict(GO386="softfloat", GOAMD64="v3", GOARM="6", GOARM64="v8.1",
                         GOMIPS="softfloat", GOMIPS64="softfloat", GOPPC64="power9",
                         GORISCV64="rva22u64", GOWASM="satconv", GOEXPERIMENT="arenas")
IMAGE_ID = "sha256:" + "a" * 64


class TestOfflineSources(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.env = verify.offline_env(dict(Os="linux", Architecture="amd64"))
        self.env["GOMODCACHE"] = str(self.root / "cache")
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
        verify.export_base(self.env, self.repo, self.base, base)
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
            verify.export_base(self.env, self.repo, self.commit(), self.root / "base")

    def test_reject_base_symlink(self):
        (self.repo / "cmd/demo/link").symlink_to("../../go.mod")
        with self.assertRaisesRegex(SystemExit, "base entry"):
            verify.export_base(self.env, self.repo, self.commit(), self.root / "base")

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
        verify.export_base(self.env, self.repo, self.base, base)
        original = (base / "go.mod").read_bytes()
        verify.prepare_modules(self.env, base, self.root / "result", snapshot, [])
        self.assertEqual((self.root / "result/go.mod").read_bytes(), desired)
        self.assertEqual((base / "go.mod").read_bytes(), original)
        with self.assertRaisesRegex(SystemExit, "did not change"):
            verify.prepare_modules(self.env, base, self.root / "same", {"go.mod": original}, [])
        with self.assertRaisesRegex(SystemExit, "module identity"):
            verify.prepare_modules(self.env, base, self.root / "other", {"go.mod": b"module example.com/x\n"}, [])
        with self.assertRaisesRegex(SystemExit, "Local module"):
            verify.prepare_modules(self.env, base, self.root / "local",
                                   {"go.mod": desired + b"replace example.org/pkg => ../other\n"}, [])
        with self.assertRaisesRegex(SystemExit, "Invalid dependency"):
            verify.prepare_modules(self.env, base, self.root / "invalid", snapshot, ["../pkg"])
        manifest.unlink()
        manifest.symlink_to(self.repo / "go.mod")
        with self.assertRaisesRegex(SystemExit, "Invalid module file"):
            verify.bind_modules(task, reviewed, [])

    def test_removed_imports_only_from_approved_files(self):
        base = self.root / "base"
        # A frozen base that used a module absent from the new graph.
        verify.export_base(self.env, self.repo, self.base, base)
        next_mod = (base / "go.mod").read_bytes()
        (base / "go.mod").write_bytes(next_mod + b"require example.org/old v1.0.0\n")
        source = base / self.files[0]
        source.write_text('package main\nimport _ "example.org/old"\nfunc main() {}\n')
        before = source.read_bytes()
        delta = {"go.mod": next_mod}
        with self.assertRaisesRegex(SystemExit, "retained and new external imports"):
            verify.prepare_modules(self.env, base, self.root / "missing", delta, [], [self.files[0]], self.files)
        replacement = [self.files[0] + "="]
        verify.prepare_modules(self.env, base, self.root / "without", delta, [], replacement, self.files)
        self.assertEqual(source.read_bytes(), before)
        self.assertEqual((self.root / "without/go.mod").read_bytes(), next_mod)
        self.assertFalse((self.root / "without/vendor/example.org/old").exists())
        with self.assertRaisesRegex(SystemExit, "changed Go file"):
            verify.prepare_modules(self.env, base, self.root / "other", delta, [], replacement, [])
        with self.assertRaisesRegex(SystemExit, "reviewed module change"):
            verify.prepare_modules(self.env, base, self.root / "code", {}, [], [self.files[0]], self.files)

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
        verify.export_base(self.env, self.repo, self.base, base)
        (base / self.files[0]).write_text(
            'package main\nimport _ "example.com/demo/internal/helper"\nfunc main() {}\n')
        name = "internal/helper/helper.go"
        source = base / name
        source.parent.mkdir(parents=True)
        source.write_text('package helper\nimport _ "example.org/old"\n')
        updated = (base / "go.mod").read_bytes()
        (base / "go.mod").write_bytes(updated + b"require example.org/old v1.0.0\n")
        verify.prepare_modules(self.env, base, self.root / "only", {"go.mod": updated}, [], [name + "="], [name])
        self.assertIn("example.org/old", source.read_text())
        self.assertEqual((self.root / "only/go.mod").read_bytes(), updated)

    def test_replaced_generator_keeps_build_constraint(self):
        base = self.root / "base"
        verify.export_base(self.env, self.repo, self.base, base)
        folder = base / "internal/demo"
        folder.mkdir(parents=True)
        (folder / "library.go").write_text("package demo\n")
        name = "internal/demo/generate.go"
        header = b"//go:build ignore\n\n/* package misleading */\npackage main\n"
        src = header + b'import _ "example.org/obsolete"\nfunc main() {}\n'
        self.assertEqual(verify.package_header(src), header)
        (base / name).write_bytes(src)
        updated = (base / "go.mod").read_bytes() + b"// reviewed\n"
        verify.prepare_modules(self.env, base, self.root / "generator", {"go.mod": updated}, [], [name + "="], [name])
        self.assertEqual((base / name).read_bytes(), src)
        with self.assertRaisesRegex(SystemExit, "Invalid dependency import"):
            verify.prepare_modules(self.env, base, self.root / "bad", {"go.mod": updated}, [], [name + "=../bad"], [name])

    def file_proxy(self, name, source):
        proxy = self.root / "proxy"
        version = proxy / name / "@v"
        version.mkdir(parents=True)
        module = f"module {name}\n\ngo 1.23.0\n"
        (version / "v1.0.0.mod").write_text(module)
        (version / "v1.0.0.info").write_text('{"Version":"v1.0.0","Time":"2025-02-01T00:00:00Z"}')
        with zipfile.ZipFile(version / "v1.0.0.zip", "w") as archive:
            archive.writestr(f"{name}@v1.0.0/go.mod", module)
            archive.writestr(f"{name}@v1.0.0/keep.go", source)
        return proxy

    def test_toolchain_target_validation(self):
        env = verify.offline_env(dict(Os="freebsd", Architecture="arm64"))
        self.assertEqual((env["GOOS"], env["GOARCH"], env["CGO_ENABLED"]), ("freebsd", "arm64", "0"))
        for pinned in ({"Architecture": "amd64"}, {"Os": "linux"}, dict(Os="", Architecture="amd64"),
                       dict(Os="linux", Architecture=42), dict(Os="linux", Architecture="amd64\n"),
                       dict(Os="darwin", Architecture="386")):
            with self.subTest(pinned=pinned), self.assertRaisesRegex(SystemExit, "toolchain image"):
                verify.offline_env(pinned)

    def test_offline_dependencies_use_default_cpu_features(self):
        dependency = self.repo / "target"
        dependency.mkdir()
        (self.repo / self.files[0]).write_text('package main\nimport _ "example.com/demo/target"\n')
        for arch, host, feature in (("amd64", {"GOAMD64": "v3"}, "amd64.v3"),
                                    ("arm64", {"GOARM64": "v8.1"}, "arm64.v8.1")):
            for tag, allowed in ((feature, False), ("!" + feature, True)):
                with self.subTest(tag=tag), patch.dict(os.environ, host):
                    (dependency / "target.go").write_text(f"//go:build {tag}\n\npackage target\n")
                    env = verify.offline_env(dict(Os="linux", Architecture=arch))
                    result = subprocess.run(["go", "list", "-mod=readonly", "-deps", "./cmd/demo"],
                                            cwd=self.repo, env=env, capture_output=True, text=True)
                    if allowed:
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertIn("example.com/demo/target", result.stdout.splitlines())
                    else:
                        self.assertNotEqual(result.returncode, 0)
                        self.assertIn("build constraints exclude all Go files", result.stderr)

    def test_image_uses_default_go_features_throughout(self):
        with patch.dict(os.environ, FEATURE_OVERRIDES):
            host = verify.offline_env(dict(Os="linux", Architecture="arm64"))
        self.assertFalse(FEATURE_OVERRIDES.keys() & host.keys())

        # The Go tool running this test may have a different target from the pinned image.
        goos, goarch = verify.output("go", "env", "GOHOSTOS", "GOHOSTARCH",
                                     cwd=self.repo, env=host).decode().splitlines()
        image = dict(FEATURE_OVERRIDES, GOOS="darwin" if goos == "linux" else "linux",
                     GOARCH="amd64" if goarch == "arm64" else "arm64",
                     GOFLAGS="-tags=arm64.v8.1", CGO_ENABLED="1")
        # Apply only literal ENV assignments, never the Dockerfile's shell commands.
        dockerfile = (verify.ROOT / "Dockerfile").read_text().replace("\\\n", "")
        runs = []
        for line in dockerfile.splitlines():
            if line.startswith("ENV "):
                image.update(item.split("=", 1) for item in shlex.split(line[4:]))
            elif line.startswith("RUN "):
                runs.append(image.copy())
        self.assertGreaterEqual(len(runs), 2)

        package = self.repo / "cmd/demo"
        for name, tag in (("cpu", "arm64.v8.1"), ("experiment", "goexperiment.arenas")):
            (package / f"{name}.go").write_text(f"//go:build {tag}\n\npackage main\n")
            (package / f"no_{name}.go").write_text(f"//go:build !{tag}\n\npackage main\n")

        def check_files(env):
            files = verify.output("go", "list", "-f", "{{.GoFiles}}", "./cmd/demo",
                                  cwd=self.repo, env=env)
            self.assertEqual(files.strip(), b"[main.go no_cpu.go no_experiment.go]")

        check_files(host)
        check_files({**host, **{key: image[key] for key in FEATURE_OVERRIDES}})
        for stage, env in [*enumerate(runs, 1), ("runtime", image)]:
            with self.subTest(stage=stage):
                flags = "" if stage == 1 else "-mod=vendor -buildvcs=false"
                expected = dict.fromkeys(FEATURE_OVERRIDES, "")
                expected.update(GOOS="", GOARCH="", GOFLAGS=flags, CGO_ENABLED="0")
                settings = {key: env.get(key) for key in expected}
                self.assertEqual(settings, expected)
                local = {**host, **settings}
                actual = verify.output("go", "env", "GOOS", "GOARCH", "GOFLAGS", "CGO_ENABLED",
                                       cwd=self.repo, env=local)
                self.assertEqual(actual.decode().splitlines(), [goos, goarch, flags, "0"])
                check_files(local)

    def test_native_cpu_selects_offline_files(self):
        package = self.repo / "cmd/demo"
        for arch, key, value, tag, enabled in (
                ("arm", "GOARM", "6", "arm.7", False),
                ("arm", "GOARM", "5,softfloat", "arm.6", False),
                ("arm64", "GOARM64", "v8.1", "arm64.v8.1", True),
                ("arm64", "GOARM64", "v9.0,crypto,lse", "arm64.v9.0", True),
                ("amd64", "GOAMD64", "v3", "amd64.v3", True),
                ("386", "GO386", "softfloat", "386.softfloat", True),
                ("mipsle", "GOMIPS", "softfloat", "mipsle.softfloat", True),
                ("mips64le", "GOMIPS64", "softfloat", "mips64le.softfloat", True),
                ("ppc64le", "GOPPC64", "power9", "ppc64le.power9", True),
                ("riscv64", "GORISCV64", "rva22u64", "riscv64.rva22u64", True)):
            with self.subTest(arch=arch, value=value):
                (package / "yes.go").write_text(f"//go:build {tag}\n\npackage main\n")
                (package / "no.go").write_text(f"//go:build !{tag}\n\npackage main\n")
                host = verify.offline_env(dict(Os="linux", Architecture=arch))
                native = f"linux\n{arch}\n{value}\n".encode()
                with patch.object(verify, "probe_toolchain", return_value=native):
                    env = verify.align_cpu(host, IMAGE_ID, self.root)
                self.assertNotIn(key, host)
                self.assertEqual(verify.output("go", "env", "GOOS", "GOARCH", key, env=env), native)
                files = verify.output("go", "list", "-mod=readonly", "-f", "{{.GoFiles}}", "./cmd/demo",
                                      cwd=self.repo, env=env)
                self.assertEqual(files.strip(), b"[main.go yes.go]" if enabled else b"[main.go no.go]")

    def test_empty_wasm_features_and_targets_without_a_selector(self):
        for system, arch, fields in (("js", "wasm", ["GOOS", "GOARCH", "GOWASM"]),
                                     ("linux", "s390x", ["GOOS", "GOARCH"])):
            with self.subTest(arch=arch):
                host = verify.offline_env(dict(Os=system, Architecture=arch))
                native = verify.output("go", "env", *fields, env=host)
                with patch.object(verify, "probe_toolchain", return_value=native) as probe:
                    self.assertEqual(verify.align_cpu(host, IMAGE_ID, self.root), host)
                self.assertEqual(probe.call_args.args[-1], fields)

    def test_probe_isolated_and_bounded(self):
        with patch.object(verify, "output", return_value=b"linux\narm\n6\n") as probe:
            verify.probe_toolchain(IMAGE_ID, self.root, ["GOOS", "GOARCH", "GOARM"])
        cmd, options = probe.call_args
        self.assertEqual(options, {"timeout": 30})
        self.assertEqual(cmd[:2], ("docker", "run"))
        self.assertEqual(cmd[-7:], ("--entrypoint", "go", IMAGE_ID, "env", "GOOS", "GOARCH", "GOARM"))
        settings = dict.fromkeys(FEATURE_OVERRIDES, "")
        settings.update(GOARCH="", GOOS="", GOFLAGS="", GOENV="off", GOTOOLCHAIN="local", GOPROXY="off",
                        GOSUMDB="off", GOWORK="off", CGO_ENABLED="0", GOMAXPROCS="2", HOME="/tmp")
        self.assertCountEqual(cmd[2:-7], [
            "--pull=never", "--rm", "--cidfile", self.root / "probe.id", "--network=none", "--read-only",
            "--cap-drop=ALL", "--user=10002:10002", "--security-opt=no-new-privileges:true",
            "--pids-limit=64", "--memory=256m", "--cpus=1", "--tmpfs=/tmp:rw,nosuid,size=67108864",
            "--workdir=/tmp", *(f"--env={k}={v}" for k, v in settings.items())])

    def test_probe_timeout_cleanup(self):
        container = "ab12" * 16
        (self.root / "probe.id").write_text(container + "\n")
        removed = subprocess.CompletedProcess([], 0)
        failed = subprocess.CompletedProcess([], 1, b"", b"untrusted")
        absent = subprocess.CompletedProcess([], 0, b"")
        present = subprocess.CompletedProcess([], 0, (container + "\n").encode())
        timeout = subprocess.TimeoutExpired("docker", 15)
        denied = OSError("untrusted")
        original = "Cannot verify toolchain CPU settings for amd64"
        remains = f"Toolchain probe timed out and failed to remove container {container}"
        unknown = f"Toolchain probe timed out and could not confirm cleanup of container {container}"
        for replies, message in (
                ([removed], original), ([failed, absent], original), ([failed, present], remains),
                ([timeout, absent], original), ([denied, present], remains),
                ([failed, failed], unknown), ([failed, timeout], unknown), ([failed, denied], unknown),
                ([failed, subprocess.CompletedProcess([], 0, b"untrusted")], unknown)):
            probe_timeout = subprocess.TimeoutExpired("docker", 30)
            with self.subTest(replies=replies), patch.object(verify, "output", side_effect=probe_timeout), \
                    patch.object(subprocess, "run", side_effect=replies) as run:
                with self.assertRaises(SystemExit) as error:
                    verify.align_cpu(self.env, IMAGE_ID, self.root)
                self.assertEqual(str(error.exception), message)
                if message == original:
                    self.assertIs(error.exception.__cause__, probe_timeout)
                self.assertEqual(run.call_count, len(replies))
                run.assert_any_call(["docker", "rm", "--force", container], timeout=15,
                                    stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                if len(replies) == 2:
                    run.assert_called_with(["docker", "container", "ls", "-a", "--no-trunc", "--quiet",
                                            "--filter", f"id={container}"], timeout=15,
                                           stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)

    def test_probe_timeout_without_valid_container_id(self):
        for raw in (None, b"", b"a" * 63, b"a" * 65, b"A" * 64, b"\xff", b"a" * 64 + b"\nuntrusted"):
            if raw is not None:
                (self.root / "probe.id").write_bytes(raw)
            with self.subTest(raw=raw), patch.object(subprocess, "run") as run, \
                    patch.object(verify, "output", side_effect=subprocess.TimeoutExpired("docker", 30)):
                with self.assertRaises(SystemExit) as error:
                    verify.align_cpu(self.env, IMAGE_ID, self.root)
                run.assert_not_called()
                self.assertEqual(str(error.exception),
                                 "Toolchain probe timed out and could not confirm cleanup without a valid container ID")

    def build_args(self, reviewed=None, name=None):
        files = [*self.files, "go.mod", "go.sum"] if reviewed else self.files
        task = dict(self.task, files=files, package="./cmd/demo", repository="team/demo", criterion=["Check tool"])
        args = SimpleNamespace(repo=self.repo, task=self.root / "task.json", module_dir=reviewed,
                               imports=[name] if name else [],
                               replace_imports_from=[self.files[0] + "=" + name] if name else [],
                               oracle=None, cli="unused", provider="github", api_base_url="https://api.github.com",
                               toolchain="go:local", toolchain_id=IMAGE_ID, out=self.root / "out")
        args.task.write_text(json.dumps(task))
        return args

    def test_probe_requires_pinned_image_and_valid_profile(self):
        args = self.build_args()
        pinned = dict(Id="sha256:" + "b" * 64, Os="linux", Architecture="arm")
        with patch.object(verify, "image_info", return_value=pinned), \
                patch.object(verify, "digest", side_effect=SystemExit("invalid profile")), \
                patch.object(verify, "probe_toolchain") as probe:
            with self.assertRaisesRegex(SystemExit, "Unexpected local toolchain"):
                verify.build(args, self.root)
            pinned["Id"] = IMAGE_ID
            with self.assertRaisesRegex(SystemExit, "invalid profile"):
                verify.build(args, self.root)
            probe.assert_not_called()

    def test_build_rejects_unconfirmed_cpu_before_export(self):
        args = self.build_args()
        pinned = dict(Id=IMAGE_ID, Os="linux", Architecture="arm")
        invalid = (b"darwin\narm\n6\n", b"linux\namd64\nv1\n", b"linux\narm\n", b"linux\narm\n\n",
                   b"linux\narm\n8\n", b"linux\narm\n6,invalid\n", b"linux\narm\n6\nPATH=/tmp\n",
                   b"linux\narm\nGOFLAGS=-tags=x\n", b"linux\narm\n\xff\n", b"linux\narm\n6",
                   subprocess.TimeoutExpired("docker", 30), subprocess.CalledProcessError(1, "docker"))
        cases = [[failure] for failure in invalid]
        # Valid image reply, different local default, then an ignored or unsupported override.
        for failure in (b"linux\narm\n7\n", subprocess.CalledProcessError(1, "go")):
            cases.append([b"linux\narm\n6\n", b"linux\narm\n7\n", failure])
        for index, replies in enumerate(cases):
            stage = self.root / str(index)
            stage.mkdir()
            with self.subTest(replies=replies), patch.object(verify, "image_info", return_value=pinned), \
                    patch.object(verify, "digest") as digest, patch.object(verify, "export_base") as export, \
                    patch.object(verify, "prepare_modules") as prepare, patch.object(verify, "output") as output:
                output.side_effect = [b"linux/arm\n", *replies]
                with self.assertRaises(SystemExit):
                    verify.build(args, stage)
                digest.assert_called_once()
                export.assert_not_called()
                prepare.assert_not_called()
                self.assertEqual(output.call_count, 1 + len(replies))
                if len(replies) > 1:
                    self.assertEqual(output.call_args.kwargs["env"]["GOARM"], "6")

    def test_build_prepares_both_modules_for_pinned_toolchain(self):
        self.check_module_build("amd64", "GOAMD64", "v1", "linux && amd64 && !cgo")

    def test_build_uses_native_arm_for_both_modules(self):
        self.check_module_build("arm", "GOARM", "6", "linux && arm && arm.6 && !arm.7 && !cgo")

    def check_module_build(self, arch, key, value, constraint):
        name = "example.org/target"
        proxy = self.file_proxy(name, f"//go:build {constraint}\n\npackage target\n")
        reviewed = self.root / "approved"
        reviewed.mkdir()
        (reviewed / "go.mod").write_bytes((self.repo / "go.mod").read_bytes() + f"require {name} v1.0.0\n".encode())
        host = dict(GOOS="darwin", GOARCH="arm64", CGO_ENABLED="1")
        with patch.dict(os.environ, self.env, clear=True, **host, GOPROXY=proxy.as_uri()):
            subprocess.run(["go", "mod", "download", name], cwd=reviewed, check=True)
            args = self.build_args(reviewed, name)
            pinned = dict(Id=args.toolchain_id, Os="linux", Architecture=arch, Config={"Env": [key + "=invalid"]})
            default = verify.output("go", "env", key, env=dict(self.env, GOARCH=arch)).decode().strip()
            run = subprocess.run
            commands = []

            def run_until_docker(cmd, **kwargs):
                if cmd[:2] == ["docker", "run"]:
                    digest.assert_called_once()
                    self.assertEqual(cmd[-5:], [IMAGE_ID, "env", "GOOS", "GOARCH", key])
                    return subprocess.CompletedProcess(cmd, 0, f"linux\n{arch}\n{value}\n".encode())
                if cmd[0] == "docker":
                    raise RuntimeError("reached Docker build")
                if cmd[0] == "go":
                    commands.append((cmd, kwargs["env"].copy()))
                return run(cmd, **kwargs)

            features = dict(FEATURE_OVERRIDES, GOARM="7", GOEXPERIMENT="invalidexperiment")
            with patch.dict(os.environ, features, GOFLAGS="-tags=arm.7"), \
                    patch.object(verify, "image_info", return_value=pinned), patch.object(verify, "digest") as digest, \
                    patch.object(subprocess, "run", side_effect=run_until_docker):
                before = dict(os.environ)
                with self.assertRaisesRegex(RuntimeError, "reached Docker build"):
                    verify.build(args, self.root)
                self.assertEqual(dict(os.environ), before)
            self.assertIn(["go", "tool", "dist", "list"], [cmd for cmd, _ in commands])
            self.assertEqual(sum(cmd[1:3] == ["mod", "vendor"] for cmd, _ in commands), 2)
            self.assertEqual(sum(cmd[1] == "list" for cmd, _ in commands), 2)
            for cmd, env in commands:
                expected = {key: value} if default != value and cmd[1] != "tool" else {}
                if cmd[1] == "env" and key not in env:
                    expected = {}  # Initial local default check.
                self.assertEqual({k: env[k] for k in features.keys() & env.keys()}, expected, cmd)
                self.assertEqual(env["GOMODCACHE"], before["GOMODCACHE"])
                self.assertEqual(env["PATH"], before["PATH"])
                self.assertEqual(env["GOFLAGS"], "")
                self.assertEqual((env["GOOS"], env["GOARCH"], env["CGO_ENABLED"]), ("linux", arch, "0"), cmd)
                self.assertEqual(env["GOPROXY"], "off")
            self.assertTrue((self.root / "build/modules/vendor" / name / "keep.go").is_file())
            self.assertEqual(verify.module_bytes(self.root / "build/base"), verify.module_bytes(self.repo))
            self.assertEqual(verify.module_bytes(self.root / "build/modules"), verify.module_bytes(reviewed))

    def test_replaced_file_keeps_its_only_retained_import(self):
        # Build a local file proxy and cache so this exercises actual offline vendoring.
        proxy = self.file_proxy("example.com/demo/cmd/internal/keep", "package keep\n")
        base = self.root / "base"
        verify.export_base(self.env, self.repo, self.base, base)
        updated = (base / "go.mod").read_bytes() + b"require example.com/demo/cmd/internal/keep v1.0.0\n"
        (base / "go.mod").write_bytes(updated)
        # A real package may already use the name once reserved for the import seed.
        existing = base / "orcaverifierimports"
        existing.mkdir()
        (existing / "existing.go").write_text("package existing\n")
        with patch.dict(os.environ, self.env, clear=True, GOPROXY=proxy.as_uri()):
            subprocess.run(["go", "mod", "download", "example.com/demo/cmd/internal/keep"], cwd=base, check=True)
            (base / "go.mod").write_bytes(updated + b"require example.org/old v1.0.0\n")
            (base / self.files[0]).write_text(
                'package main\nimport _ "example.org/old"\nimport _ "example.com/demo/cmd/internal/keep"\nfunc main() {}\n')
            verify.prepare_modules(self.env, base, self.root / "mixed", {"go.mod": updated}, ["fmt"],
                                   [self.files[0] + "=example.com/demo/cmd/internal/keep"], self.files)
            extra = "cmd/demo/added.go"
            verify.prepare_modules(self.env, base, self.root / "added", {"go.mod": updated}, [],
                                   [self.files[0] + "=", extra + "=example.com/demo/cmd/internal/keep"],
                                   [*self.files, extra])
            (base / self.files[0]).write_text("//go:build ignore\n\npackage main\nfunc main() {}\n")
            verify.prepare_modules(self.env, base, self.root / "activated", {"go.mod": updated}, [],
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
