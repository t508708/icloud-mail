"""Managed FairPlay SAP signing worker pool for Apple Store native auth."""
from __future__ import annotations

import base64
from collections import OrderedDict
from concurrent.futures import Future, TimeoutError as FutureTimeout
import json
import os
import pathlib
import re
import select
import subprocess
import threading
import time
from typing import Callable
from urllib.parse import urlsplit

from store_http import (
    DEFAULT_SOCKS_BRIDGE_POOL,
    STORE_MAX_REQ_BODY_BYTES,
    SocksBridgeLease,
    SocksBridgePool,
    StoreBusyError,
    StoreRequestRejectedError,
    StoreTimeoutError,
    StoreTransportError,
    parse_proxy_url,
)

HARDWARE_HEX_RE = re.compile(r"^[0-9A-F]{12}\Z")

SAP_DEFAULT_TIMEOUT_SEC = 20.0
SAP_MIN_TIMEOUT_SEC = 3.0
SAP_MAX_TIMEOUT_SEC = 45.0
SAP_INIT_TIMEOUT_SEC = 10.0
SAP_QUEUE_TIMEOUT_SEC = 15.0

SAP_MAX_WORKERS_HARD_CAP = 16
SAP_MAX_SIGNERS_PER_WORKER_HARD_CAP = 32


def _configured_int(env_name: str, default: int, hard_cap: int) -> int:
    raw = os.environ.get(env_name, "").strip()
    if not raw:
        return default
    try:
        val = int(raw)
    except ValueError:
        return default
    return max(1, min(hard_cap, val))


DEFAULT_SAP_MAX_WORKERS = _configured_int("SIDECAR_SAP_MAX_WORKERS", 4, SAP_MAX_WORKERS_HARD_CAP)
DEFAULT_SAP_MAX_SIGNERS_PER_WORKER = _configured_int(
    "SIDECAR_SAP_MAX_SIGNERS_PER_WORKER",
    8,
    SAP_MAX_SIGNERS_PER_WORKER_HARD_CAP,
)


def validate_sap_url(raw_url: str) -> str:
    if not isinstance(raw_url, str) or not raw_url.strip() or len(raw_url) > 4096:
        raise StoreRequestRejectedError("unsupported_sap_endpoint")
    cleaned = raw_url.strip()
    if any(ch in cleaned for ch in ("\r", "\n", " ", "\t")):
        raise StoreRequestRejectedError("unsupported_sap_endpoint")
    parsed = urlsplit(cleaned)
    if parsed.scheme.lower() != "https" or parsed.username or parsed.password or parsed.fragment:
        raise StoreRequestRejectedError("unsupported_sap_endpoint")
    host = (parsed.hostname or "").lower()
    if not host or (not host.endswith(".apple.com") and not host.endswith(".mzstatic.com")):
        raise StoreRequestRejectedError("unsupported_sap_endpoint")
    try:
        port = parsed.port
    except ValueError as exc:
        raise StoreRequestRejectedError("unsupported_sap_endpoint") from exc
    if port not in (None, 443):
        raise StoreRequestRejectedError("unsupported_sap_endpoint")
    if not (parsed.path or "").startswith("/"):
        raise StoreRequestRejectedError("unsupported_sap_endpoint")
    return cleaned


def _validate_optional_sap_text(raw, err_code: str, max_len: int = 512) -> str:
    if raw is None or raw == "":
        return ""
    if not isinstance(raw, str):
        raise StoreRequestRejectedError(err_code)
    val = raw.strip()
    if len(val) > max_len or "\r" in val or "\n" in val or "\x00" in val:
        raise StoreRequestRejectedError(err_code)
    return val


def _validate_sign_payload(
    payload: dict,
    *,
    default_proxy: str = "",
    default_upstream_proxy: str = "",
) -> tuple[str, str, str, str, str, str, str, str, float]:
    if not isinstance(payload, dict):
        raise StoreRequestRejectedError("invalid_sap_payload")

    raw_hw = payload.get("hardware_hex")
    if not isinstance(raw_hw, str):
        raise StoreRequestRejectedError("invalid_sap_hardware")
    hardware_hex = raw_hw.strip().upper()
    if not HARDWARE_HEX_RE.fullmatch(hardware_hex):
        raise StoreRequestRejectedError("invalid_sap_hardware")

    setup_url = validate_sap_url(payload.get("setup_url", ""))
    cert_url = validate_sap_url(payload.get("cert_url", ""))

    raw_version = payload.get("version", 200)
    if isinstance(raw_version, bool) or not isinstance(raw_version, int) or raw_version != 200:
        raise StoreRequestRejectedError("unsupported_sap_version")

    raw_body_b64 = payload.get("body_b64")
    if not isinstance(raw_body_b64, str) or not raw_body_b64.strip():
        raise StoreRequestRejectedError("invalid_sap_body")
    try:
        body_bytes = base64.b64decode(raw_body_b64.strip(), validate=True)
    except Exception as exc:
        raise StoreRequestRejectedError("invalid_sap_body") from exc
    if len(body_bytes) == 0 or len(body_bytes) > STORE_MAX_REQ_BODY_BYTES:
        raise StoreRequestRejectedError("invalid_sap_body")
    clean_body_b64 = base64.b64encode(body_bytes).decode("ascii")

    direct_egress = bool(payload.get("direct_egress"))
    require_proxy = bool(payload.get("require_proxy"))
    raw_proxy = payload.get("proxy_url")
    if raw_proxy is None:
        raw_proxy = ""
    if not isinstance(raw_proxy, str):
        raise StoreRequestRejectedError("unsupported_store_proxy")
    effective_proxy = raw_proxy.strip() or ("" if direct_egress else (default_proxy or "").strip())
    if effective_proxy:
        parse_proxy_url(effective_proxy)

    raw_upstream = payload.get("upstream_proxy_url")
    if raw_upstream is None:
        raw_upstream = ""
    if not isinstance(raw_upstream, str):
        raise StoreRequestRejectedError("unsupported_store_proxy")
    effective_upstream = raw_upstream.strip() or ("" if direct_egress else (default_upstream_proxy or "").strip())
    if effective_upstream:
        parse_proxy_url(effective_upstream)

    if require_proxy and not effective_proxy and not effective_upstream:
        raise StoreRequestRejectedError("SIDECAR_PROXY_REQUIRED")

    user_agent = _validate_optional_sap_text(payload.get("user_agent"), "invalid_sap_user_agent", max_len=512)
    os_version = _validate_optional_sap_text(payload.get("os_version"), "invalid_sap_os_version", max_len=64)

    raw_timeout_ms = payload.get("timeout_ms", int(SAP_DEFAULT_TIMEOUT_SEC * 1000))
    if isinstance(raw_timeout_ms, bool) or not isinstance(raw_timeout_ms, (int, float)):
        raise StoreRequestRejectedError("invalid_sap_timeout")
    timeout_sec = max(SAP_MIN_TIMEOUT_SEC, min(SAP_MAX_TIMEOUT_SEC, float(raw_timeout_ms) / 1000.0))
    return (
        hardware_hex,
        setup_url,
        cert_url,
        clean_body_b64,
        effective_proxy,
        effective_upstream,
        user_agent,
        os_version,
        timeout_sec,
    )


def _poll_fd(fd: int, events: int, timeout_sec: float) -> bool:
    poller = select.poll()
    poller.register(fd, events)
    timeout_ms = 0 if timeout_sec <= 0 else max(1, int(timeout_sec * 1000))
    return bool(poller.poll(timeout_ms))


def _readline_fd_with_timeout(
    stream,
    timeout: float,
    *,
    deadline: float | None = None,
    rx_buf: bytearray | None = None,
) -> str:
    fd = stream.fileno()
    effective_deadline = deadline if deadline is not None else (time.monotonic() + max(0.05, timeout))
    buf = rx_buf if rx_buf is not None else bytearray()

    while True:
        nl = buf.find(b"\n")
        if nl != -1:
            if nl > 512 * 1024:
                buf.clear()
                raise StoreTransportError("sap_worker_oversize_reply")
            raw_line = bytes(buf[:nl])
            del buf[: nl + 1]
            return raw_line.decode("utf-8", errors="strict")

        if len(buf) > 512 * 1024:
            buf.clear()
            raise StoreTransportError("sap_worker_oversize_reply")

        remaining = effective_deadline - time.monotonic()
        if remaining <= 0:
            raise StoreTimeoutError("sap_sign_timeout")
        if not _poll_fd(fd, select.POLLIN | select.POLLHUP | select.POLLERR, remaining):
            raise StoreTimeoutError("sap_sign_timeout")
        chunk = os.read(fd, 4096)
        if not chunk:
            raise EOFError("sap_worker_eof")
        buf.extend(chunk)


def _wait_process_exit(proc: subprocess.Popen) -> None:
    """Ensure killed/terminated subprocess has completely exited before releasing its worker slot."""
    while True:
        try:
            proc.wait(timeout=1.0)
            return
        except subprocess.TimeoutExpired:
            try:
                proc.kill()
            except Exception:
                pass
        except ChildProcessError:
            return


def _terminate_and_wait_proc(proc: subprocess.Popen | None) -> None:
    """Terminate and reap a detached subprocess strictly outside locks."""
    if proc is None:
        return
    try:
        if proc.stdin:
            proc.stdin.close()
    except Exception:
        pass
    try:
        if proc.poll() is None:
            proc.kill()
    except Exception:
        pass
    _wait_process_exit(proc)
    for stream in (proc.stdout, proc.stderr):
        try:
            if stream:
                stream.close()
        except Exception:
            pass


class SAPSignerWorker:
    """Thread-safe persistent subprocess client for a single /app/sap-signer worker."""

    def __init__(
        self,
        binary_path: str | None = None,
        cache_home: str | None = None,
        max_signers_per_worker: int | None = None,
        popen_factory: Callable[..., subprocess.Popen] | None = None,
        fence_path: str | None = None,
        block_non_loopback: bool = False,
    ) -> None:
        self.binary_path = binary_path or os.environ.get("SIDECAR_SAP_SIGNER_PATH", "/app/sap-signer")
        self.cache_home = cache_home or os.environ.get("XDG_CACHE_HOME", "/app/sap-cache")
        self.fence_path = fence_path if fence_path is not None else os.environ.get("SIDECAR_FENCE_PATH", "/app/libfence.so")
        self.block_non_loopback = bool(block_non_loopback)
        raw_max_signers = (
            DEFAULT_SAP_MAX_SIGNERS_PER_WORKER
            if max_signers_per_worker is None
            else int(max_signers_per_worker)
        )
        self.max_signers_per_worker = max(1, min(SAP_MAX_SIGNERS_PER_WORKER_HARD_CAP, raw_max_signers))
        self._popen_factory = popen_factory or subprocess.Popen
        self._lock = threading.Lock()
        self._capacity = threading.BoundedSemaphore(self.max_signers_per_worker)
        self._pending: dict[int, Future] = {}
        self._proc: subprocess.Popen | None = None
        self._proc_block_non_loopback: bool = False
        self._next_id = 1

    def _build_env(
        self,
        *,
        block_non_loopback: bool | None = None,
        allow_addrs: str = "",
        require_fence: bool = False,
    ) -> dict[str, str]:
        env = {
            "PATH": os.environ.get("PATH", "/usr/local/bin:/usr/bin:/bin"),
            "LANG": os.environ.get("LANG", "C.UTF-8"),
            "LC_ALL": os.environ.get("LC_ALL", "C.UTF-8"),
            "HOME": "/tmp",
            "XDG_CACHE_HOME": self.cache_home,
            "SIDECAR_SAP_MAX_SIGNERS_PER_WORKER": str(self.max_signers_per_worker),
        }
        for passthrough in ("SIDECAR_UNICORN_LIBRARY_PATH", "SIDECAR_UNICORN_LIBRARY_SHA256"):
            val = os.environ.get(passthrough, "").strip()
            if val:
                env[passthrough] = val
        eff_block = (
            self.block_non_loopback
            if block_non_loopback is None
            else bool(block_non_loopback)
        ) or (os.environ.get("SIDECAR_FENCE_BLOCK_NON_LOOPBACK", "").strip() == "1")
        fence_exists = bool(self.fence_path) and os.path.isfile(self.fence_path)
        if require_fence and not fence_exists:
            raise StoreTransportError("sap_fence_missing")
        if fence_exists:
            env["LD_PRELOAD"] = self.fence_path
            if eff_block:
                env["SIDECAR_FENCE_BLOCK_NON_LOOPBACK"] = "1"
                if allow_addrs:
                    env["SIDECAR_FENCE_ALLOW_ADDRS"] = allow_addrs
        return env

    def alive(self) -> bool:
        proc = self._proc
        return proc is not None and proc.poll() is None

    def _detach_proc_locked(self, target_proc: subprocess.Popen | None = None) -> subprocess.Popen | None:
        """Detach active proc and fail in-flight futures under lock; caller reaps proc outside lock."""
        proc = self._proc
        if proc is None:
            return None
        if target_proc is not None and proc is not target_proc:
            return None
        self._proc = None
        for pending in self._pending.values():
            if not pending.done():
                pending.set_exception(StoreTransportError("sap_worker_io_failed"))
        self._pending.clear()
        return proc

    def _ensure_started_locked(
        self,
        deadline: float | None = None,
        *,
        block_non_loopback: bool = False,
        require_fence: bool = False,
    ) -> tuple[subprocess.Popen | None, subprocess.Popen | None]:
        detached_old: subprocess.Popen | None = None
        if self._proc is not None and self._proc.poll() is None:
            if self._proc_block_non_loopback == bool(block_non_loopback):
                return self._proc, None
            if not self._pending:
                detached_old = self._detach_proc_locked()
            else:
                raise StoreBusyError("sap_worker_mode_busy")
        else:
            detached_old = self._detach_proc_locked()

        if deadline is not None and deadline - time.monotonic() <= 0:
            return None, detached_old

        bin_file = pathlib.Path(self.binary_path)
        if not bin_file.is_file():
            raise StoreTransportError("sap_worker_missing")

        env = self._build_env(
            block_non_loopback=block_non_loopback,
            require_fence=require_fence,
        )
        try:
            proc = self._popen_factory(
                [str(bin_file)],
                stdin=subprocess.PIPE,
                stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL,
                env=env,
                close_fds=True,
            )
        except OSError as exc:
            raise StoreTransportError("sap_worker_spawn_failed") from exc

        self._proc = proc
        self._proc_block_non_loopback = bool(block_non_loopback)
        init_deadline = time.monotonic() + SAP_INIT_TIMEOUT_SEC
        if deadline is not None:
            init_deadline = min(init_deadline, deadline)
        try:
            line = _readline_fd_with_timeout(
                proc.stdout,
                SAP_INIT_TIMEOUT_SEC,
                deadline=init_deadline,
            )
            banner = json.loads(line)
            if not isinstance(banner, dict) or banner.get("ready") is not True:
                raise StoreTransportError("sap_worker_bad_banner")
            os.set_blocking(proc.stdin.fileno(), False)
            threading.Thread(target=self._read_replies, args=(proc,), daemon=True).start()
        except Exception as exc:
            failed = self._detach_proc_locked(proc)
            if failed is not None:
                # Reap failed startup proc on a background daemon or caller path;
                # store on exception? Reap outside lock by returning via helper?
                # Raise after detaching; spawn failure is rare, reap asynchronously so lock never blocks.
                threading.Thread(target=_terminate_and_wait_proc, args=(failed,), daemon=True).start()
            if detached_old is not None:
                threading.Thread(target=_terminate_and_wait_proc, args=(detached_old,), daemon=True).start()
            if isinstance(exc, (StoreTimeoutError, StoreTransportError)):
                raise
            raise StoreTransportError("sap_worker_init_failed") from exc
        return proc, detached_old

    def _read_replies(self, proc: subprocess.Popen) -> None:
        # One reader per process. Replies may arrive in any order.
        detached: subprocess.Popen | None = None
        try:
            while True:
                line = proc.stdout.readline(512 * 1024 + 1)
                if not line.endswith(b"\n"):
                    break
                reply = json.loads(line)
                req_id = reply.get("id")
                with self._lock:
                    if self._proc is not proc:
                        return
                    if type(req_id) is not int:
                        break
                    fut = self._pending.pop(req_id, None)
                    if fut is None:
                        # Late reply for an already timed-out request: discard safely without killing peers.
                        continue
                    if not fut.done():
                        fut.set_result(reply)
        except (OSError, AttributeError, ValueError, RecursionError):
            pass
        finally:
            with self._lock:
                detached = self._detach_proc_locked(proc)
            if detached is not None:
                _terminate_and_wait_proc(detached)

    def close(self) -> None:
        proc: subprocess.Popen | None = None
        with self._lock:
            proc = self._detach_proc_locked()
        if proc is None:
            return
        if proc.poll() is None:
            try:
                if proc.stdin:
                    try:
                        os.set_blocking(proc.stdin.fileno(), True)
                    except Exception:
                        pass
                    proc.stdin.write(b'{"id":0,"op":"shutdown"}\n')
                    proc.stdin.flush()
                proc.wait(timeout=1.5)
            except Exception:
                pass
        _terminate_and_wait_proc(proc)

    def _sign_validated(
        self,
        *,
        hardware_hex: str,
        setup_url: str,
        cert_url: str,
        clean_body_b64: str,
        effective_proxy: str,
        proxy_cache_key: str = "",
        user_agent: str = "",
        os_version: str = "",
        deadline: float,
        block_non_loopback: bool = False,
        require_fence: bool = False,
    ) -> dict:
        if not self._lock.acquire(timeout=max(0.0, deadline - time.monotonic())):
            raise StoreTimeoutError("sap_sign_timeout")
        detached_to_reap: subprocess.Popen | None = None
        detached_old: subprocess.Popen | None = None
        try:
            proc, detached_old = self._ensure_started_locked(
                deadline=deadline,
                block_non_loopback=block_non_loopback,
                require_fence=require_fence,
            )
            if proc is None:
                raise StoreTimeoutError("sap_sign_timeout")
            remaining_sec = deadline - time.monotonic()
            if remaining_sec <= 0:
                raise StoreTimeoutError("sap_sign_timeout")
            req_id = self._next_id
            self._next_id += 1
            rpc_body = {
                "id": req_id,
                "hardware_hex": hardware_hex,
                "setup_url": setup_url,
                "cert_url": cert_url,
                "version": 200,
                "body_b64": clean_body_b64,
                "proxy_url": effective_proxy,
                "timeout_ms": max(100, int(remaining_sec * 1000)),
            }
            if proxy_cache_key:
                rpc_body["proxy_cache_key"] = proxy_cache_key
            if user_agent:
                rpc_body["user_agent"] = user_agent
            if os_version:
                rpc_body["os_version"] = os_version
            rpc_req = json.dumps(rpc_body, separators=(",", ":")).encode("utf-8") + b"\n"
            pending = self._pending[req_id] = Future()
            try:
                fd = proc.stdin.fileno()
                data = memoryview(rpc_req)
                while data:
                    remaining = deadline - time.monotonic()
                    if remaining <= 0 or not _poll_fd(fd, select.POLLOUT, remaining):
                        raise StoreTimeoutError("sap_sign_timeout")
                    try:
                        written = os.write(fd, data)
                    except BlockingIOError:
                        continue
                    if written <= 0:
                        raise OSError("sap_worker_stdin_closed")
                    data = data[written:]
            except StoreTimeoutError:
                detached_to_reap = self._detach_proc_locked(proc)
                raise
            except OSError as exc:
                detached_to_reap = self._detach_proc_locked(proc)
                raise StoreTransportError("sap_worker_io_failed") from exc
        finally:
            self._lock.release()
            if detached_old is not None:
                _terminate_and_wait_proc(detached_old)
            if detached_to_reap is not None:
                _terminate_and_wait_proc(detached_to_reap)

        try:
            resp = pending.result(timeout=max(0.0, deadline - time.monotonic()))
        except FutureTimeout as exc:
            kill_proc: subprocess.Popen | None = None
            with self._lock:
                self._pending.pop(req_id, None)
                # Do NOT kill a healthy shared worker while sibling concurrent signings are still in flight.
                if self._proc is proc and (not self._pending or proc.poll() is not None):
                    kill_proc = self._detach_proc_locked(proc)
            if kill_proc is not None:
                _terminate_and_wait_proc(kill_proc)
            raise StoreTimeoutError("sap_sign_timeout") from exc

        if not resp.get("ok"):
            err_code = str(resp.get("error") or "sap_sign_failed")
            if err_code.startswith(("invalid_", "unsupported_")):
                raise StoreRequestRejectedError(err_code)
            if err_code.endswith("_timeout"):
                raise StoreTimeoutError(err_code)
            raise StoreTransportError(err_code)

        sig_b64 = resp.get("signature_b64")
        if not isinstance(sig_b64, str) or not sig_b64:
            raise StoreTransportError("sap_invalid_signature")
        try:
            sig_raw = base64.b64decode(sig_b64, validate=True)
        except Exception as exc:
            raise StoreTransportError("sap_invalid_signature") from exc
        if not sig_raw:
            raise StoreTransportError("sap_invalid_signature")
        return {"signature_b64": base64.b64encode(sig_raw).decode("ascii")}

    def sign(
        self,
        payload: dict,
        *,
        default_proxy: str = "",
        default_upstream_proxy: str = "",
        bridge_pool: SocksBridgePool | None = None,
        deadline: float | None = None,
    ) -> dict:
        (
            hardware_hex,
            setup_url,
            cert_url,
            clean_body_b64,
            effective_proxy,
            effective_upstream,
            user_agent,
            os_version,
            timeout_sec,
        ) = _validate_sign_payload(
            payload,
            default_proxy=default_proxy,
            default_upstream_proxy=default_upstream_proxy,
        )
        now = time.monotonic()
        effective_deadline = now + timeout_sec
        if deadline is not None:
            effective_deadline = min(effective_deadline, deadline)

        queue_wait = min(SAP_QUEUE_TIMEOUT_SEC, max(0.0, effective_deadline - time.monotonic()))
        if queue_wait <= 0:
            raise StoreTimeoutError("sap_sign_timeout")
        if not self._capacity.acquire(timeout=queue_wait):
            if effective_deadline - time.monotonic() <= 0:
                raise StoreTimeoutError("sap_sign_timeout")
            raise StoreBusyError("sap_worker_busy")
        bridge_lease: SocksBridgeLease | None = None
        try:
            use_proxy = bool(effective_proxy or effective_upstream)
            wire_proxy = effective_proxy
            if use_proxy:
                pool = bridge_pool or DEFAULT_SOCKS_BRIDGE_POOL
                bridge_lease = pool.acquire(
                    effective_proxy,
                    upstream_proxy_url=effective_upstream or None,
                    force_bridge=True,
                )
                wire_proxy = bridge_lease.proxy_url if bridge_lease is not None else ""
            return self._sign_validated(
                hardware_hex=hardware_hex,
                setup_url=setup_url,
                cert_url=cert_url,
                clean_body_b64=clean_body_b64,
                effective_proxy=wire_proxy,
                proxy_cache_key=f"{effective_upstream}|{effective_proxy}" if use_proxy else "",
                user_agent=user_agent,
                os_version=os_version,
                deadline=effective_deadline,
                block_non_loopback=use_proxy,
                require_fence=bool(payload.get("require_proxy")),
            )
        finally:
            if bridge_lease is not None:
                bridge_lease.release()
            self._capacity.release()


class _SAPWorkerSlot:
    def __init__(self, worker: SAPSignerWorker) -> None:
        self.worker = worker
        self.busy = 0
        self.recent_keys: OrderedDict[tuple, None] = OrderedDict()

    def record_key(self, key: tuple, limit: int) -> None:
        if key in self.recent_keys:
            self.recent_keys.move_to_end(key)
            return
        while len(self.recent_keys) >= limit:
            self.recent_keys.popitem(last=False)
        self.recent_keys[key] = None


class SAPSignerPool:
    """Bounded multi-worker SAP signer pool (default 4 workers x 8 signers = 32 slots).

    Invariants:
    - At most max_workers sap-signer subprocesses exist at any instant, including killing/waiting.
    - A worker slot is never released until wait() confirms the subprocess has exited.
    - Single-attempt execution: if a request times out or fails I/O on its chosen worker, that worker
      is killed + waited, and the error is returned immediately WITHOUT replaying on the sibling worker.
    """

    def __init__(
        self,
        binary_path: str | None = None,
        cache_home: str | None = None,
        max_workers: int | None = None,
        max_signers_per_worker: int | None = None,
        popen_factory: Callable[..., subprocess.Popen] | None = None,
        bridge_pool: SocksBridgePool | None = None,
    ) -> None:
        raw_workers = DEFAULT_SAP_MAX_WORKERS if max_workers is None else int(max_workers)
        self.max_workers = max(1, min(SAP_MAX_WORKERS_HARD_CAP, raw_workers))
        raw_signers = (
            DEFAULT_SAP_MAX_SIGNERS_PER_WORKER
            if max_signers_per_worker is None
            else int(max_signers_per_worker)
        )
        self.max_signers_per_worker = max(1, min(SAP_MAX_SIGNERS_PER_WORKER_HARD_CAP, raw_signers))
        self._bridge_pool = bridge_pool or DEFAULT_SOCKS_BRIDGE_POOL
        self._guard = threading.Lock()
        self._cond = threading.Condition(self._guard)
        self._closed = False
        self._slots = [
            _SAPWorkerSlot(
                SAPSignerWorker(
                    binary_path=binary_path,
                    cache_home=cache_home,
                    max_signers_per_worker=self.max_signers_per_worker,
                    popen_factory=popen_factory,
                )
            )
            for _ in range(self.max_workers)
        ]

    def _pick_slot_locked(
        self,
        affinity_key: tuple,
        *,
        need_block_non_loopback: bool = False,
    ) -> _SAPWorkerSlot | None:
        def eligible(slot: _SAPWorkerSlot) -> bool:
            if slot.busy >= self.max_signers_per_worker:
                return False
            if slot.busy > 0 and slot.worker.alive() and slot.worker._proc_block_non_loopback != need_block_non_loopback:
                return False
            return True

        def priority(slot: _SAPWorkerSlot):
            alive = slot.worker.alive()
            mode_match = alive and (slot.worker._proc_block_non_loopback == need_block_non_loopback)
            hit = mode_match and affinity_key in slot.recent_keys
            full = mode_match and len(slot.recent_keys) >= self.max_signers_per_worker
            return slot.busy, not hit, not mode_match, full, not alive

        return min(
            (s for s in self._slots if eligible(s)),
            key=priority,
            default=None,
        )

    def sign(
        self,
        payload: dict,
        *,
        default_proxy: str = "",
        default_upstream_proxy: str = "",
        deadline: float | None = None,
    ) -> dict:
        (
            hardware_hex,
            setup_url,
            cert_url,
            clean_body_b64,
            effective_proxy,
            effective_upstream,
            user_agent,
            os_version,
            timeout_sec,
        ) = _validate_sign_payload(
            payload,
            default_proxy=default_proxy,
            default_upstream_proxy=default_upstream_proxy,
        )
        now = time.monotonic()
        effective_deadline = now + timeout_sec
        if deadline is not None:
            effective_deadline = min(effective_deadline, deadline)
        queue_deadline = min(effective_deadline, now + SAP_QUEUE_TIMEOUT_SEC)

        affinity_key = (
            hardware_hex,
            setup_url,
            cert_url,
            effective_upstream,
            effective_proxy,
            user_agent,
            os_version,
        )

        use_proxy = bool(effective_proxy or effective_upstream)
        chosen_slot: _SAPWorkerSlot | None = None
        with self._cond:
            while True:
                if self._closed:
                    raise StoreTransportError("sap_pool_closed")
                chosen_slot = self._pick_slot_locked(
                    affinity_key,
                    need_block_non_loopback=use_proxy,
                )
                if chosen_slot is not None:
                    chosen_slot.busy += 1
                    break
                now_loop = time.monotonic()
                if effective_deadline - now_loop <= 0:
                    raise StoreTimeoutError("sap_sign_timeout")
                rem_queue = queue_deadline - now_loop
                if rem_queue <= 0:
                    raise StoreBusyError("sap_worker_busy")
                self._cond.wait(timeout=rem_queue)

        # Execute strictly once on chosen_slot.worker; NEVER replay on another worker!
        bridge_lease: SocksBridgeLease | None = None
        try:
            wire_proxy = effective_proxy
            if use_proxy:
                bridge_lease = self._bridge_pool.acquire(
                    effective_proxy,
                    upstream_proxy_url=effective_upstream or None,
                    force_bridge=True,
                )
                wire_proxy = bridge_lease.proxy_url if bridge_lease is not None else ""
            kwargs = {
                "hardware_hex": hardware_hex,
                "setup_url": setup_url,
                "cert_url": cert_url,
                "clean_body_b64": clean_body_b64,
                "effective_proxy": wire_proxy,
                "proxy_cache_key": f"{effective_upstream}|{effective_proxy}" if use_proxy else "",
                "user_agent": user_agent,
                "os_version": os_version,
                "deadline": effective_deadline,
            }
            if use_proxy:
                kwargs["block_non_loopback"] = True
            if payload.get("require_proxy"):
                kwargs["require_fence"] = True
            return chosen_slot.worker._sign_validated(**kwargs)
        finally:
            if bridge_lease is not None:
                bridge_lease.release()
            with self._cond:
                if chosen_slot.worker.alive():
                    chosen_slot.record_key(affinity_key, self.max_signers_per_worker)
                else:
                    chosen_slot.recent_keys.clear()
                chosen_slot.busy -= 1
                self._cond.notify_all()

    def diagnostics(self) -> dict[str, int]:
        with self._guard:
            return {
                "sap_workers_max": self.max_workers,
                "sap_signers_per_worker_max": self.max_signers_per_worker,
                "sap_signers_budget_max": self.max_workers * self.max_signers_per_worker,
                "sap_workers_alive": sum(1 for s in self._slots if s.worker.alive()),
                "sap_workers_busy": sum(1 for s in self._slots if s.busy),
                "sap_signers_busy": sum(s.busy for s in self._slots),
            }

    def close(self) -> None:
        with self._cond:
            self._closed = True
            self._cond.notify_all()
            while any(s.busy for s in self._slots):
                self._cond.wait()
            for s in self._slots:
                s.busy = 1

        try:
            for s in self._slots:
                s.worker.close()
                s.recent_keys.clear()
        finally:
            with self._cond:
                for s in self._slots:
                    s.busy = 0
                self._cond.notify_all()


DEFAULT_SAP_WORKER = SAPSignerPool()
