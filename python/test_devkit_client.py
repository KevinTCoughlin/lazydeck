"""Regression tests for lazydeck's changes at the vendored devkit_client
boundary: remote-shell quoting of user-supplied game names (finding #5),
thread-safe discovery snapshots (finding #7), and the persistent
trust-on-first-use SSH host-key policy (SSH finding).

We import ``cli`` first: it inserts the vendored ``python/vendor`` directory
onto ``sys.path`` as a side effect, which is how the bridge itself loads the
library, so tests exercise exactly what ships."""

import os
import shlex
import socket
import tempfile
import threading
import unittest
from types import SimpleNamespace
from unittest import mock

import cli  # noqa: F401  (import side effect: puts vendor/ on sys.path)

dk = cli.dk
import paramiko  # noqa: E402  (only importable after cli sets sys.path)


class GameNameQuotingTests(unittest.TestCase):
    """Finding #5: user-supplied game names are interpolated into remote shell
    commands run over SSH. They must be shell-quoted so a name can never inject
    additional commands on the device."""

    def test_new_or_ensure_game_quotes_gameid(self):
        dangerous = "game; rm -rf ~"
        args = SimpleNamespace(
            name=dangerous,
            machine="deck",
            directory="/local/dir",
            delete_extraneous=False,
            skip_newer_files=False,
            verify_checksums=False,
            filter_args=[],
            steam_play_debug=dk.SteamPlayDebug.Disabled,
            cancel_signal=SimpleNamespace(connect=lambda fn: None),
            argv=[],
            env_vars={},
            force_appid="",
            deps=None,
        )
        ssh = mock.Mock()
        client = mock.Mock()
        machine = SimpleNamespace(address="10.0.0.5")

        def fake_ssh(_ssh, command, **_kwargs):
            if "steamos-prepare-upload" in command:
                return ('{"user": "deck", "directory": "/remote/dir"}', "", 0)
            # steam-client-create-shortcut path
            return ('{"success": "created"}', "", 0)

        with (
            mock.patch.object(
                dk, "_open_ssh_for_args_all", return_value=(ssh, client, machine)
            ),
            mock.patch.object(dk, "_simple_ssh", side_effect=fake_ssh) as simple,
        ):
            dk.new_or_ensure_game(args)

        remote_cmd = simple.call_args_list[0].args[1]
        self.assertIn("steamos-prepare-upload", remote_cmd)
        self.assertIn(shlex.quote(dangerous), remote_cmd)
        # The raw, unquoted injection must not survive into the command line.
        self.assertNotIn("--gameid game; rm", remote_cmd)

    def test_delete_title_quotes_gameid(self):
        dangerous = "title; reboot"
        args = SimpleNamespace(
            gameid=dangerous, delete_all=False, reset_steam_client=False
        )
        with (
            mock.patch.object(dk, "_open_ssh_for_args", return_value=mock.Mock()),
            mock.patch.object(dk, "_simple_ssh", return_value=("", "", 0)) as simple,
        ):
            dk.delete_title(args)

        remote_cmd = simple.call_args.args[1]
        self.assertIn(shlex.quote(dangerous), remote_cmd)
        self.assertNotIn("--delete-title title; reboot", remote_cmd)


class ServiceListenerSnapshotTests(unittest.TestCase):
    """Finding #7: discovery iterated the devkits dict while the zeroconf
    browser thread mutated it. snapshot_devkits() must resolve results
    atomically under the listener lock."""

    def setUp(self):
        dk.g_zeroconf_listener = None

    def tearDown(self):
        dk.g_zeroconf_listener = None

    def _info(self, ip, port):
        return SimpleNamespace(addresses=[socket.inet_aton(ip)], port=port)

    def test_snapshot_resolves_addresses(self):
        listener = dk.ServiceListener(mock.Mock())
        with listener._lock:
            listener.devkits["deck"] = self._info("10.0.0.5", 32000)
            listener.devkits["machine"] = self._info("10.0.0.6", 32001)
        snap = sorted(listener.snapshot_devkits())
        self.assertEqual(
            snap,
            [("deck", "10.0.0.5", 32000), ("machine", "10.0.0.6", 32001)],
        )

    def test_snapshot_survives_concurrent_mutation(self):
        listener = dk.ServiceListener(mock.Mock())
        info = self._info("10.0.0.5", 32000)
        stop = threading.Event()
        errors = []

        def mutate():
            i = 0
            try:
                while not stop.is_set():
                    # add_service/remove_service hold the same lock in real code.
                    with listener._lock:
                        listener.devkits[f"d{i % 64}"] = info
                        if i % 3 == 0 and listener.devkits:
                            listener.devkits.pop(next(iter(listener.devkits)), None)
                    i += 1
            except Exception as exc:  # pragma: no cover - failure path
                errors.append(exc)

        t = threading.Thread(target=mutate)
        t.start()
        try:
            for _ in range(3000):
                # Must never raise "dictionary changed size during iteration".
                listener.snapshot_devkits()
        finally:
            stop.set()
            t.join()
        self.assertEqual(errors, [])


class DeviceLoginTests(unittest.TestCase):
    """A devkit reports its own login (mDNS TXT, /properties.json,
    /login-name), and that login becomes the user part of the rsync/ssh
    `user@host` arguments and the /home/<login>/ remote paths. A hostile
    device must not be able to smuggle an option or a path through it."""

    def _resolve(self, properties):
        import io
        import json

        def fake_urlopen(request, timeout=None):
            return io.BytesIO(json.dumps(properties).encode())

        with mock.patch.object(dk.urllib.request, "urlopen", fake_urlopen):
            return dk.resolve_machine("192.0.2.10", need_login=True, need_devkit1=False)

    def test_plain_login_accepted(self):
        self.assertEqual(self._resolve({"login": "deck"}).login, "deck")
        self.assertEqual(self._resolve({"login": "steam_dev-1"}).login, "steam_dev-1")

    def test_hostile_login_rejected(self):
        for login in (
            "-oProxyCommand=touch /tmp/x",
            "--rsh=sh",
            "a b",
            "a\nb",
            "a@b",
            "a:b",
            "../..",
            "..",
            "",
            7,
            ["deck"],
        ):
            with self.subTest(login=login), self.assertRaises(ValueError):
                self._resolve({"login": login})

    def test_hostile_login_is_invalid_input(self):
        with self.assertRaises(ValueError) as cm:
            self._resolve({"login": "-x"})
        self.assertEqual(cli.classify_error(cm.exception), "invalid-input")

    def test_configured_login_checked_too(self):
        with self.assertRaises(ValueError):
            dk.resolve_machine("192.0.2.10", login="-x", need_login=True, need_devkit1=False)

    def test_new_or_ensure_game_rejects_hostile_prepare_upload_user(self):
        for bad_user in ("--rsh=sh -c id", "-e sh", "", None, "a b", "../root", "deck@evil"):
            args = SimpleNamespace(
                name="MyGame",
                machine="deck",
                directory="/local/dir",
                delete_extraneous=False,
                skip_newer_files=False,
                verify_checksums=False,
                filter_args=[],
                steam_play_debug=dk.SteamPlayDebug.Disabled,
                cancel_signal=SimpleNamespace(connect=lambda fn: None),
                argv=[],
                env_vars={},
                force_appid="",
                deps=None,
            )
            ssh = mock.Mock()
            client = mock.Mock()
            machine = SimpleNamespace(address="10.0.0.5")
            import json as _json

            with (
                self.subTest(user=bad_user),
                mock.patch.object(
                    dk, "_open_ssh_for_args_all", return_value=(ssh, client, machine)
                ),
                mock.patch.object(
                    dk,
                    "_simple_ssh",
                    return_value=(
                        _json.dumps({"user": bad_user, "directory": "/remote/dir"}),
                        "",
                        0,
                    ),
                ),
                self.assertRaises(ValueError),
            ):
                dk.new_or_ensure_game(args)
            client.rsync_transfer.assert_not_called()

    def test_rsync_transfer_rejects_hostile_user_and_separates_operands(self):
        with tempfile.TemporaryDirectory() as tmp:
            client = dk.DevkitClient()
            client.keypath = os.path.join(tmp, "devkit_rsa")
            client.ssh_known_hosts = os.path.join(tmp, "known_hosts")

            for bad_user in ("--rsh=sh -c id", "-e sh", "", None, "a b", "deck@evil"):
                fake_proc = mock.Mock()
                fake_proc.stdout.readline.return_value = b""
                fake_proc.poll.return_value = 0
                fake_proc.wait.return_value = 0
                with (
                    self.subTest(user=bad_user),
                    mock.patch.object(dk.subprocess, "Popen", return_value=fake_proc) as popen_mock,
                    self.assertRaises(ValueError),
                ):
                    client.rsync_transfer(tmp, bad_user, "192.0.2.10", "/home/deck/x")
                popen_mock.assert_not_called()

            captured = {}

            def fake_popen(cmd, **_kwargs):
                captured["cmd"] = cmd
                proc = mock.Mock()
                proc.stdout.readline.return_value = b""
                proc.poll.return_value = 0
                proc.wait.return_value = 0
                return proc

            with mock.patch.object(dk.subprocess, "Popen", fake_popen):
                client.rsync_transfer(tmp, "deck", "192.0.2.10", "/home/deck/x")
            cmd = captured["cmd"]
            self.assertIn("--", cmd)
            sep_idx = cmd.index("--")
            self.assertEqual(
                cmd[sep_idx + 1 :],
                [f"{tmp.rstrip('/')}/", "deck@192.0.2.10:/home/deck/x/"],
            )


class FakeDevkitService:
    """A one-shot-per-connection HTTP server on 127.0.0.1 standing in for
    the devkit service (port 32000 on a real device). answer(path) returns
    the raw bytes to send back for a request path, or None to close the
    connection without a word."""

    def __init__(self, answer):
        self.answer = answer
        self.sock = socket.socket()
        self.sock.bind(("127.0.0.1", 0))
        self.sock.listen(8)
        self.port = self.sock.getsockname()[1]
        threading.Thread(target=self._loop, daemon=True).start()

    def _loop(self):
        while True:
            try:
                conn, _ = self.sock.accept()
            except OSError:
                return
            with conn:
                try:
                    request = conn.recv(65536)
                    reply = self.answer(request.split(b" ")[1].decode())
                    if reply is not None:
                        conn.sendall(reply)
                except OSError:
                    pass

    def close(self):
        self.sock.close()


def http_reply(body, status="200 OK"):
    head = f"HTTP/1.1 {status}\r\nContent-Length: {len(body)}\r\nConnection: close\r\n\r\n"
    return head.encode() + body


class DevkitServiceAnswerTests(unittest.TestCase):
    """resolve_machine against what a device (or something else on the
    devkit port) actually sends back over HTTP."""

    def resolve(self, answer, login=None):
        service = FakeDevkitService(answer)
        self.addCleanup(service.close)
        with mock.patch.object(dk, "REQUEST_TIMEOUT", 0.5):
            return dk.resolve_machine(
                "127.0.0.1", login=login, need_login=True, need_devkit1=False,
                http_port=service.port,
            )

    def test_configured_login_overrides_the_devices(self):
        # devices.toml's login is an override; /properties.json used to
        # replace it with the device's own answer.
        def answer(path):
            return http_reply(b'{"login": "deck"}')

        self.assertEqual(self.resolve(answer, login="builder").login, "builder")
        self.assertEqual(self.resolve(answer).login, "deck")

    def test_configured_login_skips_http_probe_when_devkit1_not_needed(self):
        requested = []

        def answer(path):
            requested.append(path)
            return http_reply(b'{"login": "deck", "devkit1": "devkit-1"}')

        service = FakeDevkitService(answer)
        self.addCleanup(service.close)
        with mock.patch.object(dk, "REQUEST_TIMEOUT", 0.5):
            machine = dk.resolve_machine(
                "127.0.0.1",
                login="builder",
                need_login=True,
                need_devkit1=False,
                http_port=service.port,
            )
            self.assertEqual(machine.login, "builder")
            self.assertEqual(requested, [])

            # When devkit1 IS required, /properties.json is still queried while
            # preserving the configured login override.
            machine_with_devkit1 = dk.resolve_machine(
                "127.0.0.1",
                login="builder",
                need_login=True,
                need_devkit1=True,
                http_port=service.port,
            )
            self.assertEqual(machine_with_devkit1.login, "builder")
            self.assertEqual(machine_with_devkit1.devkit1, ("devkit-1",))
            self.assertEqual(requested, ["/properties.json"])

    def test_sync_logs_with_configured_login_skips_http_probe(self):
        requested = []

        def answer(path):
            requested.append(path)
            return http_reply(b'{"login": "deck"}')

        service = FakeDevkitService(answer)
        self.addCleanup(service.close)
        with tempfile.TemporaryDirectory() as tmp:
            fake_client = mock.Mock()
            args = SimpleNamespace(
                machine="127.0.0.1",
                login="builder",
                machine_name_type=dk.MachineNameType.ADDRESS,
                http_port=service.port,
                local_folder=tmp,
            )
            with (
                mock.patch.object(dk, "REQUEST_TIMEOUT", 0.5),
                mock.patch.object(dk, "DevkitClient", return_value=fake_client),
            ):
                dk.sync_logs(args)

        self.assertEqual(requested, [])
        self.assertEqual(fake_client.rsync_transfer.call_count, 2)
        for call in fake_client.rsync_transfer.call_args_list:
            self.assertEqual(call.args[1], "builder")

    def test_malformed_properties_fall_back_to_login_name(self):
        for body in (
            b"<html>not a devkit</html>",
            b"[]",
            b'"login"',
            b"null",
            b'{"settings": 5, "login": "deck"}',
            b'{"settings": "{", "login": "deck"}',
            b'{"devkit1": 5, "login": "deck"}',
            b'{"devkit1": [1, 2], "login": "deck"}',
            b'{"login": "deck", "pad": "' + b"x" * (dk.MAX_PROPERTIES_BYTES + 1) + b'"}',
        ):
            def answer(path, body=body):
                if path == "/properties.json":
                    return http_reply(body)
                return http_reply(b"deck\n")

            with self.subTest(body=body[:40]):
                self.assertEqual(self.resolve(answer).login, "deck")

    def test_no_login_answer_is_unreachable(self):
        # Without a login paramiko would log in as the local user and rsync
        # would get "None@host"; the failure then read as auth-failed.
        answers = {
            "404": lambda path: http_reply(b"nope", "404 Not Found"),
            "silent": lambda path: None,
            "not http": lambda path: b"GARBAGE\r\n\r\n",
            "bad utf-8": lambda path: http_reply(b"\xff\xfe")
            if path == "/login-name" else http_reply(b"{}"),
        }
        for name, answer in answers.items():
            with self.subTest(name), self.assertRaises(dk.LoginUnknownError) as cm:
                self.resolve(answer)
            self.assertEqual(cli.classify_error(cm.exception), "unreachable")


class PersistentHostKeyPolicyTests(unittest.TestCase):
    """SSH finding: dedicated, persistent trust-on-first-use host key policy
    replacing the silent AutoAddPolicy."""

    @classmethod
    def setUpClass(cls):
        # ECDSA generation is fast; reuse a couple of distinct keys.
        cls.key_a = paramiko.ECDSAKey.generate()
        cls.key_b = paramiko.ECDSAKey.generate()

    def _policy(self, path, strict):
        return dk.PersistentHostKeyPolicy(path=path, strict=strict)

    def test_trust_on_first_use_records_and_accepts(self):
        with tempfile.TemporaryDirectory() as d:
            path = os.path.join(d, "known_hosts")
            policy = self._policy(path, strict=False)
            policy.missing_host_key(mock.Mock(), "deck.local", self.key_a)
            self.assertTrue(os.path.exists(path))
            saved = paramiko.HostKeys()
            saved.load(path)
            self.assertTrue(saved.check("deck.local", self.key_a))

    def test_matching_key_accepts(self):
        with tempfile.TemporaryDirectory() as d:
            path = os.path.join(d, "known_hosts")
            policy = self._policy(path, strict=False)
            policy.missing_host_key(mock.Mock(), "deck.local", self.key_a)
            # Same key again: must not raise.
            policy.missing_host_key(mock.Mock(), "deck.local", self.key_a)

    def test_mismatch_nonstrict_accepts_with_warning(self):
        with tempfile.TemporaryDirectory() as d:
            path = os.path.join(d, "known_hosts")
            policy = self._policy(path, strict=False)
            policy.missing_host_key(mock.Mock(), "deck.local", self.key_a)
            with self.assertLogs(dk.logger, level="WARNING") as logs:
                # Different key, non-strict: backward-compatible warn + accept.
                policy.missing_host_key(mock.Mock(), "deck.local", self.key_b)
            self.assertTrue(any("does not match" in m for m in logs.output))

    def test_mismatch_strict_raises(self):
        with tempfile.TemporaryDirectory() as d:
            path = os.path.join(d, "known_hosts")
            policy = self._policy(path, strict=True)
            policy.missing_host_key(mock.Mock(), "deck.local", self.key_a)
            with self.assertRaises(paramiko.SSHException):
                policy.missing_host_key(mock.Mock(), "deck.local", self.key_b)

    def test_ssh_strict_env_toggle(self):
        with mock.patch.dict(os.environ, {"LAZYDECK_SSH_STRICT": "1"}):
            self.assertTrue(dk.ssh_strict_host_keys())
        with mock.patch.dict(os.environ, {"LAZYDECK_SSH_STRICT": "on"}):
            self.assertTrue(dk.ssh_strict_host_keys())
        with mock.patch.dict(os.environ, {"LAZYDECK_SSH_STRICT": "off"}):
            self.assertFalse(dk.ssh_strict_host_keys())
        with mock.patch.dict(os.environ, {"LAZYDECK_SSH_STRICT": ""}):
            self.assertFalse(dk.ssh_strict_host_keys())


class RsyncSshTimeoutTests(unittest.TestCase):
    """rsync's ssh must give up on a devkit that doesn't answer instead of
    holding a deploy or log sync for the OS's TCP timeouts."""

    def _client(self, tmp):
        client = dk.DevkitClient()
        client.keypath = os.path.join(tmp, "devkit_rsa")
        client.ssh_known_hosts = os.path.join(tmp, "known hosts")
        return client

    def test_rsh_sets_connect_timeout_and_keepalives(self):
        with tempfile.TemporaryDirectory() as tmp:
            client = self._client(tmp)
            captured = {}

            def fake_popen(cmd, **_kwargs):
                captured["cmd"] = cmd
                proc = mock.Mock()
                proc.stdout.readline.return_value = b""
                proc.poll.return_value = 0
                proc.wait.return_value = 0
                return proc

            with mock.patch.object(dk.subprocess, "Popen", fake_popen):
                client.rsync_transfer(tmp, "deck", "192.0.2.10", "/home/deck/x")
            cmd = captured["cmd"]
            rsh = shlex.split(cmd[cmd.index("-e") + 1])
            for opt in (
                f"ConnectTimeout={dk.SSH_CONNECT_TIMEOUT}",
                "ServerAliveInterval=15",
                "ServerAliveCountMax=3",
            ):
                self.assertIn(opt, rsh)
                self.assertEqual(rsh[rsh.index(opt) - 1], "-o")

    def test_rsync_gives_up_on_silent_devkit(self):
        """A fake devkit on 127.0.0.1 accepts the TCP connection and never
        sends an SSH banner. Real rsync and ssh must fail within the connect
        timeout."""
        import shutil
        import subprocess
        import time

        real_ssh, rsync = shutil.which("ssh"), shutil.which("rsync")
        if not real_ssh or not rsync:
            self.skipTest("needs ssh and rsync")
        listener = socket.socket()
        listener.bind(("127.0.0.1", 0))
        listener.listen(4)
        held = []

        def accept():
            while True:
                try:
                    conn, _ = listener.accept()
                except OSError:
                    return
                held.append(conn)  # silent

        threading.Thread(target=accept, daemon=True).start()
        port = listener.getsockname()[1]
        try:
            with tempfile.TemporaryDirectory() as tmp:
                # The rsh command can't take a port, so a wrapper adds one.
                wrapper = os.path.join(tmp, "ssh")
                with open(wrapper, "w") as f:
                    f.write(
                        "#!/bin/sh\n"
                        f"exec {shlex.quote(real_ssh)} -F /dev/null -o BatchMode=yes "
                        f'-p {port} "$@"\n'
                    )
                os.chmod(wrapper, 0o755)
                client = self._client(tmp)
                client.ssh, client.rsync = wrapper, rsync
                src = os.path.join(tmp, "build")
                os.mkdir(src)
                start = time.monotonic()
                with (
                    mock.patch.object(dk, "SSH_CONNECT_TIMEOUT", 1),
                    mock.patch.dict(os.environ, {"HOME": tmp}),
                    self.assertRaises(subprocess.CalledProcessError),
                ):
                    client.rsync_transfer(src, "deck", "127.0.0.1", "/home/deck/x")
                self.assertLess(time.monotonic() - start, 15)
        finally:
            listener.close()
            for conn in held:
                conn.close()


class RsyncOutputTests(unittest.TestCase):
    """rsync's output is only logged: bytes that aren't UTF-8 must neither
    fail the transfer nor leave rsync running."""

    def _fake_rsync(self, tmp, body):
        path = os.path.join(tmp, "rsync")
        with open(path, "w") as f:
            f.write("#!/bin/sh\n" + body)
        os.chmod(path, 0o755)
        client = dk.DevkitClient()
        client.keypath = os.path.join(tmp, "devkit_rsa")
        client.ssh_known_hosts = os.path.join(tmp, "known_hosts")
        client.rsync = path
        src = os.path.join(tmp, "build")
        os.mkdir(src)
        return client, src

    def test_non_utf8_output_does_not_fail_the_transfer(self):
        with tempfile.TemporaryDirectory() as tmp:
            client, src = self._fake_rsync(
                tmp, "printf 'build/caf\\351.pak\\n'\nprintf 'build/ok\\n'\nexit 0\n"
            )
            self.assertEqual(client.rsync_transfer(src, "deck", "192.0.2.10", "/x"), 0)
            self.assertIsNone(client.rsync_process)

    def test_rsync_is_stopped_when_reading_fails(self):
        with tempfile.TemporaryDirectory() as tmp:
            client, src = self._fake_rsync(
                tmp, "echo one\nexec sleep 60\n"
            )
            real_popen = dk.subprocess.Popen
            procs, pipes = [], []

            def popen(*args, **kwargs):
                proc = real_popen(*args, **kwargs)
                procs.append(proc)
                stdout = proc.stdout
                assert stdout is not None
                pipes.append(stdout)

                class Failing:
                    def readline(self, *a):
                        stdout.readline(*a)
                        raise OSError("read failed")

                setattr(proc, "stdout", Failing())
                return proc

            with (
                mock.patch.object(dk.subprocess, "Popen", popen),
                self.assertRaises(OSError),
            ):
                client.rsync_transfer(src, "deck", "192.0.2.10", "/x")
            # Without the fix rsync (here a sleep 60) is still running.
            self.assertIsNotNone(procs[0].poll())
            self.assertIsNone(client.rsync_process)
            pipes[0].close()


class DevkitKeyPermissionsTests(unittest.TestCase):
    """_fix_key_permissions must use POSIX chmod on macOS (Darwin), not the
    Windows icacls.exe fallback."""

    def test_fix_key_permissions_uses_chmod_on_macos(self):
        with tempfile.TemporaryDirectory() as tmp:
            key_path = os.path.join(tmp, "devkit_rsa")
            pubkey_path = os.path.join(tmp, "devkit_rsa.pub")
            for p in (key_path, pubkey_path):
                with open(p, "w") as f:
                    f.write("placeholder")
                os.chmod(p, 0o644)

            with (
                mock.patch.object(dk.platform, "system", return_value="Darwin"),
                mock.patch.object(dk.subprocess, "run") as run_mock,
            ):
                dk._fix_key_permissions(key_path, pubkey_path)

            run_mock.assert_not_called()
            self.assertEqual(os.stat(key_path).st_mode & 0o777, 0o400)
            self.assertEqual(os.stat(pubkey_path).st_mode & 0o777, 0o400)

    def test_ensure_devkit_key_works_on_macos(self):
        with tempfile.TemporaryDirectory() as tmp:
            with (
                mock.patch.object(dk.platform, "system", return_value="Darwin"),
                mock.patch.object(dk.appdirs, "user_config_dir", return_value=tmp),
            ):
                key1, key_path, pubkey_path = dk.ensure_devkit_key()
                key2, _, _ = dk.ensure_devkit_key()

            self.assertEqual(key1.get_base64(), key2.get_base64())
            self.assertEqual(os.stat(key_path).st_mode & 0o777, 0o400)
            self.assertEqual(os.stat(pubkey_path).st_mode & 0o777, 0o400)
            with open(pubkey_path) as f:
                self.assertIn(key1.get_base64(), f.read())


class SimpleSSHDrainTests(unittest.TestCase):
    """_simple_ssh must drain stdout and stderr concurrently before calling
    recv_exit_status(), matching ssh_command(), so a command whose output
    exceeds Paramiko's SSH channel window cannot deadlock."""

    def test_simple_ssh_drains_stdout_and_stderr_before_recv_exit_status(self):
        stdout_drained = threading.Event()
        stderr_drained = threading.Event()
        both_reading = threading.Event()
        reading_count = 0
        count_lock = threading.Lock()

        def mark_reading():
            nonlocal reading_count
            with count_lock:
                reading_count += 1
                if reading_count == 2:
                    both_reading.set()

        class BlockingChannel:
            def recv_exit_status(self):
                # In Paramiko, when the remote command fills the channel
                # window, it cannot exit until both stdout and stderr are
                # drained. Failing fast here turns that deadlock into a
                # deterministic test failure.
                if not (stdout_drained.wait(timeout=0.5) and stderr_drained.wait(timeout=0.5)):
                    raise TimeoutError("deadlock: recv_exit_status called before streams drained")
                return 0

        class FakeStream:
            def __init__(self, payload: bytes, drained: threading.Event):
                self.channel = BlockingChannel()
                self._payload = payload
                self._drained = drained

            def read(self):
                mark_reading()
                # Verify both streams are drained concurrently (a sequential
                # stdout.read() then stderr.read() deadlocks if stderr fills
                # the channel window first).
                if not both_reading.wait(timeout=0.5):
                    raise TimeoutError("deadlock: stdout and stderr were not drained concurrently")
                self._drained.set()
                return self._payload

        fake_ssh = mock.Mock()
        fake_ssh.exec_command.return_value = (
            None,
            FakeStream(b"out-payload", stdout_drained),
            FakeStream(b"err-payload", stderr_drained),
        )

        out_text, err_text, exit_status = dk._simple_ssh(fake_ssh, "echo hi", silent=True)
        self.assertEqual(out_text, "out-payload")
        self.assertEqual(err_text, "err-payload")
        self.assertEqual(exit_status, 0)


class ServiceListenerUpdateInfoTests(unittest.TestCase):
    """update_service_info must read the cached devkits dict under _lock and
    select a usable 4-byte IPv4 address via _ipv4_address() rather than
    crashing with OSError on truncated address records."""

    def setUp(self):
        dk.g_zeroconf_listener = None

    def tearDown(self):
        dk.g_zeroconf_listener = None

    def test_update_service_info_skips_truncated_address_and_picks_ipv4(self):
        listener = dk.ServiceListener(mock.Mock())
        with listener._lock:
            listener.devkits["deck"] = SimpleNamespace(
                addresses=[b"\x0a\x00", socket.inet_aton("10.0.0.5")],
                properties={},
            )
        machine = dk.Machine("deck")
        listener.update_service_info(machine)
        self.assertEqual(machine.address, "10.0.0.5")

    def test_update_service_info_raises_not_found_when_no_valid_ipv4(self):
        listener = dk.ServiceListener(mock.Mock())
        with listener._lock:
            listener.devkits["deck"] = SimpleNamespace(
                addresses=[b"\x0a\x00"],
                properties={},
            )
        machine = dk.Machine("deck")
        with self.assertRaises(dk.MachineNotFoundError):
            listener.update_service_info(machine)

    def test_update_service_info_survives_concurrent_cache_mutation(self):
        zc = mock.Mock()
        zc.get_service_info.return_value = SimpleNamespace(
            addresses=[socket.inet_aton("10.0.0.5")],
            properties={},
        )
        listener = dk.ServiceListener(zc)
        cached = SimpleNamespace(
            addresses=[socket.inet_aton("10.0.0.5")],
            properties={},
        )
        stop = threading.Event()
        errors = []

        def mutate():
            try:
                while not stop.is_set():
                    with listener._lock:
                        listener.devkits["deck"] = cached
                    with listener._lock:
                        listener.devkits.pop("deck", None)
            except Exception as exc:  # pragma: no cover - failure path
                errors.append(exc)

        t = threading.Thread(target=mutate)
        t.start()
        try:
            for _ in range(2000):
                machine = dk.Machine("deck")
                listener.update_service_info(machine)
                self.assertEqual(machine.address, "10.0.0.5")
        finally:
            stop.set()
            t.join()
        self.assertEqual(errors, [])


class SshKnownHostsConfigQuotingTests(unittest.TestCase):
    """UserKnownHostsFile is parsed by ssh like an ssh_config line: it splits
    on whitespace, interprets quotes/backslashes, and expands % tokens. Both
    rsync_transfer (-e rsh) and remote_shell_command must quote and escape
    the path so OpenSSH reads it as one literal file."""

    PATHS = (
        "/Users/user/Library/Application  Support/steamos-devkit/known_hosts",
        "/tmp/50%/%d/known_hosts",
        '/tmp/it\'s "quoted"\\back\\slash/known_hosts',
        "/tmp/#hash/known_hosts",
    )

    def _resolve_with_real_ssh(self, real_ssh, ssh_args):
        import subprocess

        proc = subprocess.run(
            [real_ssh, "-G", "-F", "/dev/null", *ssh_args],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(proc.returncode, 0, f"ssh -G failed for {ssh_args!r}: {proc.stderr}")
        for line in proc.stdout.splitlines():
            if line.startswith("userknownhostsfile "):
                return line[len("userknownhostsfile ") :]
        self.fail(f"ssh -G output missing userknownhostsfile:\n{proc.stdout}")

    def test_rsync_transfer_preserves_known_hosts_path_through_real_rsync_and_ssh(self):
        import shutil
        import subprocess

        real_ssh, rsync = shutil.which("ssh"), shutil.which("rsync")
        if not real_ssh or not rsync:
            self.skipTest("needs ssh and rsync")

        for known_hosts in self.PATHS:
            with self.subTest(known_hosts=known_hosts), tempfile.TemporaryDirectory() as tmp:
                args_file = os.path.join(tmp, "ssh_args.bin")
                wrapper = os.path.join(tmp, "ssh_wrap.sh")
                with open(wrapper, "w") as f:
                    f.write(
                        "#!/bin/sh\n"
                        f'printf "%s\\0" "$@" > {shlex.quote(args_file)}\n'
                        "exit 1\n"
                    )
                os.chmod(wrapper, 0o755)

                src = os.path.join(tmp, "build")
                os.mkdir(src)
                client = dk.DevkitClient()
                client.ssh = wrapper
                client.rsync = rsync
                client.keypath = os.path.join(tmp, "devkit_rsa")
                client.ssh_known_hosts = known_hosts

                with self.assertRaises(subprocess.CalledProcessError):
                    client.rsync_transfer(src, "deck", "192.0.2.10", "/home/deck/x")

                with open(args_file, "rb") as f:
                    argv = [a.decode("utf-8") for a in f.read().split(b"\0")[:-1]]
                opt_idx = argv.index("-o")
                got = self._resolve_with_real_ssh(
                    real_ssh, ["-o", argv[opt_idx + 1], "deck@192.0.2.10"]
                )
                self.assertEqual(got, known_hosts)

    def test_remote_shell_command_preserves_known_hosts_path_and_separates_destination(self):
        import shutil

        real_ssh = shutil.which("ssh")
        if not real_ssh:
            self.skipTest("needs ssh")

        client = dk.DevkitClient()
        client.keypath = "/nonexistent/devkit_rsa"
        for known_hosts in self.PATHS:
            with (
                self.subTest(known_hosts=known_hosts),
                mock.patch.object(dk, "devkit_known_hosts_path", return_value=known_hosts),
            ):
                cmd = client.remote_shell_command("deck", "192.0.2.10")
                got = self._resolve_with_real_ssh(real_ssh, cmd[1:])
                self.assertEqual(got, known_hosts)
                self.assertIn("--", cmd)
                self.assertEqual(cmd[cmd.index("--") + 1], "deck@192.0.2.10")


if __name__ == "__main__":
    unittest.main()
