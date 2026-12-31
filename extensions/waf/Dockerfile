# syntax=docker/dockerfile:1.27@sha256:4edf897a3ffa55b89f906fc8cc78afdb3f1834cc9c7083565e611a8a7d5fe99e
#
# Optional extension: the web application firewall - coraza-spoa, the
# Coraza engine and the OWASP Core Rule Set it carries, as one static
# binary HAProxy reaches through its SPOE filter. Built from source with
# this tree's Go, like node_exporter (versions.mk): go mod download
# fetches the module and its dependencies through proxy.golang.org and
# checks them against Go's checksum database; the module's zip is also
# checked against the sha256 pinned in versions.mk.
#
# -tags no_fs_access is Coraza's own for a target without a filesystem to
# write to: the engine then keeps request bodies in memory and writes no
# file - on a node it reads one configuration and logs to its output,
# nothing else. Its symbol table stays - govulncheck reads what a binary
# reaches from it - and its DWARF debug information goes (-w).
#
# rule-ids lists the numbers of the rules the engine is built with - the
# Core Rule Set's files, its setup, the engine's recommended settings, as
# the engine's configuration includes them (internal/waf render.go) -,
# commented-out ones left out: the node warns of a number in a policy's
# exclude that names none of them.
#
# The export stage is the extension's file tree; hack/extpack adds its
# manifest and packs it.

ARG CORAZA_SPOA_VERSION
ARG CORAZA_SPOA_SHA256
ARG ARCH

FROM golang:1.27.5-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c AS build
ARG CORAZA_SPOA_VERSION
ARG CORAZA_SPOA_SHA256
ARG ARCH
ENV GOTOOLCHAIN=local CGO_ENABLED=0
RUN test -n "${CORAZA_SPOA_SHA256}" \
    && module=github.com/corazawaf/coraza-spoa v="v${CORAZA_SPOA_VERSION}" \
    && go mod download "$module@$v" \
    && echo "${CORAZA_SPOA_SHA256}  $(go env GOMODCACHE)/cache/download/$module/@v/$v.zip" | sha256sum -c - \
    && cd "$(go env GOMODCACHE)/$module@$v" \
    && GOARCH="${ARCH}" go build -trimpath -tags no_fs_access -o /out/usr/local/sbin/coraza-spoa \
       -ldflags "-w -X main.version=$v" . \
    && install -D -m 0644 LICENSE /out/usr/share/licenses/waf/LICENSE \
    && crs="$(go list -m -f '{{.Dir}}' github.com/corazawaf/coraza-coreruleset/crs/v4)" \
    && own="$(go list -m -f '{{.Dir}}' github.com/corazawaf/coraza-coreruleset/coraza/v3)" \
    && mkdir -p /out/usr/lib/janus/waf \
    && cat "$crs"/rules/@owasp_crs/*.conf "$crs"/rules/@crs-setup.conf.example "$own"/files/@coraza.conf-recommended \
       | grep -v '^[[:space:]]*#' | grep -oE "\bid:'?[0-9]+" | tr -dc '0-9\n' | sort -un > /out/usr/lib/janus/waf/rule-ids \
    && test "$(wc -l < /out/usr/lib/janus/waf/rule-ids)" -gt 300 \
    && grep -qx 942100 /out/usr/lib/janus/waf/rule-ids && grep -qx 949110 /out/usr/lib/janus/waf/rule-ids

FROM scratch AS export
COPY --from=build /out/ /
