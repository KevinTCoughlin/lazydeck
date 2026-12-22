import argparse
import contextlib
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import urllib.parse
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

import cli


class DeployTests(unittest.TestCase):
    def test_deploy_passes_iterable_filter_args(self):
        with tempfile.TemporaryDirectory() as directory:
            args = argparse.Namespace(
                machine="steamdeck.local",
                login="deck",
                name="Gridlock",
                directory=directory,
                delete_extraneous=True,
                argv=["gridlock.x86_64"],
            )

            with (
                mock.patch.object(cli.dk, "new_or_ensure_game") as deploy,
                contextlib.redirect_stdout(io.StringIO()),
            ):
                cli.cmd_deploy(args)

            namespace = deploy.call_args.args[0]
            self.assertEqual(namespace.filter_args, [])
            self.assertEqual(namespace.argv, ["gridlock.x86_64"])
            self.assertEqual(namespace.directory, str(Path(directory)))
            self.assertEqual(namespace.env_vars, {})
            self.assertEqual(namespace.force_appid, "")

    def test_argv_parses_flag_like_values_via_real_parser(self):
        """Regression test for a PR #30 review comment: --argv used
        nargs="*", so argparse stopped consuming as soon as it saw a token
        that looked like an option (e.g. "--fullscreen") and errored out on
        it as unrecognized instead of treating it as an argv value. This
        drives the *real* argparse parser (not a hand-built Namespace, like
        the test above) to prove dash-prefixed argv entries now parse
        correctly. --argv must stay the last flag on the command line:
        REMAINDER captures every token after it verbatim, so anything after
        --argv is never re-parsed as its own flag."""
        with tempfile.TemporaryDirectory() as directory:
            parser = cli.build_parser()
            parsed = parser.parse_args(
                [
                    "deploy",
                    "--machine",
                    "steamdeck.local",
                    "--name",
                    "Gridlock",
                    "--directory",
                    directory,
                    "--argv",
                    "gridlock.x86_64",
                    "--fullscreen",
                    "-w",
                    "1920",
                ]
            )
            self.assertEqual(parsed.argv, ["gridlock.x86_64", "--fullscreen", "-w", "1920"])


class DeleteTests(unittest.TestCase):
    def test_delete_maps_title_to_vendor_gameid(self):
        args = argparse.Namespace(
            machine="steamdeck.local",
            login="deck",
            name="GridLock",
        )

        with (
            mock.patch.object(cli.dk, "delete_title") as delete,
            contextlib.redirect_stdout(io.StringIO()),
        ):
            cli.cmd_delete(args)

        namespace = delete.call_args.args[0]
        self.assertEqual(namespace.gameid, "GridLock")
        self.assertFalse(namespace.delete_all)
        self.assertFalse(namespace.reset_steam_client)

    def test_delete_failure_on_stderr_reports_error_message(self):
        """When steamos-delete exits non-zero and writes its error to stderr
        (leaving stdout empty), delete_title must surface the stderr detail
        rather than raising Exception('') which produces an empty error string
        in cli.py's JSON envelope."""
        err_msg = "python3: can't open file 'steamos-delete': No such file or directory\n"
        with (
            mock.patch.object(cli.dk, "_open_ssh_for_args", return_value=mock.Mock()),
            mock.patch.object(
                cli.dk,
                "_simple_ssh",
                return_value=("", err_msg, 2),
            ),
            contextlib.redirect_stdout(io.StringIO()) as output,
        ):
            code = cli.main(["delete", "--machine", "steamdeck.local", "--name", "GridLock"])

        self.assertEqual(code, 1)
        payload = json.loads(output.getvalue())
        self.assertFalse(payload["ok"])
        self.assertEqual(payload["error_kind"], "script-error")
        self.assertIn("No such file or directory", payload["error"])
        self.assertIn("exit status 2", payload["error"])

    def test_delete_failure_with_empty_output_reports_exit_status(self):
        with (
            mock.patch.object(cli.dk, "_open_ssh_for_args", return_value=mock.Mock()),
            mock.patch.object(cli.dk, "_simple_ssh", return_value=("", "", 1)),
            contextlib.redirect_stdout(io.StringIO()) as output,
        ):
            code = cli.main(["delete", "--machine", "steamdeck.local", "--name", "GridLock"])

        self.assertEqual(code, 1)
        payload = json.loads(output.getvalue())
        self.assertFalse(payload["ok"])
        self.assertEqual(payload["error_kind"], "script-error")
        self.assertIn("exit status 1", payload["error"])


class ConnectionInfoTests(unittest.TestCase):
    def test_connection_info_exposes_dedicated_host_key_policy(self):
        args = argparse.Namespace(machine="steamdeck.local", login="deck")
        machine = SimpleNamespace(address="10.0.0.5", login="deck")
        with (
            mock.patch.object(cli.dk, "resolve_machine", return_value=machine),
            mock.patch.object(cli.dk, "ensure_devkit_key", return_value=(None, "/key", None)),
            mock.patch.object(cli.dk, "devkit_known_hosts_path", return_value="/known_hosts"),
            mock.patch.object(cli.dk, "ssh_strict_host_keys", return_value=True),
            contextlib.redirect_stdout(io.StringIO()) as output,
        ):
            cli.cmd_connection_info(args)

        payload = json.loads(output.getvalue())
        self.assertEqual(payload["data"]["known_hosts_path"], "/known_hosts")
        self.assertTrue(payload["data"]["strict_host_keys"])


class SyncLogsTests(unittest.TestCase):
    """Regression coverage for finding #1: cmd_sync_logs must hand the vendored
    devkit_client.sync_logs a namespace it actually understands. The vendor
    reads ``local_folder`` (not ``directory``) and honors ``login``; the old
    code set ``directory`` and dropped ``login``, so logs never synced and any
    login override was ignored."""

    def test_sync_logs_sets_local_folder_and_preserves_login(self):
        with tempfile.TemporaryDirectory() as directory:
            args = argparse.Namespace(
                machine="steamdeck.local",
                login="gamer",
                name="Gridlock",
                directory=directory,
            )

            with (
                mock.patch.object(cli.dk, "sync_logs") as sync,
                contextlib.redirect_stdout(io.StringIO()),
            ):
                cli.cmd_sync_logs(args)

            namespace = sync.call_args.args[0]
            # The attribute the vendored API actually consumes.
            self.assertEqual(namespace.local_folder, str(Path(directory)))
            # login must survive so a per-call override reaches resolve_machine.
            self.assertEqual(namespace.login, "gamer")
            self.assertEqual(namespace.machine, "steamdeck.local")
            # The old, wrong attribute must not be what we rely on: the vendor
            # never reads ``directory``, so ensure we didn't only set that.
            self.assertTrue(hasattr(namespace, "local_folder"))

    def test_sync_logs_integration_uses_local_folder_and_login(self):
        """Drive the *real* vendored sync_logs with resolve_machine and the
        DevkitClient rsync mocked, proving the namespace attributes line up
        end-to-end (local_folder consumed, login forwarded)."""
        with tempfile.TemporaryDirectory() as directory:
            args = argparse.Namespace(
                machine="steamdeck.local",
                login="gamer",
                name="Gridlock",
                directory=directory,
            )

            resolved = SimpleNamespace(login="gamer", address="10.0.0.5")
            with (
                mock.patch.object(
                    cli.dk, "resolve_machine", return_value=resolved
                ) as resolve,
                mock.patch.object(cli.dk, "DevkitClient") as client_cls,
                contextlib.redirect_stdout(io.StringIO()),
            ):
                cli.cmd_sync_logs(args)

            # login must be forwarded to resolve_machine (it was dropped before).
            self.assertEqual(resolve.call_args.kwargs.get("login"), "gamer")

            client = client_cls.return_value
            # rsync_transfer should be invoked with local folders rooted at the
            # requested directory (steam_logs + minidump), proving local_folder
            # was honored rather than raising AttributeError on ``directory``.
            local_targets = [c.args[0] for c in client.rsync_transfer.call_args_list]
            self.assertIn(str(Path(directory) / "steam_logs"), local_targets)
            self.assertIn(str(Path(directory) / "minidump"), local_targets)


class GameNameValidationTests(unittest.TestCase):
    """Finding #5: game names cross the bridge into a remote shell command. We
    reject clearly unsafe/misparsed names early while keeping ordinary Steam
    shortcut names (spaces, Unicode, punctuation) valid."""

    def test_accepts_ordinary_names(self):
        for name in ["Gridlock", "My Game 2", "Café Deluxe", "Rock & Roll!", "游戏"]:
            self.assertEqual(cli.validate_game_name(name), name)

    def test_rejects_empty_or_whitespace(self):
        for name in ["", "   ", "\t"]:
            with self.assertRaises(ValueError):
                cli.validate_game_name(name)

    def test_rejects_control_characters(self):
        for name in ["bad\nname", "nul\x00byte", "tab\tname", "del\x7f"]:
            with self.assertRaises(ValueError):
                cli.validate_game_name(name)

    def test_rejects_leading_dash(self):
        with self.assertRaises(ValueError):
            cli.validate_game_name("--delete-all-titles")

    def test_rejects_overlong(self):
        with self.assertRaises(ValueError):
            cli.validate_game_name("x" * 256)

    def test_deploy_rejects_invalid_name_before_ssh(self):
        with tempfile.TemporaryDirectory() as directory:
            args = argparse.Namespace(
                machine="steamdeck.local",
                login="deck",
                name="bad\nname",
                directory=directory,
                delete_extraneous=False,
                argv=[],
            )
            with mock.patch.object(cli.dk, "new_or_ensure_game") as deploy:
                with self.assertRaises(ValueError):
                    cli.cmd_deploy(args)
            deploy.assert_not_called()

    def test_deploy_rejects_embedded_dash_before_ssh(self):
        """Real-hardware testing found that a '-' anywhere in the name (not
        just a leading one) makes the remote Steam client's
        create-shortcut protocol fail with a generic "missing/invalid
        arguments" error. deploy rejects it locally with a clear message
        instead of round-tripping to the device to fail opaquely. This is
        deploy-specific: list/delete/sync-logs don't go through
        create-shortcut, so they keep allowing '-' (see
        test_delete_rejects_invalid_name_before_ssh's "-rf", which is
        rejected for the unrelated leading-dash reason, not this one)."""
        with tempfile.TemporaryDirectory() as directory:
            for name in ["smoke-test", "lazydeck-mcp-smoketest", "my-game"]:
                args = argparse.Namespace(
                    machine="steamdeck.local",
                    login="deck",
                    name=name,
                    directory=directory,
                    delete_extraneous=False,
                    argv=[],
                )
                with mock.patch.object(cli.dk, "new_or_ensure_game") as deploy:
                    with self.assertRaises(ValueError):
                        cli.cmd_deploy(args)
                deploy.assert_not_called()

    def test_delete_rejects_invalid_name_before_ssh(self):
        args = argparse.Namespace(
            machine="steamdeck.local",
            login="deck",
            name="-rf",
        )
        with mock.patch.object(cli.dk, "delete_title") as delete:
            with self.assertRaises(ValueError):
                cli.cmd_delete(args)
        delete.assert_not_called()


FIXTURE_UTILS = Path(__file__).resolve().parent / "testdata" / "steamos-devkit" / "devkit-utils"
SESSION_TOKEN = "s3cret-session-token"


class _Stream:
    def __init__(self, data: bytes, exit_status: int):
        self._data = data
        self.channel = SimpleNamespace(recv_exit_status=lambda: exit_status)

    def read(self) -> bytes:
        return self._data


class LocalSSH:
    """Stands in for paramiko.SSHClient: runs each command with sh in a fake
    device home, so the real vendored _simple_ssh and Valve's real
    steam-devkit-rpc both run. Records every command it was given."""

    def __init__(self, home: Path):
        self.home = home
        self.commands: list[str] = []
        bindir = home.parent / "bin"
        bindir.mkdir(exist_ok=True)
        python3 = bindir / "python3"
        if not python3.exists():
            python3.symlink_to(sys.executable)
        self.env = {
            "HOME": str(home),
            "PATH": f"{bindir}{os.pathsep}{os.environ.get('PATH', '')}",
            "TMPDIR": str(home.parent / "tmp"),
        }
        (home.parent / "tmp").mkdir(exist_ok=True)

    def exec_command(self, cmd):
        self.commands.append(cmd)
        proc = subprocess.run(
            ["sh", "-c", cmd], env=self.env, capture_output=True, timeout=30, check=False
        )
        return None, _Stream(proc.stdout, proc.returncode), _Stream(proc.stderr, 0)


class FakeSteam(threading.Thread):
    """The Steam client's half of the devkit-1 protocol: read one command
    from ~/.steam/steam.pipe, then answer through the response file it names
    (devkit_utils.wait_on_file_response), or not at all."""

    def __init__(self, home: Path, mode: str, error_text: str = ""):
        super().__init__(daemon=True)
        self.pipe = home / ".steam" / "steam.pipe"
        self.mode = mode
        self.error_text = error_text
        self.command: str | None = None
        self.query: dict[str, list[str]] = {}
        self._stop_event = threading.Event()

    def run(self):
        while not self._stop_event.is_set():
            if self.pipe.exists() and self.pipe.stat().st_size > 0:
                self.command = self.pipe.read_text().strip()
                break
            time.sleep(0.02)
        else:
            return
        prefix = f"devkit-1 steam://devkit-1/{SESSION_TOKEN}/"
        assert self.command.startswith(prefix), self.command
        verb, _, query = self.command[len(prefix) :].partition("?")
        self.verb = verb
        self.query = urllib.parse.parse_qs(query)
        response = self.query["response"][0]
        if self.mode == "success":
            Path(response).write_text("")
        elif self.mode == "error":
            Path(response + ".error").write_text(self.error_text)
        # "silent": never answer, so the script times out.

    def stop(self):
        self._stop_event.set()


class LaunchTests(unittest.TestCase):
    """cmd_launch against Valve's real steam-devkit-rpc (see
    testdata/steamos-devkit/README.md), with only SSH and the closed Steam
    client faked."""

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        self.home = self.tmp / "home"
        steam = self.home / ".steam"
        steam.mkdir(parents=True)
        (steam / "steam.token").write_text(SESSION_TOKEN)
        # validate_steam_client only needs a live pid; ours will do.
        (steam / "steam.pid").write_text(str(os.getpid()))
        shutil.copytree(FIXTURE_UTILS, self.home / "devkit-utils")
        self.ssh = LocalSSH(self.home)

    def launch(self, name: str, steam: FakeSteam | None = None):
        if steam is not None:
            steam.start()
            self.addCleanup(steam.stop)
        with (
            mock.patch.object(cli.dk, "_open_ssh_for_args", return_value=self.ssh),
            contextlib.redirect_stdout(io.StringIO()) as output,
        ):
            code = cli.main(["launch", "--machine", "steamdeck.local", f"--name={name}"])
        if steam is not None:
            steam.join(timeout=10)
        return code, json.loads(output.getvalue())

    def test_success(self):
        steam = FakeSteam(self.home, "success")
        code, payload = self.launch("Gridlock", steam)
        self.assertEqual(code, 0, payload)
        self.assertEqual(payload["data"]["launched"], "Gridlock")
        self.assertEqual(steam.verb, "run-game/")
        self.assertEqual(steam.query["gameid"], ["Gridlock"])

    def test_error_response_is_script_error_with_steams_message(self):
        steam = FakeSteam(self.home, "error", error_text="unknown game id Gridlock")
        code, payload = self.launch("Gridlock", steam)
        self.assertEqual(code, 1)
        self.assertEqual(payload["error_kind"], "script-error")
        self.assertIn("refused to launch 'Gridlock'", payload["error"])
        self.assertIn("unknown game id Gridlock", payload["error"])
        self.assertNotIn(SESSION_TOKEN, payload["error"])

    def test_timeout_is_script_error_even_though_the_script_exits_0(self):
        steam = FakeSteam(self.home, "silent")
        code, payload = self.launch("Gridlock", steam)
        self.assertEqual(code, 1)
        self.assertEqual(payload["error_kind"], "script-error")
        self.assertIn("did not answer run-game", payload["error"])
        self.assertNotIn(SESSION_TOKEN, payload["error"])

    def test_steam_not_running(self):
        (self.home / ".steam" / "steam.pid").unlink()
        code, payload = self.launch("Gridlock")
        self.assertEqual(code, 1)
        self.assertEqual(payload["error_kind"], "script-error")
        self.assertIn("Steam client is not running", payload["error"])

    def test_missing_script_says_how_to_install_it(self):
        shutil.rmtree(self.home / "devkit-utils")
        code, payload = self.launch("Gridlock")
        self.assertEqual(code, 1)
        self.assertEqual(payload["error_kind"], "script-error")
        self.assertIn("steam-devkit-rpc is not on the device", payload["error"])
        self.assertIn("SteamOS Devkit Client", payload["error"])
        self.assertEqual(len(self.ssh.commands), 1, self.ssh.commands)

    def test_odd_characters_reach_steam_intact_and_cannot_inject(self):
        for name in ["Café Deluxe & Co", "it's $(touch pwned) `id`;", "a+b%20c?d"]:
            with self.subTest(name=name):
                steam = FakeSteam(self.home, "success")
                code, payload = self.launch(name, steam)
                self.assertEqual(code, 0, payload)
                self.assertEqual(steam.query["gameid"], [name])
                self.assertFalse((self.home / "pwned").exists())
                self.assertFalse(Path("pwned").exists())
                (self.home / ".steam" / "steam.pipe").unlink()

    def test_rejected_names_never_reach_ssh(self):
        for name in ["smoke-test", "-rf", "a=b", "bad\nname", "", "x" * 256]:
            with self.subTest(name=name):
                code, payload = self.launch(name)
                self.assertEqual(code, 1)
                self.assertEqual(payload["error_kind"], "invalid-input")
        self.assertEqual(self.ssh.commands, [])

    def test_parser_accepts_launch(self):
        parsed = cli.build_parser().parse_args(
            ["launch", "--machine", "deck", "--login", "deck", "--name", "Gridlock"]
        )
        self.assertIs(parsed.func, cli.cmd_launch)
        self.assertEqual(parsed.name, "Gridlock")



def _tiny_png() -> bytes:
    """A valid 1x1 PNG, built by hand so the tests need no image library."""
    import struct
    import zlib

    def chunk(kind: bytes, body: bytes) -> bytes:
        crc = zlib.crc32(kind + body) & 0xFFFFFFFF
        return struct.pack(">I", len(body)) + kind + body + struct.pack(">I", crc)

    ihdr = struct.pack(">IIBBBBB", 1, 1, 8, 2, 0, 0, 0)
    return (
        cli.PNG_SIGNATURE
        + chunk(b"IHDR", ihdr)
        + chunk(b"IDAT", zlib.compress(b"\x00\xff\x00\x00"))
        + chunk(b"IEND", b"")
    )


TINY_PNG = _tiny_png()

# Stands in for gamescope: on SIGUSR2 it writes a PNG into the directory it
# was given, the way gamescope writes /tmp/gamescope_<timestamp>.png.
FAKE_GAMESCOPE = r"""
import signal, sys, time
from pathlib import Path

outdir, mode, png_path, ready = Path(sys.argv[1]), sys.argv[2], sys.argv[3], sys.argv[4]
png = Path(png_path).read_bytes()
shots = 0

def shoot(signum, frame):
    global shots
    if mode == "silent":
        return
    shots += 1
    target = outdir / f"gamescope_2026-12-15_10-00-0{shots}.png"
    if mode == "partial":
        target.write_bytes(png[: len(png) // 2])
        time.sleep(0.4)
    if mode == "garbage":
        target.write_bytes(b"not a png at all")
        return
    target.write_bytes(png)

signal.signal(signal.SIGUSR2, shoot)
Path(ready).write_text("ready")
while True:
    time.sleep(0.05)
"""


class _LocalSFTP:
    def __init__(self, ssh: "ScreenshotSSH"):
        self.ssh = ssh
        self.closed = False

    def getfo(self, remote_path: str, handle) -> int:
        self.ssh.fetched.append(remote_path)
        data = Path(remote_path).read_bytes()
        handle.write(data)
        return len(data)

    def close(self):
        self.closed = True


class ScreenshotSSH(LocalSSH):
    """LocalSSH plus the SFTP download cmd_screenshot uses."""

    def __init__(self, home: Path):
        super().__init__(home)
        self.fetched: list[str] = []
        self.sftp: _LocalSFTP | None = None

    def open_sftp(self):
        self.sftp = _LocalSFTP(self)
        return self.sftp


class ScreenshotTests(unittest.TestCase):
    """cmd_screenshot with SSH run locally, a fake `pidof` and a fake
    gamescope process that answers SIGUSR2 by writing a PNG. No device."""

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.ssh = ScreenshotSSH(self.home)
        self.remote = self.tmp / "device tmp"
        self.remote.mkdir()
        self.out = self.tmp / "shots"
        self.pidfile = self.tmp / "gamescope.pid"
        pidof = self.tmp / "bin" / "pidof"
        pidof.write_text(
            "#!/bin/sh\n"
            f"[ \"$1\" = gamescope ] && [ -f '{self.pidfile}' ] && cat '{self.pidfile}' || exit 1\n"
        )
        pidof.chmod(0o755)
        for name, value in [
            ("SCREENSHOT_REMOTE_DIR", str(self.remote)),
            ("SCREENSHOT_TIMEOUT", 2.0),
            ("SCREENSHOT_POLL", 0.05),
        ]:
            patcher = mock.patch.object(cli, name, value)
            patcher.start()
            self.addCleanup(patcher.stop)

    def start_gamescope(self, mode: str):
        script = self.tmp / "fake_gamescope.py"
        script.write_text(FAKE_GAMESCOPE)
        png = self.tmp / "tiny.png"
        png.write_bytes(TINY_PNG)
        ready = self.tmp / "ready"
        proc = subprocess.Popen(
            [sys.executable, str(script), str(self.remote), mode, str(png), str(ready)]
        )
        self.addCleanup(proc.wait, 5)
        self.addCleanup(proc.kill)
        deadline = time.monotonic() + 10
        while not ready.exists():
            if time.monotonic() > deadline:
                self.fail("fake gamescope did not start")
            time.sleep(0.02)
        self.pidfile.write_text(f"{proc.pid}\n")
        return proc

    def capture(self, *extra: str):
        with (
            mock.patch.object(cli.dk, "_open_ssh_for_args", return_value=self.ssh),
            contextlib.redirect_stdout(io.StringIO()) as output,
        ):
            code = cli.main(
                ["screenshot", "--machine=steamdeck.local", f"--directory={self.out}", *extra]
            )
        return code, json.loads(output.getvalue())

    def test_success_downloads_png_and_cleans_up_the_device(self):
        self.start_gamescope("ok")
        stale = self.remote / "gamescope_2020-01-01_00-00-00.png"
        stale.write_bytes(b"an old capture")
        code, payload = self.capture("--prefix=Steam Deck")
        self.assertEqual(code, 0, payload)
        path = Path(payload["data"]["path"])
        self.assertTrue(path.is_absolute())
        self.assertEqual(path.parent, self.out.resolve())
        self.assertRegex(path.name, r"^Steam_Deck_\d{8}-\d{6}\.png$")
        self.assertEqual(path.read_bytes(), TINY_PNG)
        self.assertEqual(payload["data"]["bytes"], len(TINY_PNG))
        # The stale capture was removed before signalling, so it was never
        # mistaken for the new one, and the new one was removed after.
        self.assertEqual(list(self.remote.iterdir()), [])
        self.assertTrue(self.ssh.sftp is not None and self.ssh.sftp.closed)

    def test_partial_file_is_fetched_again_until_complete(self):
        self.start_gamescope("partial")
        code, payload = self.capture()
        self.assertEqual(code, 0, payload)
        self.assertEqual(Path(payload["data"]["path"]).read_bytes(), TINY_PNG)
        self.assertGreaterEqual(len(self.ssh.fetched), 2, self.ssh.fetched)
        self.assertEqual(len(list(self.out.iterdir())), 1)

    def test_existing_files_are_never_overwritten(self):
        self.start_gamescope("ok")
        self.out.mkdir()
        with mock.patch.object(cli.time, "strftime", return_value="20261215-100000"):
            taken = self.out / "deck_20261215-100000.png"
            taken.write_bytes(b"keep me")
            code, payload = self.capture("--prefix=deck")
        self.assertEqual(code, 0, payload)
        self.assertEqual(Path(payload["data"]["path"]).name, "deck_20261215-100000_001.png")
        self.assertEqual(taken.read_bytes(), b"keep me")

    def test_gamescope_not_running_is_a_clear_script_error(self):
        code, payload = self.capture()
        self.assertEqual(code, 1)
        self.assertEqual(payload["error_kind"], "script-error")
        self.assertIn("gamescope is not running", payload["error"])
        self.assertIn("Game Mode", payload["error"])
        self.assertFalse(any(c.startswith("kill") for c in self.ssh.commands), self.ssh.commands)

    def test_non_numeric_pidof_output_is_never_passed_to_kill(self):
        self.pidfile.write_text("1; touch pwned\n")
        code, payload = self.capture()
        self.assertEqual(code, 1)
        self.assertIn("gamescope is not running", payload["error"])
        self.assertFalse(any(c.startswith("kill") for c in self.ssh.commands), self.ssh.commands)

    def test_timeout_leaves_no_partial_local_file(self):
        self.start_gamescope("silent")
        code, payload = self.capture()
        self.assertEqual(code, 1)
        self.assertEqual(payload["error_kind"], "script-error")
        self.assertIn("did not write a complete screenshot", payload["error"])
        self.assertEqual(list(self.out.iterdir()), [])

    def test_a_file_that_never_becomes_a_png_times_out_and_is_removed(self):
        self.start_gamescope("garbage")
        code, payload = self.capture()
        self.assertEqual(code, 1)
        self.assertIn("did not write a complete screenshot", payload["error"])
        self.assertEqual(list(self.out.iterdir()), [])

    def test_directory_that_is_a_file_is_invalid_input_before_ssh(self):
        self.out.write_text("not a directory")
        code, payload = self.capture()
        self.assertEqual(code, 1)
        self.assertEqual(payload["error_kind"], "invalid-input")
        self.assertEqual(self.ssh.commands, [])

    def test_prefix_is_sanitized(self):
        cases = {
            None: "screenshot",
            "": "screenshot",
            "deck": "deck",
            "Steam Deck": "Steam_Deck",
            "../../etc/passwd": "_.._etc_passwd",
            "..hidden": "hidden",
            "-rf": "rf",
            "Café\n": "Caf__",
            "x" * 100: "x" * 64,
            "...": "screenshot",
        }
        for raw, want in cases.items():
            with self.subTest(raw=raw):
                got = cli.screenshot_prefix(raw)
                self.assertEqual(got, want)
                self.assertNotIn("/", got)
                self.assertFalse(got.startswith((".", "-")))

    def test_png_completeness(self):
        self.assertTrue(cli._is_complete_png(TINY_PNG))
        self.assertFalse(cli._is_complete_png(TINY_PNG[:-1]))
        self.assertFalse(cli._is_complete_png(TINY_PNG[1:]))
        self.assertFalse(cli._is_complete_png(b""))

    def test_parser_accepts_screenshot(self):
        parsed = cli.build_parser().parse_args(
            ["screenshot", "--machine=deck", "--login=deck", "--directory=-shots", "--prefix=-x"]
        )
        self.assertIs(parsed.func, cli.cmd_screenshot)
        self.assertEqual(parsed.directory, "-shots")
        self.assertEqual(parsed.prefix, "-x")


class DashValueParsingTests(unittest.TestCase):
    """The Go client passes every value as one --flag=value token, so a
    value starting with '-' reaches the command's own validation instead of
    argparse exiting 2 with a usage message."""

    def test_equals_form_keeps_dash_values(self):
        parser = cli.build_parser()
        cases = [
            (
                ["run", "--machine=-m", "--login=-l", "--cmd=-ls -la"],
                {"machine": "-m", "login": "-l", "cmd": "-ls -la"},
            ),
            (["launch", "--machine=m", "--name=-x"], {"name": "-x"}),
            (["delete", "--machine=m", "--name=--argv"], {"name": "--argv"}),
            (["sync-logs", "--machine=m", "--name=n", "--directory=-d"], {"directory": "-d"}),
            (
                [
                    "deploy",
                    "--machine=m",
                    "--name=a=b",
                    "--directory=--argv",
                    "--argv",
                    "-x",
                    "--y",
                ],
                {"name": "a=b", "directory": "--argv", "argv": ["-x", "--y"]},
            ),
            (["status", "--machine=", "--login="], {"machine": "", "login": ""}),
        ]
        for argv, want in cases:
            with self.subTest(argv=argv):
                args = vars(parser.parse_args(argv))
                for key, value in want.items():
                    self.assertEqual(args[key], value)

    def test_dash_name_is_invalid_input_not_usage_error(self):
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            code = cli.main(["launch", "--machine=192.0.2.10", "--name=-x"])
        self.assertEqual(code, 1)
        payload = json.loads(out.getvalue())
        self.assertEqual(payload["error_kind"], "invalid-input")


class RemoteScriptFailureTests(unittest.TestCase):
    """list-games against a device whose on-device script fails or prints
    something else. The error used to be "command failed, check console"
    (lazydeck has no console) or, for output that is not JSON, the kind
    invalid-input with "Expecting value: line 1 column 1 (char 0)"."""

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        self.home = self.tmp / "home"
        (self.home / "devkit-utils").mkdir(parents=True)
        self.ssh = LocalSSH(self.home)

    def list_games(self, script: str | None):
        if script is not None:
            (self.home / "devkit-utils" / "steamos-list-games").write_text(script)
        with (
            mock.patch.object(
                cli.dk, "_open_ssh_for_args_all", return_value=(self.ssh, None, None)
            ),
            contextlib.redirect_stdout(io.StringIO()) as output,
        ):
            code = cli.main(["list-games", "--machine", "steamdeck.local"])
        return code, json.loads(output.getvalue())

    def test_games_are_listed(self):
        code, payload = self.list_games('print(\'[{"gameid": "Gridlock"}]\')')
        self.assertEqual(code, 0, payload)
        self.assertEqual(payload["data"], [{"gameid": "Gridlock"}])

    def test_missing_script_says_what_failed(self):
        code, payload = self.list_games(None)
        self.assertEqual(code, 1)
        self.assertEqual(payload["error_kind"], "script-error")
        self.assertIn("exit status 2", payload["error"])
        self.assertIn("steamos-list-games", payload["error"])
        self.assertNotIn("check console", payload["error"])

    def test_failing_script_reports_its_last_error_line(self):
        code, payload = self.list_games(
            "import sys\nprint('warming up', file=sys.stderr)\nraise KeyError('shortcuts.vdf')"
        )
        self.assertEqual(code, 1)
        self.assertEqual(payload["error_kind"], "script-error")
        self.assertIn("exit status 1", payload["error"])
        self.assertIn("KeyError: 'shortcuts.vdf'", payload["error"])

    def test_output_that_is_not_json_is_a_script_error(self):
        code, payload = self.list_games("print('Steam is updating, try again later')")
        self.assertEqual(code, 1)
        self.assertEqual(payload["error_kind"], "script-error")
        self.assertIn("not the JSON lazydeck expected", payload["error"])


class ClassifyErrorTests(unittest.TestCase):
    # FileNotFoundError and PermissionError subclass OSError, and used to be
    # caught by the network OSError check first: a missing local rsync or an
    # unwritable log directory was reported as the device being unreachable.
    def test_local_file_errors_are_invalid_input(self):
        for exc in (
            FileNotFoundError(2, "rsync"),
            PermissionError(13, "/root/x"),
            NotADirectoryError(20, "x"),
        ):
            with self.subTest(exc=type(exc).__name__):
                self.assertEqual(cli.classify_error(exc), "invalid-input")

    def test_network_errors_are_unreachable(self):
        import socket

        for exc in (
            ConnectionRefusedError(111, "refused"),
            socket.gaierror(-2, "unknown"),
            TimeoutError(),
            OSError(113, "no route"),
        ):
            with self.subTest(exc=type(exc).__name__):
                self.assertEqual(cli.classify_error(exc), "unreachable")

    def test_value_error_is_invalid_input(self):
        self.assertEqual(cli.classify_error(ValueError("bad")), "invalid-input")


if __name__ == "__main__":
    unittest.main()
