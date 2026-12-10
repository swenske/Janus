#!/usr/bin/env bash
# release-compare.sh PUBLISHED BUILD - a release's published assets
# against the same tag rebuilt elsewhere: PUBLISHED is a directory holding
# the release's files (gh release download, or curl), BUILD the rebuild's
# build/ directory, made with
#
#   VERSION=<tag> make schematic-inputs release-images janusctl-deb terraform-provider-dist
#
# (docs/private-cloud/own-builds.md). Every file must be the same bytes,
# but the signatures: a UKI is compared without its Authenticode
# signature and the PE checksum signing rewrites; a disk image (qcow2,
# VMDK, ISO) partition by partition, its EFI System Partitions file by
# file, their UKIs without signatures. One line per file: SAME, DIFFERS,
# or NOT BUILT (security.json and sbom.cdx.json describe the release
# against its predecessor and controller-image.txt names a pushed image:
# no build makes them). Fails when a file differs or nothing was compared.
# Needs python3, and for disk images qemu-img, sgdisk and mtools.
set -euo pipefail
export PATH="$PATH:/usr/sbin:/sbin"

PUB="${1:?usage: $0 <published-dir> <build-dir>}"
BUILD="${2:?usage: $0 <published-dir> <build-dir>}"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# built NAME - where the rebuild keeps the release's file NAME.
built() {
  case "$1" in
  rootfs.squashfs | rootfs.squashfs.sha256 | rootfs.verity | uki-?.efi) echo "$BUILD/release/$1" ;;
  *.qcow2 | *.vmdk | *.iso) echo "$BUILD/$1" ;;
  janusctl_*.deb) echo "$BUILD/deb/$1" ;;
  terraform-provider-janus_*) echo "$BUILD/terraform-provider/$1" ;;
  *) echo "$BUILD/inputs/$1" ;;
  esac
}

# efi_same A B - the same EFI binary once neither carries a signature.
efi_same() {
  python3 -I - "$1" "$2" <<'EOF'
import struct, sys

def unsigned(path):
    b = bytearray(open(path, "rb").read())
    pe = struct.unpack_from("<I", b, 0x3C)[0]
    opt = pe + 24
    dirs = opt + (96 if struct.unpack_from("<H", b, opt)[0] == 0x10B else 112)
    sec = dirs + 4 * 8  # IMAGE_DIRECTORY_ENTRY_SECURITY
    off, _ = struct.unpack_from("<II", b, sec)
    if off:
        del b[off:]
    struct.pack_into("<II", b, sec, 0, 0)
    struct.pack_into("<I", b, opt + 64, 0)  # CheckSum
    return bytes(b)

sys.exit(0 if unsigned(sys.argv[1]) == unsigned(sys.argv[2]) else 1)
EOF
}

# raw IMAGE OUT - IMAGE as a raw disk.
raw() { qemu-img convert -O raw "$1" "$2"; }

# disk_same A B - two disk images: the same partition table, the same
# bytes outside their EFI System Partitions, the same files on those, the
# EFI binaries compared without signatures.
disk_same() {
  raw "$1" "$WORK/a.raw" || return 1
  raw "$2" "$WORK/b.raw" || return 1
  # sgdisk -p: Number, Start, End, Size (two words), Code, Name.
  if [ "$(sgdisk -p "$WORK/a.raw" 2>/dev/null | grep -v '^Disk ')" != "$(sgdisk -p "$WORK/b.raw" 2>/dev/null | grep -v '^Disk ')" ]; then
    echo "    the partition tables differ" >&2
    return 1
  fi
  mapfile -t esps < <(sgdisk -p "$WORK/a.raw" 2>/dev/null | awk '$6 == "EF00" {print $2, $3}')
  # Everything but the ESPs, byte for byte.
  python3 -I - "$WORK/a.raw" "$WORK/b.raw" "${esps[@]}" <<'EOF' || return 1
import hashlib, sys
a, b, *esps = sys.argv[1:]
skip = [(int(s) * 512, (int(e) + 1) * 512) for s, e in (x.split() for x in esps)]
def digest(path):
    h, pos = hashlib.sha256(), 0
    with open(path, "rb") as f:
        while chunk := f.read(1 << 20):
            buf = bytearray(chunk)
            for s, e in skip:
                lo, hi = max(s, pos), min(e, pos + len(buf))
                if lo < hi:
                    buf[lo - pos:hi - pos] = bytes(hi - lo)
            h.update(buf)
            pos += len(chunk)
    return h.digest()
if digest(a) != digest(b):
    print("    the bytes outside the EFI System Partitions differ", file=sys.stderr)
    sys.exit(1)
EOF
  local esp start files f
  for esp in "${esps[@]}"; do
    start=${esp%% *}
    files=$(mdir -i "$WORK/a.raw@@$((start * 512))" -/ -b ::/ | sort)
    if [ "$files" != "$(mdir -i "$WORK/b.raw@@$((start * 512))" -/ -b ::/ | sort)" ]; then
      echo "    the EFI System Partition at sector $start holds other files" >&2
      return 1
    fi
    while IFS= read -r f; do
      case "$f" in */) continue ;; esac
      rm -f "$WORK/a.f" "$WORK/b.f"
      mcopy -n -i "$WORK/a.raw@@$((start * 512))" "$f" "$WORK/a.f"
      mcopy -n -i "$WORK/b.raw@@$((start * 512))" "$f" "$WORK/b.f"
      case "${f^^}" in
      *.EFI) efi_same "$WORK/a.f" "$WORK/b.f" ;;
      *) cmp -s "$WORK/a.f" "$WORK/b.f" ;;
      esac || {
        echo "    ${f#::} differs" >&2
        return 1
      }
    done <<<"$files"
  done
  rm -f "$WORK/a.raw" "$WORK/b.raw"
}

same=0 bad=0
for p in "$PUB"/*; do
  name=$(basename "$p")
  case "$name" in
  security.json | sbom.cdx.json | controller-image.txt)
    echo "NOT BUILT $name"
    continue
    ;;
  esac
  b=$(built "$name")
  if ! [ -e "$b" ]; then
    echo "NOT BUILT $name"
    continue
  fi
  case "$name" in
  *.efi) check=efi_same ;;
  *.qcow2 | *.vmdk | *.iso) check=disk_same ;;
  *) check="cmp -s" ;;
  esac
  if $check "$p" "$b"; then
    echo "SAME      $name"
    same=$((same + 1))
  else
    echo "DIFFERS   $name"
    bad=$((bad + 1))
  fi
done
echo "$same the same, $bad different"
[ "$bad" -eq 0 ] && [ "$same" -gt 0 ]
