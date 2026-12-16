#!/bin/sh
# Run from the native worktree. A separate read-only bind mount prevents
# parallel workers from rewriting or replacing the shared pinned sibling.
set -eu
root=$(cd -P .. && pwd -P)
[ "$#" -gt 0 ] || exit 2
while [ "$#" -gt 0 ]; do
  [ "$#" -ge 2 ] || exit 2
  dependency=$1
  expected=$2
  shift 2
  case "$dependency" in ''|.|..|.*|*[!a-zA-Z0-9._-]*) exit 2 ;; esac
  case "$expected" in ''|*[!a-f0-9]*) exit 2 ;; esac
  [ "${#expected}" -eq 40 ] || [ "${#expected}" -eq 64 ] || exit 2
  directory="$root/$dependency"
  [ -d "$directory" ] && [ ! -L "$directory" ] && [ ! -e "$directory/.git" ] && [ ! -L "$directory/.git" ] || exit 3
  options=$(findmnt --noheadings --output OPTIONS --mountpoint "$directory") || exit 3
  case ",$options," in *,ro,*) ;; *) exit 3 ;; esac
  marker="$directory/.openreview-dependency"
  [ -f "$marker" ] && [ ! -L "$marker" ] || exit 3
  [ "$(wc -c <"$marker")" -eq "$((${#expected} + 1))" ] || exit 3
  IFS= read -r actual <"$marker" || exit 3
  [ "$actual" = "$expected" ] || exit 3
done
