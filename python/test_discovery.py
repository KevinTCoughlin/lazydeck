"""Tests for mDNS discovery (``cli.py discover``) against packets a devkit
does not send: anything on the LAN can answer a browse for
``_steamos-devkit._tcp.local.``, and one bad answer used to end the sweep.

Nothing here touches the network's multicast group. The end-to-end tests
give the vendored zeroconf a UDP socket bound to 127.0.0.1 in place of its
multicast sockets and send it packets from another loopback socket; the
fuzz tests hand packets to its reader directly.

The two fuzz tests run a fixed number of seeded mutations so they are
repeatable in CI. Set LAZYDECK_FUZZ_SECONDS to run each for that long with
a fresh seed (``just fuzz`` does); "15s" and "5m" work too.
"""

import argparse
import contextlib
import io
import json
import logging
import os
import random
import socket
import threading
import time
import unittest
from unittest import mock

import cli

dk = cli.dk
zeroconf = cli.zeroconf

TYPE = dk.STEAM_DEVKIT_TYPE
_UNIQUE = zeroconf._CLASS_IN | zeroconf._CLASS_UNIQUE


def announce(
    name: str,
    host: str,
    ip4: bytes | None = bytes([127, 0, 0, 2]),
    ip6: bytes | None = None,
    alias: str | None = None,
) -> bytes:
    """One mDNS response announcing a devkit the way avahi does: PTR, SRV,
    TXT and address records in a single packet. alias replaces the PTR
    record's target."""
    out = zeroconf.DNSOutgoing(zeroconf._FLAGS_QR_RESPONSE | zeroconf._FLAGS_AA)
    full = f"{name}.{TYPE}"
    records: list = [
        zeroconf.DNSPointer(TYPE, zeroconf._TYPE_PTR, zeroconf._CLASS_IN, 4500, alias or full),
        zeroconf.DNSService(full, zeroconf._TYPE_SRV, _UNIQUE, 120, 0, 0, 32000, host),
        zeroconf.DNSText(full, zeroconf._TYPE_TXT, _UNIQUE, 4500, b"\x09txtvers=1\x0alogin=deck"),
    ]
    if ip4 is not None:
        records.append(zeroconf.DNSAddress(host, zeroconf._TYPE_A, _UNIQUE, 120, ip4))
    if ip6 is not None:
        records.append(zeroconf.DNSAddress(host, zeroconf._TYPE_AAAA, _UNIQUE, 120, ip6))
    for record in records:
        out.add_answer_at_time(record, 0)
    return out.packets()[0]


def hinfo(cpu: bytes, os_name: bytes) -> bytes:
    """A response holding one HINFO record with these raw strings."""
    name = b"\x01x\x05local\x00"
    rdata = bytes([len(cpu)]) + cpu + bytes([len(os_name)]) + os_name
    header = b"\x00\x00\x84\x00\x00\x00\x00\x01\x00\x00\x00\x00"
    record = name + b"\x00\x0d\x00\x01\x00\x00\x00\x78" + len(rdata).to_bytes(2, "big") + rdata
    return header + record


DECK_A = announce("deck-a", "a.local.", ip4=bytes([127, 0, 0, 2]))
DECK_B = announce("deck-b", "b.local.", ip4=bytes([127, 0, 0, 3]))
BAD_HINFO = hinfo(b"\x87\x42\xff", b"os")
FOREIGN_PTR = announce("x", "x.local.", alias="printer._ipp._tcp.local.")
IPV6_ONLY = announce("v6", "v6.local.", ip4=None, ip6=b"\xfe\x80" + bytes(13) + b"\x01")
# An A record cut off at the end of its packet: two address bytes, not four.
SHORT_A = announce("cut", "cut.local.", ip4=bytes([127, 0]))

SEEDS = [DECK_A, DECK_B, BAD_HINFO, FOREIGN_PTR, IPV6_ONLY, SHORT_A, hinfo(b"cpu", b"os")]


def discover_on_loopback(packets: list[bytes], timeout: float = 1.0) -> list[dict]:
    """Run cli.cmd_discover with zeroconf reading from a 127.0.0.1 socket
    that receives packets, and return the devkits it reports."""
    listen = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    listen.bind(("127.0.0.1", 0))
    address = listen.getsockname()

    def feed() -> None:
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sender:
            time.sleep(0.1)
            for packet in packets:
                sender.sendto(packet, address)
                time.sleep(0.1)

    feeder = threading.Thread(target=feed)
    stdout = io.StringIO()
    # No respond sockets: zeroconf has nowhere to send its own queries.
    with (
        mock.patch.object(zeroconf, "create_sockets", lambda *a, **k: (listen, [])),
        contextlib.redirect_stdout(stdout),
    ):
        feeder.start()
        try:
            cli.cmd_discover(argparse.Namespace(timeout=timeout))
        finally:
            feeder.join()
    payload = json.loads(stdout.getvalue())
    assert payload["ok"], payload
    return payload["data"]


class QuietLogs(unittest.TestCase):
    """The code under test logs every packet it drops; keep that out of the
    test output."""

    def setUp(self):
        logging.disable(logging.CRITICAL)
        self.addCleanup(logging.disable, logging.NOTSET)
        dk.g_zeroconf_listener = None
        self.addCleanup(setattr, dk, "g_zeroconf_listener", None)


class DiscoverSurvivesBadPacketsTests(QuietLogs):
    """A devkit announced after a packet zeroconf or the listener could not
    handle was never reported: the error ended the thread that reads
    packets (or the one that reports services), silently, and the sweep
    returned only what it had seen so far."""

    def names(self, packets):
        return {d["name"]: d["address"] for d in discover_on_loopback(packets)}

    def test_two_devkits_are_found(self):
        self.assertEqual(
            self.names([DECK_A, DECK_B]), {"deck-a": "127.0.0.2", "deck-b": "127.0.0.3"}
        )

    def test_hinfo_that_is_not_utf8(self):
        found = self.names([DECK_A, BAD_HINFO, DECK_B])
        self.assertEqual(found, {"deck-a": "127.0.0.2", "deck-b": "127.0.0.3"})

    def test_ptr_record_naming_another_service_type(self):
        found = self.names([DECK_A, FOREIGN_PTR, DECK_B])
        self.assertEqual(found.get("deck-b"), "127.0.0.3", found)

    def test_devkit_with_only_an_ipv6_address(self):
        found = self.names([DECK_A, IPV6_ONLY, DECK_B])
        self.assertEqual(found.get("deck-b"), "127.0.0.3", found)
        # Reported, with no address lazydeck can use.
        self.assertIn("v6", found)
        self.assertIsNone(found["v6"])

    def test_address_record_cut_short(self):
        found = self.names([DECK_A, SHORT_A, DECK_B])
        self.assertEqual(found.get("deck-b"), "127.0.0.3", found)
        self.assertIsNone(found.get("cut", None))


class PacketParserTests(QuietLogs):
    def test_hinfo_that_is_not_utf8_parses(self):
        msg = zeroconf.DNSIncoming(BAD_HINFO)
        self.assertTrue(msg.valid)
        self.assertEqual(len(msg.answers), 1)

    def test_listener_ignores_a_name_of_another_type(self):
        zc = mock.Mock()
        listener = dk.ServiceListener(zc)
        for name in ("printer._ipp._tcp.local.", "." + TYPE, TYPE, ""):
            listener.add_service(zc, TYPE, name)
            listener.remove_service(zc, TYPE, name)
        zc.get_service_info.assert_not_called()
        self.assertEqual(listener.snapshot_devkits(), [])

    def test_listener_ignores_a_name_zeroconf_rejects(self):
        zc = mock.Mock()
        zc.get_service_info.side_effect = zeroconf.BadTypeInNameException("control character")
        listener = dk.ServiceListener(zc)
        listener.add_service(zc, TYPE, "a\x00b." + TYPE)
        self.assertEqual(listener.snapshot_devkits(), [])

    def test_first_usable_ipv4_address_is_reported(self):
        info = zeroconf.ServiceInfo(TYPE, "deck." + TYPE, port=32000)
        # As update_record leaves them after a cut-off A, an AAAA and an A.
        info._addresses = [b"\x7f\x00", bytes(16), b"\x0a\x00\x00\x05"]
        zc = mock.Mock()
        zc.get_service_info.return_value = info
        listener = dk.ServiceListener(zc)
        listener.add_service(zc, TYPE, "deck." + TYPE)
        self.assertEqual(listener.snapshot_devkits(), [("deck", "10.0.0.5", 32000)])
        self.assertEqual(listener.address_for_service("deck"), "10.0.0.5")


def mutate(rng: random.Random, packet: bytes) -> bytes:
    data = bytearray(packet)
    for _ in range(rng.randint(1, 4)):
        if not data:
            data = bytearray(rng.randbytes(12))
        i = rng.randrange(len(data))
        kind = rng.randrange(6)
        if kind == 0:
            data[i] = rng.randrange(256)
        elif kind == 1:
            data[i] ^= 1 << rng.randrange(8)
        elif kind == 2:
            del data[i : i + rng.randint(1, 8)]
        elif kind == 3:
            data[i:i] = rng.randbytes(rng.randint(1, 8))
        elif kind == 4:  # a name-compression pointer to anywhere
            j = rng.randrange(len(data))
            data[i : i + 2] = bytes([0xC0 | (j >> 8) & 0x3F, j & 0xFF])
        else:  # splice in part of another packet
            other = rng.choice(SEEDS)
            j = rng.randrange(len(other))
            data[i:i] = other[j : j + rng.randint(1, 40)]
    return bytes(data)


def fuzz_budget(default_cases: int):
    """(seed, keep_going(cases_done)) for a fuzz test: default_cases with
    seed 1, or LAZYDECK_FUZZ_SECONDS seconds with a seed from the clock."""
    text = os.environ.get("LAZYDECK_FUZZ_SECONDS", "") or "0"
    # Also a Go-style duration as `just fuzz` takes it: "15s", "5m".
    scale = {"s": 1, "m": 60}.get(text[-1], 0)
    seconds = float(text[:-1]) * scale if scale else float(text)
    if seconds <= 0:
        return 1, lambda done: done < default_cases
    deadline = time.monotonic() + seconds
    return time.time_ns(), lambda done: time.monotonic() < deadline


class _PacketSource:
    """Stands in for the multicast socket in Listener.handle_read."""

    data = b""

    def recvfrom(self, _size):
        return self.data, ("127.0.0.1", 5353)

    def fileno(self):
        return -1


class DiscoveryFuzzTests(QuietLogs):
    def test_parser_never_raises(self):
        seed, keep_going = fuzz_budget(20000)
        rng = random.Random(seed)
        done = 0
        while keep_going(done):
            packet = mutate(rng, rng.choice(SEEDS))
            try:
                zeroconf.DNSIncoming(packet)
            except Exception as exc:
                self.fail(f"seed {seed}, case {done}: {exc!r} parsing {packet.hex()}")
            done += 1
        if os.environ.get("LAZYDECK_FUZZ_SECONDS"):
            print(f"\ntest_parser_never_raises: {done} packets, seed {seed}")

    def test_pipeline_keeps_its_threads(self):
        """Mutated packets through the real reader, cache, browser thread
        and devkit listener: no thread may die, and what the listener
        reports must still be JSON cli.py can print."""
        seed, keep_going = fuzz_budget(1500)
        rng = random.Random(seed)
        died = []
        self.addCleanup(setattr, threading, "excepthook", threading.excepthook)
        threading.excepthook = lambda args: died.append(
            f"{args.thread.name if args.thread else '?'}: {args.exc_value!r}"
        )
        # Resolving a name that never gets its SRV record blocks the browser
        # thread for this long; 10 s (the default) would stall the test.
        patcher = mock.patch.object(dk, "ZEROCONF_TIMEOUT", 20)
        patcher.start()
        self.addCleanup(patcher.stop)

        done = 0
        while keep_going(done) and not died:
            # An idle loopback socket for the engine to wait on (nothing is
            # sent to it); packets go straight to the reader below.
            idle = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
            idle.bind(("127.0.0.1", 0))
            with mock.patch.object(zeroconf, "create_sockets", lambda *a, **k: (idle, [])):
                zc = zeroconf.Zeroconf()
            try:
                dk.g_zeroconf_listener = None
                listener = dk.ServiceListener(zc)
                # dk.ServiceListener is duck-typed, as in cli.cmd_discover.
                browser = zeroconf.ServiceBrowser(zc, TYPE, listener)  # ty: ignore[invalid-argument-type]
                source = _PacketSource()
                for _ in range(1500):
                    packet = rng.choice(SEEDS)
                    if rng.random() < 0.9:
                        packet = mutate(rng, packet)
                    source.data = packet
                    zc.listener.handle_read(source)  # ty: ignore[invalid-argument-type]
                    done += 1
                    if done % 100 == 0:
                        self.check_snapshot(listener)
                time.sleep(0.2)  # let the browser thread drain its queue
                self.check_snapshot(listener)
                self.assertTrue(browser.is_alive(), f"seed {seed}: browser thread ended")
                self.assertTrue(zc.engine.is_alive(), f"seed {seed}: engine thread ended")
            finally:
                zc.close()
        self.assertEqual(died, [], f"seed {seed}")
        if os.environ.get("LAZYDECK_FUZZ_SECONDS"):
            print(f"\ntest_pipeline_keeps_its_threads: {done} packets, seed {seed}")

    def check_snapshot(self, listener):
        for name, address, port in listener.snapshot_devkits():
            self.assertIsInstance(name, str)
            self.assertIsInstance(port, int)
            if address is not None:
                socket.inet_aton(address)
            json.dumps({"name": name, "address": address, "port": port})


if __name__ == "__main__":
    unittest.main()
