#!/usr/bin/env bash
# Exercise install.sh offline. Use real tar and SHA-256, stub only downloads
# and uv, and keep an existing install in place for all failure cases.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf -- "$work"' EXIT
export PREFIX="$work/install space" LAZYDECK_RELEASE_BASE_URL="$work/downloads"
unset INSTALL_DIR LAZYDECK_INSTALL_DIR LAZYDECK_DATA_DIR
mkdir -p "$work/bin" "$work/archive/python" "$LAZYDECK_RELEASE_BASE_URL"
export PATH="$work/bin:$PATH"
cat > "$work/bin/curl" <<'STUB'
#!/usr/bin/env bash
set -eu
while [[ $1 == --* ]]; do shift; done
if [[ $1 == https://api.github.com/* ]]; then
  printf '{"tag_name":"v1.2.3"}\n'
  exit
fi
[[ $2 == -o ]]
cp "$1" "$3"
STUB
cat > "$work/bin/uv" <<'STUB'
#!/usr/bin/env bash
set -eu
mkdir -p "$UV_PROJECT_ENVIRONMENT/bin"
ln -s /bin/sh "$UV_PROJECT_ENVIRONMENT/bin/python"
STUB
printf '#!/bin/sh\necho fixture\n' > "$work/archive/lazydeck"
chmod +x "$work/archive/lazydeck" "$work/bin/"*
touch "$work/archive/python/"{cli.py,pyproject.toml,uv.lock}
case "$(uname -s)" in Linux) os=linux ;; Darwin) os=darwin ;; *) exit 1 ;; esac
case "$(uname -m)" in arm64|aarch64) arch=arm64 ;; x86_64|amd64) arch=amd64 ;; *) exit 1 ;; esac
suffix="_${os}_${arch}.tar.gz"
stable="lazydeck_1.2.3$suffix"
nightly="lazydeck_1.2.4-nightly.abcdef$suffix"
cd "$LAZYDECK_RELEASE_BASE_URL"
tar -czf "$stable" -C "$work/archive" lazydeck python
cp "$stable" "$nightly"
if command -v sha256sum >/dev/null; then
  digest=$(sha256sum "$stable" | awk '{print $1}')
else
  digest=$(shasum -a 256 "$stable" | awk '{print $1}')
fi
printf '%s  %s\n' "$digest" "$stable" > checksums.txt
VERSION=latest bash "$root/install.sh"
printf '%s  %s.sbom.json\n%s *%s' "$digest" "$nightly" "$digest" "$nightly" > checksums.txt
VERSION=nightly bash "$root/install.sh"
[[ $("$PREFIX/bin/lazydeck") == fixture ]]
runtime="$PREFIX/share/lazydeck/python"
[[ -f "$runtime/cli.py" ]]
touch "$runtime/keep"

reject() {
  local version="$1" message="$2"
  if VERSION="$version" bash "$root/install.sh" > "$work/log" 2>&1; then
    echo "Unexpected success for $message" >&2
    exit 1
  fi
  grep -Fq "$message" "$work/log" || { cat "$work/log" >&2; exit 1; }
  [[ -f "$runtime/keep" && $("$PREFIX/bin/lazydeck") == fixture ]]
}
printf '%s  %s\n' "$digest" "$nightly" > checksums.txt
reject 1.2.3 "no $os/$arch archive"
printf '%s  %s\n' "$digest" "$stable" >> checksums.txt
reject nightly 'multiple'
printf '%s  %s\n' "$digest" "$stable" "$digest" "$stable" > checksums.txt
reject 1.2.3 'multiple'
printf '%s  lazydeck_dir/file%s\n' "$digest" "$suffix" > checksums.txt
reject nightly 'invalid archive entry'
printf 'bad  %s\n' "$stable" > checksums.txt
reject 1.2.3 'invalid archive entry'
printf '%064d  %s\n' 0 "$stable" > checksums.txt
reject v1.2.3 'checksum verification failed'
# A valid digest alone does not make absolute archive paths safe.
tar -Pczf "$stable" "$work/archive/lazydeck"
if command -v sha256sum >/dev/null; then
  sha256sum "$stable" > checksums.txt
else
  shasum -a 256 "$stable" > checksums.txt
fi
reject 1.2.3 'unsafe path'
echo 'Installer tests passed'
