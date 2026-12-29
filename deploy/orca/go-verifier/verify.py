#!/usr/bin/env python3
"""Build or replay a deployment-owned, offline Go command verification image."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parent
IMAGE = r"sha256:[a-f0-9]{64}"
COMMIT = r"[a-f0-9]{40}"
LABEL = "org.opencontainers.image.revision"
CPU_KEYS = {
    "386": "GO386", "amd64": "GOAMD64", "arm": "GOARM", "arm64": "GOARM64",
    "mips": "GOMIPS", "mipsle": "GOMIPS", "mips64": "GOMIPS64", "mips64le": "GOMIPS64",
    "ppc64": "GOPPC64", "ppc64le": "GOPPC64", "riscv64": "GORISCV64", "wasm": "GOWASM",
    "loong64": None, "s390x": None,
}
CPU_VALUES = {
    "GO386": r"sse2|softfloat",
    "GOAMD64": r"v[1-4]",
    "GOARM": r"[5-7](?:,(?:soft|hard)float)?",
    "GOARM64": r"v(?:8\.[0-9]|9\.[0-5])(?:,lse(?:,crypto)?|,crypto(?:,lse)?)?",
    "GOMIPS": r"(?:soft|hard)float",
    "GOMIPS64": r"(?:soft|hard)float",
    "GOPPC64": r"power(?:8|9|10)",
    "GORISCV64": r"rva(?:20|22|23)u64",
    "GOWASM": r"(?:satconv(?:,signext)?|signext(?:,satconv)?)?",
}
FEATURE_KEYS = (*CPU_VALUES, "GOEXPERIMENT")


def require(condition, reason):
    if not condition:
        raise SystemExit(reason)


def output(*args, **options):
    return subprocess.check_output(list(map(str, args)), **options)


def git(repo, *args):
    return output("git", "--no-replace-objects", "-C", repo, *args)


def encoded(obj):
    return json.dumps(obj, ensure_ascii=False, separators=(",", ":")).encode()


def image_info(ref):
    return json.loads(output("docker", "image", "inspect", ref))[0]


def digest(cli, profile):
    result = output(cli, "verifier", "-profiles", profile.resolve()).decode().strip()
    require(re.fullmatch("[a-f0-9]{64}", result), "Invalid verifier response")
    return result


def write_profile(path, entry):
    with path.open("xb") as f:
        f.write(encoded({"version": 1, "entries": [entry]}) + b"\n")


def export_base(env, repo, base, dest):
    # Copy regular Git blobs by object ID. Ignore working-tree contents,
    # archive attributes, local checkout filters and untracked files.
    listing = git(repo, "ls-tree", "-rz", base, "--", "go.mod", "go.sum", "cmd", "internal", "pkg")
    dest.mkdir()
    with subprocess.Popen(["git", "--no-replace-objects", "-C", repo, "cat-file", "--batch"],
                          stdin=subprocess.PIPE, stdout=subprocess.PIPE) as proc:
        for item in listing.split(b"\0")[:-1]:
            info, name = item.split(b"\t", 1)
            mode, kind, oid = info.split()
            path = Path(os.fsdecode(name))
            require(mode == b"100644" and kind == b"blob" and not path.is_absolute()
                    and ".." not in path.parts and ".git" not in path.parts, "Unsupported base entry")
            proc.stdin.write(oid + b"\n")
            proc.stdin.flush()
            found, kind, size = proc.stdout.readline().split()
            require(found == oid and kind == b"blob", "Missing Git blob")
            data = proc.stdout.read(int(size))
            require(len(data) == int(size) and proc.stdout.read(1) == b"\n", "Incomplete Git blob")
            target = dest / path
            target.parent.mkdir(parents=True, exist_ok=True)
            with target.open("xb") as f:
                f.write(data)
        proc.stdin.close()
        require(proc.wait() == 0, "Base export failed")
    manifests = module_bytes(dest)
    vendor(env, dest)
    require(module_bytes(dest) == manifests, "Vendoring changed the frozen base")


def module_bytes(root):
    return {n: (root / n).read_bytes() for n in ("go.mod", "go.sum") if (root / n).is_file()}


def offline_env(pinned):
    goos, goarch = pinned.get("Os"), pinned.get("Architecture")
    require(all(isinstance(s, str) and re.fullmatch("[a-z0-9]+", s) for s in (goos, goarch)),
            "Missing or invalid toolchain image Os or Architecture")
    env = dict(os.environ, GOENV="off", GOFLAGS="", GOWORK="off", GOPROXY="off",
               GOSUMDB="off", GONOPROXY="none", GOTOOLCHAIN="local", GOVCS="*:off",
               GOOS=goos, GOARCH=goarch, CGO_ENABLED="0")
    # Ignore host overrides even during target validation.
    for key in FEATURE_KEYS:
        env.pop(key, None)
    targets = output("go", "tool", "dist", "list", env=env).decode().splitlines()
    require(f"{goos}/{goarch}" in targets, "Unsupported toolchain image Os/Architecture")
    return env


def cleanup_timed_out_probe(cid):
    try:
        match = re.fullmatch(rb"([a-f0-9]{64})\n?", cid.read_bytes()) if cid.is_file() else None
    except OSError:
        match = None
    require(match, "Toolchain probe timed out and could not confirm cleanup without a valid container ID")
    container = match[1].decode("ascii")
    try:
        removal = subprocess.run(["docker", "rm", "--force", container], timeout=15,
                                 stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        if removal.returncode == 0:
            return
    except (OSError, subprocess.SubprocessError):
        pass

    # --rm may have won the race. Only a successful, empty listing confirms absence.
    try:
        listing = subprocess.run(["docker", "container", "ls", "-a", "--no-trunc", "--quiet",
                                  "--filter", f"id={container}"], timeout=15,
                                 stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        if listing.returncode == 0:
            if listing.stdout == b"":
                return
            if listing.stdout.splitlines() == [match[1]]:
                raise SystemExit(f"Toolchain probe timed out and failed to remove container {container}")
    except (OSError, subprocess.SubprocessError):
        pass
    raise SystemExit(f"Toolchain probe timed out and could not confirm cleanup of container {container}")


def probe_toolchain(image, stage, fields):
    # Match the Dockerfile's first build step, including resets of inherited image ENV.
    settings = ["HOME=/tmp", "GOENV=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off",
                "GOWORK=off", "CGO_ENABLED=0", "GOMAXPROCS=2", "GOOS=", "GOARCH=", "GOFLAGS="]
    settings.extend(key + "=" for key in FEATURE_KEYS)
    cid = stage / "probe.id"
    cmd = ["docker", "run", "--pull=never", "--rm", "--cidfile", cid, "--network=none", "--read-only",
           "--cap-drop=ALL", "--user=10002:10002", "--security-opt=no-new-privileges:true",
           "--pids-limit=64", "--memory=256m", "--cpus=1", "--tmpfs=/tmp:rw,nosuid,size=67108864",
           "--workdir=/tmp", *("--env=" + setting for setting in settings),
           "--entrypoint", "go", image, "env", *fields]
    try:
        return output(*cmd, timeout=30)
    except subprocess.TimeoutExpired:
        # Killing the Docker client alone may leave the container running.
        cleanup_timed_out_probe(cid)
        raise


def align_cpu(env, image, stage):
    arch = env["GOARCH"]
    require(arch in CPU_KEYS, "Unknown toolchain CPU selector")
    key = CPU_KEYS[arch]
    target = [env["GOOS"], arch]
    fields = ["GOOS", "GOARCH"] + ([key] if key else [])

    def cpu_value(raw):
        # Positional output only. No environment names come from the image.
        values = raw.decode("ascii").split("\n")
        require(len(values) == len(fields) + 1 and values[-1] == "", "Invalid toolchain probe output")
        require(values[:2] == target, "Native Go target differs from toolchain image")
        if key:
            require(re.fullmatch(CPU_VALUES[key], values[2]), f"Invalid toolchain {key}")
            return values[2]

    def local_value(settings):
        return cpu_value(output("go", "env", *fields, cwd=stage, env=settings, timeout=15))

    try:
        native = cpu_value(probe_toolchain(image, stage, fields))
        if key and local_value(env) != native:
            env = {**env, key: native}
            require(local_value(env) == native, f"Local Go cannot match toolchain {key}")
    except (OSError, subprocess.SubprocessError, UnicodeDecodeError) as exc:
        raise SystemExit(f"Cannot verify toolchain CPU settings for {arch}") from exc
    return env


def import_lines(imports):
    require(len(imports) <= 128 and all(
        re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._~-]*(/[A-Za-z0-9_][A-Za-z0-9._~-]*)*", p)
        for p in imports), "Invalid dependency import")
    return "".join('import _ "' + p + '"\n' for p in sorted(set(imports)))


def package_header(source):
    # Preserve the original build constraints, comments, package and file suffix.
    # Consume only leading Go whitespace/comments, never matches inside comments.
    trivia = re.compile(rb"[ \t\r\n]+|//[^\n]*|/\*.*?\*/", re.DOTALL)
    pos = 3 if source.startswith(b"\xef\xbb\xbf") else 0
    while match := trivia.match(source, pos):
        pos = match.end()
    require(source.startswith(b"package", pos), "Expected a Go package clause")
    pos += len(b"package")
    while match := trivia.match(source, pos):
        pos = match.end()
    name = re.compile(rb"[^ \t\r\n;/]+").match(source, pos)
    require(name and name.group().decode("utf-8").isidentifier(), "Invalid Go package name")
    return source[:name.end()] + b"\n"


def vendor(env, dest, imports=(), scoped_imports=()):
    module = json.loads(output("go", "mod", "edit", "-json", env=env, cwd=dest))
    require(all(r["New"].get("Version") for r in module.get("Replace") or []),
            "Local module replacements are outside the frozen source")
    # Verify the operator's local cache before copying dependency sources.
    subprocess.run(["go", "mod", "verify"], cwd=dest, env=env, check=True, stdout=subprocess.DEVNULL)
    # Keep new importers within their approved package's visibility scope.
    for parent, packages in [(dest, imports), *scoped_imports]:
        if not packages:
            continue
        parent.mkdir(parents=True, exist_ok=True)
        seed = Path(tempfile.mkdtemp(prefix="orcaverifierimports", dir=parent))
        (seed / "deps.go").write_text("package seed\n" + import_lines(packages))
        subprocess.run(["go", "list", "-mod=readonly", "-deps", "./" + seed.relative_to(dest).as_posix()],
                       cwd=dest, env=env, check=True, stdout=subprocess.DEVNULL)
    subprocess.run(["go", "mod", "vendor"], cwd=dest, env=env, check=True)
    return module


def bind_modules(task, directory, imports):
    names = {"go.mod", "go.sum"}.intersection(task["files"])
    require(bool(directory) == bool(names) and (names or not imports),
            "Provide --module-dir only for declared go.mod or go.sum changes")
    if not names:
        return {}
    require(not directory.is_symlink() and directory.is_dir()
            and {p.name for p in directory.iterdir()} == names,
            "Expected only the changed module files")
    snapshots = {}
    for name in sorted(names):
        src = directory / name
        require(not src.is_symlink() and src.is_file() and src.stat().st_size <= 512 << 10,
                "Invalid module file")
        snapshots[name] = src.read_bytes()
    task["module_files"] = {k: hashlib.sha256(v).hexdigest() for k, v in snapshots.items()}
    return snapshots


def prepare_modules(env, base, dest, snapshots, imports, replaced=(), files=()):
    dest.mkdir()
    (dest / ".keep").touch()
    if not snapshots:
        require(not replaced, "Replacing imports requires a reviewed module change")
        return
    with tempfile.TemporaryDirectory(dir=dest.parent) as temp:
        root = Path(temp) / "source"
        shutil.copytree(base, root, ignore=shutil.ignore_patterns("vendor"))
        # An old source file may still import a package removed by the new
        # graph. Omit only its old imports from dependency discovery. The
        # control and the compilation checkout both keep the original tree.
        scoped_imports = []
        import_count = len(imports)
        seen = set()
        for spec in replaced:
            name, sep, packages = spec.partition("=")
            require(sep, "Declare all retained and new external imports as FILE=IMPORT,... or FILE=")
            approved = packages.split(",") if packages else []
            import_count += len(approved)
            require(import_count <= 128, "Too many dependency imports")
            path = Path(name)
            require(name in files and name not in seen and not path.is_absolute() and ".." not in path.parts
                    and path.suffix == ".go" and path.as_posix() == name,
                    "Expected a declared changed Go file")
            seen.add(name)
            # Resolve relative to the original importer, including Go internal visibility.
            source = root / path
            if source.is_file():
                source.write_bytes(package_header(source.read_bytes()))
            else:
                require(not source.exists() and approved, "New Go files require explicit imports")
            # Seed separately even if a build constraint excludes the original file.
            if approved:
                scoped_imports.append((source.parent, approved))
        before = module_bytes(root)
        for n, data in snapshots.items():
            require(before.get(n) != data, "Declared module file did not change")
            (root / n).write_bytes(data)
            (dest / n).write_bytes(data)
        module = vendor(env, root, imports, scoped_imports)
        prior = json.loads(output("go", "mod", "edit", "-json", cwd=base, env=env))
        require(module["Module"] == prior["Module"], "Cannot change the module identity")
        require(module_bytes(root) == {**before, **snapshots}, "Incomplete module snapshot")
        tree = root / "vendor"
        tree.mkdir(exist_ok=True)
        shutil.move(tree, dest / "vendor")


def read_task(path):
    task = json.loads(path.read_bytes())
    require(set(task) - {"additional_packages"} == {"repository", "base", "package", "files", "criterion"},
            "Invalid task keys")
    if task.get("additional_packages") in (None, []):
        task.pop("additional_packages", None)  # Same encoding as Go's omitempty.
    return task


def build(args, stage):
    require(not args.out.exists(), "Use a new private output directory")
    task = read_task(args.task)
    snapshots = bind_modules(task, args.module_dir, args.imports)
    require(bool(args.oracle) == (len(task["criterion"]) > 1),
            "Provide a trusted oracle for the behavioral criteria only")
    require(re.fullmatch(IMAGE, args.toolchain_id), "Pin the local toolchain ID")
    require(re.fullmatch(r"[a-z0-9][a-z0-9./_-]*:[a-zA-Z0-9_.-]+", args.toolchain),
            "Use an explicit local toolchain tag")
    pinned = image_info(args.toolchain)
    require(pinned["Id"] == args.toolchain_id, "Unexpected local toolchain")
    env = offline_env(pinned)
    entry = dict(provider=args.provider, api_base_url=args.api_base_url, repository=task["repository"],
                 image_id=args.toolchain_id, argv=["/verify-go"], criterion_report_required=True,
                 timeout_seconds=300, go_task=task)
    # Use the platform validator before using any task fields in git or Docker.
    write_profile(stage / "validation.json", entry)
    digest(args.cli, stage / "validation.json")
    env = align_cpu(env, args.toolchain_id, stage)
    context = stage / "build"
    context.mkdir()
    export_base(env, args.repo, task["base"], context / "base")
    prepare_modules(env, context / "base", context / "modules", snapshots, args.imports,
                    args.replace_imports_from, task["files"])
    schema = ROOT / "task.go"
    if not schema.exists():
        schema = ROOT.parents[2] / "internal/goverify/task.go"
    for name, src in [("Dockerfile", ROOT / "Dockerfile"), ("driver.go", ROOT / "driver.go"),
                      ("task.go", schema), ("oracle.go", args.oracle or ROOT / "oracle.go")]:
        shutil.copyfile(src, context / name)
    (context / "task.json").write_bytes(encoded(task))
    subprocess.run(["docker", "build", "--pull=false", "--network=none",
                    "--build-arg", "TOOLCHAIN=" + args.toolchain, "--build-arg", "PACKAGE=" + task["package"],
                    "--label", LABEL + "=" + task["base"], "--iidfile", stage / "id", context], check=True)
    image = (stage / "id").read_text().strip()
    require(re.fullmatch(IMAGE, image), "Missing image ID")
    built = image_info(image)
    layers = pinned["RootFS"]["Layers"]
    require(layers and built["RootFS"]["Layers"][:len(layers)] == layers
            and image_info(args.toolchain)["Id"] == pinned["Id"], "Toolchain changed during build")
    require(built["Config"]["Labels"][LABEL] == task["base"], "Image revision mismatch")
    entry["image_id"] = image
    args.out.mkdir(mode=0o700)
    profile = args.out / "profiles.json"
    write_profile(profile, entry)
    binding = dict(verification_profile_sha256=digest(args.cli, profile), image_id=image,
                   allowed_paths=task["files"], max_changed_files=len(task["files"]),
                   toolchain_id=args.toolchain_id, base=task["base"],
                   module_files=task.get("module_files", {}), packages=[task["package"], *task.get("additional_packages", [])],
                   oracle_sha256=hashlib.sha256((context / "oracle.go").read_bytes()).hexdigest())
    (args.out / "binding.json").write_bytes(encoded(binding) + b"\n")
    print(json.dumps(binding, indent=2))


def checkout(repo, task, head, folder, baseline):
    base = task["base"]
    if not baseline:
        require(re.fullmatch(COMMIT, head), "Use the full candidate SHA")
        require(git(repo, "show", "-s", "--no-show-signature", "--format=%P", head).decode().strip() == base,
                "Expected exactly one commit on the approved base")
        changed = git(repo, "diff", "--no-ext-diff", "--no-renames", "--name-only", "-z", base, head)
        require(sorted(changed.decode().split("\0")[:-1]) == task["files"], "Unexpected changed files")
        git(repo, "diff", "--check", base, head)
    folder.mkdir()
    folder.chmod(0o777)  # Inside a private parent; the container runs as another UID.
    for name in task["files"]:
        row = git(repo, "ls-tree", "-z", head, "--", name)
        if baseline and not row:
            continue
        require(row.startswith(b"100644 blob "), "Missing or irregular Go source")
        target = folder / name
        target.parent.mkdir(parents=True, exist_ok=True)
        # Only nested package directories need traversal. Preserve the writable
        # mount and private stage even when the file is a root manifest.
        for parent in target.parents:
            if parent == folder:
                break
            parent.chmod(0o755)
        data = git(repo, "cat-file", "blob", head + ":" + name)
        require(len(data) <= 512 << 10, "Oversized Go file")
        target.write_bytes(data)
        target.chmod(0o644)


def completed_results(proc, task):
    require(proc.returncode in (0, 1), "Verification did not complete")
    prefix = b"OPENREVIEW_CRITERION_RESULT "
    results = [json.loads(line[len(prefix):]) for line in proc.stdout.splitlines() if line.startswith(prefix)]
    require([r["criterion"] for r in results] == task["criterion"], "Missing or stale criterion evidence")
    require(all(r["status"] in ("passed", "failed") for r in results)
            and (proc.returncode == 1) == any(r["status"] == "failed" for r in results),
            "Inconsistent verification status")
    return results


def replay(args, stage):
    # Take one snapshot, then validate exactly those bytes using the same CLI as deployment.
    profile = stage / "profiles.json"
    shutil.copyfile(args.profile, profile)
    checksum = digest(args.cli, profile)
    entry, = json.loads(profile.read_bytes())["entries"]
    task, image = entry["go_task"], entry["image_id"]
    baseline = args.action == "baseline"
    head = task["base"] if baseline else args.head
    info = image_info(image)
    require(info["Id"] == image and info["Config"]["Labels"][LABEL] == task["base"], "Image mismatch")
    folder = stage / "work"
    checkout(args.repo, task, head, folder, baseline)
    cmd = ["docker", "run", "--pull=never", "--rm", "--network=none", "--read-only",
           "--cap-drop=ALL", "--user=10002:10002", "--security-opt=no-new-privileges:true",
           "--pids-limit=256", "--memory=4g", "--cpus=2", "--tmpfs=/tmp:rw,nosuid,size=268435456",
           "-e", "HOME=/tmp", "--mount", "type=bind,src=" + str(folder) + ",dst=/work",
           "--workdir=/work", "--entrypoint=/verify-go", "-i", image]
    if baseline:
        cmd.append("--baseline")
    cid = stage / "container.id"
    cmd[2:2] = ["--cidfile", str(cid)]
    try:
        proc = subprocess.run(cmd, input=encoded(task), stdout=subprocess.PIPE,
                              timeout=entry["timeout_seconds"])
    finally:
        if cid.is_file() and re.fullmatch("[a-f0-9]{64}", cid.read_text().strip()):
            subprocess.run(["docker", "rm", "--force", cid.read_text().strip()],
                           stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=15)
    results = completed_results(proc, task)
    print(json.dumps(dict(head=head, base=task["base"], image=image, profile_sha256=checksum,
                          exit_code=proc.returncode, stdout_sha256=hashlib.sha256(proc.stdout).hexdigest(),
                          results=results), ensure_ascii=False, indent=2))
    if baseline:
        require(proc.returncode == 1 and any(r["status"] == "failed" for r in results), "Expected a failing baseline")
    else:
        require(proc.returncode == 0 and all(r["status"] == "passed" for r in results), "Candidate failed")


def main():
    os.umask(0o077)
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--repo", type=Path, required=True, help="Local Git repository with the approved commits")
    cli.add_argument("--cli", type=Path, default=ROOT.parent / "bin/openreview-orca")
    cli.add_argument("--temp", type=Path, help="Private Docker-accessible scratch parent")
    commands = cli.add_subparsers(dest="action", required=True)
    create = commands.add_parser("build")
    create.add_argument("--task", type=Path, required=True)
    create.add_argument("--oracle", type=Path, help="Reviewed Go checker from the operator")
    create.add_argument("--module-dir", type=Path, help="Private directory of reviewed changed manifests")
    create.add_argument("--import", dest="imports", action="append", default=[],
                        help="Additional approved third-party import to vendor offline (repeatable)")
    create.add_argument("--replace-imports-from", action="append", default=[], metavar="FILE=IMPORT,...",
                        help="Declare external imports for a changed or new file (FILE= clears old imports)")
    create.add_argument("--provider", choices=["github", "gitlab"], required=True)
    create.add_argument("--api-base-url", required=True)
    create.add_argument("--toolchain", required=True)
    create.add_argument("--toolchain-id", required=True)
    create.add_argument("--out", type=Path, required=True)
    commands.add_parser("baseline").add_argument("--profile", type=Path, required=True)
    candidate = commands.add_parser("replay")
    candidate.add_argument("--profile", type=Path, required=True)
    candidate.add_argument("--head", required=True)
    args = cli.parse_args()
    with tempfile.TemporaryDirectory(dir=args.temp) as tmp:
        (build if args.action == "build" else replay)(args, Path(tmp).resolve())


if __name__ == "__main__":
    main()
