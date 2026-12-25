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

        def raw_connect_status(port: int, target: str, payload: bytes = b"") -> tuple[str, bytes]:
            with socket.create_connection(("127.0.0.1", port), timeout=3) as s:
                s.sendall(f"CONNECT {target} HTTP/1.1\r\nHost: {target}\r\n\r\n".encode("ascii"))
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

        # Default bridge MUST reject Apple 5223.
        st, _ = raw_connect_status(lease_default.tunnel_port, "17.57.144.23:5223")
        self.assertIn("403", st)
        # APNs bridge MUST reject non-Apple 5223.
        st, _ = raw_connect_status(lease_apns.tunnel_port, "192.0.2.1:5223")
        self.assertIn("403", st)
        # APNs bridge MUST allow Apple IPv4 & IPv6 5223 and format IPv6 authority with brackets upstream.
        st, body = raw_connect_status(lease_apns.tunnel_port, "17.57.144.23:5223", b"hello-v4")
        self.assertIn("200", st)
        self.assertEqual(body, b"UPSTREAM:17.57.144.23:5223:hello-v4")
        st, body = raw_connect_status(lease_apns.tunnel_port, "[2620:149:a44:200::1]:5223", b"hello-v6")
        self.assertIn("200", st)
        self.assertEqual(body, b"UPSTREAM:[2620:149:a44:200::1]:5223:hello-v6")
        self.assertEqual(seen_targets, ["17.57.144.23:5223", "[2620:149:a44:200::1]:5223"])

        lease_chain = pool.acquire(
            "socks5h://exituser:exitsecret@127.0.0.1:1080",
            upstream_proxy_url="http://upuser:upsecret@127.0.0.1:8081",
        )
        self.assertIsNotNone(lease_chain)
        self.assertTrue(lease_chain.bridged)
        self.assertTrue(lease_chain.proxy_url.startswith("http://127.0.0.1:"))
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
                if target == "17.57.144.99:5223":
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
                [gcc, "-shared", "-fPIC", "-O2", str(pathlib.Path(__file__).resolve().parent / "fence.c"), "-o", str(fence_so), "-ldl"],
                check=True,
            )
            env = dict(os.environ)
            env["LD_PRELOAD"] = str(fence_so)
            env["SIDECAR_FENCE_BLOCK_NON_LOOPBACK"] = "1"
            env["SIDECAR_FENCE_TUNNEL_5223_PORT"] = str(lease.tunnel_port)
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

                # 2) Slow upstream rejection: non-blocking connect() returns fast, then cleanly EOFs without leaking 502 HTML.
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
        bridge_port = int(lease.proxy_url.rsplit(":", 1)[1])

        client = socket.create_connection(("127.0.0.1", bridge_port), timeout=5)
        self.addCleanup(client.close)
        client.sendall(b"CONNECT remote.apple.example:443 HTTP/1.1\r\nHost: remote.apple.example:443\r\n\r\n")
        resp = b""
        while b"\r\n\r\n" not in resp:
            resp += client.recv(4096)
        self.assertIn(b"200 Connection Established", resp)
        client.sendall(b"PING")
        self.assertEqual(client.recv(64), b"PONG-TWO-HOP")
        self.assertIn(f"http_upstream:127.0.0.1:{socks_srv.server_address[1]}", events)
        self.assertIn("socks5_exit:remote.apple.example:443", events)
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
        self.assertTrue(req1["proxy_url"].startswith("http://127.0.0.1:"))
        self.assertEqual(env1["HTTPS_PROXY"], req1["proxy_url"])
        self.assertEqual(req1["user_agent"], "com.apple.iCloudHelper/282 CFNetwork/1568.300.101 Darwin/24.2.0")
        self.assertEqual(req1["os_version"], "15.2")

        req2, env2 = captured[1]
        self.assertTrue(req2["proxy_url"].startswith("http://127.0.0.1:"))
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
        self.assertTrue(seen_rpc[0]["effective_proxy"].startswith("http://127.0.0.1:"))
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
        self.assertEqual(native_payload.get("xnu_lib_path"), "/app/nac-cache/libxnu_io_enc.so")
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


if __name__ == "__main__":
    unittest.main()
