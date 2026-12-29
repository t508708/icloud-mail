"""Hardening tests for sidecar server.py (NAC concurrency, ADI error handling, shutdown, APS rc, keep-alive)."""
from __future__ import annotations

import base64
import errno
import json
import os
import pathlib
import shutil
import socket
import socketserver
import subprocess
import sys
import tempfile
import textwrap
import threading
import time
import unittest
from unittest import mock
from urllib.parse import urlsplit

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))

import bridge  # noqa: E402
import server  # noqa: E402
import store_http  # noqa: E402
import store_sap  # noqa: E402

DEVICE_BODY = {
    "identifier_b64": "aWQ=",
    "serial": "C02TESTSERIAL",
    "mac_address_b64": "bWFj",
    "push_token_b64": "dG9r",
}


class FakeWorker:
    supports_deadline = True

    def __init__(self, body, error: Exception | None = None):
        self.body = body
        self.error = error
        self.busy = False
        self.last_used = time.monotonic()
        self.closed_force: bool | None = None
        self._alive = True

    def alive(self):
        return self._alive and self.closed_force is None

    def matches(self, payload):
        return True

    def request(self, op, *, deadline=None):
        if self.error is not None:
            raise self.error
        return {"ok": True, "device_id": "d", "headers": {}, "code": "1"}

    def close(self, force=False):
        self.closed_force = force
        self._alive = False


def make_manager(tmp, factory):
    return server.SidecarManager(
        data_dir=pathlib.Path(tmp),
        max_adi_workers=2,
        worker_factory=factory,
        idle_ttl_seconds=900,
    )


class NacConcurrencyTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        helper = pathlib.Path(self.tmp.name) / "nac-helper"
        helper.write_text("#!/bin/sh\n")
        helper.chmod(0o755)
        env = mock.patch.dict(os.environ, {"SIDECAR_NAC_HELPER_BIN": str(helper), "SIDECAR_NAC_BINARY_PATH": ""})
        env.start()
        self.addCleanup(env.stop)
        self.addCleanup(self.tmp.cleanup)

    @staticmethod
    def _ok_proc():
        return subprocess.CompletedProcess([], 0, stdout='{"available": false, "reason": "x"}\n', stderr="")

    def test_global_cap_returns_pool_busy(self):
        sem = threading.BoundedSemaphore(1)
        sem.acquire()
        with mock.patch.object(server, "_NAC_SEM", sem), mock.patch.object(server, "QUEUE_TIMEOUT_SECONDS", 0.2), \
                mock.patch.object(server.subprocess, "run", side_effect=AssertionError("must not run")):
            with self.assertRaises(server.PoolBusyError):
                server.generate_account_nac("acct-a", {}, timeout=5.0)
        self.assertEqual(server._NAC_ACCOUNT_LOCKS, {})

    def test_same_account_is_serialized(self):
        state = {"cur": 0, "max": 0}
        guard = threading.Lock()

        def fake_run(*a, **kw):
            with guard:
                state["cur"] += 1
                state["max"] = max(state["max"], state["cur"])
            time.sleep(0.15)
            with guard:
                state["cur"] -= 1
            return self._ok_proc()

        results = []
        with mock.patch.object(server.subprocess, "run", side_effect=fake_run):
            threads = [
                threading.Thread(target=lambda: results.append(server.generate_account_nac("acct-b", {}, timeout=10.0)))
                for _ in range(3)
            ]
            [t.start() for t in threads]
            [t.join() for t in threads]
        self.assertEqual(len(results), 3)
        self.assertEqual(state["max"], 1)
        self.assertEqual(server._NAC_ACCOUNT_LOCKS, {})

    def test_same_account_wait_timeout_is_pool_busy(self):
        started = threading.Event()
        release = threading.Event()

        def fake_run(*a, **kw):
            started.set()
            release.wait(5)
            return self._ok_proc()

        with mock.patch.object(server.subprocess, "run", side_effect=fake_run), \
                mock.patch.object(server, "QUEUE_TIMEOUT_SECONDS", 0.2):
            t = threading.Thread(target=lambda: server.generate_account_nac("acct-c", {}, timeout=10.0))
            t.start()
            self.assertTrue(started.wait(2))
            with self.assertRaises(server.PoolBusyError):
                server.generate_account_nac("acct-c", {}, timeout=10.0)
            release.set()
            t.join()


class AdiOpTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.workers: list[FakeWorker] = []
        self.error: Exception | None = None

        def factory(profile_dir, body):
            w = FakeWorker(body, self.error)
            self.workers.append(w)
            return w

        self.mgr = make_manager(self.tmp.name, factory)
        self.addCleanup(self.mgr.close_all)

    def test_business_error_keeps_worker(self):
        self.error = server.ADIOperationError("business failure")
        with self.assertRaises(server.ADIOperationError):
            self.mgr.adi_op("k1", "headers", dict(DEVICE_BODY))
        w = self.workers[0]
        self.assertIsNone(w.closed_force)
        self.assertFalse(w.busy)
        self.assertIs(self.mgr._workers.get("k1"), w)
        self.assertEqual(self.mgr._reserved_slots, 0)

    def test_transport_error_kills_worker(self):
        self.error = RuntimeError("ADI worker closed unexpectedly")
        with self.assertRaises(RuntimeError):
            self.mgr.adi_op("k2", "headers", dict(DEVICE_BODY))
        w = self.workers[0]
        self.assertTrue(w.closed_force)
        self.assertNotIn("k2", self.mgr._workers)
        self.assertEqual(self.mgr._reserved_slots, 0)

    def test_timeout_kills_worker(self):
        self.error = server.WorkerTimeoutError("t")
        with self.assertRaises(server.WorkerTimeoutError):
            self.mgr.adi_op("k3", "headers", dict(DEVICE_BODY))
        self.assertTrue(self.workers[0].closed_force)
        self.assertNotIn("k3", self.mgr._workers)

    def test_adi_worker_process_ok_false_raises_operation_error(self):
        script = pathlib.Path(self.tmp.name) / "fake_worker.py"
        script.write_text(textwrap.dedent("""
            import sys, json
            sys.stdin.readline()
            print(json.dumps({"ready": True}), flush=True)
            for line in sys.stdin:
                req = json.loads(line)
                print(json.dumps({"id": req["id"], "ok": False, "error": "boom"}), flush=True)
        """))
        init = dict(DEVICE_BODY, proxy_url="", identity_version=0)
        w = server.ADIWorkerProcess(pathlib.Path(self.tmp.name) / "p", init, worker_script=script)
        try:
            with self.assertRaises(server.ADIOperationError) as cm:
                w.request("headers")
            self.assertEqual(str(cm.exception), "boom")
            self.assertTrue(w.alive())
            with self.assertRaises(server.ADIOperationError):
                w.request("code")
        finally:
            w.close(force=True)


class ShutdownTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def test_adi_op_rejected_after_close_all(self):
        mgr = make_manager(self.tmp.name, lambda d, b: FakeWorker(b))
        mgr.close_all()
        with self.assertRaises(server.PoolBusyError):
            mgr.adi_op("k4", "headers", dict(DEVICE_BODY))

    def test_stop_during_worker_start_closes_worker(self):
        created: list[FakeWorker] = []
        holder: dict = {}

        def factory(profile_dir, body):
            holder["mgr"]._stop.set()
            w = FakeWorker(body)
            created.append(w)
            return w

        mgr = make_manager(self.tmp.name, factory)
        holder["mgr"] = mgr
        with self.assertRaises(server.PoolBusyError):
            mgr.adi_op("k5", "headers", dict(DEVICE_BODY))
        self.assertTrue(created[0].closed_force)
        self.assertNotIn("k5", mgr._workers)
        self.assertEqual(mgr._reserved_slots, 0)


class ProvisionTest(unittest.TestCase):
    def test_provision_fence_follows_effective_proxy_route(self):
        cases = (
            ("", "", False, False, 0, 0, False),
            ("http://127.0.0.1:8080", "http://127.0.0.1:18080", False, True, 18080, 18081, True),
            ("http://203.0.113.8:8080", "http://127.0.0.1:18082", True, True, 18082, 18083, True),
            ("socks5h://203.0.113.8:1080", "http://127.0.0.1:18084", False, True, 18084, 0, True),
            ("http://203.0.113.8:8080", "http://127.0.0.1:18086", False, True, 18086, 18087, True),
        )
        reply = dict(ok=True, device_id="d", certificate_pem="c", private_key_pem="k", push_token_hex="00")
        for raw, effective, required, bridged, t4, t6, fenced in cases:
            with self.subTest(proxy=raw, require_proxy=required, bridged=bridged), \
                    tempfile.TemporaryDirectory() as tmp:
                mgr = make_manager(tmp, None)
                lease = mock.Mock(proxy_url=effective, bridged=bridged, tunnel_port=t4, tunnel_v6_port=t6)
                body = dict(DEVICE_BODY, proxy_url=raw, upstream_proxy_url="", require_proxy=required)
                proc = subprocess.CompletedProcess([], 0, stdout=json.dumps(reply), stderr="")
                try:
                    with mock.patch.object(server, "EGRESS_PROXY", ""), \
                            mock.patch.object(server, "UPSTREAM_PROXY", ""), \
                            mock.patch.object(mgr._bridge_pool, "acquire", return_value=lease) as acq, \
                            mock.patch.object(server.subprocess, "run", return_value=proc) as run:
                        mgr.provision_aps("a" * 16, body)
                    env = run.call_args.kwargs["env"]
                    self.assertEqual("LD_PRELOAD" in env, fenced)
                    self.assertEqual("SIDECAR_FENCE_BLOCK_NON_LOOPBACK" in env, fenced)
                    self.assertNotIn("SIDECAR_FENCE_ALLOW_5223", env)
                    self.assertEqual(env.get("SIDECAR_FENCE_TUNNEL_5223_PORT"), str(t4) if fenced and t4 else None)
                    self.assertEqual(env.get("SIDECAR_FENCE_TUNNEL_5223_V6_PORT"), str(t6) if fenced and t6 else None)
                    if raw:
                        acq.assert_called_once_with(raw, upstream_proxy_url=None, allow_5223=True, force_bridge=True)
                        lease.release.assert_called_once_with()
                finally:
                    mgr.close_all()

    def test_nonzero_exit_reports_truncated_stderr(self):
        with tempfile.TemporaryDirectory() as tmp:
            mgr = make_manager(tmp, None)
            self.addCleanup(mgr.close_all)
            stderr = "line1\n" + "x" * 400
            proc = subprocess.CompletedProcess([], 3, stdout='{"ok": true}\n', stderr=stderr)
            with mock.patch.object(server.subprocess, "run", return_value=proc):
                with self.assertRaises(RuntimeError) as cm:
                    mgr.provision_aps("a" * 16, dict(DEVICE_BODY))
            msg = str(cm.exception)
            self.assertTrue(msg.startswith("APS provisioning worker exited 3: line1 xxx"))
            self.assertNotIn("\n", msg)
            self.assertEqual(len(msg.split(": ", 1)[1]), 160)

    def test_nonzero_exit_falls_back_to_stdout_json_error_redacted(self):
        with tempfile.TemporaryDirectory() as tmp:
            mgr = make_manager(tmp, None)
            self.addCleanup(mgr.close_all)
            stdout = json.dumps({
                "ok": False,
                "error": "RuntimeError: proxy http://user:secretpass@127.0.0.1:7890 failed\nline2",
            }) + "\n"
            proc = subprocess.CompletedProcess([], 1, stdout=stdout, stderr="")
            with mock.patch.object(server.subprocess, "run", return_value=proc):
                with self.assertRaises(RuntimeError) as cm:
                    mgr.provision_aps("a" * 16, dict(DEVICE_BODY))
            msg = str(cm.exception)
            self.assertIn("RuntimeError: proxy http://<redacted>@127.0.0.1:7890 failed line2", msg)
            self.assertNotIn("secretpass", msg)
            self.assertNotIn("\n", msg)

    def test_nonzero_exit_never_echoes_secret_json_without_error_field(self):
        with tempfile.TemporaryDirectory() as tmp:
            mgr = make_manager(tmp, None)
            self.addCleanup(mgr.close_all)
            secret_json = json.dumps({
                "ok": True,
                "private_key_pem": "-----BEGIN RSA PRIVATE KEY-----\nSUPERSECRETKEY\n-----END RSA PRIVATE KEY-----",
                "certificate_pem": "-----BEGIN CERTIFICATE-----\nCERTDATA\n-----END CERTIFICATE-----",
                "push_token_hex": "deadbeef" * 8,
            }) + "\n"
            secret_json_with_err = json.dumps({
                "ok": False,
                "error": "failed after key -----BEGIN RSA PRIVATE KEY----- SUPERSECRETKEY",
            }) + "\n"
            for raw_stdout, raw_stderr in (
                (secret_json, ""),
                ("-----BEGIN RSA PRIVATE KEY----- SUPERSECRETKEY\n", ""),
                (secret_json_with_err, ""),
                ("", "traceback: private_key=SUPERSECRETKEY push_token=deadbeef\n"),
            ):
                proc = subprocess.CompletedProcess([], 1, stdout=raw_stdout, stderr=raw_stderr)
                with mock.patch.object(server.subprocess, "run", return_value=proc):
                    with self.assertRaises(RuntimeError) as cm:
                        mgr.provision_aps("a" * 16, dict(DEVICE_BODY))
                msg = str(cm.exception)
                self.assertNotIn("SUPERSECRETKEY", msg)
                self.assertNotIn("CERTDATA", msg)
                self.assertNotIn("deadbeef", msg)
                self.assertNotIn("BEGIN", msg)


class KeepAliveTest(unittest.TestCase):
    def _start(self):
        srv = server.BoundedThreadingHTTPServer(("127.0.0.1", 0), server.Handler, max_workers=1)
        t = threading.Thread(target=srv.serve_forever, daemon=True)
        t.start()
        self.addCleanup(lambda: (srv.shutdown(), srv.server_close()))
        return srv

    @staticmethod
    def _read_response(sock: socket.socket) -> bytes:
        buf = b""
        while b"\r\n\r\n" not in buf:
            chunk = sock.recv(4096)
            if not chunk:
                return buf
            buf += chunk
        head, _, rest = buf.partition(b"\r\n\r\n")
        length = 0
        for ln in head.split(b"\r\n"):
            if ln.lower().startswith(b"content-length:"):
                length = int(ln.split(b":")[1])
        while len(rest) < length:
            rest += sock.recv(4096)
        return head

    def test_idle_keepalive_connection_is_closed_quickly(self):
        srv = self._start()
        req = b"GET /nope HTTP/1.1\r\nHost: x\r\n\r\n"
        with mock.patch.object(server, "HTTP_KEEPALIVE_IDLE_SECONDS", 0.4):
            s = socket.create_connection(srv.server_address, timeout=5)
            self.addCleanup(s.close)
            s.sendall(req)
            head = self._read_response(s)
            self.assertIn(b"HTTP/1.1", head)
            self.assertNotIn(b"Connection: close", head)
            t0 = time.monotonic()
            self.assertEqual(s.recv(1), b"")  # server closed idle connection
            self.assertLess(time.monotonic() - t0, 3.0)

    def test_low_connection_slots_forces_connection_close(self):
        srv = self._start()
        # 9 total slots; hold 6 so only 3 remain, this connection takes one -> 2 free (<= watermark).
        for _ in range(6):
            self.assertTrue(srv._conn_sem.acquire(blocking=False))
        self.addCleanup(lambda: [srv._conn_sem.release() for _ in range(6)])
        s = socket.create_connection(srv.server_address, timeout=5)
        self.addCleanup(s.close)
        s.sendall(b"GET /nope HTTP/1.1\r\nHost: x\r\n\r\n")
        head = self._read_response(s)
        self.assertIn(b"Connection: close", head)


class StoreConnectionIsolationTest(unittest.TestCase):
    def test_anonymous_requests_do_not_reuse_store_connection(self):
        accepted = []
        accepted_lock = threading.Lock()

        class Handler(socketserver.BaseRequestHandler):
            def handle(self):
                with accepted_lock:
                    accepted.append(1)
                self.request.settimeout(2)
                buf = b""
                while b"\r\n\r\n" not in buf:
                    chunk = self.request.recv(4096)
                    if not chunk:
                        return
                    buf += chunk
                self.request.sendall(
                    b"HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: keep-alive\r\n\r\n"
                )

        class ReuseServer(socketserver.ThreadingTCPServer):
            allow_reuse_address = True
            daemon_threads = True

        srv = ReuseServer(("127.0.0.1", 0), Handler)
        self.addCleanup(lambda: (srv.shutdown(), srv.server_close()))
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        pool = store_http._StoreHTTPConnectionPool(max_total=4, max_per_key=2)
        payload = {"method": "GET", "url": "https://init.itunes.apple.com/", "headers": {}}

        def dial(_host, _port, _proxy, timeout):
            return socket.create_connection(srv.server_address, timeout=timeout)

        store_http.execute_store_http(payload, dial_tls_fn=dial, conn_pool=pool)
        store_http.execute_store_http(payload, dial_tls_fn=dial, conn_pool=pool)
        self.assertEqual(len(accepted), 2)
        self.assertEqual(pool.snapshot_stats()["idle_conns"], 0)


class BridgeOSBuildNumTest(unittest.TestCase):
    def test_default_os_build_num_aligned_and_dynamic(self):
        self.assertNotEqual(bridge.LEGACY_HARDWARE_PROFILE["os_build_num"], 1660)
        self.assertEqual(bridge.LEGACY_HARDWARE_PROFILE["os_build_num"], 2000)
        self.assertEqual(bridge.default_os_build_num("13.6.7"), 1800)
        self.assertEqual(bridge.default_os_build_num("14.6.1"), 2000)
        self.assertEqual(bridge.default_os_build_num("15.2"), 2100)
        self.assertEqual(bridge.default_os_build_num(""), 2000)

        for ver, expected in (("13.4.1", 1800), ("14.6.1", 2000), ("15.2", 2100)):
            hp = bridge.normalize_hardware_profile({
                "model_identifier": "MacBookPro16,1",
                "board_id": "Mac-E1008331FDC96864",
                "os_version": ver,
                "os_build": "23G93",
                "helper_user_agent": "com.apple.iCloudHelper/282 CFNetwork/1498.700.2 Darwin/23.6.0",
            })
            self.assertEqual(hp["os_build_num"], expected)


class FenceProxyAllowlistTest(unittest.TestCase):
    def test_5223_tunnel_env_requires_explicit_fence_and_valid_ports(self):
        with mock.patch.dict(os.environ, {"SIDECAR_FENCE_TUNNEL_5223_PORT": "9999", "SIDECAR_FENCE_ALLOW_5223": "1"}):
            for fenced, t4, t6 in ((False, 0, 0), (False, 18080, 18081), (True, 0, 0), (True, 18080, 0), (True, 18080, 18081)):
                with self.subTest(fenced=fenced, t4=t4, t6=t6):
                    env = server.build_worker_env(
                        fenced,
                        proxy_url="",
                        tunnel_5223_port=t4,
                        tunnel_5223_v6_port=t6,
                    )
                    self.assertNotIn("SIDECAR_FENCE_ALLOW_5223", env)
                    self.assertEqual(env.get("SIDECAR_FENCE_TUNNEL_5223_PORT"), str(t4) if fenced and t4 else None)
                    self.assertEqual(env.get("SIDECAR_FENCE_TUNNEL_5223_V6_PORT"), str(t6) if fenced and t6 else None)

    def test_fenced_worker_allows_resolved_proxy_target(self):
        with mock.patch.object(
            server.socket,
            "getaddrinfo",
            return_value=[(socket.AF_INET, socket.SOCK_STREAM, 6, "", ("203.0.113.8", 8080))],
        ):
            env = server.build_worker_env(
                with_fence=True,
                proxy_url="http://user:pass@proxy.example:8080",
                block_non_loopback=True,
            )
        self.assertEqual(env["SIDECAR_FENCE_BLOCK_NON_LOOPBACK"], "1")
        self.assertEqual(env["SIDECAR_FENCE_ALLOW_ADDRS"], "203.0.113.8")


class SocksBridgeAndChainTest(unittest.TestCase):
    def test_default_pool_capacity_expanded_to_64(self):
        self.assertGreaterEqual(store_http.MAX_SOCKS_BRIDGES, 64)
        pool = store_http.SocksBridgePool()
        self.assertGreaterEqual(pool.max_bridges, 64)

    def test_single_hop_http_zero_regression_and_chain_key_hides_credentials(self):
        pool = store_http.SocksBridgePool(max_bridges=8, idle_ttl_sec=0)
        self.addCleanup(pool.close_all)
        lease_http = pool.acquire("http://u:secret@127.0.0.1:8080")
        self.assertIsNotNone(lease_http)
        self.assertFalse(lease_http.bridged)
        self.assertEqual(lease_http.proxy_url, "http://u:secret@127.0.0.1:8080")
        lease_http.release()

    def test_apns_5223_bridge_isolation_and_target_allowlist(self):
        seen_targets: list[str] = []

        class UpstreamEchoProxy(socketserver.BaseRequestHandler):
            def handle(self) -> None:
                raw = b""
                while b"\r\n\r\n" not in raw:
                    c = self.request.recv(4096)
                    if not c:
                        return
                    raw += c
                line = raw.split(b"\r\n", 1)[0].decode("ascii", errors="replace")
                parts = line.split(" ")
                target = parts[1] if len(parts) >= 2 else ""
                seen_targets.append(target)
                self.request.sendall(b"HTTP/1.1 200 Connection Established\r\n\r\n")
                data = self.request.recv(1024)
                if data:
                    self.request.sendall(b"UPSTREAM:" + target.encode("ascii") + b":" + data)

        upstream = store_http._SocksBridgeTCPServer(("127.0.0.1", 0), UpstreamEchoProxy)
        t = threading.Thread(target=upstream.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
        t.start()
        self.addCleanup(lambda: (upstream.shutdown(), upstream.server_close()))
        upstream_url = f"http://u:p@127.0.0.1:{upstream.server_address[1]}"

        pool = store_http.SocksBridgePool(max_bridges=8, idle_ttl_sec=0)
        self.addCleanup(pool.close_all)
        # Default bridge (allow_5223=False) and APNs bridge (allow_5223=True) use distinct pool keys.
        lease_default = pool.acquire(upstream_url, force_bridge=True, allow_5223=False)
        lease_apns = pool.acquire(upstream_url, force_bridge=True, allow_5223=True)
        self.addCleanup(lease_default.release)
        self.addCleanup(lease_apns.release)
        self.assertTrue(lease_default.bridged)
        self.assertTrue(lease_apns.bridged)
        self.assertNotEqual(lease_default.tunnel_port, lease_apns.tunnel_port)

        def raw_connect_status(
            port: int,
            target: str,
            payload: bytes = b"",
            auth: str | None = None,
        ) -> tuple[str, bytes]:
            with socket.create_connection(("127.0.0.1", port), timeout=3) as s:
                auth_hdr = f"Proxy-Authorization: {auth}\r\n" if auth else ""
                s.sendall(f"CONNECT {target} HTTP/1.1\r\nHost: {target}\r\n{auth_hdr}\r\n".encode("ascii"))
                head = b""
                while b"\r\n\r\n" not in head:
                    c = s.recv(1)
                    if not c:
                        break
                    head += c
                status_line = head.split(b"\r\n", 1)[0].decode("ascii", errors="replace")
                body = b""
                if " 200 " in status_line and payload:
                    s.sendall(payload)
                    body = s.recv(1024)
                return status_line, body

        # Unauthenticated or wrong-token requests MUST fail closed with 407.
        st, _ = raw_connect_status(lease_default.tunnel_port, "init.itunes.apple.com:443")
        self.assertIn("407", st)
        st, _ = raw_connect_status(lease_apns.tunnel_port, "17.57.144.23:5223", auth="Basic d3Jvbmc6d3Jvbmc=")
        self.assertIn("407", st)

        # Default bridge MUST reject Apple 5223 even when authenticated.
        st, _ = raw_connect_status(lease_default.tunnel_port, "17.57.144.23:5223", auth=lease_default.proxy_authorization)
        self.assertIn("403", st)
        # APNs bridge MUST reject non-Apple 5223.
        st, _ = raw_connect_status(lease_apns.tunnel_port, "192.0.2.1:5223", auth=lease_apns.proxy_authorization)
        self.assertIn("403", st)
        # APNs bridge MUST allow Apple IPv4 & IPv6 5223 and format IPv6 authority with brackets upstream.
        st, body = raw_connect_status(lease_apns.tunnel_port, "17.57.144.23:5223", b"hello-v4", auth=lease_apns.proxy_authorization)
        self.assertIn("200", st)
        self.assertEqual(body, b"UPSTREAM:17.57.144.23:5223:hello-v4")
        st, body = raw_connect_status(lease_apns.tunnel_port, "[2620:149:a44:200::1]:5223", b"hello-v6", auth=lease_apns.proxy_authorization)
        self.assertIn("200", st)
        self.assertEqual(body, b"UPSTREAM:[2620:149:a44:200::1]:5223:hello-v6")
        self.assertEqual(seen_targets, ["17.57.144.23:5223", "[2620:149:a44:200::1]:5223"])

        lease_chain = pool.acquire(
            "socks5h://exituser:exitsecret@127.0.0.1:1080",
            upstream_proxy_url="http://upuser:upsecret@127.0.0.1:8081",
        )
        self.assertIsNotNone(lease_chain)
        self.assertTrue(lease_chain.bridged)
        parsed_chain = urlsplit(lease_chain.proxy_url)
        self.assertEqual(parsed_chain.scheme, "http")
        self.assertEqual(parsed_chain.hostname, "127.0.0.1")
        self.assertEqual(parsed_chain.username, "sidecar")
        self.assertTrue(bool(parsed_chain.password))
        self.assertNotIn("exitsecret", lease_chain._key)
        self.assertNotIn("upsecret", lease_chain._key)
        lease_chain.release()

    def test_apns_bridge_v6_thread_start_failure_cleans_up_v4_server(self):
        created_v4: list[store_http._SocksBridgeTCPServer] = []
        created_v6: list[store_http._SocksBridgeIPv6TCPServer] = []
        orig_v4_init = store_http._SocksBridgeTCPServer.__init__
        orig_v6_init = store_http._SocksBridgeIPv6TCPServer.__init__
        orig_thread_start = threading.Thread.start

        def track_v4(self_srv, *args, **kwargs):
            orig_v4_init(self_srv, *args, **kwargs)
            created_v4.append(self_srv)

        def track_v6(self_srv, *args, **kwargs):
            orig_v6_init(self_srv, *args, **kwargs)
            created_v6.append(self_srv)

        def fail_v6_start(thread_self):
            if thread_self.name == "socks-http-bridge-v6":
                raise RuntimeError("can't start new thread")
            return orig_thread_start(thread_self)

        with mock.patch.object(store_http._SocksBridgeTCPServer, "__init__", track_v4), \
            mock.patch.object(store_http._SocksBridgeIPv6TCPServer, "__init__", track_v6), \
            mock.patch.object(threading.Thread, "start", fail_v6_start):
            with self.assertRaises(RuntimeError):
                store_http._start_proxy_http_bridge_pair(
                    [("http", "127.0.0.1", 8080, "", "")],
                    allow_5223=True,
                )

        self.assertEqual(len(created_v4), 1)
        self.assertEqual(created_v4[0].socket.fileno(), -1)
        if created_v6:
            self.assertEqual(created_v6[0].socket.fileno(), -1)

    def test_nonblocking_apns_5223_does_not_block_caller_during_slow_upstream_dial(self):
        gcc = shutil.which("gcc")
        if not gcc:
            self.skipTest("gcc not available")
        delay_sec = 1.2

        class SlowUpstreamProxy(socketserver.BaseRequestHandler):
            def handle(self) -> None:
                raw = b""
                while b"\r\n\r\n" not in raw:
                    c = self.request.recv(4096)
                    if not c:
                        return
                    raw += c
                line = raw.split(b"\r\n", 1)[0].decode("ascii", errors="replace")
                target = line.split(" ")[1] if len(line.split(" ")) >= 2 else ""
                time.sleep(delay_sec)
                if target.startswith("17.57.144.99:") or target == "17.57.144.98:5223":
                    self.request.sendall(b"HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n")
                    return
                self.request.sendall(b"HTTP/1.1 200 Connection Established\r\n\r\n")
                data = self.request.recv(4096)
                if data:
                    self.request.sendall(b"SLOW-OK:" + data)

        class _SlowProxyServer(socketserver.ThreadingTCPServer):
            allow_reuse_address = True
            daemon_threads = True

        slow_srv = _SlowProxyServer(("127.0.0.1", 0), SlowUpstreamProxy)
        slow_thread = threading.Thread(target=slow_srv.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
        slow_thread.start()
        self.addCleanup(slow_srv.server_close)
        self.addCleanup(slow_srv.shutdown)

        pool = store_http.SocksBridgePool(max_bridges=8, idle_ttl_sec=0)
        self.addCleanup(pool.close_all)
        lease = pool.acquire(
            f"http://127.0.0.1:{slow_srv.server_address[1]}",
            allow_5223=True,
            force_bridge=True,
        )
        self.assertIsNotNone(lease)
        self.addCleanup(lease.release)

        with tempfile.TemporaryDirectory() as tmp:
            fence_so = pathlib.Path(tmp) / "libfence.so"
            subprocess.run(
                [gcc, "-shared", "-fPIC", "-O2", str(pathlib.Path(__file__).resolve().parent / "fence.c"), "-o", str(fence_so), "-ldl", "-lpthread"],
                check=True,
            )
            env = dict(os.environ)
            env["LD_PRELOAD"] = str(fence_so)
            env["SIDECAR_FENCE_BLOCK_NON_LOOPBACK"] = "1"
            env["SIDECAR_FENCE_TUNNEL_5223_PORT"] = str(lease.tunnel_port)
            env["SIDECAR_FENCE_TUNNEL_5223_AUTH"] = lease.tunnel_auth
            if lease.tunnel_v6_port:
                env["SIDECAR_FENCE_TUNNEL_5223_V6_PORT"] = str(lease.tunnel_v6_port)

            probe = textwrap.dedent(
                """
                import select, socket, time, sys
                # 1) Slow upstream success: non-blocking connect() must return quickly (<0.5s), then stream works.
                s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                s.setblocking(False)
                t0 = time.monotonic()
                err = s.connect_ex(("17.57.144.23", 5223))
                elapsed = time.monotonic() - t0
                assert err == 0, f"expected 0, got {err}"
                assert elapsed < 0.5, f"non-blocking connect blocked for {elapsed:.2f}s"
                assert not s.getblocking(), "non-blocking flag lost"
                s.sendall(b"ping-nb")
                r, _, _ = select.select([s], [], [], 5.0)
                assert r, "timed out waiting for slow upstream echo"
                reply = s.recv(1024)
                assert reply == b"SLOW-OK:ping-nb", f"unexpected reply {reply!r}"
                s.close()

                # 2) Slow upstream full rejection (both 5223 and 443 denied): non-blocking connect() returns fast, then cleanly EOFs without leaking 502 HTML.
                s2 = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                s2.setblocking(False)
                t1 = time.monotonic()
                err2 = s2.connect_ex(("17.57.144.99", 5223))
                elapsed2 = time.monotonic() - t1
                assert err2 == 0 and elapsed2 < 0.5, f"err2={err2} elapsed2={elapsed2}"
                r2, _, _ = select.select([s2], [], [], 5.0)
                assert r2, "timed out waiting for upstream close"
                tail = s2.recv(1024)
                assert tail == b"", f"expected clean EOF on upstream reject, got {tail!r}"
                s2.close()

                # 3) Slow upstream rejects 5223 but allows 443: non-blocking connect() returns fast and transparently falls back to 443.
                s3 = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                s3.setblocking(False)
                t2 = time.monotonic()
                err3 = s3.connect_ex(("17.57.144.98", 5223))
                elapsed3 = time.monotonic() - t2
                assert err3 == 0 and elapsed3 < 0.5, f"err3={err3} elapsed3={elapsed3}"
                s3.sendall(b"fallback-nb")
                r3, _, _ = select.select([s3], [], [], 5.0)
                assert r3, "timed out waiting for 443 fallback echo"
                reply3 = s3.recv(1024)
                assert reply3 == b"SLOW-OK:fallback-nb", f"unexpected fallback reply {reply3!r}"
                s3.close()
                print("OK")
                """
            )
            res = subprocess.run([sys.executable, "-c", probe], env=env, capture_output=True, text=True, timeout=15)
            self.assertEqual(res.returncode, 0, msg=f"stdout={res.stdout} stderr={res.stderr}")
            self.assertEqual(res.stdout.strip(), "OK")

    def test_two_hop_chain_bridge_end_to_end(self):
        events: list[str] = []

        class EchoTarget(socketserver.BaseRequestHandler):
            def handle(self):
                data = self.request.recv(4096)
                events.append("target:" + data.decode("ascii", errors="replace"))
                self.request.sendall(b"PONG-TWO-HOP")

        class MockSocks5Exit(socketserver.BaseRequestHandler):
            def handle(self):
                c = self.request
                ver, nmethods = c.recv(2)
                self.assertEqual(ver, 5)
                c.recv(nmethods)
                c.sendall(b"\x05\x02")
                aver, ulen = c.recv(2)
                user = c.recv(ulen).decode()
                plen = c.recv(1)[0]
                pwd = c.recv(plen).decode()
                if (user, pwd) != ("exit_u", "exit_p"):
                    c.sendall(b"\x01\x01")
                    return
                c.sendall(b"\x01\x00")
                _, cmd, _, atyp = c.recv(4)
                assert cmd == 1 and atyp == 3
                dlen = c.recv(1)[0]
                host = c.recv(dlen).decode()
                port = int.from_bytes(c.recv(2), "big")
                events.append(f"socks5_exit:{host}:{port}")
                up = socket.create_connection(target_srv.server_address, timeout=5)
                try:
                    c.sendall(b"\x05\x00\x00\x01\x7f\x00\x00\x01\x00\x00")
                    store_http._pump_bidirectional(c, up, idle_timeout=5.0)
                finally:
                    up.close()

            def assertEqual(self, a, b):
                if a != b:
                    raise AssertionError(f"{a!r} != {b!r}")

        class MockHTTPUpstream(socketserver.BaseRequestHandler):
            def handle(self):
                c = self.request
                buf = b""
                while b"\r\n\r\n" not in buf:
                    chunk = c.recv(4096)
                    if not chunk:
                        return
                    buf += chunk
                head, _, rest = buf.partition(b"\r\n\r\n")
                first = head.split(b"\r\n", 1)[0].decode("ascii")
                method, authority, _ = first.split(" ")
                assert method == "CONNECT"
                want_auth = "Basic " + base64.b64encode(b"up_u:up_p").decode("ascii")
                assert f"Proxy-Authorization: {want_auth}".encode("ascii") in head
                events.append(f"http_upstream:{authority}")
                h, p = authority.rsplit(":", 1)
                up = socket.create_connection((h, int(p)), timeout=5)
                try:
                    c.sendall(b"HTTP/1.1 200 Connection Established\r\n\r\n")
                    if rest:
                        up.sendall(rest)
                    store_http._pump_bidirectional(c, up, idle_timeout=5.0)
                finally:
                    up.close()

        class ReuseServer(socketserver.ThreadingTCPServer):
            allow_reuse_address = True
            daemon_threads = True

        target_srv = ReuseServer(("127.0.0.1", 0), EchoTarget)
        socks_srv = ReuseServer(("127.0.0.1", 0), MockSocks5Exit)
        http_up_srv = ReuseServer(("127.0.0.1", 0), MockHTTPUpstream)
        for s in (target_srv, socks_srv, http_up_srv):
            threading.Thread(target=s.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True).start()
            self.addCleanup(lambda srv=s: (srv.shutdown(), srv.server_close()))

        pool = store_http.SocksBridgePool(max_bridges=4, idle_ttl_sec=0)
        self.addCleanup(pool.close_all)
        exit_url = f"socks5h://exit_u:exit_p@127.0.0.1:{socks_srv.server_address[1]}"
        up_url = f"http://up_u:up_p@127.0.0.1:{http_up_srv.server_address[1]}"

        lease = pool.acquire(exit_url, upstream_proxy_url=up_url)
        self.addCleanup(lease.release)
        self.assertTrue(lease.bridged)
        bridge_port = urlsplit(lease.proxy_url).port
        self.assertIsNotNone(bridge_port)

        # Unauthenticated request rejected with 407.
        with socket.create_connection(("127.0.0.1", bridge_port), timeout=5) as unauth:
            unauth.sendall(b"CONNECT init.itunes.apple.com:443 HTTP/1.1\r\nHost: init.itunes.apple.com:443\r\n\r\n")
            r_unauth = unauth.recv(4096)
            self.assertIn(b"407 Proxy Authentication Required", r_unauth)

        # Authenticated request to non-Apple target rejected with 403.
        with socket.create_connection(("127.0.0.1", bridge_port), timeout=5) as non_apple:
            non_apple.sendall(
                (
                    "CONNECT remote.apple.example:443 HTTP/1.1\r\n"
                    "Host: remote.apple.example:443\r\n"
                    f"Proxy-Authorization: {lease.proxy_authorization}\r\n\r\n"
                ).encode("ascii")
            )
            r_non_apple = non_apple.recv(4096)
            self.assertIn(b"403 Forbidden", r_non_apple)

        client = socket.create_connection(("127.0.0.1", bridge_port), timeout=5)
        self.addCleanup(client.close)
        client.sendall(
            (
                "CONNECT init.itunes.apple.com:443 HTTP/1.1\r\n"
                "Host: init.itunes.apple.com:443\r\n"
                f"Proxy-Authorization: {lease.proxy_authorization}\r\n\r\n"
            ).encode("ascii")
        )
        resp = b""
        while b"\r\n\r\n" not in resp:
            resp += client.recv(4096)
        self.assertIn(b"200 Connection Established", resp)
        client.sendall(b"PING")
        self.assertEqual(client.recv(64), b"PONG-TWO-HOP")
        self.assertIn(f"http_upstream:127.0.0.1:{socks_srv.server_address[1]}", events)
        self.assertIn("socks5_exit:init.itunes.apple.com:443", events)
        self.assertIn("target:PING", events)


class StoreHTTPKeepAliveTest(unittest.TestCase):
    def test_keepalive_reuse_isolation_retry_and_idle_expiry(self):
        pool = store_http._StoreHTTPConnectionPool(max_total=8, max_per_key=2, idle_ttl_sec=0.35)
        self.addCleanup(pool.close_all)

        dials = {"count": 0}
        seen_conn_headers: list[str] = []
        stop_peers = threading.Event()
        self.addCleanup(stop_peers.set)

        def start_peer(responses: list[bytes]):
            a, b = socket.socketpair()
            a.settimeout(3.0)
            b.settimeout(3.0)

            def serve():
                try:
                    for raw_resp in responses:
                        req = b""
                        while b"\r\n\r\n" not in req:
                            chunk = b.recv(4096)
                            if not chunk:
                                return
                            req += chunk
                        for line in req.split(b"\r\n"):
                            if line.lower().startswith(b"connection:"):
                                seen_conn_headers.append(line.decode("ascii").split(":", 1)[1].strip().lower())
                        if raw_resp == b"DROP":
                            return
                        b.sendall(raw_resp)
                    stop_peers.wait(5.0)
                finally:
                    b.close()

            threading.Thread(target=serve, daemon=True).start()
            return a

        ok_resp = b"HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
        scripts = [
            [ok_resp, ok_resp, b"DROP"],  # reused once, then drops on 3rd request -> triggers retry
            [ok_resp],                    # retry succeeds on fresh conn
            [ok_resp],                    # different account gets isolated conn
        ]

        def fake_dial(host, port, proxy_spec, remaining):
            idx = dials["count"]
            dials["count"] += 1
            return start_peer(scripts[idx])

        payload_a = {
            "method": "GET",
            "url": "https://init.itunes.apple.com/bag.xml",
            "account_key": "acct-a",
            "user_agent": "AppStore/3.0 Darwin/24.2.0",
        }
        r1 = store_http.execute_store_http(payload_a, dial_tls_fn=fake_dial, conn_pool=pool)
        r2 = store_http.execute_store_http(payload_a, dial_tls_fn=fake_dial, conn_pool=pool)
        self.assertEqual(r1["status"], 200)
        self.assertEqual(r2["status"], 200)
        self.assertEqual(dials["count"], 1, "second request on same account must reuse keep-alive conn")
        self.assertEqual(seen_conn_headers[:2], ["keep-alive", "keep-alive"])

        # 3rd request hits DROP on stale conn -> retries transparently with a fresh conn.
        r3 = store_http.execute_store_http(payload_a, dial_tls_fn=fake_dial, conn_pool=pool)
        self.assertEqual(r3["status"], 200)
        self.assertEqual(dials["count"], 2, "stale keep-alive disconnect must retry once on new conn")

        # Different account key must NOT reuse acct-a's pooled connection.
        payload_b = dict(payload_a, account_key="acct-b")
        r4 = store_http.execute_store_http(payload_b, dial_tls_fn=fake_dial, conn_pool=pool)
        self.assertEqual(r4["status"], 200)
        self.assertEqual(dials["count"], 3)

        # Idle expiry releases connections.
        time.sleep(0.45)
        self.assertGreaterEqual(pool.evict_expired(), 1)
        self.assertEqual(pool.snapshot_stats()["idle_conns"], 0)


class NacBridgeAndForwardingTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        helper = pathlib.Path(self.tmp.name) / "nac-helper"
        helper.write_text("#!/bin/sh\n")
        helper.chmod(0o755)
        env = mock.patch.dict(os.environ, {"SIDECAR_NAC_HELPER_BIN": str(helper), "SIDECAR_NAC_BINARY_PATH": ""})
        env.start()
        self.addCleanup(env.stop)

    def test_nac_routes_socks5h_and_two_hop_through_bridge_and_forwards_ua_os(self):
        captured: list[tuple[dict, dict]] = []

        def fake_run(cmd, input=None, env=None, **kw):
            captured.append((json.loads(input), dict(env)))
            return subprocess.CompletedProcess(
                cmd, 0, stdout='{"available": false, "reason": "test"}\n', stderr=""
            )

        pool = store_http.SocksBridgePool(max_bridges=4, idle_ttl_sec=0)
        self.addCleanup(pool.close_all)
        with mock.patch.object(server.subprocess, "run", side_effect=fake_run):
            server.generate_account_nac(
                "acct-socks",
                {
                    "proxy_url": "socks5h://u:p@127.0.0.1:1080",
                    "user_agent": "com.apple.iCloudHelper/282 CFNetwork/1568.300.101 Darwin/24.2.0",
                    "os_version": "15.2",
                },
                bridge_pool=pool,
            )
            server.generate_account_nac(
                "acct-chain",
                {
                    "upstream_proxy_url": "http://up:sec@127.0.0.1:8080",
                    "proxy_url": "http://ex:sec@127.0.0.1:8081",
                    "os_version": "14.6.1",
                },
                bridge_pool=pool,
            )

        self.assertEqual(len(captured), 2)
        req1, env1 = captured[0]
        p1 = urlsplit(req1["proxy_url"])
        self.assertEqual((p1.scheme, p1.hostname, p1.username), ("http", "127.0.0.1", "sidecar"))
        self.assertTrue(bool(p1.password))
        self.assertTrue(bool(req1.get("proxy_cache_key")))
        self.assertEqual(env1["HTTPS_PROXY"], req1["proxy_url"])
        self.assertEqual(req1["user_agent"], "com.apple.iCloudHelper/282 CFNetwork/1568.300.101 Darwin/24.2.0")
        self.assertEqual(req1["os_version"], "15.2")

        req2, env2 = captured[1]
        p2 = urlsplit(req2["proxy_url"])
        self.assertEqual((p2.scheme, p2.hostname, p2.username), ("http", "127.0.0.1", "sidecar"))
        self.assertTrue(bool(p2.password))
        self.assertTrue(bool(req2.get("proxy_cache_key")))
        self.assertEqual(env2["HTTP_PROXY"], req2["proxy_url"])
        self.assertEqual(req2["os_version"], "14.6.1")
        self.assertEqual(pool.snapshot_stats()["referenced_bridges"], 0)


class SAPExpansionAndForwardingTest(unittest.TestCase):
    def test_sap_pool_defaults_to_4x8_and_forwards_chain_ua_os(self):
        self.assertEqual(store_sap.DEFAULT_SAP_MAX_WORKERS, 4)
        self.assertEqual(store_sap.DEFAULT_SAP_MAX_SIGNERS_PER_WORKER, 8)
        default_pool = store_sap.SAPSignerPool()
        diag = default_pool.diagnostics()
        self.assertEqual(diag["sap_workers_max"], 4)
        self.assertEqual(diag["sap_signers_per_worker_max"], 8)
        self.assertEqual(diag["sap_signers_budget_max"], 32)

        seen_rpc: list[dict] = []
        bridge_pool = store_http.SocksBridgePool(max_bridges=4, idle_ttl_sec=0)
        self.addCleanup(bridge_pool.close_all)
        sap_pool = store_sap.SAPSignerPool(max_workers=1, max_signers_per_worker=2, bridge_pool=bridge_pool)
        self.addCleanup(sap_pool.close)

        def fake_sign_validated(**kwargs):
            seen_rpc.append(kwargs)
            return {"signature_b64": base64.b64encode(b"sig").decode("ascii")}

        with mock.patch.object(sap_pool._slots[0].worker, "_sign_validated", side_effect=fake_sign_validated):
            res = sap_pool.sign(
                {
                    "hardware_hex": "AABBCCDDEEFF",
                    "setup_url": "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/signSapSetup",
                    "cert_url": "https://static.ips.apple.com/sap/cert.plist",
                    "body_b64": base64.b64encode(b"hello").decode("ascii"),
                    "upstream_proxy_url": "http://u:p@127.0.0.1:8080",
                    "proxy_url": "socks5h://u2:p2@127.0.0.1:1080",
                    "user_agent": "CustomSAP/1.0",
                    "os_version": "15.2",
                }
            )
        self.assertEqual(res["signature_b64"], base64.b64encode(b"sig").decode("ascii"))
        self.assertEqual(len(seen_rpc), 1)
        sap_p = urlsplit(seen_rpc[0]["effective_proxy"])
        self.assertEqual((sap_p.scheme, sap_p.hostname, sap_p.username), ("http", "127.0.0.1", "sidecar"))
        self.assertTrue(bool(sap_p.password))
        self.assertTrue(seen_rpc[0]["block_non_loopback"])
        self.assertEqual(seen_rpc[0]["user_agent"], "CustomSAP/1.0")
        self.assertEqual(seen_rpc[0]["os_version"], "15.2")


class FenceNonLoopbackTest(unittest.TestCase):
    def test_fence_blocks_5223_and_optional_non_loopback_tcp(self):
        fence_c = pathlib.Path(__file__).resolve().parent / "fence.c"
        src = fence_c.read_text(encoding="utf-8")
        self.assertIn("SIDECAR_FENCE_BLOCK_NON_LOOPBACK", src)
        self.assertIn("5223", src)
        self.assertIn("IN6_IS_ADDR_LOOPBACK", src)
        self.assertIn("0x7F000000U", src)
        self.assertIn("connect64", src)
        self.assertIn("sendto", src)
        self.assertIn("sendmsg", src)
        self.assertIn("sendmmsg", src)

        gcc = shutil.which("gcc")
        if not gcc:
            self.skipTest("gcc is not installed")
        with tempfile.TemporaryDirectory() as tmp:
            so_path = pathlib.Path(tmp) / "libfence.so"
            subprocess.run(
                [gcc, "-shared", "-fPIC", "-Wall", "-Wextra", "-Werror", "-O2", "-o", str(so_path), str(fence_c), "-ldl"],
                check=True,
            )
            # Start a loopback TCP listener to verify loopback non-5223 stays allowed.
            ln = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
            ln.bind(("127.0.0.1", 0))
            ln.listen(4)
            loop_port = ln.getsockname()[1]
            self.addCleanup(ln.close)

            probe = textwrap.dedent(f"""
                import errno, socket, json
                def try_conn(host, port):
                    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                    s.settimeout(0.5)
                    try:
                        s.connect((host, port))
                        return 0
                    except OSError as e:
                        return e.errno
                    finally:
                        s.close()
                def try_conn6(host, port):
                    s = socket.socket(socket.AF_INET6, socket.SOCK_STREAM)
                    s.settimeout(0.5)
                    try:
                        s.connect((host, port))
                        return 0
                    except OSError as e:
                        return e.errno
                    finally:
                        s.close()
                print(json.dumps({{
                    "loop_ok": try_conn("127.0.0.1", {loop_port}),
                    "mapped_loop": try_conn6("::ffff:127.0.0.1", {loop_port}),
                    "loop_5223": try_conn("127.0.0.1", 5223),
                    "pub_443": try_conn("192.0.2.1", 443),
                    "pub_80": try_conn("192.0.2.1", 80),
                    "pub6_443": try_conn6("2001:db8::1", 443),
                }}))
            """)
            env = dict(os.environ)
            env["LD_PRELOAD"] = str(so_path)
            env["SIDECAR_FENCE_BLOCK_NON_LOOPBACK"] = "1"
            env.pop("SIDECAR_FENCE_ALLOW_5223", None)
            env.pop("SIDECAR_FENCE_ALLOW_ADDRS", None)
            out = subprocess.check_output([sys.executable, "-c", probe], env=env, text=True)
            res = json.loads(out.strip())
            self.assertEqual(res["loop_ok"], 0)
            self.assertEqual(res["mapped_loop"], 0)
            self.assertEqual(res["loop_5223"], 13)  # EACCES
            self.assertEqual(res["pub_443"], 13)    # EACCES
            self.assertEqual(res["pub_80"], 13)     # EACCES
            self.assertEqual(res["pub6_443"], 13)   # EACCES

            udp_probe = textwrap.dedent("""
                import errno, socket
                s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
                try:
                    s.sendto(b"dns", ("192.0.2.1", 53))
                except OSError as exc:
                    print(exc.errno)
                finally:
                    s.close()
            """)
            self.assertEqual(
                subprocess.check_output([sys.executable, "-c", udp_probe], env=env, text=True).strip(),
                "13",
            )

            # Without tunnel port configured, ALL port 5223 (including Apple APNs) is strictly blocked.
            no_tunnel_probe = probe[:probe.index("print(json.dumps")] + textwrap.dedent("""
                def try_nb(family, host, port):
                    s = socket.socket(family, socket.SOCK_STREAM)
                    s.setblocking(False)
                    try:
                        return s.connect_ex((host, port))
                    except OSError as e:
                        return e.errno
                    finally:
                        s.close()
                def try_udp(host, port):
                    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
                    try:
                        s.sendto(b"x", (host, port))
                        return 0
                    except OSError as e:
                        return e.errno
                    finally:
                        s.close()
                print(json.dumps({
                    "loop_5223": try_conn("127.0.0.1", 5223),
                    "pub_443": try_conn("192.0.2.1", 443),
                    "pub_5223": try_conn("192.0.2.1", 5223),
                    "apple_v4_5223": try_nb(socket.AF_INET, "17.57.144.23", 5223),
                    "apple_v4mapped_5223": try_nb(socket.AF_INET6, "::ffff:17.57.144.23", 5223),
                    "apple_v6_5223": try_nb(socket.AF_INET6, "2620:149:a44:100::1", 5223),
                    "apple_v4_443": try_nb(socket.AF_INET, "17.57.144.23", 443),
                    "apple_udp_5223": try_udp("17.57.144.23", 5223),
                }))
            """)
            env.pop("SIDECAR_FENCE_TUNNEL_5223_PORT", None)
            env.pop("SIDECAR_FENCE_TUNNEL_5223_V6_PORT", None)
            blocked_res = json.loads(subprocess.check_output([sys.executable, "-c", no_tunnel_probe], env=env, text=True))
            for k, v in blocked_res.items():
                self.assertEqual(v, 13, f"expected EACCES without tunnel for {k}, got {v}")

            # With loopback HTTP CONNECT tunnel configured, Apple APNs TCP 5223 MUST tunnel through
            # loopback proxy (zero direct public egress) while preserving exact stream framing,
            # non-blocking flags, and fail-closed rejection on proxy error or non-Apple targets.
            seen_connects: list[str] = []
            reject_mode = {"reject": False}

            class MockConnectProxy(socketserver.BaseRequestHandler):
                def handle(self) -> None:
                    head = b""
                    while b"\r\n\r\n" not in head:
                        c = self.request.recv(4096)
                        if not c:
                            return
                        head += c
                    req_line = head.split(b"\r\n", 1)[0].decode("ascii", errors="replace")
                    parts = req_line.split(" ")
                    target = parts[1] if len(parts) >= 2 else ""
                    seen_connects.append(target)
                    if reject_mode["reject"]:
                        self.request.sendall(b"HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n")
                        return
                    # Immediately follow 200 headers with an early server byte to prove fence.c
                    # never over-reads past \r\n\r\n into TLS/application framing.
                    self.request.sendall(b"HTTP/1.1 200 Connection Established\r\n\r\nPRE:" + target.encode("ascii") + b"|")
                    payload = self.request.recv(1024)
                    if payload:
                        self.request.sendall(b"ECHO:" + payload)

            proxy_v4 = store_http._SocksBridgeTCPServer(("127.0.0.1", 0), MockConnectProxy)
            t_v4 = threading.Thread(target=proxy_v4.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
            t_v4.start()
            self.addCleanup(lambda: (proxy_v4.shutdown(), proxy_v4.server_close()))
            tunnel_v4_port = proxy_v4.server_address[1]

            proxy_v6 = None
            tunnel_v6_port = 0
            try:
                proxy_v6 = store_http._SocksBridgeIPv6TCPServer(("::1", 0), MockConnectProxy)
                t_v6 = threading.Thread(target=proxy_v6.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
                t_v6.start()
                self.addCleanup(lambda: (proxy_v6.shutdown(), proxy_v6.server_close()))
                tunnel_v6_port = proxy_v6.server_address[1]
            except OSError:
                proxy_v6 = None

            tunnel_env = dict(env)
            tunnel_env["SIDECAR_FENCE_TUNNEL_5223_PORT"] = str(tunnel_v4_port)
            if tunnel_v6_port:
                tunnel_env["SIDECAR_FENCE_TUNNEL_5223_V6_PORT"] = str(tunnel_v6_port)

            tunnel_probe = textwrap.dedent(f"""
                import errno, json, select, socket

                def run_stream(family, host, port, nonblocking):
                    s = socket.socket(family, socket.SOCK_STREAM)
                    try:
                        if nonblocking:
                            s.setblocking(False)
                            rc = s.connect_ex((host, port))
                            if rc not in (0, errno.EINPROGRESS):
                                return {{"errno": rc, "nb_preserved": not s.getblocking()}}
                            nb_preserved = not s.getblocking()
                            s.setblocking(True)
                            s.settimeout(3.0)
                        else:
                            s.settimeout(3.0)
                            s.connect((host, port))
                            nb_preserved = s.getblocking()
                        s.sendall(b"PING")
                        chunks = b""
                        while b"ECHO:PING" not in chunks:
                            c = s.recv(1024)
                            if not c:
                                break
                            chunks += c
                        return {{"errno": 0, "data": chunks.decode("ascii"), "flag_ok": nb_preserved}}
                    except OSError as e:
                        return {{"errno": e.errno}}
                    finally:
                        s.close()

                def try_err(family, host, port, socktype=socket.SOCK_STREAM):
                    s = socket.socket(family, socktype)
                    s.settimeout(1.0)
                    try:
                        if socktype == socket.SOCK_DGRAM:
                            s.sendto(b"x", (host, port))
                        else:
                            s.connect((host, port))
                        return 0
                    except OSError as e:
                        return e.errno
                    finally:
                        s.close()

                out = {{
                    "v4_block": run_stream(socket.AF_INET, "17.57.144.23", 5223, False),
                    "v4_nonblock": run_stream(socket.AF_INET, "17.57.145.35", 5223, True),
                    "v4mapped": run_stream(socket.AF_INET6, "::ffff:17.57.144.24", 5223, False),
                    "pub_5223": try_err(socket.AF_INET, "192.0.2.1", 5223),
                    "loop_5223": try_err(socket.AF_INET, "127.0.0.1", 5223),
                    "apple_443": try_err(socket.AF_INET, "17.57.144.23", 443),
                    "apple_udp_5223": try_err(socket.AF_INET, "17.57.144.23", 5223, socket.SOCK_DGRAM),
                }}
                if {tunnel_v6_port}:
                    out["v6_pure"] = run_stream(socket.AF_INET6, "2620:149:a44:200::1", 5223, True)
                print(json.dumps(out))
            """)
            tres = json.loads(subprocess.check_output([sys.executable, "-c", tunnel_probe], env=tunnel_env, text=True))
            self.assertEqual(tres["v4_block"], {"errno": 0, "data": "PRE:17.57.144.23:5223|ECHO:PING", "flag_ok": True})
            self.assertEqual(tres["v4_nonblock"], {"errno": 0, "data": "PRE:17.57.145.35:5223|ECHO:PING", "flag_ok": True})
            self.assertEqual(tres["v4mapped"], {"errno": 0, "data": "PRE:17.57.144.24:5223|ECHO:PING", "flag_ok": True})
            if tunnel_v6_port:
                self.assertEqual(tres["v6_pure"], {"errno": 0, "data": "PRE:[2620:149:a44:200::1]:5223|ECHO:PING", "flag_ok": True})
            self.assertEqual(tres["pub_5223"], 13)
            self.assertEqual(tres["loop_5223"], 13)
            self.assertEqual(tres["apple_443"], 13)
            self.assertEqual(tres["apple_udp_5223"], 13)
            self.assertIn("17.57.144.23:5223", seen_connects)
            self.assertIn("17.57.145.35:5223", seen_connects)
            self.assertIn("17.57.144.24:5223", seen_connects)
            if tunnel_v6_port:
                self.assertIn("[2620:149:a44:200::1]:5223", seen_connects)

            # Fail-closed when proxy rejects CONNECT (403 -> ECONNREFUSED, never falls back to direct).
            reject_mode["reject"] = True
            reject_probe = textwrap.dedent("""
                import socket
                s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                s.settimeout(2.0)
                try:
                    s.connect(("17.57.144.23", 5223))
                    print(0)
                except OSError as e:
                    print(e.errno)
                finally:
                    s.close()
            """)
            self.assertEqual(
                int(subprocess.check_output([sys.executable, "-c", reject_probe], env=tunnel_env, text=True).strip()),
                errno.ECONNREFUSED,
            )

            env["SIDECAR_FENCE_ALLOW_ADDRS"] = " , \r\n192.0.2.1 \t\r\n, "
            allow_probe = textwrap.dedent("""
                import socket
                s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
                try:
                    s.sendto(b"x", ("192.0.2.1", 53))
                    print(0)
                except OSError as exc:
                    print(exc.errno)
                finally:
                    s.close()
            """)
            self.assertNotEqual(subprocess.check_output([sys.executable, "-c", allow_probe], env=env, text=True).strip(), "13")

    def test_direct_egress_ignores_default_sidecar_proxies(self):
        import base64
        import store_sap

        proxy_url, upstream_url = server.resolve_proxy_chain(
            {"direct_egress": True},
            default_proxy="socks5h://127.0.0.1:1080",
            default_upstream_proxy="http://127.0.0.1:8080",
        )
        self.assertEqual((proxy_url, upstream_url), ("", ""))

        with self.assertRaises(server.ProxyRequiredError):
            server.resolve_proxy_chain(
                {"direct_egress": True, "require_proxy": True},
                default_proxy="socks5h://127.0.0.1:1080",
            )

        parsed = store_sap._validate_sign_payload(
            {
                "hardware_hex": "001122334455",
                "setup_url": "https://buy.itunes.apple.com/setup",
                "cert_url": "https://buy.itunes.apple.com/cert",
                "version": 200,
                "body_b64": base64.b64encode(b"<plist/>").decode("ascii"),
                "direct_egress": True,
            },
            default_proxy="socks5h://127.0.0.1:1080",
            default_upstream_proxy="http://127.0.0.1:8080",
        )
        self.assertEqual((parsed[4], parsed[5]), ("", ""))


class CustomSidecarBuildEnvTest(unittest.TestCase):
    def test_bridge_expected_linux_sha256_override_and_validation(self):
        with mock.patch.dict(os.environ, {}, clear=False):
            os.environ.pop("SIDECAR_LIBRARY_SHA256", None)
            self.assertEqual(bridge.expected_linux_sha256(), bridge.EXPECTED_LINUX_SHA256)

        custom_sha = "a" * 64
        with mock.patch.dict(os.environ, {"SIDECAR_LIBRARY_SHA256": custom_sha.upper()}, clear=False):
            self.assertEqual(bridge.expected_linux_sha256(), custom_sha)

        with mock.patch.dict(os.environ, {"SIDECAR_LIBRARY_SHA256": "not-a-sha256"}, clear=False):
            with self.assertRaises(RuntimeError):
                bridge.expected_linux_sha256()

    def test_worker_and_sap_env_forward_custom_library_overrides(self):
        custom_sha = "b" * 64
        custom_unicorn = "/app/sap-cache/custom/libunicorn.so.2"
        custom_xnu = "/app/nac-cache/libxnu_io_enc.so"
        with mock.patch.dict(
            os.environ,
            {
                "SIDECAR_LIBRARY_SHA256": custom_sha,
                "SIDECAR_UNICORN_LIBRARY_PATH": custom_unicorn,
                "SIDECAR_NAC_XNU_LIB_PATH": custom_xnu,
            },
            clear=False,
        ):
            worker_env = server.build_worker_env(with_fence=False)
            self.assertEqual(worker_env.get("SIDECAR_LIBRARY_SHA256"), custom_sha)
            self.assertEqual(worker_env.get("SIDECAR_UNICORN_LIBRARY_PATH"), custom_unicorn)
            self.assertEqual(worker_env.get("SIDECAR_NAC_XNU_LIB_PATH"), custom_xnu)

            sap_worker = store_sap.SAPSignerWorker(cache_home="/app/sap-cache")
            sap_env = sap_worker._build_env()
            self.assertEqual(sap_env.get("SIDECAR_UNICORN_LIBRARY_PATH"), custom_unicorn)

        with mock.patch.dict(os.environ, {}, clear=False):
            os.environ.pop("SIDECAR_UNICORN_LIBRARY_PATH", None)
            sap_worker = store_sap.SAPSignerWorker(cache_home="/app/sap-cache")
            self.assertNotIn("SIDECAR_UNICORN_LIBRARY_PATH", sap_worker._build_env())

    def test_compose_sidecar_preserves_image_baked_library_sha256(self):
        compose_path = pathlib.Path(__file__).resolve().parents[2] / "compose.sidecar.yaml"
        content = compose_path.read_text(encoding="utf-8")
        self.assertNotIn(
            "SIDECAR_LIBRARY_SHA256: ${SIDECAR_LIBRARY_SHA256:-}",
            content,
            "compose.sidecar.yaml must not clobber image-baked SIDECAR_LIBRARY_SHA256 with an empty default",
        )


class NacDualEngineAndHardeningTest(unittest.TestCase):
    def setUp(self):
        server._PROCESS_OABS_OWNERS.clear()
        self.addCleanup(server._PROCESS_OABS_OWNERS.clear)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.helper = pathlib.Path(self.tmp.name) / "nac-signer"
        self.helper.write_text("#!/bin/sh\n")
        self.helper.chmod(0o755)
        self.native_bin = pathlib.Path(self.tmp.name) / "IMDAppleServices"
        self.native_bin.write_bytes(b"fake-macho")

    def _clean_nac_env(self, overrides: dict[str, str]):
        base = {
            "SIDECAR_NAC_HELPER_BIN": str(self.helper),
            "SIDECAR_NAC_BINARY_PATH": "",
            "SIDECAR_NAC_MODE": "",
            "SIDECAR_NAC_ENGINE": "",
            "SIDECAR_NAC_OABS_FILE": "",
            "SIDECAR_NAC_OABS_EXPORT": "",
            "SIDECAR_NAC_OABS_CODE_FILE": "",
            "SIDECAR_NAC_OABS_CODE": "",
            "SIDECAR_NAC_OABS_ACCOUNT_KEY": "",
            "SIDECAR_NAC_HARDWARE_FILE": "",
            "SIDECAR_NAC_HARDWARE_JSON": "",
            "SIDECAR_NAC_XNU_LIB_PATH": "",
            "NAC_ALLOW_SHARED_HARDWARE_FALLBACK": "",
        }
        base.update(overrides)
        return mock.patch.dict(os.environ, base, clear=False)

    def test_pure_mode_ignores_missing_binary_path_and_forwards_metadata(self):
        captured: list[tuple[list[str], dict, dict]] = []

        def fake_run(cmd, input=None, env=None, **kw):
            captured.append((list(cmd), json.loads(input), dict(env)))
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout=json.dumps({
                    "available": True,
                    "engine": "pure",
                    "hardware_source": "oabs_export",
                    "validation_b64": base64.b64encode(b"\x01" * 517).decode("ascii"),
                    "product_name": "MacBookPro16,2",
                    "board_id": "Mac-5F9802EFE386AA28",
                    "os_build": "23G93",
                    "serial_number": "C02TEST1JHCC",
                    "platform_uuid": "11111111-2222-3333-4444-555555555555",
                }) + "\n",
                stderr="",
            )

        for mode_env in (
            {"SIDECAR_NAC_BINARY_PATH": "/nonexistent/IMDAppleServices"},  # default pure
            {"SIDECAR_NAC_MODE": "pure", "SIDECAR_NAC_BINARY_PATH": "/nonexistent/IMDAppleServices"},
            {"SIDECAR_NAC_ENGINE": "pure", "SIDECAR_NAC_BINARY_PATH": "/nonexistent/IMDAppleServices"},
        ):
            captured.clear()
            with self._clean_nac_env(mode_env), mock.patch.object(server.subprocess, "run", side_effect=fake_run):
                res = server.generate_account_nac("acct-pure", {})
            self.assertTrue(res["available"])
            self.assertEqual(res["engine"], "pure")
            self.assertEqual(res["hardware_source"], "oabs_export")
            self.assertEqual(res["platform_uuid"], "11111111-2222-3333-4444-555555555555")
            self.assertEqual(len(captured), 1)
            cmd, payload, env = captured[0]
            self.assertEqual(cmd, [str(self.helper)])
            self.assertEqual(payload["nac_mode"], "pure")
            self.assertEqual(payload["binary_path"], "")
            self.assertEqual(env["SIDECAR_NAC_MODE"], "pure")
            self.assertNotIn("NAC_BINARY_PATH", env)

    def test_native_and_legacy_never_fallback_silently_when_asset_missing(self):
        for env_overrides in (
            {"SIDECAR_NAC_MODE": "native", "SIDECAR_NAC_BINARY_PATH": ""},
            {"SIDECAR_NAC_MODE": "native", "SIDECAR_NAC_BINARY_PATH": "/missing/IMDAppleServices"},
            {"SIDECAR_NAC_MODE": "legacy", "SIDECAR_NAC_BINARY_PATH": "/missing/IMDAppleServices"},
            {"SIDECAR_NAC_ENGINE": "legacy", "SIDECAR_NAC_BINARY_PATH": ""},
        ):
            with self._clean_nac_env(env_overrides), \
                    mock.patch.object(server.subprocess, "run", side_effect=AssertionError("must not run")):
                res = server.generate_account_nac("acct-native-miss", {})
            self.assertEqual(res, {"available": False, "reason": "nac_asset_not_mounted", "engine": "native"})

        # Invalid mode fails closed without running helper.
        with self._clean_nac_env({"SIDECAR_NAC_MODE": "bogus"}), \
                mock.patch.object(server.subprocess, "run", side_effect=AssertionError("must not run")):
            res = server.generate_account_nac("acct-invalid-mode", {})
        self.assertEqual(res, {"available": False, "reason": "nac_mode_invalid"})

        # Native mode with asset mounted calls helper once; failure raises without falling back to pure.
        calls = 0

        def fail_native(cmd, input=None, env=None, **kw):
            nonlocal calls
            calls += 1
            payload = json.loads(input)
            self.assertEqual(payload["nac_mode"], "native")
            self.assertEqual(payload["binary_path"], str(self.native_bin))
            return subprocess.CompletedProcess(cmd, 1, stdout="", stderr="nac_native_sign_failed\n")

        with self._clean_nac_env({"SIDECAR_NAC_MODE": "native", "SIDECAR_NAC_BINARY_PATH": str(self.native_bin)}), \
                mock.patch.object(server.subprocess, "run", side_effect=fail_native):
            with self.assertRaises(RuntimeError) as cm:
                server.generate_account_nac("acct-native-fail", {})
        self.assertEqual(calls, 1)
        self.assertIn("nac_native_sign_failed", str(cm.exception))

    def test_auto_mode_switches_by_binary_existence(self):
        seen_modes: list[tuple[str, str]] = []

        def fake_run(cmd, input=None, env=None, **kw):
            payload = json.loads(input)
            seen_modes.append((payload["nac_mode"], payload["binary_path"]))
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout=json.dumps({
                    "available": True,
                    "engine": payload["nac_mode"],
                    "hardware_source": "oabs_export",
                    "validation_b64": base64.b64encode(b"\x02" * 517).decode("ascii"),
                }) + "\n",
                stderr="",
            )

        with self._clean_nac_env({"SIDECAR_NAC_MODE": "auto", "SIDECAR_NAC_BINARY_PATH": "/missing/IMD"}), \
                mock.patch.object(server.subprocess, "run", side_effect=fake_run):
            res_pure = server.generate_account_nac("acct-auto-pure", {})
        self.assertTrue(res_pure["available"])
        self.assertEqual(res_pure["engine"], "pure")

        with self._clean_nac_env({"SIDECAR_NAC_MODE": "auto", "SIDECAR_NAC_BINARY_PATH": str(self.native_bin)}), \
                mock.patch.object(server.subprocess, "run", side_effect=fake_run):
            res_native = server.generate_account_nac("acct-auto-native", {})
        self.assertTrue(res_native["available"])
        self.assertEqual(res_native["engine"], "native")
        self.assertEqual(seen_modes, [("pure", ""), ("native", str(self.native_bin))])

    def test_sensitive_oabs_code_and_pool_only_via_stdin_never_env_or_argv(self):
        oabs_secret = "OABS_SUPER_SECRET_EXPORT_BLOB_1234567890"
        code_secret = "ABCD-9876-EFGH-5432"
        pool_secret = json.dumps([{"serial_number": "C02POOL99999", "mlb": "C02901100J9L12345"}])

        oabs_file = pathlib.Path(self.tmp.name) / "oabs.txt"
        code_file = pathlib.Path(self.tmp.name) / "code.txt"
        pool_file = pathlib.Path(self.tmp.name) / "pool.json"
        oabs_file.write_text("OABS_FILE_OVERRIDE_BLOB_9999999999\n", encoding="utf-8")
        code_file.write_text("FILE-1111-CODE-2222\n", encoding="utf-8")
        pool_file.write_text(json.dumps({"serial_number": "C02FILE88888", "mlb": "C02901100J9L54321"}), encoding="utf-8")

        captured: list[tuple[list[str], dict, dict]] = []

        def fake_run(cmd, input=None, env=None, **kw):
            captured.append((list(cmd), json.loads(input), dict(env)))
            return subprocess.CompletedProcess(
                cmd, 0, stdout='{"available": false, "reason": "nac_oabs_invalid", "engine": "pure"}\n', stderr=""
            )

        forbidden_env_keys = (
            "SIDECAR_NAC_OABS_EXPORT",
            "SIDECAR_NAC_OABS_CODE",
            "SIDECAR_NAC_OABS_ACCOUNT_KEY",
            "SIDECAR_NAC_HARDWARE_JSON",
            "SIDECAR_NAC_OABS_FILE",
            "SIDECAR_NAC_OABS_CODE_FILE",
            "SIDECAR_NAC_HARDWARE_FILE",
            "SIDECAR_TOKEN",
        )

        # Case 1: env sources
        with self._clean_nac_env({
            "SIDECAR_NAC_MODE": "pure",
            "SIDECAR_NAC_OABS_EXPORT": oabs_secret,
            "SIDECAR_NAC_OABS_CODE": code_secret,
            "SIDECAR_NAC_OABS_ACCOUNT_KEY": "acct-stdin-env",
            "SIDECAR_NAC_HARDWARE_JSON": pool_secret,
            "SIDECAR_NAC_XNU_LIB_PATH": "/app/nac-cache/libxnu_io_enc.so",
            "NAC_ALLOW_SHARED_HARDWARE_FALLBACK": "1",
            "SIDECAR_TOKEN": "top-secret-token-value-123456",
        }), mock.patch.object(server.subprocess, "run", side_effect=fake_run):
            worker_env = server.build_worker_env(with_fence=False)
            for k in forbidden_env_keys:
                self.assertNotIn(k, worker_env)
            self.assertEqual(worker_env.get("SIDECAR_NAC_MODE"), "pure")
            self.assertEqual(worker_env.get("NAC_ALLOW_SHARED_HARDWARE_FALLBACK"), "1")
            server.generate_account_nac("acct-stdin-env", {})

        cmd1, payload1, env1 = captured[-1]
        self.assertEqual(cmd1, [str(self.helper)])
        self.assertEqual(payload1["oabs_export"], oabs_secret)
        self.assertEqual(payload1["oabs_code"], code_secret)
        self.assertEqual(payload1["hardware_pool"], [{"serial_number": "C02POOL99999", "mlb": "C02901100J9L12345"}])
        for k in forbidden_env_keys:
            self.assertNotIn(k, env1)
        env1_joined = "\n".join(f"{k}={v}" for k, v in env1.items())
        for needle in (oabs_secret, code_secret, "C02POOL99999", "top-secret-token-value-123456"):
            self.assertNotIn(needle, env1_joined)

        # Case 2: *_FILE overrides env and still stays stdin-only
        with self._clean_nac_env({
            "SIDECAR_NAC_MODE": "pure",
            "SIDECAR_NAC_OABS_FILE": str(oabs_file),
            "SIDECAR_NAC_OABS_EXPORT": oabs_secret,
            "SIDECAR_NAC_OABS_CODE_FILE": str(code_file),
            "SIDECAR_NAC_OABS_CODE": code_secret,
            "SIDECAR_NAC_HARDWARE_FILE": str(pool_file),
            "SIDECAR_NAC_HARDWARE_JSON": pool_secret,
        }), mock.patch.object(server.subprocess, "run", side_effect=fake_run):
            server.generate_account_nac("acct-stdin-file", {})

        _cmd2, payload2, env2 = captured[-1]
        self.assertEqual(payload2["oabs_export"], "OABS_FILE_OVERRIDE_BLOB_9999999999")
        self.assertEqual(payload2["oabs_code"], "FILE-1111-CODE-2222")
        self.assertEqual(payload2["hardware_pool"], [{"serial_number": "C02FILE88888", "mlb": "C02901100J9L54321"}])
        for k in forbidden_env_keys:
            self.assertNotIn(k, env2)

    def test_unavailable_reasons_return_200_and_stderr_is_redacted(self):
        # Structured unavailable reasons via stdout (rc=0) or stderr (rc=1) map cleanly to available=False.
        for code in (
            "nac_hardware_enc_unavailable",
            "nac_oabs_code_required",
            "nac_oabs_invalid",
            "nac_asset_not_mounted",
        ):
            proc_zero = subprocess.CompletedProcess(
                [str(self.helper)],
                0,
                stdout=json.dumps({"available": False, "reason": code, "engine": "pure"}) + "\n",
                stderr="",
            )
            with self._clean_nac_env({"SIDECAR_NAC_MODE": "pure"}), \
                    mock.patch.object(server.subprocess, "run", return_value=proc_zero):
                res = server.generate_account_nac("acct-unavail", {})
            self.assertEqual(res, {"available": False, "reason": code, "engine": "pure"})

            proc_nz = subprocess.CompletedProcess([str(self.helper)], 1, stdout="", stderr=code + "\n")
            with self._clean_nac_env({"SIDECAR_NAC_MODE": "pure"}), \
                    mock.patch.object(server.subprocess, "run", return_value=proc_nz):
                res_nz = server.generate_account_nac("acct-unavail-nz", {})
            self.assertEqual(res_nz, {"available": False, "reason": code, "engine": "pure"})

        # Sensitive stderr tokens must be stripped before raising / sending 502.
        leaky_stderr = (
            "nac_cert_fetch_failed OABS:YWJjZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXo= "
            "activation_code=ABCD-1234-EFGH-5678 serial=C02ZQ123MD6R "
            "mlb=C02901100J9L12345 11111111-2222-3333-4444-555555555555 "
            "socks5h://proxyuser:proxypass@198.51.100.9:1080 /secret/oabs.txt"
        )
        proc_fail = subprocess.CompletedProcess([str(self.helper)], 1, stdout="", stderr=leaky_stderr)
        with self._clean_nac_env({"SIDECAR_NAC_MODE": "pure"}), \
                mock.patch.object(server.subprocess, "run", return_value=proc_fail):
            with self.assertRaises(RuntimeError) as cm:
                server.generate_account_nac("acct-redact", {})
        msg = str(cm.exception)
        self.assertIn("nac_cert_fetch_failed", msg)
        for sensitive in (
            "YWJjZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXo=",
            "ABCD-1234-EFGH-5678",
            "C02ZQ123MD6R",
            "C02901100J9L12345",
            "11111111-2222-3333-4444-555555555555",
            "proxyuser:proxypass",
            "/secret/oabs.txt",
        ):
            self.assertNotIn(sensitive, msg)

        # Whitelisted codes up to 28 chars must survive sanitization intact; non-whitelisted text collapses to nac_helper_failed.
        self.assertEqual(server._sanitize_nac_stderr("nac_hardware_enc_unavailable"), "nac_hardware_enc_unavailable")
        self.assertEqual(server._sanitize_nac_stderr("err: nac_hardware_enc_unavailable"), "nac_hardware_enc_unavailable")
        self.assertEqual(server._sanitize_nac_stderr("nac_stdin_too_large"), "nac_stdin_too_large")
        self.assertEqual(server._sanitize_nac_stderr("/mac.oabs"), "nac_helper_failed")
        self.assertEqual(server._sanitize_nac_stderr("shortpass123"), "nac_helper_failed")
        self.assertEqual(server._sanitize_nac_stderr("open /mac.oabs failed: mysecret123"), "nac_helper_failed")

    def test_healthz_exposes_only_safe_nac_mode_and_ready_booleans(self):
        srv = server.BoundedThreadingHTTPServer(("127.0.0.1", 0), server.Handler, max_workers=2)
        t = threading.Thread(target=srv.serve_forever, daemon=True)
        t.start()
        self.addCleanup(lambda: (srv.shutdown(), srv.server_close()))

        def fetch_healthz() -> dict:
            s = socket.create_connection(srv.server_address, timeout=5)
            try:
                s.sendall(b"GET /healthz HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
                chunks = []
                while True:
                    chunk = s.recv(4096)
                    if not chunk:
                        break
                    chunks.append(chunk)
                raw = b"".join(chunks)
                _, _, body = raw.partition(b"\r\n\r\n")
                return json.loads(body.decode("utf-8"))
            finally:
                s.close()

        oabs_file = pathlib.Path(self.tmp.name) / "secret-oabs.txt"
        oabs_file.write_text("OABS_SECRET_TEXT\n", encoding="utf-8")

        cases = (
            (
                {
                    "SIDECAR_NAC_MODE": "pure",
                    "SIDECAR_NAC_BINARY_PATH": "/missing/IMDAppleServices",
                    "SIDECAR_NAC_OABS_FILE": str(oabs_file),
                },
                "pure",
                True,
            ),
            (
                {
                    "SIDECAR_NAC_MODE": "pure",
                    "SIDECAR_NAC_OABS_FILE": "/missing/secret-oabs.txt",
                },
                "pure",
                False,
            ),
            (
                {
                    "SIDECAR_NAC_MODE": "native",
                    "SIDECAR_NAC_BINARY_PATH": "/missing/IMDAppleServices",
                },
                "native",
                False,
            ),
            (
                {
                    "SIDECAR_NAC_MODE": "legacy",
                    "SIDECAR_NAC_BINARY_PATH": str(self.native_bin),
                },
                "native",
                True,
            ),
            (
                {
                    "SIDECAR_NAC_MODE": "auto",
                    "SIDECAR_NAC_BINARY_PATH": "/missing/IMDAppleServices",
                },
                "auto",
                True,
            ),
            (
                {
                    "SIDECAR_NAC_MODE": "unknown_mode",
                },
                "invalid",
                False,
            ),
        )

        for env_overrides, want_mode, want_ready in cases:
            with self.subTest(env=env_overrides), self._clean_nac_env(env_overrides):
                data = fetch_healthz()
                self.assertEqual(data.get("nac_mode"), want_mode)
                self.assertIs(data.get("nac_ready"), want_ready)
                serialized = json.dumps(data)
                for forbidden in (
                    str(self.helper),
                    str(self.native_bin),
                    str(oabs_file),
                    "OABS_SECRET_TEXT",
                    "IMDAppleServices",
                ):
                    self.assertNotIn(forbidden, serialized)

    def test_http_nac_endpoint_returns_200_unavailable_and_502_redacted(self):
        srv = server.BoundedThreadingHTTPServer(("127.0.0.1", 0), server.Handler, max_workers=2)
        t = threading.Thread(target=srv.serve_forever, daemon=True)
        t.start()
        self.addCleanup(lambda: (srv.shutdown(), srv.server_close()))

        def post_nac(account_key: str, body: dict) -> tuple[int, dict]:
            raw_body = json.dumps(body).encode("utf-8")
            s = socket.create_connection(srv.server_address, timeout=5)
            try:
                req = (
                    f"POST /v1/accounts/{account_key}/nac HTTP/1.1\r\n"
                    f"Host: localhost\r\n"
                    f"X-Sidecar-Token: test-shared-token-123456\r\n"
                    f"Content-Type: application/json\r\n"
                    f"Content-Length: {len(raw_body)}\r\n"
                    f"Connection: close\r\n\r\n"
                ).encode("ascii") + raw_body
                s.sendall(req)
                chunks = []
                while True:
                    chunk = s.recv(4096)
                    if not chunk:
                        break
                    chunks.append(chunk)
                head, _, payload = b"".join(chunks).partition(b"\r\n\r\n")
                status = int(head.split(b"\r\n", 1)[0].split()[1])
                return status, json.loads(payload.decode("utf-8"))
            finally:
                s.close()

        with mock.patch.object(server, "SHARED_TOKEN", "test-shared-token-123456"), \
                self._clean_nac_env({"SIDECAR_NAC_MODE": "pure"}):
            proc_unavail = subprocess.CompletedProcess(
                [str(self.helper)],
                0,
                stdout='{"available": false, "reason": "nac_oabs_code_required", "engine": "pure"}\n',
                stderr="",
            )
            with mock.patch.object(server.subprocess, "run", return_value=proc_unavail):
                status, data = post_nac("acct-http-200", {})
            self.assertEqual(status, 200)
            self.assertEqual(data, {"available": False, "reason": "nac_oabs_code_required", "engine": "pure"})

            proc_err = subprocess.CompletedProcess(
                [str(self.helper)],
                1,
                stdout="",
                stderr="nac_cert_fetch_failed OABS:SECRETBLOB12345678901234567890 serial=C02ZQ123MD6R socks5h://u:p@1.2.3.4:1080",
            )
            with mock.patch.object(server.subprocess, "run", return_value=proc_err):
                status, data = post_nac("acct-http-502", {})
            self.assertEqual(status, 502)
            self.assertEqual(data["error"], "nac_cert_fetch_failed")
            self.assertNotIn("SECRETBLOB", data["error"])
            self.assertNotIn("C02ZQ123MD6R", data["error"])
            self.assertNotIn("u:p@", data["error"])

            for raw_leak in ("/mac.oabs", "shortpass123"):
                proc_leak = subprocess.CompletedProcess([str(self.helper)], 1, stdout="", stderr=raw_leak)
                with mock.patch.object(server.subprocess, "run", return_value=proc_leak):
                    status, data = post_nac("acct-http-502-strict", {})
                self.assertEqual(status, 502)
                self.assertEqual(data, {"error": "nac_helper_failed"})
                self.assertNotIn(raw_leak, json.dumps(data))

    def test_pure_mode_never_forwards_xnu_lib_path_while_native_does(self):
        captured: list[tuple[dict, dict]] = []

        def fake_run(cmd, input=None, env=None, **kw):
            payload = json.loads(input)
            captured.append((payload, dict(env)))
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout=json.dumps({
                    "available": True,
                    "engine": payload["nac_mode"],
                    "hardware_source": "oabs_export" if payload["nac_mode"] == "pure" else "account_xnu",
                    "validation_b64": base64.b64encode(b"\x03" * 517).decode("ascii"),
                }) + "\n",
                stderr="",
            )

        bare_hw = {
            "serial_number": "C02BARE00001",
            "device_id": "11111111-2222-3333-4444-555555555555",
            "product_name": "MacBookPro16,2",
            "board_id": "Mac-5F9802EFE386AA28",
            "os_build": "23G93",
            "mlb": "C02901100J9L12345",
        }
        with self._clean_nac_env({
            "SIDECAR_NAC_MODE": "pure",
            "SIDECAR_NAC_XNU_LIB_PATH": "/app/nac-cache/libxnu_io_enc.so",
            "SIDECAR_NAC_OABS_EXPORT": "OABS_PURE_EXPORT_BLOB",
        }), mock.patch.object(server.subprocess, "run", side_effect=fake_run):
            res_pure = server.generate_account_nac("acct-pure-noxnu", {"hardware": bare_hw})
        self.assertTrue(res_pure["available"])
        self.assertEqual(res_pure["hardware_source"], "oabs_export")
        pure_payload, pure_env = captured[-1]
        self.assertNotIn("xnu_lib_path", pure_payload)
        self.assertNotIn("SIDECAR_NAC_XNU_LIB_PATH", pure_env)
        self.assertEqual(pure_payload["oabs_export"], "OABS_PURE_EXPORT_BLOB")

        with self._clean_nac_env({
            "SIDECAR_NAC_MODE": "native",
            "SIDECAR_NAC_BINARY_PATH": str(self.native_bin),
            "SIDECAR_NAC_XNU_LIB_PATH": "/app/nac-cache/libxnu_io_enc.so",
        }), mock.patch.object(server.subprocess, "run", side_effect=fake_run):
            res_native = server.generate_account_nac("acct-native-xnu", {"hardware": bare_hw})
        self.assertTrue(res_native["available"])
        native_payload, native_env = captured[-1]
        # Never allow stdin payload to control dlopen path; only trusted env passes it in native mode.
        self.assertNotIn("xnu_lib_path", native_payload)
        self.assertEqual(native_env.get("SIDECAR_NAC_XNU_LIB_PATH"), "/app/nac-cache/libxnu_io_enc.so")

    def test_nac_stdin_payload_over_5mib_returns_unavailable_without_502(self):
        oversized_challenge = "A" * (5 * 1024 * 1024 + 1024)
        with self._clean_nac_env({"SIDECAR_NAC_MODE": "pure"}), \
                mock.patch.object(server.subprocess, "run", side_effect=AssertionError("must not invoke helper")):
            res = server.generate_account_nac("acct-oversize", {"challenge_b64": oversized_challenge})
        self.assertEqual(res, {"available": False, "reason": "nac_oabs_invalid", "engine": "pure"})

    def test_process_oabs_account_binding_and_cross_account_protection(self):
        valid_b64 = base64.b64encode(b"\x04" * 517).decode("ascii")
        oabs_blob = "OABS_PROCESS_SHARED_GUARD_BLOB_001"
        oabs_code = "CODE-1111-2222-3333"

        def mock_nac_helper(cmd, input=None, env=None, **kw):
            payload = json.loads(input)
            self.assertNotIn("SIDECAR_NAC_OABS_ACCOUNT_KEY", env)
            hw = payload.get("hardware") or {}
            # Simulate Priority 1: per-account hardware with embedded 5 *_enc_hex
            if hw.get("serial_enc_hex"):
                return subprocess.CompletedProcess(
                    cmd,
                    0,
                    stdout=json.dumps({
                        "available": True,
                        "engine": "pure",
                        "hardware_source": "account_xnu",
                        "validation_b64": valid_b64,
                    }) + "\n",
                    stderr="",
                )
            # Simulate Priority 3: OABS export
            if payload.get("oabs_export"):
                return subprocess.CompletedProcess(
                    cmd,
                    0,
                    stdout=json.dumps({
                        "available": True,
                        "engine": "pure",
                        "hardware_source": "oabs_export",
                        "validation_b64": valid_b64,
                    }) + "\n",
                    stderr="",
                )
            # Fail closed when neither account hardware nor OABS is present
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout=json.dumps({
                    "available": False,
                    "engine": "pure",
                    "reason": "nac_hardware_enc_unavailable",
                }) + "\n",
                stderr="",
            )

        # 1) Single account binds process OABS on first success and reuses it on second call.
        # 2) Different account is rejected with nac_oabs_shared_disabled when fallback flag is unset.
        with self._clean_nac_env({
            "SIDECAR_NAC_MODE": "pure",
            "SIDECAR_NAC_OABS_EXPORT": oabs_blob,
            "SIDECAR_NAC_OABS_CODE": oabs_code,
        }), mock.patch.object(server.subprocess, "run", side_effect=mock_nac_helper):
            r1 = server.generate_account_nac("account-23", {})
            self.assertTrue(r1["available"])
            self.assertEqual(r1["hardware_source"], "oabs_export")

            r2 = server.generate_account_nac("account-23", {})
            self.assertTrue(r2["available"])
            self.assertEqual(r2["hardware_source"], "oabs_export")

            r_other = server.generate_account_nac("account-24", {})
            self.assertEqual(r_other, {"available": False, "reason": "nac_oabs_shared_disabled", "engine": "pure"})

            # 5a) account-24 with its own usable account_xnu hardware is NOT blocked by oabs_blocked_reason.
            r_own_hw = server.generate_account_nac("account-24", {"hardware": {"serial_enc_hex": "aa" * 17}})
            self.assertTrue(r_own_hw["available"])
            self.assertEqual(r_own_hw["hardware_source"], "account_xnu")

        # 3) Explicit NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1 allows second account to share process OABS.
        with self._clean_nac_env({
            "SIDECAR_NAC_MODE": "pure",
            "SIDECAR_NAC_OABS_EXPORT": oabs_blob,
            "SIDECAR_NAC_OABS_CODE": oabs_code,
            "NAC_ALLOW_SHARED_HARDWARE_FALLBACK": "1",
        }), mock.patch.object(server.subprocess, "run", side_effect=mock_nac_helper):
            r_shared = server.generate_account_nac("account-24", {})
            self.assertTrue(r_shared["available"])
            self.assertEqual(r_shared["hardware_source"], "oabs_export")

        # 4) Explicit SIDECAR_NAC_OABS_ACCOUNT_KEY allowlist (single & comma-separated).
        server._PROCESS_OABS_OWNERS.clear()
        with self._clean_nac_env({
            "SIDECAR_NAC_MODE": "pure",
            "SIDECAR_NAC_OABS_EXPORT": oabs_blob,
            "SIDECAR_NAC_OABS_CODE": oabs_code,
            "SIDECAR_NAC_OABS_ACCOUNT_KEY": "account-23, account-25",
        }), mock.patch.object(server.subprocess, "run", side_effect=mock_nac_helper):
            self.assertTrue(server.generate_account_nac("account-23", {})["available"])
            self.assertTrue(server.generate_account_nac("account-25", {})["available"])
            r_mismatch = server.generate_account_nac("account-24", {})
            self.assertEqual(r_mismatch, {"available": False, "reason": "nac_oabs_account_mismatch", "engine": "pure"})

            # 5b) account-24 with own account_xnu hardware still succeeds despite allowlist mismatch.
            r_own_hw2 = server.generate_account_nac("account-24", {"hardware": {"serial_enc_hex": "bb" * 17}})
            self.assertTrue(r_own_hw2["available"])
            self.assertEqual(r_own_hw2["hardware_source"], "account_xnu")

        # 6) Concurrent race: ownership is atomically reserved BEFORE delivering oabs_export to subprocess;
        # only one account ever receives oabs_export in stdin JSON, the other gets nac_oabs_shared_disabled.
        server._PROCESS_OABS_OWNERS.clear()
        start_gate = threading.Barrier(2)
        delivered_oabs_accounts: list[str] = []
        delivered_lock = threading.Lock()
        results: dict[str, dict] = {}

        def racing_helper(cmd, input=None, env=None, **kw):
            payload = json.loads(input)
            if payload.get("oabs_export"):
                with delivered_lock:
                    delivered_oabs_accounts.append(payload["account_key"])
                time.sleep(0.05)
                return subprocess.CompletedProcess(
                    cmd,
                    0,
                    stdout=json.dumps({
                        "available": True,
                        "engine": "pure",
                        "hardware_source": "oabs_export",
                        "validation_b64": valid_b64,
                    }) + "\n",
                    stderr="",
                )
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout=json.dumps({
                    "available": False,
                    "engine": "pure",
                    "reason": "nac_hardware_enc_unavailable",
                }) + "\n",
                stderr="",
            )

        def run_race(acct: str) -> None:
            start_gate.wait(timeout=5)
            results[acct] = server.generate_account_nac(acct, {})

        with self._clean_nac_env({
            "SIDECAR_NAC_MODE": "pure",
            "SIDECAR_NAC_OABS_EXPORT": "OABS_CONCURRENT_RACE_BLOB",
        }), mock.patch.object(server.subprocess, "run", side_effect=racing_helper):
            t1 = threading.Thread(target=run_race, args=("race-a",))
            t2 = threading.Thread(target=run_race, args=("race-b",))
            t1.start()
            t2.start()
            t1.join(timeout=5)
            t2.join(timeout=5)
        self.assertEqual(len(delivered_oabs_accounts), 1)
        winner = delivered_oabs_accounts[0]
        loser = "race-b" if winner == "race-a" else "race-a"
        self.assertTrue(results[winner]["available"])
        self.assertEqual(
            results[loser],
            {"available": False, "reason": "nac_oabs_shared_disabled", "engine": "pure"},
        )

        # 7) If the first reserving account fails or uses its own account_xnu, the reservation is released.
        server._PROCESS_OABS_OWNERS.clear()
        with self._clean_nac_env({
            "SIDECAR_NAC_MODE": "pure",
            "SIDECAR_NAC_OABS_EXPORT": "OABS_RELEASE_BLOB",
        }), mock.patch.object(server.subprocess, "run", side_effect=mock_nac_helper):
            r_xnu = server.generate_account_nac("acct-xnu", {"hardware": {"serial_enc_hex": "cc" * 17}})
            self.assertTrue(r_xnu["available"])
            self.assertEqual(r_xnu["hardware_source"], "account_xnu")
            r_oabs = server.generate_account_nac("acct-real-oabs", {})
            self.assertTrue(r_oabs["available"])
            self.assertEqual(r_oabs["hardware_source"], "oabs_export")

        # 8) Same-account concurrent A1 + A2 serialized inside _nac_slot while B races:
        # A1 fails and releases; then between queued A2 and racing B, ONLY ONE ever receives oabs_export in subprocess.
        server._PROCESS_OABS_OWNERS.clear()
        a1_entered = threading.Event()
        a1_release = threading.Event()
        second_wave_delivered: list[str] = []
        second_wave_lock = threading.Lock()
        a1_done = {"count": 0}
        wave_results: dict[str, dict] = {}

        def same_acct_race_helper(cmd, input=None, env=None, **kw):
            payload = json.loads(input)
            acct = payload["account_key"]
            has_oabs = bool(payload.get("oabs_export"))
            if acct == "acct-a" and a1_done["count"] == 0:
                a1_done["count"] = 1
                a1_entered.set()
                a1_release.wait(timeout=5)
                return subprocess.CompletedProcess(
                    cmd,
                    0,
                    stdout=json.dumps({
                        "available": False,
                        "engine": "pure",
                        "reason": "nac_unavailable",
                    }) + "\n",
                    stderr="",
                )
            if has_oabs:
                with second_wave_lock:
                    second_wave_delivered.append(acct)
                time.sleep(0.05)
                return subprocess.CompletedProcess(
                    cmd,
                    0,
                    stdout=json.dumps({
                        "available": True,
                        "engine": "pure",
                        "hardware_source": "oabs_export",
                        "validation_b64": valid_b64,
                    }) + "\n",
                    stderr="",
                )
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout=json.dumps({
                    "available": False,
                    "engine": "pure",
                    "reason": "nac_hardware_enc_unavailable",
                }) + "\n",
                stderr="",
            )

        with self._clean_nac_env({
            "SIDECAR_NAC_MODE": "pure",
            "SIDECAR_NAC_OABS_EXPORT": "OABS_SAME_ACCOUNT_SERIAL_BLOB",
        }), mock.patch.object(server.subprocess, "run", side_effect=same_acct_race_helper):
            t_a1 = threading.Thread(target=lambda: wave_results.setdefault("a1", server.generate_account_nac("acct-a", {})))
            t_a2 = threading.Thread(target=lambda: wave_results.setdefault("a2", server.generate_account_nac("acct-a", {})))
            t_b = threading.Thread(target=lambda: wave_results.setdefault("b", server.generate_account_nac("acct-b", {})))
            t_a1.start()
            self.assertTrue(a1_entered.wait(timeout=5))
            # Queue A2 on acct-a's _nac_slot while A1 holds it.
            t_a2.start()
            time.sleep(0.03)
            # Release A1 (fails -> releases reservation), and launch B concurrently.
            a1_release.set()
            t_b.start()
            t_a1.join(timeout=5)
            t_a2.join(timeout=5)
            t_b.join(timeout=5)

        self.assertEqual(wave_results["a1"]["available"], False)
        self.assertEqual(len(second_wave_delivered), 1)
        winner_acct = second_wave_delivered[0]
        if winner_acct == "acct-a":
            self.assertTrue(wave_results["a2"]["available"])
            self.assertEqual(wave_results["b"], {"available": False, "reason": "nac_oabs_shared_disabled", "engine": "pure"})
        else:
            self.assertTrue(wave_results["b"]["available"])
            self.assertEqual(wave_results["a2"], {"available": False, "reason": "nac_oabs_shared_disabled", "engine": "pure"})


class Wave1PackageFHardeningTest(unittest.TestCase):
    def test_bridge_target_allowlist_and_bounded_concurrency_503(self):
        # Allowlist rejects loopback, metadata, RFC1918, non-Apple domains, and non-443/5223 ports.
        for host, port, allow_5223 in [
            ("127.0.0.1", 443, False),
            ("169.254.169.254", 80, False),
            ("10.0.0.1", 443, False),
            ("evil.example", 443, False),
            ("apple.com.evil.example", 443, False),
            ("init.itunes.apple.com", 8443, False),
            ("17.57.144.23", 5223, False),
            ("192.0.2.1", 5223, True),
        ]:
            self.assertFalse(
                store_http._is_allowed_bridge_target(host, port, allow_5223=allow_5223, is_connect=True),
                f"expected target {host}:{port} (allow_5223={allow_5223}) to be denied",
            )
        for host, port, allow_5223 in [
            ("init.itunes.apple.com", 443, False),
            ("identity.ess.apple.com", 443, False),
            ("17.57.144.23", 5223, True),
            ("2620:149:a44:200::1", 5223, True),
        ]:
            self.assertTrue(
                store_http._is_allowed_bridge_target(host, port, allow_5223=allow_5223, is_connect=True),
                f"expected target {host}:{port} (allow_5223={allow_5223}) to be allowed",
            )

        # Bounded concurrency returns 503 when semaphore is exhausted.
        entered = threading.Event()
        release = threading.Event()

        class SlowHandler(socketserver.BaseRequestHandler):
            def handle(self) -> None:
                entered.set()
                release.wait(timeout=3.0)
                try:
                    self.request.sendall(b"OK")
                except OSError:
                    pass

        class TinyBoundedServer(store_http._SocksBridgeTCPServer):
            max_concurrent_conns = 1

        srv = TinyBoundedServer(("127.0.0.1", 0), SlowHandler)
        threading.Thread(target=srv.serve_forever, kwargs={"poll_interval": 0.02}, daemon=True).start()
        self.addCleanup(lambda: (release.set(), srv.shutdown(), srv.server_close()))

        c1 = socket.create_connection(("127.0.0.1", srv.server_address[1]), timeout=3.0)
        self.addCleanup(c1.close)
        self.assertTrue(entered.wait(timeout=2.0))

        with socket.create_connection(("127.0.0.1", srv.server_address[1]), timeout=3.0) as c2:
            resp = c2.recv(4096)
            self.assertIn(b"503 Service Unavailable", resp)

        release.set()
        self.assertEqual(c1.recv(16), b"OK")

    def test_bridge_monotonic_ports_null_callback_handle_release_and_lib_validation(self):
        import ctypes as C
        import hashlib
        import queue

        # 1. Verify Bridge.call isolates per-call ports so late response cannot poison next call,
        #    and kind==8 with callback==0 does not dereference NULL.
        dispatched_ports: list[int] = []
        backing_bufs: list = []

        # Bind the real post logic via Bridge.__init__ with fake CDLL.
        def make_fake_bridge():
            captured_cb = {}

            class _Fn:
                def __init__(self, fn):
                    self._fn = fn
                    self.argtypes = None
                    self.restype = None

                def __call__(self, *args):
                    return self._fn(*args)

            def _alloc(n: int) -> int:
                buf = C.create_string_buffer(max(1, int(n)))
                backing_bufs.append(buf)
                return C.addressof(buf)

            class MockCDLL:
                def __init__(self):
                    self.dec_calls: list[int] = []
                    self.inc_calls: list[int] = []
                    self.frb_get_rust_content_hash = _Fn(lambda: bridge.EXPECTED_CONTENT_HASH)
                    self.rust_vec_u8_new = _Fn(_alloc)
                    self.frb_pde_ffi_dispatcher_sync = _Fn(lambda *_args: None)
                    self.free_wire_sync_rust2dart_sse = _Fn(lambda *_args: None)
                    self.store_dart_post_cobject = _Fn(lambda cb: captured_cb.__setitem__("fn", cb))
                    self.frb_pde_ffi_dispatcher_primary = _Fn(self._primary)
                    setattr(
                        self,
                        "frbgen_bluebubbles_rust_arc_decrement_strong_count_RustOpaque_flutter_rust_bridgefor_generatedRustAutoOpaqueInnerFoo",
                        _Fn(lambda ptr: self.dec_calls.append(ptr)),
                    )
                    setattr(
                        self,
                        "frbgen_bluebubbles_rust_arc_increment_strong_count_RustOpaque_flutter_rust_bridgefor_generatedRustAutoOpaqueInnerFoo",
                        _Fn(lambda ptr: self.inc_calls.append(ptr)),
                    )

                def _primary(self, func, port, ptr, l1, l2):
                    dispatched_ports.append(int(port))
                    if len(dispatched_ports) == 2:
                        cb = captured_cb["fn"]
                        late_buf = C.create_string_buffer(b"\x00LATE_STALE")
                        late_obj = bridge.Object()
                        late_obj.kind = 8
                        late_obj.value.external.kind = 0
                        late_obj.value.external.length = len(b"\x00LATE_STALE")
                        late_obj.value.external.data = C.cast(late_buf, C.c_void_p)
                        late_obj.value.external.peer = None
                        late_obj.value.external.callback = None
                        cb(dispatched_ports[0], C.byref(late_obj))

                        fresh_buf = C.create_string_buffer(b"\x00FRESH_OK")
                        fresh_obj = bridge.Object()
                        fresh_obj.kind = 8
                        fresh_obj.value.external.kind = 0
                        fresh_obj.value.external.length = len(b"\x00FRESH_OK")
                        fresh_obj.value.external.data = C.cast(fresh_buf, C.c_void_p)
                        fresh_obj.value.external.peer = None
                        fresh_obj.value.external.callback = None
                        cb(dispatched_ports[1], C.byref(fresh_obj))

            mock_lib = MockCDLL()
            with mock.patch.object(bridge, "verify_library_sha256", return_value=pathlib.Path("/fake.so")), \
                mock.patch.object(bridge.C, "CDLL", return_value=mock_lib):
                return bridge.Bridge("/fake.so"), mock_lib

        real_br, mock_lib = make_fake_bridge()
        with self.assertRaises(queue.Empty):
            real_br.call(1, b"req1", timeout=0.05)
        self.assertEqual(real_br._pending, {})
        got = real_br.call(1, b"req2", timeout=1.0)
        self.assertEqual(got, b"FRESH_OK")
        self.assertEqual(dispatched_ports, [1, 2])

        # 2. Handle.close() decrements Rust Arc exactly once; consumed handle does not double-free.
        h = bridge.Handle(real_br, (0xCAFEBABE, 1), "Foo")
        h.pack(owned=False)
        self.assertEqual(mock_lib.inc_calls, [0xCAFEBABE])
        h.close()
        h.close()
        self.assertEqual(mock_lib.dec_calls, [0xCAFEBABE])

        h_owned = bridge.Handle(real_br, (0xDEADBEEF, 1), "Foo")
        h_owned.pack(owned=True)
        h_owned.close()
        self.assertEqual(mock_lib.dec_calls, [0xCAFEBABE])

        # 3. validate_shared_library_file rejects symlink, writable mode, and SHA-256 mismatch.
        with tempfile.TemporaryDirectory() as tmp:
            p = pathlib.Path(tmp) / "libtest.so"
            p.write_bytes(b"ELF_SYNTHETIC_PAYLOAD")
            p.chmod(0o600)
            good_sha = hashlib.sha256(p.read_bytes()).hexdigest()
            self.assertEqual(bridge.validate_shared_library_file(str(p), expected_sha256=good_sha), p.resolve())
            with self.assertRaises(RuntimeError):
                bridge.validate_shared_library_file(str(p), expected_sha256="0" * 64)
            link = pathlib.Path(tmp) / "link.so"
            link.symlink_to(p)
            with self.assertRaises(RuntimeError):
                bridge.validate_shared_library_file(str(link))
            p.chmod(0o666)
            with self.assertRaises(RuntimeError):
                bridge.validate_shared_library_file(str(p))

    def test_fence_c_fail_closed_on_port0_truncated_addrlen_and_unknown_family(self):
        gcc = shutil.which("gcc")
        if not gcc:
            self.skipTest("gcc is not installed")
        with tempfile.TemporaryDirectory() as tmp:
            fence_so = pathlib.Path(tmp) / "libfence.so"
            subprocess.run(
                [
                    gcc, "-Wall", "-Wextra", "-Werror", "-shared", "-fPIC", "-O2",
                    str(pathlib.Path(__file__).resolve().parent / "fence.c"),
                    "-o", str(fence_so), "-ldl", "-lpthread",
                ],
                check=True,
            )
            env = dict(os.environ)
            env["LD_PRELOAD"] = str(fence_so)
            env["SIDECAR_FENCE_BLOCK_NON_LOOPBACK"] = "1"
            probe = textwrap.dedent(
                """
                import ctypes, errno, socket, struct
                libc = ctypes.CDLL(None, use_errno=True)
                libc.connect.argtypes = [ctypes.c_int, ctypes.c_void_p, ctypes.c_uint32]
                libc.connect.restype = ctypes.c_int

                # 1) Non-loopback IPv4 with port==0 MUST be blocked with EACCES (never fail-open).
                s1 = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                err1 = s1.connect_ex(("8.8.8.8", 0))
                s1.close()
                assert err1 == errno.EACCES, f"port=0 non-loopback expected EACCES, got {err1}"

                # 2) Truncated addrlen MUST be blocked with EACCES.
                s2 = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                buf_trunc = ctypes.create_string_buffer(struct.pack("=HH", socket.AF_INET, 0))
                ctypes.set_errno(0)
                rc2 = libc.connect(s2.fileno(), buf_trunc, 4)
                e2 = ctypes.get_errno()
                s2.close()
                assert rc2 == -1 and e2 == errno.EACCES, f"truncated addr expected EACCES, got rc={rc2} errno={e2}"

                # 3) Unknown sa_family MUST be blocked with EACCES.
                s3 = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                buf_unk = ctypes.create_string_buffer(struct.pack("=H14s", 42, b"\\x00" * 14))
                ctypes.set_errno(0)
                rc3 = libc.connect(s3.fileno(), buf_unk, 16)
                e3 = ctypes.get_errno()
                s3.close()
                assert rc3 == -1 and e3 == errno.EACCES, f"unknown family expected EACCES, got rc={rc3} errno={e3}"

                # 4) Valid loopback 127.0.0.1 connect is still allowed by fence.
                srv = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                srv.bind(("127.0.0.1", 0))
                srv.listen(1)
                port = srv.getsockname()[1]
                c = socket.create_connection(("127.0.0.1", port), timeout=2.0)
                conn, _ = srv.accept()
                conn.close()
                c.close()
                srv.close()
                print("FENCE_OK")
                """
            )
            res = subprocess.run([sys.executable, "-c", probe], env=env, capture_output=True, text=True, timeout=10)
            self.assertEqual(res.returncode, 0, msg=f"stdout={res.stdout} stderr={res.stderr}")
            self.assertEqual(res.stdout.strip(), "FENCE_OK")

    def test_adi_worker_id_mismatch_closes_worker_and_require_proxy_fail_closed(self):
        with tempfile.TemporaryDirectory() as tmp:
            profile_dir = pathlib.Path(tmp) / "profile"
            profile_dir.mkdir()
            # require_proxy=True without proxy must fail closed before spawning.
            with self.assertRaises(server.ProxyRequiredError):
                server.ADIWorkerProcess(
                    profile_dir,
                    dict(DEVICE_BODY, require_proxy=True),
                )

            # Fake worker replying with mismatched req id must cause immediate close & error.
            fake_worker_script = pathlib.Path(tmp) / "fake_mismatch_worker.py"
            fake_worker_script.write_text(
                textwrap.dedent(
                    """
                    import json, sys
                    _ = sys.stdin.readline()
                    sys.stdout.write(json.dumps({"ready": True}) + "\\n")
                    sys.stdout.flush()
                    req = json.loads(sys.stdin.readline())
                    sys.stdout.write(json.dumps({"id": req["id"] + 999, "ok": True, "result": {}}) + "\\n")
                    sys.stdout.flush()
                    """
                ),
                encoding="utf-8",
            )
            w = server.ADIWorkerProcess(
                profile_dir,
                dict(DEVICE_BODY),
                worker_script=fake_worker_script,
            )
            self.addCleanup(lambda: w.close(force=True))
            with self.assertRaisesRegex(RuntimeError, "mismatch"):
                w.request("headers")
            self.assertFalse(w.alive())

    def test_handler_auth_before_semaphore_and_connection_close_on_unread_body(self):
        srv = server.BoundedThreadingHTTPServer(("127.0.0.1", 0), server.Handler)
        threading.Thread(target=srv.serve_forever, kwargs={"poll_interval": 0.02}, daemon=True).start()
        self.addCleanup(lambda: (srv.shutdown(), srv.server_close()))

        token = "s" * max(32, server.MIN_TOKEN_LENGTH)
        # Exhaust all _work_sem slots before sending an unauthenticated request.
        acquired = 0
        while srv._work_sem.acquire(blocking=False):
            acquired += 1
        try:
            with mock.patch.object(server, "SHARED_TOKEN", token):
                with socket.create_connection(("127.0.0.1", srv.server_address[1]), timeout=3.0) as s:
                    # Send headers with unread Content-Length body and no auth header.
                    s.sendall(
                        b"POST /v1/profiles/acct-1/headers HTTP/1.1\r\n"
                        b"Host: 127.0.0.1\r\n"
                        b"Content-Length: 64\r\n"
                        b"Connection: keep-alive\r\n\r\n"
                    )
                    resp = s.recv(4096)
                    self.assertIn(b"401 Unauthorized", resp)
                    self.assertIn(b"Connection: close", resp)
        finally:
            for _ in range(acquired):
                srv._work_sem.release()

    def test_bounded_subprocess_caps_output_and_kills_process_group_on_timeout(self):
        # Oversized stdout fails closed immediately instead of growing unboundedly in memory.
        with self.assertRaisesRegex(RuntimeError, "stdout exceeded"):
            server._run_bounded_subprocess(
                [sys.executable, "-c", "import sys; sys.stdout.write('A' * 4096)"],
                input_text="",
                env=dict(os.environ),
                timeout=5.0,
                max_stdout_bytes=128,
                max_stderr_bytes=128,
            )

        # Timeout kills entire process group (including grandchild sleeper).
        with tempfile.TemporaryDirectory() as tmp:
            pid_file = pathlib.Path(tmp) / "child.pid"
            script = textwrap.dedent(
                f"""
                import pathlib, subprocess, sys, time
                p = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(30)"])
                pathlib.Path({str(pid_file)!r}).write_text(str(p.pid), encoding="utf-8")
                time.sleep(30)
                """
            )
            with self.assertRaises(subprocess.TimeoutExpired):
                server._run_bounded_subprocess(
                    [sys.executable, "-c", script],
                    input_text="",
                    env=dict(os.environ),
                    timeout=0.35,
                )
            if pid_file.exists():
                child_pid = int(pid_file.read_text(encoding="utf-8").strip())
                time.sleep(0.1)
                with self.assertRaises(ProcessLookupError):
                    os.kill(child_pid, 0)

    def test_close_all_skips_busy_workers_and_delete_profile_surfaces_errors(self):
        with tempfile.TemporaryDirectory() as tmp:
            mgr = server.SidecarManager(data_dir=pathlib.Path(tmp), max_adi_workers=4)
            idle_w = FakeWorker(DEVICE_BODY)
            busy_w = FakeWorker(DEVICE_BODY)
            busy_w.busy = True
            mgr._workers["idle-1"] = idle_w
            mgr._workers["busy-1"] = busy_w
            mgr.close_all()
            self.assertEqual(idle_w.closed_force, False)
            self.assertIsNone(busy_w.closed_force)

            prof = mgr.data_dir / "acct-err"
            prof.mkdir(parents=True, exist_ok=True)
            with mock.patch.object(server.shutil, "rmtree", side_effect=PermissionError("denied")):
                with self.assertRaises(PermissionError):
                    mgr.delete_profile("acct-err")

    def test_store_http_never_replays_non_idempotent_post_and_enforces_require_proxy(self):
        # require_proxy=True without proxy fails closed.
        with self.assertRaises(store_http.StoreRequestRejectedError):
            store_http.execute_store_http(
                {
                    "method": "GET",
                    "url": "https://init.itunes.apple.com/bag.xml",
                    "require_proxy": True,
                }
            )

        pool = store_http._StoreHTTPConnectionPool(max_total=4, max_per_key=2, idle_ttl_sec=5.0)
        self.addCleanup(pool.close_all)
        dials = {"count": 0}
        stop_ev = threading.Event()
        self.addCleanup(stop_ev.set)

        def make_peer(responses: list[bytes]):
            a, b = socket.socketpair()
            a.settimeout(3.0)
            b.settimeout(3.0)

            def serve():
                try:
                    for raw_resp in responses:
                        req = b""
                        while b"\r\n\r\n" not in req:
                            chunk = b.recv(4096)
                            if not chunk:
                                return
                            req += chunk
                        if raw_resp == b"DROP":
                            return
                        b.sendall(raw_resp)
                    stop_ev.wait(5.0)
                finally:
                    b.close()

            threading.Thread(target=serve, daemon=True).start()
            return a

        ok_resp = b"HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
        scripts = [
            [ok_resp, b"DROP"],  # 1st GET populates keep-alive pool; 2nd POST gets dropped after send!
            [ok_resp],           # MUST NOT be dialed for POST replay!
        ]

        def fake_dial(host, port, proxy_spec, remaining):
            idx = dials["count"]
            dials["count"] += 1
            return make_peer(scripts[idx])

        # Warm the pooled keep-alive connection with a GET.
        r1 = store_http.execute_store_http(
            {
                "method": "GET",
                "url": "https://init.itunes.apple.com/bag.xml",
                "account_key": "acct-post",
                "direct_egress": True,
            },
            dial_tls_fn=fake_dial,
            conn_pool=pool,
        )
        self.assertEqual(r1["status"], 200)
        self.assertEqual(dials["count"], 1)

        # POST on pooled conn drops after headers sent -> must NOT replay on a second connection.
        with self.assertRaises(store_http.StoreTransportError):
            store_http.execute_store_http(
                {
                    "method": "POST",
                    "url": "https://init.itunes.apple.com/submit",
                    "body_b64": base64.b64encode(b"mutation-payload").decode("ascii"),
                    "account_key": "acct-post",
                    "direct_egress": True,
                },
                dial_tls_fn=fake_dial,
                conn_pool=pool,
            )
        self.assertEqual(dials["count"], 1, "non-idempotent POST must not be replayed after sending headers")

    def test_sap_worker_blocking_io_retry_timeout_isolation_and_require_proxy(self):
        # 1. require_proxy=True without proxy fails closed.
        sap_pool = store_sap.SAPSignerPool(max_workers=1, max_signers_per_worker=2)
        self.addCleanup(sap_pool.close)
        with self.assertRaises(store_http.StoreRequestRejectedError):
            sap_pool.sign(
                {
                    "hardware_hex": "AABBCCDDEEFF",
                    "setup_url": "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/signSapSetup",
                    "cert_url": "https://static.ips.apple.com/sap/cert.plist",
                    "body_b64": base64.b64encode(b"hi").decode("ascii"),
                    "require_proxy": True,
                }
            )

        # 2. _build_env injects LD_PRELOAD + SIDECAR_FENCE_BLOCK_NON_LOOPBACK when fence exists.
        with tempfile.TemporaryDirectory() as tmp:
            fake_fence = pathlib.Path(tmp) / "libfence.so"
            fake_fence.write_bytes(b"fence")
            w_env = store_sap.SAPSignerWorker(fence_path=str(fake_fence), block_non_loopback=True)
            env = w_env._build_env(block_non_loopback=True, require_fence=True)
            self.assertEqual(env["LD_PRELOAD"], str(fake_fence))
            self.assertEqual(env["SIDECAR_FENCE_BLOCK_NON_LOOPBACK"], "1")

            # Missing fence when require_fence=True fails closed.
            w_missing = store_sap.SAPSignerWorker(fence_path=str(pathlib.Path(tmp) / "missing.so"))
            with self.assertRaises(store_http.StoreTransportError):
                w_missing._build_env(block_non_loopback=True, require_fence=True)

            # 3. BlockingIOError during stdin write retries cleanly, and single-request timeout does NOT kill
            #    shared worker with another concurrent in-flight signing request.
            fake_bin = pathlib.Path(tmp) / "fake_sap_bin.py"
            fake_bin.write_text(
                "#!/usr/bin/env python3\n"
                + textwrap.dedent(
                    """
                    import base64, json, sys, threading, time
                    sys.stdout.write(json.dumps({"ready": True}) + "\\n")
                    sys.stdout.flush()
                    lock = threading.Lock()
                    def handle(req):
                        if req.get("op") == "shutdown":
                            with lock:
                                sys.stdout.write(json.dumps({"id": req["id"], "ok": True}) + "\\n")
                                sys.stdout.flush()
                            return
                        body = base64.b64decode(req["body_b64"])
                        if body == b"slow":
                            time.sleep(0.55)
                        else:
                            time.sleep(0.25)
                        with lock:
                            sys.stdout.write(json.dumps({
                                "id": req["id"],
                                "ok": True,
                                "signature_b64": base64.b64encode(b"sig:" + body).decode("ascii"),
                            }) + "\\n")
                            sys.stdout.flush()
                    for line in sys.stdin:
                        req = json.loads(line)
                        if req.get("op") == "shutdown":
                            handle(req)
                            break
                        threading.Thread(target=handle, args=(req,), daemon=True).start()
                    """
                ),
                encoding="utf-8",
            )
            fake_bin.chmod(0o755)
            worker = store_sap.SAPSignerWorker(
                binary_path=str(fake_bin),
                max_signers_per_worker=4,
                fence_path="",
            )
            self.addCleanup(worker.close)

            # Inject a transient BlockingIOError on the first os.write call.
            real_os_write = os.write
            injected = {"done": False}

            def flaky_write(fd, data):
                if not injected["done"] and worker._proc is not None and worker._proc.stdin and fd == worker._proc.stdin.fileno():
                    injected["done"] = True
                    raise BlockingIOError(errno.EAGAIN, "try again")
                return real_os_write(fd, data)

            results: dict[str, object] = {}

            def run_req(name: str, body: bytes, timeout_ms: int):
                try:
                    results[name] = worker.sign(
                        {
                            "hardware_hex": "AABBCCDDEEFF",
                            "setup_url": "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/signSapSetup",
                            "cert_url": "https://static.ips.apple.com/sap/cert.plist",
                            "body_b64": base64.b64encode(body).decode("ascii"),
                            "timeout_ms": timeout_ms,
                        },
                        deadline=time.monotonic() + (timeout_ms / 1000.0),
                    )
                except Exception as exc:
                    results[name] = exc

            with mock.patch.object(store_sap.os, "write", side_effect=flaky_write):
                t_slow = threading.Thread(target=run_req, args=("slow", b"slow", 120))
                t_fast = threading.Thread(target=run_req, args=("fast", b"fast", 3000))
                t_slow.start()
                time.sleep(0.03)
                t_fast.start()
                t_slow.join(timeout=5.0)
                t_fast.join(timeout=5.0)

            self.assertTrue(injected["done"])
            self.assertIsInstance(results.get("slow"), store_http.StoreTimeoutError)
            self.assertEqual(
                results.get("fast"),
                {"signature_b64": base64.b64encode(b"sig:fast").decode("ascii")},
            )
            self.assertTrue(worker.alive(), "shared SAP worker must survive single-request timeout while peer is active")

    def test_validate_hw_info_plist_and_atomic_write_bytes(self):
        hp = bridge.normalize_hardware_profile(None)
        dev_id = "11111111-2222-3333-4444-555555555555"
        good_plist = {
            "os_config": {
                "device_id": dev_id,
                "os_version": hp["os_version"],
                "helper_user_agent": hp["helper_user_agent"],
                "helper_version": hp["helper_version"],
                "inner": {
                    "product_name": hp["model_identifier"],
                    "mac_address": b"\x38\xf9\xd3\x11\x22\x33",
                    "platform_serial_number": "C02TESTSERIAL",
                    "platform_uuid": dev_id,
                    "root_disk_uuid": dev_id,
                    "board_id": hp["board_id"],
                    "os_build_num": hp["os_build"],
                },
            }
        }
        # Valid nested hw_info.plist passes without raising.
        bridge.validate_hw_info_plist(
            good_plist,
            mac_address=b"\x38\xf9\xd3\x11\x22\x33",
            serial="C02TESTSERIAL",
            device_id=dev_id,
            hardware_profile=hp,
            explicit_profile=True,
            identity_version=0,
        )
        # Wrong os_build_num type (bool) or mismatched MAC/board_id must raise RuntimeError.
        bad_bool = {
            "os_config": {
                **good_plist["os_config"],
                "inner": {**good_plist["os_config"]["inner"], "os_build_num": True},
            }
        }
        with self.assertRaises(RuntimeError):
            bridge.validate_hw_info_plist(
                bad_bool,
                mac_address=b"\x38\xf9\xd3\x11\x22\x33",
                serial="C02TESTSERIAL",
                device_id=dev_id,
                hardware_profile=hp,
                explicit_profile=True,
                identity_version=0,
            )
        bad_mac = {
            "os_config": {
                **good_plist["os_config"],
                "inner": {**good_plist["os_config"]["inner"], "mac_address": b"\x00\x11\x22\x33\x44\x55"},
            }
        }
        with self.assertRaises(RuntimeError):
            bridge.validate_hw_info_plist(
                bad_mac,
                mac_address=b"\x38\xf9\xd3\x11\x22\x33",
                serial="C02TESTSERIAL",
                device_id=dev_id,
                hardware_profile=hp,
                explicit_profile=True,
                identity_version=0,
            )

        # atomic_write_bytes writes atomically with mode 0600 and leaves no temporary files.
        with tempfile.TemporaryDirectory() as tmp:
            target = pathlib.Path(tmp) / "state.plist"
            bridge.atomic_write_bytes(target, b"first-version")
            bridge.atomic_write_bytes(target, b"second-version")
            self.assertEqual(target.read_bytes(), b"second-version")
            self.assertEqual(target.stat().st_mode & 0o777, 0o600)
            self.assertEqual([p.name for p in pathlib.Path(tmp).iterdir()], ["state.plist"])


class Wave1Package5SidecarPolishTest(unittest.TestCase):
    def test_sap_pool_concurrent_direct_and_proxy_cold_start_no_mode_busy(self):
        with tempfile.TemporaryDirectory() as tmp:
            fake_fence = pathlib.Path(tmp) / "libfence.so"
            fake_fence.write_bytes(b"fence")
            fake_bin = pathlib.Path(tmp) / "fake_sap_cold.py"
            fake_bin.write_text(
                "#!/usr/bin/env python3\n"
                + textwrap.dedent(
                    """
                    import base64, json, os, sys, time
                    time.sleep(0.08)
                    sys.stdout.write(json.dumps({"ready": True}) + "\\n")
                    sys.stdout.flush()
                    mode = os.environ.get("SIDECAR_FENCE_BLOCK_NON_LOOPBACK", "0")
                    for line in sys.stdin:
                        req = json.loads(line)
                        if req.get("op") == "shutdown":
                            sys.stdout.write(json.dumps({"id": req["id"], "ok": True}) + "\\n")
                            sys.stdout.flush()
                            break
                        time.sleep(0.05)
                        tag = f"mode={mode}|pid={os.getpid()}|pk={req.get('proxy_cache_key', '')}".encode("utf-8")
                        sys.stdout.write(json.dumps({
                            "id": req["id"],
                            "ok": True,
                            "signature_b64": base64.b64encode(tag).decode("ascii"),
                        }) + "\\n")
                        sys.stdout.flush()
                    """
                ),
                encoding="utf-8",
            )
            fake_bin.chmod(0o755)

            class FakeBridgePool:
                def acquire(self, proxy_url, upstream_proxy_url=None, *, allow_5223=False, force_bridge=False):
                    return store_http.SocksBridgeLease(
                        None,
                        "fake-sap-key",
                        "http://127.0.0.1:41999",
                        bridged=True,
                    )

            def fake_popen(cmd, **kwargs):
                env = dict(kwargs.get("env") or {})
                # Strip synthetic LD_PRELOAD so python3 can run in test sandbox, keeping mode env var intact.
                env.pop("LD_PRELOAD", None)
                kwargs["env"] = env
                return subprocess.Popen(cmd, **kwargs)

            with mock.patch.dict(os.environ, {"SIDECAR_FENCE_PATH": str(fake_fence)}):
                pool = store_sap.SAPSignerPool(
                    binary_path=str(fake_bin),
                    max_workers=2,
                    max_signers_per_worker=2,
                    bridge_pool=FakeBridgePool(),
                    popen_factory=fake_popen,
                )
            self.addCleanup(pool.close)

            barrier = threading.Barrier(2)
            results: dict[str, object] = {}

            def run_sign(label: str, extra: dict):
                try:
                    barrier.wait(timeout=3.0)
                    payload = {
                        "hardware_hex": "AABBCCDDEEFF",
                        "setup_url": "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/signSapSetup",
                        "cert_url": "https://static.ips.apple.com/sap/cert.plist",
                        "body_b64": base64.b64encode(label.encode("ascii")).decode("ascii"),
                    }
                    payload.update(extra)
                    results[label] = pool.sign(payload)
                except Exception as exc:
                    results[label] = exc

            t_direct = threading.Thread(target=run_sign, args=("direct", {"direct_egress": True}))
            t_proxy = threading.Thread(
                target=run_sign,
                args=("proxy", {"proxy_url": "http://10.0.0.9:8080", "require_proxy": True}),
            )
            t_direct.start()
            t_proxy.start()
            t_direct.join(timeout=10.0)
            t_proxy.join(timeout=10.0)

            self.assertIsInstance(results.get("direct"), dict, msg=f"direct failed: {results.get('direct')!r}")
            self.assertIsInstance(results.get("proxy"), dict, msg=f"proxy failed: {results.get('proxy')!r}")
            direct_tag = base64.b64decode(results["direct"]["signature_b64"]).decode("utf-8")
            proxy_tag = base64.b64decode(results["proxy"]["signature_b64"]).decode("utf-8")
            self.assertIn("mode=0|", direct_tag)
            self.assertIn("mode=1|", proxy_tag)
            self.assertIn("pk=|http://10.0.0.9:8080", proxy_tag)
            direct_pid = direct_tag.split("|")[1]
            proxy_pid = proxy_tag.split("|")[1]
            self.assertNotEqual(direct_pid, proxy_pid)
            for slot in pool._slots:
                self.assertEqual(slot.busy, 0)
                self.assertIsNone(slot.reserved_mode)

    def test_store_http_tls_context_singleton_reuse(self):
        with mock.patch.object(store_http, "_DEFAULT_TLS_CTX", None), \
            mock.patch.object(store_http, "_DEFAULT_PROXY_TLS_CTX", None), \
            mock.patch.object(store_http.ssl, "create_default_context", wraps=store_http.ssl.create_default_context) as spy_ctx:
            barrier = threading.Barrier(4)
            got_default: list[object] = []
            got_proxy: list[object] = []

            def worker(idx: int):
                barrier.wait(timeout=3.0)
                if idx % 2 == 0:
                    got_default.append(store_http._default_tls_context())
                else:
                    got_proxy.append(store_http._default_proxy_tls_context())

            threads = [threading.Thread(target=worker, args=(i,)) for i in range(4)]
            for t in threads:
                t.start()
            for t in threads:
                t.join(timeout=5.0)

            self.assertEqual(len(got_default), 2)
            self.assertEqual(len(got_proxy), 2)
            self.assertIs(got_default[0], got_default[1])
            self.assertIs(got_proxy[0], got_proxy[1])
            self.assertIsNot(got_default[0], got_proxy[0])
            self.assertIs(store_http._default_tls_context(), got_default[0])
            self.assertIs(store_http._default_proxy_tls_context(), got_proxy[0])
            self.assertEqual(spy_ctx.call_count, 2)

    def test_nac_worker_pool_signing_mode_isolation_and_recovery(self):
        with tempfile.TemporaryDirectory() as tmp:
            fake_fence = pathlib.Path(tmp) / "libfence.so"
            fake_fence.write_bytes(b"fence")
            fake_nac = pathlib.Path(tmp) / "fake_nac_worker.py"
            fake_nac.write_text(
                "#!/usr/bin/env python3\n"
                + textwrap.dedent(
                    """
                    import base64, json, os, sys, time
                    if len(sys.argv) < 2 or sys.argv[1] != "--worker":
                        sys.stderr.write("nac_helper_failed\\n")
                        sys.exit(2)
                    time.sleep(0.05)
                    sys.stdout.write(json.dumps({"ready": True}) + "\\n")
                    sys.stdout.flush()
                    fenced = os.environ.get("SIDECAR_FENCE_BLOCK_NON_LOOPBACK", "0")
                    seq = 0
                    for line in sys.stdin:
                        req = json.loads(line)
                        if req.get("op") == "shutdown":
                            sys.stdout.write(json.dumps({"id": req["id"], "ok": True}) + "\\n")
                            sys.stdout.flush()
                            break
                        if req.get("account_key") == "acct-crash":
                            sys.exit(1)
                        seq += 1
                        time.sleep(0.04)
                        meta = {
                            "pid": os.getpid(),
                            "seq": seq,
                            "fenced": fenced,
                            "proxy_url": req.get("proxy_url", ""),
                            "proxy_cache_key": req.get("proxy_cache_key", ""),
                            "account_key": req.get("account_key", ""),
                        }
                        sys.stdout.write(json.dumps({
                            "id": req["id"],
                            "ok": True,
                            "available": True,
                            "engine": req.get("nac_mode", "pure"),
                            "hardware_source": "account_xnu",
                            "validation_b64": base64.b64encode(json.dumps(meta).encode("utf-8")).decode("ascii"),
                        }) + "\\n")
                        sys.stdout.flush()
                    """
                ),
                encoding="utf-8",
            )
            fake_nac.chmod(0o755)

            bridge_calls: list[bool] = []

            class FakeBridgePool:
                def acquire(self, proxy_url, upstream_proxy_url=None, *, allow_5223=False, force_bridge=False):
                    bridge_calls.append(bool(force_bridge))
                    return store_http.SocksBridgeLease(
                        None,
                        "fake-nac-key",
                        "http://127.0.0.1:42111",
                        bridged=True,
                    )

            def fake_popen(cmd, **kwargs):
                env = dict(kwargs.get("env") or {})
                env.pop("LD_PRELOAD", None)
                kwargs["env"] = env
                return subprocess.Popen(cmd, **kwargs)

            pool = server.NACSignerPool(
                max_workers=2,
                max_concurrent_per_worker=2,
                popen_factory=fake_popen,
                fence_path=str(fake_fence),
            )
            self.addCleanup(pool.close)

            clean_env = {
                "SIDECAR_NAC_MODE": "pure",
                "SIDECAR_NAC_HELPER_BIN": str(fake_nac),
                "SIDECAR_NAC_BINARY_PATH": "",
                "SIDECAR_NAC_OABS_EXPORT": "",
                "SIDECAR_NAC_OABS_FILE": "",
                "SIDECAR_NAC_OABS_CODE": "",
                "SIDECAR_NAC_OABS_CODE_FILE": "",
                "SIDECAR_NAC_HARDWARE_JSON": "",
                "SIDECAR_NAC_HARDWARE_FILE": "",
                "SIDECAR_NAC_WORKER_POOL": "1",
            }
            with mock.patch.dict(os.environ, clean_env, clear=False), \
                mock.patch.object(server, "FENCE_PATH", str(fake_fence)), \
                mock.patch.object(server, "EGRESS_PROXY", ""), \
                mock.patch.object(server, "UPSTREAM_PROXY", ""):
                # 1. Concurrent direct + proxy cold start: isolated workers, no mode_busy, force_bridge=True.
                barrier = threading.Barrier(2)
                out: dict[str, object] = {}

                def run_nac(name: str, acct: str, body: dict):
                    try:
                        barrier.wait(timeout=3.0)
                        out[name] = server.generate_account_nac(
                            acct,
                            body,
                            bridge_pool=FakeBridgePool(),
                            nac_pool=pool,
                        )
                    except Exception as exc:
                        out[name] = exc

                t1 = threading.Thread(target=run_nac, args=("direct", "acct-d1", {"direct_egress": True}))
                t2 = threading.Thread(
                    target=run_nac,
                    args=("proxy", "acct-p1", {"proxy_url": "http://10.1.2.3:8080", "require_proxy": True}),
                )
                t1.start()
                t2.start()
                t1.join(timeout=10.0)
                t2.join(timeout=10.0)

                self.assertIsInstance(out.get("direct"), dict, msg=f"direct failed: {out.get('direct')!r}")
                self.assertIsInstance(out.get("proxy"), dict, msg=f"proxy failed: {out.get('proxy')!r}")
                d_meta = json.loads(base64.b64decode(out["direct"]["validation_b64"]).decode("utf-8"))
                p_meta = json.loads(base64.b64decode(out["proxy"]["validation_b64"]).decode("utf-8"))
                self.assertEqual(d_meta["fenced"], "0")
                self.assertEqual(d_meta["proxy_url"], "")
                self.assertEqual(p_meta["fenced"], "1")
                self.assertEqual(p_meta["proxy_url"], "http://127.0.0.1:42111")
                self.assertTrue(len(p_meta["proxy_cache_key"]) == 32)
                self.assertNotEqual(d_meta["pid"], p_meta["pid"])
                self.assertEqual(bridge_calls, [True])

                # 2. Second direct call reuses exact same persistent worker PID (seq increments to 2).
                r_reuse = server.generate_account_nac("acct-d2", {"direct_egress": True}, nac_pool=pool)
                d_meta2 = json.loads(base64.b64decode(r_reuse["validation_b64"]).decode("utf-8"))
                self.assertEqual(d_meta2["pid"], d_meta["pid"])
                self.assertEqual(d_meta2["seq"], 2)

                # 3. Worker crash fails cleanly and subsequent call transparently respawns a healthy PID.
                with self.assertRaises(RuntimeError):
                    server.generate_account_nac("acct-crash", {"direct_egress": True}, nac_pool=pool)
                r_recovered = server.generate_account_nac("acct-d3", {"direct_egress": True}, nac_pool=pool)
                d_meta3 = json.loads(base64.b64decode(r_recovered["validation_b64"]).decode("utf-8"))
                self.assertNotEqual(d_meta3["pid"], d_meta["pid"])
                self.assertEqual(d_meta3["seq"], 1)

                # 4. require_proxy=True with missing libfence.so fails closed.
                pool_no_fence = server.NACSignerPool(
                    max_workers=1,
                    max_concurrent_per_worker=1,
                    popen_factory=fake_popen,
                    fence_path=str(pathlib.Path(tmp) / "missing_fence.so"),
                )
                self.addCleanup(pool_no_fence.close)
                with self.assertRaisesRegex(RuntimeError, "nac_fence_missing"):
                    server.generate_account_nac(
                        "acct-nofence",
                        {"proxy_url": "http://10.1.2.3:8080", "require_proxy": True},
                        bridge_pool=FakeBridgePool(),
                        nac_pool=pool_no_fence,
                    )

    def test_shared_library_sha256_metadata_cache_and_legacy_profile_consistency(self):
        import hashlib

        # 1. Verify LEGACY_HARDWARE_PROFILE is self-consistent (macOS 14.6.1 / 23G93 / 2000 / Darwin 23.6.0).
        self.assertEqual(bridge.LEGACY_HARDWARE_PROFILE["os_version"], "14.6.1")
        self.assertEqual(bridge.LEGACY_HARDWARE_PROFILE["os_build"], "23G93")
        self.assertEqual(bridge.LEGACY_HARDWARE_PROFILE["os_build_num"], 2000)
        self.assertIn("Darwin/23.6.0", bridge.LEGACY_HARDWARE_PROFILE["helper_user_agent"])

        # 2. Verify .so SHA-256 metadata cache avoids re-hashing unchanged file and invalidates immediately on change.
        with tempfile.TemporaryDirectory() as tmp:
            so_path = pathlib.Path(tmp) / "libbluebubbles.so"
            payload_v1 = b"ELF_V1_" + b"A" * 4096
            so_path.write_bytes(payload_v1)
            so_path.chmod(0o600)
            sha_v1 = hashlib.sha256(payload_v1).hexdigest()

            with bridge._VERIFIED_SO_CACHE_LOCK:
                bridge._VERIFIED_SO_CACHE.clear()
            with server._VERIFIED_LIBRARY_META_LOCK:
                server._VERIFIED_LIBRARY_META.clear()

            with mock.patch.object(bridge, "_file_sha256_chunked", wraps=bridge._file_sha256_chunked) as spy_hash:
                fp1 = server.verify_and_record_library(str(so_path), expected_sha256=sha_v1)
                self.assertEqual(spy_hash.call_count, 1)
                self.assertEqual(server._VERIFIED_LIBRARY_META[fp1[0]], fp1)

                # Repeated checks hit cache without re-reading the file.
                self.assertEqual(bridge.validate_shared_library_file(str(so_path), expected_sha256=sha_v1), so_path.resolve())
                fp2 = server.verify_and_record_library(str(so_path), expected_sha256=sha_v1)
                self.assertEqual(fp2, fp1)
                self.assertEqual(spy_hash.call_count, 1)

                # Mutate file content & mtime -> cache MUST miss and immediately detect mismatch.
                payload_v2 = b"ELF_V2_" + b"B" * 4096
                so_path.write_bytes(payload_v2)
                st = so_path.stat()
                os.utime(so_path, ns=(st.st_atime_ns, st.st_mtime_ns + 5_000_000))
                with self.assertRaisesRegex(RuntimeError, "SHA-256 mismatch"):
                    server.verify_and_record_library(str(so_path), expected_sha256=sha_v1)
                self.assertEqual(spy_hash.call_count, 2)

                # Validating against new hash recomputes once and caches new fingerprint.
                sha_v2 = hashlib.sha256(payload_v2).hexdigest()
                fp3 = server.verify_and_record_library(str(so_path), expected_sha256=sha_v2)
                self.assertNotEqual(fp3, fp1)
                self.assertEqual(spy_hash.call_count, 3)
                bridge.validate_shared_library_file(str(so_path), expected_sha256=sha_v2)
                self.assertEqual(spy_hash.call_count, 3)

                # Default (expected_sha256=None) startup call MUST enforce expected_linux_sha256() and reject tampering.
                with mock.patch.object(bridge, "expected_linux_sha256", return_value=sha_v2), \
                     mock.patch.object(server, "expected_linux_sha256", return_value=sha_v2):
                    fp_default = server.verify_and_record_library(str(so_path))
                    self.assertEqual(fp_default, fp3)
                    self.assertEqual(fp_default[5], sha_v2)
                    self.assertEqual(spy_hash.call_count, 3)
                with mock.patch.object(bridge, "expected_linux_sha256", return_value=sha_v1), \
                     mock.patch.object(server, "expected_linux_sha256", return_value=sha_v1):
                    with self.assertRaisesRegex(RuntimeError, "SHA-256 mismatch"):
                        server.verify_and_record_library(str(so_path))
                    self.assertEqual(spy_hash.call_count, 4)
                with self.assertRaisesRegex(RuntimeError, "expected SHA-256 digest is required"):
                    server.verify_and_record_library(str(so_path), expected_sha256="")


class BackwardCompatAndSecurityRegressionTest(unittest.TestCase):
    def _make_hw_plist(
        self,
        *,
        dev_id: str,
        serial: str,
        mac: bytes,
        hp: dict,
        identity_version: int = 0,
        board_id=None,
        inner_os_build_num=None,
        cfg_os_build_num=None,
        helper_ua=None,
        product_name=None,
        platform_uuid=None,
        root_disk_uuid=None,
        rom=None,
    ) -> dict:
        plat_u, root_u = bridge.device_hardware_uuids(dev_id, identity_version)
        inner = {
            "product_name": hp["model_identifier"] if product_name is None else product_name,
            "mac_address": mac,
            "platform_serial_number": serial,
            "platform_uuid": plat_u if platform_uuid is None else platform_uuid,
            "root_disk_uuid": root_u if root_disk_uuid is None else root_disk_uuid,
            "board_id": hp["board_id"] if board_id is None else board_id,
            "os_build": hp["os_build"],
            "os_build_num": hp["os_build"] if inner_os_build_num is None else inner_os_build_num,
        }
        if rom is not None:
            inner["rom"] = rom
        return {
            "os_config": {
                "device_id": dev_id,
                "os_version": hp["os_version"],
                "os_build_num": hp["os_build_num"] if cfg_os_build_num is None else cfg_os_build_num,
                "helper_user_agent": hp["helper_user_agent"] if helper_ua is None else helper_ua,
                "helper_version": hp["helper_version"],
                "inner": inner,
            }
        }

    def test_validate_hw_info_plist_historical_board_id_pairs_and_strict_rejections(self):
        dev_id = "11111111-2222-3333-4444-555555555555"
        serial = "C02TESTSERIAL"
        mac = b"\x38\xf9\xd3\x11\x22\x33"
        pairs = (
            ("Mac16,3", "J623AP", "J624AP"),
            ("Mac16,6", "J614cAP", "J614sAP"),
            ("Mac16,7", "J616cAP", "J616sAP"),
            ("Mac14,9", "J414cAP", "J414sAP"),
            ("Mac15,5", "J456AP", "J434AP"),
        )
        for model, old_b, new_b in pairs:
            for existing_b, requested_b in ((old_b, new_b), (new_b, old_b)):
                with self.subTest(model=model, existing=existing_b, requested=requested_b):
                    hp = bridge.normalize_hardware_profile({
                        "model_identifier": model,
                        "board_id": requested_b,
                        "os_version": "15.2",
                        "os_build": "24C101",
                        "os_build_num": 2100,
                        "helper_user_agent": "com.apple.iCloudHelper/282 CFNetwork/1568.300.101 Darwin/24.2.0",
                        "helper_version": "282",
                    })
                    hw = self._make_hw_plist(
                        dev_id=dev_id,
                        serial=serial,
                        mac=mac,
                        hp=hp,
                        identity_version=2,
                        board_id=existing_b,
                    )
                    with self.assertLogs(bridge.__name__, level="WARNING") as cm:
                        bridge.validate_hw_info_plist(
                            hw,
                            device_id=dev_id,
                            serial=serial,
                            mac_address=mac,
                            hardware_profile=hp,
                            explicit_profile=True,
                            identity_version=2,
                        )
                    self.assertTrue(any("board_id" in msg and existing_b in msg and requested_b in msg for msg in cm.output))

        # Cross-pair, arbitrary, or non-string board_id MUST continue to fail closed.
        hp_m4 = bridge.normalize_hardware_profile({
            "model_identifier": "Mac16,3",
            "board_id": "J624AP",
            "os_version": "15.2",
            "os_build": "24C101",
            "os_build_num": 2100,
            "helper_user_agent": "com.apple.iCloudHelper/282 CFNetwork/1568.300.101 Darwin/24.2.0",
            "helper_version": "282",
        })
        for bad_board in ("J614sAP", "J614cAP", "J434AP", "J999AP", "Mac-937A206F2EE63C01", 12345):
            with self.subTest(bad_board=bad_board):
                hw = self._make_hw_plist(
                    dev_id=dev_id, serial=serial, mac=mac, hp=hp_m4, identity_version=2, board_id=bad_board,
                )
                with self.assertRaisesRegex(RuntimeError, "native hardware board_id mismatch"):
                    bridge.validate_hw_info_plist(
                        hw,
                        device_id=dev_id,
                        serial=serial,
                        mac_address=mac,
                        hardware_profile=hp_m4,
                        explicit_profile=True,
                        identity_version=2,
                    )

        # Immutable device identity anchors MUST remain strictly rejected.
        anchor_mutations = (
            ("device_id", lambda d: d["os_config"].update({"device_id": "22222222-2222-3333-4444-555555555555"})),
            ("serial", lambda d: d["os_config"]["inner"].update({"platform_serial_number": "C02DIFFERENT"})),
            ("product_name", lambda d: d["os_config"]["inner"].update({"product_name": "Mac16,6"})),
            ("platform_uuid", lambda d: d["os_config"]["inner"].update({"platform_uuid": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"})),
            ("root_disk_uuid", lambda d: d["os_config"]["inner"].update({"root_disk_uuid": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"})),
            ("mac_address", lambda d: d["os_config"]["inner"].update({"mac_address": b"\x02\x00\x00\x00\x00\x01"})),
        )
        for label, mutate in anchor_mutations:
            with self.subTest(anchor=label):
                hw = self._make_hw_plist(dev_id=dev_id, serial=serial, mac=mac, hp=hp_m4, identity_version=2)
                mutate(hw)
                with self.assertRaises(RuntimeError):
                    bridge.validate_hw_info_plist(
                        hw,
                        device_id=dev_id,
                        serial=serial,
                        mac_address=mac,
                        hardware_profile=hp_m4,
                        explicit_profile=True,
                        identity_version=2,
                    )

    def test_validate_hw_info_plist_legacy_os_build_num_and_helper_ua_compat_pairs(self):
        dev_id = "11111111-2222-3333-4444-555555555555"
        serial = "C02LEGACY123"
        mac = b"\x38\xf9\xd3\xaa\xbb\xcc"
        ua_old = "com.apple.iCloudHelper/282 CFNetwork/1408.0.4 Darwin/22.5.0"
        ua_new = "com.apple.iCloudHelper/282 CFNetwork/1399 Darwin/22.1.0"

        legacy_1800 = bridge.normalize_hardware_profile({
            "model_identifier": "MacBookPro15,1",
            "board_id": "Mac-937A206F2EE63C01",
            "os_version": "13.1",
            "os_build": "22C65",
            "os_build_num": 1800,
            "helper_user_agent": ua_new,
            "helper_version": "282",
        })
        legacy_2000 = dict(legacy_1800, os_build_num=2000, helper_user_agent=ua_old)

        # Bidirectional os_build_num (int and str) + helper_user_agent compat on Legacy MacBookPro / Darwin 22.
        compat_cases = (
            ("cfg_2000_to_1800_int", legacy_1800, 2000, None, ua_old),
            ("cfg_1800_to_2000_int", legacy_2000, 1800, None, ua_new),
            ("cfg_2000_to_1800_str", legacy_1800, "2000", None, ua_new),
            ("cfg_1800_to_2000_str", legacy_2000, "1800", None, ua_old),
            ("inner_2000_to_1800_int", legacy_1800, 1800, 2000, ua_new),
            ("inner_1800_to_2000_str", legacy_2000, 2000, "1800", ua_old),
        )
        for label, req_hp, cfg_bn, inner_bn, existing_ua in compat_cases:
            with self.subTest(case=label):
                hw = self._make_hw_plist(
                    dev_id=dev_id,
                    serial=serial,
                    mac=mac,
                    hp=req_hp,
                    identity_version=1,
                    cfg_os_build_num=cfg_bn,
                    inner_os_build_num=inner_bn,
                    helper_ua=existing_ua,
                )
                with self.assertLogs(bridge.__name__, level="WARNING") as cm:
                    bridge.validate_hw_info_plist(
                        hw,
                        device_id=dev_id,
                        serial=serial,
                        mac_address=mac,
                        hardware_profile=req_hp,
                        explicit_profile=True,
                        identity_version=1,
                    )
                self.assertTrue(len(cm.output) >= 1)

        # Non-Darwin-22 profiles MUST NOT accept 2000 <-> 1800 drift.
        sonoma_mbp = bridge.normalize_hardware_profile(None)  # MacBookPro15,1 / 14.6.1 / 23G93 / 2000
        hw_sonoma_tampered = self._make_hw_plist(
            dev_id=dev_id, serial=serial, mac=mac, hp=sonoma_mbp, cfg_os_build_num=1800,
        )
        with self.assertRaisesRegex(RuntimeError, "native hardware os_build_num mismatch"):
            bridge.validate_hw_info_plist(
                hw_sonoma_tampered,
                device_id=dev_id,
                serial=serial,
                mac_address=mac,
                hardware_profile=sonoma_mbp,
                explicit_profile=True,
            )

        # Arbitrary os_build_num values (or bool) on Legacy Darwin 22 MUST still be rejected.
        for bad_bn in (1660, 2100, "1660", "2100", True, False):
            with self.subTest(bad_bn=bad_bn):
                hw_bad = self._make_hw_plist(
                    dev_id=dev_id, serial=serial, mac=mac, hp=legacy_1800, cfg_os_build_num=bad_bn,
                )
                with self.assertRaisesRegex(RuntimeError, "native hardware os_build_num mismatch"):
                    bridge.validate_hw_info_plist(
                        hw_bad,
                        device_id=dev_id,
                        serial=serial,
                        mac_address=mac,
                        hardware_profile=legacy_1800,
                        explicit_profile=True,
                    )

        # Arbitrary helper_user_agent MUST still be rejected.
        for bad_ua in (
            "com.apple.iCloudHelper/282 CFNetwork/1498.700.2 Darwin/23.6.0",
            "com.apple.iCloudHelper/282 CFNetwork/9999 Darwin/22.1.0",
            "EvilAgent/1.0",
        ):
            with self.subTest(bad_ua=bad_ua):
                hw_bad_ua = self._make_hw_plist(
                    dev_id=dev_id, serial=serial, mac=mac, hp=legacy_1800, helper_ua=bad_ua,
                )
                with self.assertRaisesRegex(RuntimeError, "native hardware helper_user_agent mismatch"):
                    bridge.validate_hw_info_plist(
                        hw_bad_ua,
                        device_id=dev_id,
                        serial=serial,
                        mac_address=mac,
                        hardware_profile=legacy_1800,
                        explicit_profile=True,
                    )

    def test_store_http_allows_finance_app_giftcard_paths_and_rejects_untrusted(self):
        self.assertIn("finance-app.itunes.apple.com", store_http.ALLOWED_STORE_HOSTS)
        allowed_urls = (
            ("https://finance-app.itunes.apple.com/redeem", "/redeem"),
            ("https://finance-app.itunes.apple.com/redeem/landing?mt=8", "/redeem/landing?mt=8"),
            ("https://finance-app.itunes.apple.com/WebObjects/MZFinance.woa/wa/redeemCodeSrv", "/WebObjects/MZFinance.woa/wa/redeemCodeSrv"),
            ("https://finance-app.itunes.apple.com/WebObjects/MZFinance.woa/DirectAction/termsPage", "/WebObjects/MZFinance.woa/DirectAction/termsPage"),
            ("https://finance-app.itunes.apple.com/account/profile", "/account/profile"),
            ("https://finance-app.itunes.apple.com/bag.xml", "/bag.xml"),
            ("https://FINANCE-APP.ITUNES.APPLE.COM:443/redeem/submit", "/redeem/submit"),
        )
        for url, want_target in allowed_urls:
            with self.subTest(allowed=url):
                host, port, target = store_http.validate_store_url(url)
                self.assertEqual((host, port, target), ("finance-app.itunes.apple.com", 443, want_target))

        rejected_urls = (
            "http://finance-app.itunes.apple.com/redeem",
            "https://finance-app.itunes.apple.com:8443/redeem",
            "https://finance-app.itunes.apple.com",
            "https://finance-app.itunes.apple.com/",
            "https://finance-app.itunes.apple.com/arbitrary/path",
            "https://finance-app.itunes.apple.com/redeem/../admin",
            "https://finance-app.itunes.apple.com/redeem/%2e%2e/admin",
            "https://finance-app.itunes.apple.com/redeem/%252e%252e/admin",
            "https://finance-app.itunes.apple.com/redeem/%25252e%25252e/admin",
            "https://finance-app.itunes.apple.com/redeem/%00admin",
            "https://finance-app.itunes.apple.com/redeem/..%5cadmin",
            "https://finance-app.itunes.apple.com/redeem\\admin",
            "https://user:pass@finance-app.itunes.apple.com/redeem",
            "https://finance-app.itunes.apple.com/redeem#frag",
            "https://evil.apple.com/redeem",
            "https://finance-app.itunes.apple.com.evil.com/redeem",
        )
        for bad_url in rejected_urls:
            with self.subTest(rejected=bad_url):
                with self.assertRaisesRegex(store_http.StoreRequestRejectedError, "unsupported_store_endpoint"):
                    store_http.validate_store_url(bad_url)

    def test_fence_c_allows_af_unspec_and_kernel_netlink_while_blocking_nonkernel_and_external(self):
        gcc = shutil.which("gcc")
        if not gcc:
            self.skipTest("gcc is not installed")
        with tempfile.TemporaryDirectory() as tmp:
            fence_so = pathlib.Path(tmp) / "libfence.so"
            subprocess.run(
                [
                    gcc, "-Wall", "-Wextra", "-Werror", "-shared", "-fPIC", "-O2",
                    str(pathlib.Path(__file__).resolve().parent / "fence.c"),
                    "-o", str(fence_so), "-ldl", "-lpthread",
                ],
                check=True,
            )
            env = dict(os.environ)
            env["LD_PRELOAD"] = str(fence_so)
            env["SIDECAR_FENCE_BLOCK_NON_LOOPBACK"] = "1"
            probe = textwrap.dedent(
                """
                import ctypes, errno, socket, struct
                libc = ctypes.CDLL(None, use_errno=True)
                libc.connect.argtypes = [ctypes.c_int, ctypes.c_void_p, ctypes.c_uint32]
                libc.connect.restype = ctypes.c_int

                # 1) AF_UNSPEC UDP disconnect MUST be allowed (no EACCES).
                udp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
                udp.connect(("127.0.0.1", 5353))
                unspec_buf = ctypes.create_string_buffer(struct.pack("=H14s", socket.AF_UNSPEC, b"\\x00" * 14))
                ctypes.set_errno(0)
                rc_unspec = libc.connect(udp.fileno(), unspec_buf, 16)
                err_unspec = ctypes.get_errno()
                udp.close()
                assert err_unspec != errno.EACCES, f"AF_UNSPEC must not be blocked by fence, rc={rc_unspec} errno={err_unspec}"

                # 2) AF_NETLINK kernel query (nl_pid == 0) MUST be allowed.
                nl = socket.socket(socket.AF_NETLINK, socket.SOCK_RAW, socket.NETLINK_ROUTE)
                nl_kernel = ctypes.create_string_buffer(struct.pack("=HHII", socket.AF_NETLINK, 0, 0, 0))
                ctypes.set_errno(0)
                rc_nl_ok = libc.connect(nl.fileno(), nl_kernel, 12)
                err_nl_ok = ctypes.get_errno()
                assert rc_nl_ok == 0, f"AF_NETLINK nl_pid=0 expected 0, got rc={rc_nl_ok} errno={err_nl_ok}"

                # 3) AF_NETLINK non-kernel peer (nl_pid != 0) MUST be blocked with EACCES.
                nl_peer = ctypes.create_string_buffer(struct.pack("=HHII", socket.AF_NETLINK, 0, 1234, 0))
                ctypes.set_errno(0)
                rc_nl_bad = libc.connect(nl.fileno(), nl_peer, 12)
                err_nl_bad = ctypes.get_errno()
                assert rc_nl_bad == -1 and err_nl_bad == errno.EACCES, f"AF_NETLINK nl_pid!=0 expected EACCES, got rc={rc_nl_bad} errno={err_nl_bad}"

                # 4) AF_NETLINK truncated addrlen MUST be blocked with EACCES.
                ctypes.set_errno(0)
                rc_nl_trunc = libc.connect(nl.fileno(), nl_kernel, 4)
                err_nl_trunc = ctypes.get_errno()
                nl.close()
                assert rc_nl_trunc == -1 and err_nl_trunc == errno.EACCES, f"AF_NETLINK truncated expected EACCES, got rc={rc_nl_trunc} errno={err_nl_trunc}"

                # 5) External IPv4/IPv6 (port 0, port 5223, port 443) and unknown family MUST stay blocked.
                for fam, target in (
                    (socket.AF_INET, ("8.8.8.8", 0)),
                    (socket.AF_INET, ("17.57.144.1", 5223)),
                    (socket.AF_INET, ("1.1.1.1", 443)),
                    (socket.AF_INET6, ("2606:4700:4700::1111", 0)),
                    (socket.AF_INET6, ("2620:149:a44::1", 5223)),
                ):
                    s = socket.socket(fam, socket.SOCK_STREAM)
                    err = s.connect_ex(target)
                    s.close()
                    assert err == errno.EACCES, f"external {target} expected EACCES, got {err}"

                s_unk = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                buf_unk = ctypes.create_string_buffer(struct.pack("=H14s", 42, b"\\x00" * 14))
                ctypes.set_errno(0)
                rc_unk = libc.connect(s_unk.fileno(), buf_unk, 16)
                err_unk = ctypes.get_errno()
                s_unk.close()
                assert rc_unk == -1 and err_unk == errno.EACCES, f"unknown family expected EACCES, got rc={rc_unk} errno={err_unk}"

                print("FENCE_NETLINK_UNSPEC_OK")
                """
            )
            res = subprocess.run([sys.executable, "-c", probe], env=env, capture_output=True, text=True, timeout=10)
            self.assertEqual(res.returncode, 0, msg=f"stdout={res.stdout} stderr={res.stderr}")
            self.assertEqual(res.stdout.strip(), "FENCE_NETLINK_UNSPEC_OK")


class Proxy502CompatRegressionTest(unittest.TestCase):
    def test_bridge_forwards_plain_http_absolute_form_and_falls_back_apns_5223_to_443(self):
        seen_requests: list[tuple[str, str, str]] = []
        expected_upstream_auth = "Basic " + base64.b64encode(b"upuser:uppass").decode("ascii")

        class StrictSquidLikeProxy(socketserver.BaseRequestHandler):
            def handle(self) -> None:
                raw = b""
                while b"\r\n\r\n" not in raw:
                    chunk = self.request.recv(4096)
                    if not chunk:
                        return
                    raw += chunk
                lines = raw.split(b"\r\n")
                first = lines[0].decode("iso-8859-1", errors="replace")
                parts = first.split(" ")
                method = parts[0] if len(parts) >= 1 else ""
                target = parts[1] if len(parts) >= 2 else ""
                auth = ""
                for hline in lines[1:]:
                    if b":" in hline:
                        k, v = hline.split(b":", 1)
                        if k.strip().lower() == b"proxy-authorization":
                            auth = v.strip().decode("iso-8859-1", errors="replace")
                            break
                seen_requests.append((method, target, auth))
                if auth != expected_upstream_auth:
                    self.request.sendall(
                        b"HTTP/1.1 407 Proxy Authentication Required\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
                    )
                    return
                if method == "CONNECT":
                    if target.endswith(":80") or target.endswith(":5223"):
                        self.request.sendall(
                            b"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
                        )
                        return
                    if target.endswith(":443"):
                        self.request.sendall(b"HTTP/1.1 200 Connection Established\r\n\r\n")
                        data = self.request.recv(1024)
                        if data:
                            self.request.sendall(b"FALLBACK443:" + target.encode("ascii") + b":" + data)
                        return
                if method == "GET" and target == "http://init-p01st.push.apple.com/bag":
                    body = b"BAG_OK"
                    self.request.sendall(
                        b"HTTP/1.1 200 OK\r\n"
                        + f"Content-Length: {len(body)}\r\n".encode("ascii")
                        + b"Connection: close\r\n\r\n"
                        + body
                    )
                    return
                self.request.sendall(b"HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")

        strict_proxy = store_http._SocksBridgeTCPServer(("127.0.0.1", 0), StrictSquidLikeProxy)
        t = threading.Thread(target=strict_proxy.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
        t.start()
        self.addCleanup(lambda: (strict_proxy.shutdown(), strict_proxy.server_close()))

        pool = store_http.SocksBridgePool(max_bridges=8, idle_ttl_sec=0)
        self.addCleanup(pool.close_all)
        proxy_url = f"http://upuser:uppass@127.0.0.1:{strict_proxy.server_address[1]}"
        lease = pool.acquire(proxy_url, force_bridge=True, allow_5223=True)
        self.addCleanup(lease.release)
        self.assertTrue(lease.bridged)

        # 1) Plain HTTP GET /bag must use standard HTTP proxy absolute-form (never CONNECT :80)
        #    and must swap bridge Proxy-Authorization for upstream proxy credentials.
        with socket.create_connection(("127.0.0.1", lease.tunnel_port), timeout=5) as s:
            req = (
                "GET http://init-p01st.push.apple.com/bag HTTP/1.1\r\n"
                "Host: init-p01st.push.apple.com\r\n"
                f"Proxy-Authorization: {lease.proxy_authorization}\r\n"
                "Connection: keep-alive\r\n\r\n"
            ).encode("ascii")
            s.sendall(req)
            resp = b""
            while True:
                chunk = s.recv(4096)
                if not chunk:
                    break
                resp += chunk
        self.assertIn(b"200 OK", resp)
        self.assertTrue(resp.endswith(b"BAG_OK"), msg=f"unexpected resp={resp!r}")
        self.assertIn(("GET", "http://init-p01st.push.apple.com/bag", expected_upstream_auth), seen_requests)
        self.assertFalse(any(m == "CONNECT" and tgt.endswith(":80") for m, tgt, _ in seen_requests))

        # 2) APNs CONNECT 17.57.144.23:5223 rejected with 403 by strict proxy must automatically fall back to :443.
        with socket.create_connection(("127.0.0.1", lease.tunnel_port), timeout=5) as s:
            req = (
                "CONNECT 17.57.144.23:5223 HTTP/1.1\r\n"
                "Host: 17.57.144.23:5223\r\n"
                f"Proxy-Authorization: {lease.proxy_authorization}\r\n\r\n"
            ).encode("ascii")
            s.sendall(req)
            head = b""
            while b"\r\n\r\n" not in head:
                c = s.recv(1)
                if not c:
                    break
                head += c
            self.assertIn(b"200 Connection Established", head)
            s.sendall(b"apns-hello")
            echoed = s.recv(1024)
        self.assertEqual(echoed, b"FALLBACK443:17.57.144.23:443:apns-hello")
        self.assertIn(("CONNECT", "17.57.144.23:5223", expected_upstream_auth), seen_requests)
        self.assertIn(("CONNECT", "17.57.144.23:443", expected_upstream_auth), seen_requests)

        # 3) Upstream 407 auth failure must NOT trigger pointless 443 retry and must fail closed with 502.
        seen_requests.clear()
        bad_auth_url = f"http://wrong:creds@127.0.0.1:{strict_proxy.server_address[1]}"
        bad_lease = pool.acquire(bad_auth_url, force_bridge=True, allow_5223=True)
        self.addCleanup(bad_lease.release)
        with socket.create_connection(("127.0.0.1", bad_lease.tunnel_port), timeout=5) as s:
            req = (
                "CONNECT 17.57.144.23:5223 HTTP/1.1\r\n"
                "Host: 17.57.144.23:5223\r\n"
                f"Proxy-Authorization: {bad_lease.proxy_authorization}\r\n\r\n"
            ).encode("ascii")
            s.sendall(req)
            resp = s.recv(1024)
        self.assertIn(b"502 Bad Gateway", resp)
        self.assertEqual(len(seen_requests), 1)
        self.assertEqual(seen_requests[0][1], "17.57.144.23:5223")

    def test_adi_worker_always_uses_force_bridge_for_single_hop_http_proxy(self):
        with tempfile.TemporaryDirectory() as tmp:
            pdir = pathlib.Path(tmp) / "profile"
            pdir.mkdir()
            script = pathlib.Path(tmp) / "fake_adi.py"
            script.write_text(
                textwrap.dedent(
                    """
                    import json, sys
                    init = json.loads(sys.stdin.readline())
                    print(json.dumps({"ready": True, "seen_proxy": init.get("proxy_url", "")}), flush=True)
                    for line in sys.stdin:
                        req = json.loads(line)
                        print(json.dumps({"id": req["id"], "ok": True, "device_id": "d", "headers": {"X-Apple-I-MD": "a", "X-Apple-I-MD-M": "b"}}), flush=True)
                    """
                ),
                encoding="utf-8",
            )
            fake_pool = mock.Mock()
            fake_lease = store_http.SocksBridgeLease(
                None,
                "k",
                "http://sidecar:tok@127.0.0.1:41234",
                bridged=True,
                tunnel_port=41234,
            )
            fake_pool.acquire.return_value = fake_lease
            init = dict(DEVICE_BODY, proxy_url="http://user:pass@proxy.example:8080", identity_version=3)
            w = server.ADIWorkerProcess(pdir, init, worker_script=script, bridge_pool=fake_pool)
            try:
                fake_pool.acquire.assert_called_once_with(
                    "http://user:pass@proxy.example:8080",
                    upstream_proxy_url=None,
                    allow_5223=False,
                    force_bridge=True,
                )
            finally:
                w.close(force=True)

    def test_system_dns_allowlist_parser_and_fence_port53_only_enforcement(self):
        with tempfile.TemporaryDirectory() as tmp:
            resolv = pathlib.Path(tmp) / "resolv.conf"
            resolv.write_text(
                "\n".join(
                    [
                        "# comment",
                        "nameserver 127.0.0.11",
                        "nameserver ::1",
                        "nameserver ::ffff:127.0.0.1",
                        "nameserver ::ffff:0.0.0.0",
                        "nameserver 198.51.100.53 # primary",
                        "nameserver 198.51.100.53",
                        "nameserver 2001:db8::53%eth0 ; v6",
                        "nameserver not-an-ip",
                    ]
                ),
                encoding="utf-8",
            )
            parsed = server._system_dns_nameserver_addresses(str(resolv))
            self.assertEqual(parsed, "198.51.100.53,2001:db8::53")

            with mock.patch.object(server, "_system_dns_nameserver_addresses", return_value="198.51.100.53"):
                env = server.build_worker_env(
                    with_fence=True,
                    proxy_url="http://127.0.0.1:18080",
                    block_non_loopback=True,
                )
            self.assertEqual(env.get("SIDECAR_FENCE_ALLOW_DNS_ADDRS"), "198.51.100.53")

            fence_c = pathlib.Path(__file__).resolve().parent / "fence.c"
            if not shutil.which("gcc"):
                self.skipTest("gcc unavailable for fence DNS enforcement test")
            so_path = pathlib.Path(tmp) / "libfence.so"
            subprocess.run(
                ["gcc", "-shared", "-fPIC", "-O2", "-Wall", "-Wextra", "-Werror", "-o", str(so_path), str(fence_c), "-ldl", "-lpthread"],
                check=True,
            )
            env_test = os.environ.copy()
            env_test["LD_PRELOAD"] = str(so_path)
            env_test["SIDECAR_FENCE_BLOCK_NON_LOOPBACK"] = "1"
            env_test["SIDECAR_FENCE_ALLOW_DNS_ADDRS"] = "198.51.100.53"
            probe = textwrap.dedent(
                """
                import errno, socket

                # Whitelisted DNS IP on UDP/53 must NOT return EACCES.
                u_ok = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
                err_udp53 = u_ok.connect_ex(("198.51.100.53", 53))
                u_ok.close()
                assert err_udp53 != errno.EACCES, f"allowed DNS UDP:53 blocked with EACCES: {err_udp53}"

                # Same IP on non-53 ports MUST remain strictly blocked with EACCES.
                for port in (80, 443, 5223):
                    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                    err = s.connect_ex(("198.51.100.53", port))
                    s.close()
                    assert err == errno.EACCES, f"DNS IP port {port} expected EACCES, got {err}"

                # Non-whitelisted IP on port 53 MUST remain strictly blocked with EACCES.
                u_bad = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
                err_bad53 = u_bad.connect_ex(("8.8.8.8", 53))
                u_bad.close()
                assert err_bad53 == errno.EACCES, f"non-whitelisted DNS UDP:53 expected EACCES, got {err_bad53}"

                print("FENCE_DNS_PORT53_OK")
                """
            )
            res = subprocess.run([sys.executable, "-c", probe], env=env_test, capture_output=True, text=True, timeout=10)
            self.assertEqual(res.returncode, 0, msg=f"stdout={res.stdout} stderr={res.stderr}")
            self.assertEqual(res.stdout.strip(), "FENCE_DNS_PORT53_OK")

    def test_plain_http_bridge_rejects_smuggling_pipelining_and_enforces_single_response(self):
        seen_raw: list[bytes] = []

        class UpstreamRecorder(socketserver.BaseRequestHandler):
            def handle(self):
                self.request.settimeout(3.0)
                buf = bytearray()
                while b"\r\n\r\n" not in buf:
                    chunk = self.request.recv(4096)
                    if not chunk:
                        return
                    buf.extend(chunk)
                seen_raw.append(bytes(buf))
                # Deliberately return Connection: keep-alive and hold connection open briefly
                # to prove bridge rewrites Connection: close and stops after Content-Length.
                body = b"SINGLE_BAG_OK"
                self.request.sendall(
                    b"HTTP/1.1 200 OK\r\n"
                    b"Connection: keep-alive\r\n"
                    b"Keep-Alive: timeout=60\r\n"
                    + f"Content-Length: {len(body)}\r\n\r\n".encode("ascii")
                    + body
                )
                try:
                    extra = self.request.recv(1024)
                    if extra:
                        seen_raw.append(b"LEAKED_EXTRA:" + extra)
                except OSError:
                    pass

        class _LocalThreadingTCPServer(socketserver.ThreadingTCPServer):
            allow_reuse_address = True
            daemon_threads = True

        upstream_proxy = _LocalThreadingTCPServer(("127.0.0.1", 0), UpstreamRecorder)
        t = threading.Thread(target=upstream_proxy.serve_forever, daemon=True)
        t.start()
        self.addCleanup(upstream_proxy.shutdown)
        self.addCleanup(upstream_proxy.server_close)

        pool = store_http.SocksBridgePool(max_bridges=4)
        self.addCleanup(pool.close_idle)
        lease = pool.acquire(f"http://upuser:uppass@127.0.0.1:{upstream_proxy.server_address[1]}", force_bridge=True)
        self.addCleanup(lease.release)
        auth_hdr = lease.proxy_authorization

        def send_raw(payload: bytes) -> bytes:
            with socket.create_connection(("127.0.0.1", lease.tunnel_port), timeout=5) as s:
                s.settimeout(3.0)
                s.sendall(payload)
                out = bytearray()
                while True:
                    try:
                        c = s.recv(4096)
                    except OSError:
                        break
                    if not c:
                        break
                    out.extend(c)
                return bytes(out)

        # 1) Pipelined 2nd request carrying local bridge creds must be rejected with 400 and never reach upstream.
        pipelined = (
            "GET http://init-p01st.push.apple.com/bag HTTP/1.1\r\n"
            "Host: init-p01st.push.apple.com\r\n"
            f"Proxy-Authorization: {auth_hdr}\r\n\r\n"
            "GET http://evil.example/steal HTTP/1.1\r\n"
            "Host: evil.example\r\n"
            f"Proxy-Authorization: {auth_hdr}\r\n\r\n"
        ).encode("ascii")
        self.assertIn(b"400 Bad Request", send_raw(pipelined))

        # 2) Bare LF header smuggling, malformed header without colon, Transfer-Encoding, and :0 port must return 400.
        for bad_req in (
            (
                "GET http://init-p01st.push.apple.com/bag HTTP/1.1\r\n"
                "Host: init-p01st.push.apple.com\r\n"
                "X-Pad: 1\nHost: evil.example\r\n"
                f"Proxy-Authorization: {auth_hdr}\r\n\r\n"
            ).encode("ascii"),
            (
                "GET http://init-p01st.push.apple.com/bag HTTP/1.1\r\n"
                "MalformedHeaderNoColon\r\n"
                f"Proxy-Authorization: {auth_hdr}\r\n\r\n"
            ).encode("ascii"),
            (
                "POST http://init-p01st.push.apple.com/bag HTTP/1.1\r\n"
                "Host: init-p01st.push.apple.com\r\n"
                "Transfer-Encoding: chunked\r\n"
                f"Proxy-Authorization: {auth_hdr}\r\n\r\n"
            ).encode("ascii"),
            (
                "GET http://init-p01st.push.apple.com:0/bag HTTP/1.1\r\n"
                "Host: init-p01st.push.apple.com\r\n"
                f"Proxy-Authorization: {auth_hdr}\r\n\r\n"
            ).encode("ascii"),
        ):
            self.assertIn(b"400 Bad Request", send_raw(bad_req))
        self.assertEqual(seen_raw, [])

        # 3) Valid request with Connection: Host + duplicate/wrong Host must sanitize to single canonical Host,
        # rewrite response Connection: close, and close socket so keep-alive 2nd request never hits upstream.
        req_ok = (
            "GET http://init-p01st.push.apple.com/bag HTTP/1.1\r\n"
            "Host: spoofed-a.example\r\n"
            "Host: spoofed-b.example\r\n"
            "Connection: Host, keep-alive, X-Hop-Only\r\n"
            "X-Hop-Only: dropme\r\n"
            f"Proxy-Authorization: {auth_hdr}\r\n\r\n"
        ).encode("ascii")
        resp = send_raw(req_ok)
        self.assertIn(b"200 OK", resp)
        self.assertIn(b"Connection: close", resp)
        self.assertNotIn(b"Connection: keep-alive", resp)
        self.assertTrue(resp.endswith(b"SINGLE_BAG_OK"))
        self.assertEqual(len(seen_raw), 1)
        forwarded = seen_raw[0].decode("iso-8859-1")
        self.assertEqual(forwarded.lower().count("\r\nhost:"), 1)
        self.assertIn("\r\nHost: init-p01st.push.apple.com\r\n", forwarded)
        self.assertNotIn("spoofed-", forwarded)
        self.assertNotIn("X-Hop-Only", forwarded)
        self.assertNotIn(auth_hdr, forwarded)

        # 4) Expect: 100-continue with POST body gets immediate 100 Continue without deadlock;
        # unsupported Expect gets 417.
        with socket.create_connection(("127.0.0.1", lease.tunnel_port), timeout=5) as s:
            s.settimeout(3.0)
            s.sendall(
                (
                    "POST http://init-p01st.push.apple.com/bag HTTP/1.1\r\n"
                    "Host: init-p01st.push.apple.com\r\n"
                    "Expect: 100-continue\r\n"
                    "Content-Length: 5\r\n"
                    f"Proxy-Authorization: {auth_hdr}\r\n\r\n"
                ).encode("ascii")
            )
            cont = s.recv(1024)
            self.assertIn(b"100 Continue", cont)
            s.sendall(b"hello")
            post_resp = bytearray()
            while True:
                c = s.recv(4096)
                if not c:
                    break
                post_resp.extend(c)
        self.assertIn(b"200 OK", bytes(post_resp))
        self.assertTrue(bytes(post_resp).endswith(b"SINGLE_BAG_OK"))

        bad_expect = (
            "POST http://init-p01st.push.apple.com/bag HTTP/1.1\r\n"
            "Host: init-p01st.push.apple.com\r\n"
            "Expect: custom-unsupported\r\n"
            "Content-Length: 0\r\n"
            f"Proxy-Authorization: {auth_hdr}\r\n\r\n"
        ).encode("ascii")
        self.assertIn(b"417 Expectation Failed", send_raw(bad_expect))

        # 5) Chunked response from keep-alive upstream MUST finish right after 0-chunk without waiting for idle_timeout.
        class ChunkedKeepAliveUpstream(socketserver.BaseRequestHandler):
            def handle(self):
                self.request.settimeout(5.0)
                buf = bytearray()
                while b"\r\n\r\n" not in buf:
                    c = self.request.recv(4096)
                    if not c:
                        return
                    buf.extend(c)
                self.request.sendall(
                    b"HTTP/1.1 200 OK\r\n"
                    b"Transfer-Encoding: chunked\r\n"
                    b"Connection: keep-alive\r\n\r\n"
                    b"5\r\nHELLO\r\n"
                    b"0\r\n\r\n"
                )
                # Hold socket open to verify bridge terminates on 0-chunk rather than waiting for EOF.
                time.sleep(2.5)

        chunk_srv = _LocalThreadingTCPServer(("127.0.0.1", 0), ChunkedKeepAliveUpstream)
        ct = threading.Thread(target=chunk_srv.serve_forever, daemon=True)
        ct.start()
        self.addCleanup(chunk_srv.shutdown)
        self.addCleanup(chunk_srv.server_close)
        c_lease = pool.acquire(f"http://127.0.0.1:{chunk_srv.server_address[1]}", force_bridge=True)
        self.addCleanup(c_lease.release)
        t0 = time.monotonic()
        with socket.create_connection(("127.0.0.1", c_lease.tunnel_port), timeout=5) as s:
            s.settimeout(2.0)
            s.sendall(
                (
                    "GET http://init-p01st.push.apple.com/bag HTTP/1.1\r\n"
                    "Host: init-p01st.push.apple.com\r\n"
                    f"Proxy-Authorization: {c_lease.proxy_authorization}\r\n\r\n"
                ).encode("ascii")
            )
            c_out = bytearray()
            while True:
                c = s.recv(4096)
                if not c:
                    break
                c_out.extend(c)
        elapsed = time.monotonic() - t0
        self.assertLess(elapsed, 1.5, f"chunked relay stalled waiting for upstream EOF: {elapsed:.2f}s")
        self.assertIn(b"5\r\nHELLO\r\n0\r\n\r\n", bytes(c_out))

    def test_bridge_pool_evicts_idle_adi_workers_when_saturated(self):
        with tempfile.TemporaryDirectory() as tmp:
            data_dir = pathlib.Path(tmp) / "profiles"
            data_dir.mkdir()
            script = pathlib.Path(tmp) / "fake_adi.py"
            script.write_text(
                textwrap.dedent(
                    """
                    import json, sys
                    _ = sys.stdin.readline()
                    print(json.dumps({"ready": True}), flush=True)
                    for line in sys.stdin:
                        req = json.loads(line)
                        if req.get("op") == "shutdown":
                            print(json.dumps({"id": req["id"], "ok": True}), flush=True)
                            break
                        print(json.dumps({"id": req["id"], "ok": True, "device_id": "d", "headers": {"X-Apple-I-MD": "a", "X-Apple-I-MD-M": "b"}}), flush=True)
                    """
                ),
                encoding="utf-8",
            )
            pool = store_http.SocksBridgePool(max_bridges=2)
            self.addCleanup(pool.close_idle)
            mgr = server.SidecarManager(
                data_dir=data_dir,
                max_adi_workers=4,
                bridge_pool=pool,
            )
            self.addCleanup(mgr.close_all)

            p1 = data_dir / "p1"
            p2 = data_dir / "p2"
            p1.mkdir()
            p2.mkdir()
            w1 = server.ADIWorkerProcess(
                p1,
                dict(DEVICE_BODY, proxy_url="http://127.0.0.1:18001", identity_version=3),
                worker_script=script,
                bridge_pool=pool,
            )
            w2 = server.ADIWorkerProcess(
                p2,
                dict(DEVICE_BODY, proxy_url="http://127.0.0.1:18002", identity_version=3),
                worker_script=script,
                bridge_pool=pool,
            )
            with mgr._pool_cond:
                mgr._workers["p1"] = w1
                mgr._workers["p2"] = w2

            # Bridge pool is now saturated (2/2 leased by idle ADI workers).
            with self.assertRaises(store_http.StoreBusyError):
                pool.acquire("http://127.0.0.1:18003", allow_5223=True, force_bridge=True)

            # Reclaim path MUST evict oldest idle ADI worker (p1) and succeed for new APS proxy lease.
            aps_lease = server._acquire_bridge_with_reclaim(
                pool,
                "http://127.0.0.1:18003",
                allow_5223=True,
                force_bridge=True,
                reclaim_bridge_capacity=lambda: mgr.evict_idle_workers_for_bridge_capacity(exclude_key="p3"),
            )
            self.addCleanup(aps_lease.release)
            self.assertTrue(aps_lease.bridged)
            with mgr._pool_cond:
                self.assertNotIn("p1", mgr._workers)
                self.assertIn("p2", mgr._workers)

            # Direct (no-proxy) idle worker must NOT be evicted when bridge capacity is requested.
            p_direct = data_dir / "p_direct"
            p_direct.mkdir()
            w_direct = server.ADIWorkerProcess(
                p_direct,
                dict(DEVICE_BODY, proxy_url="", identity_version=3),
                worker_script=script,
                bridge_pool=pool,
            )
            with mgr._pool_cond:
                mgr._workers.pop("p2", None)
                mgr._workers["p_direct"] = w_direct
            w2.close(force=True)
            self.assertEqual(mgr.evict_idle_workers_for_bridge_capacity(), 0)
            with mgr._pool_cond:
                self.assertIn("p_direct", mgr._workers)


if __name__ == "__main__":
    unittest.main()
