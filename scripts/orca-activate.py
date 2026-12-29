"""Install verified application files in a user-owned prefix without starting services."""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import platform
import shutil
import tempfile


def verify(path, personal=False):
    manifest = (path / "SHA256SUMS").read_bytes()
    version = hashlib.sha256(manifest).hexdigest()
    entries = {}
    for line in manifest.decode().splitlines():
        digest, rel = line.split("  ", 1)
        target = (path / rel).resolve(strict=True)
        if not target.is_relative_to(path) or target in entries:
            raise ValueError("Invalid manifest entry")
        entries[target] = digest
    for item in path.rglob("*"):
        if item.is_symlink():
            if not item.resolve(strict=True).is_relative_to(path):
                raise ValueError("Bundle has an external dependency")
            continue
        if item.is_dir() or item == path / "SHA256SUMS":
            continue
        if not item.is_file() or hashlib.sha256(item.read_bytes()).hexdigest() != entries.pop(item, None):
            raise ValueError(f"Unexpected or changed file {item.name}")
    if entries:
        raise ValueError("Missing files")
    host = platform.system().lower()
    arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(platform.machine(), platform.machine())
    if (path / "BASE").read_text().split()[1:] != [host, arch]:
        raise ValueError("Target platform does not match release")
    if not os.access(path / "bin/openreview-orca", os.X_OK):
        raise ValueError("Missing CLI")
    if json.loads((path / "inbox/orca-plugin.json").read_text())["id"] != "openreview-task-inbox":
        raise ValueError("Wrong plugin")
    for module in ("worker.ts", "panel.tsx", "desktop.ts", "desktop-panel.tsx", "cli.ts",
                   "inbox.ts", "native.ts", "overview.ts", "protocol.ts", "snapshot.ts"):
        entry = path / "inbox/src" / module
        if not entry.is_file() or entry.is_symlink():
            raise ValueError("Missing plugin module " + module)
    if personal and not (path / "web/server.js").is_file():
        for item in path.rglob("*"):
            rel = item.relative_to(path)
            if item.is_symlink() or (str(rel) not in ("BASE", "SHA256SUMS", "bin", "bin/openreview-orca") and rel.parts[0] != "inbox"):
                raise ValueError("Unexpected personal package entry")
    if not personal and not (path / "web/server.js").is_file():
        raise ValueError("Missing web app")
    return version


def switch(root, name, target):
    with tempfile.TemporaryDirectory(dir=root) as tmp:
        link = Path(tmp) / name
        link.symlink_to(target.name)
        link.replace(root / name)


def personal_manifest(bundle):
    rows = (bundle / "SHA256SUMS").read_text().splitlines()
    selected = [r for r in rows if r[66:] in ("./BASE", "./bin/openreview-orca") or r[66:].startswith("./inbox/")]
    return "".join(row + "\n" for row in sorted(selected, key=lambda row: row[66:]))


def install(root, source, personal):
    current = root / "current"
    previous = root / "previous"
    for link in (current, previous):
        if link.is_symlink():
            if link.resolve(strict=True).parent != root:
                raise ValueError("Wrong installation root")
        elif link.exists():
            raise ValueError("Unexpected installation layout")
    if source is None:
        new = previous.resolve(strict=True)
    else:
        if root.is_relative_to(source) or source.is_relative_to(root):
            raise ValueError("Separate release and installation paths required")
        version = verify(source, personal)
        if personal:
            manifest = personal_manifest(source)
            version = hashlib.sha256(manifest.encode()).hexdigest()
            # Older installations used the full bundle hash as the directory
            # name. Preserve their previous link on an identical desktop update.
            if current.is_symlink() and current.resolve().name.startswith("desktop-"):
                active = current.resolve(strict=True)
                if personal_manifest(active) == manifest:
                    verify(active, True)
                    print(current, "unchanged", active.name)
                    return
        new = root / (("desktop-" if personal else "server-") + version)
        if not new.exists():
            with tempfile.TemporaryDirectory(dir=root) as tmp:
                stage = Path(tmp) / "stage"
                if personal:
                    (stage / "bin").mkdir(parents=True)
                    shutil.copy2(source / "bin/openreview-orca", stage / "bin")
                    shutil.copy2(source / "BASE", stage)
                    shutil.copytree(source / "inbox", stage / "inbox")
                    (stage / "SHA256SUMS").write_text(manifest)
                else:
                    shutil.copytree(source, stage, symlinks=True)
                verify(stage, personal)
                stage.rename(new)
    if not new.name.startswith("desktop-" if personal else "server-"):
        raise ValueError("Cannot switch installation modes")
    installed = verify(new, personal)
    if source is not None and installed != version:
        raise ValueError("Installed release does not match selected manifest")
    if current.is_symlink() and current.resolve() != new:
        if not current.resolve().name.startswith("desktop-" if personal else "server-"):
            raise ValueError("Use a dedicated installation root")
        switch(root, "previous", current.resolve())
    switch(root, "current", new)
    print(current, "->", new.name)


if __name__ == "__main__":
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("prefix", type=Path)
    cli.add_argument("--personal", action="store_true")
    target = cli.add_mutually_exclusive_group(required=True)
    target.add_argument("--bundle", type=Path)
    target.add_argument("--rollback", action="store_true")
    args = cli.parse_args()
    os.umask(0o077)
    root = args.prefix.resolve()
    root.mkdir(parents=True, exist_ok=True)
    if root.stat().st_uid != os.getuid() or root.stat().st_mode & 0o022:
        raise ValueError("Installation prefix must be private")
    with (root / ".install.lock").open("a") as guard:
        fcntl.flock(guard, fcntl.LOCK_EX)
        install(root, args.bundle.resolve() if args.bundle else None, args.personal)
