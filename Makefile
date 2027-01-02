include versions.mk
include variants.mk

# Every recipe runs with umask 022, whatever the builder's (hack/make-shell).
SHELL := $(CURDIR)/hack/make-shell

# The HAProxy branch and kernel track of the image being built: what a
# SCHEMATIC given on the command line picks, else the defaults
# (variants.mk). Set them by hand only for targets that build that one
# component (haproxy-build, kernel-build, kernel-menuconfig,
# local-dev-image): an image's content must match its schematic.
ifeq ($(origin HAPROXY_BRANCH),undefined)
HAPROXY_BRANCH := $(if $(SCHEMATIC),$(shell go run ./hack/extpack variant -schematic $(SCHEMATIC) haproxy),$(firstword $(HAPROXY_BRANCHES)))
endif
ifeq ($(origin KERNEL_TRACK),undefined)
KERNEL_TRACK := $(if $(SCHEMATIC),$(shell go run ./hack/extpack variant -schematic $(SCHEMATIC) kernel),$(KERNEL_DEFAULT_TRACK))
# The console the schematic's images get (image/uki/assemble.sh): serial
# (tty0 + ttyS0, the default) or screen (tty0 alone).
export UKI_CONSOLE_CHOICE := $(if $(SCHEMATIC),$(shell go run ./hack/extpack variant -schematic $(SCHEMATIC) console),serial)
endif
# Whether the schematic's images mitigate the CPU's vulnerabilities
# (image/uki/assemble.sh): on (the default) or off (mitigations=off) -
# whatever KERNEL_TRACK says.
export UKI_CPU_MITIGATIONS := $(if $(SCHEMATIC),$(shell go run ./hack/extpack variant -schematic $(SCHEMATIC) cpu-mitigations),on)
HAPROXY_PIN    := HAPROXY_$(subst .,_,$(HAPROXY_BRANCH))
HAPROXY_VERSION := $($(HAPROXY_PIN)_VERSION)
HAPROXY_SHA256  := $($(HAPROXY_PIN)_SHA256)
KERNEL_PIN     := KERNEL_$(shell echo '$(KERNEL_TRACK)' | tr a-z A-Z)
KERNEL_VERSION := $($(KERNEL_PIN)_VERSION)
KERNEL_SHA256  := $($(KERNEL_PIN)_SHA256)
# arm64 images only come with the default variants.
KERNEL_ARM64_PIN  := KERNEL_$(shell echo '$(KERNEL_DEFAULT_TRACK)' | tr a-z A-Z)
HAPROXY_ARM64_PIN := HAPROXY_$(subst .,_,$(firstword $(HAPROXY_BRANCHES)))

# $(call suspended,TARGET) is TARGET when variants.mk's SUSPENDED_TARGETS
# lists it (vmware, baremetal, raspberry-pi), else empty. A suspended
# target's recipes stay and build by hand; what builds or tests images
# automatically (release-images, schematic-inputs, image-build.yml
# through hack/target-suspended.sh) leaves it out.
suspended = $(filter $(1),$(SUSPENDED_TARGETS))

MODULE  := github.com/swenske/Janus
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

# keep: $(1) was just written as $(1).new - keep the old file when the
# bytes are the same, so its modification time says when its content
# last changed (hack/fresh.sh skips what hasn't).
keep = if cmp -s $(1).new $(1); then rm -f $(1).new; else mv -f $(1).new $(1); fi

BIN_DIR   := bin
BINARIES  := janusd janusctl
BUILD_DIR := build

GEN_DIR := gen

.PHONY: all build test vet lint proto clean rootfs-fit-test kernel-menuconfig janusctl-deb janusctl-deb-test apt-publish-test \
	shutdown-bin extensions-amd64 extensions-arm64 extension-qemu-guest-agent-amd64 extension-nftables-amd64 extension-nftables-arm64 extension-keepalived-amd64 extension-keepalived-arm64 extension-bird-amd64 extension-bird-arm64 schematic-catalog schematic-inputs site-frontend-build site-build docs-build docs-site docs-dev docs-index docs-examples examples-check examples-test browser-image docs-smoke docs-og docs-screenshots docs-screenshots-check ui-preview qemu-metrics-test qemu-console-flood-test qemu-logvol-test qemu-logforward-test qemu-logforward-nologs-test qemu-logforward-es-test qemu-logforward-fleet-test qemu-sysctl-test qemu-hotplug-test qemu-powerbutton-test qemu-firewall-test qemu-security-test qemu-security-share-test qemu-security-lists-test qemu-security-countries-test qemu-security-cluster-test qemu-waf-test qemu-vrrp-test qemu-vrrp-ipv6-test qemu-bgp-test qemu-baremetal-test qemu-extensions-test pebble versitygw qemu-acme-test qemu-cluster-acme-test qemu-cluster-acme-ordered-test qemu-acme-proxy-test qemu-acme-relay-test qemu-acme-ordered-test qemu-consul-test qemu-consul-controller-test \
	kernel-build kernel-builds kernel-config-refresh rpi4-kernel-config-refresh selinux-classes init initramfs qemu-boot-test haproxy-build haproxy-builds \
	daemon-static initramfs-full qemu-network-test rootfs-build \
	qemu-verity-boot-test state-image qemu-state-persist-test \
	disk-image qemu-ab-boot-test uki-image qemu-uefi-boot-test \
	qemu-uefi-ab-boot-test qemu-lifecycle-rollback-test qemu-secureboot-test \
	qemu-lifecycle-upgrade-test qemu-lifecycle-upgrade-health-test qemu-lifecycle-upgrade-variant-test qemu-lifecycle-upgrade-from-release-test qemu-lifecycle-upgrade-from-oldest-test controller-update-from-release-test controller-update-from-oldest-test release-bundle release-images release-image-files qemu-orchestrator-test \
	qemu-lifecycle-upgrade-url-test qemu-lifecycle-slots-test qemu-lifecycle-upgrade-relay-test qemu-lifecycle-upgrade-https-test qemu-probe-test qemu-packet-capture-test qemu-system-api-test qemu-fleet-trust-test qemu-fleetctl-test qemu-pairing-test qemu-rescue-test qemu-cluster-test qemu-state-migrate-test qemu-controller-cluster-test qemu-clusterctl-test qemu-cluster-upgrade-test qemu-cluster-upgrade-bgp-test qemu-cluster-handoff-test qemu-controller-cluster-upgrade-test qemu-self-register-fleet-test qemu-self-register-enroll-test qemu-self-register-legacy-test qemu-network-config-test qemu-dhcp-test \
	lifecycle-install-test qemu-hardening-test selinux-policy qemu-selinux-test \
	proxmox-image qemu-system-info-test qemu-cpu-features-test qemu-cpu-mitigations-test dashboard-frontend-build dashboard-build dashboard-bin \
	qemu-dashboard-test controller-standby-test dashboard-image controller-self-update-test controller-libvirt-test controller-secureboot-test controller-sso-test terraform-provider-build terraform-provider-dist terraform-provider-dist-test terraform-provider-test routeros-hook-test local-dev-image ca-certificates seed-controller-test \
	nocloud-seed-test kvm-image vmware-image iso-image qemu-iso-boot-test \
	qemu-iso-install-test iso-image-with-bundle qemu-pxe-fetch-test \
	rpi4-kernel-build rpi4-init rpi4-initramfs qemu-raspi4-boot-test \
	rpi4-daemon-static musl-toolchain-arm64 rpi4-haproxy-build rpi4-initramfs-full \
	qemu-raspi4-daemon-test qemu-arm64-network-test rpi4-rootfs-build \
	systemd-stub rpi4-uki-image qemu-arm64-uefi-boot-test \
	pi4-firmware pi5-firmware pi4-sdcard-image pi5-sdcard-image \
	pi4-sdcard-image-test pi5-sdcard-image-test kernel-built-files \
	upstream-check upstream-bump upstream-security-notes upstream-sbom ai-knowledge

all: build

build:
	mkdir -p $(BIN_DIR)
	for b in $(BINARIES); do \
		go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$$b ./cmd/$$b ; \
	done

# janusctl's Debian packages, amd64 and arm64, in build/deb - what a
# release publishes on apt.sw-servers.net (see hack/janusctl-deb.sh).
janusctl-deb:
	for a in amd64 arm64; do ./hack/janusctl-deb.sh $(VERSION) $$a $(BUILD_DIR)/deb; done

# Installs the amd64 package in Debian and Ubuntu containers and runs it.
janusctl-deb-test: janusctl-deb
	./hack/janusctl-deb-test.sh $(VERSION) $(BUILD_DIR)/deb

# The apt server's publishing scripts (packaging/apt) with aptly in a
# container: stable, testing (pre-releases) and a promotion.
apt-publish-test:
	./hack/apt-publish-test.sh

test:
	go test ./...

vet:
	go vet ./...

lint:
	golangci-lint run ./...

# Regenerates gen/janus/ (v1beta1, and the frozen v1alpha1 nodes still
# serve) from api/proto/**.proto. Requires buf
# and the protoc-gen-go/protoc-gen-go-grpc plugins on PATH (`go install
# google.golang.org/protobuf/cmd/protoc-gen-go@latest` and
# `google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest`, plus
# `github.com/bufbuild/buf/cmd/buf@latest`). CI's lint job checks the
# generated tree isn't stale (`make proto && git diff --exit-code -- gen`),
# same pattern as gotochanger's `make guide` drift check.
proto:
	buf lint
	buf generate

clean:
	rm -rf $(BIN_DIR)

# Opens an interactive `make menuconfig` inside a throwaway container built
# from kernel/Dockerfile's "config" stage, seeded from the currently
# committed kernel/configs/janus_<track>_defconfig (KERNEL_TRACK, the
# default track's otherwise), and writes the result back - its
# hand-written header kept (kernel/save-config.sh) - to be reviewed with
# `git diff` and committed. A change made to one track is made to the
# other too: go test ./hack/kconfig holds them together.
kernel-menuconfig:
	docker build --target config -t janus-kernel-config \
		--build-arg KERNEL_VERSION=$(KERNEL_VERSION) \
		--build-arg KERNEL_SHA256=$(KERNEL_SHA256) \
		--build-arg DEFCONFIG=janus_$(KERNEL_TRACK)_defconfig kernel
	mkdir -p $(BUILD_DIR)/kernel-config
	docker run --rm -it \
		-v "$(CURDIR)/$(BUILD_DIR)/kernel-config:/out" \
		janus-kernel-config \
		sh -c 'make menuconfig && cp .config /out/config'
	./kernel/save-config.sh $(BUILD_DIR)/kernel-config/config kernel/configs/janus_$(KERNEL_TRACK)_defconfig
	@echo "Updated kernel/configs/janus_$(KERNEL_TRACK)_defconfig - review with 'git diff' and commit."

# The track's configuration as kbuild resolves it for the pinned version,
# without a question: what a version bump - above all one that moves the
# track to a new branch - needs (new symbols get their defaults: review
# the diff). image-build.yml fails when a committed config isn't that.
kernel-config-refresh: kernel-build
	./kernel/save-config.sh $(BUILD_DIR)/kernel-$(KERNEL_TRACK)/config kernel/configs/janus_$(KERNEL_TRACK)_defconfig
	@echo "Refreshed kernel/configs/janus_$(KERNEL_TRACK)_defconfig - review with 'git diff' and commit."

# Builds bzImage from kernel/configs/janus_<track>_defconfig via kernel/
# Dockerfile's "export" stage (needs Docker Buildx - `docker buildx
# version` to check): kernel-build-<track> into build/kernel-<track>/
# (bzImage, built-files.txt, config - not in .PHONY: GNU make skips
# pattern rules for phony targets), kernel-build copies KERNEL_TRACK's to
# build/bzImage, what the images and the tests take.
kernel-build-%:
	mkdir -p $(BUILD_DIR)/kernel-$*
	docker build --target export \
		--build-arg KERNEL_VERSION=$(KERNEL_$(shell echo '$*' | tr a-z A-Z)_VERSION) \
		--build-arg KERNEL_SHA256=$(KERNEL_$(shell echo '$*' | tr a-z A-Z)_SHA256) \
		--build-arg DEFCONFIG=janus_$*_defconfig \
		-o $(BUILD_DIR)/kernel-$* kernel

kernel-build: kernel-build-$(KERNEL_TRACK)
	cp $(BUILD_DIR)/kernel-$(KERNEL_TRACK)/bzImage $(BUILD_DIR)/bzImage.new && $(call keep,$(BUILD_DIR)/bzImage)
	cp $(BUILD_DIR)/kernel-$(KERNEL_TRACK)/built-files.txt $(BUILD_DIR)/built-files.txt

kernel-builds: $(addprefix kernel-build-,$(KERNEL_TRACKS))

# The files each kernel build reads (kernel/Dockerfile exports the list),
# for hack/upstream to keep only the kernel CVEs that apply to Janus: one
# list per track and architecture (arm64: the default track only - and
# none while raspberry-pi is suspended: the arm64 list stays as it is
# until the suspension is lifted). Regenerate whenever a config changes
# - image-build.yml fails when they no longer match the build.
# kernel-built-files-<track> does one track.
kernel-built-files-%: kernel-build-%
	cp $(BUILD_DIR)/kernel-$*/built-files.txt kernel/built-files-$*-amd64.txt
	$(if $(filter $*,$(KERNEL_DEFAULT_TRACK)),$(if $(call suspended,raspberry-pi),@echo "kernel/built-files-$*-arm64.txt kept: raspberry-pi is suspended (variants.mk)",$(MAKE) rpi4-kernel-build && cp $(BUILD_DIR)/rpi4/built-files.txt kernel/built-files-$*-arm64.txt))

kernel-built-files: $(addprefix kernel-built-files-,$(KERNEL_TRACKS))

# selinux/classes.conf's classes, permissions and initial SIDs: what the
# newest kernel track compiles in (scripts/selinux/mdp) - a policy that
# defines a class an older kernel lacks is fine, the other way round the
# kernel allows what the policy doesn't know without a word. Keeps the
# file's header and its reviewed policy capabilities (selinux/classes.sh
# says which mdp emitted that it doesn't keep).
SELINUX_CLASSES_TRACK := $(firstword $(filter stable,$(KERNEL_TRACKS)) $(KERNEL_DEFAULT_TRACK))
selinux-classes:
	mkdir -p $(BUILD_DIR)/selinux-classes
	docker build --target selinux-classes \
		--build-arg KERNEL_VERSION=$(KERNEL_$(shell echo '$(SELINUX_CLASSES_TRACK)' | tr a-z A-Z)_VERSION) \
		--build-arg KERNEL_SHA256=$(KERNEL_$(shell echo '$(SELINUX_CLASSES_TRACK)' | tr a-z A-Z)_SHA256) \
		--build-arg DEFCONFIG=janus_$(SELINUX_CLASSES_TRACK)_defconfig \
		-o $(BUILD_DIR)/selinux-classes kernel
	./selinux/classes.sh $(BUILD_DIR)/selinux-classes/classes.conf selinux/classes.conf \
		"$(KERNEL_$(shell echo '$(SELINUX_CLASSES_TRACK)' | tr a-z A-Z)_VERSION)"

# Following upstreams (docs/upstreams.md, hack/upstream): what's new and
# what's vulnerable in every component versions.mk pins; a checked bump
# (C=haproxy, V= optional); a draft of RELEASE's notes' 🔒 section - what
# it fixes since FROM, the previous release, and with EXTENSIONS=build/
# extensions (after make extensions-amd64) what rebuilt Go binaries fix
# (image-build.yml generates the release's security.json the same way);
# the SBOM.
upstream-check:
	go run ./hack/upstream check

upstream-bump:
	go run ./hack/upstream bump $(C) $(V)
	$(if $(filter haproxy%,$(C)),$(MAKE) ai-knowledge)

# The AI assistant's HAProxy manuals (dashboard/backend/internal/ai/
# knowledge/data): each branch's at its versions.mk pin, downloaded and
# sha256-checked only when the pin changed (TestHAProxyDataMatchesPins).
# The Janus pages need nothing: the Controller embeds the docs (docs.go).
ai-knowledge:
	go run ./dashboard/backend/internal/ai/knowledge/generate

upstream-security-notes:
	mkdir -p $(BUILD_DIR)
	go run ./hack/upstream security-notes -from $(FROM) -version $(RELEASE) \
		$(if $(EXTENSIONS),-extensions $(EXTENSIONS)) -json $(BUILD_DIR)/security.json

upstream-sbom:
	mkdir -p $(BUILD_DIR)
	go run ./hack/upstream sbom -version $(VERSION) -out $(BUILD_DIR)/sbom.cdx.json

# Builds the Phase 1 PID 1 (rootfs/init) as a static binary - CGO must stay
# disabled since the target has no libc.
init:
	mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" \
		-o $(BUILD_DIR)/init.new ./rootfs/init && $(call keep,$(BUILD_DIR)/init)

# /sbin/shutdown: signals PID 1 for a clean power-off or reboot (what the
# QEMU guest agent runs) - see rootfs/shutdown.
shutdown-bin:
	mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" \
		-o $(BUILD_DIR)/shutdown.new ./rootfs/shutdown && $(call keep,$(BUILD_DIR)/shutdown)

# --- Optional extensions (extensions/<name>/, docs/image-factory.md) ---
# Each builds its file tree with its Dockerfile, then hack/extpack packs it
# with its manifest into build/extensions/extension-<name>-<arch>.tar.
EXT_DIR := $(BUILD_DIR)/extensions

extension-prometheus-node-exporter-%:
	rm -rf $(EXT_DIR)/tree-prometheus-node-exporter-$*
	docker build --target export --build-arg ARCH=$* \
		--build-arg NODE_EXPORTER_VERSION=$(NODE_EXPORTER_VERSION) \
		--build-arg NODE_EXPORTER_SHA256=$(NODE_EXPORTER_SHA256) \
		-o $(EXT_DIR)/tree-prometheus-node-exporter-$* extensions/prometheus-node-exporter
	go run ./hack/extpack pack -name prometheus-node-exporter -arch $* -version $(NODE_EXPORTER_VERSION) \
		-tree $(EXT_DIR)/tree-prometheus-node-exporter-$* -out $(EXT_DIR)/extension-prometheus-node-exporter-$*.tar

# The waf extension: coraza-spoa, built from source like node_exporter.
extension-waf-%:
	rm -rf $(EXT_DIR)/tree-waf-$*
	docker build --target export --build-arg ARCH=$* \
		--build-arg CORAZA_SPOA_VERSION=$(CORAZA_SPOA_VERSION) \
		--build-arg CORAZA_SPOA_SHA256=$(CORAZA_SPOA_SHA256) \
		-o $(EXT_DIR)/tree-waf-$* extensions/waf
	go run ./hack/extpack pack -name waf -arch $* -version $(CORAZA_SPOA_VERSION) \
		-tree $(EXT_DIR)/tree-waf-$* -out $(EXT_DIR)/extension-waf-$*.tar

extension-qemu-guest-agent-amd64:
	rm -rf $(EXT_DIR)/tree-qemu-guest-agent-amd64
	docker build --target export --build-arg QEMU_VERSION=$(QEMU_VERSION) \
		--build-arg QEMU_SHA256=$(QEMU_SHA256) \
		-o $(EXT_DIR)/tree-qemu-guest-agent-amd64 extensions/qemu-guest-agent
	go run ./hack/extpack pack -name qemu-guest-agent -arch amd64 -version $(QEMU_VERSION) \
		-tree $(EXT_DIR)/tree-qemu-guest-agent-amd64 -out $(EXT_DIR)/extension-qemu-guest-agent-amd64.tar

NFTABLES_BUILD_ARGS = --build-arg LIBMNL_VERSION=$(LIBMNL_VERSION) --build-arg LIBMNL_SHA256=$(LIBMNL_SHA256) \
	--build-arg LIBNFTNL_VERSION=$(LIBNFTNL_VERSION) --build-arg LIBNFTNL_SHA256=$(LIBNFTNL_SHA256) \
	--build-arg NFTABLES_VERSION=$(NFTABLES_VERSION) --build-arg NFTABLES_SHA256=$(NFTABLES_SHA256) \
	--build-arg JANSSON_VERSION=$(JANSSON_VERSION) --build-arg JANSSON_SHA256=$(JANSSON_SHA256)

extension-nftables-amd64:
	rm -rf $(EXT_DIR)/tree-nftables-amd64
	docker build --target export $(NFTABLES_BUILD_ARGS) -o $(EXT_DIR)/tree-nftables-amd64 extensions/nftables
	go run ./hack/extpack pack -name nftables -arch amd64 -version $(NFTABLES_VERSION) \
		-tree $(EXT_DIR)/tree-nftables-amd64 -out $(EXT_DIR)/extension-nftables-amd64.tar

extension-nftables-arm64: musl-toolchain-arm64
	rm -rf $(EXT_DIR)/tree-nftables-arm64
	docker build --target export-arm64 $(NFTABLES_BUILD_ARGS) \
		--build-context musltoolchain=$(BUILD_DIR)/musl-toolchain-arm64 \
		-o $(EXT_DIR)/tree-nftables-arm64 extensions/nftables
	go run ./hack/extpack pack -name nftables -arch arm64 -version $(NFTABLES_VERSION) \
		-tree $(EXT_DIR)/tree-nftables-arm64 -out $(EXT_DIR)/extension-nftables-arm64.tar

KEEPALIVED_BUILD_ARGS = --build-arg KEEPALIVED_VERSION=$(KEEPALIVED_VERSION) --build-arg KEEPALIVED_SHA256=$(KEEPALIVED_SHA256)

extension-keepalived-amd64:
	rm -rf $(EXT_DIR)/tree-keepalived-amd64
	docker build --target export $(KEEPALIVED_BUILD_ARGS) -o $(EXT_DIR)/tree-keepalived-amd64 extensions/keepalived
	go run ./hack/extpack pack -name keepalived -arch amd64 -version $(KEEPALIVED_VERSION) \
		-tree $(EXT_DIR)/tree-keepalived-amd64 -out $(EXT_DIR)/extension-keepalived-amd64.tar

extension-keepalived-arm64: musl-toolchain-arm64
	rm -rf $(EXT_DIR)/tree-keepalived-arm64
	docker build --target export-arm64 $(KEEPALIVED_BUILD_ARGS) \
		--build-context musltoolchain=$(BUILD_DIR)/musl-toolchain-arm64 \
		-o $(EXT_DIR)/tree-keepalived-arm64 extensions/keepalived
	go run ./hack/extpack pack -name keepalived -arch arm64 -version $(KEEPALIVED_VERSION) \
		-tree $(EXT_DIR)/tree-keepalived-arm64 -out $(EXT_DIR)/extension-keepalived-arm64.tar

BIRD_BUILD_ARGS = --build-arg BIRD_VERSION=$(BIRD_VERSION) --build-arg BIRD_SHA256=$(BIRD_SHA256)

extension-bird-amd64:
	rm -rf $(EXT_DIR)/tree-bird-amd64
	docker build --target export $(BIRD_BUILD_ARGS) -o $(EXT_DIR)/tree-bird-amd64 extensions/bird
	go run ./hack/extpack pack -name bird -arch amd64 -version $(BIRD_VERSION) \
		-tree $(EXT_DIR)/tree-bird-amd64 -out $(EXT_DIR)/extension-bird-amd64.tar

extension-bird-arm64: musl-toolchain-arm64
	rm -rf $(EXT_DIR)/tree-bird-arm64
	docker build --target export-arm64 $(BIRD_BUILD_ARGS) \
		--build-context musltoolchain=$(BUILD_DIR)/musl-toolchain-arm64 \
		-o $(EXT_DIR)/tree-bird-arm64 extensions/bird
	go run ./hack/extpack pack -name bird -arch arm64 -version $(BIRD_VERSION) \
		-tree $(EXT_DIR)/tree-bird-arm64 -out $(EXT_DIR)/extension-bird-arm64.tar

extension-consul-%:
	rm -rf $(EXT_DIR)/tree-consul-$*
	docker build --target export --build-arg ARCH=$* \
		--build-arg CONSUL_VERSION=$(CONSUL_VERSION) \
		--build-arg CONSUL_SHA256=$(CONSUL_SHA256_$*) \
		-o $(EXT_DIR)/tree-consul-$* extensions/consul
	go run ./hack/extpack pack -name consul -arch $* -version $(CONSUL_VERSION) \
		-tree $(EXT_DIR)/tree-consul-$* -out $(EXT_DIR)/extension-consul-$*.tar

# letsencrypt is this repository's own ACME client (cmd/janus-acme), built
# like janusd.
extension-letsencrypt-%:
	rm -rf $(EXT_DIR)/tree-letsencrypt-$*
	mkdir -p $(EXT_DIR)/tree-letsencrypt-$*/usr/local/sbin
	CGO_ENABLED=0 GOOS=linux GOARCH=$* go build -trimpath -ldflags "$(LDFLAGS)" \
		-o $(EXT_DIR)/tree-letsencrypt-$*/usr/local/sbin/janus-acme ./cmd/janus-acme
	go run ./hack/extpack pack -name letsencrypt -arch $* -version $(VERSION) \
		-tree $(EXT_DIR)/tree-letsencrypt-$* -out $(EXT_DIR)/extension-letsencrypt-$*.tar

# security is this repository's own too: the daemon (cmd/janus-guard) and
# the known probes it ships (extensions/security/rules).
extension-security-%:
	rm -rf $(EXT_DIR)/tree-security-$*
	mkdir -p $(EXT_DIR)/tree-security-$*/usr/local/sbin $(EXT_DIR)/tree-security-$*/usr/lib/janus/security
	CGO_ENABLED=0 GOOS=linux GOARCH=$* go build -trimpath -ldflags "$(LDFLAGS)" \
		-o $(EXT_DIR)/tree-security-$*/usr/local/sbin/janus-guard ./cmd/janus-guard
	cp extensions/security/rules/*.map $(EXT_DIR)/tree-security-$*/usr/lib/janus/security/
	go run ./hack/extpack pack -name security -arch $* -version $(VERSION) \
		-tree $(EXT_DIR)/tree-security-$* -out $(EXT_DIR)/extension-security-$*.tar

extensions-amd64: extension-prometheus-node-exporter-amd64 extension-qemu-guest-agent-amd64 extension-nftables-amd64 extension-keepalived-amd64 extension-bird-amd64 extension-letsencrypt-amd64 extension-consul-amd64 extension-security-amd64 extension-waf-amd64
extensions-arm64: extension-prometheus-node-exporter-arm64 extension-nftables-arm64 extension-keepalived-arm64 extension-bird-arm64 extension-letsencrypt-arm64 extension-consul-arm64 extension-security-arm64 extension-waf-arm64

# The extensions a release can build a schematic with.
schematic-catalog:
	mkdir -p $(EXT_DIR)
	go run ./hack/extpack catalog -release $(VERSION) -out $(EXT_DIR)/schematic-catalog.json \
		prometheus-node-exporter=$(NODE_EXPORTER_VERSION) qemu-guest-agent=$(QEMU_VERSION) nftables=$(NFTABLES_VERSION) keepalived=$(KEEPALIVED_VERSION) bird=$(BIRD_VERSION) letsencrypt=$(VERSION) consul=$(CONSUL_VERSION) security=$(VERSION) waf=$(CORAZA_SPOA_VERSION)

# What a release publishes so custom schematics can be built from it
# without rebuilding anything (image/schematic/build.sh): per
# architecture, the kernel, the base rootfs tree and the extension packs,
# plus the catalog. Into build/inputs/. arm64 only serves the Raspberry
# Pi images: none while raspberry-pi is suspended (the catalog then
# offers amd64 alone - hack/extpack catalog).
SCHEMATIC_INPUTS_ARM64 := $(if $(call suspended,raspberry-pi),,rpi4-kernel-build extensions-arm64)
schematic-inputs: kernel-builds $(SCHEMATIC_INPUTS_ARM64) extensions-amd64 schematic-catalog haproxy-builds
	rm -rf $(BUILD_DIR)/inputs && mkdir -p $(BUILD_DIR)/inputs
	JANUS_EXPORT_BASE=$(CURDIR)/$(BUILD_DIR)/inputs/rootfs-base-amd64.tar $(MAKE) rootfs-build
	for b in $(HAPROXY_BRANCHES); do \
		./rootfs/haproxy-layer.sh $(BUILD_DIR)/haproxy-$$b/haproxy $(BUILD_DIR)/inputs/haproxy-$$b-amd64.tar || exit 1; \
	done
	for t in $(KERNEL_TRACKS); do cp $(BUILD_DIR)/kernel-$$t/bzImage $(BUILD_DIR)/inputs/kernel-$$t-amd64 || exit 1; done
ifeq ($(call suspended,raspberry-pi),)
	JANUS_EXPORT_BASE=$(CURDIR)/$(BUILD_DIR)/inputs/rootfs-base-arm64.tar $(MAKE) rpi4-rootfs-build
	./rootfs/haproxy-layer.sh $(BUILD_DIR)/rpi4/haproxy $(BUILD_DIR)/inputs/haproxy-$(firstword $(HAPROXY_BRANCHES))-arm64.tar
	cp $(BUILD_DIR)/rpi4/Image $(BUILD_DIR)/inputs/kernel-$(KERNEL_DEFAULT_TRACK)-arm64
	cp $(EXT_DIR)/extension-*.tar $(EXT_DIR)/schematic-catalog.json $(BUILD_DIR)/inputs/
else
	cp $(EXT_DIR)/extension-*-amd64.tar $(EXT_DIR)/schematic-catalog.json $(BUILD_DIR)/inputs/
endif
	# What each part takes of a slot, for the image builder (#495).
	go run ./hack/extpack weigh -catalog $(BUILD_DIR)/inputs/schematic-catalog.json -inputs $(BUILD_DIR)/inputs

# SCHEMATIC=path/to/schematic.json builds the rootfs with that schematic's
# extensions (already built: make extensions-amd64) and puts its ID into
# every UKI's signed command line. Unset: the default schematic.
ifneq ($(SCHEMATIC),)
JANUS_SCHEMATIC := $(shell go run ./hack/extpack id -schematic $(SCHEMATIC))
export JANUS_SCHEMATIC
endif

# Packages build/init into build/initramfs.cpio.gz (see hack/build-initramfs.sh).
initramfs: init
	./hack/build-initramfs.sh $(BUILD_DIR)/init $(BUILD_DIR)/initramfs.cpio.gz

# The Phase 1 boot-proof: builds the kernel + initramfs and boots them
# under QEMU, checking for rootfs/init's success marker on the console
# (see hack/qemu-run.sh). Requires qemu-system-x86_64 on PATH.
qemu-boot-test: kernel-build initramfs
	./hack/qemu-run.sh $(BUILD_DIR)/bzImage $(BUILD_DIR)/initramfs.cpio.gz

# Suspended 2026-10-30 (raspberry-pi in variants.mk's SUSPENDED_TARGETS:
# never verified on real hardware, waiting for testers) - every arm64
# target from here to pi5-sdcard-image-test: still builds by hand, no
# longer built nor tested by image-build.yml or released.
#
# Single Board Computer tranche: cross-builds the aarch64/BCM2711 kernel
# Image + Raspberry Pi 4 device tree from kernel/configs/janus_rpi4_defconfig
# via kernel/Dockerfile's "export-arm64" stage, pulled out to build/rpi4/.
rpi4-kernel-build:
	mkdir -p $(BUILD_DIR)/rpi4
	docker build --target export-arm64 --build-arg KERNEL_VERSION=$($(KERNEL_ARM64_PIN)_VERSION) \
		--build-arg KERNEL_SHA256=$($(KERNEL_ARM64_PIN)_SHA256) \
		--build-arg ARCH=arm64 --build-arg CROSS_COMPILE=aarch64-linux-gnu- \
		--build-arg DEFCONFIG=janus_rpi4_defconfig --build-arg MAKE_TARGETS="Image dtbs" \
		-o $(BUILD_DIR)/rpi4 kernel

# The Raspberry Pi config (kernel/configs/janus_rpi4_defconfig) as kbuild
# resolves it for the default track's version, without a question: what
# a version bump needs when the default track moves to a new branch
# (review the diff). image-build.yml fails when the committed one isn't.
rpi4-kernel-config-refresh: rpi4-kernel-build
	./kernel/save-config.sh $(BUILD_DIR)/rpi4/config kernel/configs/janus_rpi4_defconfig
	@echo "Refreshed kernel/configs/janus_rpi4_defconfig - review with 'git diff' and commit."

# Cross-builds rootfs/init for arm64 (same static Go PID 1, just a
# different GOARCH - no source changes needed).
rpi4-init:
	mkdir -p $(BUILD_DIR)/rpi4
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" \
		-o $(BUILD_DIR)/rpi4/init ./rootfs/init

rpi4-initramfs: rpi4-init
	./hack/build-initramfs.sh $(BUILD_DIR)/rpi4/init $(BUILD_DIR)/rpi4/initramfs.cpio.gz

# Single Board Computer tranche's own Phase-1-equivalent boot-proof:
# boots the aarch64 kernel + Pi 4 dtb + initramfs under QEMU's raspi4b
# machine, checking for rootfs/init's success marker on the console (see
# hack/qemu-raspi4-boot-test.sh). Requires qemu-system-aarch64 on PATH.
qemu-raspi4-boot-test: rpi4-kernel-build rpi4-initramfs
	./hack/qemu-raspi4-boot-test.sh $(BUILD_DIR)/rpi4/Image $(BUILD_DIR)/rpi4/bcm2711-rpi-4-b.dtb $(BUILD_DIR)/rpi4/initramfs.cpio.gz

# Cross-builds janusd for arm64 - CGO_ENABLED=0, same reasoning as
# daemon-static's own amd64 build (pure Go, no libc dependency either
# way).
rpi4-daemon-static:
	mkdir -p $(BUILD_DIR)/rpi4
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" \
		-o $(BUILD_DIR)/rpi4/janusd ./cmd/janusd

# Builds the real aarch64-linux-musl cross-toolchain pkgs/haproxy's own
# arm64 path needs - see pkgs/musl-toolchain/Dockerfile's own header for
# why this exists (QEMU-user-mode-emulated cross-platform Docker builds
# don't work on the self-hosted runner - it's an LXC container).
musl-toolchain-arm64:
	mkdir -p $(BUILD_DIR)/musl-toolchain-arm64
	docker build --target export --build-arg MUSL_CROSS_MAKE_REF=$(MUSL_CROSS_MAKE_REF) \
		-o $(BUILD_DIR)/musl-toolchain-arm64 pkgs/musl-toolchain

# Builds a fully static arm64 haproxy binary via a genuine cross-
# toolchain (pkgs/haproxy/Dockerfile's own "export-arm64" target, fed
# musl-toolchain-arm64's output as an external build context) - no
# QEMU/emulation anywhere, a normal amd64 build producing an arm64
# binary. zlib/AWS-LC are cross-compiled from source too, as on amd64.
rpi4-haproxy-build: musl-toolchain-arm64
	mkdir -p $(BUILD_DIR)/rpi4
	docker build --target export-arm64 \
		--build-arg HAPROXY_VERSION=$($(HAPROXY_ARM64_PIN)_VERSION) \
		--build-arg HAPROXY_SHA256=$($(HAPROXY_ARM64_PIN)_SHA256) \
		--build-arg ZLIB_VERSION=$(ZLIB_VERSION) --build-arg ZLIB_SHA256=$(ZLIB_SHA256) \
		--build-arg AWSLC_VERSION=$(AWSLC_VERSION) \
		--build-arg AWSLC_SHA256=$(AWSLC_SHA256) \
		--build-context musltoolchain=$(BUILD_DIR)/musl-toolchain-arm64 \
		-o $(BUILD_DIR)/rpi4 pkgs/haproxy

# The Single Board Computer tranche's own Phase-2-equivalent: init +
# janusd + haproxy, all arm64, in one initramfs - mirrors
# initramfs-full's exact amd64 shape (same embedded-file convention:
# src:dest pairs, see hack/build-initramfs.sh).
rpi4-initramfs-full: rpi4-init rpi4-daemon-static rpi4-haproxy-build
	./hack/build-initramfs.sh $(BUILD_DIR)/rpi4/init $(BUILD_DIR)/rpi4/initramfs-full.cpio.gz \
		$(BUILD_DIR)/rpi4/janusd:sbin/janusd \
		$(BUILD_DIR)/rpi4/haproxy:usr/local/sbin/haproxy \
		rootfs/base/etc/haproxy/haproxy.cfg:etc/haproxy/haproxy.cfg

# Single Board Computer tranche's own Phase-2-equivalent boot-proof:
# boots the same full init+janusd+haproxy stack qemu-network-test proves
# on amd64, but console-verified only (see hack/qemu-raspi4-daemon-
# test.sh's own header for why: QEMU's raspi4b machine emulates neither
# PCIe nor BCM GENET Ethernet, so there's no network path to curl over
# at all on this machine type - a real HTTP check has to wait for either
# real Pi hardware or accepting the generic aarch64 "virt" machine
# instead, a decision made in the next target below).
qemu-raspi4-daemon-test: rpi4-kernel-build rpi4-initramfs-full
	./hack/qemu-raspi4-daemon-test.sh $(BUILD_DIR)/rpi4/Image $(BUILD_DIR)/rpi4/bcm2711-rpi-4-b.dtb $(BUILD_DIR)/rpi4/initramfs-full.cpio.gz

# Single Board Computer tranche Phase-3-equivalent: the *same* aarch64
# kernel/initramfs, booted instead under QEMU's generic "virt" machine
# (real virtio-net-pci over a real PCIe root complex, no Pi-specific
# hardware at all) - real HTTP 200 verified, closing the network-proof
# gap qemu-raspi4-daemon-test can never close on raspi4b. See hack/
# qemu-arm64-network-test.sh's own header for the full reasoning.
qemu-arm64-network-test: rpi4-kernel-build rpi4-initramfs-full
	./hack/qemu-arm64-network-test.sh $(BUILD_DIR)/rpi4/Image $(BUILD_DIR)/rpi4/initramfs-full.cpio.gz

# Single Board Computer tranche, UEFI/UKI prep: the arm64 squashfs+dm-
# verity rootfs - the exact same rootfs/assemble.sh amd64 already uses,
# just fed arm64 binaries. selinux-policy/ca-certificates are reused
# as-is, not rebuilt per architecture - a compiled SELinux policy binary
# isn't CPU-architecture-specific (it's kernel-LSM-version-specific),
# and the CA bundle is plain PEM text either way. The policy is a
# harmless no-op here regardless: kernel/configs/janus_rpi4_defconfig
# has no CONFIG_SECURITY_SELINUX at all yet (Phase 4 cont'd's SELinux
# work is x86-only so far), so rootfs/init's loadSELinuxPolicy just logs
# and moves on, same tolerant pattern as a missing STATE drive.
rpi4-rootfs-build: rpi4-init rpi4-daemon-static rpi4-haproxy-build selinux-policy ca-certificates
	mkdir -p $(BUILD_DIR)/rpi4/rootfs
	go run ./hack/extpack image-info -arch arm64 -version $(VERSION) -out $(BUILD_DIR)/rpi4/rootfs/image.json
	JANUS_VERSION=$(VERSION) JANUS_IMAGE_INFO=$(BUILD_DIR)/rpi4/rootfs/image.json ./rootfs/assemble.sh $(BUILD_DIR)/rpi4/rootfs $(BUILD_DIR)/rpi4/init $(BUILD_DIR)/rpi4/janusd \
		$(BUILD_DIR)/rpi4/haproxy rootfs/base/etc/haproxy/haproxy.cfg \
		$(BUILD_DIR)/selinux/janus.policy $(BUILD_DIR)/ca-certificates/ca-certificates.crt

# systemd's UKI stubs, both architectures, from a pinned Debian image
# (systemd-stub/Dockerfile). image/uki/assemble.sh builds them itself
# when they're missing; this target is for building them ahead.
systemd-stub:
	mkdir -p $(BUILD_DIR)/systemd-stub
	docker build --target export -o $(BUILD_DIR)/systemd-stub systemd-stub

# Single Board Computer tranche: the aarch64 equivalent of uki-image -
# same ukify-based assembly, but UKIFY_STUB points at the fetched
# aarch64 sd-stub (the host's own ukify has no native aarch64 stub to
# auto-detect), UKI_CONSOLE=ttyAMA0 (PL011, not the x86 ttyS0),
# UKI_SELINUX_ENFORCING=0 (no SELinux support in this kernel config at
# all yet), and the ESP's boot file is BOOTAA64.EFI, not BOOTX64.EFI -
# a genuinely different UEFI-spec fallback name per architecture, not a
# build option (image/uki/esp-image.sh's own doc comment). root's
# data/hash devices are /dev/vdb+/dev/vdc, same reasoning as the amd64
# uki-image target: the ESP itself takes the vda slot once attached.
rpi4-uki-image: rpi4-kernel-build rpi4-rootfs-build systemd-stub
	UKIFY_STUB=$(BUILD_DIR)/systemd-stub/linuxaa64.efi.stub \
	UKI_CONSOLE=ttyAMA0 \
	UKI_SELINUX_ENFORCING=0 \
	./image/uki/assemble.sh $(BUILD_DIR)/rpi4/rootfs/janus.efi $(BUILD_DIR)/rpi4/Image \
		$(BUILD_DIR)/rpi4/rootfs /dev/vdb /dev/vdc
	./image/uki/esp-image.sh $(BUILD_DIR)/rpi4/rootfs/esp.img $(BUILD_DIR)/rpi4/rootfs/janus.efi 64 BOOTAA64.EFI

# Single Board Computer tranche: proves the arm64 UKI actually boots
# under *real* UEFI firmware (AAVMF/edk2-aarch64) on QEMU's generic
# "virt" machine - the aarch64 analog of qemu-uefi-boot-test, no
# -kernel/-append shortcut at all. See hack/qemu-arm64-uefi-boot-test.sh.
# Requires AAVMF (package: qemu-efi-aarch64).
qemu-arm64-uefi-boot-test: rpi4-uki-image
	./hack/qemu-arm64-uefi-boot-test.sh $(BUILD_DIR)/rpi4/rootfs $(BUILD_DIR)/rpi4/rootfs/esp.img

# Real Raspberry Pi 4/5 hardware follow-up: fetches each board's own
# real, pinned UEFI firmware release (versions.mk - see image/rpi-uefi/
# assemble.sh's own header for the real maturity gap between the two).
pi4-firmware:
	./image/rpi-uefi/fetch-firmware.sh \
		"https://github.com/pftf/RPi4/releases/download/$(PFTF_RPI4_UEFI_VERSION)/RPi4_UEFI_Firmware_$(PFTF_RPI4_UEFI_VERSION).zip" \
		$(PFTF_RPI4_UEFI_SHA256) $(BUILD_DIR)/rpi-uefi/pi4-firmware

pi5-firmware:
	./image/rpi-uefi/fetch-firmware.sh \
		"https://github.com/NumberOneGit/rpi5-uefi/releases/download/$(RPI5_UEFI_VERSION)/RPI5_D0.zip" \
		$(RPI5_UEFI_SHA256) $(BUILD_DIR)/rpi-uefi/pi5-firmware

# Real Raspberry Pi 4/5 hardware follow-up: the actual, flashable
# SD-card images - image/rpi-uefi/assemble.sh's own header has the full
# design (why one combined firmware+ESP partition, the Pi4-vs-Pi5
# maturity/driver-support gap). Shares rpi4-rootfs-build/rpi4-kernel-
# build/state-image with every other arm64 target - the rootfs/kernel
# content is identical for both boards, only the firmware partition and
# ESP boot filename differ. Requires sgdisk, mtools/dosfstools, ukify.
pi4-sdcard-image: rpi4-kernel-build rpi4-rootfs-build systemd-stub state-image pi4-firmware
	mkdir -p $(BUILD_DIR)/rpi-uefi
	UKIFY_STUB=$(BUILD_DIR)/systemd-stub/linuxaa64.efi.stub \
	./image/rpi-uefi/assemble.sh $(BUILD_DIR)/rpi-uefi/pi4-disk.img \
		$(BUILD_DIR)/rpi-uefi/pi4-firmware $(BUILD_DIR)/rpi4/Image \
		$(BUILD_DIR)/rpi4/rootfs $(BUILD_DIR)/rootfs/state.img

pi5-sdcard-image: rpi4-kernel-build rpi4-rootfs-build systemd-stub state-image pi5-firmware
	mkdir -p $(BUILD_DIR)/rpi-uefi
	UKIFY_STUB=$(BUILD_DIR)/systemd-stub/linuxaa64.efi.stub \
	./image/rpi-uefi/assemble.sh $(BUILD_DIR)/rpi-uefi/pi5-disk.img \
		$(BUILD_DIR)/rpi-uefi/pi5-firmware $(BUILD_DIR)/rpi4/Image \
		$(BUILD_DIR)/rpi4/rootfs $(BUILD_DIR)/rootfs/state.img

# Real Raspberry Pi 4/5 hardware follow-up: structural verification
# only - no real Pi4/Pi5 hardware exists in this environment (or in
# CI) to actually boot-test either image, see hack/
# rpi-sdcard-image-test.sh's own header for exactly what is and isn't
# proven this way, and image/rpi-uefi/assemble.sh's own header for why
# a real hardware test is the only way to close that gap.
pi4-sdcard-image-test: pi4-sdcard-image
	./hack/rpi-sdcard-image-test.sh $(BUILD_DIR)/rpi-uefi/pi4-disk.img RPI_EFI.fd

pi5-sdcard-image-test: pi5-sdcard-image
	./hack/rpi-sdcard-image-test.sh $(BUILD_DIR)/rpi-uefi/pi5-disk.img RPI_EFI.fd

# Builds a fully static (musl, via Alpine's own toolchain - see pkgs/
# haproxy/Dockerfile) haproxy binary with AWS-LC and pulls it out to
# build/haproxy. No PCRE2 (Alpine ships no static pcre2-posix lib;
# HAProxy's built-in regex engine covers Phase 2's needs).
#
# One branch per HAProxy variant (variants.mk): haproxy-build-<branch>
# writes build/haproxy-<branch>/haproxy (not in .PHONY - GNU make skips
# pattern rules for phony targets), haproxy-build copies HAPROXY_BRANCH's
# to build/haproxy, what the rootfs and the tests take, and haproxy-builds
# builds them all. AWS-LC and zlib are built once for all of them.
haproxy-build-%:
	mkdir -p $(BUILD_DIR)/haproxy-$*
	docker build --target export --build-arg HAPROXY_VERSION=$(HAPROXY_$(subst .,_,$*)_VERSION) \
		--build-arg HAPROXY_SHA256=$(HAPROXY_$(subst .,_,$*)_SHA256) \
		--build-arg ZLIB_VERSION=$(ZLIB_VERSION) --build-arg ZLIB_SHA256=$(ZLIB_SHA256) \
		--build-arg AWSLC_VERSION=$(AWSLC_VERSION) \
		--build-arg AWSLC_SHA256=$(AWSLC_SHA256) \
		-o $(BUILD_DIR)/haproxy-$* pkgs/haproxy

haproxy-build: haproxy-build-$(HAPROXY_BRANCH)
	cp $(BUILD_DIR)/haproxy-$(HAPROXY_BRANCH)/haproxy $(BUILD_DIR)/haproxy.new && $(call keep,$(BUILD_DIR)/haproxy)

haproxy-builds: $(addprefix haproxy-build-,$(HAPROXY_BRANCHES))

# Builds janusd as a static binary (CGO_ENABLED=0, same reasoning as
# `init`) for packaging into the initramfs - separate from `build`'s
# bin/janusd, which doesn't force CGO off since it only needs to run
# on the build host there, not on the target kernel.
daemon-static:
	mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" \
		-o $(BUILD_DIR)/janusd.new ./cmd/janusd && $(call keep,$(BUILD_DIR)/janusd)

# The Phase 2 network-integration rootfs: init + janusd + the real
# static haproxy binary + the bootstrap config (see rootfs/base/etc/
# haproxy/haproxy.cfg). rootfs/init detects janusd's presence and
# supervises it instead of powering off - see rootfs/init/main.go.
initramfs-full: init daemon-static haproxy-build
	./hack/build-initramfs.sh $(BUILD_DIR)/init $(BUILD_DIR)/initramfs-full.cpio.gz \
		$(BUILD_DIR)/janusd:sbin/janusd \
		$(BUILD_DIR)/haproxy:usr/local/sbin/haproxy \
		rootfs/base/etc/haproxy/haproxy.cfg:etc/haproxy/haproxy.cfg

# The Phase 2 network-integration boot test: boots the kernel + full
# initramfs under QEMU with virtio-net + DHCP, and polls a forwarded host
# port until HAProxy - running *inside* the VM - answers over real TCP/IP
# (see hack/qemu-network-test.sh). Requires qemu-system-x86_64 on PATH.
qemu-network-test: kernel-build initramfs-full
	./hack/qemu-network-test.sh $(BUILD_DIR)/bzImage $(BUILD_DIR)/initramfs-full.cpio.gz

# Phase 4: proves the kernel parameters rootfs/init writes at boot
# (internal/sysctl's Baseline: the CIS benchmark's, Janus's own,
# HAProxy's defaults) all take effect on a real boot (not just
# that the Go code runs without panicking, and not just that the
# matching kernel/configs/janus_<track>_defconfig options compile in - see
# hack/qemu-hardening-test.sh's own comment for the real gap that
# distinction caught: CONFIG_SYN_COOKIES missing, silently failing only
# the tcp_syncookies write while every other sysctl and the boot itself
# looked completely fine).
qemu-hardening-test: kernel-build initramfs-full
	./hack/qemu-hardening-test.sh $(BUILD_DIR)/bzImage $(BUILD_DIR)/initramfs-full.cpio.gz

# Phase 3: builds a squashfs image of the real rootfs (init + janusd +
# haproxy + bootstrap config, same content as initramfs-full but as a
# proper filesystem image instead of a cpio archive) and its dm-verity
# hash tree (see rootfs/assemble.sh). Requires mksquashfs (squashfs-tools)
# and veritysetup (cryptsetup-bin) on PATH - neither needs root. This is
# the build-side half of Phase 3's immutability story, verified by
# mounting + `veritysetup verify` - see qemu-verity-boot-test for the
# kernel actually booting from it.
# Phase 4 cont'd: compiles selinux/classes.conf + selinux/policy.conf
# (see both files' own headers) into the one binary policy
# rootfs/init loads at boot - checkpolicy only, no libselinux/semodule/
# policy store on the target. Requires Docker (same pattern as every
# other pkgs/-style component here).
selinux-policy:
	mkdir -p $(BUILD_DIR)/selinux
	docker build --target export -o $(BUILD_DIR)/selinux selinux

# internal/nocloud's seedfrom "mode B" (verify against the system trust
# store) needs a real CA bundle to exist on the rootfs at all - see
# ca-certificates/Dockerfile's own comment for why nothing else in this
# project has needed one until now.
ca-certificates:
	mkdir -p $(BUILD_DIR)/ca-certificates
	docker build --target export -o $(BUILD_DIR)/ca-certificates ca-certificates

# Skipped when nothing it reads changed since build/rootfs/rootfs.squashfs
# was made (hack/fresh.sh): the binaries above keep their modification
# time while their bytes don't change, so a `make qemu-*-test` after
# another rebuilds nothing - 30 steps of one image-build job each paid
# 2-10 s for it.
rootfs-build: init shutdown-bin daemon-static haproxy-build selinux-policy ca-certificates
	mkdir -p $(BUILD_DIR)/rootfs
	go run ./hack/extpack image-info $(if $(SCHEMATIC),-schematic $(SCHEMATIC)) -arch amd64 -version $(VERSION) \
		-out $(BUILD_DIR)/rootfs/image.json.new && $(call keep,$(BUILD_DIR)/rootfs/image.json)
	layers="$$($(if $(SCHEMATIC),go run ./hack/extpack layers -schematic $(SCHEMATIC) -arch amd64 -dir $(EXT_DIR),true))" && \
	if [ -z "$$JANUS_EXPORT_BASE" ] && \
		./hack/fresh.sh $(BUILD_DIR)/rootfs/rootfs.squashfs $(BUILD_DIR)/rootfs/.stamp "$(VERSION) $$layers" -- \
		rootfs $(BUILD_DIR)/init $(BUILD_DIR)/shutdown $(BUILD_DIR)/janusd $(BUILD_DIR)/haproxy \
		$(BUILD_DIR)/selinux/janus.policy $(BUILD_DIR)/ca-certificates/ca-certificates.crt \
		$(BUILD_DIR)/rootfs/image.json $$layers; then \
		echo "rootfs-build: $(BUILD_DIR)/rootfs/rootfs.squashfs is up to date"; \
	else \
	JANUS_SHUTDOWN_BIN=$(BUILD_DIR)/shutdown JANUS_VERSION=$(VERSION) JANUS_EXTENSIONS="$$layers" \
	JANUS_IMAGE_INFO=$(BUILD_DIR)/rootfs/image.json \
	./rootfs/assemble.sh $(BUILD_DIR)/rootfs $(BUILD_DIR)/init $(BUILD_DIR)/janusd \
		$(BUILD_DIR)/haproxy rootfs/base/etc/haproxy/haproxy.cfg \
		$(BUILD_DIR)/selinux/janus.policy $(BUILD_DIR)/ca-certificates/ca-certificates.crt && \
	printf '%s' "$(VERSION) $$layers" > $(BUILD_DIR)/rootfs/.stamp; \
	fi

# Phase 3 cont'd: boots the kernel directly from rootfs-build's
# squashfs+dm-verity image via the "dm-mod.create=" cmdline parameter
# (CONFIG_DM_INIT) - no initramfs, no userspace verity setup at all. Two
# virtio-blk drives (squashfs data + verity hash tree), the kernel
# assembles and verifies /dev/dm-0 itself before mounting it as root and
# running /sbin/init straight out of the verified image. Also re-runs
# the boot against a corrupted copy of the image and checks the kernel
# refuses to mount it - see hack/qemu-verity-boot-test.sh for exactly
# why (superblock corruption, not a random offset) and how the dm-verity
# table's fields are derived from rootfs.verity.info.
qemu-verity-boot-test: kernel-build rootfs-build
	./hack/qemu-verity-boot-test.sh $(BUILD_DIR)/bzImage $(BUILD_DIR)/rootfs

# Phase 4 cont'd: proves selinux/classes.conf + selinux/policy.conf (the
# real, hand-written minimal policy - see that file's own header) loads
# at boot and mediates a full, working HTTP-200 boot with zero AVC
# denials, both permissively (the shipped default) and with a real
# enforcing=1 boot - the actual proof the rule set is complete, not
# merely quiet. See hack/qemu-selinux-test.sh.
qemu-selinux-test: kernel-build rootfs-build
	./hack/qemu-selinux-test.sh $(BUILD_DIR)/bzImage $(BUILD_DIR)/rootfs

# Phase 3 cont'd: builds a blank, pre-formatted ext4 image for the
# persistent STATE partition (/etc/janus/pki, /etc/haproxy, and -
# until real OCI/HTTPS image distribution exists - a staging area for
# LifecycleService.Upgrade's release bundles too, see image/disk/
# assemble.sh's own STATE_MB comment for why) - formatted here, at
# build time, not on the target (see rootfs/state-image.sh for why).
# Requires mkfs.ext4 (e2fsprogs) - doesn't need root. Must match
# image/disk/assemble.sh's own STATE_MB, or <state-image> won't
# actually fill the partition it gets dd'd into.
STATE_IMAGE_MB := 128
# Always made again (40 ms): some tests boot it in place as the STATE
# drive (qemu-state-persist-test, qemu-sysctl-test, the lifecycle
# upgrade tests, qemu-extensions-test...) and must find it blank - which
# is why disk-image below doesn't take its modification time as a change.
state-image:
	mkdir -p $(BUILD_DIR)/rootfs
	./rootfs/state-image.sh $(BUILD_DIR)/rootfs/state.img $(STATE_IMAGE_MB)

# Phase 3 cont'd: proves the STATE partition actually persists across a
# reboot, not just that it can be mounted - boots the same dm-verity
# image twice against the *same* state.img (a third, writable virtio-blk
# drive, unlike the two read-only root drives), and checks janusd's
# own "first boot" log line appears on the first boot and does NOT
# reappear on the second - see hack/qemu-state-persist-test.sh.
qemu-state-persist-test: kernel-build rootfs-build state-image
	./hack/qemu-state-persist-test.sh $(BUILD_DIR)/bzImage $(BUILD_DIR)/rootfs $(BUILD_DIR)/rootfs/state.img

# Phase 3 cont'd: assembles a single, real GPT-partitioned disk image -
# the actual, complete shape a deployed node would have: an ESP (with
# the active slot's Unified Kernel Image at \EFI\BOOT\BOOTX64.EFI),
# two independently bootable A/B slots (BOOT-A-DATA/HASH,
# BOOT-B-DATA/HASH - both slots get the same rootfs content for now,
# there's no LifecycleService.Upgrade yet to install something
# different into the inactive one), and STATE. As opposed to
# qemu-verity-boot-test/qemu-state-persist-test's separate-virtio-blk-
# drives harness (which keeps working, and still covers what it always
# covered). Requires sgdisk (gdisk), ukify (systemd-ukify),
# mtools/dosfstools - doesn't need root. See image/disk/assemble.sh and
# image/disk/activate-slot.sh (switches which slot's UKI is on the ESP,
# in place, without touching STATE or either slot's content - the
# groundwork for a real LifecycleService.Upgrade/Rollback).
# Every QEMU test boots build/rootfs/disk.img in place and writes its
# STATE, so each gets a fresh copy of the pristine image - assembled
# again (sgdisk, two UKIs, 880 MB of dd) only when the kernel, the
# rootfs, the state image's script or size, the image scripts or the
# UKI's environment changed. Not when state.img is newer: it is made
# blank again by every make, and a test that boots it in place leaves it
# written - a pristine assembled from it then held that test's STATE
# (the first attempt: a stale events.jsonl and a bad block bitmap at the
# next test's first boot). The copy is renamed into place, so a QEMU the
# previous test left behind can't write into it.
DISK_IMAGE_ENV = UKI_CONSOLE=$(UKI_CONSOLE) UKI_CONSOLE_CHOICE=$(UKI_CONSOLE_CHOICE) UKI_CPU_MITIGATIONS=$(UKI_CPU_MITIGATIONS) UKI_EXTRA_CMDLINE=$(UKI_EXTRA_CMDLINE) UKI_SELINUX_ENFORCING=$(UKI_SELINUX_ENFORCING) UKIFY_STUB=$(UKIFY_STUB) JANUS_SCHEMATIC=$(JANUS_SCHEMATIC) STATE_IMAGE_MB=$(STATE_IMAGE_MB)
disk-image: kernel-build rootfs-build state-image
	if ./hack/fresh.sh $(BUILD_DIR)/rootfs/disk.pristine.img $(BUILD_DIR)/rootfs/.disk-stamp "$(DISK_IMAGE_ENV)" -- \
		$(BUILD_DIR)/bzImage $(BUILD_DIR)/rootfs/rootfs.squashfs $(BUILD_DIR)/rootfs/rootfs.verity \
		rootfs/state-image.sh image/disk image/uki; then \
		echo "disk-image: $(BUILD_DIR)/rootfs/disk.img from the pristine copy"; \
	else \
		./image/disk/assemble.sh $(BUILD_DIR)/rootfs/disk.pristine.img $(BUILD_DIR)/bzImage \
			$(BUILD_DIR)/rootfs $(BUILD_DIR)/rootfs/state.img A && \
		printf '%s' "$(DISK_IMAGE_ENV)" > $(BUILD_DIR)/rootfs/.disk-stamp; \
	fi && cp --sparse=always $(BUILD_DIR)/rootfs/disk.pristine.img $(BUILD_DIR)/rootfs/disk.img.new && \
		mv -f $(BUILD_DIR)/rootfs/disk.img.new $(BUILD_DIR)/rootfs/disk.img

# First real, deployable artifact: disk-image's raw GPT disk converted
# to qcow2 - Proxmox's own preferred import/storage format. Requires
# qemu-img on top of disk-image's own tools. See
# image/kvm-proxmox/assemble.sh.
proxmox-image: kernel-build rootfs-build state-image
	$(UKI_SIGNING) ./image/kvm-proxmox/assemble.sh $(BUILD_DIR)/janus.qcow2 $(BUILD_DIR)/bzImage \
		$(BUILD_DIR)/rootfs $(BUILD_DIR)/rootfs/state.img A

# Same conversion as proxmox-image, but as its own artifact for a
# generic libvirt/KVM deployment (virt-install), not Proxmox's `qm`
# import flow. See image/kvm/assemble.sh and image/kvm/README.md.
kvm-image: kernel-build rootfs-build state-image
	$(UKI_SIGNING) ./image/kvm/assemble.sh $(BUILD_DIR)/janus-kvm.qcow2 $(BUILD_DIR)/bzImage \
		$(BUILD_DIR)/rootfs $(BUILD_DIR)/rootfs/state.img A

# disk-image's raw GPT disk converted to a streamOptimized VMDK -
# VMware/ESXi's own native disk format. See image/vmware/assemble.sh
# and image/vmware/README.md.
#
# Suspended 2026-10-30 (vmware in variants.mk's SUSPENDED_TARGETS: never
# verified on a real ESXi host, waiting for testers): builds by hand,
# left out of release-images.
vmware-image: kernel-build rootfs-build state-image
	$(UKI_SIGNING) ./image/vmware/assemble.sh $(BUILD_DIR)/janus.vmdk $(BUILD_DIR)/bzImage \
		$(BUILD_DIR)/rootfs $(BUILD_DIR)/rootfs/state.img A

# Suspended 2026-10-30 (baremetal in variants.mk's SUSPENDED_TARGETS:
# never verified on real hardware, waiting for testers) - iso-image,
# qemu-iso-boot-test, iso-image-with-bundle, qemu-iso-install-test and
# qemu-pxe-fetch-test below: they build and run by hand, image-build.yml
# skips them, release-images builds release-bundle instead of the ISO.
#
# Bare-metal Machine tranche: hybrid ISO/GPT installer/maintenance-mode
# medium (no A/B, no STATE - ephemeral), bootable both via a real
# El Torito EFI path and as a raw disk (dd'd to USB). Requires xorriso
# on top of uki-image's own tools (ukify, mtools/dosfstools).
iso-image: kernel-build rootfs-build
	$(UKI_SIGNING) ./image/iso/assemble.sh $(BUILD_DIR)/janus.iso $(BUILD_DIR)/bzImage $(BUILD_DIR)/rootfs

# Proves iso-image's hybrid ISO boots under real OVMF as a raw GPT disk
# - see hack/qemu-iso-boot-test.sh. Requires OVMF (package: ovmf).
qemu-iso-boot-test: iso-image
	./hack/qemu-iso-boot-test.sh $(BUILD_DIR)/janus.iso

# Same ISO, this time with a real release bundle embedded (image/
# release/assemble.sh's own output) so it's actually useful for a real
# LifecycleService.Install call with nothing else reachable from the
# host - see image/iso/assemble.sh's own [release-bundle-dir] arg and
# hack/qemu-iso-install-test.sh. This is the artifact actually meant
# for distribution, not plain iso-image above (which is what the boot
# test itself uses, kept bundle-free/faster to build).
#
# Its $(BUILD_DIR)/release is also the bundle a GitHub Release publishes
# (image-build.yml), so it's the one that has to be signed: pass
# SIGNING_KEY=<key.pem> SIGNING_CERT=<cert.pem> to sign both UKIs (left
# unsigned when unset). The same pair signs the UKIs on the published
# images' ESPs - the qcow2s, the VMDK, the ISO (UKI_SIGNING: image/uki/
# assemble.sh's UKI_SIGNING_KEY/CERT) - so a node installed from one
# boots with Secure Boot on once the release certificate is in its
# firmware's db (docs/guide/secure-boot.md). Not disk-image: the boot
# tests' disk, never published. Signing a separately built bundle instead
# isn't safe - rootfs-build reruns in every make invocation, and its
# UKIs pin that rootfs.squashfs's dm-verity root hash: the same only
# while the rootfs builds byte for byte the same (hack/reproducible.sh,
# #433). image-build.yml builds the qcow2s, the VMDK and this ISO in one
# invocation (release-images): one rootfs for the four.
SIGNING_KEY ?=
SIGNING_CERT ?=
UKI_SIGNING = UKI_SIGNING_KEY="$(SIGNING_KEY)" UKI_SIGNING_CERT="$(SIGNING_CERT)"
iso-image-with-bundle: kernel-build rootfs-build
	./image/release/assemble.sh $(BUILD_DIR)/release $(BUILD_DIR)/bzImage $(BUILD_DIR)/rootfs "$(SIGNING_KEY)" "$(SIGNING_CERT)"
	$(UKI_SIGNING) ./image/iso/assemble.sh $(BUILD_DIR)/janus.iso $(BUILD_DIR)/bzImage $(BUILD_DIR)/rootfs $(BUILD_DIR)/release

# Bare-metal Machine tranche cont'd: proves a node booted from the ISO
# with an embedded release bundle (image/iso/assemble.sh's own optional
# [release-bundle-dir] arg) can call LifecycleService.Install using
# only what's already on the medium (/etc/janus/release) - no bundle
# reachable from the host at all. Builds its own bundle+ISO internally,
# see hack/qemu-iso-install-test.sh. Requires janusctl built (`build`)
# and OVMF.
qemu-iso-install-test: build kernel-build rootfs-build
	./hack/qemu-iso-install-test.sh $(BUILD_DIR)/rootfs $(BUILD_DIR)/bzImage $(BIN_DIR)/janusctl

# Bare-metal Machine tranche cont'd: proves the network-delivery half
# of PXE/iPXE boot - see image/pxe/README.md for the full story
# (native PXE/HTTP Boot vs. the iPXE fallback this test actually
# exercises, and its own documented "known limitation"). Requires the
# `ipxe` Debian package and OVMF.
qemu-pxe-fetch-test: kernel-build rootfs-build
	./hack/qemu-pxe-fetch-test.sh $(BUILD_DIR)/bzImage $(BUILD_DIR)/rootfs

# Phase 3 cont'd: proves both A/B slots of disk-image's single GPT disk
# are actually, independently bootable via QEMU's own -kernel/-append
# (not through the ESP/UKI - see qemu-uefi-ab-boot-test for that) - not
# just that the partition table looks right. Boots the SAME disk image
# twice, once with dm-mod.create= pointed at BOOT-A-DATA/BOOT-A-HASH
# (partitions 2/3), once at BOOT-B-DATA/BOOT-B-HASH (partitions 4/5);
# both must serve real HTTP. See hack/qemu-ab-boot-test.sh.
qemu-ab-boot-test: kernel-build disk-image
	./hack/qemu-ab-boot-test.sh $(BUILD_DIR)/bzImage $(BUILD_DIR)/rootfs

# Phase 3 cont'd: proves the *whole* real, single-disk, UEFI-bootable
# shape end to end - real OVMF firmware, one virtio-blk drive, no
# -kernel/-append at all - and that image/disk/activate-slot.sh's
# in-place ESP swap actually works: boot slot A (fresh CA onto STATE),
# switch the ESP to slot B in place, boot again, and confirm slot B is
# now what's live *and* that STATE (the CA from the slot A boot)
# survived the switch untouched. See hack/qemu-uefi-ab-boot-test.sh.
qemu-uefi-ab-boot-test: disk-image
	./hack/qemu-uefi-ab-boot-test.sh $(BUILD_DIR)/rootfs/disk.img $(BUILD_DIR)/bzImage $(BUILD_DIR)/rootfs

# Phase 3 cont'd: proves LifecycleService.Rollback (internal/api/
# lifecycle.go) works over a real gRPC call against a running node -
# boots slot A, calls `janusctl lifecycle rollback` over real mTLS
# (credentials extracted straight from disk.img's STATE partition via
# debugfs, not the console - see hack/qemu-lifecycle-rollback-test.sh
# for why), and watches the guest genuinely reboot itself (no
# -no-reboot this time) into slot B with STATE intact. Requires
# janusctl built (see `build`).
qemu-lifecycle-rollback-test: build disk-image
	./hack/qemu-lifecycle-rollback-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# Dashboard prep, tranche 1: proves the SystemService RPCs the dashboard's
# single-node view needs (Memory/CPUInfo/LoadAvg/DiskStats, plus
# VersionResponse's active_slot/kernel_version/go_version) return real,
# sane values from a real boot - see internal/api/system_stats.go and
# hack/qemu-system-info-test.sh.
qemu-system-info-test: build disk-image
	EXPECT_HAPROXY_BRANCH=$(HAPROXY_BRANCH) EXPECT_KERNEL_TRACK=$(KERNEL_TRACK) \
	./hack/qemu-system-info-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# Two nodes on two CPU models - Proxmox VE's x86-64-v2-AES (AES-NI, no
# PCLMULQDQ) and the host's own - each report what their processor
# gives HAProxy's TLS (CPUInfoResponse.flags, internal/cpufeatures), and
# HAProxy negotiates accordingly - see hack/qemu-cpu-features-test.sh.
qemu-cpu-features-test: build disk-image
	./hack/qemu-cpu-features-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# Two nodes of the same rootfs and kernel, one image with the CPU
# mitigations (the default), one with mitigations=off (a schematic's
# "cpu_mitigations": "off"): each kernel does what its signed command line
# says, and each node reports it - see hack/qemu-cpu-mitigations-test.sh.
qemu-cpu-mitigations-test: build disk-image
	$(DISK_IMAGE_ENV) UKI_CPU_MITIGATIONS=off ./image/disk/assemble.sh $(BUILD_DIR)/rootfs/disk-mitigations-off.img \
		$(BUILD_DIR)/bzImage $(BUILD_DIR)/rootfs $(BUILD_DIR)/rootfs/state.img A
	./hack/qemu-cpu-mitigations-test.sh $(BUILD_DIR)/rootfs/disk.img $(BUILD_DIR)/rootfs/disk-mitigations-off.img $(BIN_DIR)/janusctl

# Dashboard prep, tranche 2: builds dashboardd (dashboard/backend) -
# lives outside cmd/ (see the rebranding/dashboard/client-native plan:
# a separate top-level dashboard/ tree, not another control-plane
# binary) so it isn't part of the $(BINARIES) loop above.
# Builds dashboard/frontend's React SPA straight into dashboard/backend/
# static (vite.config.js's own outDir) - go:embed needs it there at `go
# build` time. Requires npm. The build output is committed to the repo
# (like gen/janus/v1beta1) so a plain `go build ./...` never needs
# a Node.js toolchain just to compile - this target is for actually
# picking up frontend source changes.
dashboard-frontend-build:
	cd dashboard/frontend && npm ci && npm run build

# The Controller's binaries from the committed frontend build - Go only,
# what the tests need: no Node.js and no npm on the runners (ci.yml
# checks the committed build matches its sources).
dashboard-bin:
	mkdir -p $(BIN_DIR)
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/dashboardd ./dashboard/backend
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/janus-controller-updater ./dashboard/updater
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/janus-acme ./cmd/janus-acme

# The frontend rebuilt from its sources, then the binaries.
dashboard-build: dashboard-frontend-build
	$(MAKE) dashboard-bin

# The companion site, janus.sw-servers.net (site/): frontend built into
# site/backend/static (committed, like the Controller's), then the Go
# binary. Deployed by .github/workflows/site-deploy.yml.
site-frontend-build:
	cd site/frontend && npm ci && npm run build

site-build: site-frontend-build
	mkdir -p $(BIN_DIR)
	go build -trimpath -o $(BIN_DIR)/janus-site ./site/backend

# The docs site (site/docs: Starlight over docs/ and the READMEs, see
# site/docs/structure.yaml), built in Docker by hack/docs-build.sh - Node
# pinned by digest in site/docs/Dockerfile, npm never on the host. One
# channel, from the working tree, into site/backend/docsdist/<channel>:
# latest is served at /docs/, next at /docs/next/.
DOCS_CHANNEL ?= latest
docs-build:
	./hack/docs-build.sh $(DOCS_CHANNEL)

# Both channels, as site-deploy deploys them: next from HEAD, latest from
# the newest release (never a pre-release) that has the docs site.
docs-site:
	./hack/docs-build.sh site

# docs/README.md - the docs' index for GitHub readers - generated from
# site/docs/structure.yaml (the docs build fails when it's stale).
docs-index:
	docker run --rm -u $$(id -u):$$(id -g) -e HOME=/tmp -v $(CURDIR):/src -w /src/site/docs $(DOCS_NODE_IMAGE) \
		sh -c 'npm ci --ignore-scripts --no-audit --no-fund >/dev/null && node scripts/github-index.mjs --write'

# Copies each example (examples/) into the docs' code blocks titled with
# its path - the docs build fails while one differs.
docs-examples:
	docker run --rm -u $$(id -u):$$(id -g) -e HOME=/tmp -v $(CURDIR):/src -w /src/site/docs $(DOCS_NODE_IMAGE) \
		sh -c 'npm ci --ignore-scripts --no-audit --no-fund >/dev/null && node scripts/sync-examples.mjs'

# The docs site's dev server, reloading on every change:
# http://localhost:4321/docs/ - in the same pinned Node image (its
# node_modules in site/docs, ignored by git).
DOCS_NODE_IMAGE := $(shell sed -n 's/^FROM \(node:[^ ]*\) AS deps$$/\1/p' site/docs/Dockerfile)
docs-dev:
	docker run --rm -it -p 127.0.0.1:4321:4321 -u $$(id -u):$$(id -g) -e HOME=/tmp \
		-e ASTRO_TELEMETRY_DISABLED=1 -v $(CURDIR):/src -w /src/site/docs $(DOCS_NODE_IMAGE) \
		sh -c 'npm ci --ignore-scripts && npx astro dev --host 0.0.0.0'

# Headless Chromium, pinned (hack/browser/Dockerfile): Playwright's image
# by digest and its npm package at the same version.
BROWSER_IMAGE ?= janus-browser
browser-image:
	docker build -t $(BROWSER_IMAGE) hack/browser

# The built docs as readers get them: janus-site built with what
# docs-build / docs-site left, and every page of each channel walked in
# the browser - both themes, a phone, search, axe, no console error, no
# CSP violation - then pages of each kind against their Lighthouse
# budget (hack/docs-smoke.sh). DOCS_SMOKE_URL checks a deployed site
# instead - its landing page and builder measured too.
docs-smoke: browser-image
	./hack/docs-smoke.sh $(BROWSER_IMAGE) $(DOCS_SMOKE_URL)

# The OpenGraph cards shown when a link to the site or the docs is
# shared (hack/browser/og.mjs): the landing page's and the builder's in
# site/frontend/public/og, the docs' (one per audience) in
# site/docs/public/og - committed. Again after a change to the docs'
# audiences (site/docs/structure.yaml) or the brand.
docs-og: browser-image
	mkdir -p $(BUILD_DIR)/og
	docker run --rm --user $$(id -u):$$(id -g) -e HOME=/tmp \
		-v $(CURDIR)/hack/browser/og.mjs:/browser/og.mjs:ro -v $(CURDIR)/site/docs/structure.yaml:/structure.yaml:ro \
		-v $(CURDIR)/brand/favicon/favicon.svg:/favicon.svg:ro -v $(CURDIR)/$(BUILD_DIR)/og:/out \
		$(BROWSER_IMAGE) node og.mjs
	mkdir -p site/frontend/public/og site/docs/public/og
	cp $(BUILD_DIR)/og/site/og/*.png site/frontend/public/og/
	cp $(BUILD_DIR)/og/docs/og/*.png site/docs/public/og/

# The Controller's screenshots in the docs and on the landing page
# (docs/assets/screenshots), taken by Playwright against a real
# Controller and three real nodes (janus-local-dev) on a private Docker
# network, and janusctl tui's (a frame drawn by its tests) -
# hack/docs-screenshots.sh, what to shoot in
# hack/browser/shots.yaml. Rewritten only when they changed;
# docs-screenshots-check writes nothing and fails when one drifted
# (build/screenshots-drift/: the new image and where it changed).
docs-screenshots: browser-image local-dev-image
	./hack/docs-screenshots.sh write $(BROWSER_IMAGE)

docs-screenshots-check: browser-image local-dev-image
	./hack/docs-screenshots.sh check $(BROWSER_IMAGE)

# A Controller and three nodes built from this tree, under traffic and
# sending their logs, to look at in a browser and with janusctl tui
# (hack/ui-preview.sh: up, reload, down, info).
ui-preview: browser-image local-dev-image
	BROWSER_IMAGE=$(BROWSER_IMAGE) ./hack/ui-preview.sh up

# Dashboard prep, tranche 2: proves the dashboard backend's whole
# add-node/list/per-node-mTLS-relay/delete/restart-persistence flow
# works against a real running node, not a mock - see
# dashboard/backend and hack/qemu-dashboard-test.sh.
# versitygw, the S3 bucket the dashboard test backs the Controller up to.
versitygw:
	GOBIN=$(abspath $(BUILD_DIR))/versitygw go install github.com/versity/versitygw/cmd/versitygw@$(VERSITYGW_VERSION)

qemu-dashboard-test: dashboard-bin disk-image versitygw
	./hack/qemu-dashboard-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/dashboardd $(BUILD_DIR)/versitygw/versitygw

# The Controller's warm standby (internal/ha, docs/guide/controller-
# standby.md): two native dashboardd behind a TCP forwarder standing for
# the VIP, real enforcing nodes - pairing, copies, a forced promotion,
# the old active fenced, a switchover back.
controller-standby-test: dashboard-bin disk-image
	./hack/controller-standby-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/dashboardd

# Dashboard prep, tranche 5: builds dashboard/Dockerfile's runnable
# image locally (see that file's own comment for why it needs no
# frontend-build stage - dashboard/backend/static is already
# committed). No `docker push` here on purpose - publishing is
# deliberately deferred until the project rename is decided, see
# dashboard/README.md. Run from the repo root (not dashboard/) since
# the build context needs go.mod/gen/internal alongside dashboard/
# itself.
# DASHBOARD_IMAGE: the tag (controller-self-update-test builds its own).
DASHBOARD_IMAGE ?= janus-controller
dashboard-image:
	docker build -f dashboard/Dockerfile --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(shell git rev-parse HEAD 2>/dev/null) \
		--build-arg DOCKER_COMPOSE_VERSION=$(DOCKER_COMPOSE_VERSION) \
		--build-arg DOCKER_COMPOSE_SHA256_AMD64=$(DOCKER_COMPOSE_SHA256_AMD64) \
		--build-arg DOCKER_COMPOSE_SHA256_ARM64=$(DOCKER_COMPOSE_SHA256_ARM64) \
		-t $(DASHBOARD_IMAGE) .

# The Controller updating itself through janus-controller-updater, with
# real Docker Compose set up as dashboard/README.md documents it: an
# update that works, one that rolls back (needs Docker, python3).
controller-self-update-test:
	./hack/controller-self-update-test.sh

# A published Controller updated to this tree by its own updater, its data
# kept: the previous release's, and the oldest that updates directly.
controller-update-from-release-test:
	./hack/controller-update-from-release-test.sh $(PREV_RELEASE)
controller-update-from-oldest-test:
	./hack/controller-update-from-release-test.sh $(OLDEST_UPDATABLE)

# The Janus Terraform provider (terraform-provider-janus/, its own Go
# module) - docs/terraform.md.
terraform-provider-build:
	mkdir -p $(BIN_DIR)
	cd terraform-provider-janus && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $(CURDIR)/$(BIN_DIR)/terraform-provider-janus .

# The provider's release archives (linux/darwin, amd64/arm64) and their
# checksums - attached to every GitHub Release (docs/terraform.md).
terraform-provider-dist:
	rm -rf $(BUILD_DIR)/terraform-provider
	./hack/terraform-provider-dist.sh $(VERSION) $(BUILD_DIR)/terraform-provider

terraform-provider-dist-test: terraform-provider-dist
	./hack/terraform-provider-dist-test.sh $(VERSION) $(BUILD_DIR)/terraform-provider

# OpenTofu, checked against versions.mk, for terraform-provider-test.
TOFU_BIN := $(BUILD_DIR)/tools/tofu-$(OPENTOFU_VERSION)
$(TOFU_BIN):
	mkdir -p $(BUILD_DIR)/tools
	curl -fsSL --retry 6 --retry-delay 20 --retry-all-errors -o $(BUILD_DIR)/tools/tofu.tar.gz https://github.com/opentofu/opentofu/releases/download/v$(OPENTOFU_VERSION)/tofu_$(OPENTOFU_VERSION)_linux_amd64.tar.gz
	echo "$(OPENTOFU_SHA256_AMD64)  $(BUILD_DIR)/tools/tofu.tar.gz" | sha256sum -c -
	tar -xzf $(BUILD_DIR)/tools/tofu.tar.gz -C $(BUILD_DIR)/tools tofu
	mv $(BUILD_DIR)/tools/tofu $@
	rm $(BUILD_DIR)/tools/tofu.tar.gz

# MikroTik's Cloud Hosted Router, for routeros-hook-test (versions.mk).
# --retry-all-errors: --retry alone doesn't retry a transfer cut halfway
# (curl 92, an HTTP/2 stream cancelled - v2026.12.12's first build).
CHR_IMG := $(BUILD_DIR)/tools/chr-$(ROUTEROS_CHR_VERSION).img
$(CHR_IMG):
	mkdir -p $(BUILD_DIR)/tools
	curl -fsSL --retry 6 --retry-delay 20 --retry-all-errors -o $(BUILD_DIR)/tools/chr.img.zip https://download.mikrotik.com/routeros/$(ROUTEROS_CHR_VERSION)/chr-$(ROUTEROS_CHR_VERSION).img.zip
	echo "$(ROUTEROS_CHR_SHA256)  $(BUILD_DIR)/tools/chr.img.zip" | sha256sum -c -
	unzip -o -q -d $(BUILD_DIR)/tools $(BUILD_DIR)/tools/chr.img.zip chr-$(ROUTEROS_CHR_VERSION).img
	rm $(BUILD_DIR)/tools/chr.img.zip

# A cluster's RouterOS balancer (docs/guide/clusters.md "RouterOS") on a
# real RouterOS: the CHR under QEMU, a user and a self-signed certificate
# of its own, then the engine keeping its ECMP routes - see
# hack/routeros-hook-test.sh.
routeros-hook-test: $(CHR_IMG)
	./hack/routeros-hook-test.sh $(CHR_IMG)

# The provider driven by OpenTofu against a real Controller and libvirt
# host (the same container as controller-libvirt-test): hypervisor,
# node, in-place changes, replacement, import, destroy - see
# hack/terraform-provider-test.sh.
terraform-provider-test: kvm-image terraform-provider-build $(TOFU_BIN)
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/dashboardd-static ./dashboard/backend
	./hack/terraform-provider-test.sh $(BUILD_DIR)/janus-kvm.qcow2 $(BIN_DIR)/dashboardd-static $(BIN_DIR)/terraform-provider-janus $(TOFU_BIN)

# The docs' examples (examples/), checked by the tools that read them:
# OpenTofu validates the Terraform ones against the provider built here,
# promtool the Prometheus ones, docker compose the Controller's
# compose.yaml (hack/examples-check.sh - ci.yml runs it). The NoCloud and
# network JSON are go test's.
examples-check: terraform-provider-build $(TOFU_BIN)
	./hack/examples-check.sh $(TOFU_BIN) $(BIN_DIR)/terraform-provider-janus

# The docs' haproxy.cfg examples, checked by the node's own HAProxy (the
# static AWS-LC build).
examples-test: haproxy-build
	for f in examples/haproxy/*.cfg; do echo "examples-test: $$f"; $(BUILD_DIR)/haproxy -c -f $$f || exit 1; done

# The Controller creating, admitting, powering and destroying its own
# node on a libvirt/KVM host (a container: hack/libvirt-host), and
# refusing domains it didn't create - see hack/controller-libvirt-test.sh
# and docs/hypervisors.md. dashboardd runs inside that container: built
# static.
# GUEST_AGENT_IMAGE=<a janus-kvm.qcow2 built with SCHEMATIC= one with
# qemu-guest-agent> adds its part: the extension's service running on a
# machine made from it (#373). CONTROLLER_LIBVIRT_UPGRADE_FROM=<release>
# CONTROLLER_LIBVIRT_UPGRADE_TO=<a later release> adds a cluster of two
# machines made from the first updated in place to the second - with the
# internet: their images and signed bundles come from GitHub (#375).
controller-libvirt-test: kvm-image
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/dashboardd-static ./dashboard/backend
	./hack/controller-libvirt-test.sh $(BUILD_DIR)/janus-kvm.qcow2 $(BIN_DIR)/dashboardd-static

# Secure Boot on the Controller's libvirt machines (docs/guide/secure-boot.md,
# "From the Controller"), in the same libvirt host: a throwaway key
# (image/secureboot/gen-test-key.sh, never committed) signs a second
# janus-kvm.qcow2 from the same rootfs, the Controller trusts its
# certificate (-secure-boot-certs). Created with Secure Boot, turned off
# and on, and an unsigned image's turned off again by itself - see
# hack/controller-secureboot-test.sh. Needs /dev/kvm and /dev/net/tun.
controller-secureboot-test: kvm-image
	mkdir -p $(BIN_DIR) $(BUILD_DIR)/sbtest
	[ -f $(BUILD_DIR)/sbtest/key.pem ] || ./image/secureboot/gen-test-key.sh $(BUILD_DIR)/sbtest
	UKI_SIGNING_KEY=$(BUILD_DIR)/sbtest/key.pem UKI_SIGNING_CERT=$(BUILD_DIR)/sbtest/cert.pem \
		./image/kvm/assemble.sh $(BUILD_DIR)/sbtest/janus-kvm-signed.qcow2 $(BUILD_DIR)/bzImage \
		$(BUILD_DIR)/rootfs $(BUILD_DIR)/rootfs/state.img A
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/dashboardd-static ./dashboard/backend
	./hack/controller-secureboot-test.sh $(BUILD_DIR)/sbtest/janus-kvm-signed.qcow2 $(BUILD_DIR)/janus-kvm.qcow2 \
		$(BUILD_DIR)/sbtest/cert.pem $(BIN_DIR)/dashboardd-static

# Single sign-on through a real Keycloak (hack/keycloak, pinned): the
# Controller and Keycloak by their own names on a private network,
# headless Chromium signing in through Keycloak's pages - accounts made
# by the rules, refusals, janusctl's page kept across the round trip,
# signing out of Keycloak too, linking, group and rule changes, the
# provider's second factor. See hack/controller-sso-test.sh and
# docs/guide/sso.md. dashboardd runs in the browser image: built static.
controller-sso-test: browser-image
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/dashboardd-static ./dashboard/backend
	./hack/controller-sso-test.sh $(BIN_DIR)/dashboardd-static $(BROWSER_IMAGE)

# "Local Platform" tranche: a real janusd+haproxy pair as an ordinary
# Docker container, for fast local iteration - see local-dev/
# Dockerfile's own header for the full design and local-dev/README.md
# for how to run it. Run from the repo root (not local-dev/), same
# reasoning as dashboard-image above: the build context needs
# build/janusd and build/haproxy alongside local-dev/ itself.
local-dev-image: daemon-static haproxy-build
	docker build -f local-dev/Dockerfile -t janus-local-dev .

# Phase 3 cont'd: proves Secure Boot signing/enforcement actually works,
# both directions - a UKI signed with a throwaway test key (image/
# secureboot/gen-test-key.sh, generated fresh every run, never
# committed) boots under real, Secure-Boot-enabled UEFI firmware with
# that key enrolled (image/secureboot/enroll-vars.sh); an unsigned UKI
# on the exact same enrolled vars is refused by firmware itself
# ("Access Denied"), never reaching the kernel. Requires sbsigntool
# (ukify shells out to sbsign) and python3-virt-firmware (virt-fw-vars).
# See hack/qemu-secureboot-test.sh for why this needs
# OVMF_CODE_4M.secboot.fd and -machine q35,smm=on specifically, unlike
# every other UEFI boot test here.
qemu-secureboot-test: build kernel-build rootfs-build
	./hack/qemu-secureboot-test.sh $(BUILD_DIR)/bzImage $(BUILD_DIR)/rootfs $(BIN_DIR)/janusctl

# Phase 3 cont'd: proves LifecycleService.Upgrade actually installs a
# *genuinely new* rootfs onto the inactive slot over a real gRPC call -
# builds a second, genuinely different rootfs (different squashfs,
# different root hash) and release bundle (image/release/assemble.sh)
# on the fly, boots the existing disk.img, calls `janusctl
# lifecycle upgrade` with the new bundle, and watches the guest
# genuinely reboot itself into it - HTTP healthy again, STATE intact,
# and the kernel's own cmdline confirming the new slot's partitions and
# root hash (not which HTTP port answers - STATE's persisted config is
# shared across both slots by design, see hack/
# qemu-lifecycle-upgrade-test.sh's own header comment for the real bug
# that assumption caught) - then checks Rollback afterward still
# correctly brings back the untouched original slot. Requires
# janusctl built (see `build`). See
# hack/qemu-lifecycle-upgrade-test.sh.
qemu-lifecycle-upgrade-test: build disk-image
	./hack/qemu-lifecycle-upgrade-test.sh $(BUILD_DIR)/rootfs/disk.img $(BUILD_DIR)/bzImage $(BUILD_DIR) $(BIN_DIR)/janusctl

# Node-initiated-fetch follow-up: the same proof as
# qemu-lifecycle-upgrade-test, but Source.Reference is a real
# http:// URL (a host-side python3 http.server) instead of a local
# path - proves LifecycleService.Upgrade's new fetchBundleFile URL
# branch actually works over a real network fetch. Requires python3.
qemu-lifecycle-upgrade-url-test: build disk-image
	./hack/qemu-lifecycle-upgrade-url-test.sh $(BUILD_DIR)/rootfs/disk.img $(BUILD_DIR)/bzImage $(BUILD_DIR) $(BIN_DIR)/janusctl

# The slots' size is the disk's (#495): a root filesystem bigger than 64
# MiB streamed into 128 MiB slots, refused by a disk of the older 64 MiB
# layout before anything is written; a bundle changed part way, and
# Rollback to the slot it spoiled, refused - see the script's header.
qemu-lifecycle-slots-test: build disk-image
	./hack/qemu-lifecycle-slots-test.sh $(BUILD_DIR)/bzImage $(BUILD_DIR) $(BIN_DIR)/janusctl

# Every SystemService/HAProxyService/NetworkService method beyond the
# lifecycle ones, on a real enforcing node - including janusd restart,
# reboot, reset and shutdown.
# The node's network configuration end to end (offline seed, MAC rename,
# static address, 802.1Q VLAN, NTP over that VLAN setting a 2020 clock,
# confirmed/reverted trials, persistence) on a real enforcing boot -
# see the script's header.
qemu-network-config-test: build kernel-build disk-image
	./hack/qemu-network-config-test.sh $(BUILD_DIR)/bzImage $(BUILD_DIR)/rootfs $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# janusd's own DHCP client (internal/netmgr) on a tap network of its own
# (sudo, dnsmasq): a static node with no DHCP server up within seconds -
# the kernel's ip=dhcp waited ~165 s (#162) -, a 2-minute dnsmasq lease
# renewed, taken back by a restarted janusd, lost and got back.
qemu-dhcp-test: build disk-image
	./hack/qemu-dhcp-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# Optional extensions and image schematics end to end (node_exporter, the
# QEMU guest agent, the schematic in the signed cmdline, Upgrade keeping
# it, clean power-off from the hypervisor) - see the script's header.
qemu-extensions-test: SCHEMATIC = hack/testdata/schematic-all-extensions.json
qemu-extensions-test: build extensions-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	JANUS_SCHEMATIC=$$(go run ./hack/extpack id -schematic $(SCHEMATIC)) \
	./hack/qemu-extensions-test.sh $(BUILD_DIR)/rootfs/disk.img $(BUILD_DIR)/bzImage $(BUILD_DIR) $(BIN_DIR)/janusctl $(SCHEMATIC)

# Every extension at once must fit a BOOT-*-DATA slot (64 MiB,
# image/disk/assemble.sh refuses more): an installed disk keeps its
# partitions for good, and the factory couldn't build v2026.10.14-6 with
# every extension (64.26 MiB). The schematic is made from extensions/ -
# a new extension is in it at once. Warns with less than 2 MiB left.
rootfs-fit-test: build extensions-amd64
	python3 -c 'import json, os; print(json.dumps({"customization": {"extensions": sorted(os.listdir("extensions"))}}))' \
		> $(BUILD_DIR)/schematic-every-extension.json
	$(MAKE) disk-image SCHEMATIC=$(BUILD_DIR)/schematic-every-extension.json
	@size=$$(stat -c %s $(BUILD_DIR)/rootfs/rootfs.squashfs); \
	mib=$$(python3 -c "print(f'{$$size / 1048576:.2f}')"); \
	echo "every extension: rootfs.squashfs $$mib MiB of the 128 MiB slot"; \
	if [ $$size -gt $$((120 * 1048576)) ]; then echo "::error::every extension: rootfs.squashfs $$mib MiB, less than 8 MiB left in the 128 MiB slot (#495)"; exit 1; fi

# The firewall (nftables extension) on a real enforcing node - see the
# script's header.
qemu-firewall-test: SCHEMATIC = hack/testdata/schematic-firewall.json
qemu-firewall-test: build extension-nftables-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-firewall-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# The security extension on a real enforcing node - see the script's
# header.
qemu-security-test: SCHEMATIC = hack/testdata/schematic-security.json
qemu-security-test: build extension-nftables-amd64 extension-security-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-security-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# The security extension's blocks shared across a fleet: two real
# enforcing nodes and a native dashboardd - see the script's header.
qemu-security-share-test: SCHEMATIC = hack/testdata/schematic-security.json
qemu-security-share-test: build dashboard-bin extension-nftables-amd64 extension-security-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-security-share-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/dashboardd $(BIN_DIR)/janusctl

# The security extension's lists on a node without Internet: given by
# janusctl and by a native dashboardd, and through a proxy - see the
# script's header.
qemu-security-lists-test: SCHEMATIC = hack/testdata/schematic-security.json
qemu-security-lists-test: build dashboard-bin extension-nftables-amd64 extension-security-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-security-lists-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/dashboardd $(BIN_DIR)/janusctl

# The security extension's rules by country on a real enforcing node - see
# the script's header.
qemu-security-countries-test: SCHEMATIC = hack/testdata/schematic-security.json
qemu-security-countries-test: build extension-nftables-amd64 extension-security-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-security-countries-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# The waf extension on a real enforcing node, with the security extension
# beside it - see the script's header.
qemu-waf-test: SCHEMATIC = hack/testdata/schematic-waf.json
qemu-waf-test: build extension-nftables-amd64 extension-security-amd64 extension-waf-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-waf-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# The security policy - and the WAF policy - as a cluster's domain: three
# real enforcing nodes in a cluster without a Controller - see the
# script's header.
qemu-security-cluster-test: SCHEMATIC = hack/testdata/schematic-waf.json
qemu-security-cluster-test: build extension-nftables-amd64 extension-security-amd64 extension-waf-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-security-cluster-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# VRRP (keepalived extension) with two real enforcing nodes on a shared
# LAN: master/backup, failover on HAProxy health and on a node going
# away - see the script's header.
# Its own schematic (keepalived and the guest agent: a shutdown through
# the agent); the other keepalived tests share schematic-vrrp.json.
qemu-vrrp-test: SCHEMATIC = hack/testdata/schematic-vrrp-qga.json
qemu-vrrp-test: build extension-keepalived-amd64 extension-qemu-guest-agent-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-vrrp-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# An IPv6 virtual IP moved with an IPv4 VRRP instance
# (virtual_ipaddress_excluded) between two enforcing nodes, a third one
# watching its neighbour table follow - see the script.
qemu-vrrp-ipv6-test: SCHEMATIC = hack/testdata/schematic-vrrp-qga.json
qemu-vrrp-ipv6-test: build extension-keepalived-amd64 extension-qemu-guest-agent-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-vrrp-ipv6-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# BGP (bird extension) between two real enforcing nodes: sessions, an
# anycast route withdrawn while HAProxy doesn't answer - see the script.
qemu-bgp-test: SCHEMATIC = hack/testdata/schematic-bgp.json
qemu-bgp-test: build extension-bird-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-bgp-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# Let's Encrypt (letsencrypt extension) against Pebble, the ACME test CA,
# on a real enforcing node: HTTP-01 answered by HAProxy, a wildcard over
# DNS-01, renewal swapped in without a reload - see the script.
pebble:
	GOBIN=$(abspath $(BUILD_DIR))/pebble go install github.com/letsencrypt/pebble/v2/cmd/pebble@$(PEBBLE_VERSION) \
		github.com/letsencrypt/pebble/v2/cmd/pebble-challtestsrv@$(PEBBLE_VERSION)

qemu-acme-test: SCHEMATIC = hack/testdata/schematic-letsencrypt.json
qemu-acme-test: build extension-letsencrypt-amd64 pebble
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-acme-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl $(BUILD_DIR)/pebble

# The same, the node's only way out an HTTP proxy with credentials
# (hack/connectproxy): its path through it (docs/letsencrypt.md, "How the
# node reaches Let's Encrypt").
qemu-acme-proxy-test: SCHEMATIC = hack/testdata/schematic-letsencrypt.json
qemu-acme-proxy-test: build extension-letsencrypt-amd64 pebble
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	QEMU_ACME_VIA_PROXY=1 ./hack/qemu-acme-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl $(BUILD_DIR)/pebble

# Through the Controller's relay: a native dashboardd, the node's only way
# out its relay (docs/guide/letsencrypt-controller.md).
qemu-acme-relay-test: SCHEMATIC = hack/testdata/schematic-letsencrypt.json
qemu-acme-relay-test: build dashboard-bin extension-letsencrypt-amd64 pebble
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-acme-relay-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl $(BUILD_DIR)/pebble $(BIN_DIR)/dashboardd

# Ordered by the Controller: a native dashboardd orders the node's
# certificates with its own account; the node reaches nothing.
qemu-acme-ordered-test: SCHEMATIC = hack/testdata/schematic-letsencrypt.json
qemu-acme-ordered-test: build dashboard-bin extension-letsencrypt-amd64 pebble
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-acme-ordered-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl $(BUILD_DIR)/pebble $(BIN_DIR)/dashboardd $(BIN_DIR)/janus-acme

# The Consul agent (consul extension) on two real enforcing nodes: a
# server and a client, HAProxy discovering a service through Consul's
# DNS - see the script.
qemu-consul-test: SCHEMATIC = hack/testdata/schematic-consul.json
qemu-consul-test: build extension-consul-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-consul-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl $(EXT_DIR)/tree-consul-amd64/usr/local/sbin/consul

# The Controller managing the nodes' Consul agents: a Consul server in a
# container (hack/consul-server), a native dashboardd, two enforcing
# nodes on a bridge with it - see the script. Needs sudo and Docker.
qemu-consul-controller-test: SCHEMATIC = hack/testdata/schematic-consul-exporters.json
qemu-consul-controller-test: build dashboard-bin extension-consul-amd64 extension-prometheus-node-exporter-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-consul-controller-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl $(BIN_DIR)/dashboardd

# Bare metal: the same images on NVMe/SATA/pvscsi/USB/virtio-scsi disks
# and e1000e/igb/vmxnet3/e1000 NICs, 4 CPUs, a cloud-init CD-ROM, the ISO
# installing a disk that registers with a Controller - see the script.
# Its VMware devices part and its ISO part are skipped while vmware/
# baremetal are suspended (hack/target-suspended.sh).
qemu-baremetal-test: build dashboard-bin disk-image
	./hack/qemu-baremetal-test.sh $(BUILD_DIR)/rootfs $(BUILD_DIR)/bzImage $(BIN_DIR)/janusctl $(BIN_DIR)/dashboardd

qemu-system-api-test: build disk-image
	./hack/qemu-system-api-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# A reboot through kexec (RebootMode KEXEC) on a real enforcing node
# under OVMF, timed against a firmware reboot of the same node: no
# firmware in between, same slot, same PKI, zero AVC denials. See
# hack/qemu-kexec-test.sh.
qemu-kexec-test: build disk-image
	./hack/qemu-kexec-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# The same under the Secure Boot-capable OVMF (its variable services in
# SMM, no key enrolled - what Proxmox VE gives a q35 machine with a 4 MiB
# EFI disk): janusd reads "Secure Boot off" from efivarfs before each
# kexec. Without the SMM-locked flash of a Secure Boot-enabled libvirt
# machine - see hack/qemu-kexec-test.sh.
qemu-kexec-secboot-test: build disk-image
	OVMF_CODE=/usr/share/OVMF/OVMF_CODE_4M.secboot.fd ./hack/qemu-kexec-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# qemu-lifecycle-upgrade-test with the reboot into the new slot through
# kexec (UpgradeRequest.reboot_mode KEXEC): the kernel logs "Starting
# new kernel", OVMF never runs again, the upgraded slot comes up.
qemu-lifecycle-upgrade-kexec-test: build disk-image
	QEMU_UPGRADE_KEXEC=1 ./hack/qemu-lifecycle-upgrade-test.sh $(BUILD_DIR)/rootfs/disk.img $(BUILD_DIR)/bzImage $(BUILD_DIR) $(BIN_DIR)/janusctl

# The kernel parameters (internal/sysctl) on a real enforcing node: the
# CIS benchmark at boot, every whitelisted parameter's bounds on trial,
# reverts, cancels, confirmations kept across a reboot, refusals, a
# tampered saved file refused at boot - see the script's header.
qemu-sysctl-test: build disk-image
	./hack/qemu-sysctl-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# vCPUs and memory plugged into a running node and taken out again (the
# Controller's auto-scaling), on a real enforcing node under KVM: init
# onlines the CPUs, janusd tells it and reloads HAProxy, virtio-mem's
# memory goes to ZONE_MOVABLE and back - see the script's header.
qemu-hotplug-test: build disk-image
	./hack/qemu-hotplug-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# The hypervisor's shutdown without a guest agent - QMP system_powerdown,
# the ACPI power button virsh shutdown, libvirt-guests and Proxmox VE's
# Shutdown press - powers an enforcing node off through the Shutdown
# RPC's steps (#828): see hack/qemu-powerbutton-test.sh. node_exporter
# is the extension service it stops.
qemu-powerbutton-test: SCHEMATIC = hack/testdata/schematic-node-exporter.json
qemu-powerbutton-test: build extension-prometheus-node-exporter-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-powerbutton-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# A node's fleet trust on a real enforcing node: its own CA always, a
# test fleet's certificates by bundle, roles and the Controller's users.
qemu-fleet-trust-test: build disk-image
	./hack/qemu-fleet-trust-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# A fleet without a Controller (janusctl fleet) on two real enforcing
# nodes - provisioned by NoCloud and seed-fleet, adopted on fingerprints,
# machines added, revoked and recovered from the kit. See the script.
qemu-fleetctl-test: build disk-image
	./hack/qemu-fleetctl-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# The pairing window (internal/pairing): a node that trusts nothing,
# paired with the code its console shows - a wrong one counted, five
# closing the window -, provisioned nodes opening none.
qemu-pairing-test: build disk-image
	./hack/qemu-pairing-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# The rescue volume (docs/guide/recovery.md): a node whose fleet is lost,
# behind a firewall, started with a JANUSRESCUE volume - its console's
# code gives an hour's admin certificate of its own CA, once a boot.
# The nftables image: the volume's -skip-firewall is part of it.
qemu-rescue-test: SCHEMATIC = hack/testdata/schematic-firewall.json
qemu-rescue-test: build extension-nftables-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-rescue-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# A cluster of three real enforcing nodes (ClusterService, docs/cluster.md):
# the peers section janusd generates, stick tables replicated over mTLS
# between members, kept through a reload and learnt back after a cold
# restart, member certificates renewed at runtime, a member leaving.
qemu-cluster-test: build disk-image
	./hack/qemu-cluster-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# A node replaced by another (StateExport/StateImport, docs/guide/
# replacing-a-node.md): one without LOGS by one with it - identity,
# configuration, certificates carried, the address taken over.
qemu-state-migrate-test: build disk-image
	./hack/qemu-state-migrate-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# A cluster the Controller drives (docs/cluster.md 2-4): three enforcing
# nodes with keepalived and a native dashboardd - created through the
# API, locks, a VRRP template rendered per member, a failover keeping the
# stick tables, drift reported and put back, a certificate pulled.
qemu-controller-cluster-test: SCHEMATIC = hack/testdata/schematic-vrrp.json
qemu-controller-cluster-test: build dashboard-bin extension-keepalived-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-controller-cluster-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/dashboardd $(BIN_DIR)/janusctl

# A cluster without a Controller (docs/cluster.md phase 3): janusctl
# cluster from a fleet context on three enforcing keepalived nodes.
# Let's Encrypt in a cluster (docs/guide/clusters.md "Let's Encrypt"): two
# letsencrypt nodes of a janusctl fleet's cluster against Pebble - one
# orders, validated on the other, which pulls the certificate and its
# renewal, and takes over when the orderer leaves.
# The same set on a Controller's cluster, "ordered by this Controller": a
# native dashboardd orders for the member that orders, the other follows,
# and a new orderer keeps the mode.
qemu-cluster-acme-ordered-test: SCHEMATIC = hack/testdata/schematic-letsencrypt.json
qemu-cluster-acme-ordered-test: build dashboard-bin extension-letsencrypt-amd64 pebble
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-cluster-acme-ordered-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl $(BUILD_DIR)/pebble $(BIN_DIR)/dashboardd $(BIN_DIR)/janus-acme

qemu-cluster-acme-test: SCHEMATIC = hack/testdata/schematic-letsencrypt.json
qemu-cluster-acme-test: build extension-letsencrypt-amd64 pebble
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-cluster-acme-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl $(BUILD_DIR)/pebble

qemu-clusterctl-test: SCHEMATIC = hack/testdata/schematic-vrrp.json
qemu-clusterctl-test: build extension-keepalived-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	./hack/qemu-clusterctl-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# A cluster updated in place (docs/guide/clusters.md "Updating a
# cluster"): two keepalived members of a janusctl fleet's cluster moved
# from this build to the same build as another release
# (CLUSTER_UPGRADE_VERSION), one at a time, under traffic through the
# virtual IP from a third node - no request lost, the tables kept; then
# to a third release whose HAProxy can't start (a stand-in binary): the
# first member reverts by itself, the update stops there.
CLUSTER_UPGRADE_VERSION ?= v2099.01.01
# The same with a BGP/ECMP cluster: BIRD members announcing an anycast
# address to the third node, which routes to both.
qemu-cluster-upgrade-bgp-test: SCHEMATIC = hack/testdata/schematic-bgp.json
qemu-cluster-upgrade-bgp-test: build extension-bird-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	cp --sparse=always $(BUILD_DIR)/rootfs/disk.img $(BUILD_DIR)/cluster-upgrade-from.img
	$(MAKE) release-bundle SCHEMATIC=$(SCHEMATIC) VERSION=$(CLUSTER_UPGRADE_VERSION)
	QEMU_CLUSTER_UPGRADE_KIND=bgp ./hack/qemu-cluster-upgrade-test.sh $(BUILD_DIR)/cluster-upgrade-from.img $(BUILD_DIR)/release $(BIN_DIR)/janusctl $(CLUSTER_UPGRADE_VERSION)

# Connections handed over (docs/guide/clusters.md "Handing connections
# over"): the BGP cluster updated in place with janusctl cluster upgrade
# -handoff under long-lived TCP connections through the anycast address -
# none broken, where a plain drain breaks them.
qemu-cluster-handoff-test: SCHEMATIC = hack/testdata/schematic-bgp-nftables.json
qemu-cluster-handoff-test: build extension-bird-amd64 extension-nftables-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	cp --sparse=always $(BUILD_DIR)/rootfs/disk.img $(BUILD_DIR)/cluster-handoff-from.img
	$(MAKE) release-bundle SCHEMATIC=$(SCHEMATIC) VERSION=$(CLUSTER_UPGRADE_VERSION)
	./hack/qemu-cluster-handoff-test.sh $(BUILD_DIR)/cluster-handoff-from.img $(BUILD_DIR)/release $(BIN_DIR)/janusctl $(CLUSTER_UPGRADE_VERSION)

# The Controller updates a cluster in place: two nodes of the published
# CLUSTER_UPGRADE_FROM release (GitHub's janus-kvm.qcow2) moved to
# CLUSTER_UPGRADE_TO through POST /api/clusters/{id}/upgrade, each
# fetching the release's signed bundle itself. Needs the internet.
CLUSTER_UPGRADE_FROM ?= v2026.10.27-3
CLUSTER_UPGRADE_TO ?= $(shell go run ./hack/releases newest 2>/dev/null)
qemu-controller-cluster-upgrade-test: build dashboard-bin
	./hack/qemu-controller-cluster-upgrade-test.sh $(CLUSTER_UPGRADE_FROM) $(CLUSTER_UPGRADE_TO) $(BIN_DIR)/dashboardd $(BIN_DIR)/janusctl

qemu-cluster-upgrade-test: SCHEMATIC = hack/testdata/schematic-vrrp.json
qemu-cluster-upgrade-test: build extension-keepalived-amd64
	$(MAKE) disk-image SCHEMATIC=$(SCHEMATIC)
	cp --sparse=always $(BUILD_DIR)/rootfs/disk.img $(BUILD_DIR)/cluster-upgrade-from.img
	cp $(BUILD_DIR)/haproxy $(BUILD_DIR)/haproxy.good && printf '#!/bin/sh\nexit 1\n' > $(BUILD_DIR)/haproxy && chmod 755 $(BUILD_DIR)/haproxy
	$(MAKE) -o haproxy-build release-bundle SCHEMATIC=$(SCHEMATIC) VERSION=$(CLUSTER_UPGRADE_VERSION)-1 || { cp $(BUILD_DIR)/haproxy.good $(BUILD_DIR)/haproxy; exit 1; }
	cp $(BUILD_DIR)/haproxy.good $(BUILD_DIR)/haproxy
	rm -rf $(BUILD_DIR)/release-broken && mv $(BUILD_DIR)/release $(BUILD_DIR)/release-broken
	$(MAKE) release-bundle SCHEMATIC=$(SCHEMATIC) VERSION=$(CLUSTER_UPGRADE_VERSION)
	./hack/qemu-cluster-upgrade-test.sh $(BUILD_DIR)/cluster-upgrade-from.img $(BUILD_DIR)/release $(BIN_DIR)/janusctl $(CLUSTER_UPGRADE_VERSION) \
		$(BUILD_DIR)/release-broken $(CLUSTER_UPGRADE_VERSION)-1

# SystemService.PacketCapture on a real enforcing node: a filtered capture
# of real HAProxy traffic over mTLS, the pcap parsed independently.
qemu-packet-capture-test: build disk-image
	./hack/qemu-packet-capture-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# SystemService.Probe on a real enforcing node: HTTP, TLS, DNS against
# servers on this host, ping and traceroute from the raw ICMP socket, a
# reader refused; NetworkService.NeighborList - QEMU's gateway reachable
# with slirp's MAC; zero AVC denials (hack/qemu-probe-test.sh).
qemu-probe-test: build disk-image
	./hack/qemu-probe-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# The node's Prometheus exporter on a real enforcing node: Janus's own
# metrics with real values, moved through the API, persisted across a
# reboot, disabled (docs/metrics.md).
qemu-metrics-test: build disk-image
	./hack/qemu-metrics-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# HAProxy logging every request to its stdout under load on a real node:
# janusd's API and HAProxy itself keep their pace, the console gets only
# the services' share (internal/consolelimit). See
# hack/qemu-console-flood-test.sh.
qemu-console-flood-test: build disk-image
	./hack/qemu-console-flood-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# The LOGS partition on a real node: previous boots' logs and kernel
# messages read back after a reboot and a power cut, a janusd restart
# keeps the boot, Reset forgets them. See hack/qemu-logvol-test.sh.
qemu-logvol-test: build disk-image
	./hack/qemu-logvol-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# Log forwarding on a real node against a real rsyslog (a container,
# hack/rsyslog): UDP, TCP and TLS targets, an outage, a reboot, HAProxy's
# own log lines. See hack/qemu-logforward-test.sh.
qemu-logforward-test: build disk-image
	./hack/qemu-logforward-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# The same on a node without the LOGS partition (every node updated to
# log forwarding): the outage's lines and a boot's kernel messages from
# memory, all of them, under the node's name.
qemu-logforward-nologs-test: build disk-image
	QEMU_LOGFORWARD_WITHOUT_LOGS=1 ./hack/qemu-logforward-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# The same to a real Elasticsearch (Elastic's image, security on): an API
# key, the CA's fingerprint, ECS documents in their data streams, an
# outage's lines stored once. See hack/qemu-logforward-es-test.sh.
qemu-logforward-es-test: build disk-image
	./hack/qemu-logforward-es-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl

# The Controller's log forwarding with two real nodes: its own audit and
# log, a fleet profile picked by labels, kept applied, taken off. See
# hack/qemu-logforward-fleet-test.sh.
qemu-logforward-fleet-test: build dashboard-bin disk-image
	./hack/qemu-logforward-fleet-test.sh $(BUILD_DIR)/rootfs/disk.img $(BIN_DIR)/janusctl $(BIN_DIR)/dashboardd

# The same proof over https:// against a real published GitHub Release,
# verified against the node's own bundled CA trust store (requires
# outbound internet).
qemu-lifecycle-upgrade-https-test: build disk-image
	./hack/qemu-lifecycle-upgrade-https-test.sh $(BUILD_DIR)/rootfs/disk.img $(BUILD_DIR) $(BIN_DIR)/janusctl

# Controller-relay follow-up: the same proof, but the release bundle
# reaches the node via a real LifecycleService.UploadReleaseFile call
# (streamed over the same mTLS connection every other RPC already
# uses) instead of the node fetching or reading it itself - proves a
# node with zero outbound connectivity can still be updated.
qemu-lifecycle-upgrade-relay-test: build disk-image
	./hack/qemu-lifecycle-upgrade-relay-test.sh $(BUILD_DIR)/rootfs/disk.img $(BUILD_DIR)/bzImage $(BUILD_DIR) $(BIN_DIR)/janusctl

# Phase 3 cont'd: proves LifecycleService.Upgrade's wait_for_health -
# a healthy new slot confirms (Supervisor.OnStable -> internal/
# bootcommit's marker cleared) and stays; an unhealthy one (janusd
# built dynamically-linked into a rootfs with no libc/dynamic linker at
# all, so it can never even exec - see hack/
# qemu-lifecycle-upgrade-health-test.sh's own comment) reverts and
# reboots back automatically (Supervisor.GiveUpAfter/OnGiveUp), with no
# RPC call driving the revert itself. Requires janusctl built (see
# `build`).
# This tree's default image as an update bundle (unsigned without
# SIGNING_KEY/SIGNING_CERT): build/release.
release-bundle: kernel-build rootfs-build
	./image/release/assemble.sh $(BUILD_DIR)/release $(BUILD_DIR)/bzImage $(BUILD_DIR)/rootfs "$(SIGNING_KEY)" "$(SIGNING_CERT)"

# What a release publishes as amd64 images, built in one invocation (one
# rootfs, so one dm-verity root hash for every image and the bundle -
# see iso-image-with-bundle): the qcow2s, the VMDK and the installer ISO
# carrying the signed bundle - the bundle alone (release-bundle) while
# baremetal is suspended, the VMDK left out while vmware is.
# release-image-files lists the files (image-build.yml's publish).
RELEASE_IMAGES      := proxmox-image kvm-image $(if $(call suspended,vmware),,vmware-image) \
	$(if $(call suspended,baremetal),release-bundle,iso-image-with-bundle)
RELEASE_IMAGE_FILES := $(BUILD_DIR)/janus.qcow2 $(BUILD_DIR)/janus-kvm.qcow2 \
	$(if $(call suspended,vmware),,$(BUILD_DIR)/janus.vmdk) $(if $(call suspended,baremetal),,$(BUILD_DIR)/janus.iso)
release-images: $(RELEASE_IMAGES)

release-image-files:
	@echo $(RELEASE_IMAGE_FILES)

# A node of the previous published release (PREV_RELEASE: the newest
# release, never a pre-release - hack/releases asks GitHub; the newest tag
# offline) updated to this tree's default image and rolled back - what
# moves the nodes taking the defaults when a release changes a default
# variant.
PREV_RELEASE ?= $(shell go run ./hack/releases newest -reachable-from HEAD 2>/dev/null || git describe --tags --abbrev=0 --match 'v20*' 2>/dev/null)
qemu-lifecycle-upgrade-from-release-test: build release-bundle
	./hack/qemu-lifecycle-upgrade-from-release-test.sh $(PREV_RELEASE) $(BUILD_DIR)/release $(BIN_DIR)/janusctl

# The oldest release that updates directly to this tree - nodes and the
# Controller (docs/guide/updates.md, "Which releases update directly", and
# dashboard/README.md name it: TestOldestUpdatableIsDocumented). An alpha
# release until the first beta is out, then that beta, for the whole beta.
OLDEST_UPDATABLE := v2026.11.03
qemu-lifecycle-upgrade-from-oldest-test: build release-bundle
	./hack/qemu-lifecycle-upgrade-from-release-test.sh $(OLDEST_UPDATABLE) $(BUILD_DIR)/release $(BIN_DIR)/janusctl

# A node moved to another kernel track (variants.mk: the first that isn't
# the default) through an A/B update, and rolled back.
UPGRADE_TO_TRACK ?= $(firstword $(filter-out $(KERNEL_DEFAULT_TRACK),$(KERNEL_TRACKS)))
qemu-lifecycle-upgrade-variant-test: build disk-image kernel-build-$(UPGRADE_TO_TRACK)
	./hack/qemu-lifecycle-upgrade-variant-test.sh $(BUILD_DIR)/rootfs/disk.img $(BUILD_DIR) $(BIN_DIR)/janusctl $(UPGRADE_TO_TRACK)

qemu-lifecycle-upgrade-health-test: build disk-image
	./hack/qemu-lifecycle-upgrade-health-test.sh $(BUILD_DIR)/rootfs/disk.img $(BUILD_DIR)/bzImage $(BUILD_DIR) $(BIN_DIR)/janusctl

# The custom orchestrator example (examples/orchestrator) as the docs
# show it, driving three real nodes with openssl, jq, grpcurl and a
# Python registration endpoint - no Controller, no janusctl: a fleet,
# both first contacts (the console's CA, a registration with and without
# a token), configurations, a user's role, a network trial, an update
# (docs/private-cloud/own-orchestrator.md).
qemu-orchestrator-test: disk-image
	./hack/qemu-orchestrator-test.sh $(BUILD_DIR)/rootfs/disk.img $(BUILD_DIR)/bzImage $(BUILD_DIR)

# Phase 3 cont'd: proves LifecycleService.Install partitions a genuinely
# blank disk from scratch (internal/diskimage + go-diskfs) and produces
# a real, independently bootable image - janusd runs *natively* on
# the host for the Install call itself (no A/B/STATE machinery of its
# own to need a VM for, same pattern image-build.yml's own "HAProxy
# gRPC API integration test" step already uses), then the result is
# booted under real OVMF to confirm it. Requires root (sudo) for
# haproxy's chroot() and for the go-diskfs GPT/filesystem writes.
# Requires janusctl built (see `build`).
lifecycle-install-test: build rootfs-build
	./hack/lifecycle-install-test.sh $(BUILD_DIR)/rootfs $(BUILD_DIR)/bzImage $(BUILD_DIR)/haproxy $(BUILD_DIR)/janusd $(BIN_DIR)/janusctl

# Point 2 suite, tranche 5: proves a node provisioned with a Controller
# at Install time (tranche 4's controller_address/controller_ca_cert)
# genuinely self-registers with a real, running Janus Controller
# (dashboardd) on its own first boot - no RPC call from the test script
# drives the registration itself, only cmd/janusd's own background
# attempt (internal/selfregister). Requires root (sudo, same reasoning
# as lifecycle-install-test above) and janusctl/dashboardd built.
qemu-self-register-test: build dashboard-bin rootfs-build
	./hack/qemu-self-register-test.sh $(BUILD_DIR)/rootfs $(BUILD_DIR)/bzImage $(BUILD_DIR)/haproxy $(BUILD_DIR)/janusd $(BIN_DIR)/janusctl $(BIN_DIR)/dashboardd

# The same with the Controller's fleet set up: the node announces itself
# with no key, polls until approved, and takes the fleet's trust.
qemu-self-register-fleet-test: build dashboard-bin rootfs-build
	SELF_REGISTER_FLEET=1 ./hack/qemu-self-register-test.sh $(BUILD_DIR)/rootfs $(BUILD_DIR)/bzImage $(BUILD_DIR)/haproxy $(BUILD_DIR)/janusd $(BIN_DIR)/janusctl $(BIN_DIR)/dashboardd

# The same, installed with an enrollment token: admitted at once,
# labelled, no approval.
qemu-self-register-enroll-test: build dashboard-bin rootfs-build
	SELF_REGISTER_ENROLL=1 ./hack/qemu-self-register-test.sh $(BUILD_DIR)/rootfs $(BUILD_DIR)/bzImage $(BUILD_DIR)/haproxy $(BUILD_DIR)/janusd $(BIN_DIR)/janusctl $(BIN_DIR)/dashboardd

# The same with a Controller made before it kept its identity's CA: the
# node is provisioned with what it gives meanwhile (the CA and its first
# certificate), and registers once the Controller switched to a
# certificate the CA signs (#134).
qemu-self-register-legacy-test: build dashboard-bin rootfs-build
	SELF_REGISTER_LEGACY=1 ./hack/qemu-self-register-test.sh $(BUILD_DIR)/rootfs $(BUILD_DIR)/bzImage $(BUILD_DIR)/haproxy $(BUILD_DIR)/janusd $(BIN_DIR)/janusctl $(BIN_DIR)/dashboardd

# Scaling-provisioning follow-up: proves `janusctl image seed-controller`
# (internal/diskseed) - writes controller_address/controller_ca_cert
# directly onto an already-built disk's existing STATE partition, no
# janusd/gRPC round trip at all - by Installing a disk with NO
# Controller config (the shape a shared, generic, downloadable image
# actually has), seeding it offline, and confirming it still
# self-registers with a real dashboardd on first boot, same as
# qemu-self-register-test's own Install-time-provisioned disk does.
seed-controller-test: build dashboard-bin rootfs-build
	./hack/janusctl-seed-controller-test.sh $(BUILD_DIR)/rootfs $(BUILD_DIR)/bzImage $(BUILD_DIR)/haproxy $(BUILD_DIR)/janusd $(BIN_DIR)/janusctl $(BIN_DIR)/dashboardd

# NoCloud/cidata follow-up: proves internal/nocloud + rootfs/init's
# seedControllerFromNoCloud - a disk Installed with NO Controller at
# all, booted alongside a *separate*, locally-attached "cidata"-labeled
# volume, self-registers on its own using controller_address/
# controller_ca_cert read from that volume - the external,
# delivered-at-boot complement to seed-controller-test's embedded-at-
# generation-time approach (see internal/nocloud's own package doc).
nocloud-seed-test: build dashboard-bin rootfs-build
	./hack/nocloud-seed-test.sh $(BUILD_DIR)/rootfs $(BUILD_DIR)/bzImage $(BUILD_DIR)/haproxy $(BUILD_DIR)/janusd $(BIN_DIR)/janusctl $(BIN_DIR)/dashboardd

# Phase 3 cont'd: assembles a real Unified Kernel Image (UKI) - kernel +
# exact boot cmdline, one PE/COFF executable - via `ukify`
# (systemd-ukify), and a FAT32 ESP image with it installed at the
# UEFI-spec removable-media fallback path (image/uki/esp-image.sh, no
# mount/loop device, mtools only). root's data/hash devices are baked
# in as /dev/vdb+/dev/vdc, not /dev/vda+/dev/vdb - the ESP itself takes
# the vda slot once it's attached (see hack/qemu-uefi-boot-test.sh's own
# comment for how that was actually caught). Requires ukify
# (systemd-ukify) and mtools/dosfstools.
uki-image: kernel-build rootfs-build
	./image/uki/assemble.sh $(BUILD_DIR)/rootfs/janus.efi $(BUILD_DIR)/bzImage \
		$(BUILD_DIR)/rootfs /dev/vdb /dev/vdc
	./image/uki/esp-image.sh $(BUILD_DIR)/rootfs/esp.img $(BUILD_DIR)/rootfs/janus.efi 64

# Phase 3 cont'd: proves the UKI actually boots under *real* UEFI
# firmware (OVMF) - no QEMU -kernel/-append shortcut at all, unlike
# every other boot test here. See hack/qemu-uefi-boot-test.sh. Requires
# OVMF (package: ovmf).
qemu-uefi-boot-test: uki-image
	./hack/qemu-uefi-boot-test.sh $(BUILD_DIR)/rootfs $(BUILD_DIR)/rootfs/esp.img
