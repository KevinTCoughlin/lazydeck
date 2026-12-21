#!/usr/bin/env bash
set -euo pipefail

readonly REPO="kevintcoughlin/lazydeck"
readonly PREFIX="${PREFIX:-${HOME}/.local}"
readonly INSTALL_DIR="${INSTALL_DIR:-${LAZYDECK_INSTALL_DIR:-${PREFIX}/bin}}"
readonly DATA_DIR="${LAZYDECK_DATA_DIR:-${PREFIX}/share/lazydeck}"

version="${VERSION:-${1:-latest}}"
version="${version#v}"

case "${INSTALL_DIR}:${DATA_DIR}" in
  /*:/*) ;;
  *)
    echo "lazydeck: INSTALL_DIR and data directory must be absolute paths" >&2
    exit 1
    ;;
esac
if [[ "${INSTALL_DIR}" == "/" || "${DATA_DIR}" == "/" ]]; then
  echo "lazydeck: refusing to install directly into the filesystem root" >&2
  exit 1
fi

case "$(uname -s)" in
  Darwin) goos="darwin" ;;
  Linux) goos="linux" ;;
  *)
    echo "lazydeck: unsupported OS (only macOS and Linux are published)" >&2
    exit 1
    ;;
esac

case "$(uname -m)" in
  arm64|aarch64) goarch="arm64" ;;
  x86_64|amd64) goarch="amd64" ;;
  *)
    echo "lazydeck: unsupported architecture" >&2
    exit 1
    ;;
esac

for command in curl tar uv; do
  if ! command -v "${command}" >/dev/null 2>&1; then
    echo "lazydeck: required command not found: ${command}" >&2
    exit 1
  fi
done

if [[ "${version}" == "latest" ]]; then
  version="$(
    curl --proto '=https' --tlsv1.2 --fail --location --silent --show-error \
      "https://api.github.com/repos/${REPO}/releases/latest" |
      sed -nE 's/.*"tag_name":[[:space:]]*"v?([^"]+)".*/\1/p' |
      head -n 1
  )"
  if [[ -z "${version}" ]]; then
    echo "lazydeck: could not determine the latest release" >&2
    exit 1
  fi
fi

# Validate the resolved tag as well as explicit VERSION values.
if [[ ! "${version}" =~ ^[0-9A-Za-z._-]+$ ]]; then
  echo "lazydeck: invalid VERSION ${version}" >&2
  exit 1
fi

# `nightly` is a rolling prerelease rebuilt from main; its tag is not
# v-prefixed and its asset names carry the snapshot version, which is read
# back from checksums.txt below.
release_tag="v${version}"
if [[ "${version}" == "nightly" ]]; then
  release_tag="nightly"
fi
readonly release_tag
readonly base_url="${LAZYDECK_RELEASE_BASE_URL:-https://github.com/${REPO}/releases/download/${release_tag}}"
curl_args=(--fail --location --silent --show-error)
case "${base_url}" in
  https://*)
    curl_args+=(--proto '=https' --tlsv1.2)
    ;;
  file://*|/*)
    if [[ -z "${LAZYDECK_RELEASE_BASE_URL:-}" ]]; then
      echo "lazydeck: release base URL must use https://" >&2
      exit 1
    fi
    ;;
  *)
    echo "lazydeck: unsupported release base URL scheme: ${base_url}" >&2
    exit 1
    ;;
esac
tmp="$(mktemp -d)"
new_binary=""
new_runtime=""
old_binary=""
old_runtime=""
committed=false
binary_replaced=false
runtime_replaced=false

cleanup() {
  if [[ "${committed}" != true ]]; then
    if [[ "${binary_replaced}" == true ]]; then
      rm -f -- "${INSTALL_DIR}/lazydeck"
    fi
    if [[ -n "${old_binary}" && -e "${old_binary}" ]]; then
      mv -- "${old_binary}" "${INSTALL_DIR}/lazydeck"
    fi
    if [[ "${runtime_replaced}" == true ]]; then
      rm -rf -- "${DATA_DIR}/python"
    fi
    if [[ -n "${old_runtime}" && -e "${old_runtime}" ]]; then
      mv -- "${old_runtime}" "${DATA_DIR}/python"
    fi
  fi
  [[ -z "${new_binary}" || ! -e "${new_binary}" ]] || rm -f -- "${new_binary}"
  [[ -z "${new_runtime}" || ! -e "${new_runtime}" ]] || rm -rf -- "${new_runtime}"
  rm -rf -- "${tmp}"
}
trap cleanup EXIT

curl "${curl_args[@]}" "${base_url}/checksums.txt" -o "${tmp}/checksums.txt"
# Pick exactly one archive before downloading it. Nightly snapshots embed
# their build version in the filename, so the tag alone cannot identify it.
suffix="_${goos}_${goarch}.tar.gz"
asset=""
expected=""
while read -r digest name extra || [[ -n "$digest" ]]; do
  name="${name#\*}"
  if [[ "$release_tag" == nightly ]]; then
    [[ "$name" == lazydeck_*"$suffix" ]] || continue
  else
    [[ "$name" == "lazydeck_${version}${suffix}" ]] || continue
  fi
  if [[ -n "$asset" ]]; then
    echo "lazydeck: multiple ${goos}/${goarch} archives in checksums.txt" >&2
    exit 1
  fi
  candidate="${name#lazydeck_}"
  candidate="${candidate%"$suffix"}"
  if [[ ! "$candidate" =~ ^[0-9A-Za-z._-]+$ || ! "$digest" =~ ^[0-9a-f]{64}$ || -n "$extra" ]]; then
    echo "lazydeck: invalid archive entry in checksums.txt" >&2
    exit 1
  fi
  asset="$name"
  expected="$digest"
  version="$candidate"
done < "${tmp}/checksums.txt"
if [[ -z "$asset" ]]; then
  echo "lazydeck: no ${goos}/${goarch} archive for ${release_tag} in checksums.txt" >&2
  exit 1
fi

echo "lazydeck: downloading v${version} for ${goos}/${goarch}"
curl "${curl_args[@]}" "${base_url}/${asset}" -o "${tmp}/${asset}"

if command -v sha256sum >/dev/null 2>&1; then
  actual="$(sha256sum "${tmp}/${asset}" | awk '{print $1}')"
else
  actual="$(shasum -a 256 "${tmp}/${asset}" | awk '{print $1}')"
fi
if [[ "${actual}" != "${expected}" ]]; then
  echo "lazydeck: checksum verification failed for ${asset}" >&2
  exit 1
fi

validate_archive() (
  # Use tar's escaped output and prevent environment options from changing
  # what it lists. Read both listings to completion before interpreting them.
  unset TAR_OPTIONS
  export LC_ALL=C
  tar -Ptzf "$1" > "${tmp}/members" &&
    tar --numeric-owner -Ptvzf "$1" > "${tmp}/member-details" &&
    awk -v members="${tmp}/members" '
      function reject(reason) {
        print "lazydeck: release archive contains " reason
        failed = 1
        exit 1
      }
      {
        type = substr($1, 1, 1)
        if (type != "-" && type != "d")
          reject("an unsupported member type")

        # GNU tar combines uid/gid; BSD tar has separate columns and a
        # link count. A hardlink may also have a "link to" trailer.
        if ($2 ~ /^-?[0-9]+\/-?[0-9]+$/)
          columns = 6
        else if ($2 ~ /^[0-9]+$/ && $3 ~ /^-?[0-9]+$/ && $4 ~ /^-?[0-9]+$/)
          columns = 9
        else
          reject("unrecognized member metadata")
        if ((getline path < members) != 1 || NF != columns || $NF != path)
          reject("an unsafe path or unsupported member metadata")

        # Release names use portable ASCII. Reject whitespace, backslash
        # escapes, and aliases rather than decoding or rewriting them.
        if (type == "d")
          sub(/\/$/, "", path)
        if (path !~ /^[A-Za-z0-9._-]+(\/[A-Za-z0-9._-]+)*$/ ||
            path ~ /(^|\/)\.\.?($|\/)/)
          reject("an unsafe path")

        # Track implicit parent directories too, including their spelling.
        key = tolower(path)
        if (key in entries)
          reject("a duplicate destination")
        entries[key] = type
        count = split(path, parts, "/")
        prefix = ""
        for (i = 1; i <= count; i++) {
          prefix = prefix (i == 1 ? "" : "/") parts[i]
          key = tolower(prefix)
          if (key in spelling && spelling[key] != prefix)
            reject("a case-insensitive destination collision")
          spelling[key] = prefix
          if (i < count) {
            if (key in entries && entries[key] == "-")
              reject("a file used as a directory")
            parents[key] = 1
          } else if (type == "-" && key in parents) {
            reject("a file used as a directory")
          }
        }
      }
      END {
        if (!failed && (NR == 0 || (getline path < members) != 0))
          reject("an incomplete member listing")
      }
    ' "${tmp}/member-details" >&2
)

if ! validate_archive "${tmp}/${asset}"; then
  echo "lazydeck: release archive failed preflight" >&2
  exit 1
fi
mkdir -p "${tmp}/release"
(unset TAR_OPTIONS; LC_ALL=C tar -xzf "${tmp}/${asset}" -C "${tmp}/release")

for required in lazydeck python/cli.py python/pyproject.toml python/uv.lock; do
  if [[ ! -f "${tmp}/release/${required}" ]]; then
    echo "lazydeck: release archive is missing ${required}" >&2
    exit 1
  fi
done

"${tmp}/release/lazydeck" version >/dev/null
if ! UV_PROJECT_ENVIRONMENT="${tmp}/venv" \
  uv sync --frozen --no-dev --project "${tmp}/release/python" --quiet; then
  echo "lazydeck: could not provision the Python bridge (needs network access and Python 3.10+)." >&2
  echo "lazydeck: if uv found no Python, install python3 from your distro or run 'uv python install 3.12'." >&2
  echo "lazydeck: distro-packaged uv (e.g. Fedora's) disables automatic Python downloads." >&2
  exit 1
fi
"${tmp}/venv/bin/python" "${tmp}/release/python/cli.py" --help >/dev/null

install -d "${INSTALL_DIR}" "${DATA_DIR}"
new_binary="${INSTALL_DIR}/.lazydeck.new.$$"
new_runtime="${DATA_DIR}/.python.new.$$"
install -m 0755 "${tmp}/release/lazydeck" "${new_binary}"
cp -R "${tmp}/release/python" "${new_runtime}"

if [[ -e "${INSTALL_DIR}/lazydeck" ]]; then
  old_binary="${INSTALL_DIR}/.lazydeck.old.$$"
  mv -- "${INSTALL_DIR}/lazydeck" "${old_binary}"
fi
mv -- "${new_binary}" "${INSTALL_DIR}/lazydeck"
new_binary=""
binary_replaced=true

if [[ -e "${DATA_DIR}/python" ]]; then
  old_runtime="${DATA_DIR}/.python.old.$$"
  mv -- "${DATA_DIR}/python" "${old_runtime}"
fi
mv -- "${new_runtime}" "${DATA_DIR}/python"
new_runtime=""
runtime_replaced=true

committed=true
[[ -z "${old_binary}" || ! -e "${old_binary}" ]] || rm -f -- "${old_binary}"
[[ -z "${old_runtime}" || ! -e "${old_runtime}" ]] || rm -rf -- "${old_runtime}"

echo "lazydeck: installed v${version} to ${INSTALL_DIR}/lazydeck"
echo "lazydeck: installed Python runtime to ${DATA_DIR}/python"
