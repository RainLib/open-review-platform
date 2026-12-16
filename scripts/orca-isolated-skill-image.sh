#!/usr/bin/env bash
# Exercise the exact Git layer from Dockerfile without fetching any images,
# running the production stack or opening a connection to a provider.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
export GOPROXY=off GOTOOLCHAIN=local
case "${DOCKER_HOST:-$(docker context inspect --format '{{.Endpoints.docker.Host}}')}" in
  unix://*) ;;
  *) echo 'A local Docker socket is required' >&2; exit 1 ;;
esac
base=${SKILL_GIT_IMAGE:-$(sed -n 's/^ARG SKILL_GIT_IMAGE=//p' Dockerfile)}
platform=$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$base")
if test "$platform" = /; then
 for arch in amd64 arm64; do
  if docker image inspect --platform "linux/$arch" "$base" >/dev/null 2>&1; then platform="linux/$arch"; break; fi
 done
fi
case "$platform" in linux/amd64|linux/arm64) ;; *) echo "No supported cached platform for $base" >&2; exit 1;; esac
work=$(mktemp -d /tmp/orca-git.XXXXXXXX)
cleanup() {
 if test -s "$work/id"; then docker image rm "$(cat "$work/id")" >/dev/null || true; fi
 rm -rf -- "$work"
}
trap cleanup EXIT
mkdir "$work/build"
CGO_ENABLED=0 GOOS=linux GOARCH=${platform#linux/} go test -c -o "$work/build/check" ./internal/store
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ALLOW_PROTOCOL=file
git init -q "$work/src"
mkdir -p "$work/src/.agents/skills/offline-sync"
printf 'pinned' >"$work/src/.agents/skills/offline-sync/SKILL.md"
git -C "$work/src" add .
git -C "$work/src" -c user.name=fixture -c user.email=fixture@example.invalid commit -qm fixture
commit=$(git -C "$work/src" rev-parse HEAD)
tenant=00000000-0000-4000-8000-000000000001
key=$(printf '%s' '{"api":"https://api.github.com","repo":"atlas/mobile"}' | shasum -a 256 | awk '{print $1}')
git clone --bare --no-local -q "$work/src" "$work/build/mirrors/$tenant/$key"
chmod -R a+rX "$work/build/mirrors"
sed '/^FROM .* AS build$/,$d' Dockerfile >"$work/build/Dockerfile"
cat >>"$work/build/Dockerfile" <<'EOF'
FROM scratch
COPY --from=skill-git /git-root/ /
COPY check /check
COPY --chown=0:0 mirrors /mirrors
USER 65532:65532
ENV PATH=/usr/bin
ENTRYPOINT ["/check","-test.run=^TestPolicySkillMirror$","-test.v"]
EOF
docker build --network none --pull=false --platform "$platform" --build-arg SKILL_GIT_IMAGE="$base" --iidfile "$work/id" "$work/build"
docker run --rm --pull never --platform "$platform" --network none --read-only --cap-drop ALL \
 --tmpfs /tmp:rw,mode=1777 -e OPENREVIEW_FIXTURE_COMMIT="$commit" "$(cat "$work/id")"
