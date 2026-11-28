FROM debian:bookworm-slim AS download
ARG TARGETARCH
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl \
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
    tar -xzf /tmp/orca.tar.gz --strip-components=1 -C /opt/orca

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates git jq libstdc++6 openssh-client procps \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 10001 orca \
    && useradd --uid 10001 --gid 10001 --create-home --shell /bin/bash orca \
    && install -d -o orca -g orca /home/orca/projects /home/orca/.local/bin /home/orca/.config
COPY --from=download /opt/orca /opt/orca
COPY --chmod=0755 register-projects.sh /usr/local/bin/orca-register-projects
ENV ORCA_CLI_COMMAND=/opt/orca/bin/orca-ide \
    PATH=/home/orca/.local/bin:/opt/orca/bin:/usr/local/bin:/usr/bin:/bin \
    HOME=/home/orca
USER orca
WORKDIR /home/orca
ENTRYPOINT ["/opt/orca/bin/orca-ide"]
CMD ["serve", "--bind", "127.0.0.1", "--port", "6768", "--no-pairing", "--json"]
