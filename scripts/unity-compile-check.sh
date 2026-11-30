#!/usr/bin/env bash
# Compiles integrations/unity/com.lazydeck.editor against a local Unity
# Editor's own assemblies, with its bundled Roslyn and .NET runtime, and
# treats every warning as an error. No Unity license or Editor run is
# needed, and nothing is installed. This catches API drift and type errors;
# it does not run the code.
#
# Usage: scripts/unity-compile-check.sh [unity_editor_data_dir]
#   The directory is the Editor's Data folder (it holds Managed/ and
#   NetCoreRuntime/). Defaults to $UNITY_EDITOR_DATA, then the newest
#   ~/Unity/Hub/Editor/*/Editor/Data.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly ROOT

data="${1:-${UNITY_EDITOR_DATA:-}}"
if [[ -z "${data}" ]]; then
  shopt -s nullglob
  installs=("${HOME}"/Unity/Hub/Editor/*/Editor/Data)
  shopt -u nullglob
  if [[ ${#installs[@]} -gt 0 ]]; then
    data="$(printf '%s\n' "${installs[@]}" | sort -V | tail -n 1)"
  fi
fi
if [[ -z "${data}" || ! -d "${data}/Managed" ]]; then
  echo "No Unity Editor found. Pass its Data directory or set UNITY_EDITOR_DATA." >&2
  exit 2
fi

dotnet="${data}/NetCoreRuntime/dotnet"
csc="$(find "${data}/DotNetSdk" -path '*/Roslyn/bincore/csc.dll' -print -quit 2>/dev/null || true)"
netstandard="${data}/NetStandard/ref/2.1.0/netstandard.dll"
for required in "${dotnet}" "${csc}" "${netstandard}"; do
  if [[ -z "${required}" || ! -e "${required}" ]]; then
    echo "This Unity install lacks ${required:-a bundled Roslyn csc.dll}; Unity 6 or newer is expected." >&2
    exit 2
  fi
done

out="$(mktemp -d)"
trap 'rm -rf -- "${out}"' EXIT

# Unity's editor default: .NET Standard 2.1 plus every engine module and
# UnityEditor.dll, which live together in Managed/UnityEngine/.
args=(-nologo -noconfig -nostdlib -target:library -langversion:9.0 -warn:4 -warnaserror
  -define:UNITY_EDITOR "-out:${out}/LazyDeck.Editor.dll" "-r:${netstandard}")
for assembly in "${data}"/Managed/UnityEngine/*.dll; do
  args+=("-r:${assembly}")
done
mapfile -d '' sources < <(find "${ROOT}/integrations/unity/com.lazydeck.editor/Editor" -name '*.cs' -print0 | sort -z)

echo "compiling ${#sources[@]} files against ${data}"
"${dotnet}" "${csc}" "${args[@]}" "${sources[@]}"
echo "ok: LazyDeck.Editor compiles without warnings"
