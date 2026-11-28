FROM debian:bookworm-slim AS download
ARG TARGETARCH
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl jq \
    && rm -rf /var/lib/apt/lists/*
RUN set -eu; \
    orca_version=1.4.278; \
    case "$TARGETARCH" in \
      arm64) orca_arch=arm64; orca_sum=3b2480eb6ed7aa1e7021c96d089304ca714783bd23b3c2e20ee515bf8e49f6a0 ;; \
      amd64) orca_arch=x64; orca_sum=de38855fb18c7d641c9abb2a862b3f7325b7d75230daedcde1f48d2407130f9d ;; \
      *) echo "Unsupported Orca server architecture: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    curl --proto '=https' --fail --silent --show-error --location --retry 3 \
      "https://github.com/stablyai/orca/releases/download/v${orca_version}/orca-server-linux-${orca_arch}.tar.gz" \
      --output /tmp/orca.tar.gz; \
    printf '%s  %s\n' "$orca_sum" /tmp/orca.tar.gz | sha256sum --check; \
    mkdir -p /opt/orca; \
    tar -xzf /tmp/orca.tar.gz --strip-components=1 -C /opt/orca \
    && rm /tmp/orca.tar.gz

COPY cli-tools.lock.json install-cli-tools.sh /tmp/orca-tools/
RUN sh /tmp/orca-tools/install-cli-tools.sh "$TARGETARCH" /tmp/orca-tools/cli-tools.lock.json /opt/orca-cli-bin

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
    bubblewrap ca-certificates git jq libstdc++6 openssh-client procps ripgrep \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 10001 orca \
    && useradd --uid 10001 --gid 10001 --create-home --shell /bin/bash orca \
    && install -d -o orca -g orca /home/orca/projects /home/orca/.local/bin /home/orca/.config
COPY --from=download /opt/orca /opt/orca
COPY --from=download /opt/orca-cli-bin/ /usr/local/bin/
COPY cli-tools.lock.json /usr/local/share/orca-cli-tools.lock.json
COPY --chmod=0755 register-projects.sh /usr/local/bin/orca-register-projects
COPY --chmod=0755 preflight.sh /usr/local/bin/orca-preflight
COPY --chmod=0755 provider-login.sh /usr/local/bin/orca-provider-login
COPY --chmod=0755 boot.sh /usr/local/bin/orca-boot
COPY --chmod=0755 check-workspace-dependencies.sh /usr/local/bin/orca-check-workspace-dependencies
ENV ORCA_CLI_COMMAND=/opt/orca/bin/orca-ide \
    PATH=/home/orca/.local/bin:/opt/orca/bin:/usr/local/bin:/usr/bin:/bin \
    HOME=/home/orca \
    DISABLE_AUTOUPDATER=1 \
    GH_NO_UPDATE_NOTIFIER=1 \
    GLAB_CHECK_UPDATE=false
USER orca
WORKDIR /home/orca
RUN set -eu; \
    for tool in codex claude gh glab; do \
      version=$(jq -er --arg tool "$tool" '.[$tool].version' /usr/local/share/orca-cli-tools.lock.json); \
      "$tool" --version | grep -F "$version"; \
    done
ENTRYPOINT ["/usr/local/bin/orca-boot"]
CMD ["serve", "--bind", "127.0.0.1", "--port", "6768", "--no-pairing", "--json"]
