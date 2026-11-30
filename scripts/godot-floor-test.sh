#!/usr/bin/env bash
# Loads the Godot plugin on the oldest Godot it claims to support and runs
# the auto-start test there. The floor is read from
# integrations/godot/addons/lazydeck/api/compat.gd (MIN_MAJOR/MIN_MINOR), so
# raising it there moves this test too. No export: the editor alone is
# downloaded (checksum-verified), not the export templates.
#
# Usage: scripts/godot-floor-test.sh [lazydeck_binary]
#   lazydeck_binary defaults to ./lazydeck (built by `just build`).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly ROOT
LAZYDECK_BIN="$(realpath "${1:-${ROOT}/lazydeck}")"
readonly LAZYDECK_BIN
if [[ ! -x "${LAZYDECK_BIN}" ]]; then
  echo "lazydeck binary not found or not executable at ${LAZYDECK_BIN} (run 'just build' first)" >&2
  exit 1
fi

compat="${ROOT}/integrations/godot/addons/lazydeck/api/compat.gd"
major="$(sed -n 's/^const MIN_MAJOR := \([0-9]*\)$/\1/p' "${compat}")"
minor="$(sed -n 's/^const MIN_MINOR := \([0-9]*\)$/\1/p' "${compat}")"
if [[ -z "${major}" || -z "${minor}" ]]; then
  echo "could not read MIN_MAJOR/MIN_MINOR from ${compat}" >&2
  exit 1
fi
floor="${major}.${minor}"

sandbox="$(mktemp -d)"
cleanup() {
  local status=$?
  local pid
  pid="$(sed -n 's/.*"pid": *\([0-9]*\).*/\1/p' "${sandbox}/runtime/lazydeck/serve.json" 2>/dev/null || true)"
  if [[ -n "${pid}" ]] && kill -0 "${pid}" 2>/dev/null; then
    kill "${pid}" 2>/dev/null || true
  fi
  rm -rf -- "${sandbox}"
  exit "${status}"
}
trap cleanup EXIT

# Isolated before any Godot process starts: the plugin auto-starts
# `lazydeck serve` when the editor opens the project, and must not find or
# start the host's real one. Auto-start stays off for the editor load.
export XDG_CONFIG_HOME="${sandbox}/config"
export XDG_RUNTIME_DIR="${sandbox}/runtime"
export XDG_STATE_HOME="${sandbox}/state"
export LAZYDECK_AUTOSTART=0
mkdir -p "${XDG_CONFIG_HOME}/lazydeck" "${XDG_RUNTIME_DIR}"
cp "${ROOT}/scripts/fixtures/devices.toml" "${XDG_CONFIG_HOME}/lazydeck/devices.toml"

echo "fetching Godot ${floor} (the plugin's floor)..."
GODOT_VERSION="${floor}" GODOT_EDITOR_ONLY=1 bash "${ROOT}/scripts/fetch-godot.sh" "${sandbox}/godot" >/dev/null
godot="${sandbox}/godot/godot"

# A copy, with the addon symlink resolved, so an older Godot's import
# cannot rewrite anything in the checkout.
cp -rL "${ROOT}/examples/godot-demo" "${sandbox}/demo"
rm -rf "${sandbox}/demo/.godot"
cp "${ROOT}/integrations/godot/tests/autostart_test.gd" "${sandbox}/demo/"

echo "loading the plugin in the editor on ${floor}..."
log="${sandbox}/editor.log"
timeout 300 "${godot}" --headless --editor --quit --path "${sandbox}/demo" >"${log}" 2>&1
if grep -E "SCRIPT ERROR|Parse Error|LazyDeck.*(requires|refus)" "${log}"; then
  echo "the plugin did not load cleanly on Godot ${floor}" >&2
  exit 1
fi

printf '#!/bin/sh\nexec "%s" "$@" --fixture\n' "${LAZYDECK_BIN}" >"${sandbox}/lazydeck-fixture"
chmod +x "${sandbox}/lazydeck-fixture"
echo "running the auto-start test on ${floor}..."
LAZYDECK_TEST_FIXTURE_BIN="${sandbox}/lazydeck-fixture" timeout 120 "${godot}" --headless \
  --path "${sandbox}/demo" --script res://autostart_test.gd
