ARG TOOLCHAIN
FROM ${TOOLCHAIN}
ENV GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOWORK=off CGO_ENABLED=0 GOMAXPROCS=2 GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
# Use the native toolchain target and defaults even if the base image cross-compiles.
ENV GOOS="" GOARCH="" GOFLAGS="" \
    GO386="" GOAMD64="" GOARM="" GOARM64="" GOMIPS="" GOMIPS64="" \
    GOPPC64="" GORISCV64="" GOWASM="" GOEXPERIMENT=""
# Compile the trusted entry point separately from the module under review.
COPY task.go /opt/check/internal/goverify/
COPY driver.go oracle.go /opt/check/
RUN cd /opt/check && go mod init github.com/RainLib/open-review-platform && go build -trimpath -o /verify-go .
ENV GOFLAGS="-mod=vendor -buildvcs=false"
COPY base /opt/base
ARG PACKAGE
RUN set -eu; cd /opt/base; chmod -R a+rX .; export GOCACHE=/opt/cache; \
    go build -trimpath -o /opt/control "$PACKAGE"; \
    go test -c -o /dev/null "$PACKAGE"; chmod -R a+rX /opt/cache
COPY modules /opt/modules
RUN chmod -R a+rX /opt/modules
COPY task.json /opt/task.json
RUN chmod 0444 /opt/task.json && chmod 0555 /verify-go /opt/control
ENTRYPOINT ["/verify-go"]
