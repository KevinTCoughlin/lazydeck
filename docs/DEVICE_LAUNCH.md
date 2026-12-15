# Launching deployed titles

LazyDeck can **launch** a deployed title remotely. It cannot **stop** one.

This page used to say that LazyDeck would not launch or stop titles until
Valve added a supported devkit primitive that could be validated on real
hardware. Valve has since added one for launch, so LazyDeck now uses it. Stop
is unchanged.

## Launch: Valve's `steam-devkit-rpc run-game`

Valve's devkit client gained "launching a title (manually or automatically
upon upload)" in v0.20250915.0. Its **Start** button runs this on the device
over SSH:

```sh
python3 ~/devkit-utils/steam-devkit-rpc run-game gameid=<game_id>
```

`<game_id>` is the name the title was deployed as, the same `gameid` that
`steam-client-create-shortcut` registers. There's no shortcut app ID to look
up or store. LazyDeck runs the same command (`python/cli.py`'s `cmd_launch`)
and exposes it as:

- `POST /v1/devices/{id}/games/{gameId}/launch`, a short job that needs the
  `deploy` API-key scope (#103). `/v1/capabilities` reports `launch: true`.
- The MCP `launch_game` tool (with `lazydeck mcp --allow-mutations`).
- The TUI's `o` key.

### How `steam-devkit-rpc` works

`steam-devkit-rpc` is Valve's generic wrapper around the Steam client's
devkit channel. It was added to `devkit-utils` in 2022. When you run it:

1. It checks that `~/.steam/steam.pid` names a live process. If it doesn't,
   the script exits 255 and logs `SteamClientNotRunningException` to stderr.
2. It writes `devkit-1 steam://devkit-1/<session token>/run-game/?response=<tmp>&gameid=<game_id>`
   to `~/.steam/steam.pipe`. The query string is URL-encoded.
3. It waits up to 5 s for the Steam client to answer through the filesystem.
   Steam creates `<tmp>.lock`, writes either `<tmp>` (success) or
   `<tmp>.error` (refusal), then removes the lock.

The script reports the result through its exit status and a single word on
stderr. LazyDeck maps each result like this:

| Device result | `steam-devkit-rpc` output | LazyDeck result |
|---|---|---|
| Steam accepted | exit 0, `success` | job `succeeded` |
| Steam refused (`.error`) | exit 255, `failed`, error text on stdout | job `failed`, `script-error`, Steam's text in the message |
| No answer within 5 s | `timeout`, **exit 0** | job `failed`, `script-error` |
| Steam not running | exit 255, `SteamClientNotRunningException` | job `failed`, `script-error` |
| No `~/devkit-utils/steam-devkit-rpc` | (LazyDeck checks before running it) | job `failed`, `script-error`, says how to install it |

Two details matter here:

- **A timeout exits 0.** The 2022 script exits 0 after a timeout, so LazyDeck
  reads stderr rather than trusting the exit status.
- **stderr contains the session token.** The script logs the full pipe
  command, Steam session token included. LazyDeck only matches the outcome
  word in stderr and never copies stderr into an error message.

A successful launch job means Steam **accepted the request**. It doesn't mean
the game ran, and the job doesn't wait for the game to exit.

### Where `~/devkit-utils` comes from

LazyDeck doesn't upload `~/devkit-utils`. Valve's SteamOS Devkit Client
rsyncs that directory to the device every time it connects (`sync_utils`),
and LazyDeck's `deploy`, `list-games` and `delete` already depend on the
scripts it installs. A device that has only ever been driven by an old copy of
Valve's client, or none at all, may lack `steam-devkit-rpc`. In that case
LazyDeck stops before running anything and tells you to connect once with a
current SteamOS Devkit Client.

The `run-game` verb itself is handled by the closed Steam client, not by
`devkit-utils`. If the device's Steam client predates it, expect the 5 s
timeout or a `.error` refusal, not a crash.

### Validation status

The handshake is tested against Valve's real `steam-devkit-rpc`
(`python/testdata/steamos-devkit/`), with SSH and the Steam client faked.
`run-game` has not yet been confirmed against the closed Steam client on
current SteamOS stable. That real-device check is the gate for this feature.

## Stop: still unsupported

Valve's devkit client has no stop or kill operation for titles, and
`steam-devkit-rpc` has no stop verb. The only `killall` in Valve's client is
for `renderdoccmd`. A stop built from arbitrary SSH commands such as `pkill`
could terminate the wrong process and could break across SteamOS updates.

`/v1/capabilities` therefore advertises `stop: false`,
`POST /v1/devices/{id}/games/{gameId}/stop` returns `501 unsupported`, and
the MCP `stop_game` tool reports the same. Stop titles from the device's
Steam UI. Engine integrations must respect these flags rather than show
controls that can't work. This will change only if Valve adds a supported
stop primitive that can be validated on real hardware.

## Known caveat: avoid `-` in `game_id` for real deploys

On real hardware, a `-` in `game_id` reliably makes the *remote* Steam
client reject shortcut registration during `deploy` with a generic
`missing/invalid arguments` script error, whatever `argv` is. This was
reproduced with several ids that contained a dash, and it went away once the
dash was removed.

The failure happens inside Valve's own on-device devkit-utils protocol handler
(`steam-client-create-shortcut`). That handler is installed on the Steam
Deck or Steam Machine itself and isn't part of this repository. It builds an
unencoded `create-shortcut?...&gameid=...` command string from the raw
`game_id` and hands it to the Steam client over a local IPC pipe.

Until Valve confirms a fix, `deploy` rejects any `game_id` containing `-`
locally, before it reaches SSH or the device. It returns a clear
`invalid-input` error that points back here (`internal/server/handlers.go`'s
`validateDeployGameID`, `python/cli.py`'s `reject_dash`).

`launch` applies the same rule. It hands the same name to the same Steam
client, and a title with a `-` can't have been deployed by LazyDeck anyway.
`launch` also rejects `=`, because `steam-devkit-rpc` splits every
`key=value` argument on each `=`.

`/v1`'s general `game_id` pattern (`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
still allows `-` for `list-games`, `delete` and `sync-logs`. Those don't go
through the Steam client and aren't affected. Only `deploy` and `launch`
enforce the stricter `[A-Za-z0-9._]` rule.

If you already have a device with a shortcut whose name contains a dash from
before this check existed, `delete` it and redeploy under a name without one.
