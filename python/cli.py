#!/usr/bin/env python3
"""Headless CLI wrapper around Valve's steamos-devkit ``devkit_client`` library.

This exists because upstream only ships an interactive PySDL2/imgui GUI
(``devkit-gui.py``); there is no scriptable entrypoint. `devkit-tui` (the Go
TUI in the parent project) shells out to this script via ``uv run`` and
parses JSON on stdout, so it can drive pairing / deploy / status / logs for
several devkits (Steam Machine, Steam Deck, ...) without reimplementing the
SSH + rsync + mDNS pairing protocol.

Every subcommand prints a single JSON object to stdout:
    {"ok": true, "data": ...}
    {"ok": false, "error": "message"}
"""

from __future__ import annotations

import argparse
import json
import logging
import shlex
import sys
import time
from pathlib import Path
from types import SimpleNamespace

VENDOR_DIR = Path(__file__).resolve().parent / "vendor"
sys.path.insert(0, str(VENDOR_DIR))

import devkit_client as dk
from devkit_client import zeroconf


class NullSignal:
    """Stand-in for the Qt/GUI cancel_signal expected by new_or_ensure_game."""

    def connect(self, _fn):
        return None


def _machine_args(machine: str, login: str | None) -> SimpleNamespace:
    return SimpleNamespace(
        machine=machine,
        login=login,
        machine_name_type=dk.MachineNameType.GUESS,
        http_port=dk.DEFAULT_DEVKIT_SERVICE_HTTP,
    )


def emit(ok: bool, data=None, error: str | None = None, error_kind: str | None = None) -> None:
    payload = {"ok": ok}
    if ok:
        payload["data"] = data
    else:
        payload["error"] = error
        payload["error_kind"] = error_kind or "unknown"
    print(json.dumps(payload, default=str))


def validate_game_name(name: str) -> str:
    """Validate a user-supplied gameid/shortcut name before it crosses the
    bridge into a remote SSH command.

    The vendored devkit_client interpolates the name into a shell command
    line that runs on the device (``steamos-prepare-upload --gameid ...``,
    ``steamos-delete --delete-title ...``). We ``shlex.quote`` it in the
    vendored code so it can never inject additional commands, but names with
    control characters (NUL/newlines) or a leading dash are still either
    unsafe or misparsed as options by the remote argparse, so reject those
    early with a clear ``invalid-input`` error instead of failing opaquely
    on the device. Spaces, Unicode, and ordinary punctuation stay allowed to
    respect Steam shortcut naming semantics."""
    if name is None:
        raise ValueError("game name is required")
    stripped = name.strip()
    if not stripped:
        raise ValueError("game name must not be empty")
    if len(name) > 255:
        raise ValueError("game name is too long (max 255 characters)")
    if any(ord(ch) < 0x20 or ord(ch) == 0x7F for ch in name):
        raise ValueError("game name must not contain control characters")
    if name.startswith("-"):
        raise ValueError("game name must not start with '-'")
    return name


def classify_error(exc: BaseException) -> str:
    """Best-effort categorization of a raised exception so the Go TUI can
    show a clearer message than a raw stack trace string (e.g. distinguish
    "wrong SSH key" from "device unreachable" from "our own input
    validation"). Falls back to "script-error" for anything unrecognized."""
    import socket

    import paramiko

    if isinstance(exc, paramiko.AuthenticationException):
        return "auth-failed"
    # The only JSON the bridge decodes is what a script on the device
    # printed. JSONDecodeError is a ValueError, so this must come before the
    # invalid-input check: the user's input was fine.
    if isinstance(exc, json.JSONDecodeError):
        return "script-error"
    if isinstance(exc, (socket.timeout, TimeoutError)):
        return "unreachable"
    # Local filesystem errors are OSError subclasses too, so they must be
    # caught before the network OSError check below: a missing local rsync
    # binary or an unwritable --directory is not the device being offline.
    if isinstance(
        exc,
        (
            ValueError,
            FileNotFoundError,
            PermissionError,
            NotADirectoryError,
            IsADirectoryError,
            FileExistsError,
        ),
    ):
        return "invalid-input"
    if isinstance(exc, (socket.gaierror, ConnectionRefusedError, OSError)):
        return "unreachable"
    return "script-error"


def cmd_register(args: argparse.Namespace) -> None:
    ns = _machine_args(args.machine, None)
    dk.register(ns)
    emit(True, {"registered": args.machine})


def cmd_status(args: argparse.Namespace) -> None:
    ns = _machine_args(args.machine, args.login)
    status = dk.steamos_get_status(ns)
    if status is None:
        raise RuntimeError("no response (is the machine paired and reachable?)")
    emit(True, status)


def cmd_connection_info(args: argparse.Namespace) -> None:
    """Resolve login/address + the devkit SSH private key path, so the Go
    side can open a real interactive `ssh` session itself (for a live
    remote shell) without reimplementing resolve_machine()."""
    ns = _machine_args(args.machine, args.login)
    machine = dk.resolve_machine(
        ns.machine,
        login=ns.login,
        need_login=True,
        need_devkit1=False,
        name_type=ns.machine_name_type,
        http_port=ns.http_port,
    )
    _, key_path, _ = dk.ensure_devkit_key()
    emit(
        True,
        {
            "address": machine.address,
            "login": machine.login,
            "key_path": key_path,
            "known_hosts_path": dk.devkit_known_hosts_path(),
            "strict_host_keys": dk.ssh_strict_host_keys(),
        },
    )


def cmd_list_games(args: argparse.Namespace) -> None:
    ns = _machine_args(args.machine, args.login)
    games = dk.list_games(ns)
    emit(True, games)


def reject_dash(name: str, operation: str) -> str:
    """Reject a '-' anywhere in a title name for deploy and launch.

    Real-hardware testing found that a '-' anywhere in the name (not just a
    leading one, which validate_game_name already rejects) makes the remote
    Steam client's steam-client-create-shortcut protocol reject
    registration with a generic "missing/invalid arguments" error. That
    script is part of Valve's own on-device devkit-utils (not vendored
    here), so it can't be patched. launch hands the same name to the same
    Steam client, and a title with a '-' can't have been deployed by
    lazydeck anyway, so it is held to the same rule. list/delete/sync-logs
    don't reach the Steam client and keep allowing '-'. See
    docs/DEVICE_LAUNCH.md's "Known caveat" section."""
    if "-" in name:
        raise ValueError(
            f"game name must not contain '-' for {operation}: the remote Steam "
            "client's shortcut-registration protocol rejects it with a "
            "generic 'missing/invalid arguments' error (see docs/DEVICE_LAUNCH.md)"
        )
    return name


def cmd_deploy(args: argparse.Namespace) -> None:
    name = reject_dash(validate_game_name(args.name), "deploy")
    directory = Path(args.directory).expanduser()
    if not directory.is_dir():
        raise ValueError(f"--directory {args.directory!r} does not exist or is not a directory")

    ns = _machine_args(args.machine, args.login)
    ns.name = name
    ns.directory = str(directory)
    ns.delete_extraneous = args.delete_extraneous
    ns.skip_newer_files = False
    ns.verify_checksums = False
    ns.filter_args = []
    ns.steam_play_debug = dk.SteamPlayDebug.Disabled
    ns.argv = args.argv or []
    ns.clear_settings = False
    ns.settings_file = []
    ns.set_json = []
    ns.set = []
    ns.deps = None
    ns.env_vars = {}
    ns.force_appid = ""
    ns.cancel_signal = NullSignal()
    dk.new_or_ensure_game(ns)
    emit(True, {"deployed": args.name, "directory": str(directory)})


# Valve's generic Steam-client RPC wrapper on the device (added to
# devkit-utils in 2022). It writes `devkit-1 steam://devkit-1/<token>/<verb>`
# to ~/.steam/steam.pipe and waits for Steam's response file. Valve's own
# client launches a title with exactly this command (devkit_client.run_game,
# v0.20250915.0+); our vendored devkit_client predates it, so cmd_launch
# issues it directly. See docs/DEVICE_LAUNCH.md.
STEAM_DEVKIT_RPC = "~/devkit-utils/steam-devkit-rpc"


class LaunchError(RuntimeError):
    """A launch the device answered but did not carry out. classify_error
    maps it, like any RuntimeError, to "script-error"."""


def _rpc_log_lines(err_text: str) -> set[str]:
    # steam-devkit-rpc logs one bare word on stderr for its outcome:
    # "success", "failed" or "timeout". stderr also carries the pipe command,
    # which includes the Steam session token, so it is only ever matched
    # here and never copied into an error message.
    return {line.strip() for line in err_text.splitlines()}


def cmd_launch(args: argparse.Namespace) -> None:
    """Ask the device's Steam client to start a deployed title.

    Runs `python3 ~/devkit-utils/steam-devkit-rpc run-game gameid=<name>`
    over SSH, which is what Valve's devkit client runs for its Start button.
    The script reports through its exit status and stderr rather than JSON:

    - Steam answered with a response file: exit 0, "success" on stderr.
    - Steam answered with a `.error` file: exit 255, "failed" on stderr,
      the error text on stdout.
    - Steam didn't answer within the script's 5 s wait: "timeout" on stderr
      and (in the 2022 script) exit 0 anyway, so exit 0 alone is not success.
    - Steam isn't running (no live ~/.steam/steam.pid): exit 255 with a
      SteamClientNotRunningException on stderr.
    """
    name = reject_dash(validate_game_name(args.name), "launch")
    if "=" in name:
        # steam-devkit-rpc splits each key=value argument on every '=' and
        # crashes on a value that contains one.
        raise ValueError("game name must not contain '=' for launch")

    ns = _machine_args(args.machine, args.login)
    ssh = dk._open_ssh_for_args(ns)

    _, _, missing = dk._simple_ssh(ssh, f"test -f {STEAM_DEVKIT_RPC}", silent=True)
    if missing != 0:
        raise LaunchError(
            f"{STEAM_DEVKIT_RPC} is not on the device, so it cannot launch titles. "
            "Valve's SteamOS Devkit Client installs and updates ~/devkit-utils "
            "whenever it connects: connect to this device with a current version "
            "of it once, then retry."
        )

    # shlex.quote keeps the name one argument to the remote shell; the
    # script itself URL-encodes it into the steam:// command.
    out_text, err_text, exit_status = dk._simple_ssh(
        ssh,
        f"python3 {STEAM_DEVKIT_RPC} run-game {shlex.quote('gameid=' + name)}",
        silent=True,
    )
    lines = _rpc_log_lines(err_text)
    if "timeout" in lines:
        raise LaunchError(
            f"the Steam client did not answer run-game for {name!r} within 5 s. "
            "Check that the device is in Game Mode with Steam running, that "
            "the title is deployed, and that this SteamOS's Steam client "
            "supports run-game."
        )
    if exit_status == 0:
        emit(True, {"launched": name, "response": out_text.strip()})
        return
    if "failed" in lines:
        detail = out_text.strip() or "no details"
        raise LaunchError(f"the Steam client refused to launch {name!r}: {detail}")
    if any("SteamClientNotRunningException" in line for line in lines):
        raise LaunchError(
            "the Steam client is not running on the device; start Steam (Game Mode) on it and retry"
        )
    raise LaunchError(f"steam-devkit-rpc run-game failed on the device (exit status {exit_status})")


def cmd_delete(args: argparse.Namespace) -> None:
    name = validate_game_name(args.name)
    ns = _machine_args(args.machine, args.login)
    ns.gameid = name
    ns.delete_all = False
    ns.reset_steam_client = False
    dk.delete_title(ns)
    emit(True, {"deleted": name})


def cmd_sync_logs(args: argparse.Namespace) -> None:
    directory = Path(args.directory).expanduser()
    directory.mkdir(parents=True, exist_ok=True)

    ns = _machine_args(args.machine, args.login)
    ns.name = args.name
    # The vendored devkit_client.sync_logs reads ``local_folder`` (not
    # ``directory``) and, after our vendored fix, honors ``login``. Set the
    # attribute name the API actually consumes so logs land in the requested
    # directory instead of raising AttributeError. See test_cli.SyncLogsTests
    # for the namespace regression guard.
    ns.local_folder = str(directory)
    dk.sync_logs(ns)
    emit(True, {"synced_to": str(directory)})


# gamescope writes a screenshot to /tmp/gamescope_<timestamp>.png when it
# gets SIGUSR2. Valve's devkit client (devkit_client.screenshot) uses the
# same signal and directory for its Screenshot button.
SCREENSHOT_REMOTE_DIR = "/tmp"
SCREENSHOT_REMOTE_PATTERN = "gamescope*.png"
# Valve waits 100 x 0.1 s for the file to appear; so do we.
SCREENSHOT_TIMEOUT = 10.0
SCREENSHOT_POLL = 0.1

PNG_SIGNATURE = b"\x89PNG\r\n\x1a\n"
# Every complete PNG ends with an empty IEND chunk: zero length, "IEND", CRC.
PNG_TRAILER = b"\x00\x00\x00\x00IEND\xaeB`\x82"


class ScreenshotError(RuntimeError):
    """The device answered but did not produce a usable screenshot.
    classify_error maps it, like any RuntimeError, to "script-error"."""


def screenshot_prefix(prefix: str | None) -> str:
    """Turn a device name into a safe file-name prefix.

    The prefix only names the local file, so anything outside
    [A-Za-z0-9._-] becomes '_', leading dots and dashes are dropped (no
    hidden files, nothing that reads as an option), and the result is
    capped at 64 characters. An empty result falls back to "screenshot"."""
    cleaned = "".join(
        ch if ch.isascii() and (ch.isalnum() or ch in "._-") else "_" for ch in prefix or ""
    )
    cleaned = cleaned.lstrip(".-")[:64]
    return cleaned or "screenshot"


def _reserve_screenshot_path(directory: Path, stem: str):
    """Create <stem>.png in directory, or <stem>_001.png and so on if that
    name is taken, and return (path, open file). O_EXCL makes the choice
    safe when several devices are captured into one directory at once."""
    for i in range(1000):
        name = f"{stem}.png" if i == 0 else f"{stem}_{i:03}.png"
        path = directory / name
        try:
            return path, open(path, "xb")
        except FileExistsError:
            continue
    raise FileExistsError(f"no free file name for {stem}.png in {directory}")


def _is_complete_png(data: bytes) -> bool:
    return data.startswith(PNG_SIGNATURE) and data.endswith(PNG_TRAILER)


def cmd_screenshot(args: argparse.Namespace) -> None:
    """Capture the device's screen through gamescope and download it.

    Works the way Valve's devkit client's Screenshot button does: remove
    old /tmp/gamescope*.png files, send gamescope SIGUSR2, wait for the new
    file, then fetch it over SFTP. Two differences: gamescope writes the
    file asynchronously, so a file that isn't a complete PNG yet is fetched
    again until it is; and the remote copy is removed afterwards so captures
    don't pile up in the device's tmpfs.
    """
    directory = Path(args.directory).expanduser()
    # Raises FileExistsError (invalid-input) if the path is a file.
    directory.mkdir(parents=True, exist_ok=True)

    ns = _machine_args(args.machine, args.login)
    ssh = dk._open_ssh_for_args(ns)

    remote_dir = shlex.quote(SCREENSHOT_REMOTE_DIR)
    dk._simple_ssh(ssh, f"rm -f {remote_dir}/{SCREENSHOT_REMOTE_PATTERN}", silent=True)

    pids_text, _, pidof_status = dk._simple_ssh(ssh, "pidof gamescope", silent=True)
    pids = pids_text.split()
    if pidof_status != 0 or not pids or not all(pid.isdigit() for pid in pids):
        raise ScreenshotError(
            "gamescope is not running on the device, so it cannot take a screenshot. "
            "Switch the device to Game Mode and retry."
        )
    _, _, kill_status = dk._simple_ssh(ssh, "kill -USR2 " + " ".join(pids), silent=True)
    if kill_status != 0:
        raise ScreenshotError(f"could not signal gamescope (pid {' '.join(pids)}) on the device")

    find = f"find {remote_dir} -maxdepth 1 -type f -name {shlex.quote(SCREENSHOT_REMOTE_PATTERN)}"
    stem = screenshot_prefix(args.prefix) + "_" + time.strftime("%Y%m%d-%H%M%S")
    sftp = None
    local_path = None
    deadline = time.monotonic() + SCREENSHOT_TIMEOUT
    try:
        while True:
            out_text, _, status = dk._simple_ssh(ssh, find, silent=True)
            remote_paths = sorted(line for line in out_text.splitlines() if line.strip())
            if status == 0 and remote_paths:
                remote_path = remote_paths[-1]
                if sftp is None:
                    sftp = ssh.open_sftp()
                if local_path is None:
                    local_path, handle = _reserve_screenshot_path(directory, stem)
                else:
                    handle = open(local_path, "wb")
                with handle:
                    sftp.getfo(remote_path, handle)
                data = local_path.read_bytes()
                if _is_complete_png(data):
                    dk._simple_ssh(ssh, f"rm -f {shlex.quote(remote_path)}", silent=True)
                    emit(True, {"path": str(local_path.resolve()), "bytes": len(data)})
                    local_path = None  # keep it
                    return
            if time.monotonic() >= deadline:
                raise ScreenshotError(
                    f"gamescope did not write a complete screenshot within {SCREENSHOT_TIMEOUT:g} s"
                )
            time.sleep(SCREENSHOT_POLL)
    finally:
        if local_path is not None:
            local_path.unlink(missing_ok=True)
        if sftp is not None:
            sftp.close()


def cmd_shell_command(args: argparse.Namespace) -> None:
    """Run a single remote command over SSH and return its output (non-interactive)."""
    ns = _machine_args(args.machine, args.login)
    ssh = dk._open_ssh_for_args(ns)
    out_text, err_text, exit_status = dk._simple_ssh(ssh, args.cmd, silent=True)
    emit(True, {"stdout": out_text, "stderr": err_text, "exit_status": exit_status})


def cmd_discover(args: argparse.Namespace) -> None:
    """Browse mDNS/Bonjour for `_steamos-devkit._tcp.local.` services and
    report what's found within --timeout seconds. Useful to find a devkit's
    address/service-name without knowing its IP ahead of time (e.g. right
    after connecting a Steam Deck to the same Wi-Fi network).

    "address" is the devkit's IPv4 address, or null for one that announced
    none (IPv6 only): the rest of lazydeck connects over IPv4."""
    zc = zeroconf.Zeroconf()
    try:
        listener = dk.ServiceListener(zc)
        # dk.ServiceListener is duck-typed rather than a zeroconf.ServiceListener
        # subclass. ServiceBrowser accepts it (it checks hasattr(add_service));
        # only the vendored annotation is nominal.
        zeroconf.ServiceBrowser(zc, dk.STEAM_DEVKIT_TYPE, listener)  # ty: ignore[invalid-argument-type]
        time.sleep(args.timeout)

        # snapshot_devkits() resolves name/address/port atomically under the
        # listener's lock, so iterating results here can't race with the
        # zeroconf browser thread mutating the underlying dict.
        found = [
            {"name": name, "address": address, "port": port}
            for name, address, port in listener.snapshot_devkits()
        ]
        emit(True, found)
    finally:
        # ServiceListener() sets a module-level singleton; clear it so a
        # second `discover` call in the same interpreter (unlikely, since
        # cli.py is invoked fresh per-command, but defensive) doesn't assert.
        dk.g_zeroconf_listener = None
        zc.close()


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description=__doc__)
    sub = p.add_subparsers(dest="command", required=True)

    def add(name, func, needs_login=True):
        sp = sub.add_parser(name)
        sp.add_argument("--machine", required=True, help="hostname, IP, or mDNS service name")
        if needs_login:
            sp.add_argument("--login", default=None, help="remote username override")
        sp.set_defaults(func=func)
        return sp

    add("register", cmd_register, needs_login=False)
    add("status", cmd_status)
    add("connection-info", cmd_connection_info)
    add("list-games", cmd_list_games)

    sp = add("deploy", cmd_deploy)
    sp.add_argument("--name", required=True, help="gameid / shortcut name")
    sp.add_argument("--directory", required=True, help="local build directory to rsync up")
    sp.add_argument("--delete-extraneous", action="store_true")
    sp.add_argument(
        "--argv",
        nargs=argparse.REMAINDER,
        default=None,
        help=(
            "command-line the shortcut launches with; must be the last "
            "flag on the command line since REMAINDER captures every "
            "token after it verbatim, including ones starting with '-' "
            "(e.g. --fullscreen). With plain nargs='*', argparse stops "
            "consuming as soon as it sees a token that looks like an "
            "option and errors out on it as unrecognized, which broke "
            "any argv entry starting with '-'."
        ),
    )

    sp = add("launch", cmd_launch)
    sp.add_argument("--name", required=True, help="gameid / shortcut name of a deployed title")

    sp = add("delete", cmd_delete)
    sp.add_argument("--name", required=True)

    sp = add("sync-logs", cmd_sync_logs)
    sp.add_argument("--name", required=True)
    sp.add_argument("--directory", required=True, help="local directory to receive logs")

    sp = add("screenshot", cmd_screenshot)
    sp.add_argument("--directory", required=True, help="local directory to save the PNG into")
    sp.add_argument(
        "--prefix", default=None, help="file name prefix, usually the device name (sanitized)"
    )

    sp = add("run", cmd_shell_command)
    sp.add_argument("--cmd", required=True, help="remote shell command to execute")

    sp = sub.add_parser("discover", help="browse mDNS for devkits on the LAN")
    sp.add_argument("--timeout", type=float, default=4.0, help="seconds to listen (default: 4)")
    sp.set_defaults(func=cmd_discover)

    return p


def main(argv=None) -> int:
    logging.basicConfig(stream=sys.stderr, level=logging.WARNING)
    args = build_parser().parse_args(argv)
    try:
        args.func(args)
    except Exception as exc:  # noqa: BLE001 - surfaced to caller as JSON
        message = str(exc)
        if isinstance(exc, json.JSONDecodeError):
            # On its own the message is "Expecting value: line 1 column 1
            # (char 0)", which says nothing about where it came from.
            message = f"the device's answer was not the JSON lazydeck expected ({exc})"
        emit(False, error=message, error_kind=classify_error(exc))
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
