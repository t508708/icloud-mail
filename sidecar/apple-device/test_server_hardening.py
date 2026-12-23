"""Hardening tests for sidecar server.py (NAC concurrency, ADI error handling, shutdown, APS rc, keep-alive)."""
from __future__ import annotations

import base64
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
            ("", "", False, False, False),
            ("http://127.0.0.1:8080", "http://127.0.0.1:8080", False, False, True),
            ("http://203.0.113.8:8080", "http://203.0.113.8:8080", True, False, True),
            ("socks5h://203.0.113.8:1080", "http://127.0.0.1:18080", False, True, True),
            ("http://203.0.113.8:8080", "http://203.0.113.8:8080", False, False, False),
        )
        reply = dict(ok=True, device_id="d", certificate_pem="c", private_key_pem="k", push_token_hex="00")
        for raw, effective, required, bridged, fenced in cases:
            with self.subTest(proxy=raw, require_proxy=required, bridged=bridged), \
                    tempfile.TemporaryDirectory() as tmp:
                mgr = make_manager(tmp, None)
                lease = mock.Mock(proxy_url=effective, bridged=bridged)
                body = dict(DEVICE_BODY, proxy_url=raw, upstream_proxy_url="", require_proxy=required)
                proc = subprocess.CompletedProcess([], 0, stdout=json.dumps(reply), stderr="")
                try:
                    with mock.patch.object(server, "EGRESS_PROXY", ""), \
                            mock.patch.object(server, "UPSTREAM_PROXY", ""), \
                            mock.patch.object(mgr._bridge_pool, "acquire", return_value=lease), \
                            mock.patch.object(server.subprocess, "run", return_value=proc) as run:
                        mgr.provision_aps("a" * 16, body)
                    env = run.call_args.kwargs["env"]
                    self.assertEqual("LD_PRELOAD" in env, fenced)
                    self.assertEqual("SIDECAR_FENCE_BLOCK_NON_LOOPBACK" in env, fenced)
                    self.assertEqual("SIDECAR_FENCE_ALLOW_5223" in env, fenced)
                    if raw:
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
    def test_5223_permission_requires_explicit_fence_opt_in(self):
        with mock.patch.dict(os.environ, {"SIDECAR_FENCE_ALLOW_5223": "1"}):
            for fenced, allowed in ((False, False), (False, True), (True, False), (True, True)):
                with self.subTest(fenced=fenced, allowed=allowed):
                    env = server.build_worker_env(fenced, proxy_url="", allow_5223=allowed)
                    self.assertEqual("SIDECAR_FENCE_ALLOW_5223" in env, fenced and allowed)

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

            for value in ("1", "true", "TRUE", "yes", "Yes", "0", "false", "2", ""):
                env["SIDECAR_FENCE_ALLOW_5223"] = value
                # The loopback port may be closed; EACCES identifies fence denial.
                port_probe = probe[:probe.index("print(json.dumps")] + textwrap.dedent("""
                    print(json.dumps({
                        "loop_5223": try_conn("127.0.0.1", 5223),
                        "pub_443": try_conn("192.0.2.1", 443),
                        "pub_5223": try_conn("192.0.2.1", 5223),
                    }))
                """)
                result = json.loads(subprocess.check_output([sys.executable, "-c", port_probe], env=env, text=True))
                if value.lower() in ("1", "true", "yes"):
                    self.assertNotEqual(result["loop_5223"], 13)
                else:
                    self.assertEqual(result["loop_5223"], 13)
                self.assertEqual(result["pub_443"], 13)
                self.assertEqual(result["pub_5223"], 13)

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


if __name__ == "__main__":
    unittest.main()
