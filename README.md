# lazydeck

[![CI](https://github.com/KevinTCoughlin/lazydeck/actions/workflows/ci.yml/badge.svg)](https://github.com/KevinTCoughlin/lazydeck/actions/workflows/ci.yml)
[![CodeQL](https://github.com/KevinTCoughlin/lazydeck/actions/workflows/codeql.yml/badge.svg)](https://github.com/KevinTCoughlin/lazydeck/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/KevinTCoughlin/lazydeck/badge)](https://scorecard.dev/viewer/?uri=github.com/KevinTCoughlin/lazydeck)
[![Go Reference](https://pkg.go.dev/badge/github.com/kevintcoughlin/lazydeck.svg)](https://pkg.go.dev/github.com/kevintcoughlin/lazydeck)
[![Latest release](https://img.shields.io/github/v/release/KevinTCoughlin/lazydeck)](https://github.com/KevinTCoughlin/lazydeck/releases)
[![License: MIT](https://img.shields.io/github/license/KevinTCoughlin/lazydeck)](LICENSE)

A lazydocker-style terminal UI for managing a fleet of Steam devkits (Steam
Machine, Steam Deck, ...) — pairing, deploying builds, checking status, and
tailing logs from one keyboard-driven panel, instead of Valve's single-target
PySDL2/imgui GUI. Website and HTTP API reference:
[lazydeck.dev](https://lazydeck.dev/).

![lazydeck refreshing a three-devkit fleet, listing games on a Steam Deck and deploying a build](docs/assets/demo.gif)

<sub>Recorded with [vhs](https://github.com/charmbracelet/vhs) against a canned
backend (`just demo`, see `scripts/demo/`). The UI is the real TUI; the devkits
are not.</sub>

```sh
brew install kevintcoughlin/lazydeck/lazydeck   # or see "Installing a pre-built release"
lazydeck                                        # add devices with `a`, `?` for keys
```

## Why

I run a Steam Deck and a Steam Machine devkit side by side, and Valve's
`steamos-devkit` client only wants to talk to one at a time through a
Python/PySDL2/imgui GUI — no scriptable entrypoint, no fleet view. Clicking
through the same GUI twice for every deploy got old fast.

lazydeck vendors Valve's MIT-licensed `devkit_client` library (see
`python/vendor/`, pulled from the actively-maintained
[flibitijibibo/steamos-devkit](https://github.com/flibitijibibo/steamos-devkit)
fork) so the real pairing/SSH/rsync/mDNS protocol logic stays exactly what
Valve's own GUI uses. A thin headless CLI (`python/cli.py`) drives that
library and prints JSON, and a Go + Bubble Tea TUI (`cmd/lazydeck`) wraps
the CLI with one panel per configured device.

## Requirements

- Go 1.26+ (module language floor; `go.mod`'s toolchain line, `mise.toml`, CI, and the Containerfile pin Go 1.28rc1)
- [`uv`](https://docs.astral.sh/uv/) (manages the Python 3.10+ venv/deps for you;
  first run needs network access to fetch them)
- [`just`](https://github.com/casey/just) task runner
- `ssh`/`rsync` available on your machine (standard on macOS)
- optional: [`golangci-lint`](https://golangci-lint.run/) and
  [`ruff`](https://docs.astral.sh/ruff/) (`brew install golangci-lint ruff`).
  `just lint` uses them automatically if present, otherwise falls back to
  `go vet`/`py_compile`.

## Installing a pre-built release

Releases are built for macOS and Linux (amd64/arm64) via
[goreleaser](https://goreleaser.com/) — see
[Releases](https://github.com/kevintcoughlin/lazydeck/releases) and
[CHANGELOG.md](CHANGELOG.md). Each
archive bundles the `lazydeck` binary alongside `python/` so you don't need
to clone the repo. You still need `uv` installed locally; LazyDeck finds the
sibling Python runtime and provisions its locked dependencies into your user
cache on first run.

Install the macOS release with the Homebrew tap:

```bash
brew install kevintcoughlin/lazydeck/lazydeck
```

The formula depends on `uv`, installs the bundled `python/` runtime, and
creates its writable managed environment under Homebrew's `var` directory on
first run. No separate `uv sync` step is needed. The formula currently
supports macOS and Linux on amd64 and arm64.

Alternatively, `install.sh` automates the above (downloads the right
archive for your OS/arch, installs the binary to `~/.local/bin`, and copies
`python/` to `~/.local/share/lazydeck/python`):

```bash
curl -fsSL https://raw.githubusercontent.com/kevintcoughlin/lazydeck/main/install.sh | bash
```

The installer verifies the release checksum, smoke-tests the staged binary and
Python bridge, then atomically replaces the existing installation. Pin a
release or customize its destination without editing the script:

```bash
VERSION=0.2.0 PREFIX="$HOME/.local" ./install.sh
VERSION=0.2.0 INSTALL_DIR="$HOME/bin" LAZYDECK_DATA_DIR="$HOME/lib/lazydeck" ./install.sh
```

Linux releases also include amd64/arm64 Debian and RPM packages. They install
the binary, Python runtime, and an architecture-matched pinned `uv`; the SSH
client (`openssh-client` / `openssh-clients`) and `rsync` remain normal package
dependencies:

```bash
sudo apt install ./lazydeck_<version>_linux_amd64.deb   # Debian, Ubuntu
sudo dnf install ./lazydeck_<version>_linux_amd64.rpm   # Fedora, RHEL
```

A multi-arch container image (built from that Debian package) is published to
GitHub Container Registry. It suits the stdio MCP server or one-off CLI
commands. Use a Linux Docker host for host networking and LAN devkit discovery.
The image runs as UID 1000. This setup changes ownership of both host directories
(including existing files) to UID 1000 and makes them owner-writable; later
host-side access may require sudo if your UID differs. Keep both mounts to persist
LazyDeck configuration and SteamOS SSH pairing keys and known hosts. Do not delete
existing pairing files:

```bash
mkdir -p "$HOME/.config/lazydeck" "$HOME/.config/steamos-devkit" &&
sudo chown -R 1000 "$HOME/.config/lazydeck" "$HOME/.config/steamos-devkit" &&
sudo chmod -R u+rwX "$HOME/.config/lazydeck" "$HOME/.config/steamos-devkit" &&
docker run -i --rm --network host \
  -v "$HOME/.config/lazydeck:/home/lazydeck/.config/lazydeck" \
  -v "$HOME/.config/steamos-devkit:/home/lazydeck/.config/steamos-devkit" \
  ghcr.io/kevintcoughlin/lazydeck:latest mcp
```

Nix users can run LazyDeck without a global install, or enter a development
shell with the project toolchain:

```bash
nix run github:KevinTCoughlin/lazydeck -- version
nix develop github:KevinTCoughlin/lazydeck
```

Release archives, Debian and RPM packages, checksums, SBOMs, and GitHub build
provenance are generated from the tagged commit. `checksums.txt` is signed
with Sigstore keyless signing. For the Linux amd64 archive example below, download
the archive, `checksums.txt`, and `checksums.txt.sigstore.json` from the same release
into one directory. Run the following there with `cosign`, GNU `sha256sum`, and
GitHub CLI (`gh`) installed. Checksum validation runs only after successful
signature verification; do not install on any failure:

```bash
cosign verify-blob checksums.txt \
  --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp '^https://github.com/KevinTCoughlin/lazydeck/\.github/workflows/release\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com &&
sha256sum --ignore-missing -c checksums.txt &&
gh attestation verify lazydeck_*_linux_amd64.tar.gz --repo KevinTCoughlin/lazydeck
```

### Release channels

- **Stable** — `vX.Y.Z` releases. The default for `install.sh`, Homebrew, the
  container `latest` tag, and `lazydeck version --check` (which reports
  whether a newer stable release exists; lazydeck never checks on its own).
- **Release candidates** — `vX.Y.Z-rc.N` GitHub prereleases, installed only
  when pinned: `VERSION=0.3.0-rc.1 ./install.sh`.
- **Nightly** — a rolling prerelease rebuilt from `main` whenever it changes:
  `curl -fsSL https://raw.githubusercontent.com/kevintcoughlin/lazydeck/main/install.sh | VERSION=nightly bash`.

## Setup

```bash
git clone <this repo> && cd lazydeck

mise install  # optional: installs the versions pinned in mise.toml
just sync     # installs exactly the dependencies in python/uv.lock
just build  # go build -o lazydeck ./cmd/lazydeck
```

Edit `~/.config/lazydeck/devices.toml` (created for you on first run) to
list your devkits. This path is always `~/.config/lazydeck` — or
`$XDG_CONFIG_HOME/lazydeck` if that's set — on every OS, including macOS,
rather than Go's OS-native `os.UserConfigDir()` default (e.g.
`~/Library/Application Support` on macOS), so it matches what's documented
here. If an earlier version of lazydeck already wrote a config to that
OS-native location, it's moved into `~/.config/lazydeck` automatically the
next time you launch lazydeck (a one-line notice is printed to stderr when
this happens).

```toml
# Optional root-level settings; they must precede the first [[device]] table.
refresh_interval_seconds = 30
webhooks = ["https://discord.com/api/webhooks/...", "https://hooks.slack.com/services/..."]

[[device]]
name = "steam-machine"
machine = "192.168.1.50"   # hostname, IP, or mDNS service name
login = "deck"             # optional; auto-detected if omitted

[[device]]
name = "steam-deck"
machine = "steamdeck.local"
```

Periodic background status refresh is off by default; omit
`refresh_interval_seconds` to refresh only on startup and with the `s` key.

`webhooks` posts a message to each listed URL when a deploy or logs-sync job
finishes, success or failure. Discord and Slack incoming webhook URLs are
detected automatically and formatted natively; anything else gets a generic
JSON body, e.g. for a custom IRC bridge. Omit `webhooks` to disable
notifications (the default). This only covers jobs run through `lazydeck
serve`'s API, which is what the engine integrations use — interactive TUI
deploys go around the job manager and aren't notified.

### Shared device registry

A team with a lab of devkits can keep one device list everyone reads,
instead of each engineer maintaining a copy. The registry is an ordinary
TOML file of `[[device]]` tables (`name`, `machine`, optional `login`; no
other keys) kept anywhere readable: a network share, a team git repository
everyone has checked out, or a path your config management provisions.

```toml
# /mnt/qa-lab/lazydeck/devices.toml (the shared registry)
[[device]]
name = "lab-deck-01"
machine = "10.20.0.11"

[[device]]
name = "lab-machine-01"
machine = "10.20.0.21"
login = "deck"
```

Point each engineer's own `devices.toml` at it, as a root-level setting:

```toml
registry = "/mnt/qa-lab/lazydeck/devices.toml"   # relative paths resolve next to this file
registry_mode = "merge"                          # default; or "replace"

[[device]]                # still allowed: your desk Deck, or a local override
name = "lab-deck-01"      # same name as a shared entry, so this one wins
machine = "10.20.0.99"
```

or set `LAZYDECK_REGISTRY` (and optionally `LAZYDECK_REGISTRY_MODE`) in the
environment, or pass `lazydeck serve --registry PATH`. Precedence:

- **Which registry:** `serve --registry`, then `LAZYDECK_REGISTRY`, then
  `registry` in `devices.toml`.
- **Which mode:** `LAZYDECK_REGISTRY_MODE`, then `registry_mode`, then
  `merge`.
- **`merge`:** shared devices in registry order, then your local-only
  devices. A local device with the same name as a shared one replaces it
  entirely (all fields, not field by field).
- **`replace`:** shared devices only; local `[[device]]` entries are
  ignored. Use this for a CI host or a team `serve` that should see exactly
  the registry.
- Everything else (`refresh_interval_seconds`, `webhooks`) always comes from
  your local `devices.toml`.

The registry is **read-only to lazydeck**: nothing ever writes to it, so
there is no locking protocol to trust over NFS or SMB. Change it the way you
change any shared file, ideally a reviewed commit in the team repo. The TUI's
add-device wizard (`a`) saves to your local `devices.toml` only, and refuses
in `replace` mode, where a local entry would be ignored. If you edit the
registry by hand on a share, write it atomically (save to a temporary file,
then rename) so nobody reads half a file.

A configured registry that is missing (an unmounted share, a missing
checkout) or malformed (bad TOML, an unknown key, a device without a `name`
or `machine`, or a duplicate name) stops lazydeck with an error that names
the file. It never falls back silently to a partial device list. The TUI's
activity log and `serve`'s startup banner say which registry and mode are in
use. `serve` reads the registry once at startup, so restart it after the
registry changes.

Don't know the Deck's IP yet? Find it via mDNS/Bonjour (works once the Deck
is on the same Wi-Fi and Developer Mode pairing is enabled):

```bash
just cli discover --timeout 5
```

or press `f` inside the running TUI.

Then run:

```bash
just run    # builds (if needed) and launches the TUI
```

The main screen uses separate **Devices**, **Detail**, and **Activity**
panels. They render side-by-side in wide terminals and stack vertically in
narrow terminals; long fleets are paginated around the current cursor.

### Checking your config

lazydeck reads its config leniently: a misspelled key (`logn = "deck"`), a
custom command bound to a built-in key, or a negative refresh interval is
quietly ignored, so a mistake only shows up as lazydeck not doing what the
file says. `lazydeck config check` reads `devices.toml`, the shared registry
and `config.yml` and says what's wrong, without starting the TUI or touching
a device:

```console
$ lazydeck config check
devices.toml /home/me/.config/lazydeck/devices.toml: 2 devices
  warning: unknown key "device.logn" is ignored (did you mean "login"?)
  error: device #2 ("deck") has the same name as device #1; lazydeck serve refuses to start with duplicate names
config.yml /home/me/.config/lazydeck/config.yml: 1 custom command
  warning: custom command #1 ("status"): "s" is a built-in key, so this command never runs
1 error, 2 warnings
```

It exits 1 on an error, and with `--strict` on a warning too, so a team can
run it in CI on the repository that holds a shared registry
(`lazydeck config check --strict --devices devices.toml`). `--devices`,
`--user-config` and `--registry` check files other than the ones lazydeck
loads. It never writes anything: a missing `devices.toml` is reported rather
than created. Webhook URLs are secrets, so findings name only their host.

### Linux editor-integration service

The Godot and Unity integrations locate `lazydeck serve` through its
session-scoped, permission-restricted connection file at
`$XDG_RUNTIME_DIR/lazydeck/serve.json`. On Debian installations, enable the
optional systemd user service after configuring at least one device:

```bash
systemctl --user enable --now lazydeck-serve.service
systemctl --user status lazydeck-serve.service
```

It's **not** enabled at package-install time, since it needs your devkit
configuration and local SSH trust state first. Stop it with
`systemctl --user disable --now lazydeck-serve.service`; the interactive TUI
does not require it. Archive, Homebrew, and Nix users can copy
`packaging/systemd/user/lazydeck-serve.service` and replace its `ExecStart`
path with their installed `lazydeck` binary.

### Launching deployed titles

LazyDeck launches a deployed title through the device's Steam client, using
the same command Valve's devkit client runs for its Start button
(`~/devkit-utils/steam-devkit-rpc run-game`). Press `o` in the TUI, call
`POST /v1/devices/{id}/games/{gameId}/launch` (a short job, `deploy` scope),
or use the MCP `launch_game` tool. The device must be in Game Mode with Steam
running. A successful launch means Steam accepted the request; it doesn't
wait for the game to exit.

There is no remote stop. The SteamOS devkit protocol has no stop primitive,
so stop a title from the device's Steam UI. `/v1/capabilities` reports
`launch: true` and `stop: false`. See [docs/DEVICE_LAUNCH.md](docs/DEVICE_LAUNCH.md)
for how launch works, its error cases, and the `-` caveat it shares with
deploy.

### Screenshots

Press `c` to capture what the device's screen shows right now, for example
to check that a title you just launched with `o` actually came up, or to
grab a bug-report or store screenshot without touching the Deck. LazyDeck
asks for a local directory and saves a PNG named after the device, such as
`Steam_Deck_20261215-101500.png`. It never overwrites an existing file;
a name that's taken gets `_001`, `_002`, and so on. With several devices
selected (`space`), each one is captured into the same directory. The
prompt offers the last directory until you quit, so the next capture is
`c`, `enter`.

This works the way the Screenshot button in Valve's devkit client does:
LazyDeck sends gamescope `SIGUSR2`, waits up to 10 seconds for it to write
`/tmp/gamescope_*.png`, and downloads the file over SFTP. LazyDeck also
waits until the file is a complete PNG before keeping it, and deletes the
device's copy afterwards so captures don't pile up in its RAM-backed
`/tmp`. gamescope only runs in **Game Mode**. In Desktop Mode the capture
fails with "gamescope is not running". To capture from a script, run
`just cli screenshot --machine <host> --directory <dir>`.

### Custom keybindings/commands (config.yml)

Optionally edit `~/.config/lazydeck/config.yml` (created for you on first
run, commented out) to bind extra keys to arbitrary shell commands run
against the selected device(s) — lazygit-style, without forking lazydeck.
This file composes with `devices.toml`; it does not replace it.

```yaml
customCommands:
  - key: "p"
    name: "ping device"
    command: "ping -c 3 {{.Machine}}"
  - key: "u"
    name: "uptime"
    command: "ssh {{.Login}}@{{.Machine}} uptime"
```

Commands run via `sh -c` and may reference `{{.Name}}`, `{{.Machine}}`, and
`{{.Login}}` from the targeted device. LazyDeck passes those values as
positional shell arguments rather than source text, so device fields cannot
inject additional shell commands. Like `d`/`o`/`l`/`x`/`c`, a custom command runs against
every multi-selected device (`space`) if any are selected, otherwise just
the one under the cursor. Keys that collide with a built-in binding (see
the table below) are ignored so custom commands can never shadow lazydeck's
own behavior; the custom binding also shows up in the `?` help screen.

### Recording a real-device demo

From the repository root, with a paired Deck configured in
`~/.config/lazydeck/devices.toml`, record a 100×30 terminal session with:

```bash
mkdir -p recordings && asciinema rec --overwrite --cols 100 --rows 30 \
  --title "lazydeck Steam Deck demo" --command "just run" \
  recordings/lazydeck-steam-deck.cast
```

Use this non-destructive sequence (wait for each refresh to finish):

1. `s` — refresh the configured device status.
2. `?`, then any key — show and close the keybinding help.
3. `g` — list deployed games.
4. `f` — run LAN discovery and show the result in the log.
5. `q` — quit and let asciinema save the recording.

Before sharing, inspect the cast for hostnames, IP addresses, usernames, game
IDs, paths, or error text. Use a sanitized `name` in `devices.toml`, do not
press `d`, `x`, or `enter` during the demo, and remove the local cast if it
contains private output. Recordings under `recordings/` are ignored by git.

### Other recipes

```bash
just            # list all recipes
just test       # Go + complete Python unit test suites
just fuzz       # 15s per API-key fuzz target (`just fuzz 2m` for longer)
just check-unity # compile the Unity package against a local Unity install
just lint       # Go, Ruff, and shell lint
just check      # CI-equivalent race/vet/test/lock checks
lazydeck config check   # validate devices.toml, the registry and config.yml
just snapshot   # GoReleaser check plus local release snapshot
just cli status --machine 192.168.1.50   # call the headless python CLI directly
just clean      # remove the built binary and __pycache__ dirs
```

### Development/test container

`Containerfile` is a pinned Linux dev/test environment, not a runtime service
image — LazyDeck is an interactive, host-network terminal app, so there's no
"lazydeck server" to ship as a container.

```bash
just container-check   # or: just container-test
```

On macOS the `container-*` recipes default to Apple's
[`container`](https://github.com/apple/container) CLI; elsewhere they use
podman. Set `CONTAINER_ENGINE=docker` (or pass the engine, e.g.
`just container-check docker`) to override.

## Keybindings

| Key       | Action                                                    |
|-----------|-------------------------------------------------------------|
| `↑`/`k`   | previous device                                              |
| `↓`/`j`   | next device                                                  |
| mouse     | click a device to select it, scroll wheel to move the cursor |
| `/`       | fuzzy-filter the device list by name/machine (`esc` clears)  |
| `space`   | toggle multi-select (batches `d`/`o`/`l`/`x`/`c` across the selection)|
| `s`       | refresh status for all devices                               |
| `r`       | register/pair the selected device                            |
| `d`       | deploy — prompts for gameid, then local build directory      |
| `o`       | launch a deployed title through the device's Steam client — prompts for gameid |
| `l`       | sync-logs — prompts for gameid, then local directory to save |
| `x`       | delete a previously deployed title — prompts for gameid, then a `y`/`n` confirmation (no undo) |
| `c`       | capture a screenshot of the device's screen (Game Mode) — prompts for a local directory |
| `g`       | list games currently deployed on the selected device          |
| `f`       | find devkits on the LAN via mDNS/Bonjour (~4s scan, logs only)|
| `a`       | add-device wizard — discover, pick, persist to devices.toml, register |
| `enter`   | open a real interactive `ssh` shell on the selected device    |
| `?`       | toggle the full keybinding help screen                       |
| `esc`     | cancel an in-progress prompt / wizard                        |
| `q`       | quit                                                         |

Selecting one or more devices with `space` before pressing `d`/`o`/`l`/`x`/`c` runs
that operation across every selected device at once — the lazydocker-style
"batch operation on the fleet" workflow.

## How it talks to devices

`internal/client.Client.run` shells out to:

```bash
uv run --no-dev --project python python cli.py <subcommand> --machine <host> [...]
```

`cli.py` imports the vendored `devkit_client` package and calls the same
functions Valve's GUI calls (`register`, `steamos_get_status`, `list_games`,
`new_or_ensure_game`, `sync_logs`, `delete_title`), plus Valve's on-device
`steam-devkit-rpc run-game` for launch and the gamescope `SIGUSR2` capture
Valve's `screenshot` uses, each wrapped to emit a
single JSON envelope (`{"ok": true, "data": ...}` or
`{"ok": false, "error": ..., "error_kind": ...}`) that the Go side parses.

### Architecture

```
┌─────────────────────────┐        ┌──────────────────────────────┐
│  Go TUI (cmd/lazydeck)   │        │  Steam Deck / Steam Machine   │
│  Bubble Tea + lipgloss   │        │  (SteamOS, Developer Mode)    │
│                          │        │                                │
│  internal/tui  ────────► │        │  steamos-devkit-client         │
│  internal/client ─┐      │        │  (paired via HTTP, port 32000) │
└────────────────────┼─────┘        └───────────────┬────────────────┘
                     │  `uv run python cli.py <cmd>` │
                     ▼                               │
        ┌─────────────────────────┐                  │
        │ python/cli.py            │                  │
        │ (headless JSON wrapper)  │                  │
        │                          │                  │
        │ python/vendor/           │   HTTP (pair)    │
        │  devkit_client ──────────┼──────────────────┤
        │  (Valve/Collabora, MIT)  │   SSH (paramiko)  │
        │                          │──────────────────┤
        │                          │   rsync (subproc) │
        │                          │──────────────────┤
        │                          │   mDNS/Bonjour    │
        │                          │◄─────────────────┘
        └─────────────────────────┘   (_steamos-devkit._tcp.local.)
```

The Go side never speaks HTTP/SSH/rsync/mDNS itself — it only shells out to
`cli.py`, which is a thin argparse wrapper around the same vendored library
Valve's own GUI uses. This keeps the actual pairing/deploy protocol logic
in one well-tested place instead of being reimplemented in Go.

### SSH host-key trust

The SteamOS pairing protocol does not authenticate an SSH host key out of band.
LazyDeck records first-seen keys in a dedicated steamos-devkit `known_hosts`
file, separate from your normal OpenSSH database. Unknown keys are enrolled on
first use. Changed keys warn by default so re-imaged devkits remain usable; set
`LAZYDECK_SSH_STRICT=1` to reject changed keys. Verify changes out of band and
pair only on a trusted LAN. See [SECURITY.md](SECURITY.md).

## Engine integrations

`lazydeck serve` (see [issue #13](https://github.com/kevintcoughlin/lazydeck/issues/13))
exposes the same devkit operations above through a versioned, loopback
HTTP+SSE API, so engine editors can drive them without shelling out to
`lazydeck` or reimplementing the SteamOS Devkit protocol. Browse the
[rendered API docs](https://lazydeck.dev/api/) or read
[`api/openapi.yaml`](api/openapi.yaml) directly for the contract.

Three editor integrations are built on that API, all covering the same core
workflow without leaving the editor: discover, pair, and inspect devkits,
deploy a build, and sync logs.

- A Godot 4 editor plugin (Godot 4.3+):
  [`integrations/godot`](integrations/godot).
- A Unity Editor package (Unity 2023.1 or newer, including Unity 6):
  [`integrations/unity`](integrations/unity). Also offers a batch-mode CLI
  (`-batchmode -quit -executeMethod LazyDeck.Editor.Cli.LazyDeckCli...`) for
  driving build/deploy/log-sync from CI without opening the Editor UI.
- An Unreal Engine editor plugin (Unreal 5.x, C++ project):
  [`integrations/unreal`](integrations/unreal). It drives Unreal's
  cook/package step via UAT `BuildCookRun` for Linux/Win64, and was written
  without an Unreal toolchain to compile against — see its README before
  relying on it.

Run `lazydeck serve`, then enable the plugin or add the package. Each
directory's README covers current scope, engine-specific build behavior,
and (for Godot/Unity) a runnable example project.

### MCP server for LLM agents

`lazydeck mcp` exposes the same `/v1` API as a third client, this time for
LLM agents (Claude Desktop, VS Code Copilot, etc.) over the [Model Context
Protocol](https://modelcontextprotocol.io), using the official
[`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk).
It discovers or auto-starts `lazydeck serve` exactly like the Godot/Unity
integrations. Read-only tools (list devices, discover, status, games, job
status) are always available; tools that change device or job state
(deploy, pair, sync logs, cancel, launch, and stop, which always reports
unsupported) are opt-in via
`--allow-mutations`, since an agent calling those is a different trust
model than a human clicking a button in an editor.

Try prompts like "what Steam devkits do I have configured?", "check the
status of both devices", or "discover Steam devkits on my LAN". See
[`docs/mcp.md`](docs/mcp.md) for setup and the mutation-enabled configuration.

### CI, API keys, and the audit log

The editor integrations and `lazydeck mcp` authenticate with the per-launch
session token in `serve`'s connection file. A CI job usually needs something
else: a credential that survives `serve` restarts, works for a build user
that can't read your `0600` connection file, and grants only what the job
needs. Create a scoped API key for it:

```bash
lazydeck api-key create --name ci-build --scopes read,deploy,logs:sync --expires-in 2160h
lazydeck api-key list
lazydeck api-key revoke <id>   # takes effect on a running serve immediately
```

The key prints once, on stdout; store it in your CI secret store. LazyDeck
keeps only its SHA-256 digest (`~/.config/lazydeck/api-keys.json`, mode
`0600`) and compares in constant time. Scopes are `read`, `discover`,
`pair`, `deploy` (which also covers launch), `logs:sync`, and `jobs:cancel`;
a key may cancel only jobs it started. Run `lazydeck serve --port 47600` (any free port) so the job can
find the server without the connection file, then send
`Authorization: Bearer $LAZYDECK_API_KEY`.

Limit a key to particular devices with `--devices`:

```bash
lazydeck api-key create --name qa-bench-3 --scopes read,deploy --devices lab-deck-01,lab-deck-02
```

Such a key gets `403 forbidden` on every other device's routes (including
names that don't exist, so it can't probe the registry), sees only its devices
in `GET /v1/devices`, and gets `404` for other devices' jobs. Device names
aren't checked when the key is created, because the registry can change.

#### Sharing `serve` beyond this machine

By default `serve` listens on loopback only, so the CI runner or teammate
must be on the same machine. To let other machines on a **trusted network**
(a lab VLAN, or a VPN such as WireGuard or Tailscale) reach one shared
`serve`, opt in with `--listen`:

```bash
lazydeck api-key create --name ci-runner --scopes read,deploy,logs:sync
lazydeck serve --listen 0.0.0.0:47600 --registry /mnt/qa-lab/lazydeck/devices.toml
```

- `--listen` adds a **second** listener. The loopback listener, its
  connection file, and the editor integrations are unchanged.
- The `--listen` listener accepts **API keys only**. The session token, which
  can do everything, is refused there even if someone has it, so every
  network request is scoped and attributed in the audit log.
- `serve` **refuses to start** with `--listen` until the key store holds at
  least one active (unrevoked, unexpired) key.
- The host must be an IP address (or empty, as in `:47600`, for every
  interface), and `serve` prints a warning to stderr when it isn't loopback.
- **It is plain HTTP.** Keys, build paths, and job output cross the network
  unencrypted. lazydeck doesn't terminate TLS itself. If you need TLS, keep
  `serve` on loopback and put a reverse proxy such as Caddy or nginx in front.
  Point the proxy at a loopback `--listen` address such as
  `--listen 127.0.0.1:47601` so proxied requests also get the API-key-only
  listener. Behind a proxy, the audit log's `remote_addr` is the proxy's.
- The build `directory` in a deploy request is a path **on the machine
  running `serve`**. Remote CI must put the build somewhere that machine can
  read, such as a shared volume, before it calls deploy.

`serve` appends one JSON line per mutating request (discover, pair, deploy,
log sync, cancel), scope denial, rejected API key, and finished job to
`$XDG_STATE_HOME/lazydeck/audit.log` (default
`~/.local/state/lazydeck/audit.log`, override with `LAZYDECK_AUDIT_LOG`).
Each line records the time, the actor (key id and name, or the local user
behind the session token), the action, device, game, build directory, job,
and result. It never records tokens, keys, digests, launch arguments, or
webhook URLs. LazyDeck only ever appends to it; for tamper resistance, make
it append-only at the filesystem level (`sudo chattr +a`) or ship it to a
log collector.

## Troubleshooting

- **"could not locate a complete Python runtime"** — set `LAZYDECK_PYTHON_DIR`
  to point at the `python/` directory (a pre-built release archive bundles
  it as a sibling of the binary; a dev checkout resolves it automatically).
- **"uv is required"** — install `uv`, or point `LAZYDECK_UV` at an executable.
  Debian and RPM packages include their own copy automatically.
- **"No interpreter found for Python >=3.10"** — uv can't find a Python and
  isn't allowed to download one. Distro-packaged uv (Fedora's, for example)
  sets `python-downloads = "manual"`, so install `python3` from the distro or
  run `uv python install 3.12` once. Homebrew, the `.deb`/`.rpm` packages, and
  uv from astral.sh download a managed Python automatically.
- **`uv run` fails with a lock/package error** — from a checkout run
  `uv sync --frozen --project python`; release layouts are provisioned from
  their bundled lockfile automatically.
- **A device, webhook or custom key doesn't behave as configured** — run
  `lazydeck config check`; it reports misspelled keys and settings lazydeck
  ignores.
- **Device shows "offline / unpaired" after `s`** — press `r` to
  (re-)register your workstation's SSH key with it first; devices must be
  paired via the same Developer Mode pairing flow the official GUI uses.
- **`f`/`a` (mDNS discover) finds nothing** — confirm the Deck/Steam
  Machine is on the *same* Wi-Fi network/subnet as your Mac (mDNS doesn't
  cross routed subnets or most VPNs), and that Developer Mode + pairing
  are enabled on the device. A bare USB-C cable to the Deck does **not**
  expose a network interface on retail SteamOS — you need Wi-Fi or a
  USB-C-to-Ethernet adapter (see Valve's own devkit docs).
- **A device row turns yellow/orange** — that's an `auth-failed` or
  `invalid-input` error (see `error_kind` in the CLI's JSON, surfaced in
  the TUI's status color); red means `unreachable` or an unexpected
  script error. Check the log pane at the bottom of the TUI for the full
  message.
- **`ssh` (via `enter`) fails immediately** — the resolved key lives at
  the path reported by `connection-info`; make sure it wasn't deleted or
  regenerated outside of lazydeck/the official GUI.

## License note

`python/vendor/devkit_client` is Valve/Collabora's code, MIT-licensed — see
`python/vendor/LICENSE-steamos-devkit`. Its bundled python-zeroconf copy is
LGPL-2.1 and includes the complete license at
`python/vendor/devkit_client/zeroconf/COPYING`. Go and packaged uv attribution
is recorded in `THIRD_PARTY_GO.md` and `NOTICE`.
