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


if __name__ == "__main__":
    unittest.main()
