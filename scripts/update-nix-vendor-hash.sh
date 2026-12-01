#!/usr/bin/env bash
# Point flake.nix vendorHash at the buildGoModule fixed-output hash.
#
# buildGoModule vendors modules in a fixed-output derivation. A go.sum change
# (a Dependabot gomod bump) invalidates vendorHash, and `nix build` stops with
# "hash mismatch" and a "got:" line. This script builds the flake, writes that
# hash when Nix reports one, and builds once more so a bad parse is not left
# in the tree.
#
# Usage: scripts/update-nix-vendor-hash.sh [REPO_ROOT]
# Exits 0 when the hash already matched or flake.nix was updated and verified.
# Exits 1 when the build failed for some other reason.
set -euo pipefail

ROOT="$(cd "${1:-$(dirname "${BASH_SOURCE[0]}")/..}" && pwd)"
readonly ROOT
if [[ -z "${ROOT}" || ! -d "${ROOT}" ]]; then
  echo "update-nix-vendor-hash: repository root not found" >&2
  exit 1
fi
cd "${ROOT}"

flake="${ROOT}/flake.nix"
if [[ ! -f "${flake}" ]]; then
  echo "update-nix-vendor-hash: ${flake} not found" >&2
  exit 1
fi

current="$(
  awk '
    /vendorHash = "sha256-/ {
      if (match($0, /sha256-[A-Za-z0-9+/]+=+/)) {
        print substr($0, RSTART, RLENGTH)
        found++
      }
    }
    END { if (found != 1) exit 1 }
  ' "${flake}"
)" || {
  echo "update-nix-vendor-hash: expected exactly one vendorHash in flake.nix" >&2
  exit 1
}

nix_build() {
  nix --extra-experimental-features 'nix-command flakes' \
    build --print-build-logs --no-link .#
}

hash_from_log() {
  local log="$1"
  local got
  got="$(printf '%s\n' "${log}" | awk '
    function sri(line) {
      if (match(line, /sha256-[A-Za-z0-9+/]+=+/)) {
        return substr(line, RSTART, RLENGTH)
      }
      return ""
    }
    /go-modules/ { mods = 1 }
    mods && /got:/ {
      h = sri($0)
      if (h != "") {
        print h
        exit
      }
    }
  ')"
  if [[ -n "${got}" ]]; then
    printf '%s\n' "${got}"
    return 0
  fi
  printf '%s\n' "${log}" | awk '
    /got:/ && match($0, /sha256-[A-Za-z0-9+/]+=+/) {
      h = substr($0, RSTART, RLENGTH)
    }
    END { if (h != "") print h }
  '
}

echo "update-nix-vendor-hash: current vendorHash ${current}"
set +e
log="$(nix_build 2>&1)"
status=$?
set -e
printf '%s\n' "${log}"
if [[ "${status}" -eq 0 ]]; then
  echo "update-nix-vendor-hash: vendorHash already matches"
  exit 0
fi

got="$(hash_from_log "${log}")"
if [[ -z "${got}" ]]; then
  echo "update-nix-vendor-hash: nix build failed without a vendorHash mismatch" >&2
  exit 1
fi
if [[ ! "${got}" =~ ^sha256-[A-Za-z0-9+/]+=+$ ]]; then
  echo "update-nix-vendor-hash: refusing unexpected hash ${got}" >&2
  exit 1
fi
if [[ "${got}" == "${current}" ]]; then
  echo "update-nix-vendor-hash: nix reported the current hash; the build failed for another reason" >&2
  exit 1
fi

tmp="$(mktemp)"
trap 'rm -f -- "${tmp}"' EXIT
awk -v old="${current}" -v new="${got}" '
  BEGIN {
    needle = "vendorHash = \"" old "\""
    replacement = "vendorHash = \"" new "\""
  }
  !done && index($0, needle) {
    i = index($0, needle)
    $0 = substr($0, 1, i - 1) replacement substr($0, i + length(needle))
    done = 1
  }
  { print }
  END { if (!done) exit 1 }
' "${flake}" > "${tmp}"
mv "${tmp}" "${flake}"
trap - EXIT

echo "update-nix-vendor-hash: updated vendorHash to ${got}"
echo "update-nix-vendor-hash: verifying"
nix_build
echo "update-nix-vendor-hash: verified"
