#!/usr/bin/env python3
# -*- coding: utf-8 -*-

#MIT License
#
#Copyright (c) 2017-2022 Valve Software inc., Collabora Ltd
#
#Permission is hereby granted, free of charge, to any person obtaining a copy
#of this software and associated documentation files (the "Software"), to deal
#in the Software without restriction, including without limitation the rights
#to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
#copies of the Software, and to permit persons to whom the Software is
#furnished to do so, subject to the following conditions:
#
#The above copyright notice and this permission notice shall be included in all
#copies or substantial portions of the Software.
#
#THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
#IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
#FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
#AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
#LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
#OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
#SOFTWARE.


import contextlib
from dataclasses import dataclass
from genericpath import exists
import glob
import sys
import os
import platform
import traceback
import enum
import getpass
from io import StringIO
import json
import logging
from pathlib import Path
import queue
import shlex
import shutil
import socket
import string
import subprocess
import time
import unicodedata
import http.client
import urllib
import urllib.parse
import urllib.request
import urllib.error
import webbrowser
import tempfile
import pathlib
import re
import threading
import appdirs
import datetime

if platform.system() == 'Windows':
    import winreg

import paramiko
import devkit_client.zeroconf as zeroconf
import devkit_client.captured_popen as captured_popen
import devkit_client.custom_terminal as custom_terminal
import signalslot

try:
    import devkit_client.version
    __version__ = devkit_client.version.__version__
except:
    __version__ = '<undefined>'

# Must match Steam client ESteamPlayDebug
class SteamPlayDebug(enum.IntEnum):
    Disabled = 0
    Start = 1
    Wait = 2

STEAMOS_DEVKIT_SERVICE = "_steamos-devkit._tcp"
LOCAL_DOMAIN = "local"
DEFAULT_DEVKIT_SERVICE_HTTP = 32000

STEAM_DEVKIT_TYPE = STEAMOS_DEVKIT_SERVICE + '.' + LOCAL_DOMAIN + '.'
ZEROCONF_TIMEOUT = 10000

# Format version number for TXT record. Increment if we make an
# incompatible change that would cause current clients to parse it
# incorrectly (hopefully we will never need this). See
# https://tools.ietf.org/html/rfc6763#section-6.7
CURRENT_TXTVERS = b'1'

# A translation table that case-folds ASCII, while leaving non-ASCII
# unaltered
ASCII_LOWERCASE = str.maketrans(string.ascii_uppercase,
                                string.ascii_lowercase)

# Default urllib timeout is way too long for LAN hosts
REQUEST_TIMEOUT = 5
# lazydeck: ConnectTimeout (seconds) for the ssh that rsync runs.
SSH_CONNECT_TIMEOUT = 10

# Root of the installation - do not use getcwd!
if getattr(sys, 'frozen', False):
    ROOT_DIR = os.path.dirname(os.path.abspath(sys.executable))
else:
    ROOT_DIR = os.path.abspath(
        os.path.join(
            os.path.dirname(__file__), '..'
        )
    )

RESTART_SDDM = '/usr/bin/steamos-polkit-helpers/steamos-restart-sddm'
REBOOT_NOW = '/usr/bin/steamos-polkit-helpers/steamos-reboot-now'

import devkit_client.proxy

logger = logging.getLogger(__name__)

SUBPROCESS_CREATION_FLAGS = 0
if platform.system() == 'Windows':
    SUBPROCESS_CREATION_FLAGS = subprocess.CREATE_NO_WINDOW


g_remote_debuggers = None
g_external_tools = None
g_lock = threading.Lock()

g_captured_popen_factory = captured_popen.CapturedPopenFactory()
g_custom_terminal = custom_terminal.CustomTerminal()

g_zeroconf_listener = None

# A signal emitted to update status for long running async operations, for interested parties
g_signal_status = signalslot.Signal(args=['status'])

# This burned me twice now .. https://twitter.com/TTimo/status/1582509449838989313
from os import getenv as os_getenv
def getenv_monkey(key, default=None):
    if key.upper() in ('USER', 'USERNAME'):
        raise Exception('Never rely on USERNAME out of the environment! Some Windows system do not have it set (?!?). Use get_username instead.')
    return os_getenv(key, default)
os.getenv = getenv_monkey

def get_username():
    if platform.system() != 'Windows':
        return os_getenv('USER')
    USERNAME = os_getenv('USERNAME')
    if USERNAME is None or len(USERNAME) == 0:
        try:
            # I don't trust this module, especially under cx_Freeze, so only do a late import
            logger.warning('USERNAME environment variable is not set, trying from win32api - please fix!!')
            import win32api
            USERNAME = win32api.GetUserName()
            logger.warning(f'Obtained USERNAME from win32api: {USERNAME}')
        except Exception as e:
            log_exception(e)
            raise Exception('Unable to obtain USERNAME on this system. We should stop now.')
    return USERNAME

def windows_get_domain_and_name():
    return subprocess.check_output(
        'whoami',
        text=True,
        creationflags=SUBPROCESS_CREATION_FLAGS,
    ).strip('\n')


class ResolveMachineArgs:
    def __init__(self, devkit):
        self.machine, self.machine_name_type = devkit.machine_command_args
        self.login = None
        self.http_port = devkit.http_port


@dataclass
class RemoteDebugger:
    directory: str
    year: str

def _locate_vswhere():
    assert sys.platform == 'win32'
    if 'PROGRAMFILES(X86)' in os.environ:
        # 64-bit
        program_files_path = Path(os.environ['PROGRAMFILES(X86)'])
    elif 'PROGRAMFILES' in os.environ:
        # 32-bit
        program_files_path = Path(os.environ['PROGRAMFILES'])
    else:
        logger.warning('Unable to locate the program files directory')
        return None
    vswhere_path = program_files_path / 'Microsoft Visual Studio' / 'Installer' / 'vswhere.exe'
    if not vswhere_path.is_file():
        logger.info('Unable to locate vswhere.exe, probably Visual Studio '
                    'has not been installed')
        return None
    return vswhere_path

def _locate_remote_debugger(vswhere_path, version):
    # Starting from Visual Studio 2017, the official way to locate a VS
    # installation path is by using the provided "vswhere" executable.
    assert sys.platform == 'win32'
    if not vswhere_path:
        return
    # E.g. if version is 15, we will end up with "[15,16)",
    # meaning that we start looking from the version 15 up to
    # version 16, excluded.
    version_range = f"[{version},{version+1})"
    vs_install_path = subprocess.check_output(
        [str(vswhere_path), '-latest', '-version', version_range, '-prerelease', '-property', 'installationPath'],
        text=True,
        creationflags=SUBPROCESS_CREATION_FLAGS,
    ).strip('\n')
    if not vs_install_path:
        logger.info(f'Unable to locate the installation path of Visual Studio {version}')
        return None
    remote_debugger = Path(vs_install_path) / 'Common7' / 'IDE' / 'Remote Debugger'
    return str(remote_debugger) if remote_debugger.is_dir() else None

def get_remote_debuggers():
    assert sys.platform == 'win32'
    global g_remote_debuggers
    if g_remote_debuggers is not None:
        return g_remote_debuggers
    ret = []
    vswhere_path = _locate_vswhere()
    # Look for Visual Studio 15 (2017) and 16 (2019)
    for version, year in [[15, 2017], [16, 2019], [17, 2022]]:
        debugger_dir = _locate_remote_debugger(vswhere_path, version)
        if debugger_dir:
            ret.append(RemoteDebugger(debugger_dir, year))

    g_remote_debuggers = ret
    return g_remote_debuggers


def _locate_cygwin_tool(name):
    assert sys.platform == 'win32'
    if getattr(sys, 'frozen', False):
        # Scripts that were frozen into a standalone executable via cx_freeze are expected to package the binaries
        tools_path = os.path.dirname(sys.executable)
        ret = os.path.join(tools_path, 'cygroot/bin', name)
        assert os.path.exists(ret)
        return ret
    # Running from source:
    # Locate cygwin. That's what we package. Windows ssh.exe isn't a compatible transport for rsync for instance
    # This is the installation we recommend in the readme, since there can be multiple cygwin installs it's best to check first
    ret = os.path.join(r'C:\cygwin64\bin', name)
    if os.path.exists(ret):
        return ret
    # Look for cygpath.exe in system PATH, that would be the 'preferred' cygwin install if that's setup
    # (don't look for 'name' e.g. ssh.exe lest you find Windows SSH which is not what we're looking for here)
    ret = shutil.which('cygpath.exe')
    if ret is not None:
        ret = os.path.join(os.path.dirname(ret), name)
        if os.path.exists(ret):
            return ret
    # Go poke at the registry then
    CYGWIN_KEY = "SOFTWARE\\Cygwin\\setup"
    for hk in (winreg.HKEY_LOCAL_MACHINE, winreg.HKEY_CURRENT_USER):
        try:
            key = winreg.OpenKey(hk, CYGWIN_KEY)
        except FileNotFoundError as e:
            continue
        root = winreg.QueryValueEx(key, "rootdir")[0]
        ret = os.path.join(root, 'bin', name)
        if os.path.exists(ret):
            return ret
    raise Exception('Required external tool not found: {!r}'.format(name))

def locate_cygwin_tools():
    '''Returns a tuple of paths (cygpath, ssh, rsync, ssh_know_hosts)'''
    global g_external_tools
    if g_external_tools is not None:
        return g_external_tools
    if sys.platform != 'win32':
        g_external_tools = (None, 'ssh', 'rsync', None)
        for tool in g_external_tools:
            if tool is not None:
                if shutil.which(tool) is None:
                    raise Exception(f'{tool} not found - please install.')
        return g_external_tools

    cygpath = _locate_cygwin_tool('cygpath.exe')
    ssh = _locate_cygwin_tool('ssh.exe')
    rsync = _locate_cygwin_tool('rsync.exe')

    USERPROFILE = os.getenv('USERPROFILE')
    if USERPROFILE is None:
        # said system has USERPROFILE though .. smh
        import pprint
        logger.error(pprint.pformat(dict(os.environ)))
        raise Exception(f'Unexpected: no USERPROFILE in your environment variables - please fix.')

    # cygwin's ssh.exe (which we wrap and distribute in the frozen build) seems to ignore the HOME environment
    # and expands ~/.ssh/known_hosts (for instance) relative to the location of the .exe,
    # which ends up putting it in some really odd locations, and sometimes even paths that it does not have write permissions to
    # for us this is only a problem with ~/.ssh/known_hosts although it could bleed to other configuration files
    # to avoid problems, we explicitly set UserKnownHostsFile

    dotssh_path = str(pathlib.PureWindowsPath(USERPROFILE, '.ssh'))
    if not os.path.isdir(dotssh_path):
        logger.info(f'creating "~/.ssh" path (based on USERPROFILE): {dotssh_path!r}')
        try:
            os.makedirs(dotssh_path)
        except Exception as e:
            log_exception(e)
            raise Exception(f'Unexpected: cannot create {dotssh_path!r} based on your USERPROFILE environment variable -- please fix.')

    ssh_known_hosts = str(pathlib.PureWindowsPath(USERPROFILE, '.ssh', 'known_hosts'))
    logger.info(f'Forcing ssh known_hosts path to {ssh_known_hosts!r}')
    g_external_tools = (cygpath, ssh, rsync, ssh_known_hosts)
    return g_external_tools


def parse_settings_arguments(jsonobject, args):
    if getattr(args, 'clear_settings', False):
        jsonobject['clear_settings'] = True

    for settings_file in getattr(args, 'settings_file', []):
        logger.info("settings-file given, reading %s", settings_file)

        try:
            with open(settings_file, "r") as f:
                jsonobject['settings'].update(json.load(f))
        except (IOError, FileNotFoundError):
            raise ValueError("Unable to read json settings file %s",
                             settings_file)

    for value in getattr(args, 'set_json', []):
        logger.info("set-json used, adding json string to settings")
        pair = value.split('=', 1)
        if len(pair) != 2:
            raise ValueError("set-json arguments require name=value,"
                             " %s is invalid", value)

        jsonobject['settings'][pair[0]] = json.loads(pair[1])

    for value in getattr(args, 'set', []):
        logger.info("set used, adding given settings")
        pair = value.split('=', 1)
        if len(pair) != 2:
            raise ValueError("set arguments must be name=value, %s is invalid",
                             value)

        jsonobject['settings'][pair[0]] = pair[1]

    deps = getattr(args, 'deps')
    if deps:
        logger.info("deps used, adding given dependencies")
        jsonobject['settings']['deps'] = deps


def log_exception(e):
    # https://stackoverflow.com/a/11415140/1043757
    lines = [l.strip('\n') for l in traceback.format_exception(type(e), e, e.__traceback__)]
    for l in lines:
        logger.error(l)


def stream_byte_copy_thread(source, dest):
    buf = source.read()

    while buf:
        try:
            dest.write(buf)
        except TypeError:
            dest.write(str(buf))
        buf = source.read()


def stream_copy_logger(source, dest):
    buf = source.readline()

    while buf:
        dest.info(buf)
        buf = source.readline()


class MachineNotFoundError(Exception):
    def __init__(self, message, *, name=None):
        super().__init__(message)
        self.name = name


class MachineNameType(enum.Enum):
    GUESS = 0
    ADDRESS = 1
    SERVICE_NAME = 2

    def __repr__(self):
        return '<{}.{}>'.format(self.__class__.__name__, self.name)


# lazydeck: the listener methods below take a parameter named zeroconf,
# which hides the module there.
_BadTypeInNameException = zeroconf.BadTypeInNameException


def _ipv4_address(info):
    """The first IPv4 address of a zeroconf ServiceInfo as text, or None.
    (Added by lazydeck.)

    info.addresses is every announced address that is not 16 bytes long. It
    is empty for a devkit that has announced only an IPv6 address, and an A
    record cut off at the end of a packet leaves an entry shorter than 4
    bytes. Indexing the first raised IndexError and inet_ntoa the second
    OSError, in the browser thread (which ended discovery) or while
    listing the results (which failed the whole sweep)."""
    for address in info.addresses:
        if len(address) == 4:
            return socket.inet_ntoa(address)
    return None


class ServiceListener:
    def __init__(self, zc):
        self.zc = zc
        self.devkits = {}
        # Guards self.devkits: add_service/remove_service mutate it from the
        # zeroconf browser thread while callers (e.g. lazydeck's cli.py
        # discover) iterate it from the main thread. Only held around the
        # dict read/modify sections, never around blocking network I/O
        # (get_service_info), to avoid stalling the browser thread.
        self._lock = threading.Lock()
        self.devkit_events = queue.Queue()
        # singleton
        global g_zeroconf_listener
        assert g_zeroconf_listener is None
        g_zeroconf_listener = self

    @staticmethod
    def _service_name(type, name):
        """The instance part of a browsed name, or None if name is not an
        instance of type. (Added by lazydeck.)

        name is the target of a PTR record, so whatever a host on the LAN put
        there. These were asserts, and a failed assert ended the browser
        thread: no service announced after that was ever reported."""
        suffix = '.' + type
        # DNS names compare without regard to ASCII case.
        if type != STEAM_DEVKIT_TYPE or not name.lower().endswith(suffix.lower()) or len(name) == len(suffix):
            logger.warning('ignoring service %r: not a %s instance', name, STEAM_DEVKIT_TYPE)
            return None
        return name[:-len(suffix)]

    def remove_service(self, zeroconf, type, name):
        # Called from the zeroconf thread
        service_name = self._service_name(type, name)
        if service_name is None:
            return
        logger.info("Service %r removed", service_name)
        with self._lock:
            if not service_name in self.devkits:
                logger.warning("Service %r not found", service_name)
                return
            del self.devkits[service_name]
        self.devkit_events.put(('del', service_name))

    def add_service(self, zeroconf, type, name):
        # Called from the zeroconf thread
        service_name = self._service_name(type, name)
        if service_name is None:
            return
        logger.info("Service %r found", service_name)
        get_service_delay = time.perf_counter_ns()
        try:
            info = self.zc.get_service_info(type, name, timeout=ZEROCONF_TIMEOUT)
        except _BadTypeInNameException as e:
            logger.warning('ignoring service %r: %s', name, e)
            return
        get_service_delay = time.perf_counter_ns() - get_service_delay
        logger.debug(f'zeroconf.get_service_info: {int(get_service_delay/1000)}ms')
        if info:
            logger.info("  Address is %s:%d", _ipv4_address(info), info.port)
            logger.debug(
                "  Weight is %d, Priority is %d",
                info.weight, info.priority)
            logger.debug("  Server is %s", info.server)
            prop = info.properties
            if prop:
                logger.debug("  Properties are:")
                for key, value in prop.items():
                    logger.debug("    %s: %s", key, value)
                if b'txtvers' in prop and prop[b'txtvers'] != CURRENT_TXTVERS:
                    logger.warning(
                        'Incompatible txtvers %r, ignoring %s',
                        prop[b'txtvers'], service_name)
                    return
            with self._lock:
                if service_name in self.devkits:
                    logger.info(f'updating {service_name}')
                    self.devkits[service_name] = info
                    event = 'update'
                else:
                    logger.info(f'adding {service_name}')
                    self.devkits[service_name] = info
                    event = 'add'
            self.devkit_events.put((event, service_name))

    def address_for_service(self, name):
        with self._lock:
            if not name in self.devkits:
                return None
            info = self.devkits[name]
        return _ipv4_address(info)

    def port_for_service(self, name):
        with self._lock:
            if not name in self.devkits:
                return DEFAULT_DEVKIT_SERVICE_HTTP
            info = self.devkits[name]
        return info.port

    def snapshot_devkits(self):
        """Thread-safe list of ``(name, address, port)`` for every currently
        known devkit, resolved atomically under the listener lock so callers
        iterating discovery results never race with add_service/remove_service
        mutating the dict on the zeroconf browser thread."""
        with self._lock:
            items = list(self.devkits.items())
        result = []
        for name, info in items:
            if info is not None and getattr(info, 'addresses', None):
                # lazydeck: None for a devkit with no usable IPv4 address.
                address = _ipv4_address(info)
                port = info.port
            else:
                address = None
                port = DEFAULT_DEVKIT_SERVICE_HTTP
            result.append((name, address, port))
        return result

    def update_service(self, *args):
        self.add_service(*args)

    # unrelated to the rest of ServiceListener, we just fill in service info into a Machine instance
    # either use cached data, or query as needed, but rely on the same zeroconf context as the listening service for consistency
    def update_service_info(self, machine):
        instance_name = machine.name + '.' + STEAM_DEVKIT_TYPE
        with self._lock:
            info = self.devkits.get(machine.name)
        if info is not None:
            logger.debug(f'zeroconf service info for {machine.name} is in cache.')
        else:
            get_service_delay = time.perf_counter()
            logger.debug(f'query zeroconf for DNS-SD instance {instance_name}')
            info = self.zc.get_service_info(STEAM_DEVKIT_TYPE, instance_name, timeout=ZEROCONF_TIMEOUT)
            get_service_delay = time.perf_counter() - get_service_delay
            logger.debug(f'zeroconf.get_service_info: {get_service_delay:.1f}s')

        if info is None:
            raise MachineNotFoundError(
                f'mDNS devkit service {machine.name} not found',
                name=machine.name
            )

        logger.debug("Machine found")
        address = _ipv4_address(info)
        if address is None:
            raise MachineNotFoundError(
                f'DNS-SD instance {machine.name} did not publish an IP address yet. {info!r}',
                name=machine.name
            )
        machine.address = address
        logger.info("Machine IP: %s", machine.address)

        if info.properties:
            settings = info.properties.get(b'settings')
            if settings is not None:
                machine.settings = json.loads(settings)

            if machine.login is None:
                login = info.properties.get(b'login')
                if login is not None:
                    machine.login = login.decode('utf-8')
                    logger.debug("Machine login: %s", machine.login)

                devkit1 = info.properties.get(b'devkit1')
                if devkit1 is not None:
                    machine.devkit1 = shlex.split(devkit1.decode('utf-8'))
                    logger.debug("devkit-1 entry point: %s", machine.devkit1)

        # mDNS is ASCII-case-insensitive, like normal DNS, and defines
        # UTF-8 to be fully composed.
        machine.normalized_name = unicodedata.normalize(
            'NFC', machine.name.translate(ASCII_LOWERCASE).rstrip('.'))


def get_public_key_comment():
    return ' devkit-client:{}@{}'.format(
        getpass.getuser(),
        socket.gethostname(),
    )


def get_public_key(key):
    public_key = (
        'ssh-rsa ' + key.get_base64() + get_public_key_comment() + '\n')
    return public_key


def _fix_key_permissions(key_path, pubkey_path):
    # lazydeck: treat every non-Windows POSIX platform (Linux, macOS/Darwin)
    # with os.chmod instead of falling into the Windows icacls.exe branch.
    if platform.system() != 'Windows':
        # enforce/fix file permissions
        os.chmod(key_path, 0o400)
        if os.path.exists(pubkey_path):
            os.chmod(pubkey_path, 0o400)
    else:
        # fix permissions for private keys the windows way, keep ssh happy
        # do not rely on get_username here, use the full domain\name of the current user - some systems fail if you just give username
        # also icacls.exe docs suggest this should work with the SID, but that will fail with "No mapping between account names and security IDs was done."
        # I really hate everything about this ...
        username = windows_get_domain_and_name()
        for cmd in (
            ['icacls.exe', key_path, '/Reset'],
            ['icacls.exe', key_path, '/Inheritance:r'],
            ['icacls.exe', key_path, '/Grant:r', f'{username}:(R)'],
            # for diagnostics
            ['icacls.exe', key_path],
        ):
            cp = subprocess.run(
                cmd,
                stdin=subprocess.DEVNULL,
                stdout=subprocess.PIPE,
                stderr=subprocess.STDOUT,
                creationflags=SUBPROCESS_CREATION_FLAGS,
                text=True
            )
            if cp.returncode == 0:
                logger.debug(' '.join(cmd))
                logger.debug(cp.stdout.strip('\n'))
            else:
                logger.warning(' '.join(cmd))
                logger.warning(cp.stdout.strip('\n'))


def ensure_devkit_key():
    # this is called from threads and needs to be marshalled due to possible fs and permissions manipulations
    global g_lock
    with g_lock:
        key_folder = appdirs.user_config_dir('steamos-devkit')
        key_path = os.path.join(key_folder, 'devkit_rsa')
        pubkey_path = os.path.join(key_folder, 'devkit_rsa.pub')
        try:
            key = paramiko.RSAKey.from_private_key_file(key_path)
        except PermissionError as e:
            logger.warning(e)
            logger.warning('Fix permissions and try paramiko key load again.')
            _fix_key_permissions(key_path, pubkey_path)
            key = paramiko.RSAKey.from_private_key_file(key_path)
        except FileNotFoundError as e:
            # first time setup
            logger.warning(f'{key_path} not found - generating a new passwordless devkit key')
            os.makedirs(key_folder, exist_ok=True)
            # the key may not be writable, so make sure to delete first (on Windows espcially with our iacls.exe dance)
            for p in (key_path, pubkey_path):
                if os.path.exists(p):
                    os.unlink(p)
            key = paramiko.RSAKey.generate(2048)
            key.write_private_key_file(key_path)
            with open(pubkey_path, 'w') as o:
                o.write(get_public_key(key))
        _fix_key_permissions(key_path, pubkey_path)
        return (key, key_path, pubkey_path)


def devkit_known_hosts_path():
    """Path to lazydeck's dedicated SSH known_hosts file, kept separate from
    the user's ~/.ssh/known_hosts so devkit host keys (which live on a
    trusted LAN and rotate when a device is re-imaged) don't collide with the
    user's real SSH host database. See SECURITY.md for the LAN trust model."""
    return os.path.join(appdirs.user_config_dir('steamos-devkit'), 'known_hosts')


def _ssh_config_path(path):
    """Quote a file path for an ssh -o option (e.g. UserKnownHostsFile).

    OpenSSH parses -o Key=value like an ssh_config line: it splits values on
    whitespace, interprets quotes and backslash escapes, and expands %-tokens.
    Matches internal/tui/tui.go's sshConfigPath. (Added by lazydeck.)"""
    escaped = path.replace('\\', '\\\\').replace('"', '\\"').replace('%', '%%')
    return f'"{escaped}"'


def ssh_strict_host_keys():
    """Whether to hard-refuse a changed devkit host key (opt-in pinning).

    Default (unset/false): trust-on-first-use — record the key on first
    contact and warn, but still connect, if it later changes. This matches
    the historical AutoAddPolicy behavior so a re-imaged Deck or a reused
    DHCP lease on the LAN doesn't break existing workflows. Set
    LAZYDECK_SSH_STRICT=1 to refuse connecting when a recorded key changes."""
    return os_getenv('LAZYDECK_SSH_STRICT', '').strip().lower() in ('1', 'true', 'yes', 'on')


def _load_known_hostkeys(path):
    hostkeys = paramiko.HostKeys()
    if os.path.exists(path):
        try:
            hostkeys.load(path)
        except Exception as e:
            logger.warning('Could not load devkit known_hosts %r: %s', path, e)
    return hostkeys


def _persist_known_hostkey(path, hostkeys, hostname, key):
    hostkeys.add(hostname, key.get_name(), key)
    try:
        os.makedirs(os.path.dirname(path), exist_ok=True)
        hostkeys.save(path)
    except Exception as e:
        logger.warning('Could not persist devkit known_hosts %r: %s', path, e)


class PersistentHostKeyPolicy(paramiko.MissingHostKeyPolicy):
    """Trust-on-first-use host key policy backed by a dedicated, persistent
    known_hosts file (see devkit_known_hosts_path).

    Improves on paramiko.AutoAddPolicy (which trusts every key silently and
    persists nothing) by recording each devkit's host key on first contact
    and detecting later changes:

      * unknown host   -> record key + connect (trust on first use)
      * known + match  -> connect
      * known + differ -> loud warning, then connect anyway (default,
        backward compatible) or refuse if ssh_strict_host_keys() is set
        (LAZYDECK_SSH_STRICT=1).

    The default is deliberately non-breaking: SteamOS devkits live on a LAN,
    advertise dynamic mDNS/DHCP addresses, and rotate host keys on re-image,
    and the pairing protocol has no authenticated host-key exchange, so
    forced pinning would break real devices. See SECURITY.md."""

    def __init__(self, path=None, strict=None):
        self._path = path or devkit_known_hosts_path()
        self._strict = ssh_strict_host_keys() if strict is None else strict
        self._lock = threading.Lock()

    def missing_host_key(self, client, hostname, key):
        with self._lock:
            hostkeys = _load_known_hostkeys(self._path)
            if hostkeys.lookup(hostname) is None:
                logger.info('Trusting new devkit SSH host key for %s (%s)', hostname, key.get_name())
                _persist_known_hostkey(self._path, hostkeys, hostname, key)
                return
            if hostkeys.check(hostname, key):
                return
            message = (
                f'Devkit SSH host key for {hostname} ({key.get_name()}) does not match the '
                f'key previously recorded in {self._path}. This is expected after re-imaging a '
                f'device or when a LAN address is reused, but can also indicate a '
                f'man-in-the-middle. See SECURITY.md.'
            )
            if self._strict:
                logger.error(message)
                raise paramiko.SSHException(message)
            logger.warning(message)


def _apply_devkit_host_key_policy(ssh):
    """Install lazydeck's persistent trust-on-first-use host key policy on a
    paramiko SSHClient in place of the historical silent AutoAddPolicy."""
    ssh.set_missing_host_key_policy(PersistentHostKeyPolicy())


class DevkitClient(object):
    def __init__(self, quiet=True):
        self.keypath = os.path.join(
            appdirs.user_config_dir('steamos-devkit'),
            'devkit_rsa',
        )
        (self.cygpath, self.ssh, self.rsync, self.ssh_known_hosts) = locate_cygwin_tools()
        # On non-Windows, locate_cygwin_tools() leaves ssh_known_hosts unset,
        # which made rsync fall back to the user's ~/.ssh/known_hosts. Route
        # it to lazydeck's dedicated devkit known_hosts instead so devkit host
        # keys stay isolated and consistent with the paramiko path above.
        if self.ssh_known_hosts is None:
            self.ssh_known_hosts = devkit_known_hosts_path()
        self.ssh_result = {}
        self.last_device_list_time = 0
        self.rsync_process = None

    def machine_readable_command_reader_thread(self, command_stdout):
        json_output = str(command_stdout.read(), 'utf-8')
        try:
            self.ssh_result = json.loads(json_output)
        except Exception as e:
            logger.error('output does not parse as json:')
            logger.error('%s', json_output)
            self.ssh_result = e

    def remote_shell_command(self, username, ipaddress):
        strict = 'accept-new' if ssh_strict_host_keys() else 'no'
        cmd = [
            # NOTE: this is the path to the ssh client, and may contain spaces (especially likely on windows)
            self.ssh
        ]
        cmd += [
            '-o', f'StrictHostKeyChecking={strict}',
            '-o', f'UserKnownHostsFile={_ssh_config_path(devkit_known_hosts_path())}',
            '-o', 'IdentitiesOnly=yes',
            '-t',
            '-i', self.keypath,
            '--',
            '{}@{}'.format(username, ipaddress),
        ]
        return cmd

    def ssh_command(
            self, username, ipaddress, command, stdindata,
            stream_output_to=None
        ):
        logger.debug('%s@%s: %s', username, ipaddress, command)
        ssh = paramiko.SSHClient()
        key, key_path, _ = ensure_devkit_key()
        _apply_devkit_host_key_policy(ssh)

        logger.debug(f'Connecting to {username}@{ipaddress} with private key {key_path!r}')

        ssh.connect(
            ipaddress,
            username=username,
            pkey=key,
            timeout=REQUEST_TIMEOUT
            )

        stdin, stdout, stderr = ssh.exec_command(command)
        chan = stdout.channel

        stderr_thread = threading.Thread(target=stream_copy_logger,
                               args=(stderr, logger))
        stderr_thread.start()
        if stream_output_to is not None:
            stdout_thread = threading.Thread(
                target=stream_byte_copy_thread,
                args=(stdout, stream_output_to))
        else:
            # stdout will be json data
            stdout_thread = threading.Thread(
                target=self.machine_readable_command_reader_thread,
                args=(stdout,))

        stdout_thread.start()

        # Send stdin data if there is any
        if stdindata is not None:
            logger.info("Writing stdin data to command input: %r", stdindata)
            stdin.write(stdindata)
            stdin.flush()
            stdin.channel.shutdown_write()
        stdin.close()

        exit_status = chan.recv_exit_status()

        stdout_thread.join()
        stderr_thread.join()

        if stream_output_to is not None:
            # output is not None, so just return since output went to it already
            return

        json_or_exception = self.ssh_result

        logger.info("exit status: %d", exit_status)

        ssh.close()

        if exit_status != 0:
            raise subprocess.CalledProcessError(exit_status, command)

        if isinstance(json_or_exception, Exception):
            raise json_or_exception
        else:
            # json_or_exception is stdout output
            return json_or_exception

    def on_cancel_transfer(self, **kwargs):
        if self.rsync_process:
            self.rsync_process.terminate()

    def rsync_transfer(
        self,
        localdir,
        user,
        ipaddress,
        remotedir,
        delete_extraneous = False, # delete extraneous files on the remote
        skip_newer_files = False, # leave files with a newer modification time untouched, allows local changes on the remote
        verify_checksums = False, # force checksum content verification
        upload = True, # uploading to remote by default
        extra_cmdline = [], # additional command line parms, typically content filtering
    ):
        '''Folder transfers. Either direction, controlled by the upload parm'''

        if not os.path.isdir(localdir):
            raise Exception(f'Source directory does not exist: {localdir}')
        if user is None:
            raise ValueError('refusing empty devkit login for rsync transfer')
        check_login(user)
        if sys.platform == 'win32':
            localdir = self.native_to_cygwin_path(localdir)

        if self.ssh_known_hosts:
            # lazydeck: quote and escape for ssh_config (spaces, quotes,
            # backslashes, and % tokens), then shell-quote the option value
            # for rsync -e parsing.
            ssh_known_hosts = (
                f'-o {shlex.quote("UserKnownHostsFile=" + _ssh_config_path(self.ssh_known_hosts))}'
            )
        else:
            ssh_known_hosts = ''

        # lazydeck: bound the connect and banner exchange, and end a transfer
        # whose devkit stops answering, instead of waiting on the OS's TCP
        # timeouts. Without them an unreachable devkit held a deploy or a log
        # sync until the caller's own deadline (up to 10 minutes) ran out.
        timeouts = f'-o ConnectTimeout={SSH_CONNECT_TIMEOUT} -o ServerAliveInterval=15 -o ServerAliveCountMax=3'
        rsh_cmd = f'{shlex.quote(self.ssh)} {ssh_known_hosts} -o StrictHostKeyChecking={"accept-new" if ssh_strict_host_keys() else "no"} {timeouts} -i {shlex.quote(self.keypath)}'

        cmd = [
            self.rsync,
            "-av",
            "--chmod=Du=rwx,Dgo=rx,Fu=rwx,Fog=rx",
            "-e", rsh_cmd,
        ]
        if delete_extraneous:
            cmd += ['--delete', '--delete-excluded', '--delete-delay']
        if skip_newer_files:
            cmd += ['--update']
        if verify_checksums:
            if skip_newer_files:
                # UI expected to prevent this
                logger.warning('WARNING: combining --update and --checksum in rsync command line - may cause unexpected behavior.')
            cmd += ['--checksum']
        cmd += extra_cmdline
        # NOTE: we force folder to folder here with the trailing /
        # makes the function easier to use but limits our ability to pull remote patterns..
        upload_cmd = [
            '{}/'.format(localdir.rstrip('/')),
            '{}@{}:{}/'.format(user, ipaddress, remotedir.rstrip('/')),
        ]
        if not upload:
            upload_cmd.reverse()
        cmd += ['--'] + upload_cmd
        logger.info(shlex.join(cmd))
        self.rsync_process = subprocess.Popen(
            cmd,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            creationflags=SUBPROCESS_CREATION_FLAGS,
            )
        # lazydeck: rsync's output is only logged, so it is decoded with
        # replacement. A strict decode raised UnicodeDecodeError on the
        # first line that wasn't UTF-8 (a Latin-1 file name, a device's
        # shell printing in another locale over ssh's stderr): the deploy
        # failed as "invalid-input" and rsync kept uploading, orphaned, after
        # lazydeck had reported the failure. If reading fails anyway, rsync
        # is stopped before the error propagates.
        try:
            while True:
                output = self.rsync_process.stdout.readline()
                if output == b'' and self.rsync_process.poll() is not None:
                    break
                if output:
                    logger.info(output.decode('utf-8', 'replace').strip())
            retcode = self.rsync_process.wait()
        finally:
            if self.rsync_process.poll() is None:
                self.rsync_process.kill()
                self.rsync_process.wait()
            self.rsync_process = None
        if retcode != 0:
            raise subprocess.CalledProcessError(retcode, cmd)
        return retcode

    def test_cygpath(self, _path):
        # had to move the cygpath.exe under cygroot/bin/ to avoid the path above the binary to get interpreted as '/' (root)
        logger.info('DBG: testing cygpath.exe behavior, see https://cygwin.com/pipermail/cygwin/2022-June/251750.html')
        wp = pathlib.WindowsPath(_path)
        for i in range(1, len(wp.parts)+1):
            cwp = pathlib.WindowsPath(*wp.parts[:i])
            path = str(cwp)
            cmd=[self.cygpath, path]
            p = subprocess.Popen(
                cmd,
                creationflags=SUBPROCESS_CREATION_FLAGS,
                stdout=subprocess.PIPE,
                stderr=subprocess.STDOUT,
            )
            output = str(p.communicate()[0], 'utf-8')
            s_cmd = ' '.join(cmd)
            logger.info(f'DBG: {s_cmd!r}: {p.returncode} {output!r}')

    def native_to_cygwin_path(self, path):
        p = subprocess.Popen(
            [
                self.cygpath,
                path,
            ],
            creationflags=SUBPROCESS_CREATION_FLAGS,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
        )
        output = str(p.communicate()[0], 'utf-8')
        logger.debug(output)
        assert p.returncode == 0
        return output.split('\n')[0]


class Machine:
    def __init__(self, name, devkit1=(), login=None, http_port=DEFAULT_DEVKIT_SERVICE_HTTP):
        self.address = name
        self.name = name
        self.normalized_name = name
        self.login = login
        self.devkit1 = devkit1
        self.settings = {}
        self._http_port = http_port

    @property
    def http_port(self):
        return self._http_port


def resolve_machine(name, devkit1=(), login=None, need_login=True,
                    need_devkit1=True, name_type=MachineNameType.GUESS,
                    http_port=DEFAULT_DEVKIT_SERVICE_HTTP):
    machine = Machine(name, devkit1=devkit1, login=login, http_port=http_port)

    if name_type is MachineNameType.SERVICE_NAME:
        # Make .local. equivalent to .local
        name = name.rstrip('.')

        # Make .local optional
        if name.endswith('.' + LOCAL_DOMAIN):
            name = name[:-len('.' + LOCAL_DOMAIN)]

        # Make ._steamos-devkit._tcp optional
        if name.endswith('.' + STEAMOS_DEVKIT_SERVICE):
            name = name[:-len('.' + STEAMOS_DEVKIT_SERVICE)]

        machine.name = name

        logger.info("Looking for machine with service name: %s", machine.name)

        global g_zeroconf_listener
        if g_zeroconf_listener is None:
            raise MachineNotFoundError(
                'Zeroconf service is not configured yet.'
            )

        g_zeroconf_listener.update_service_info(machine)

    elif name_type is MachineNameType.ADDRESS:
        # name is (assumed to be) a resolvable DNS hostname.
        # Normalize by squashing to lower case (DNS is case-insensitive
        # for ASCII) and stripping any trailing '.', but continue to use
        # what the user typed on the command-line as machine.address
        machine.normalized_name = machine.name.translate(
            ASCII_LOWERCASE).rstrip('.')

    else:
        assert name_type is MachineNameType.GUESS

        if name.endswith((  # any of:
            '.' + STEAM_DEVKIT_TYPE,
            '.' + STEAMOS_DEVKIT_SERVICE + '.' + LOCAL_DOMAIN,
            '.' + STEAMOS_DEVKIT_SERVICE + '.',
            '.' + STEAMOS_DEVKIT_SERVICE,
        )):
            return resolve_machine(
                name, devkit1=devkit1, login=login, need_login=need_login,
                need_devkit1=need_devkit1,
                name_type=MachineNameType.SERVICE_NAME,
                http_port=machine.http_port
            )
        elif '.' in name:
            return resolve_machine(
                name, devkit1=devkit1, login=login, need_login=need_login,
                need_devkit1=need_devkit1,
                name_type=MachineNameType.ADDRESS,
                http_port=machine.http_port
            )
        else:
            try:
                return resolve_machine(
                    name, devkit1=devkit1, login=login, need_login=need_login,
                    need_devkit1=need_devkit1,
                    name_type=MachineNameType.SERVICE_NAME,
                    http_port=machine.http_port
                )
            except MachineNotFoundError as e:
                # treat as if it was an ADDRESS, and fall through to looking
                # up the login name if necessary
                logger.warning('%s; assuming resolvable address instead', e)

    # If necessary, ask the server which user to log in as
    if ((need_login and machine.login is None) or
            (need_devkit1 and not machine.devkit1)):
        logger.debug('Requesting /properties.json')
        request = urllib.request.Request(f'http://{machine.address}:{machine.http_port}/properties.json')
        try:
            result = urllib.request.urlopen(
                request,
                timeout=REQUEST_TIMEOUT
                )
        # lazydeck: HTTPException too: a service that doesn't speak HTTP
        # (BadStatusLine) is no answer either.
        except (socket.error, http.client.HTTPException) as e:
            pass
        else:
            json_object = _read_properties(result)
            logger.debug('-> %r', json_object)

            if 'settings' in json_object:
                try:
                    machine.settings = json.loads(json_object['settings'])
                except (TypeError, ValueError) as e:
                    logger.warning('ignoring malformed devkit settings: %s', e)

            if 'devkit1' in json_object:
                devkit1 = json_object['devkit1']

                if isinstance(devkit1, str):
                    machine.devkit1 = (devkit1,)
                elif isinstance(devkit1, list) and all(isinstance(a, str) for a in devkit1):
                    machine.devkit1 = tuple(devkit1)
                else:
                    logger.warning('ignoring malformed devkit1 entry point %r', devkit1)

            # lazydeck: a login given on the command line (devices.toml's
            # login) is an override, so the device's own answer only fills
            # it in when none was given, as the mDNS TXT path above does.
            if 'login' in json_object and machine.login is None:
                machine.login = json_object['login']

    # Backwards compatibility
    if machine.login is None and need_login:
        logger.debug('Requesting /login-name')
        request = urllib.request.Request(f'http://{machine.address}:{machine.http_port}/login-name')
        try:
            result = urllib.request.urlopen(
                request,
                timeout=REQUEST_TIMEOUT
                )
        except urllib.error.HTTPError as e:
            logger.error(
                "The devkit returned HTTP error %d",
                e.code)
            logger.error(
                "Additional output: %s",
                e.file.read().decode('utf-8', 'replace'))
        except (socket.error, http.client.HTTPException) as e:
            logger.error(
                "Unable to connect to devkit on that address. "
                "Check the devkit is running: %s", e)
        else:
            try:
                machine.login = result.read(MAX_PROPERTIES_BYTES).decode('utf-8', 'strict').strip()
            except (OSError, http.client.HTTPException, UnicodeDecodeError) as e:
                logger.error("Could not read the devkit's /login-name answer: %s", e)

    # lazydeck: with no login from the device or the command line, paramiko
    # would log in as the local user and rsync would get "None@host", which
    # fail later as a misleading auth error. Say what is missing instead.
    if machine.login is None and need_login:
        raise LoginUnknownError(
            f'could not get the login name from the devkit service at '
            f'{machine.address}:{machine.http_port} (no /properties.json or '
            f'/login-name answer); check that the device is in developer mode, '
            f'or set login for it in devices.toml'
        )

    # lazydeck: the login can come from the device itself (mDNS TXT record,
    # /properties.json, /login-name), and it ends up as the user part of
    # `user@host` arguments to the rsync and ssh command lines, plus the
    # /home/<login>/ remote paths. A hostile or broken devkit on the LAN could
    # answer with "-oProxyCommand=..." or "../..", so refuse anything that
    # isn't a plain user name before it reaches a command line.
    check_login(machine.login)
    return machine


# lazydeck: /properties.json is a few hundred bytes; anything past this is
# not a devkit answering.
MAX_PROPERTIES_BYTES = 64 * 1024


class LoginUnknownError(ConnectionError):
    """Neither the command line nor the device supplied a login. (Added by
    lazydeck.) A ConnectionError, so cli.py reports it as "unreachable":
    the devkit service did not answer."""


def _read_properties(result):
    """Decode a /properties.json answer into a dict. (Added by lazydeck.)

    Something other than a devkit can answer on the devkit port (a web
    server on the wrong address, a captive portal), and a broken devkit can
    send a cut-off or oversized body. Anything that is not a JSON object of
    at most MAX_PROPERTIES_BYTES counts as no properties, so resolution
    falls through to /login-name, as it does when the request fails."""
    try:
        body = result.read(MAX_PROPERTIES_BYTES + 1)
    except (OSError, http.client.HTTPException) as e:
        logger.warning('could not read /properties.json: %s', e)
        return {}
    if len(body) > MAX_PROPERTIES_BYTES:
        logger.warning('ignoring /properties.json larger than %d bytes', MAX_PROPERTIES_BYTES)
        return {}
    try:
        json_object = json.loads(body)
    except ValueError as e:
        logger.warning('ignoring /properties.json that is not JSON: %s', e)
        return {}
    if not isinstance(json_object, dict):
        logger.warning('ignoring /properties.json that is not a JSON object')
        return {}
    return json_object


def check_login(login):
    """Raise ValueError unless login is None or a plain user name: a
    non-empty string with no leading '-' and no whitespace, control
    characters, '@', ':' or '/'. (Added by lazydeck.)"""
    if login is None:
        return
    if (
        not isinstance(login, str)
        or not login
        or login.startswith('-')
        or login in ('.', '..')
        or any(ch.isspace() or ord(ch) < 0x20 or ord(ch) == 0x7F or ch in '@:/' for ch in login)
    ):
        raise ValueError(f'refusing devkit login {login!r}: not a plain user name')


MAGIC_PHRASE = '900b919520e4cf601998a71eec318fec'

def register(args):
    key, _, _ = ensure_devkit_key()

    machine = resolve_machine(
        args.machine,
        name_type=args.machine_name_type,
        # we will not be executing a ssh command, so this can be skipped
        need_login=False,
        need_devkit1=False,
        http_port=getattr(args, 'http_port', DEFAULT_DEVKIT_SERVICE_HTTP),
    )

    logger.info("Registering with devkit at ip: %s", machine.address)

    data = get_public_key(key)
    # Right now we don't have a pairing dialog mechanism in place on the target machines
    # Someone discovering this port open in the wild could get lucky, pass a key and get registered
    # Add some random 'signature' token to reduce the luck factor a little bit
    # Of course if someone is eavesdropping on the traffic, or gains access to either this source or the approve-ssh-key, this falls apart too
    data = data.strip('\n') + ' ' + MAGIC_PHRASE + '\n'

    # Now that we have a key, register it
    request = urllib.request.Request(
        f'http://{machine.address}:{machine.http_port}/register',
        data=data.encode('ascii'),
        headers={'Content-Type': 'text/plain'},
        method='POST'
        )
    return urllib.request.urlopen(
        request,
        # If there is a prompt in the Steam client, this may take a while
        timeout=30
        )


def read_game_details(machine, gamename):
    game_folder = os.path.join(
        appdirs.user_config_dir('steamos-devkit'), "games")

    path = os.path.join(game_folder, gamename + ".json")
    jsondata = '{}'

    try:
        with open(path, "r") as f:
            jsondata = f.read()
    except (IOError, FileNotFoundError):
        return None

    json_object = json.loads(jsondata)
    if machine in json_object:
        return json_object[machine]
    else:
        return None


def save_game_details(name, machine, username, gameid, destdir):
    game_folder = os.path.join(
        appdirs.user_config_dir('steamos-devkit'), "games")
    try:
        os.makedirs(game_folder)
    except (FileExistsError):
        pass

    path = os.path.join(game_folder, name + ".json")
    jsondata = '{}'
    try:
        with open(path, "r") as f:
            jsondata = f.read()
    except (IOError, FileNotFoundError):
        pass

    # parse json data
    json_object = json.loads(jsondata)

    json_object[machine] = {
        "destdir": destdir,
        "gameid": gameid,
        "username": username,
    }

    try:
        with open(path + ".new", "w") as f:
            json.dump(json_object, f)
        os.replace(path + '.new', path)
    except (IOError):
        logger.error("Unable to write settings for game data to %s", path)


def list_games(args):
    logger.info(f'List games on {args.machine}')

    (ssh, client, machine) = _open_ssh_for_args_all(args)

    (out_text, _, _) = _simple_ssh(ssh, f'python3 ~/devkit-utils/steamos-list-games', check_status=True)
    json_output = json.loads(out_text)
    return json_output


def new_or_ensure_game(args):
    logger.info(f'Create/update {args.name} on {args.machine}')

    (ssh, client, machine) = _open_ssh_for_args_all(args)

    gameid = args.name
    # gameid is user-controlled and crosses into a remote shell command via
    # ssh.exec_command; shlex.quote so a name like "x; rm -rf ~" can't inject
    # additional commands on the device. lazydeck also validates the name at
    # the CLI boundary (see cli.validate_game_name).
    (out_text, _, _) = _simple_ssh(ssh, f'python3 ~/devkit-utils/steamos-prepare-upload --gameid {shlex.quote(gameid)}', check_status=True)
    #logger.debug(f'steamos-prepare-upload: {out_text}')
    json_output = json.loads(out_text)

    user = json_output['user']
    if user is None:
        raise ValueError('refusing empty devkit login from steamos-prepare-upload')
    check_login(user)
    destdir = json_output['directory']

    logger.info("Performing rsync of files")
    args.cancel_signal.connect(client.on_cancel_transfer)
    client.rsync_transfer(
        args.directory,
        user,
        machine.address,
        destdir,
        delete_extraneous = args.delete_extraneous,
        skip_newer_files = args.skip_newer_files,
        verify_checksums = args.verify_checksums,
        upload = True,
        extra_cmdline = args.filter_args
    )

    if args.steam_play_debug != SteamPlayDebug.Disabled:
        if get_remote_debuggers() is not None:
            ssh = _open_ssh_for_args(args)
            sftp = ssh.open_sftp()

            remote_home, _, _ = _simple_ssh(ssh, f'realpath ~', silent=True, check_status=True)
            remote_home = remote_home.strip('\n')

            # Transfer the bundled devkit-msvsmon content: patch and remote setup script
            msvsmon_devkit_local_path = os.path.join(ROOT_DIR, 'devkit-msvsmon')
            assert os.path.exists(msvsmon_devkit_local_path)
            msvsmon_remote_path = f'{remote_home}/devkit-msvsmon'
            client.rsync_transfer(
                msvsmon_devkit_local_path,
                user,
                machine.address,
                msvsmon_remote_path
            )

            # Transfer the remote debugging tools that will be deployed
            for remote_debugger in get_remote_debuggers():
                msvsmon_remote_path_sub = f'{remote_home}/devkit-msvsmon/msvsmon{remote_debugger.year}'
                client.rsync_transfer(
                    remote_debugger.directory,
                    user,
                    machine.address,
                    msvsmon_remote_path_sub
                )

            # Drop in additional webservices.dll to work around a bug in current Proton release
            webservices_x86 = r'C:\Windows\SysWOW64\webservices.dll'
            webservices_x64 = r'C:\Windows\System32\webservices.dll'
            assert os.path.exists(webservices_x86) and os.path.exists(webservices_x64)
            for remote_debugger in get_remote_debuggers():
                sftp.put(webservices_x86, f'{remote_home}/devkit-msvsmon/msvsmon{remote_debugger.year}/x86/webservices.dll')
                sftp.put(webservices_x64, f'{remote_home}/devkit-msvsmon/msvsmon{remote_debugger.year}/x64/webservices.dll')

            if args.steam_play_debug == SteamPlayDebug.Wait:
                # Locate and copy the backend DLLs that support the follow child process functionality
                logger.info('Locate and copy child process extension DLL:')
                success = False
                extensions_root = os.path.join(appdirs.user_data_dir(), r'microsoft\visualstudio')
                for extension_dir in os.listdir(extensions_root):
                    if extension_dir.startswith('15.0_'):
                        year = '2017'
                    elif extension_dir.startswith('16.0_'):
                        year = '2019'
                    elif extension_dir.startswith('17.0_'):
                        year = '2022'
                    else:
                        continue
                    glob_pattern = os.path.join(extensions_root, extension_dir, 'Extensions')
                    glob_pattern += r'\**\ChildProcessDebuggerBackend.dll'
                    # logger.debug(f'glob pattern: {glob_pattern!r}')
                    for srcpath in glob.glob(glob_pattern, recursive=True):
                        bitness = os.path.split(os.path.split(srcpath)[0])[1]
                        # logger.debug(bitness)
                        if not bitness in ('x86', 'x64'):
                            continue
                        dstpath = f'{remote_home}/devkit-msvsmon/msvsmon{year}/{bitness}/ChildProcessDebuggerBackend.dll'
                        logger.info(f'Transfer {srcpath} -> {dstpath}')
                        sftp.put(srcpath, dstpath)
                        # good enough: let's assume we're fine as soon as we see something
                        # things could still be bad, extension installed for the wrong visual studio, bitness missing etc. .. oh well
                        success = True
                if not success:
                    raise Exception('The Microsoft Child Process Debugging Power Tool extension could not be located.\nThis is required in order to enable the wait for attach feature.\nPlease check documentation on partner site.\n')

            # NOTE: we specify the python interpreter, so even though msvsmoninstall.py is CRLF it gets executed correctly
            command = 'python3 ~/devkit-msvsmon/msvsmoninstall.py'
            _simple_ssh(ssh, command, check_status=True)
        else:
            raise Exception('Cannot setup the remote debug tools. Please install the Visual Studio remote debugging tools on your development system.')

    jsonobject = {
        'gameid': gameid,
        'directory': destdir,
        'argv': args.argv,
        'env': args.env_vars,
        'settings': {},
        'force_appid': args.force_appid,
    }

    parse_settings_arguments(jsonobject, args)

    if gameid.lower() != 'steam':
        # the parameter generation is too convoluted for flat command line arguments, so we just pass a json blob
        (out_text, _, _) = _simple_ssh(ssh, f'python3 ~/devkit-utils/steam-client-create-shortcut --parms {shlex.quote(json.dumps(jsonobject))}', check_status=True)
        #logger.debug(f'steam-client-create-shortcut: {out_text}')
        json_output = json.loads(out_text)
        if 'error' in json_output:
            # Does that work to bring a popup?
            raise Exception(json_output['error'])
        logger.info(json_output['success'])
    else:
        # if the steam side loaded client was already running, then we just paved over it with our upload!
        # under those conditions, the game-updated hook often gets stuck or throws exceptions
        # (because the steam process is still running, but badly mangled and unresponsive)
        # really, we should stop steam and keep gamescope in a holding pattern before we upload ..
        # we still need to write a few critical files though, let's reproduce the useful bits of game-updated here:

        remote_path, _, _ = _simple_ssh(ssh, f'realpath ~/devkit-game', silent=True, check_status=True)
        remote_path = remote_path.strip('\n')

        argv_fd, argv_path = tempfile.mkstemp(prefix=f'{gameid}-argv.json', text=True)
        json.dump(jsonobject['argv'], open(argv_path, 'wt'))
        settings_fd, settings_path = tempfile.mkstemp(prefix=f'{gameid}-settings.json', text=True)
        json.dump(jsonobject['settings'], open(settings_path, 'wt'))

        sftp = ssh.open_sftp()
        sftp.put(argv_path, str(pathlib.PurePosixPath(remote_path, f'{gameid}-argv.json')))
        sftp.put(settings_path, str(pathlib.PurePosixPath(remote_path, f'{gameid}-settings.json')))

        os.close(argv_fd)
        os.unlink(argv_path)
        os.close(settings_fd)
        os.unlink(settings_path)

    return True


def set_steam_client(args):
    # Supported incoming args.name values:
    # None, 'default' or 'SteamStatus.OS': reset to the default OS client
    # 'SteamStatus.OS_DEV': setup the default OS client in 'dev mode'
    # 'steam' or 'SteamStatus.SIDE': setup the side loaded Steam client
    if args.name is None or args.name == 'default':
        args.name = 'SteamStatus.OS'
    elif args.name == 'steam':
        args.name = 'SteamStatus.SIDE'
    logger.info(
        "Setting the steam client for the main session to %r on machine %r",
        args.name,
        args.machine
    )
    command = f'python3 ~/devkit-utils/steamos-set-steam-client --client {args.name}'
    if args.command is not None:
        command += f' --command {shlex.quote(args.command)}'
    if args.args is not None:
        command += f' --args {shlex.quote(args.args)}'
    if args.gdbserver:
        command += ' --gdbserver'
    ssh = _open_ssh_for_args(args)
    (_, _, exit_status) = _simple_ssh(ssh, command)
    if exit_status != 0:
        raise Exception('Failed to set steam client, please see status window.')

def sync_logs(args):
    client = DevkitClient()
    logger.info(
        "Sync logs files from machine %s to %s",
        args.machine, args.local_folder)

    machine = resolve_machine(
        args.machine, login=getattr(args, 'login', None),
        need_devkit1=False,
        name_type=args.machine_name_type,
        http_port=getattr(args, 'http_port', DEFAULT_DEVKIT_SERVICE_HTTP),
    )

    local_steamlogs_folder = os.path.join(args.local_folder, 'steam_logs')
    os.makedirs(local_steamlogs_folder, exist_ok=True)

    client.rsync_transfer(
        local_steamlogs_folder,
        machine.login,
        machine.address,
        f'/home/{machine.login}/.local/share/Steam/logs',
        delete_extraneous = False,
        skip_newer_files = False,
        verify_checksums = False,
        upload = False,
    )

    local_minidump_folder = os.path.join(args.local_folder, 'minidump')
    os.makedirs(local_minidump_folder, exist_ok=True)

    client.rsync_transfer(
        local_minidump_folder,
        machine.login,
        machine.address,
        '/tmp/dumps',
        delete_extraneous = False,
        skip_newer_files = False,
        verify_checksums = False,
        upload = False,
    )


# Open a remote shell, or execute a command interactively against a device
# This is handy for privileged operations (sudo) and remote CLI interactions
def remote_shell(args, remote_commands=None):
    client = DevkitClient()
    logger.info(
        "Open remote shell to %s", args.machine
    )
    machine = resolve_machine(
        args.machine,
        login=args.login,
        need_login=True, need_devkit1=True,
        name_type=args.machine_name_type,
        http_port=getattr(args, 'http_port', DEFAULT_DEVKIT_SERVICE_HTTP),
    )
    ssh_command = client.remote_shell_command(
        machine.login,
        machine.address
    )
    if remote_commands is not None:
        assert type(remote_commands) is list
        ssh_command += remote_commands
    return run_in_terminal(ssh_command)

# Returns the child process
def run_in_terminal(commands):
    cwd = os.getcwd()
    creationflags=0
    if platform.system() == 'Windows':
        p = g_custom_terminal.Popen(commands)
        if p is not None:
            return p

        # After a bunch of iteration, writing a ps1 script and running it from the ssh.exe directory seems the most reliable
        # trying to pass all command line parameters with a direct powershell.exe invocation runs into a nightmare of path escaping business
        # this also enables us to provide better error handling and diagnostics
        ssh_path = commands[0]
        cwd = os.path.dirname(ssh_path)
        ssh_exe = rf'.\{os.path.basename(ssh_path)}'
        with tempfile.NamedTemporaryFile(
            mode='wt',
            prefix='devkit-remote-shell',
            suffix='.ps1',
            delete=False, # we just leak those .. whatever
        ) as batch:
            logging.info(f'Writing and executing {batch.name}:')
            args_list = ','.join(f'"{c}"' for c in commands[1:])
            # NOTE: exit codes from the remote command script/shell are not propagated back out .. maybe force a pause when debug is on?
            cmd = f"""
# All errors are Terminating errors
$ErrorActionPreference = 'Stop'
try {{
    cd "{cwd}"
    Start-Process -NoNewWindow -Wait -FilePath {ssh_exe} -ArgumentList {args_list}
}} catch {{
    pause
    Exit -1
}}
# Bit of a catch-all since we don't have good error propagation, maybe remove once this proves reliable?
Start-Sleep -Seconds 3
"""
            batch.write(cmd)
            batch.flush()
            # cx_Freeze broke things in 6.12
            # https://github.com/marcelotduarte/cx_Freeze/pull/1659
            powershell_path = shutil.which('powershell.exe')
            if powershell_path is None:
                logger.warning(f'shutil.which powershell.exe failed: {os.environ["PATH"]!r}')
                powershell_path = r'C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe'
                if not os.path.exists(powershell_path):
                    raise Exception('Could not locate powershell.exe. shutil.which failed, not at default location.')
            commands = [powershell_path, '-ExecutionPolicy', 'Bypass', batch.name]
        # ensures we get a separate console when running out of a shell with pipenv
        creationflags=subprocess.CREATE_NEW_CONSOLE
        # we cannot use captured output here, we'd actually capture the shell stdout and break the terminal
        logger.info(f'Run in terminal, cwd {cwd!r}: {" ".join(commands)}')
        p = subprocess.Popen(
            commands,
            cwd=cwd,
            creationflags=creationflags,
        )
        return p

    # Linux
    matched = False
    for terminal_prefix in (
        ['konsole', '-e'],
        ['gnome-terminal', '--'],
        ['xterm', '-e'],
    ):
        shell_path = shutil.which(terminal_prefix[0])
        if shell_path is not None:
            commands = [ shell_path, ] + terminal_prefix[1:] + commands
            logger.info(f'Open terminal: {commands!r}')
            matched = True
            break
    if not matched:
        raise Exception('Could not find a suitable terminal to run command!')
    logger.info(f'Run in terminal, cwd {cwd!r}: {" ".join(commands)}')
    p = g_captured_popen_factory.Popen(
        commands,
        cwd,
        creationflags
    )
    return p


def set_password(args):
    return remote_shell(args, ['~/devkit-utils/steamos-set-password.sh'])


def cef_console(args):
    client = DevkitClient()
    logger.info(
        "Open CEF dev console to %s", args.machine
    )
    machine = resolve_machine(
        args.machine,
        login=args.login,
        need_login=False, need_devkit1=False,
        name_type=args.machine_name_type,
        http_port=getattr(args, 'http_port', DEFAULT_DEVKIT_SERVICE_HTTP),
    )
    webbrowser.open(f'http://{machine.address}:8081', new=2, autoraise=True)


def _simple_ssh(ssh, cmd, silent=False, check_status=False):
    if not silent:
        logger.info(cmd)
    _, stdout, stderr = ssh.exec_command(cmd)
    # lazydeck: drain stdout and stderr concurrently before waiting for
    # recv_exit_status(). Calling recv_exit_status() first deadlocks whenever
    # a remote command fills Paramiko's SSH channel window (2 MiB) on stdout
    # or stderr, because the remote process cannot exit until the client
    # drains the window.
    err_chunks = []
    err_exc = []

    def _read_stderr():
        try:
            err_chunks.append(stderr.read())
        except BaseException as exc:
            err_exc.append(exc)

    err_thread = threading.Thread(target=_read_stderr, daemon=True)
    err_thread.start()
    try:
        out_bytes = stdout.read()
    finally:
        err_thread.join()
    if err_exc:
        raise err_exc[0]
    exit_status = stdout.channel.recv_exit_status()
    out_text = out_bytes.decode('UTF-8', 'replace')
    err_text = (err_chunks[0] if err_chunks else b'').decode('UTF-8', 'replace')
    if not silent or (check_status and exit_status != 0):
        if len(out_text) > 0:
            logger.info(out_text)
        if len(err_text) > 0:
            logger.info(err_text)
    if check_status and exit_status != 0:
        # lazydeck: this was 'command failed, check console'. Valve's GUI has
        # a console; lazydeck shows only this message, so it has to say what
        # failed. The last line of stderr is the remote error itself (for a
        # Python script, the exception).
        lines = [line.strip() for line in err_text.splitlines() if line.strip()]
        detail = lines[-1][:300] if lines else 'no error output'
        raise Exception(f'remote command failed on the device (exit status {exit_status}): {detail}')
    return (out_text, err_text, exit_status)


def _open_ssh_for_args_all(args, machine=None):
    client = DevkitClient()
    if machine is None:
        machine = resolve_machine(
            args.machine,
            login=args.login,
            need_login=True, need_devkit1=False,
            name_type=args.machine_name_type,
            http_port=getattr(args, 'http_port', DEFAULT_DEVKIT_SERVICE_HTTP),
        )
    ssh = paramiko.SSHClient()
    key, key_path, _ = ensure_devkit_key()
    _apply_devkit_host_key_policy(ssh)

    logger.debug(f'Connecting to {machine.login}@{machine.address} with private key {key_path!r}')

    ssh.connect(
        machine.address,
        username=machine.login,
        pkey=key,
        timeout=REQUEST_TIMEOUT
    )
    return (ssh, client, machine)

def open_ssh_for_args_all(name, name_type, machine):
    class ArgWrap:
        def __init__(self, name, name_type):
            self.machine = name
            self.machine_name_type = name_type
            self.login = None
    return _open_ssh_for_args_all(ArgWrap(name, name_type), machine)

def _open_ssh_for_args(args):
    return _open_ssh_for_args_all(args)[0]


def _obtain_trace(ssh, sftp, args):
    local_trace_file = args.local_filename
    # technically unsecure .. we obtain a unique temp file, delete it and let the gpu-trace service write it out again (tm)
    out_text, _, _ = _simple_ssh(ssh, f'mktemp -p /tmp XXXXXXXXX-gpu-trace.zip', silent=True, check_status=True)
    remote_trace_file = out_text.strip('\n')
    _simple_ssh(ssh, f'rm {remote_trace_file}', silent=True, check_status=True)

    capture_cmd = f'gpu-trace --capture --no-gpuvis -o {remote_trace_file}'
    _, err_text, exit_status = _simple_ssh(ssh, capture_cmd)

    if exit_status != 0 or err_text.find('Failed to capture trace') != -1:
        # recognize this error, tell the daemon to start tracing
        # (assuming that tracing mode not enabled is the cause .. this is fragile unfortunately)
        logger.info('start tracing and try again')
        start_cmd = 'gpu-trace --start'
        _simple_ssh(ssh, start_cmd)
        # issue again
        _, err_text, exit_status = _simple_ssh(ssh, capture_cmd)

    if exit_status != 0:
        # will catch 'command not found' at least (gpu-trace not installed)
        raise Exception('command failed, check console')

    sftp.get(remote_trace_file, local_trace_file)
    # keep /tmp clean - limited space that will quickly fill up otherwise
    # old gpu-trace uses a permission mask that prevents the deletion - will be fixed soon (9/20/2022)
    _simple_ssh(ssh, f'rm {remote_trace_file}', silent=True)

    return local_trace_file


def gpu_trace(args):
    ssh = _open_ssh_for_args(args)
    sftp = ssh.open_sftp()

    local_trace_file = _obtain_trace(ssh, sftp, args)

    if args.launch:
        if not os.path.exists(args.gpuvis_path):
            raise Exception(f'Invalid GPU Vis path - does not exist: {args.gpuvis_path}')
        gpuvis_cmd = [args.gpuvis_path, local_trace_file]
        logger.info(' '.join(gpuvis_cmd))
        g_captured_popen_factory.Popen(gpuvis_cmd)


def rgp_capture(args):
    global g_signal_status
    g_signal_status.emit(status='Trigger RGP collection...')

    ssh = _open_ssh_for_args(args)

    _simple_ssh(ssh, 'rm /tmp/*.rgp', silent=True)
    # Steam client sets RADV_THREAD_TRACE_TRIGGER=/tmp/rgp.trigger
    # we could set to a different path, but atm RADV always writes the trace to /tmp regardless of the location of the trigger
    _simple_ssh(ssh, 'touch /tmp/rgp.trigger', silent=True)

    g_signal_status.emit(status='Wait for trace...')

    remote_filename = None
    filename_wait = time.time()
    while time.time() - filename_wait < 2:
        out_text, _, exit_status = _simple_ssh(ssh, 'ls -1t /tmp/*.rgp', silent=True)
        if exit_status == 0:
            break
        time.sleep(.1)
    if exit_status != 0:
        raise Exception('Timeout waiting for capture file. Have you enabled RGP capture in the Steam client, are you running a Vulkan title?')
    remote_path = out_text.split('\n')[0]
    remote_filename = pathlib.PurePosixPath(remote_path).parts[-1]

    # wait for the full write by checking on the size
    size = 0
    while True:
        out_text, _, _ = _simple_ssh(ssh, f'stat -c %s {remote_path}', silent=True, check_status=True)
        updated_size = int(out_text)
        if updated_size != 0 and updated_size == size:
            break
        size = updated_size
        time.sleep(.5)

    g_signal_status.emit(status='Download trace...')

    # transfer
    os.makedirs(args.local_folder, exist_ok = True)
    local_path = os.path.join(args.local_folder, remote_filename)
    sftp = ssh.open_sftp()
    sftp.get(remote_path, local_path)
    logger.info(f'Downloaded to {local_path}')

    if args.launch:
        g_signal_status.emit(status='Launch profiler...')
        if not os.path.exists(args.rgp_path):
            raise Exception(f'Invalid Radeon GPU Profiler path - does not exist: {args.rgp_path}')
        profiler_cmd = [args.rgp_path, local_path]
        g_captured_popen_factory.Popen(profiler_cmd)


def config_steam_wrapper_flags(devkit, enable, disable):
    ssh = _open_ssh_for_args(ResolveMachineArgs(devkit))
    _simple_ssh(ssh, 'mkdir -p $XDG_RUNTIME_DIR/steam/env', silent=True, check_status=True)
    if disable:
        for env in disable:
            logger.info(f'Turn off Steam launch flag: {env}')
            _simple_ssh(ssh, f'rm -f $XDG_RUNTIME_DIR/steam/env/{env}', silent=True, check_status=True)
    if enable:
        for (k,v) in enable.items():
            logger.info(f'Set Steam launch flag: {k}={v}')
            _simple_ssh(ssh, f'echo {v} > $XDG_RUNTIME_DIR/steam/env/{k}', silent=True, check_status=True)
    return (enable, disable)


def restart_sddm(args):
    ssh = _open_ssh_for_args(args)
    (_, _, exit_status) = _simple_ssh(ssh, RESTART_SDDM, check_status=True)


def screenshot(args):
    ssh = _open_ssh_for_args(args)
    # gamescope takes a screenshot asynchronously - we have to wait after signaling
    # wipe any existing screenshot first:
    # - so they don't accumulate in tmpfs
    # - so we can wait and confirm a new screenshot was delivered
    _simple_ssh(ssh, 'rm /tmp/gamescope*.png', silent=True)
    if args.xprop is None:
        _simple_ssh(ssh, 'kill -USR2 `pidof gamescope`', silent=True, check_status=True)
    else:
        _simple_ssh(ssh, f'DISPLAY=:0 xprop -root -f GAMESCOPECTRL_DEBUG_REQUEST_SCREENSHOT 32c -set GAMESCOPECTRL_DEBUG_REQUEST_SCREENSHOT {args.xprop}', silent=True, check_status=True)
    attempts = 100
    while attempts > 0:
        time.sleep(.1)
        attempts -= 1
        out_text, err_text, exit_status = _simple_ssh(ssh, 'find /tmp -maxdepth 1 -type f -name "gamescope*.png"', silent=True)
        #logger.debug(f'{out_text!r} {err_text!r} {exit_status}')
        if exit_status == 0 and len(out_text) > 0:
            remote_path = out_text.split('\n')[0]
            remote_filename = pathlib.PurePosixPath(remote_path).parts[-1]

            if args.folder is None or len(args.folder) == 0:
                logger.warning(f'Screenshot folder is not set - forcing to {os.getcwd()}')
                args.folder = os.getcwd()

            if args.filename is None or len(args.filename) == 0:
                args.filename = remote_filename

            suffix = pathlib.Path(remote_filename).suffix
            filename = str(pathlib.Path(args.filename).with_suffix(''))
            if args.do_timestamp:
                # use the timestamp of the incoming file, but use the file prefix that has been set
                m = re.search('_[0-9-_]*', remote_filename)
                timestamp = ''
                if m is not None:
                    timestamp = m.group(0)
                else:
                    # gamescope stopped settings timestamps ..
                    timestamp = '-' + datetime.datetime.now().strftime('%Y%m%d%H%M%S')
                local_path = str(pathlib.Path(args.folder, filename + timestamp)) + suffix
            else:
                local_path = str(pathlib.Path(args.folder, filename)) + suffix

            if os.path.exists(local_path):
                # do not overwrite ..
                suffix = pathlib.Path(local_path).suffix
                base = local_path[:-len(suffix)]
                i = 0
                while True:
                    test_path = f'{base}_{i:03}{suffix}'
                    if not os.path.exists(test_path):
                        local_path = test_path
                        break
                    i += 1

            os.makedirs(os.path.dirname(local_path), exist_ok=True)

            sftp = ssh.open_sftp()
            sftp.get(remote_path, local_path)
            logger.info(f'Downloaded to {local_path}')
            break
    if attempts <= 0:
        raise Exception('Could not retrieve screenshot: timeout.')

def sync_utils(args, machine=None):
    client = DevkitClient()
    if machine is None:
        machine = resolve_machine(
            args.machine, login=args.login, need_login=True, need_devkit1=True,
            name_type=args.machine_name_type,
            http_port=getattr(args, 'http_port', DEFAULT_DEVKIT_SERVICE_HTTP),
        )
    user = machine.login or 'root'

    utils_local_path = os.path.join(ROOT_DIR, 'devkit-utils')
    assert os.path.exists(utils_local_path)
    utils_remote_path = '~/devkit-utils'
    logger.info(f'Sync utility scripts to {args.machine}')
    client.rsync_transfer(
        utils_local_path,
        user,
        machine.address,
        utils_remote_path
    )

# Returns None to indicate a failure
def steamos_get_status(args):
    ssh = _open_ssh_for_args(args)
    (out_text, err_text, exit_status) = _simple_ssh(ssh, 'python3 ~/devkit-utils/steamos-get-status --json', silent=True, check_status=False)
    if exit_status != 0:
        logger.warning(err_text)
        return
    try:
        ret = json.loads(out_text)
    except json.JSONDecodeError as e:
        log_exception(e)
        logger.warning('Could not parse steamos-get-status --json output')
        return
    return ret

# Returns None to indicate a failure
def set_session(args):
    ssh = _open_ssh_for_args(args)
    # Must match SESSION_NAMES in steamos-get-status
    # Translate from SESSION_NAMES to the right args and setup for the steamos-session-select script..
    set_wayland = False
    if args.session in ('plasma-x11', 'plasma-wayland'):
        select_arg = 'plasma'
        set_wayland = ( args.session == 'plasma-wayland' )
    else:
        select_arg = args.session
    if set_wayland:
        _simple_ssh(ssh, 'echo wayland > ${XDG_CONF_DIR:-"$HOME/.config"}/steamos-session-type')
    else:
        _simple_ssh(ssh, 'rm -f ${XDG_CONF_DIR:-"$HOME/.config"}/steamos-session-type')
    _simple_ssh(ssh, f'steamos-session-select {select_arg}')
    if args.wait:
        count = 0
        while count < 5:
            count += 1
            time.sleep(1)
            steamos_status = steamos_get_status(args)
            if steamos_status is None:
                continue
            if steamos_status['session_status'] == args.session:
                if steamos_status['session_status'] != 'gamescope':
                    return steamos_status
                # give a bit extra for the steam client to start when in gamescope
                if steamos_status['steam_status'] != 'SteamStatus.NOT_RUNNING':
                    return steamos_status
        logger.warning(f'timeout waiting for requested session change')
        return steamos_status # return the last status anyway

def dump_controller_config(args):
    (ssh, client, machine) = _open_ssh_for_args_all(args)
    # wipe any old data from /tmp first
    _simple_ssh(ssh, 'rm -f /tmp/config_*.tmp')
    cmd = ['python3', '~/devkit-utils/steamos-dump-controller-config']
    #cmd.append('--verbose')
    if args.appid:
        cmd += ['--appid', args.appid]
    elif args.gameid:
        cmd += ['--gameid', args.gameid]
    (out_text, _, _) = _simple_ssh(ssh, ' '.join(cmd), check_status=True)
    json_output = json.loads(out_text)
    if 'error' in json_output:
        # Does that work to bring a popup?
        raise Exception(json_output['error'])
    logger.info(json_output['success'])
    # retrieve files
    os.makedirs(args.folder, exist_ok=True)
    client = DevkitClient()
    client.rsync_transfer(
        args.folder,
        machine.login,
        machine.address,
        '/tmp',
        delete_extraneous = False,
        skip_newer_files = False,
        verify_checksums = False,
        upload = False,
        # doing this way because rsync_transfer only takes in directories
        extra_cmdline = [ '--include=config_*.vdf', '--exclude=*' ]
    )
    return json_output['success']

def delete_title(args):
    ssh = _open_ssh_for_args(args)
    cmd = ['python3', '~/devkit-utils/steamos-delete']
    if args.gameid:
        # args.gameid is user-controlled and interpolated into a remote shell
        # command (' '.join(cmd) below runs via ssh.exec_command); shlex.quote
        # so it cannot inject additional commands on the device.
        cmd += ['--delete-title', shlex.quote(args.gameid)]
    if args.delete_all:
        cmd += ['--delete-all-titles']
    if args.reset_steam_client:
        cmd += ['--reset-steam-client']
    (out_text, err_text, exit_status) = _simple_ssh(ssh, ' '.join(cmd))
    if exit_status != 0:
        detail = out_text.strip()
        if not detail:
            lines = [line.strip() for line in err_text.splitlines() if line.strip()]
            detail = lines[-1][:300] if lines else 'no error output'
            raise Exception(f'remote command failed on the device (exit status {exit_status}): {detail}')
        raise Exception(detail)
    return out_text

def simple_command(devkit, cmd):
    (ssh, client, machine) = _open_ssh_for_args_all(ResolveMachineArgs(devkit))
    if type(cmd) is list:
        cmd = shlex.join(cmd)
    _simple_ssh(ssh, cmd)

def sync_pattern(devkit, host_folder, pattern):
    os.makedirs(host_folder, exist_ok=True)
    (_, client, machine) = _open_ssh_for_args_all(ResolveMachineArgs(devkit))
    client.rsync_transfer(
        host_folder,
        machine.login,
        machine.address,
        f'/home/{machine.login}',
        delete_extraneous = False,
        skip_newer_files = False,
        verify_checksums = False,
        upload = False,
        extra_cmdline = pattern,
    )

def set_renderdoc_replay(devkit, enable):
    (ssh, _, machine) = _open_ssh_for_args_all(ResolveMachineArgs(devkit))
    _simple_ssh(ssh, 'killall -9 renderdoccmd', silent=True, check_status=False)
    if enable:
        # renderdoccmd adds a 'RenderDoc/' subfolder..
        _simple_ssh(ssh, f'RENDERDOC_TEMP=/home/{machine.login} renderdoccmd remoteserver -d', silent=True, check_status=True)

def enable_cef_debugging(devkit):
    ssh = _open_ssh_for_args(ResolveMachineArgs(devkit))
    _simple_ssh(ssh, 'touch ~/.steam/steam/.cef-enable-remote-debugging')
