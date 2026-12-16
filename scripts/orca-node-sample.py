#!/usr/bin/env python3
"""Merge fresh Orca workload counters with Linux host readings for collect -file."""
import argparse
import datetime as dt
import json
import os
from pathlib import Path
import shutil
import tempfile
import time


def cpu(proc):
    values = (proc / "stat").read_text().splitlines()[0].split()
    if values[0] != "cpu" or len(values) < 5:
        raise ValueError("no aggregate CPU counters")
    counters = [int(n) for n in values[1:9]]
    return sum(counters), sum(counters[3:5])


def sample(proc, mount, source, previous):
    total, idle = cpu(proc)
    delta, waiting = total - previous[0], idle - previous[1]
    if not 0 <= waiting <= delta or delta == 0:
        raise ValueError("invalid CPU interval")
    mem = next((line.split() for line in (proc / "meminfo").read_text().splitlines()
                if line.startswith("MemAvailable:")), None)
    if not mem or mem[-1] != "kB" or int(mem[1]) < 0:
        raise ValueError("invalid MemAvailable")
    with source.open() as handle:
        data = json.loads(handle.read(4097))
        if handle.tell() > 4096 or handle.read(1):
            raise ValueError("oversized counters")
    stamp = dt.datetime.fromisoformat(data["at"].replace("Z", "+00:00"))
    if not 0 <= (dt.datetime.now(dt.timezone.utc) - stamp).total_seconds() < 25:
        raise ValueError("stale workload telemetry")
    out = {"at": data["at"], "free_mb": int(mem[1]) // 1024,
           "disk_mb": shutil.disk_usage(mount).free // (1024 * 1024),
           "cpu_percent": round(100 * (delta - waiting) / delta)}
    for key in ("processes", "threads", "active", "waiting", "tests", "rpm"):
        if type(data[key]) is not int or not 0 <= data[key] <= 2147483647:
            raise ValueError("invalid workload counter")
        out[key] = data[key]
    if "model" in data or "model_ready" in data:
        if type(data["model_ready"]) is not bool or not isinstance(data["model"], str) or not 0 < len(data["model"]) <= 128:
            raise ValueError("invalid model health")
        out.update(model=data["model"], model_ready=data["model_ready"])
    return out


def publish(path, value):
    with tempfile.NamedTemporaryFile(dir=path.parent, mode="w", delete=False) as out:
        json.dump(value, out)
    os.replace(out.name, path)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for key in ("workload", "output", "mount"):
        parser.add_argument("--" + key, type=Path, required=True)
    parser.add_argument("--once", action="store_true")
    args = parser.parse_args()
    if args.workload.resolve() == args.output.resolve():
        parser.error("use separate workload and output files")
    proc = Path("/proc")
    while True:
        try:
            previous = cpu(proc)
            time.sleep(1)
            publish(args.output, sample(proc, args.mount, args.workload, previous))
        except (OSError, KeyError, ValueError, TypeError, AttributeError) as exc:
            if args.once:
                raise
            print("Skipped sample:", type(exc).__name__, flush=True)
        if args.once:
            return
        time.sleep(4)


if __name__ == "__main__":
    main()
