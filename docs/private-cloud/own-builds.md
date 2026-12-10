# Building and signing Janus yourself

How an organization rebuilds a Janus release from its tag on its own
machines, checks that it is the published release byte for byte, then
signs it with its own key and serves it to its nodes - without the
project's runners, keys or servers.

A release is reproducible: the same tag gives the same bytes on any
machine. What the project's CI publishes is what anyone can build, and
anyone can check that it is. The signatures alone can't be rebuilt -
they need the key - so the check compares everything else, the UKIs
without their signature.

## What a release is made of

| Assets | Made by | Rebuilt the same |
|---|---|---|
| The update bundle: `rootfs.squashfs`, `.sha256`, `rootfs.verity`, `uki-a.efi`, `uki-b.efi` | `make release-images` | yes; the UKIs once their signature is taken off |
| The images: `janus.qcow2`, `janus-kvm.qcow2` | `make release-images` | yes outside their EFI System Partition; its UKIs once their signature is taken off |
| The image factory's inputs: `rootfs-base-amd64.tar`, `haproxy-*-amd64.tar`, `kernel-*-amd64`, `extension-*-amd64.tar`, `schematic-catalog.json` | `make schematic-inputs` | yes |
| `janusctl_*.deb` | `make janusctl-deb` | yes |
| The Terraform provider: `terraform-provider-janus_*` | `make terraform-provider-dist` | yes |
| The Controller's image (Docker Hub) | `make dashboard-image` | not checked here |
| `security.json`, `sbom.cdx.json` | `hack/upstream`, from the previous release and GitHub's data | not a build: they describe the release |

## The build machine

A Debian 13 amd64 machine (a virtual machine does) with Docker, the Go
release `go.mod` names, and the packages the project's runners install
(`.github/actions/runner-setup/action.yml`):

```sh
apt-get install make qemu-system-x86 qemu-utils squashfs-tools cryptsetup-bin \
  e2fsprogs gdisk ovmf systemd-ukify mtools dosfstools sbsigntool \
  python3-virt-firmware xorriso ipxe qemu-system-arm crossbuild-essential-arm64 \
  qemu-efi-aarch64 unzip openssh-client jq
```

The user building is in the `docker` group, and in `kvm` to run the
boot tests. The build downloads what `versions.mk` pins - the kernel,
HAProxy and every other upstream, each checked against its SHA-256 -
the Go modules `go.sum` lists, and base images by digest: a proxy or a
mirror of those works, nothing else is fetched. How the project's own
runners are set up - LXC containers on Proxmox VE - is [CI
runners](../ci-runners.md).

## Rebuilding a release

From a clean clone of the release's tag:

```sh
git clone --branch v2026.12.10-5 https://github.com/swenske/Janus
cd Janus
export VERSION=v2026.12.10-5
make schematic-inputs release-images janusctl-deb terraform-provider-dist
```

- **A clean tree.** Go records in every binary whether the tree it was
  built from had changes: a single modified file gives other bytes.
- **`VERSION` pinned**, as the project's CI does: on the tag, `git
  describe` says the same, but not on a branch carrying a commit of
  yours.
- Releases up to v2026.12.10-5 built the same bytes only with **umask
  022** - `umask 022` first: Debian gives a user with a group of their
  own 0002 - and with `schematic-inputs` **before** `release-images`;
  later ones build the same whatever the umask and the order.

The files land in `build/release/`, `build/` (the images),
`build/inputs/`, `build/deb/` and `build/terraform-provider/`.

## Checking it against the published release

Download the release's files, then compare:

```sh
mkdir published
gh release download v2026.12.10-5 -R swenske/Janus -D published
hack/release-compare.sh published build
```

Without `gh`, GitHub's API lists them:

```sh
curl -sSf https://api.github.com/repos/swenske/Janus/releases/tags/v2026.12.10-5 |
  python3 -c 'import json, sys; [print(a["browser_download_url"]) for a in json.load(sys.stdin)["assets"]]' |
  (cd published && xargs -n1 curl -sSfLO)
```

`hack/release-compare.sh` came after v2026.12.10-5: to check that
release or an older one, run it from a newer checkout. It prints one
line per file and fails when one differs:

```text
SAME      extension-bird-amd64.tar
...
SAME      janus-kvm.qcow2
SAME      janus.qcow2
...
SAME      rootfs.squashfs
NOT BUILT sbom.cdx.json
...
SAME      uki-a.efi
SAME      uki-b.efi
28 the same, 0 different
```

A UKI counts as the same when it matches the published one without its
Authenticode signature and without the PE checksum signing rewrites. A
disk image counts as the same when its partition table and every byte
outside its EFI System Partitions match, and its EFI System Partitions
hold the same files, their UKIs compared that way. A release that
passes was built from its tag and nothing else: you can serve the
published files themselves, or your own build, unsigned or signed with
your key.

## Signing with your own key

Nodes only take an update whose UKIs are signed by a key their janusd
trusts (`internal/releasetrust`): the project's, built into every
release. To publish updates of your own - a release you rebuilt,
your patches -, your nodes must trust your key too.

1. **A key**: RSA (the check verifies RSA signatures), 4096 bits, made
   once and kept where your other signing keys are -
   `image/secureboot/gen-production-key.sh DIR` makes one, with a
   20-year self-signed certificate. The certificate isn't secret.
2. **Your branch**: the release's tag plus one commit adding your
   certificate (PEM) to `internal/releasetrust/certs/`. Your janusd then
   trusts both keys: your nodes can take a project release too. To
   trust yours alone, also put your certificate in place of
   `image/secureboot/production-cert.pem` - a test requires that one
   among the trusted certificates.
3. **Your build**, the key given to the build:

   ```sh
   export VERSION=v2026.12.10-5
   make schematic-inputs release-images janusctl-deb \
     SIGNING_KEY=/path/to/key.pem SIGNING_CERT=/path/to/cert.pem
   hack/uki-verify.sh /path/to/cert.pem $(make -s release-image-files)
   ```

   `hack/uki-verify.sh` checks every UKI on the images' EFI System
   Partitions, `sbverify --cert` the bundle's.
4. **Your nodes**: a node trusts your key once it runs your build. Install
   new nodes from your images; a node installed from the project's
   takes your first bundle with `janusctl lifecycle upgrade
   -insecure-skip-signature-check` - once, by hand - or is reinstalled.
5. **Secure Boot**, if your nodes boot with it: your certificate in
   their firmware's `db` - [Secure Boot](../guide/secure-boot.md). The
   Controller's machines get it from `dashboardd -secure-boot-certs`
   ([from the Controller](../guide/secure-boot.md#from-the-controller)).

A build with a commit of yours isn't the published release any more:
compare the tag's own rebuild first, then review your commits.

## Serving your releases

A node updates from any HTTP server holding a bundle's five files under
one directory - `janusctl lifecycle upgrade https://releases.example.net/v2026.12.10-5/`
([updates](../guide/updates.md#with-janusctl)) - or from a bundle
streamed by `janusctl lifecycle upload-release`. A Controller learns
about releases from GitHub's API; `-releases-url` (or
`JANUS_CONTROLLER_RELEASES_URL`) points it at a server answering in the
same format: a list of releases, newest first, each with its
`tag_name`, `name`, `html_url`, `published_at`, `prerelease`, `draft`
and `assets` (`name`, `browser_download_url`).

## In GitLab CI

A pipeline in your GitLab mirror of the repository, on a shell runner
of the build machine above: each project tag is rebuilt and compared;
your own tags - `acme/v2026.12.10-5`, the release's tag plus your
certificate - are built and signed with a protected file variable.

```yaml
stages: [verify, build]

variables:
  GIT_DEPTH: "0"

verify-release:
  stage: verify
  tags: [janus-build]
  rules:
    - if: $CI_COMMIT_TAG =~ /^v\d{4}\.\d{2}\.\d{2}(-\d+)?$/
  script:
    - umask 022
    - export VERSION=$CI_COMMIT_TAG
    - make schematic-inputs release-images janusctl-deb terraform-provider-dist
    - mkdir published
    - curl -sSf "https://api.github.com/repos/swenske/Janus/releases/tags/$CI_COMMIT_TAG" |
      python3 -c 'import json, sys; [print(a["browser_download_url"]) for a in json.load(sys.stdin)["assets"]]' |
      (cd published && xargs -n1 curl -sSfLO)
    - hack/release-compare.sh published build

build-signed:
  stage: build
  tags: [janus-build]
  rules:
    - if: $CI_COMMIT_TAG =~ /^acme\//
  script:
    - umask 022
    - export VERSION=${CI_COMMIT_TAG#acme/}
    - make schematic-inputs release-images janusctl-deb
      SIGNING_KEY="$RELEASE_KEY" SIGNING_CERT=internal/releasetrust/certs/acme.pem
    - hack/uki-verify.sh internal/releasetrust/certs/acme.pem $(make -s release-image-files)
  artifacts:
    paths: [build/release/, build/janus.qcow2, build/janus-kvm.qcow2, build/deb/]
```

`RELEASE_KEY` is a variable of type file, protected and masked, and
`acme/*` a protected tag: only a maintainer's tag reaches the key. A
pull mirror starts pipelines for the tags it brings when GitLab's
mirror setting "Trigger pipelines for mirror updates" is on.
