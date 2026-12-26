"""Unit and integration tests for APS force_renew staging isolation and atomic publish."""
from __future__ import annotations

import base64
import datetime
import errno
import http.client
import json
import os
import pathlib
import plistlib
import shutil
import stat
import struct
import subprocess
import sys
import tempfile
import textwrap
import threading
import unittest
from unittest import mock

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))

import bridge  # noqa: E402
import server  # noqa: E402
import worker_provision  # noqa: E402

TEST_IDENTIFIER = bytes.fromhex("00112233445566778899aabbccddeeff")
TEST_MAC = bytes.fromhex("021122334455")
TEST_SERIAL = "C02RENEWTEST01"
TEST_DEVICE_ID = "00112233-4455-6677-8899-aabbccddeeff"
TEST_PROFILE_KEY = "a" * 32
TEST_TOKEN = "0123456789abcdef0123456789abcdef"

VALID_CERT_PEM = "-----BEGIN CERTIFICATE-----\nMIIBTESTCERTDATA\n-----END CERTIFICATE-----\n"
VALID_KEY_PEM = "-----BEGIN RSA PRIVATE KEY-----\nMIIETESTKEYDATA\n-----END RSA PRIVATE KEY-----\n"

BASE_REQ = {
    "identifier_b64": base64.b64encode(TEST_IDENTIFIER).decode("ascii"),
    "serial": TEST_SERIAL,
    "mac_address_b64": base64.b64encode(TEST_MAC).decode("ascii"),
}


def make_hw_plist_bytes(
    *,
    token: bytes,
    cert_der: bytes,
    priv_der: bytes,
    serial: str = TEST_SERIAL,
    device_id: str = TEST_DEVICE_ID,
    mac_address: bytes = TEST_MAC,
    extra: dict | None = None,
) -> bytes:
    platform_uuid, root_disk_uuid = bridge.device_hardware_uuids(device_id, 0)
    hp = bridge.normalize_hardware_profile(None)
    doc = {
        "os_config": {
            "device_id": device_id,
            "os_version": hp["os_version"],
            "os_build_num": hp["os_build_num"],
            "helper_user_agent": hp["helper_user_agent"],
            "helper_version": hp["helper_version"],
            "inner": {
                "platform_serial_number": serial,
                "mac_address": mac_address,
                "platform_uuid": platform_uuid,
                "root_disk_uuid": root_disk_uuid,
                "product_name": hp["model_identifier"],
                "board_id": hp["board_id"],
                "os_build": hp["os_build"],
                "os_build_num": hp["os_build_num"],
            },
        },
        "push": {
            "token": token,
            "keypair": {
                "cert": cert_der,
                "private": priv_der,
            },
        },
    }
    if extra:
        doc.update(extra)
    return plistlib.dumps(doc)


def start_test_http_server(mgr: server.SidecarManager):
    srv = server.BoundedThreadingHTTPServer(("127.0.0.1", 0), server.Handler, max_workers=4)
    thread = threading.Thread(target=srv.serve_forever, daemon=True)
    thread.start()
    return srv, thread


def post_provision(port: int, key: str, body: dict) -> tuple[int, dict]:
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
    try:
        raw = json.dumps(body).encode("utf-8")
        conn.request(
            "POST",
            f"/v1/profiles/{key}/provision-aps",
            body=raw,
            headers={
                "Content-Type": "application/json",
                "Content-Length": str(len(raw)),
                "X-Sidecar-Token": TEST_TOKEN,
            },
        )
        resp = conn.getresponse()
        data = resp.read().decode("utf-8")
        return resp.status, json.loads(data)
    finally:
        conn.close()


class _FakePubKey:
    def __init__(self, numbers: int):
        self._numbers = numbers

    def public_numbers(self) -> int:
        return self._numbers


class _FakePrivKey:
    def __init__(self, numbers: int, pem_bytes: bytes):
        self._numbers = numbers
        self._pem_bytes = pem_bytes

    def public_key(self) -> _FakePubKey:
        return _FakePubKey(self._numbers)

    def private_bytes(self, _encoding, _fmt, _enc) -> bytes:
        return self._pem_bytes


class _FakeModernCert:
    """Mimics cryptography >= 42 exposing timezone-aware not_valid_after_utc."""

    def __init__(self, numbers: int, not_after_utc: datetime.datetime, pem_bytes: bytes):
        self._numbers = numbers
        self.not_valid_after_utc = not_after_utc
        self._pem_bytes = pem_bytes

    def public_key(self) -> _FakePubKey:
        return _FakePubKey(self._numbers)

    def public_bytes(self, _encoding) -> bytes:
        return self._pem_bytes


class _FakeLegacyCert:
    """Mimics Debian bookworm cryptography (< 42) exposing only naive UTC not_valid_after."""

    def __init__(self, numbers: int, not_after_naive: datetime.datetime, pem_bytes: bytes):
        self._numbers = numbers
        self.not_valid_after = not_after_naive
        self._pem_bytes = pem_bytes

    def public_key(self) -> _FakePubKey:
        return _FakePubKey(self._numbers)

    def public_bytes(self, _encoding) -> bytes:
        return self._pem_bytes


class _FakeCryptoModules:
    class Encoding:
        PEM = "PEM"

    class PrivateFormat:
        TraditionalOpenSSL = "TraditionalOpenSSL"

    @staticmethod
    def NoEncryption():
        return "NONE"

    def __init__(self, cert_map: dict[bytes, object], key_map: dict[bytes, _FakePrivKey]):
        self._cert_map = cert_map
        self._key_map = key_map

    def load_der_x509_certificate(self, der: bytes):
        if der not in self._cert_map:
            raise ValueError("invalid DER certificate")
        return self._cert_map[der]

    def load_der_private_key(self, der: bytes, password=None):
        if der not in self._key_map:
            raise ValueError("invalid DER private key")
        return self._key_map[der]


class _FakeHandle:
    def __init__(self, raw: bytes, name: str):
        self.raw = raw
        self.name = name
        self.closed = False

    def pack(self, owned: bool = False) -> bytes:
        return self.raw

    def close(self) -> None:
        self.closed = True

    def __enter__(self):
        return self

    def __exit__(self, *args):
        self.close()


class _FakeBridge:
    def __init__(self, *, on_call_201):
        self.sync_calls: list[tuple[int, bytes]] = []
        self.call_calls: list[tuple[int, bytes, float | None]] = []
        self._on_call_201 = on_call_201

    def handle(self, raw: bytes, name: str) -> _FakeHandle:
        return _FakeHandle(raw, name)

    def sync(self, op: int, data: bytes = b"") -> bytes:
        self.sync_calls.append((op, data))
        if op == 166:
            return b"\x01" + b"HWSTATE12345"
        if op == 18:
            return b"CFG123456789"
        if op == 17:
            return b"IDN123456789"
        if op == 19:
            return b"APSSTATE1234"
        if op == 150:
            return b"NEWIDN123456"
        raise AssertionError(f"unexpected sync op {op}")

    def call(self, op: int, data: bytes = b"", timeout: float | None = None) -> bytes:
        self.call_calls.append((op, data, timeout))
        if op == 201:
            return self._on_call_201(data)
        if op == 51:
            return b"NEWCFG123456"
        if op == 198:
            return b""
        raise AssertionError(f"unexpected call op {op}")


class ForceRenewServerTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.data_dir = pathlib.Path(self.tmp.name) / "profiles"
        self.data_dir.mkdir(mode=0o700, parents=True)
        self.mgr = server.SidecarManager(data_dir=self.data_dir, max_adi_workers=2, idle_ttl_seconds=900)
        self.addCleanup(self.mgr.close_all)
        self.srv, _ = start_test_http_server(self.mgr)
        self.addCleanup(lambda: (self.srv.shutdown(), self.srv.server_close()))
        self.port = self.srv.server_address[1]
        self._patches = [
            mock.patch.object(server, "MANAGER", self.mgr),
            mock.patch.object(server, "SHARED_TOKEN", TEST_TOKEN),
            mock.patch.object(server, "EGRESS_PROXY", ""),
            mock.patch.object(server, "UPSTREAM_PROXY", ""),
        ]
        for p in self._patches:
            p.start()
            self.addCleanup(p.stop)

    def _seed_existing_profile(self, key: str = TEST_PROFILE_KEY) -> tuple[pathlib.Path, bytes, bytes]:
        pdir = self.data_dir / key
        pdir.mkdir(mode=0o700, parents=True, exist_ok=True)
        old_hw = make_hw_plist_bytes(
            token=b"\x11" * 32,
            cert_der=b"OLD_CERT_DER",
            priv_der=b"OLD_PRIV_DER",
        )
        hw_path = pdir / "hw_info.plist"
        hw_path.write_bytes(old_hw)
        os.chmod(hw_path, 0o600)
        ani_dir = pdir / "anisette_test"
        ani_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
        state_bytes = plistlib.dumps({"keychain_identifier": TEST_IDENTIFIER})
        state_path = ani_dir / "state.plist"
        state_path.write_bytes(state_bytes)
        os.chmod(state_path, 0o600)
        return pdir, old_hw, state_bytes

    def _assert_no_staging_leftovers(self):
        leftovers = [p.name for p in self.data_dir.iterdir() if p.name.startswith(".renew-")]
        self.assertEqual(leftovers, [], f"unexpected staging leftovers: {leftovers}")

    def test_normalize_device_request_and_http_400_on_non_bool_force_renew(self):
        self.assertIs(server.normalize_device_request(dict(BASE_REQ))["force_renew"], False)
        self.assertIs(server.normalize_device_request(dict(BASE_REQ, force_renew=False))["force_renew"], False)
        self.assertIs(server.normalize_device_request(dict(BASE_REQ, force_renew=True))["force_renew"], True)

        for bad in ("true", "false", 1, 0, None, [], {}):
            with self.subTest(bad=bad):
                with self.assertRaises(ValueError):
                    server.normalize_device_request(dict(BASE_REQ, force_renew=bad))
                status, data = post_provision(self.port, TEST_PROFILE_KEY, dict(BASE_REQ, force_renew=bad))
                self.assertEqual(status, 400)
                self.assertEqual(data["error"], "invalid force_renew")
                self.assertNotIn("profile_mutated", data)

    def test_force_renew_staging_isolation_and_atomic_publish_success(self):
        pdir, old_hw, state_bytes = self._seed_existing_profile()
        orig_state_inode = (pdir / "anisette_test" / "state.plist").stat().st_ino
        new_token = b"\x22" * 32
        new_hw = make_hw_plist_bytes(
            token=new_token,
            cert_der=b"NEW_CERT_DER",
            priv_der=b"NEW_PRIV_DER",
        )
        observed: dict = {}

        def fake_run(cmd, *, input, capture_output, text, encoding, env, timeout):
            payload = json.loads(input)
            observed["payload"] = payload
            staging_dir = pathlib.Path(payload["profile"])
            observed["staging_dir"] = staging_dir
            observed["staging_mode"] = stat.S_IMODE(staging_dir.stat().st_mode)
            observed["copied_hw"] = (staging_dir / "hw_info.plist").read_bytes()
            observed["copied_state"] = (staging_dir / "anisette_test" / "state.plist").read_bytes()
            # Mutate staging directory only; live profile_dir must remain untouched during worker execution.
            (staging_dir / "hw_info.plist").write_bytes(new_hw)
            extra_dir = staging_dir / "aux"
            extra_dir.mkdir(mode=0o700)
            (extra_dir / "meta.bin").write_bytes(b"aux-payload")
            observed["live_hw_during_worker"] = (pdir / "hw_info.plist").read_bytes()
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout=json.dumps({
                    "ok": True,
                    "device_id": TEST_DEVICE_ID,
                    "certificate_pem": VALID_CERT_PEM,
                    "private_key_pem": VALID_KEY_PEM,
                    "push_token_hex": new_token.hex(),
                }) + "\n",
                stderr="",
            )

        with mock.patch.object(server.subprocess, "run", side_effect=fake_run):
            status, data = post_provision(self.port, TEST_PROFILE_KEY, dict(BASE_REQ, force_renew=True))

        self.assertEqual(status, 200)
        self.assertEqual(data["device_id"], TEST_DEVICE_ID)
        self.assertEqual(data["push_token_hex"], new_token.hex())
        self.assertIs(observed["payload"]["force_renew"], True)
        self.assertEqual(observed["staging_dir"].parent, self.data_dir)
        self.assertTrue(observed["staging_dir"].name.startswith(f".renew-{TEST_PROFILE_KEY}-"))
        self.assertEqual(observed["staging_mode"], 0o700)
        self.assertEqual(observed["copied_hw"], old_hw)
        self.assertEqual(observed["copied_state"], state_bytes)
        self.assertEqual(observed["live_hw_during_worker"], old_hw)
        # Live profile directory now reflects atomically published files.
        self.assertEqual((pdir / "hw_info.plist").read_bytes(), new_hw)
        self.assertEqual((pdir / "aux" / "meta.bin").read_bytes(), b"aux-payload")
        # Unchanged files retain original content and inode.
        self.assertEqual((pdir / "anisette_test" / "state.plist").read_bytes(), state_bytes)
        self.assertEqual((pdir / "anisette_test" / "state.plist").stat().st_ino, orig_state_inode)
        # No staging or temp files remain.
        self._assert_no_staging_leftovers()
        self.assertEqual([p.name for p in pdir.iterdir() if p.name.endswith(".tmp")], [])

    def test_force_renew_succeeds_when_profile_dir_did_not_exist(self):
        new_token = b"\x33" * 32
        new_hw = make_hw_plist_bytes(token=new_token, cert_der=b"NEW_CERT", priv_der=b"NEW_PRIV")

        def fake_run(cmd, *, input, capture_output, text, encoding, env, timeout):
            payload = json.loads(input)
            staging_dir = pathlib.Path(payload["profile"])
            self.assertNotEqual(staging_dir, self.data_dir / TEST_PROFILE_KEY)
            self.assertFalse((self.data_dir / TEST_PROFILE_KEY).exists())
            (staging_dir / "hw_info.plist").write_bytes(new_hw)
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout=json.dumps({
                    "ok": True,
                    "device_id": TEST_DEVICE_ID,
                    "certificate_pem": VALID_CERT_PEM,
                    "private_key_pem": VALID_KEY_PEM,
                    "push_token_hex": new_token.hex(),
                }) + "\n",
                stderr="",
            )

        with mock.patch.object(server.subprocess, "run", side_effect=fake_run):
            status, data = post_provision(self.port, TEST_PROFILE_KEY, dict(BASE_REQ, force_renew=True))
        self.assertEqual(status, 200)
        self.assertEqual(data["push_token_hex"], new_token.hex())
        self.assertEqual((self.data_dir / TEST_PROFILE_KEY / "hw_info.plist").read_bytes(), new_hw)
        self._assert_no_staging_leftovers()

    def test_force_renew_sigkill_timeout_oversize_preserve_profile_and_report_unmutated(self):
        pdir, old_hw, state_bytes = self._seed_existing_profile()
        orig_stat = (pdir / "hw_info.plist").stat()

        cases = [
            (
                "sigkill",
                textwrap.dedent("""
                    import json, os, pathlib, signal, sys
                    req = json.loads(sys.stdin.read())
                    (pathlib.Path(req["profile"]) / "hw_info.plist").write_bytes(b"CORRUPTED_BEFORE_SIGKILL")
                    os.kill(os.getpid(), signal.SIGKILL)
                """),
                502,
                {},
            ),
            (
                "timeout",
                textwrap.dedent("""
                    import json, pathlib, sys, time
                    req = json.loads(sys.stdin.read())
                    (pathlib.Path(req["profile"]) / "hw_info.plist").write_bytes(b"CORRUPTED_BEFORE_TIMEOUT")
                    time.sleep(5)
                """),
                504,
                {"PROVISION_TIMEOUT_SECONDS": 0.3},
            ),
            (
                "stdout_oversize",
                textwrap.dedent("""
                    import json, pathlib, sys
                    req = json.loads(sys.stdin.read())
                    (pathlib.Path(req["profile"]) / "hw_info.plist").write_bytes(b"CORRUPTED_BEFORE_OVERSIZE")
                    sys.stdout.write("A" * 4096)
                    sys.stdout.flush()
                """),
                502,
                {"MAX_SUBPROCESS_STDOUT_BYTES": 256},
            ),
            (
                "corrupted_json_rc0",
                textwrap.dedent("""
                    import json, pathlib, sys
                    req = json.loads(sys.stdin.read())
                    (pathlib.Path(req["profile"]) / "hw_info.plist").write_bytes(b"CORRUPTED_BEFORE_BAD_JSON")
                    print("{not-valid-json")
                """),
                502,
                {},
            ),
            (
                "expiry_not_extended_rc1",
                textwrap.dedent("""
                    import json, pathlib, sys
                    req = json.loads(sys.stdin.read())
                    (pathlib.Path(req["profile"]) / "hw_info.plist").write_bytes(b"STALE_CERT_WRITTEN")
                    print(json.dumps({"ok": False, "error": "RuntimeError: renewed APS certificate did not extend expiry"}))
                    raise SystemExit(1)
                """),
                502,
                {},
            ),
            (
                "redacted_secret_error_rc1",
                textwrap.dedent("""
                    import json, sys
                    sys.stdin.read()
                    print(json.dumps({"ok": False, "error": "RuntimeError: proxy http://u:supersecret@127.0.0.1:8080 failed"}))
                    raise SystemExit(1)
                """),
                502,
                {},
            ),
        ]

        for name, script_body, expected_status, server_overrides in cases:
            with self.subTest(case=name):
                fake_app_dir = pathlib.Path(self.tmp.name) / f"app_{name}"
                fake_app_dir.mkdir(exist_ok=True)
                (fake_app_dir / "worker_provision.py").write_text(script_body, encoding="utf-8")

                patches = [mock.patch.object(server, "APP_DIR", fake_app_dir)]
                for attr, val in server_overrides.items():
                    patches.append(mock.patch.object(server, attr, val))
                for p in patches:
                    p.start()
                try:
                    status, data = post_provision(self.port, TEST_PROFILE_KEY, dict(BASE_REQ, force_renew=True))
                finally:
                    for p in reversed(patches):
                        p.stop()

                self.assertEqual(status, expected_status, f"case={name} resp={data}")
                self.assertIs(data.get("profile_mutated"), False, f"case={name} resp={data}")
                if name == "expiry_not_extended_rc1":
                    self.assertIn("renewed APS certificate did not extend expiry", data["error"])
                if name == "redacted_secret_error_rc1":
                    self.assertNotIn("supersecret", data["error"])
                    self.assertIn("://<redacted>@", data["error"])

                # Verify live profile directory is byte-for-byte, inode, and mtime untouched.
                self.assertEqual((pdir / "hw_info.plist").read_bytes(), old_hw)
                self.assertEqual((pdir / "anisette_test" / "state.plist").read_bytes(), state_bytes)
                cur_stat = (pdir / "hw_info.plist").stat()
                self.assertEqual(cur_stat.st_ino, orig_stat.st_ino)
                self.assertEqual(cur_stat.st_mtime_ns, orig_stat.st_mtime_ns)
                self._assert_no_staging_leftovers()

    def test_force_renew_validation_mismatch_proxy_required_busy_and_fsync_failure(self):
        pdir, old_hw, _ = self._seed_existing_profile()

        # 1) require_proxy failure -> 400 SIDECAR_PROXY_REQUIRED + profile_mutated: false
        status, data = post_provision(
            self.port,
            TEST_PROFILE_KEY,
            dict(BASE_REQ, force_renew=True, require_proxy=True),
        )
        self.assertEqual(status, 400)
        self.assertEqual(data["error"], "SIDECAR_PROXY_REQUIRED")
        self.assertIs(data.get("profile_mutated"), False)

        # 2) Pool busy -> 503 + profile_mutated: false
        busy_sem = threading.BoundedSemaphore(1)
        busy_sem.acquire()
        with mock.patch.object(self.mgr, "_provision_sem", busy_sem), \
                mock.patch.object(server, "QUEUE_TIMEOUT_SECONDS", 0.1):
            status, data = post_provision(self.port, TEST_PROFILE_KEY, dict(BASE_REQ, force_renew=True))
        self.assertEqual(status, 503)
        self.assertIs(data.get("profile_mutated"), False)

        # 3) Worker returns rc=0 with mismatched push token vs staging hw_info.plist -> 502 + profile_mutated: false
        def mismatched_token_run(cmd, *, input, capture_output, text, encoding, env, timeout):
            payload = json.loads(input)
            staging_dir = pathlib.Path(payload["profile"])
            (staging_dir / "hw_info.plist").write_bytes(
                make_hw_plist_bytes(token=b"\x44" * 32, cert_der=b"C", priv_der=b"P")
            )
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout=json.dumps({
                    "ok": True,
                    "device_id": TEST_DEVICE_ID,
                    "certificate_pem": VALID_CERT_PEM,
                    "private_key_pem": VALID_KEY_PEM,
                    "push_token_hex": (b"\x55" * 32).hex(),
                }) + "\n",
                stderr="",
            )

        with mock.patch.object(server.subprocess, "run", side_effect=mismatched_token_run):
            status, data = post_provision(self.port, TEST_PROFILE_KEY, dict(BASE_REQ, force_renew=True))
        self.assertEqual(status, 502)
        self.assertIs(data.get("profile_mutated"), False)
        self.assertEqual((pdir / "hw_info.plist").read_bytes(), old_hw)
        self._assert_no_staging_leftovers()

        # 4) Failure during temp file fsync before any os.replace -> profile untouched, temp cleaned, profile_mutated: false
        new_token = b"\x66" * 32
        new_hw = make_hw_plist_bytes(token=new_token, cert_der=b"NC", priv_der=b"NP")

        def ok_run(cmd, *, input, capture_output, text, encoding, env, timeout):
            payload = json.loads(input)
            (pathlib.Path(payload["profile"]) / "hw_info.plist").write_bytes(new_hw)
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout=json.dumps({
                    "ok": True,
                    "device_id": TEST_DEVICE_ID,
                    "certificate_pem": VALID_CERT_PEM,
                    "private_key_pem": VALID_KEY_PEM,
                    "push_token_hex": new_token.hex(),
                }) + "\n",
                stderr="",
            )

        with mock.patch.object(server.subprocess, "run", side_effect=ok_run), \
                mock.patch.object(server.os, "fsync", side_effect=OSError(errno.ENOSPC, "no space")):
            status, data = post_provision(self.port, TEST_PROFILE_KEY, dict(BASE_REQ, force_renew=True))
        self.assertEqual(status, 502)
        self.assertIs(data.get("profile_mutated"), False)
        self.assertEqual((pdir / "hw_info.plist").read_bytes(), old_hw)
        self.assertEqual([p.name for p in pdir.iterdir() if p.name.endswith(".tmp")], [])
        self._assert_no_staging_leftovers()

        # 5a) Partial multi-file os.replace failure -> rolls back previously replaced files and reports profile_mutated: false
        (pdir / "aux.bin").write_bytes(b"aux-original")

        def two_file_run(cmd, *, input, capture_output, text, encoding, env, timeout):
            payload = json.loads(input)
            sdir = pathlib.Path(payload["profile"])
            (sdir / "aux.bin").write_bytes(b"aux-updated")
            (sdir / "hw_info.plist").write_bytes(new_hw)
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout=json.dumps({
                    "ok": True,
                    "device_id": TEST_DEVICE_ID,
                    "certificate_pem": VALID_CERT_PEM,
                    "private_key_pem": VALID_KEY_PEM,
                    "push_token_hex": new_token.hex(),
                }) + "\n",
                stderr="",
            )

        real_replace = os.replace

        def fail_hw_replace(src, dst):
            if pathlib.Path(dst) == (pdir / "hw_info.plist"):
                raise OSError(errno.EIO, "io error on second replace")
            return real_replace(src, dst)

        with mock.patch.object(server.subprocess, "run", side_effect=two_file_run), \
                mock.patch.object(server.os, "replace", side_effect=fail_hw_replace):
            status, data = post_provision(self.port, TEST_PROFILE_KEY, dict(BASE_REQ, force_renew=True))
        self.assertEqual(status, 502)
        self.assertIs(data.get("profile_mutated"), False)
        self.assertEqual((pdir / "aux.bin").read_bytes(), b"aux-original")
        self.assertEqual((pdir / "hw_info.plist").read_bytes(), old_hw)
        self.assertEqual([p.name for p in pdir.iterdir() if p.name.endswith((".tmp", ".bak"))], [])
        self.assertEqual([p.name for p in self.data_dir.iterdir() if p.name.startswith(".tx-")], [])
        self._assert_no_staging_leftovers()

        # 5b) fsync_directory failure on live profile_dir -> rolls back ALL replaced files and reports profile_mutated: false
        real_fsync_dir = server.fsync_directory
        fsync_pdir_calls = {"n": 0}

        def fail_first_live_fsync_dir(path):
            if pathlib.Path(path) == pdir:
                fsync_pdir_calls["n"] += 1
                if fsync_pdir_calls["n"] == 1:
                    raise OSError(errno.EIO, "fsync dir failed")
            return real_fsync_dir(path)

        with mock.patch.object(server.subprocess, "run", side_effect=two_file_run), \
                mock.patch.object(server, "fsync_directory", side_effect=fail_first_live_fsync_dir):
            status, data = post_provision(self.port, TEST_PROFILE_KEY, dict(BASE_REQ, force_renew=True))
        self.assertEqual(status, 502)
        self.assertIs(data.get("profile_mutated"), False)
        self.assertEqual((pdir / "aux.bin").read_bytes(), b"aux-original")
        self.assertEqual((pdir / "hw_info.plist").read_bytes(), old_hw)
        self.assertEqual([p.name for p in pdir.iterdir() if p.name.endswith((".tmp", ".bak"))], [])
        self.assertEqual([p.name for p in self.data_dir.iterdir() if p.name.startswith(".tx-")], [])
        self._assert_no_staging_leftovers()

        # 5c) Rollback itself fails -> keeps profile_mutated: true, preserves WAL backups on disk, and startup recovery restores original bytes cleanly
        def fail_hw_and_rollback_replace(src, dst):
            dst_path = pathlib.Path(dst)
            if dst_path == (pdir / "hw_info.plist"):
                raise OSError(errno.EIO, "io error on publish")
            if dst_path == (pdir / "aux.bin") and (pdir / "aux.bin").read_bytes() == b"aux-updated":
                raise OSError(errno.EIO, "io error on rollback")
            return real_replace(src, dst)

        with mock.patch.object(server.subprocess, "run", side_effect=two_file_run), \
                mock.patch.object(server.os, "replace", side_effect=fail_hw_and_rollback_replace):
            status, data = post_provision(self.port, TEST_PROFILE_KEY, dict(BASE_REQ, force_renew=True))
        self.assertEqual(status, 502)
        self.assertIs(data.get("profile_mutated"), True)
        # Live dir still has mutated aux.bin and zero .bak pollution; WAL tx_dir remains durable outside profile_dir.
        self.assertEqual((pdir / "aux.bin").read_bytes(), b"aux-updated")
        self.assertEqual([p.name for p in pdir.iterdir() if p.name.endswith((".tmp", ".bak"))], [])
        tx_dirs = [p for p in self.data_dir.iterdir() if p.name.startswith(f".tx-{TEST_PROFILE_KEY}-")]
        self.assertEqual(len(tx_dirs), 1)
        self.assertTrue((tx_dirs[0] / "manifest.json").exists())
        # Simulated restart recovery replays durable WAL and restores original bytes cleanly.
        server._recover_interrupted_backups(self.data_dir)
        self.assertEqual((pdir / "aux.bin").read_bytes(), b"aux-original")
        self.assertEqual((pdir / "hw_info.plist").read_bytes(), old_hw)
        self.assertEqual([p.name for p in self.data_dir.iterdir() if p.name.startswith(".tx-")], [])
        self._assert_no_staging_leftovers()

    def test_normal_provision_failure_omits_profile_mutated_field(self):
        proc = subprocess.CompletedProcess([], 1, stdout='{"ok": false, "error": "boom"}\n', stderr="")
        with mock.patch.object(server.subprocess, "run", return_value=proc):
            status, data = post_provision(self.port, TEST_PROFILE_KEY, dict(BASE_REQ))
        self.assertEqual(status, 502)
        self.assertNotIn("profile_mutated", data)

    def test_recover_interrupted_backups_cleans_renew_staging_dirs(self):
        stale = self.data_dir / f".renew-{TEST_PROFILE_KEY}-stale"
        stale.mkdir(mode=0o700)
        (stale / "hw_info.plist").write_bytes(b"stale")
        live = self.data_dir / TEST_PROFILE_KEY
        live.mkdir(mode=0o700)
        (live / "hw_info.plist").write_bytes(b"live")
        # Legitimate hidden .tmp file inside a profile must NEVER be deleted by startup recovery.
        (live / ".custom.tmp").write_bytes(b"keep-legit-hidden-tmp")

        # Simulate mid-publish SIGKILL WAL transaction (aux.bin replaced, new_dir/extra.bin created, hw_info.plist not yet replaced).
        (live / "aux.bin").write_bytes(b"new-mutated")
        (live / "new_dir").mkdir(mode=0o700)
        (live / "new_dir" / "extra.bin").write_bytes(b"added-in-crash")
        tx = self.data_dir / f".tx-{TEST_PROFILE_KEY}-crashed"
        tx.mkdir(mode=0o700)
        (tx / "bak-0").write_bytes(b"old-original-aux")
        (tx / "bak-1").write_bytes(b"live")
        (tx / "manifest.json").write_text(
            json.dumps({
                "profile_key": TEST_PROFILE_KEY,
                "created_dirs": ["new_dir"],
                "entries": [
                    {"rel": "aux.bin", "had_old": True, "bak": "bak-0"},
                    {"rel": "new_dir/extra.bin", "had_old": False, "bak": None},
                    {"rel": "hw_info.plist", "had_old": True, "bak": "bak-1"},
                ],
            }),
            encoding="utf-8",
        )
        # Also create an already-committed tx dir (no manifest.json) that should simply be removed without reverting.
        committed_tx = self.data_dir / f".tx-{TEST_PROFILE_KEY}-committed"
        committed_tx.mkdir(mode=0o700)
        (committed_tx / "bak-0").write_bytes(b"stale-committed-bak")

        quarantined = server._recover_interrupted_backups(self.data_dir)
        self.assertEqual(quarantined, set())
        self.assertFalse(stale.exists())
        self.assertFalse(tx.exists())
        self.assertFalse(committed_tx.exists())
        self.assertTrue((live / ".custom.tmp").exists())
        self.assertEqual((live / ".custom.tmp").read_bytes(), b"keep-legit-hidden-tmp")
        self.assertFalse((live / "new_dir").exists())
        self.assertEqual((live / "aux.bin").read_bytes(), b"old-original-aux")
        self.assertEqual((live / "hw_info.plist").read_bytes(), b"live")

    def test_commit_point_fsync_failure_preserves_wal_and_quarantines_profile(self):
        pdir, _old_hw, _ = self._seed_existing_profile()
        (pdir / "aux.bin").write_bytes(b"aux-original")
        new_token = b"\x71" * 32
        new_hw = make_hw_plist_bytes(token=new_token, cert_der=b"NC", priv_der=b"NP")

        def two_file_run(cmd, *, input, capture_output, text, encoding, env, timeout):
            payload = json.loads(input)
            sdir = pathlib.Path(payload["profile"])
            (sdir / "aux.bin").write_bytes(b"aux-updated")
            (sdir / "hw_info.plist").write_bytes(new_hw)
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout=json.dumps({
                    "ok": True,
                    "device_id": TEST_DEVICE_ID,
                    "certificate_pem": VALID_CERT_PEM,
                    "private_key_pem": VALID_KEY_PEM,
                    "push_token_hex": new_token.hex(),
                }) + "\n",
                stderr="",
            )

        real_fsync_dir = server.fsync_directory
        fail_tx_commit_fsync = {"fail": True}

        def maybe_fail_commit_fsync(path):
            p = pathlib.Path(path)
            if fail_tx_commit_fsync["fail"] and p.name.startswith(f".tx-{TEST_PROFILE_KEY}-") and not (p / "manifest.json").exists():
                raise OSError(errno.EIO, "commit point fsync failed")
            return real_fsync_dir(path)

        with mock.patch.object(server.subprocess, "run", side_effect=two_file_run), \
                mock.patch.object(server, "fsync_directory", side_effect=maybe_fail_commit_fsync):
            status, data = post_provision(self.port, TEST_PROFILE_KEY, dict(BASE_REQ, force_renew=True))
            self.assertEqual(status, 502)
            self.assertIs(data.get("profile_mutated"), True)

            # tx_dir and bak-* MUST remain intact because commit-point fsync_directory(tx_dir) failed!
            tx_dirs = [p for p in self.data_dir.iterdir() if p.name.startswith(f".tx-{TEST_PROFILE_KEY}-")]
            self.assertEqual(len(tx_dirs), 1)
            self.assertFalse((tx_dirs[0] / "manifest.json").exists())
            self.assertTrue(any(p.name.startswith("bak-") for p in tx_dirs[0].iterdir()))
            self.assertIn(TEST_PROFILE_KEY, self.mgr._quarantined_profiles)
            self.assertEqual(self.mgr.diagnostics()["quarantined_profiles_count"], 1)

            # While commit-point fsync still fails, EVERY profile endpoint must reject access without deleting WAL.
            with self.assertRaises(RuntimeError):
                self.mgr.export_snapshot(TEST_PROFILE_KEY)
            with self.assertRaises(RuntimeError):
                self.mgr.delete_profile(TEST_PROFILE_KEY)
            with self.assertRaises(RuntimeError):
                self.mgr.restore_snapshot(TEST_PROFILE_KEY, {"archive_tgz_b64": base64.b64encode(b"x").decode("ascii")})
            with self.assertRaises(RuntimeError):
                self.mgr.adi_op(TEST_PROFILE_KEY, "otp", dict(BASE_REQ))
            status2, data2 = post_provision(self.port, TEST_PROFILE_KEY, dict(BASE_REQ, force_renew=True))
            self.assertEqual(status2, 502)
            self.assertIs(data2.get("profile_mutated"), False)
            self.assertTrue(tx_dirs[0].exists())

        # Once disk fsync recovers, next locked operation replays commit-point fsync, cleans tx_dir, and clears quarantine.
        fail_tx_commit_fsync["fail"] = False
        snap = self.mgr.export_snapshot(TEST_PROFILE_KEY)
        self.assertEqual(snap["profile_key"], TEST_PROFILE_KEY)
        self.assertNotIn(TEST_PROFILE_KEY, self.mgr._quarantined_profiles)
        self.assertEqual([p for p in self.data_dir.iterdir() if p.name.startswith(".tx-")], [])
        self.assertEqual((pdir / "aux.bin").read_bytes(), b"aux-updated")
        self.assertEqual((pdir / "hw_info.plist").read_bytes(), new_hw)

    def test_startup_failed_wal_recovery_quarantines_profile_until_recovered(self):
        pdir, old_hw, _ = self._seed_existing_profile()
        (pdir / "aux.bin").write_bytes(b"corrupted-mid-crash")
        tx = self.data_dir / f".tx-{TEST_PROFILE_KEY}-broken"
        tx.mkdir(mode=0o700)
        (tx / "manifest.json").write_text("{corrupt-json", encoding="utf-8")

        mgr2 = server.SidecarManager(data_dir=self.data_dir, max_adi_workers=1, max_provision_concurrency=1)
        self.addCleanup(mgr2.close_all)
        self.assertIn(TEST_PROFILE_KEY, mgr2._quarantined_profiles)

        # Every profile operation must refuse to proceed while broken WAL remains unrecovered.
        with self.assertRaises(RuntimeError):
            mgr2.provision_aps(TEST_PROFILE_KEY, dict(BASE_REQ, force_renew=True))
        with self.assertRaises(RuntimeError):
            mgr2.export_snapshot(TEST_PROFILE_KEY)
        with self.assertRaises(RuntimeError):
            mgr2.restore_snapshot(TEST_PROFILE_KEY, {"archive_tgz_b64": base64.b64encode(b"x").decode("ascii")})
        with self.assertRaises(RuntimeError):
            mgr2.delete_profile(TEST_PROFILE_KEY)
        with self.assertRaises(RuntimeError):
            mgr2.adi_op(TEST_PROFILE_KEY, "otp", dict(BASE_REQ))
        self.assertTrue(pdir.exists())
        self.assertTrue(tx.exists())

        # Once WAL manifest + backup is repaired, locked recovery restores original bytes and lifts quarantine.
        (tx / "bak-0").write_bytes(b"original-aux")
        (tx / "manifest.json").write_text(
            json.dumps({
                "profile_key": TEST_PROFILE_KEY,
                "created_dirs": [],
                "entries": [{"rel": "aux.bin", "had_old": True, "bak": "bak-0"}],
            }),
            encoding="utf-8",
        )
        snap = mgr2.export_snapshot(TEST_PROFILE_KEY)
        self.assertEqual(snap["profile_key"], TEST_PROFILE_KEY)
        self.assertNotIn(TEST_PROFILE_KEY, mgr2._quarantined_profiles)
        self.assertFalse(tx.exists())
        self.assertEqual((pdir / "aux.bin").read_bytes(), b"original-aux")
        self.assertEqual((pdir / "hw_info.plist").read_bytes(), old_hw)

    def test_wal_rollback_unconditionally_fsyncs_parent_dir_on_retry_even_after_unlink(self):
        pdir, _old_hw, _ = self._seed_existing_profile()
        sub = pdir / "sub"
        sub.mkdir(mode=0o700)
        (sub / "new.bin").write_bytes(b"new-file-from-crash")
        tx = self.data_dir / f".tx-{TEST_PROFILE_KEY}-added"
        tx.mkdir(mode=0o700)
        (tx / "manifest.json").write_text(
            json.dumps({
                "profile_key": TEST_PROFILE_KEY,
                "created_dirs": ["sub"],
                "entries": [{"rel": "sub/new.bin", "had_old": False, "bak": None}],
            }),
            encoding="utf-8",
        )

        real_fsync_dir = server.fsync_directory
        synced_paths: list[pathlib.Path] = []
        fail_pdir = {"fail": True}

        def spy_fsync(path):
            p = pathlib.Path(path).resolve()
            synced_paths.append(p)
            if fail_pdir["fail"] and p == pdir.resolve():
                raise OSError(errno.EIO, "parent dir fsync failed")
            return real_fsync_dir(path)

        # Attempt 1: unlink + rmdir succeed, then parent fsync fails -> WAL stays durable.
        with mock.patch.object(server, "fsync_directory", side_effect=spy_fsync):
            ok1, key1 = server._recover_publish_transaction(self.data_dir, tx)
        self.assertFalse(ok1)
        self.assertEqual(key1, TEST_PROFILE_KEY)
        self.assertFalse((sub / "new.bin").exists())
        self.assertFalse(sub.exists())
        self.assertTrue(tx.exists())

        # Attempt 2: file & subdir are ALREADY gone, yet pdir MUST still be fsynced and fail while disk errors persist.
        synced_paths.clear()
        with mock.patch.object(server, "fsync_directory", side_effect=spy_fsync):
            ok2, key2 = server._recover_publish_transaction(self.data_dir, tx)
        self.assertFalse(ok2)
        self.assertEqual(key2, TEST_PROFILE_KEY)
        self.assertIn(pdir.resolve(), synced_paths)
        self.assertTrue(tx.exists())

        # Attempt 3: once fsync succeeds, parent dir is synced and WAL is removed cleanly.
        synced_paths.clear()
        fail_pdir["fail"] = False
        with mock.patch.object(server, "fsync_directory", side_effect=spy_fsync):
            ok3, key3 = server._recover_publish_transaction(self.data_dir, tx)
        self.assertTrue(ok3)
        self.assertEqual(key3, TEST_PROFILE_KEY)
        self.assertIn(pdir.resolve(), synced_paths)
        self.assertFalse(tx.exists())

    def test_backup_recovery_fsyncs_before_rmtree_and_quarantines_on_fsync_failure(self):
        pdir, old_hw, _ = self._seed_existing_profile()

        # Case A: Both profile_dir and .backup-<key>-1 exist (post-rename fsync crash).
        # If fsync_directory(profile_dir) fails, backup MUST NOT be deleted and profile stays quarantined.
        bdir1 = self.data_dir / f".backup-{TEST_PROFILE_KEY}-1"
        bdir1.mkdir(mode=0o700)
        (bdir1 / "hw_info.plist").write_bytes(b"backup-evidence-1")

        real_fsync_dir = server.fsync_directory
        real_rmtree = server.shutil.rmtree
        events: list[str] = []
        fail_pdir = {"fail": True}

        def tracked_fsync(path):
            p = pathlib.Path(path).resolve()
            if p == pdir.resolve():
                events.append("fsync:profile")
                if fail_pdir["fail"]:
                    raise OSError(errno.EIO, "profile fsync failed")
            elif p == self.data_dir.resolve():
                events.append("fsync:data")
            return real_fsync_dir(path)

        def tracked_rmtree(path, *args, **kwargs):
            if pathlib.Path(path).resolve() == bdir1.resolve():
                events.append("rmtree:backup")
            return real_rmtree(path, *args, **kwargs)

        with mock.patch.object(server, "fsync_directory", side_effect=tracked_fsync), \
                mock.patch.object(server.shutil, "rmtree", side_effect=tracked_rmtree):
            mgr_a = server.SidecarManager(data_dir=self.data_dir, max_adi_workers=1, max_provision_concurrency=1)
            self.addCleanup(mgr_a.close_all)
            self.assertIn(TEST_PROFILE_KEY, mgr_a._quarantined_profiles)
            self.assertTrue(bdir1.exists())
            with self.assertRaises(RuntimeError):
                mgr_a.export_snapshot(TEST_PROFILE_KEY)
            self.assertTrue(bdir1.exists())

            # Once fsync recovers, profile_dir & data_dir MUST be fsynced BEFORE rmtree(backup).
            events.clear()
            fail_pdir["fail"] = False
            snap = mgr_a.export_snapshot(TEST_PROFILE_KEY)
            self.assertEqual(snap["profile_key"], TEST_PROFILE_KEY)
            self.assertNotIn(TEST_PROFILE_KEY, mgr_a._quarantined_profiles)
            self.assertFalse(bdir1.exists())
            self.assertIn("rmtree:backup", events)
            rm_idx = events.index("rmtree:backup")
            self.assertIn("fsync:profile", events[:rm_idx])
            self.assertIn("fsync:data", events[:rm_idx])

        # Case B: Only .backup-<key>-2 exists (profile_dir missing); rename succeeds then fsync_directory(profile_dir) fails.
        # Profile must remain quarantined on subsequent access until fsync_directory(profile_dir) succeeds!
        real_rmtree(pdir)
        bdir2 = self.data_dir / f".backup-{TEST_PROFILE_KEY}-2"
        bdir2.mkdir(mode=0o700)
        (bdir2 / "hw_info.plist").write_bytes(old_hw)
        fail_pdir["fail"] = True
        with mock.patch.object(server, "fsync_directory", side_effect=tracked_fsync):
            mgr_b = server.SidecarManager(data_dir=self.data_dir, max_adi_workers=1, max_provision_concurrency=1)
            self.addCleanup(mgr_b.close_all)
            self.assertTrue(pdir.exists())
            self.assertFalse(bdir2.exists())
            self.assertIn(TEST_PROFILE_KEY, mgr_b._quarantined_profiles)
            with self.assertRaises(RuntimeError):
                mgr_b.export_snapshot(TEST_PROFILE_KEY)
            self.assertIn(TEST_PROFILE_KEY, mgr_b._quarantined_profiles)

            fail_pdir["fail"] = False
            snap2 = mgr_b.export_snapshot(TEST_PROFILE_KEY)
            self.assertEqual(snap2["profile_key"], TEST_PROFILE_KEY)
            self.assertNotIn(TEST_PROFILE_KEY, mgr_b._quarantined_profiles)
            self.assertEqual((pdir / "hw_info.plist").read_bytes(), old_hw)

        # Case C: profile_dir absent after WAL cleanup, and data_dir fsync fails -> must stay quarantined
        # until unconditional fsync_directory(data_dir) succeeds (and must NOT deadlock on missing profile_dir).
        real_rmtree(pdir)
        tx_absent = self.data_dir / f".tx-{TEST_PROFILE_KEY}-absent"
        tx_absent.mkdir(mode=0o700)
        fail_data = {"fail": True}

        def fail_data_fsync(path):
            p = pathlib.Path(path).resolve()
            if fail_data["fail"] and p == self.data_dir.resolve():
                raise OSError(errno.EIO, "data_dir fsync failed")
            return real_fsync_dir(path)

        with mock.patch.object(server, "fsync_directory", side_effect=fail_data_fsync):
            mgr_c = server.SidecarManager(data_dir=self.data_dir, max_adi_workers=1, max_provision_concurrency=1)
            self.addCleanup(mgr_c.close_all)
            self.assertIn(TEST_PROFILE_KEY, mgr_c._quarantined_profiles)
            with self.assertRaises(RuntimeError):
                mgr_c.delete_profile(TEST_PROFILE_KEY)
            self.assertIn(TEST_PROFILE_KEY, mgr_c._quarantined_profiles)

            fail_data["fail"] = False
            # Once data_dir fsync succeeds, quarantine lifts cleanly even though profile_dir does not exist.
            self.assertFalse(mgr_c.delete_profile(TEST_PROFILE_KEY))
            self.assertNotIn(TEST_PROFILE_KEY, mgr_c._quarantined_profiles)

    def test_first_time_provision_and_restore_fsync_failure_quarantines_profile(self):
        real_fsync_dir = server.fsync_directory
        pdir = self.data_dir / TEST_PROFILE_KEY
        if pdir.exists():
            shutil.rmtree(pdir)

        # Case 1: First-time force_renew (no prior profile_dir); os.rename succeeds then fsync_directory(data_dir) fails.
        new_token = b"\x55" * 32
        new_hw = make_hw_plist_bytes(token=new_token, cert_der=b"FC", priv_der=b"FK")

        def first_provision_run(cmd, *, input, capture_output, text, encoding, env, timeout):
            payload = json.loads(input)
            sdir = pathlib.Path(payload["profile"])
            (sdir / "hw_info.plist").write_bytes(new_hw)
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout=json.dumps({
                    "ok": True,
                    "device_id": TEST_DEVICE_ID,
                    "certificate_pem": VALID_CERT_PEM,
                    "private_key_pem": VALID_KEY_PEM,
                    "push_token_hex": new_token.hex(),
                }) + "\n",
                stderr="",
            )

        fail_data_fsync = {"fail": True}

        def maybe_fail_data_fsync(path):
            p = pathlib.Path(path).resolve()
            if fail_data_fsync["fail"] and p == self.data_dir.resolve():
                raise OSError(errno.EIO, "first-time parent dir fsync failed")
            return real_fsync_dir(path)

        with mock.patch.object(server.subprocess, "run", side_effect=first_provision_run), \
                mock.patch.object(server, "fsync_directory", side_effect=maybe_fail_data_fsync):
            status, data = post_provision(self.port, TEST_PROFILE_KEY, dict(BASE_REQ, force_renew=True))
            self.assertEqual(status, 502)
            self.assertIs(data.get("profile_mutated"), True)
            self.assertTrue(pdir.exists())
            self.assertIn(TEST_PROFILE_KEY, self.mgr._quarantined_profiles)
            # Even with zero .tx-/.backup- dirs on disk, subsequent calls MUST be rejected while quarantined.
            with self.assertRaises(RuntimeError):
                self.mgr.export_snapshot(TEST_PROFILE_KEY)
            self.assertIn(TEST_PROFILE_KEY, self.mgr._quarantined_profiles)

        # Once fsync recovers, export_snapshot durably fsyncs profile_dir & data_dir and lifts quarantine.
        fail_data_fsync["fail"] = False
        snap = self.mgr.export_snapshot(TEST_PROFILE_KEY)
        self.assertEqual(snap["profile_key"], TEST_PROFILE_KEY)
        self.assertNotIn(TEST_PROFILE_KEY, self.mgr._quarantined_profiles)

        # Case 2: First-time restore_snapshot (no prior profile_dir); os.rename succeeds then fsync_directory(data_dir) fails.
        self.mgr.delete_profile(TEST_PROFILE_KEY)
        self.assertFalse(pdir.exists())
        fail_data_fsync["fail"] = True
        with mock.patch.object(server, "fsync_directory", side_effect=maybe_fail_data_fsync):
            with self.assertRaises(OSError):
                self.mgr.restore_snapshot(
                    TEST_PROFILE_KEY,
                    {"archive_tgz_b64": snap["archive_tgz_b64"], "sha256": snap["sha256"]},
                )
            self.assertTrue(pdir.exists())
            self.assertIn(TEST_PROFILE_KEY, self.mgr._quarantined_profiles)
            with self.assertRaises(RuntimeError):
                self.mgr.export_snapshot(TEST_PROFILE_KEY)

        fail_data_fsync["fail"] = False
        snap2 = self.mgr.export_snapshot(TEST_PROFILE_KEY)
        self.assertEqual(snap2["profile_key"], TEST_PROFILE_KEY)
        self.assertNotIn(TEST_PROFILE_KEY, self.mgr._quarantined_profiles)
        self.assertEqual((pdir / "hw_info.plist").read_bytes(), new_hw)


class ForceRenewWorkerProvisionTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.profile_dir = pathlib.Path(self.tmp.name) / "staged_profile"
        self.profile_dir.mkdir(mode=0o700, parents=True)

    def _run_worker(
        self,
        *,
        req_extra: dict,
        old_hw: bytes | None,
        new_hw: bytes | None,
        cert_map: dict[bytes, object],
        key_map: dict[bytes, _FakePrivKey],
    ) -> tuple[dict, _FakeBridge]:
        hw_path = self.profile_dir / "hw_info.plist"
        if old_hw is not None:
            hw_path.write_bytes(old_hw)

        def on_call_201(_data: bytes) -> bytes:
            if new_hw is not None:
                hw_path.write_bytes(new_hw)
            return b"APSCONN12345\x00"

        fake_bridge = _FakeBridge(on_call_201=on_call_201)
        fake_crypto = _FakeCryptoModules(cert_map, key_map)
        req = dict(
            BASE_REQ,
            profile=str(self.profile_dir),
            library="/fake/lib.so",
            **req_extra,
        )
        with mock.patch.object(worker_provision, "Bridge", return_value=fake_bridge), \
                mock.patch.object(worker_provision, "activate_native_proxy_bridge"), \
                mock.patch.object(worker_provision, "x509", fake_crypto), \
                mock.patch.object(worker_provision, "serialization", fake_crypto):
            result = worker_provision.provision_request(req)
        return result, fake_bridge

    def test_force_renew_uses_empty_state_arg_and_extends_expiry_modern_and_legacy_crypto(self):
        t_old = datetime.datetime(2026, 6, 1, 0, 0, 0, tzinfo=datetime.timezone.utc)
        t_new = datetime.datetime(2027, 6, 1, 0, 0, 0, tzinfo=datetime.timezone.utc)
        new_token = b"\x77" * 32

        for mode in ("modern_utc", "legacy_naive"):
            with self.subTest(mode=mode):
                if mode == "modern_utc":
                    old_cert = _FakeModernCert(100, t_old, VALID_CERT_PEM.encode("ascii"))
                    new_cert = _FakeModernCert(200, t_new, VALID_CERT_PEM.encode("ascii"))
                else:
                    old_cert = _FakeLegacyCert(100, t_old.replace(tzinfo=None), VALID_CERT_PEM.encode("ascii"))
                    new_cert = _FakeLegacyCert(200, t_new.replace(tzinfo=None), VALID_CERT_PEM.encode("ascii"))

                old_hw = make_hw_plist_bytes(token=b"\x11" * 32, cert_der=b"OLD_CERT", priv_der=b"OLD_KEY")
                new_hw = make_hw_plist_bytes(token=new_token, cert_der=b"NEW_CERT", priv_der=b"NEW_KEY")
                cert_map = {b"OLD_CERT": old_cert, b"NEW_CERT": new_cert}
                key_map = {b"NEW_KEY": _FakePrivKey(200, VALID_KEY_PEM.encode("ascii"))}

                res, fb = self._run_worker(
                    req_extra={"force_renew": True},
                    old_hw=old_hw,
                    new_hw=new_hw,
                    cert_map=cert_map,
                    key_map=key_map,
                )
                self.assertTrue(res["ok"])
                self.assertEqual(res["push_token_hex"], new_token.hex())
                # Must never load APSState (sync op 19) during force_renew.
                sync_ops = [op for op, _ in fb.sync_calls]
                self.assertIn(166, sync_ops)
                self.assertIn(18, sync_ops)
                self.assertIn(17, sync_ops)
                self.assertNotIn(19, sync_ops)
                # Call 201 must receive state_arg == b"\x00".
                call_201 = [data for op, data, _ in fb.call_calls if op == 201]
                self.assertEqual(len(call_201), 1)
                expected_payload = (
                    b"CFG123456789"
                    + b"IDN123456789"
                    + b"\x00"
                    + bridge.encode_string(str(self.profile_dir.resolve()))
                )
                self.assertEqual(call_201[0], expected_payload)

    def test_normal_provision_reuses_aps_state_arg(self):
        t_old = datetime.datetime(2026, 6, 1, 0, 0, 0, tzinfo=datetime.timezone.utc)
        token = b"\x11" * 32
        same_hw = make_hw_plist_bytes(token=token, cert_der=b"OLD_CERT", priv_der=b"OLD_KEY")
        cert_map = {b"OLD_CERT": _FakeModernCert(100, t_old, VALID_CERT_PEM.encode("ascii"))}
        key_map = {b"OLD_KEY": _FakePrivKey(100, VALID_KEY_PEM.encode("ascii"))}

        res, fb = self._run_worker(
            req_extra={"force_renew": False},
            old_hw=same_hw,
            new_hw=same_hw,
            cert_map=cert_map,
            key_map=key_map,
        )
        self.assertTrue(res["ok"])
        self.assertIn(19, [op for op, _ in fb.sync_calls])
        call_201 = [data for op, data, _ in fb.call_calls if op == 201]
        expected_payload = (
            b"CFG123456789"
            + b"IDN123456789"
            + b"\x01APSSTATE1234"
            + bridge.encode_string(str(self.profile_dir.resolve()))
        )
        self.assertEqual(call_201[0], expected_payload)

    def test_force_renew_rejects_non_extended_expiry_equal_and_earlier(self):
        t_old = datetime.datetime(2026, 6, 1, 0, 0, 0, tzinfo=datetime.timezone.utc)
        t_earlier = datetime.datetime(2026, 5, 1, 0, 0, 0, tzinfo=datetime.timezone.utc)

        for label, old_cert, new_cert in (
            (
                "equal_modern",
                _FakeModernCert(100, t_old, VALID_CERT_PEM.encode("ascii")),
                _FakeModernCert(200, t_old, VALID_CERT_PEM.encode("ascii")),
            ),
            (
                "earlier_modern",
                _FakeModernCert(100, t_old, VALID_CERT_PEM.encode("ascii")),
                _FakeModernCert(200, t_earlier, VALID_CERT_PEM.encode("ascii")),
            ),
            (
                "equal_legacy",
                _FakeLegacyCert(100, t_old.replace(tzinfo=None), VALID_CERT_PEM.encode("ascii")),
                _FakeLegacyCert(200, t_old.replace(tzinfo=None), VALID_CERT_PEM.encode("ascii")),
            ),
        ):
            with self.subTest(case=label):
                old_hw = make_hw_plist_bytes(token=b"\x11" * 32, cert_der=b"OLD_CERT", priv_der=b"OLD_KEY")
                new_hw = make_hw_plist_bytes(token=b"\x22" * 32, cert_der=b"NEW_CERT", priv_der=b"NEW_KEY")
                with self.assertRaises(RuntimeError) as cm:
                    self._run_worker(
                        req_extra={"force_renew": True},
                        old_hw=old_hw,
                        new_hw=new_hw,
                        cert_map={b"OLD_CERT": old_cert, b"NEW_CERT": new_cert},
                        key_map={b"NEW_KEY": _FakePrivKey(200, VALID_KEY_PEM.encode("ascii"))},
                    )
                self.assertEqual(str(cm.exception), "renewed APS certificate did not extend expiry")

    def test_force_renew_still_enforces_hw_info_binding_validation(self):
        tampered_hw = make_hw_plist_bytes(
            token=b"\x11" * 32,
            cert_der=b"OLD_CERT",
            priv_der=b"OLD_KEY",
            serial="TAMPEREDSERIAL",
        )
        t_new = datetime.datetime(2027, 6, 1, 0, 0, 0, tzinfo=datetime.timezone.utc)
        called_201 = {"called": False}

        def fail_if_called(_data):
            called_201["called"] = True
            return b"APSCONN12345\x00"

        fake_bridge = _FakeBridge(on_call_201=fail_if_called)
        fake_crypto = _FakeCryptoModules(
            {b"OLD_CERT": _FakeModernCert(100, t_new, VALID_CERT_PEM.encode("ascii"))},
            {},
        )
        (self.profile_dir / "hw_info.plist").write_bytes(tampered_hw)
        req = dict(BASE_REQ, profile=str(self.profile_dir), library="/fake/lib.so", force_renew=True)

        with mock.patch.object(worker_provision, "Bridge", return_value=fake_bridge), \
                mock.patch.object(worker_provision, "activate_native_proxy_bridge"), \
                mock.patch.object(worker_provision, "x509", fake_crypto), \
                mock.patch.object(worker_provision, "serialization", fake_crypto):
            with self.assertRaises(RuntimeError) as cm:
                worker_provision.provision_request(req)

        self.assertIn("existing activated profile", str(cm.exception))
        self.assertFalse(called_201["called"])

    def test_force_renew_rejects_missing_or_corrupted_old_cert(self):
        t_new = datetime.datetime(2027, 6, 1, 0, 0, 0, tzinfo=datetime.timezone.utc)
        new_token = b"\x88" * 32
        new_hw = make_hw_plist_bytes(token=new_token, cert_der=b"NEW_CERT", priv_der=b"NEW_KEY")
        cases = (
            ("missing_hw_plist", None, "existing APS certificate missing for force_renew"),
            (
                "missing_cert_der",
                make_hw_plist_bytes(token=b"\x11" * 32, cert_der=b"", priv_der=b"OLD_KEY"),
                "existing APS certificate missing for force_renew",
            ),
            (
                "corrupted_cert_der",
                make_hw_plist_bytes(token=b"\x11" * 32, cert_der=b"CORRUPT_OLD_CERT", priv_der=b"OLD_KEY"),
                "existing APS certificate unreadable for force_renew",
            ),
        )
        for label, old_hw, expected_msg in cases:
            with self.subTest(case=label):
                hw_path = self.profile_dir / "hw_info.plist"
                if hw_path.exists():
                    hw_path.unlink()
                called_201 = {"called": False}

                def fail_if_called(_data):
                    called_201["called"] = True
                    return b"APSCONN12345\x00"

                if old_hw is not None:
                    hw_path.write_bytes(old_hw)
                fake_bridge = _FakeBridge(on_call_201=fail_if_called)
                fake_crypto = _FakeCryptoModules(
                    {b"NEW_CERT": _FakeModernCert(200, t_new, VALID_CERT_PEM.encode("ascii"))},
                    {b"NEW_KEY": _FakePrivKey(200, VALID_KEY_PEM.encode("ascii"))},
                )
                req = dict(BASE_REQ, profile=str(self.profile_dir), library="/fake/lib.so", force_renew=True)
                with mock.patch.object(worker_provision, "Bridge", return_value=fake_bridge), \
                        mock.patch.object(worker_provision, "activate_native_proxy_bridge"), \
                        mock.patch.object(worker_provision, "x509", fake_crypto), \
                        mock.patch.object(worker_provision, "serialization", fake_crypto):
                    with self.assertRaises(RuntimeError) as cm:
                        worker_provision.provision_request(req)
                self.assertIn(expected_msg, str(cm.exception))
                self.assertFalse(called_201["called"])

    def test_worker_rejects_non_bool_force_renew(self):
        with self.assertRaises(RuntimeError) as cm:
            self._run_worker(
                req_extra={"force_renew": "true"},
                old_hw=None,
                new_hw=None,
                cert_map={},
                key_map={},
            )
        self.assertEqual(str(cm.exception), "invalid force_renew")


if __name__ == "__main__":
    unittest.main()
