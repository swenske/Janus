# syntax=docker/dockerfile:1.27@sha256:4edf897a3ffa55b89f906fc8cc78afdb3f1834cc9c7083565e611a8a7d5fe99e
#
# Builds dashboardd (dashboard/backend) into a minimal runtime image -
# same multi-stage/FROM-scratch-export pattern as ../kernel/Dockerfile
# and ../selinux/Dockerfile, except this image actually runs (a service,
# not a build artifact to extract). The frontend SPA (dashboard/frontend)
# is *not* built here - its output is already committed to dashboard/
# backend/static (see that tree's own README for why, the same reasoning
# gen/janus/v1beta1 is committed), so a plain `go build` here embeds
# exactly what a real deploy expects without needing a Node.js toolchain
# in this image's own build stage.
#
# Node gRPC calls never use the system trust store - each is verified
# against that node's own CA cert from the registry (see dashboard/
# backend/internal/nodeproxy's package doc comment). The CA bundle below
# is for the one public-internet call dashboardd makes: GitHub's release
# API (nodeproxy/release.go, "Latest release" detection), which failed
# with "x509: certificate signed by unknown authority" on the real
# deployed container while this image shipped no bundle at all.
# CGO_ENABLED=0 keeps the binary static so a bare FROM scratch final
# stage can actually run it.
#
# The same image runs janus-controller-updater (dashboard/updater), the
# optional companion that updates the Controller from its page: its own
# entrypoint in the compose file (dashboard/README.md, "Updating the
# Controller"), with Docker Compose's static binary next to it - pinned in
# versions.mk, checked against its sha256 here.
FROM golang:1.27.5-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c AS compose
ARG TARGETARCH
ARG DOCKER_COMPOSE_VERSION
ARG DOCKER_COMPOSE_SHA256_AMD64
ARG DOCKER_COMPOSE_SHA256_ARM64
RUN set -eu; \
    test -n "$DOCKER_COMPOSE_VERSION" || { echo "DOCKER_COMPOSE_VERSION is unset - build with make dashboard-image (versions.mk)" >&2; exit 1; }; \
    case "${TARGETARCH:-amd64}" in \
      amd64) arch=x86_64; sum="$DOCKER_COMPOSE_SHA256_AMD64" ;; \
      arm64) arch=aarch64; sum="$DOCKER_COMPOSE_SHA256_ARM64" ;; \
      *) echo "no Docker Compose build for $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    curl -fsSL --retry 6 --retry-delay 20 -o /docker-compose "https://github.com/docker/compose/releases/download/${DOCKER_COMPOSE_VERSION}/docker-compose-linux-${arch}"; \
    echo "${sum}  /docker-compose" | sha256sum -c -; \
    chmod 0755 /docker-compose

FROM golang:1.27.5-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY gen/ gen/
COPY internal/ internal/
COPY dashboard/backend/ dashboard/backend/
COPY dashboard/updater/ dashboard/updater/
COPY cmd/janus-acme/ cmd/janus-acme/
# The repository's root package, imported by the AI assistant's knowledge
# (dashboard/backend/internal/ai/knowledge): its Go files and what they
# embed - the published docs, variants.mk. Its go:embed lines and these
# stay equal (TestControllerImageHasTheRootPackage).
COPY docs.go variants.go variants.mk SECURITY.md ./
COPY site/docs/structure.yaml site/docs/
COPY docs/*.md docs/
COPY docs/guide/ docs/guide/
COPY docs/internals/ docs/internals/
COPY docs/contributing/ docs/contributing/
COPY docs/private-cloud/ docs/private-cloud/
COPY dashboard/README.md dashboard/
COPY local-dev/README.md local-dev/
COPY image/disk/README.md image/disk/
COPY image/iso/README.md image/iso/
COPY image/pxe/README.md image/pxe/
# The Controller's version (make dashboard-image passes git describe's).
ARG VERSION=dev
# The modules and the build cache are kept by the Docker host between
# builds: every source change downloaded all the modules again, and a
# download that stalled held the Controller's self-update test 40 minutes
# on a CI runner (v2026.10.14 and -3's runs: one TCP connection to the
# module proxy that never moved). go.sum still checks every module.
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/dashboardd ./dashboard/backend && \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/janus-controller-updater ./dashboard/updater && \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/janus-acme ./cmd/janus-acme && \
    mkdir /out/data

FROM scratch AS export
COPY --from=build /out/dashboardd /dashboardd
COPY --from=build /out/janus-controller-updater /janus-controller-updater
# The ACME client the Controller orders its nodes' certificates with -
# the nodes' own (docs/guide/letsencrypt-controller.md).
COPY --from=build /out/janus-acme /janus-acme
COPY --from=compose /docker-compose /usr/local/bin/docker-compose
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
# /data is the persistent volume (node registry + this dashboard's own
# TLS identity - see dashboard/backend/main.go's own -data-dir default)
# - declared here so a bare `docker run` without an explicit -v still
# gets an anonymous volume rather than writing into the container's own
# throwaway layer. Owned by the user below: a new named volume takes
# the directory's owner; an existing one is given to it by the updater
# (dashboard/updater, ownData) or by hand (dashboard/README.md, "Who
# the Controller runs as").
COPY --from=build --chown=65532:65532 /out/data /data
VOLUME /data
# Where the documented compose.yaml mounts the master key's own volume: a
# new one takes this directory's owner too - root's otherwise, and the
# Controller couldn't create its key ("permission denied") at the first
# start of a new installation.
COPY --from=build --chown=65532:65532 /out/data /secrets
# :8080 - the main port, HTTPS-only (the page, the API, every node's
# page under /nodes/<id>/ - behind the accounts, see internal/auth).
# :8443 - node self-registration (see internal/pending and
# register.go), one endpoint shared by every registering node. The
# container runs with --network host - see dashboard/README.md for the
# full run command (and why: it gives dashboardd's own TLS identity a
# real, directly-reachable SAN with zero extra configuration, see
# -advertise-address's own doc comment).
EXPOSE 8080 8443
# Not root: with --network host, root in this container would hold the
# host's network. The updater, from the same image, needs root for the
# Docker socket: its Compose service says `user: "0:0"`. A port below
# 1024 (-addr :443) needs the host's net.ipv4.ip_unprivileged_port_start
# lowered - a capability wouldn't reach an unprivileged user here.
USER 65532:65532
ENTRYPOINT ["/dashboardd"]

# What the image was built from: a publishing run that finds its version
# already on Docker Hub keeps it only when it's the same commit's
# (image-build.yml, #433). Last, so a new commit rebuilds no layer for it.
ARG VERSION=dev
ARG COMMIT=unknown
LABEL org.opencontainers.image.version="${VERSION}" org.opencontainers.image.revision="${COMMIT}"
