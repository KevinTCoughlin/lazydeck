#!/usr/bin/env bash
# Exercise install.sh offline with real tar and SHA-256. Python generates
# fixtures with member names and types that are hard to create portably.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf -- "$work"' EXIT
export PREFIX="$work/install space" LAZYDECK_RELEASE_BASE_URL="$work/downloads"
export TMPDIR="$work/tmp" calls="$work/calls"
real_tar="$(command -v tar)"
export real_tar
unset INSTALL_DIR LAZYDECK_INSTALL_DIR LAZYDECK_DATA_DIR
mkdir -p "$work/bin" "$work/archive/python" "$work/fixtures" "$TMPDIR" "$LAZYDECK_RELEASE_BASE_URL"
export PATH="$work/bin:$PATH"
cat > "$work/bin/curl" <<'STUB'
#!/usr/bin/env bash
set -eu
while [[ $1 == --* ]]; do
  if [[ $1 == --proto ]]; then
    shift 2
  else
    shift
  fi
done
if [[ $1 == https://api.github.com/* ]]; then
  printf '{"tag_name":"v1.2.3"}\n'
  exit
fi
[[ $2 == -o ]]
cp "$1" "$3"
STUB
cat > "$work/bin/tar" <<'STUB'
#!/usr/bin/env bash
set -eu
if [[ $1 == -xzf ]]; then
  echo extract >> "$calls"
fi
exec "$real_tar" "$@"
STUB
cat > "$work/bin/uv" <<'STUB'
#!/usr/bin/env bash
set -eu
echo uv >> "$calls"
[[ $1 == sync && $2 == --frozen && $3 == --no-dev && $4 == --project && $6 == --quiet ]]
[[ ${FAIL_UV:-0} == 0 ]] || exit 1
mkdir -p "$UV_PROJECT_ENVIRONMENT/bin"
ln -s /bin/sh "$UV_PROJECT_ENVIRONMENT/bin/python"
STUB
cat > "$work/archive/lazydeck" <<'STUB'
#!/bin/sh
echo binary >> "$calls"
echo fixture
STUB
chmod +x "$work/archive/lazydeck" "$work/bin/"*
touch "$work/archive/python/"{cli.py,pyproject.toml,uv.lock}
touch "$work/archive/README.md"
case "$(uname -s)" in Linux) os=linux ;; Darwin) os=darwin ;; *) exit 1 ;; esac
case "$(uname -m)" in arm64|aarch64) arch=arm64 ;; x86_64|amd64) arch=amd64 ;; *) exit 1 ;; esac
suffix="_${os}_${arch}.tar.gz"
stable="lazydeck_1.2.3$suffix"
nightly="lazydeck_1.2.4-nightly.abcdef$suffix"
cd "$LAZYDECK_RELEASE_BASE_URL"
# GoReleaser lists regular files; their parent directories are implicit.
tar -czf "$stable" -C "$work/archive" README.md python/cli.py python/pyproject.toml python/uv.lock lazydeck
cp "$stable" "$nightly"
checksum() {
  if command -v sha256sum >/dev/null; then
    sha256sum "$1"
  else
    shasum -a 256 "$1"
  fi
}
digest=$(checksum "$stable" | awk '{print $1}')
printf '%s  %s\n' "$digest" "$stable" > checksums.txt
VERSION=latest bash "$root/install.sh"
printf '%s  %s.sbom.json\n%s *%s' "$digest" "$nightly" "$digest" "$nightly" > checksums.txt
VERSION=nightly bash "$root/install.sh"
[[ $("$PREFIX/bin/lazydeck") == fixture ]]
runtime="$PREFIX/share/lazydeck/python"
[[ -f "$runtime/cli.py" ]]
touch "$runtime/keep"
printf '\n# Previous installed binary\n' >> "$PREFIX/bin/lazydeck"
cp -R "$PREFIX" "$work/previous"
mkdir "$work/outside"
printf 'untouched\n' > "$work/outside/keep"
cp -R "$work/outside" "$work/sentinels"
cp "$stable" "$work/valid.tar.gz"

reject() {
  local version="$1" message="$2" fixture="${3:-$2}" expected_calls="${4:-}"
  : > "$calls"
  if VERSION="$version" bash "$root/install.sh" > "$work/log" 2>&1 ||
    ! grep -Fq "$message" "$work/log" ||
    [[ $(cat "$calls") != "$expected_calls" || -n $(ls -A "$TMPDIR") ]] ||
    ! diff -r "$work/previous" "$PREFIX" ||
    ! diff -r "$work/sentinels" "$work/outside"; then
    echo "Unexpected installer result for $fixture" >&2
    cat "$work/log" "$calls" >&2
    exit 1
  fi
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

python3 - "$work" <<'PY'
import io
import sys
import tarfile
from pathlib import Path

work = Path(sys.argv[1])

def member(name, kind=tarfile.REGTYPE, *, target="", pax=None):
    entry = tarfile.TarInfo(name)
    entry.type = kind
    entry.linkname = target
    entry.pax_headers = pax or {}
    return entry

fixtures = {
    "duplicate-file": [member("python/cli.py")],
    "duplicate-directory": [member("docs", tarfile.DIRTYPE)] * 2,
    "case-file": [member("python/CLI.py")],
    "case-parent": [member("Python/extra.py")],
    "file-parent": [member("python")],
    "absolute-path": [member(str(work / "outside/keep"))],
    "traversal": [member("../../../outside/keep")],
    "dot-component": [member("python/./cli.py")],
    "repeated-slash": [member("python//cli.py")],
    "pax-path": [member("extra.py", pax={"path": "python/./extra.py"})],
    "fifo": [member("fifo", tarfile.FIFOTYPE)],
    "block": [member("block", tarfile.BLKTYPE)],
    "character": [member("character", tarfile.CHRTYPE)],
    "escaped-newline": [member("nested\nname")],
    "escaped-backslash": [member(r"nested\name")],
    "escaped-tab": [member("nested\tname")],
    "space": [member("nested name")],
}
for label, kind in (("symlink", tarfile.SYMTYPE), ("hardlink", tarfile.LNKTYPE)):
    for location, target in (
        ("internal", "python/cli.py"),
        ("absolute", str(work / "outside/keep")),
        ("relative", "../../../outside/keep"),
    ):
        fixtures[f"{label}-{location}"] = [member(f"{label}-fixture", kind, target=target)]
    fixtures[f"{label}-pax"] = [member(
        f"{label}-fixture", kind, target="python/cli.py",
        pax={"linkpath": str(work / "outside/keep")},
    )]

for name, entries in fixtures.items():
    with tarfile.open(work / "fixtures" / f"{name}.tar.gz", "w:gz") as archive:
        with tarfile.open(work / "valid.tar.gz", "r:gz") as source:
            for entry in source:
                archive.addfile(entry, source.extractfile(entry))
        for entry in entries:
            archive.addfile(entry, io.BytesIO(b""))
PY

for fixture_archive in "$work/fixtures/"*.tar.gz; do
  cp "$fixture_archive" "$stable"
  checksum "$stable" > checksums.txt
  reject 1.2.3 'failed preflight' "${fixture_archive##*/}"
done
for fixture in symlink-internal hardlink-pax traversal; do
  cp "$work/fixtures/$fixture.tar.gz" "$nightly"
  checksum "$nightly" > checksums.txt
  reject nightly 'failed preflight' "nightly $fixture"
done

# This archive includes explicit directory members as well as the payload.
tar -czf "$stable" -C "$work/archive" lazydeck python
checksum "$stable" > checksums.txt
FAIL_UV=1 reject 1.2.3 'could not provision the Python bridge' 'uv failure' $'extract\nbinary\nuv'
echo 'Installer tests passed'
