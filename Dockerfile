# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
#
# OBIE container image (ADR 0017): static obied and obiectl on
# distroless/static, running as the unprivileged user nonroot (65532).
#
#   docker build -t obie .
#   docker run -d --name obie -v obie-state:/var/lib/obie -p 4001:4001 -p 4001:4001/udp obie
#   docker exec obie obiectl status
#
# The image runs with packaging/docker/obie.yaml; mount your own
# configuration over /etc/obie/obie.yaml. It uses the dryrun backend: the
# nftables backend needs the host's network namespace and CAP_NET_ADMIN
# (--network host --cap-add NET_ADMIN), which the systemd unit is the
# better fit for.
#
# The stage lab-init is the key and configuration generator of the
# compose lab in packaging/compose, sandbox-init that of the sandbox in
# packaging/sandbox (and its console forwarders); the last stage is the
# image.
#
# Every base image is pinned by digest (ADR 0052): what is signed is built
# from exactly these. `docker buildx imagetools inspect <image>:<tag>` shows
# the current digest when one has to move, such as after a finding of the
# vulnerability watch.

FROM --platform=$BUILDPLATFORM golang:1.26.12@sha256:32e4116251cf38ec753a68834050bf4c973d3fd6678ffc02a0d932d1bcd4b0f3 AS build
ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd cmd
COPY internal internal
COPY pkg pkg
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    for cmd in obied obiectl; do \
        CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
            -ldflags "-s -w -buildid= -X github.com/MNCloudwerksTechnology/obie/internal/version.Version=$VERSION" \
            -o /out/$cmd ./cmd/$cmd || exit 1; \
    done
# The directories obied needs, owned by nonroot: the state directory must
# not be writable by group or others.
RUN install -d -m 0700 /rootfs/var/lib/obie && install -d -m 0750 /rootfs/run/obie

FROM busybox:1.37@sha256:5b0da975d434fb4475a57a353c505122dffbe8b066b7414a3a4391e20bc41028 AS lab-init
COPY --from=build /out/obied /usr/local/bin/obied
COPY packaging/compose/lab-init.sh /usr/local/bin/lab-init
ENTRYPOINT ["/bin/sh", "/usr/local/bin/lab-init"]

FROM busybox:1.37@sha256:5b0da975d434fb4475a57a353c505122dffbe8b066b7414a3a4391e20bc41028 AS sandbox-init
COPY --from=build /out/obied /usr/local/bin/obied
COPY packaging/sandbox/sandbox-init.sh /usr/local/bin/sandbox-init
ENTRYPOINT ["/bin/sh", "/usr/local/bin/sandbox-init"]

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG VERSION=dev
LABEL org.opencontainers.image.title="OBIE" \
      org.opencontainers.image.description="Open Ban Intelligence Exchange node (obied, obiectl)" \
      org.opencontainers.image.source="https://github.com/MNCloudwerksTechnology/OBIE-Open-Ban-Intelligence-Exchange" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.version="$VERSION"
COPY --from=build /out/obied /out/obiectl /usr/local/bin/
COPY --from=build --chown=65532:65532 --chmod=0700 /rootfs/var/lib/obie /var/lib/obie
COPY --from=build --chown=65532:65532 --chmod=0750 /rootfs/run/obie /run/obie
COPY packaging/docker/obie.yaml /etc/obie/obie.yaml
USER 65532:65532
VOLUME ["/var/lib/obie"]
# libp2p mesh (TCP and QUIC), metrics and health.
EXPOSE 4001/tcp 4001/udp 9464/tcp
HEALTHCHECK --interval=10s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/usr/local/bin/obiectl", "--timeout", "4s", "status"]
ENTRYPOINT ["/usr/local/bin/obied"]
CMD ["--config", "/etc/obie/obie.yaml"]
