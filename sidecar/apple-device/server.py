"""Internal HTTP sidecar for Linux x86_64 native Apple device provisioning & ClearADI."""
from __future__ import annotations

import base64
from collections import OrderedDict
from collections.abc import Callable
from concurrent.futures import Future, ThreadPoolExecutor, TimeoutError as FutureTimeout
from contextlib import contextmanager
import gzip
import hashlib
import hmac
import io
import ipaddress
import json
import os
import pathlib
import plistlib
import re
import selectors
import shutil
import signal
import socket
import stat
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import uuid
import zlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from bridge import (
    EXPECTED_CONTENT_HASH,
    EXPECTED_LINUX_SHA256,
    atomic_write_bytes,
    device_hardware_uuids,
    expected_linux_sha256,
    fsync_directory,
    get_verified_library_fingerprint,
    hardware_profile_binding_tuple,
    merge_hardware_profile_overrides,
    normalize_hardware_profile,
    verify_library_sha256,
)
from common_proc import (
    readline_fd_with_timeout,
    terminate_and_wait_proc,
    validate_optional_text,
    wait_process_exit,
    write_all_fd_with_deadline,
)
from store_http import (
    DEFAULT_SOCKS_BRIDGE_POOL,
    SocksBridgeLease,
    SocksBridgePool,
    StoreBusyError,
    StoreRequestRejectedError,
    StoreTimeoutError,
    StoreTransportError,
    execute_store_http,
    parse_proxy_url,
)
from store_sap import DEFAULT_SAP_WORKER, SAPSignerPool, SAPSignerWorker

LISTEN_ADDR = os.environ.get("SIDECAR_LISTEN_ADDR", "127.0.0.1:7979")
DATA_DIR = pathlib.Path(os.environ.get("SIDECAR_DATA_DIR", "/data/profiles")).resolve()
LIBRARY_PATH = os.environ.get("SIDECAR_LIBRARY_PATH", "/app/librust_lib_bluebubbles.so")
FENCE_PATH = os.environ.get("SIDECAR_FENCE_PATH", "/app/libfence.so")
SHARED_TOKEN = os.environ.get("SIDECAR_TOKEN", "").strip()
EGRESS_PROXY = os.environ.get("SIDECAR_EGRESS_PROXY", "").strip()
UPSTREAM_PROXY = os.environ.get("SIDECAR_UPSTREAM_PROXY", "").strip()

# Persistent process-level node instance UUID exposed via /healthz for SameNodeContext.
NODE_INSTANCE_ID = str(uuid.uuid4())

IDLE_TTL_SECONDS = max(30, int(os.environ.get("SIDECAR_IDLE_TTL_SECONDS", "900")))
MAX_ADI_WORKERS = max(1, min(64, int(os.environ.get("SIDECAR_MAX_ADI_WORKERS", "8"))))
MAX_PROVISION_CONCURRENCY = max(1, min(8, int(os.environ.get("SIDECAR_MAX_PROVISION_CONCURRENCY", "2"))))
MAX_HTTP_CONCURRENCY = max(1, min(256, int(os.environ.get("SIDECAR_MAX_HTTP_CONCURRENCY", "32"))))
HTTP_REQUEST_QUEUE_SIZE = max(8, min(1024, int(os.environ.get("SIDECAR_HTTP_QUEUE_SIZE", "64"))))

INIT_TIMEOUT_SECONDS = max(5.0, float(os.environ.get("SIDECAR_INIT_TIMEOUT_SECONDS", "45")))
RPC_TIMEOUT_SECONDS = max(3.0, float(os.environ.get("SIDECAR_RPC_TIMEOUT_SECONDS", "25")))
PROVISION_TIMEOUT_SECONDS = max(10.0, float(os.environ.get("SIDECAR_PROVISION_TIMEOUT_SECONDS", "90")))
QUEUE_TIMEOUT_SECONDS = max(2.0, float(os.environ.get("SIDECAR_QUEUE_TIMEOUT_SECONDS", "30")))
HTTP_IO_TIMEOUT_SECONDS = max(5.0, float(os.environ.get("SIDECAR_HTTP_IO_TIMEOUT_SECONDS", "30")))
# Idle wait for the *next* request on a keep-alive connection (first request still uses HTTP_IO_TIMEOUT_SECONDS).
HTTP_KEEPALIVE_IDLE_SECONDS = max(0.5, float(os.environ.get("SIDECAR_HTTP_KEEPALIVE_IDLE_SECONDS", "5")))
# When the connection semaphore has this many (or fewer) free slots, stop keeping connections alive.
HTTP_CONN_LOW_WATERMARK = 2

SNAPSHOT_MAX_FILES = 32
SNAPSHOT_MAX_ENTRIES = 64
SNAPSHOT_MAX_PATH_LEN = 128
SNAPSHOT_MAX_DEPTH = 4
SNAPSHOT_MAX_BYTES = 2 * 1024 * 1024  # 2 MiB uncompressed file content ceiling
SNAPSHOT_MAX_RAW_TAR_BYTES = 3 * 1024 * 1024  # 3 MiB hard ceiling on decompressed tar stream
MAX_REQUEST_BODY_BYTES = 4 * 1024 * 1024  # 4 MiB ceiling for snapshot restore
MAX_STORE_HTTP_JSON_BYTES = 1024 * 1024  # 1 MiB ceiling for Store HTTP JSON envelope
MAX_WORKER_LINE_BYTES = 262144  # 256 KiB line ceiling

APP_DIR = pathlib.Path(__file__).resolve().parent
PROFILE_KEY_RE = re.compile(r"^[0-9a-f]{16,64}$")
ACCOUNT_KEY_RE = re.compile(r"^[A-Za-z0-9._-]{1,128}$")
MIN_TOKEN_LENGTH = 16
NAC_TIMEOUT_SECONDS = max(3.0, float(os.environ.get("SIDECAR_NAC_TIMEOUT_SECONDS", "38")))
NAC_MAX_CONCURRENCY = max(1, min(64, int(os.environ.get("SIDECAR_NAC_MAX_CONCURRENCY", "4"))))
DEFAULT_NAC_MAX_WORKERS = max(1, min(8, int(os.environ.get("SIDECAR_NAC_MAX_WORKERS", "2"))))
NAC_INIT_TIMEOUT_SECONDS = max(3.0, float(os.environ.get("SIDECAR_NAC_INIT_TIMEOUT_SECONDS", "15")))
NAC_WORKER_MAX_LINE_BYTES = 1024 * 1024  # 1 MiB cap for persistent NAC NDJSON responses

_REAL_SUBPROCESS_RUN = subprocess.run
MAX_SUBPROCESS_STDOUT_BYTES = 1024 * 1024  # 1 MiB cap for short-lived helper stdout
MAX_SUBPROCESS_STDERR_BYTES = 256 * 1024   # 256 KiB cap for short-lived helper stderr

_VERIFIED_LIBRARY_META_LOCK = threading.Lock()
_VERIFIED_LIBRARY_META: dict[str, tuple[str, int, int, int, int, str]] = {}


def verify_and_record_library(
    library_path: str = LIBRARY_PATH,
    *,
    expected_sha256: str | None = None,
) -> tuple[str, int, int, int, int, str]:
    """Verify shared library SHA-256 and record its file-stat fingerprint metadata."""
    resolved_expected = expected_sha256 if expected_sha256 is not None else expected_linux_sha256()
    if not str(resolved_expected).strip():
        raise RuntimeError("expected SHA-256 digest is required")
    if expected_sha256 is None:
        verify_library_sha256(library_path)
    fingerprint = get_verified_library_fingerprint(library_path, expected_sha256=resolved_expected)
    with _VERIFIED_LIBRARY_META_LOCK:
        _VERIFIED_LIBRARY_META[fingerprint[0]] = fingerprint
    return fingerprint


def _kill_process_group(proc: subprocess.Popen) -> None:
    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    except Exception:
        try:
            proc.kill()
        except Exception:
            pass
    _wait_proc_exit(proc)


def _run_bounded_subprocess(
    cmd: list[str],
    *,
    input_text: str,
    env: dict[str, str],
    timeout: float,
    max_stdout_bytes: int = MAX_SUBPROCESS_STDOUT_BYTES,
    max_stderr_bytes: int = MAX_SUBPROCESS_STDERR_BYTES,
) -> subprocess.CompletedProcess:
    """Run a short-lived subprocess in its own process group with bounded stdout/stderr caps."""
    if subprocess.run is not _REAL_SUBPROCESS_RUN:
        return subprocess.run(
            cmd,
            input=input_text,
            capture_output=True,
            text=True,
            encoding="utf-8",
            env=env,
            timeout=timeout,
        )

    proc = subprocess.Popen(
        cmd,
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        env=env,
        start_new_session=True,
        close_fds=True,
    )
    deadline = time.monotonic() + max(0.05, float(timeout))
    in_bytes = memoryview(input_text.encode("utf-8"))
    in_offset = 0
    out_buf = bytearray()
    err_buf = bytearray()
    sel = selectors.DefaultSelector()
    try:
        assert proc.stdin is not None and proc.stdout is not None and proc.stderr is not None
        os.set_blocking(proc.stdin.fileno(), False)
        os.set_blocking(proc.stdout.fileno(), False)
        os.set_blocking(proc.stderr.fileno(), False)
        if len(in_bytes) > 0:
            sel.register(proc.stdin, selectors.EVENT_WRITE, "stdin")
        else:
            try:
                proc.stdin.close()
            except Exception:
                pass
        sel.register(proc.stdout, selectors.EVENT_READ, "stdout")
        sel.register(proc.stderr, selectors.EVENT_READ, "stderr")

        while sel.get_map():
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                _kill_process_group(proc)
                raise subprocess.TimeoutExpired(
                    cmd,
                    timeout,
                    output=out_buf.decode("utf-8", errors="replace"),
                    stderr=err_buf.decode("utf-8", errors="replace"),
                )
            events = sel.select(timeout=min(0.25, remaining))
            if not events:
                continue
            for key, _mask in events:
                tag = key.data
                fobj = key.fileobj
                if tag == "stdin":
                    try:
                        written = os.write(fobj.fileno(), in_bytes[in_offset:])
                        in_offset += written
                        if in_offset >= len(in_bytes):
                            sel.unregister(fobj)
                            fobj.close()
                    except BlockingIOError:
                        continue
                    except (BrokenPipeError, OSError):
                        try:
                            sel.unregister(fobj)
                        except Exception:
                            pass
                        try:
                            fobj.close()
                        except Exception:
                            pass
                else:
                    try:
                        chunk = os.read(fobj.fileno(), 8192)
                    except BlockingIOError:
                        continue
                    except OSError:
                        chunk = b""
                    if not chunk:
                        sel.unregister(fobj)
                        try:
                            fobj.close()
                        except Exception:
                            pass
                        continue
                    if tag == "stdout":
                        out_buf.extend(chunk)
                        if len(out_buf) > max_stdout_bytes:
                            _kill_process_group(proc)
                            raise RuntimeError("subprocess stdout exceeded safety limit")
                    else:
                        err_buf.extend(chunk)
                        if len(err_buf) > max_stderr_bytes:
                            _kill_process_group(proc)
                            raise RuntimeError("subprocess stderr exceeded safety limit")

        rem_wait = max(0.05, deadline - time.monotonic())
        try:
            rc = proc.wait(timeout=rem_wait)
        except subprocess.TimeoutExpired:
            _kill_process_group(proc)
            raise subprocess.TimeoutExpired(
                cmd,
                timeout,
                output=out_buf.decode("utf-8", errors="replace"),
                stderr=err_buf.decode("utf-8", errors="replace"),
            )
        return subprocess.CompletedProcess(
            cmd,
            rc,
            stdout=out_buf.decode("utf-8", errors="replace"),
            stderr=err_buf.decode("utf-8", errors="replace"),
        )
    except BaseException:
        if proc.poll() is None:
            _kill_process_group(proc)
        raise
    finally:
        try:
            sel.close()
        except Exception:
            pass
        for stream in (proc.stdin, proc.stdout, proc.stderr):
            try:
                if stream:
                    stream.close()
            except Exception:
                pass


_NAC_SEM = threading.BoundedSemaphore(NAC_MAX_CONCURRENCY)
_NAC_LOCKS_GUARD = threading.Lock()
_NAC_ACCOUNT_LOCKS: dict[str, tuple[threading.Lock, int]] = {}


@contextmanager
def _nac_slot(account_key: str, deadline: float):
    """Serialize NAC helper runs per account_key and cap global NAC concurrency (PoolBusyError on timeout)."""
    with _NAC_LOCKS_GUARD:
        lock, users = _NAC_ACCOUNT_LOCKS.get(account_key, (threading.Lock(), 0))
        _NAC_ACCOUNT_LOCKS[account_key] = (lock, users + 1)
    acct_acquired = False
    sem_acquired = False
    try:
        remaining = deadline - time.monotonic()
        if remaining <= 0 or not lock.acquire(timeout=remaining):
            raise PoolBusyError("NAC account lock wait timed out")
        acct_acquired = True
        remaining = deadline - time.monotonic()
        if remaining <= 0 or not _NAC_SEM.acquire(timeout=remaining):
            raise PoolBusyError("NAC helper pool is saturated")
        sem_acquired = True
        yield
    finally:
        if sem_acquired:
            _NAC_SEM.release()
        if acct_acquired:
            lock.release()
        with _NAC_LOCKS_GUARD:
            _, users = _NAC_ACCOUNT_LOCKS[account_key]
            if users <= 1:
                del _NAC_ACCOUNT_LOCKS[account_key]
            else:
                _NAC_ACCOUNT_LOCKS[account_key] = (lock, users - 1)


def _validate_optional_string_field(body: dict | None, field: str, max_len: int = 512) -> str:
    if not isinstance(body, dict) or body.get(field) is None:
        return ""
    return validate_optional_text(
        body.get(field),
        max_len=max_len,
        exc_factory=lambda: ValueError(f"invalid {field}"),
    )


def resolve_proxy_chain(
    body: dict | None,
    default_proxy: str = "",
    default_upstream_proxy: str = "",
) -> tuple[str, str]:
    """Resolve effective (proxy_url, upstream_proxy_url) and enforce fail-closed require_proxy."""
    require_proxy = bool(isinstance(body, dict) and body.get("require_proxy"))
    direct_egress = bool(isinstance(body, dict) and body.get("direct_egress"))
    raw_proxy = ""
    if isinstance(body, dict) and body.get("proxy_url") is not None:
        val = body.get("proxy_url")
        if not isinstance(val, str):
            raise ValueError("invalid proxy_url")
        raw_proxy = val.strip()
    if not raw_proxy and not direct_egress:
        raw_proxy = str(default_proxy or "").strip()

    raw_upstream = ""
    if isinstance(body, dict) and body.get("upstream_proxy_url") is not None:
        val = body.get("upstream_proxy_url")
        if not isinstance(val, str):
            raise ValueError("invalid upstream_proxy_url")
        raw_upstream = val.strip()
    if not raw_upstream and not direct_egress:
        raw_upstream = str(default_upstream_proxy or "").strip()

    if require_proxy and not raw_proxy and not raw_upstream:
        raise ProxyRequiredError("SIDECAR_PROXY_REQUIRED")
    if raw_proxy:
        parse_proxy_url(raw_proxy)
    if raw_upstream:
        parse_proxy_url(raw_upstream)
    return raw_proxy, raw_upstream


def _is_loopback_proxy_url(proxy_url: str) -> bool:
    parsed = parse_proxy_url(proxy_url)
    if parsed is None:
        return False
    host = parsed[1].lower()
    return host == "localhost" or host == "::1" or host.startswith("127.")


def _proxy_target_addresses(proxy_url: str) -> str:
    """Resolve the configured proxy once so the fenced child can allow only its target IPs."""
    parsed = parse_proxy_url(proxy_url)
    if parsed is None:
        return ""
    _scheme, host, port, _user, _password = parsed
    try:
        infos = socket.getaddrinfo(host, port, type=socket.SOCK_STREAM)
    except OSError:
        return ""
    addresses: list[str] = []
    for family, _socktype, _proto, _canonname, sockaddr in infos:
        if family not in (socket.AF_INET, socket.AF_INET6) or not sockaddr:
            continue
        address = str(sockaddr[0]).split("%", 1)[0]
        if address and address not in addresses:
            addresses.append(address)
    return ",".join(addresses[:32])


def _system_dns_nameserver_addresses(resolv_path: str = "/etc/resolv.conf") -> str:
    """Extract non-loopback resolver IPs from /etc/resolv.conf for port-53-only fence allowlisting."""
    try:
        content = pathlib.Path(resolv_path).read_text(encoding="utf-8", errors="ignore")
    except OSError:
        return ""
    addresses: list[str] = []
    for raw_line in content.splitlines():
        line = raw_line.split("#", 1)[0].split(";", 1)[0].strip()
        if not line:
            continue
        parts = line.split()
        if len(parts) < 2 or parts[0].lower() != "nameserver":
            continue
        candidate = parts[1].split("%", 1)[0].strip()
        try:
            ip = ipaddress.ip_address(candidate)
        except ValueError:
            continue
        if ip.is_loopback or ip.is_unspecified:
            continue
        mapped = getattr(ip, "ipv4_mapped", None)
        if mapped is not None and (mapped.is_loopback or mapped.is_unspecified):
            continue
        normalized = str(ip)
        if normalized not in addresses:
            addresses.append(normalized)
        if len(addresses) >= 16:
            break
    return ",".join(addresses)


_NAC_VALID_MODES = ("pure", "native", "auto")
_NAC_UNAVAILABLE_REASONS = frozenset({
    "nac_asset_not_mounted",
    "nac_binary_hash_mismatch",
    "nac_hardware_required",
    "nac_hardware_enc_unavailable",
    "nac_oabs_code_required",
    "nac_oabs_invalid",
    "nac_oabs_account_mismatch",
    "nac_oabs_shared_disabled",
    "nac_mode_invalid",
    "nac_unavailable",
})
_NAC_SAFE_STDERR_CODES = _NAC_UNAVAILABLE_REASONS | frozenset({
    "nac_stdin_read_failed",
    "nac_stdin_too_large",
    "nac_invalid_request_json",
    "nac_proxy_config_failed",
    "nac_cert_fetch_failed",
    "nac_request_blob_failed",
    "nac_session_init_failed",
    "nac_key_establish_failed",
    "nac_mint_failed",
    "nac_native_open_failed",
    "nac_native_init_failed",
    "nac_native_establish_failed",
    "nac_native_sign_failed",
    "nac_xnu_encrypt_failed",
    "nac_worker_busy",
    "nac_worker_mode_busy",
    "nac_pool_closed",
    "nac_fence_missing",
    "nac_worker_spawn_failed",
    "nac_worker_init_failed",
    "nac_worker_bad_banner",
    "nac_worker_io_failed",
    "nac_helper_failed",
})
_NAC_SAFE_REASON_RE = re.compile(r"^[a-z0-9_]{1,48}$")
_NAC_MAX_SECRET_FILE_BYTES = 2 * 1024 * 1024
_NAC_MAX_STDIN_BYTES = 5 * 1024 * 1024

_PROCESS_OABS_OWNER_LOCK = threading.Lock()
_PROCESS_OABS_OWNERS: dict[str, str] = {}


def _normalize_nac_mode(raw: str | None, *, default: str = "pure") -> str | None:
    val = str(raw or "").strip().lower()
    if not val:
        return default
    if val == "legacy":
        return "native"
    if val in _NAC_VALID_MODES:
        return val
    return None


def _resolve_nac_mode() -> str | None:
    raw = os.environ.get("SIDECAR_NAC_MODE", "").strip()
    if not raw:
        raw = os.environ.get("SIDECAR_NAC_ENGINE", "").strip()
    return _normalize_nac_mode(raw, default="pure")


def _is_exec_file(path_str: str) -> pathlib.Path | None:
    if not path_str:
        return None
    p = pathlib.Path(path_str)
    if p.is_file() and os.access(p, os.X_OK):
        return p
    return None


def _resolve_nac_runtime() -> tuple[str, str, pathlib.Path | None, str | None]:
    """Return (configured_mode, effective_engine, exec_file, unavailable_reason)."""
    mode = _resolve_nac_mode()
    if mode is None:
        return "invalid", "", None, "nac_mode_invalid"

    helper_bin = os.environ.get("SIDECAR_NAC_HELPER_BIN", "").strip()
    nac_bin = os.environ.get("SIDECAR_NAC_BINARY_PATH", "").strip()
    nac_bin_exists = bool(nac_bin) and pathlib.Path(nac_bin).is_file()

    if mode == "pure":
        exec_file = _is_exec_file(helper_bin)
        if exec_file is None:
            return "pure", "pure", None, "nac_asset_not_mounted"
        return "pure", "pure", exec_file, None

    if mode == "native":
        if not nac_bin_exists:
            return "native", "native", None, "nac_asset_not_mounted"
        exec_path = helper_bin if helper_bin else nac_bin
        exec_file = _is_exec_file(exec_path)
        if exec_file is None:
            return "native", "native", None, "nac_asset_not_mounted"
        return "native", "native", exec_file, None

    # mode == "auto": choose native when nac_bin exists, otherwise pure.
    if nac_bin_exists:
        exec_path = helper_bin if helper_bin else nac_bin
        exec_file = _is_exec_file(exec_path)
        if exec_file is None:
            return "auto", "native", None, "nac_asset_not_mounted"
        return "auto", "native", exec_file, None

    exec_file = _is_exec_file(helper_bin)
    if exec_file is None:
        return "auto", "pure", None, "nac_asset_not_mounted"
    return "auto", "pure", exec_file, None


def _read_bounded_text_file(path_str: str, *, max_bytes: int = _NAC_MAX_SECRET_FILE_BYTES) -> str | None:
    try:
        p = pathlib.Path(path_str)
        if not p.is_file():
            return None
        with p.open("rb") as fh:
            raw = fh.read(max_bytes + 1)
        if len(raw) > max_bytes:
            return None
        return raw.decode("utf-8").strip()
    except Exception:
        return None


def _nac_health_status() -> dict[str, object]:
    """Safe NAC readiness metadata for /healthz (never leaks paths, serials, or hardware content)."""
    configured_mode, _engine, exec_file, unavailable_reason = _resolve_nac_runtime()
    ready = unavailable_reason is None and exec_file is not None
    if ready:
        oabs_file = os.environ.get("SIDECAR_NAC_OABS_FILE", "").strip()
        if oabs_file and not _read_bounded_text_file(oabs_file):
            ready = False
        code_file = os.environ.get("SIDECAR_NAC_OABS_CODE_FILE", "").strip()
        if ready and code_file and _read_bounded_text_file(code_file) is None:
            ready = False
    return {
        "nac_mode": configured_mode,
        "nac_ready": bool(ready),
    }


def _load_nac_sensitive_inputs() -> tuple[dict, str | None]:
    """Read OABS / activation code / hardware pool in memory for stdin delivery (never env/argv)."""
    extras: dict = {}

    oabs_file = os.environ.get("SIDECAR_NAC_OABS_FILE", "").strip()
    oabs_export = ""
    if oabs_file:
        loaded = _read_bounded_text_file(oabs_file)
        if loaded is None or not loaded:
            return {}, "nac_oabs_invalid"
        oabs_export = loaded
    else:
        oabs_export = os.environ.get("SIDECAR_NAC_OABS_EXPORT", "").strip()

    code_file = os.environ.get("SIDECAR_NAC_OABS_CODE_FILE", "").strip()
    oabs_code = ""
    if code_file:
        loaded_code = _read_bounded_text_file(code_file, max_bytes=4096)
        if loaded_code is None:
            if oabs_export:
                return {}, "nac_oabs_code_required"
        else:
            oabs_code = loaded_code
    else:
        oabs_code = os.environ.get("SIDECAR_NAC_OABS_CODE", "").strip()

    if oabs_export:
        extras["oabs_export"] = oabs_export
    if oabs_code:
        extras["oabs_code"] = oabs_code

    hw_file = os.environ.get("SIDECAR_NAC_HARDWARE_FILE", "").strip()
    raw_pool = ""
    if hw_file:
        loaded_pool = _read_bounded_text_file(hw_file)
        if loaded_pool:
            raw_pool = loaded_pool
    else:
        raw_pool = os.environ.get("SIDECAR_NAC_HARDWARE_JSON", "").strip()

    if raw_pool:
        try:
            parsed = json.loads(raw_pool)
        except Exception:
            parsed = None
        pool_items: list[dict] = []
        if isinstance(parsed, list):
            pool_items = [item for item in parsed if isinstance(item, dict)]
        elif isinstance(parsed, dict):
            pool_items = [parsed]
        if pool_items:
            extras["hardware_pool"] = pool_items

    return extras, None


def _sanitize_nac_stderr(raw: str) -> str:
    """Strictly extract a whitelisted NAC reason/error code from stderr/error strings."""
    cleaned = " ".join(str(raw or "").strip().split())
    if not cleaned:
        return "nac_helper_failed"
    if cleaned in _NAC_SAFE_STDERR_CODES:
        return cleaned
    for token in cleaned.replace(":", " ").replace(",", " ").split():
        if token in _NAC_SAFE_STDERR_CODES:
            return token
    return "nac_helper_failed"


def _extract_nac_unavailable_reason(stdout: str, stderr: str) -> tuple[str | None, str]:
    """Detect structured unavailable reason codes from stdout JSON or whitelisted stderr tokens."""
    lines = [ln.strip() for ln in (stdout or "").splitlines() if ln.strip()]
    if lines:
        try:
            parsed = json.loads(lines[-1])
        except Exception:
            parsed = None
        if isinstance(parsed, dict) and parsed.get("available") is False:
            reason = str(parsed.get("reason") or "").strip()
            engine = str(parsed.get("engine") or "").strip().lower()
            if engine not in ("pure", "native"):
                engine = ""
            if reason in _NAC_UNAVAILABLE_REASONS:
                return reason, engine

    for token in " ".join((stderr or "").strip().split()).replace(":", " ").replace(",", " ").split():
        if token in _NAC_UNAVAILABLE_REASONS:
            return token, ""
    return None, ""


def _nac_worker_pool_enabled() -> bool:
    raw = os.environ.get("SIDECAR_NAC_WORKER_POOL", "1").strip().lower()
    return raw not in ("0", "false", "no", "off")


class NACSignerWorker:
    """Thread-safe persistent NDJSON subprocess client for a single `nac-signer --worker` process."""

    def __init__(
        self,
        *,
        max_concurrent_per_worker: int | None = None,
        popen_factory=None,
        fence_path: str | None = None,
    ) -> None:
        raw_conc = NAC_MAX_CONCURRENCY if max_concurrent_per_worker is None else int(max_concurrent_per_worker)
        self.max_concurrent_per_worker = max(1, min(32, raw_conc))
        self._popen_factory = popen_factory or subprocess.Popen
        self.fence_path = fence_path
        self._lock = threading.Lock()
        self._pending: dict[int, Future] = {}
        self._proc: subprocess.Popen | None = None
        self._proc_mode_key: tuple | None = None
        self._next_id = 1

    def alive(self) -> bool:
        proc = self._proc
        return proc is not None and proc.poll() is None

    def _detach_proc_locked(self, target_proc: subprocess.Popen | None = None) -> subprocess.Popen | None:
        proc = self._proc
        if proc is None:
            return None
        if target_proc is not None and proc is not target_proc:
            return None
        self._proc = None
        self._proc_mode_key = None
        for pending in self._pending.values():
            if not pending.done():
                pending.set_exception(RuntimeError("nac_worker_io_failed"))
        self._pending.clear()
        return proc

    def _ensure_started_locked(
        self,
        *,
        exec_path: str,
        worker_key: tuple,
        env: dict[str, str],
        deadline: float,
        require_fence: bool = False,
    ) -> tuple[subprocess.Popen | None, subprocess.Popen | None]:
        detached_old: subprocess.Popen | None = None
        if self._proc is not None and self._proc.poll() is None:
            if self._proc_mode_key == worker_key:
                return self._proc, None
            if not self._pending:
                detached_old = self._detach_proc_locked()
            else:
                raise PoolBusyError("nac_worker_mode_busy")
        else:
            detached_old = self._detach_proc_locked()

        if deadline - time.monotonic() <= 0:
            return None, detached_old

        effective_fence = self.fence_path if self.fence_path is not None else FENCE_PATH
        if require_fence and (not effective_fence or not os.path.isfile(effective_fence)):
            if detached_old is not None:
                threading.Thread(target=terminate_and_wait_proc, args=(detached_old,), daemon=True).start()
            raise RuntimeError("nac_fence_missing")

        spawn_env = dict(env)
        if spawn_env.get("LD_PRELOAD") and self.fence_path is not None:
            spawn_env["LD_PRELOAD"] = self.fence_path
        if spawn_env.get("LD_PRELOAD") and not os.path.isfile(spawn_env["LD_PRELOAD"]):
            if require_fence:
                if detached_old is not None:
                    threading.Thread(target=terminate_and_wait_proc, args=(detached_old,), daemon=True).start()
                raise RuntimeError("nac_fence_missing")
            spawn_env.pop("LD_PRELOAD", None)
            spawn_env.pop("SIDECAR_FENCE_BLOCK_NON_LOOPBACK", None)
            spawn_env.pop("SIDECAR_FENCE_ALLOW_ADDRS", None)

        try:
            proc = self._popen_factory(
                [exec_path, "--worker"],
                stdin=subprocess.PIPE,
                stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL,
                env=spawn_env,
                close_fds=True,
            )
        except OSError as exc:
            if detached_old is not None:
                threading.Thread(target=terminate_and_wait_proc, args=(detached_old,), daemon=True).start()
            raise RuntimeError("nac_worker_spawn_failed") from exc

        self._proc = proc
        self._proc_mode_key = worker_key
        init_deadline = min(deadline, time.monotonic() + NAC_INIT_TIMEOUT_SECONDS)
        init_timeout = max(0.05, init_deadline - time.monotonic())
        try:
            line = readline_fd_with_timeout(
                proc.stdout,
                init_timeout,
                deadline=init_deadline,
                max_bytes=NAC_WORKER_MAX_LINE_BYTES,
                strip_newline=True,
                decode_errors="strict",
                timeout_exc_factory=lambda: TimeoutError(f"NAC worker startup timed out after {init_timeout:.1f}s"),
                oversize_exc_factory=lambda: RuntimeError("nac_worker_bad_banner"),
                eof_exc_factory=lambda: RuntimeError("nac_worker_init_failed"),
            )
            banner = json.loads(line)
            if not isinstance(banner, dict) or banner.get("ready") is not True:
                raise RuntimeError("nac_worker_bad_banner")
            os.set_blocking(proc.stdin.fileno(), False)
            threading.Thread(target=self._read_replies, args=(proc,), daemon=True).start()
        except TimeoutError as exc:
            failed = self._detach_proc_locked(proc)
            if failed is not None:
                threading.Thread(target=terminate_and_wait_proc, args=(failed,), daemon=True).start()
            if detached_old is not None:
                threading.Thread(target=terminate_and_wait_proc, args=(detached_old,), daemon=True).start()
            raise WorkerTimeoutError("NAC helper timed out") from exc
        except Exception as exc:
            failed = self._detach_proc_locked(proc)
            if failed is not None:
                threading.Thread(target=terminate_and_wait_proc, args=(failed,), daemon=True).start()
            if detached_old is not None:
                threading.Thread(target=terminate_and_wait_proc, args=(detached_old,), daemon=True).start()
            if isinstance(exc, RuntimeError) and str(exc) in _NAC_SAFE_STDERR_CODES:
                raise
            raise RuntimeError("nac_worker_init_failed") from exc
        return proc, detached_old

    def _read_replies(self, proc: subprocess.Popen) -> None:
        detached: subprocess.Popen | None = None
        try:
            while True:
                line = proc.stdout.readline(NAC_WORKER_MAX_LINE_BYTES + 1)
                if not line.endswith(b"\n"):
                    break
                reply = json.loads(line)
                if not isinstance(reply, dict):
                    break
                req_id = reply.get("id")
                with self._lock:
                    if self._proc is not proc:
                        return
                    if type(req_id) is not int:
                        break
                    fut = self._pending.pop(req_id, None)
                    if fut is None:
                        continue
                    if not fut.done():
                        fut.set_result(reply)
        except (OSError, AttributeError, ValueError, RecursionError):
            pass
        finally:
            with self._lock:
                detached = self._detach_proc_locked(proc)
            if detached is not None:
                terminate_and_wait_proc(detached)

    def call(
        self,
        req_payload: dict,
        *,
        exec_path: str,
        worker_key: tuple,
        env: dict[str, str],
        deadline: float,
        require_fence: bool = False,
    ) -> dict:
        if not self._lock.acquire(timeout=max(0.0, deadline - time.monotonic())):
            raise WorkerTimeoutError("NAC helper timed out")
        detached_old: subprocess.Popen | None = None
        detached_to_reap: subprocess.Popen | None = None
        try:
            proc, detached_old = self._ensure_started_locked(
                exec_path=exec_path,
                worker_key=worker_key,
                env=env,
                deadline=deadline,
                require_fence=require_fence,
            )
            if proc is None:
                raise WorkerTimeoutError("NAC helper timed out")
            remaining_sec = deadline - time.monotonic()
            if remaining_sec <= 0:
                raise WorkerTimeoutError("NAC helper timed out")
            req_id = self._next_id
            self._next_id += 1
            rpc_body = dict(req_payload)
            rpc_body["id"] = req_id
            rpc_body["timeout_ms"] = max(100, min(60000, int(remaining_sec * 1000)))
            rpc_req = json.dumps(rpc_body, separators=(",", ":")).encode("utf-8") + b"\n"
            if len(rpc_req) > _NAC_MAX_STDIN_BYTES:
                return {"available": False, "reason": "nac_oabs_invalid"}
            pending = self._pending[req_id] = Future()
            try:
                write_all_fd_with_deadline(
                    proc.stdin.fileno(),
                    rpc_req,
                    deadline=deadline,
                    timeout_exc_factory=lambda: WorkerTimeoutError("NAC helper timed out"),
                    closed_msg="nac_worker_io_failed",
                )
            except WorkerTimeoutError:
                detached_to_reap = self._detach_proc_locked(proc)
                raise
            except OSError as exc:
                detached_to_reap = self._detach_proc_locked(proc)
                raise RuntimeError("nac_worker_io_failed") from exc
        finally:
            self._lock.release()
            if detached_old is not None:
                terminate_and_wait_proc(detached_old)
            if detached_to_reap is not None:
                terminate_and_wait_proc(detached_to_reap)

        try:
            resp = pending.result(timeout=max(0.0, deadline - time.monotonic()))
        except FutureTimeout as exc:
            kill_proc: subprocess.Popen | None = None
            with self._lock:
                self._pending.pop(req_id, None)
                if self._proc is proc and (not self._pending or proc.poll() is not None):
                    kill_proc = self._detach_proc_locked(proc)
            if kill_proc is not None:
                terminate_and_wait_proc(kill_proc)
            raise WorkerTimeoutError("NAC helper timed out") from exc

        if not isinstance(resp, dict):
            raise RuntimeError("NAC helper returned malformed JSON")
        if not resp.get("ok"):
            err_code = _sanitize_nac_stderr(str(resp.get("error") or ""))
            if err_code in _NAC_UNAVAILABLE_REASONS:
                return {"available": False, "reason": err_code}
            if err_code in ("nac_worker_busy", "nac_pool_closed"):
                raise PoolBusyError(err_code)
            raise RuntimeError(f"NAC helper failed: {err_code}")
        return resp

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
        terminate_and_wait_proc(proc)


class _NACWorkerSlot:
    __slots__ = ("worker", "busy", "reserved_mode")

    def __init__(self, worker: NACSignerWorker) -> None:
        self.worker = worker
        self.busy = 0
        self.reserved_mode: tuple | None = None


class NACSignerPool:
    """Bounded pool of persistent `nac-signer --worker` processes with strict fence/mode isolation."""

    def __init__(
        self,
        *,
        max_workers: int | None = None,
        max_concurrent_per_worker: int | None = None,
        popen_factory=None,
        fence_path: str | None = None,
    ) -> None:
        raw_workers = DEFAULT_NAC_MAX_WORKERS if max_workers is None else int(max_workers)
        self.max_workers = max(1, min(8, raw_workers))
        raw_conc = NAC_MAX_CONCURRENCY if max_concurrent_per_worker is None else int(max_concurrent_per_worker)
        self.max_concurrent_per_worker = max(1, min(32, raw_conc))
        self._guard = threading.Lock()
        self._cond = threading.Condition(self._guard)
        self._closed = False
        self._slots: list[_NACWorkerSlot] = [
            _NACWorkerSlot(
                NACSignerWorker(
                    max_concurrent_per_worker=self.max_concurrent_per_worker,
                    popen_factory=popen_factory,
                    fence_path=fence_path,
                )
            )
            for _ in range(self.max_workers)
        ]

    def _pick_slot_locked(self, worker_key: tuple) -> _NACWorkerSlot | None:
        def eligible(slot: _NACWorkerSlot) -> bool:
            if slot.busy >= self.max_concurrent_per_worker:
                return False
            if slot.busy > 0 and slot.reserved_mode is not None and slot.reserved_mode != worker_key:
                return False
            if slot.busy > 0 and slot.worker.alive() and slot.worker._proc_mode_key != worker_key:
                return False
            return True

        def priority(slot: _NACWorkerSlot):
            alive = slot.worker.alive()
            if slot.busy > 0 and slot.reserved_mode is not None:
                mode_match = slot.reserved_mode == worker_key
            else:
                mode_match = alive and (slot.worker._proc_mode_key == worker_key)
            # Prefer live same-mode slots (least busy first), then unstarted cold slots over evicting another live mode.
            return (not mode_match, slot.busy, (not alive) if mode_match else alive)

        return min(
            (s for s in self._slots if eligible(s)),
            key=priority,
            default=None,
        )

    def execute(
        self,
        req_payload: dict,
        *,
        exec_path: str,
        worker_key: tuple,
        env: dict[str, str],
        deadline: float,
        require_fence: bool = False,
    ) -> dict:
        queue_deadline = min(deadline, time.monotonic() + QUEUE_TIMEOUT_SECONDS)
        chosen_slot: _NACWorkerSlot | None = None
        with self._cond:
            while True:
                if self._closed:
                    raise PoolBusyError("nac_pool_closed")
                chosen_slot = self._pick_slot_locked(worker_key)
                if chosen_slot is not None:
                    if chosen_slot.busy == 0:
                        chosen_slot.reserved_mode = worker_key
                    chosen_slot.busy += 1
                    break
                now_loop = time.monotonic()
                if deadline - now_loop <= 0:
                    raise WorkerTimeoutError("NAC helper timed out")
                rem_queue = queue_deadline - now_loop
                if rem_queue <= 0:
                    raise PoolBusyError("nac_worker_busy")
                self._cond.wait(timeout=rem_queue)

        try:
            return chosen_slot.worker.call(
                req_payload,
                exec_path=exec_path,
                worker_key=worker_key,
                env=env,
                deadline=deadline,
                require_fence=require_fence,
            )
        finally:
            with self._cond:
                chosen_slot.busy -= 1
                if chosen_slot.busy == 0:
                    chosen_slot.reserved_mode = None
                self._cond.notify_all()

    def diagnostics(self) -> dict[str, int]:
        with self._guard:
            return {
                "nac_workers_max": self.max_workers,
                "nac_workers_alive": sum(1 for s in self._slots if s.worker.alive()),
                "nac_workers_busy": sum(1 for s in self._slots if s.busy),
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
        finally:
            with self._cond:
                for s in self._slots:
                    s.busy = 0
                    s.reserved_mode = None
                self._cond.notify_all()


NAC_WORKER_POOL = NACSignerPool()


def _acquire_bridge_with_reclaim(
    pool: SocksBridgePool,
    raw_proxy: str,
    *,
    upstream_proxy_url: str | None = None,
    allow_5223: bool = False,
    force_bridge: bool = True,
    reclaim_bridge_capacity: Callable[[], int] | None = None,
    max_reclaim_rounds: int = 64,
) -> SocksBridgeLease | None:
    """Acquire a bridge lease, evicting idle ADI workers on saturation before retrying."""
    rounds = 0
    while True:
        try:
            return pool.acquire(
                raw_proxy,
                upstream_proxy_url=upstream_proxy_url,
                allow_5223=allow_5223,
                force_bridge=force_bridge,
            )
        except StoreBusyError:
            if reclaim_bridge_capacity is None or rounds >= max_reclaim_rounds:
                raise
            evicted = reclaim_bridge_capacity()
            if evicted <= 0:
                raise
            rounds += 1


def generate_account_nac(
    account_key: str,
    body: dict | None = None,
    *,
    timeout: float | None = None,
    bridge_pool: SocksBridgePool | None = None,
    nac_pool: NACSignerPool | None = None,
    reclaim_bridge_capacity: Callable[[], int] | None = None,
) -> dict:
    """Optional NAC attestation hook supporting pure Go and native IMDAppleServices modes."""
    if not ACCOUNT_KEY_RE.match(account_key):
        raise ValueError("invalid account_key")
    raw_proxy, raw_upstream = resolve_proxy_chain(
        body,
        default_proxy=EGRESS_PROXY,
        default_upstream_proxy=UPSTREAM_PROXY,
    )
    user_agent = _validate_optional_string_field(body, "user_agent", max_len=512)
    os_version = _validate_optional_string_field(body, "os_version", max_len=64)
    if isinstance(body, dict) and isinstance(body.get("hardware_profile"), dict):
        hp = body["hardware_profile"]
        if not user_agent and isinstance(hp.get("helper_user_agent"), str):
            user_agent = _validate_optional_string_field(hp, "helper_user_agent", max_len=512)
        if not os_version and isinstance(hp.get("os_version"), str):
            os_version = _validate_optional_string_field(hp, "os_version", max_len=64)

    _configured_mode, effective_engine, exec_file, unavailable_reason = _resolve_nac_runtime()
    if unavailable_reason is not None or exec_file is None:
        resp_unavail: dict = {"available": False, "reason": unavailable_reason or "nac_asset_not_mounted"}
        if effective_engine:
            resp_unavail["engine"] = effective_engine
        return resp_unavail

    sensitive_inputs, input_err = _load_nac_sensitive_inputs()
    if input_err is not None:
        return {"available": False, "reason": input_err, "engine": effective_engine}

    nac_bin = os.environ.get("SIDECAR_NAC_BINARY_PATH", "").strip() if effective_engine == "native" else ""
    use_worker_pool = (
        nac_pool is not None
        or (_nac_worker_pool_enabled() and subprocess.run is _REAL_SUBPROCESS_RUN)
    )

    run_timeout = NAC_TIMEOUT_SECONDS if timeout is None else max(1.0, min(NAC_TIMEOUT_SECONDS, timeout))
    wait_start = time.monotonic()
    slot_deadline = wait_start + min(QUEUE_TIMEOUT_SECONDS, run_timeout)
    bridge_lease: SocksBridgeLease | None = None
    with _nac_slot(account_key, slot_deadline):
        process_oabs_export = str(sensitive_inputs.get("oabs_export") or "").strip()
        oabs_digest = ""
        oabs_blocked_reason = ""
        oabs_reserved_by_me = False
        allowed_oabs_accounts_raw = os.environ.get("SIDECAR_NAC_OABS_ACCOUNT_KEY", "").strip()
        allowed_oabs_accounts = {
            item.strip() for item in allowed_oabs_accounts_raw.split(",") if item.strip()
        }
        allow_shared_hw_val = os.environ.get("NAC_ALLOW_SHARED_HARDWARE_FALLBACK", "").strip()
        allow_shared_hw = allow_shared_hw_val == "1"
        if process_oabs_export:
            oabs_digest = hashlib.sha256(process_oabs_export.encode("utf-8")).hexdigest()
            if allowed_oabs_accounts:
                if account_key not in allowed_oabs_accounts:
                    sensitive_inputs.pop("oabs_export", None)
                    sensitive_inputs.pop("oabs_code", None)
                    oabs_blocked_reason = "nac_oabs_account_mismatch"
            elif not allow_shared_hw:
                with _PROCESS_OABS_OWNER_LOCK:
                    existing_owner = _PROCESS_OABS_OWNERS.get(oabs_digest)
                    if existing_owner is None:
                        _PROCESS_OABS_OWNERS[oabs_digest] = account_key
                        oabs_reserved_by_me = True
                    elif existing_owner != account_key:
                        sensitive_inputs.pop("oabs_export", None)
                        sensitive_inputs.pop("oabs_code", None)
                        oabs_blocked_reason = "nac_oabs_shared_disabled"

        def _release_oabs_reservation() -> None:
            nonlocal oabs_reserved_by_me
            if not oabs_reserved_by_me or not oabs_digest:
                return
            with _PROCESS_OABS_OWNER_LOCK:
                if _PROCESS_OABS_OWNERS.get(oabs_digest) == account_key:
                    _PROCESS_OABS_OWNERS.pop(oabs_digest, None)
            oabs_reserved_by_me = False

        try:
            resp: dict | None = None
            try:
                if raw_proxy or raw_upstream:
                    pool = bridge_pool or DEFAULT_SOCKS_BRIDGE_POOL
                    try:
                        bridge_lease = _acquire_bridge_with_reclaim(
                            pool,
                            raw_proxy,
                            upstream_proxy_url=raw_upstream or None,
                            force_bridge=True,
                            reclaim_bridge_capacity=reclaim_bridge_capacity,
                        )
                    except StoreBusyError as exc:
                        raise PoolBusyError(str(exc)) from exc
                effective_proxy = bridge_lease.proxy_url if bridge_lease is not None else ""
                if (
                    not use_worker_pool
                    and effective_proxy
                    and not _is_loopback_proxy_url(effective_proxy)
                    and not _proxy_target_addresses(effective_proxy)
                ):
                    if bridge_lease is not None:
                        bridge_lease.release()
                        bridge_lease = None
                    pool = bridge_pool or DEFAULT_SOCKS_BRIDGE_POOL
                    try:
                        bridge_lease = _acquire_bridge_with_reclaim(
                            pool,
                            raw_proxy,
                            upstream_proxy_url=raw_upstream or None,
                            force_bridge=True,
                            reclaim_bridge_capacity=reclaim_bridge_capacity,
                        )
                    except StoreBusyError as exc:
                        raise PoolBusyError(str(exc)) from exc
                    effective_proxy = bridge_lease.proxy_url if bridge_lease is not None else ""

                use_fence = bool(effective_proxy)
                require_fence = bool(isinstance(body, dict) and body.get("require_proxy"))
                env = build_worker_env(
                    with_fence=use_fence,
                    proxy_url="" if use_worker_pool else effective_proxy,
                    block_non_loopback=use_fence,
                )
                env["XDG_CACHE_HOME"] = os.environ.get("XDG_CACHE_HOME", "/app/sap-cache")
                env["SIDECAR_NAC_MODE"] = effective_engine
                xnu_lib = ""
                if effective_engine == "native":
                    if nac_bin:
                        env["NAC_BINARY_PATH"] = nac_bin
                    xnu_lib = os.environ.get("SIDECAR_NAC_XNU_LIB_PATH", "").strip()
                    if xnu_lib:
                        env["SIDECAR_NAC_XNU_LIB_PATH"] = xnu_lib
                else:
                    env.pop("SIDECAR_NAC_XNU_LIB_PATH", None)
                if allow_shared_hw_val:
                    env["NAC_ALLOW_SHARED_HARDWARE_FALLBACK"] = allow_shared_hw_val

                req_payload: dict = {
                    "account_key": account_key,
                    "nac_mode": effective_engine,
                    "binary_path": nac_bin,
                }
                if effective_proxy:
                    req_payload["proxy_url"] = effective_proxy
                    req_payload["proxy_cache_key"] = hashlib.sha256(
                        f"{raw_upstream}\x00{raw_proxy}".encode("utf-8")
                    ).hexdigest()[:32]
                if user_agent:
                    req_payload["user_agent"] = user_agent
                if os_version:
                    req_payload["os_version"] = os_version
                if sensitive_inputs:
                    req_payload.update(sensitive_inputs)
                if isinstance(body, dict):
                    if body.get("challenge_b64"):
                        req_payload["challenge_b64"] = str(body["challenge_b64"])
                    if isinstance(body.get("hardware"), dict):
                        req_payload["hardware"] = body["hardware"]

                payload_json = json.dumps(req_payload, separators=(",", ":"))
                if len(payload_json.encode("utf-8")) > _NAC_MAX_STDIN_BYTES:
                    return {
                        "available": False,
                        "reason": "nac_oabs_invalid",
                        "engine": effective_engine,
                    }

                run_timeout = max(1.0, run_timeout - (time.monotonic() - wait_start))
                if use_worker_pool:
                    active_pool = nac_pool or NAC_WORKER_POOL
                    env["SIDECAR_NAC_MAX_CONCURRENCY"] = str(active_pool.max_concurrent_per_worker)
                    worker_key = (
                        str(exec_file),
                        use_fence,
                        require_fence,
                        effective_engine,
                        nac_bin,
                        xnu_lib,
                        allow_shared_hw_val,
                    )
                    resp = active_pool.execute(
                        req_payload,
                        exec_path=str(exec_file),
                        worker_key=worker_key,
                        env=env,
                        deadline=time.monotonic() + run_timeout,
                        require_fence=require_fence,
                    )
                else:
                    env["NAC_ACCOUNT_KEY"] = account_key
                    try:
                        proc = _run_bounded_subprocess(
                            [str(exec_file)],
                            input_text=payload_json,
                            env=env,
                            timeout=run_timeout,
                        )
                    except subprocess.TimeoutExpired as exc:
                        raise WorkerTimeoutError("NAC helper timed out") from exc
                    if proc.returncode != 0:
                        unavail_code, parsed_engine = _extract_nac_unavailable_reason(
                            proc.stdout or "", proc.stderr or ""
                        )
                        if unavail_code is not None:
                            if unavail_code == "nac_hardware_enc_unavailable" and oabs_blocked_reason:
                                unavail_code = oabs_blocked_reason
                            return {
                                "available": False,
                                "reason": unavail_code,
                                "engine": parsed_engine or effective_engine,
                            }
                        err_tail = _sanitize_nac_stderr(proc.stderr or "")
                        raise RuntimeError(f"NAC helper exited with status {proc.returncode}: {err_tail}")

                    lines = [ln.strip() for ln in (proc.stdout or "").splitlines() if ln.strip()]
                    if not lines:
                        raise RuntimeError("NAC helper returned empty output")
                    resp = json.loads(lines[-1])
            finally:
                if bridge_lease is not None:
                    bridge_lease.release()

            if not isinstance(resp, dict):
                raise RuntimeError("NAC helper returned malformed JSON")
            resp_engine = str(resp.get("engine") or "").strip().lower()
            if resp_engine not in ("pure", "native"):
                resp_engine = effective_engine
            if resp.get("available") is False:
                raw_reason = str(resp.get("reason") or "nac_unavailable").strip()
                if raw_reason == "nac_hardware_enc_unavailable" and oabs_blocked_reason:
                    raw_reason = oabs_blocked_reason
                if raw_reason not in _NAC_UNAVAILABLE_REASONS and not _NAC_SAFE_REASON_RE.match(raw_reason):
                    raw_reason = "nac_unavailable"
                return {
                    "available": False,
                    "reason": raw_reason,
                    "engine": resp_engine,
                }

            validation_b64 = str(resp.get("validation_b64") or "").strip()
            if not validation_b64:
                raise RuntimeError("NAC helper missing validation_b64")
            try:
                decoded = base64.b64decode(validation_b64, validate=True)
            except Exception as exc:
                raise RuntimeError("NAC helper returned invalid validation_b64") from exc
            if not decoded:
                raise RuntimeError("NAC helper returned empty validation payload")
            hw_source = str(resp.get("hardware_source") or "").strip()
            if (
                hw_source == "oabs_export"
                and oabs_digest
                and not oabs_blocked_reason
                and not allowed_oabs_accounts
                and not allow_shared_hw
            ):
                with _PROCESS_OABS_OWNER_LOCK:
                    existing_owner = _PROCESS_OABS_OWNERS.get(oabs_digest)
                    if existing_owner is None or existing_owner == account_key:
                        _PROCESS_OABS_OWNERS[oabs_digest] = account_key
                        oabs_reserved_by_me = False
                    else:
                        return {
                            "available": False,
                            "reason": "nac_oabs_shared_disabled",
                            "engine": resp_engine or effective_engine,
                        }
            out: dict = {
                "available": True,
                "validation_b64": validation_b64,
                "engine": resp_engine,
            }
            if hw_source:
                out["hardware_source"] = hw_source
            for meta_key in ("product_name", "board_id", "os_build", "serial_number", "platform_uuid"):
                meta_val = str(resp.get(meta_key) or "").strip()
                if meta_val:
                    out[meta_key] = meta_val
            return out
        finally:
            _release_oabs_reservation()


def build_worker_env(
    with_fence: bool,
    proxy_url: str | None = None,
    *,
    block_non_loopback: bool = False,
    tunnel_5223_port: int = 0,
    tunnel_5223_v6_port: int = 0,
    tunnel_5223_auth: str = "",
) -> dict[str, str]:
    """Build a strict allowlist environment for worker subprocesses (never leaks SIDECAR_TOKEN or sensitive NAC secrets)."""
    env = {
        "PATH": os.environ.get("PATH", "/usr/local/bin:/usr/bin:/bin"),
        "LANG": os.environ.get("LANG", "C.UTF-8"),
        "LC_ALL": os.environ.get("LC_ALL", "C.UTF-8"),
        "PYTHONUNBUFFERED": "1",
        "HOME": "/tmp",
    }
    for passthrough_key in (
        "SIDECAR_LIBRARY_SHA256",
        "SIDECAR_UNICORN_LIBRARY_PATH",
        "SIDECAR_UNICORN_LIBRARY_SHA256",
        "SIDECAR_NAC_XNU_LIB_PATH",
        "SIDECAR_NAC_XNU_LIB_SHA256",
        "NAC_ALLOW_SHARED_HARDWARE_FALLBACK",
    ):
        val = os.environ.get(passthrough_key, "").strip()
        if val:
            env[passthrough_key] = val
    raw_nac_mode = os.environ.get("SIDECAR_NAC_MODE", "").strip() or os.environ.get("SIDECAR_NAC_ENGINE", "").strip()
    if raw_nac_mode:
        norm_nac_mode = _normalize_nac_mode(raw_nac_mode, default="")
        if norm_nac_mode:
            env["SIDECAR_NAC_MODE"] = norm_nac_mode
    proxy_url = EGRESS_PROXY if proxy_url is None else proxy_url
    parse_proxy_url(proxy_url)
    if with_fence:
        env["LD_PRELOAD"] = FENCE_PATH
        v4_tunnel = int(tunnel_5223_port or 0)
        v6_tunnel = int(tunnel_5223_v6_port or 0)
        if 1 <= v4_tunnel <= 65535:
            env["SIDECAR_FENCE_TUNNEL_5223_PORT"] = str(v4_tunnel)
        if 1 <= v6_tunnel <= 65535:
            env["SIDECAR_FENCE_TUNNEL_5223_V6_PORT"] = str(v6_tunnel)
        if tunnel_5223_auth and (1 <= v4_tunnel <= 65535 or 1 <= v6_tunnel <= 65535):
            env["SIDECAR_FENCE_TUNNEL_5223_AUTH"] = tunnel_5223_auth
        if block_non_loopback or os.environ.get("SIDECAR_FENCE_BLOCK_NON_LOOPBACK", "").strip() == "1":
            env["SIDECAR_FENCE_BLOCK_NON_LOOPBACK"] = "1"
            allowed_proxy_addresses = _proxy_target_addresses(proxy_url)
            if allowed_proxy_addresses:
                env["SIDECAR_FENCE_ALLOW_ADDRS"] = allowed_proxy_addresses
            allowed_dns_addresses = _system_dns_nameserver_addresses()
            if allowed_dns_addresses:
                env["SIDECAR_FENCE_ALLOW_DNS_ADDRS"] = allowed_dns_addresses
    if proxy_url:
        env["HTTP_PROXY"] = proxy_url
        env["HTTPS_PROXY"] = proxy_url
        env["ALL_PROXY"] = proxy_url
        env["NO_PROXY"] = "127.0.0.1,localhost"
    return env


def _readline_with_timeout(
    stream,
    timeout: float,
    *,
    deadline: float | None = None,
    rx_buf: bytearray | None = None,
) -> str:
    """Read one newline-terminated line using 4KB buffered os.read chunks and monotonic deadline."""
    return readline_fd_with_timeout(
        stream,
        timeout,
        deadline=deadline,
        rx_buf=rx_buf,
        max_bytes=MAX_WORKER_LINE_BYTES,
        strip_newline=False,
        decode_errors="replace",
        eof_returns_partial=True,
        oversize_exc_factory=lambda: RuntimeError("worker response exceeded 256KiB line limit"),
    )


def _wait_proc_exit(proc: subprocess.Popen, graceful_timeout: float = 0.0) -> None:
    wait_process_exit(proc, graceful_timeout=graceful_timeout)


def _process_rss_bytes(pid: int) -> int:
    try:
        statm = pathlib.Path(f"/proc/{pid}/statm").read_text(encoding="ascii").split()
        if len(statm) >= 2:
            return int(statm[1]) * os.sysconf("SC_PAGE_SIZE")
    except Exception:
        pass
    return 0


class WorkerTimeoutError(RuntimeError):
    pass


class PoolBusyError(RuntimeError):
    pass


class ADIOperationError(RuntimeError):
    """Worker answered normally with {"ok": false}; the worker process itself is still healthy."""


class NativeProxyUnsupportedError(ValueError):
    pass


class ProxyRequiredError(ValueError):
    pass


def normalize_device_request(body: dict) -> dict:
    if not isinstance(body, dict):
        raise ValueError("invalid request body")
    proxy_url, upstream_proxy_url = resolve_proxy_chain(
        body,
        default_proxy=EGRESS_PROXY,
        default_upstream_proxy=UPSTREAM_PROXY,
    )
    user_agent = _validate_optional_string_field(body, "user_agent", max_len=512)
    os_version = _validate_optional_string_field(body, "os_version", max_len=64)
    if "force_renew" in body:
        raw_force_renew = body["force_renew"]
        if not isinstance(raw_force_renew, bool):
            raise ValueError("invalid force_renew")
        force_renew = raw_force_renew
    else:
        force_renew = False
    identity_version = body.get("identity_version", 0)
    device_hardware_uuids("00000000-0000-0000-0000-000000000000", identity_version)
    result = dict(
        body,
        proxy_url=proxy_url,
        upstream_proxy_url=upstream_proxy_url,
        user_agent=user_agent,
        os_version=os_version,
        identity_version=identity_version,
        force_renew=force_renew,
    )
    if body.get("hardware_profile") is not None or user_agent or os_version:
        merged_hp = merge_hardware_profile_overrides(
            body.get("hardware_profile"),
            os_version=os_version or None,
            user_agent=user_agent or None,
        )
        if merged_hp is not None:
            result["hardware_profile"] = merged_hp
    return result


class ADIWorkerProcess:
    supports_deadline = True

    def __init__(
        self,
        profile_dir: pathlib.Path,
        init_payload: dict,
        worker_script: pathlib.Path | None = None,
        *,
        bridge_pool: SocksBridgePool | None = None,
        deadline: float | None = None,
        reclaim_bridge_capacity: Callable[[], int] | None = None,
    ):
        raw_proxy = str(init_payload.get("proxy_url") or "").strip()
        raw_upstream = str(init_payload.get("upstream_proxy_url") or "").strip()
        if init_payload.get("require_proxy") and not raw_proxy and not raw_upstream:
            raise ProxyRequiredError("proxy_required")
        user_agent = str(init_payload.get("user_agent") or "").strip()
        os_version = str(init_payload.get("os_version") or "").strip()
        pool = bridge_pool or DEFAULT_SOCKS_BRIDGE_POOL
        self._bridge_lease: SocksBridgeLease | None = (
            _acquire_bridge_with_reclaim(
                pool,
                raw_proxy,
                upstream_proxy_url=raw_upstream or None,
                force_bridge=True,
                reclaim_bridge_capacity=reclaim_bridge_capacity,
            )
            if (raw_proxy or raw_upstream)
            else None
        )
        effective_proxy = self._bridge_lease.proxy_url if self._bridge_lease is not None else ""
        # Enforce non-loopback egress blocking whenever ANY proxy (single-hop or bridged) is configured.
        block_non_loopback = bool(effective_proxy)
        self._close_lock = threading.Lock()
        self._closed = False

        try:
            env = build_worker_env(
                with_fence=True,
                proxy_url=effective_proxy,
                block_non_loopback=block_non_loopback,
            )
            self.profile_dir = profile_dir
            self.binding_key = (
                init_payload["identifier_b64"],
                init_payload["serial"],
                init_payload["mac_address_b64"],
                init_payload["push_token_b64"],
                hardware_profile_binding_tuple(init_payload.get("hardware_profile")),
                init_payload.get("identity_version", 0),
                raw_proxy,
                raw_upstream,
                user_agent,
                os_version,
            )
            self.seq = 0
            self.last_used = time.monotonic()
            self.busy = False
            self._rx_buf = bytearray()
            script = worker_script or (APP_DIR / "worker_adi.py")
            self.proc = subprocess.Popen(
                [sys.executable, str(script)],
                stdin=subprocess.PIPE,
                stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL,
                bufsize=0,
                env=env,
            )
        except Exception:
            if self._bridge_lease is not None:
                self._bridge_lease.release()
                self._bridge_lease = None
            raise

        payload = dict(init_payload)
        payload["profile"] = str(profile_dir)
        payload["library"] = LIBRARY_PATH
        payload["proxy_url"] = effective_proxy
        payload["upstream_proxy_url"] = ""
        if user_agent:
            payload["user_agent"] = user_agent
        if os_version:
            payload["os_version"] = os_version
        init_deadline = time.monotonic() + INIT_TIMEOUT_SECONDS
        if deadline is not None:
            init_deadline = min(init_deadline, deadline)
        init_timeout = max(0.05, init_deadline - time.monotonic())
        try:
            if init_deadline - time.monotonic() <= 0:
                raise TimeoutError("ADI worker init deadline expired before startup")
            self.proc.stdin.write((json.dumps(payload, separators=(",", ":")) + "\n").encode("utf-8"))
            self.proc.stdin.flush()
            line = _readline_with_timeout(
                self.proc.stdout,
                init_timeout,
                deadline=init_deadline,
                rx_buf=self._rx_buf,
            )
            if not line:
                raise RuntimeError("ADI worker exited during startup")
            resp = json.loads(line)
            if not isinstance(resp, dict) or not resp.get("ready"):
                err_msg = resp.get("error") if isinstance(resp, dict) else "malformed init response"
                raise RuntimeError(err_msg or "ADI worker failed to initialize")
        except TimeoutError as exc:
            self.close(force=True)
            raise WorkerTimeoutError(f"ADI worker startup timed out: {exc}") from exc
        except Exception:
            self.close(force=True)
            raise

    def alive(self) -> bool:
        return self.proc.poll() is None

    def rss_bytes(self) -> int:
        if not self.alive():
            return 0
        return _process_rss_bytes(self.proc.pid)

    def matches(self, payload: dict) -> bool:
        return self.binding_key == (
            payload.get("identifier_b64"),
            payload.get("serial"),
            payload.get("mac_address_b64"),
            payload.get("push_token_b64"),
            hardware_profile_binding_tuple(payload.get("hardware_profile")),
            payload.get("identity_version", 0),
            payload.get("proxy_url", ""),
            payload.get("upstream_proxy_url", ""),
            payload.get("user_agent", ""),
            payload.get("os_version", ""),
        )

    def request(self, op: str, *, deadline: float | None = None) -> dict:
        if not self.alive():
            raise RuntimeError("ADI worker not running")
        rpc_deadline = time.monotonic() + RPC_TIMEOUT_SECONDS
        if deadline is not None:
            rpc_deadline = min(rpc_deadline, deadline)
        remaining = rpc_deadline - time.monotonic()
        if remaining <= 0:
            self.close(force=True)
            raise WorkerTimeoutError(f"ADI op {op} timed out: deadline exceeded")

        self.seq += 1
        req_id = self.seq
        self.last_used = time.monotonic()
        try:
            self.proc.stdin.write((json.dumps({"id": req_id, "op": op}, separators=(",", ":")) + "\n").encode("utf-8"))
            self.proc.stdin.flush()
            line = _readline_with_timeout(
                self.proc.stdout,
                remaining,
                deadline=rpc_deadline,
                rx_buf=self._rx_buf,
            )
        except TimeoutError as exc:
            self.close(force=True)
            raise WorkerTimeoutError(f"ADI op {op} timed out: {exc}") from exc
        if not line:
            self.close(force=True)
            raise RuntimeError("ADI worker closed unexpectedly")
        resp = json.loads(line)
        if not isinstance(resp, dict):
            self.close(force=True)
            raise RuntimeError("malformed RPC response")
        resp_id = resp.get("id")
        if type(resp_id) is not int or resp_id != req_id:
            self.close(force=True)
            raise RuntimeError(f"ADI response id mismatch: expected {req_id}, got {resp_id!r}")
        if not resp.get("ok"):
            raise ADIOperationError(resp.get("error") or "ADI operation failed")
        return resp

    def close(self, force: bool = False):
        with self._close_lock:
            if self._closed:
                return
            self._closed = True
        try:
            if not force and self.alive() and self.proc.stdin:
                try:
                    self.seq += 1
                    self.proc.stdin.write((json.dumps({"id": self.seq, "op": "shutdown"}, separators=(",", ":")) + "\n").encode("utf-8"))
                    self.proc.stdin.flush()
                    _readline_with_timeout(self.proc.stdout, 2.0, rx_buf=self._rx_buf)
                except Exception:
                    pass
            try:
                if self.proc.stdin:
                    self.proc.stdin.close()
            except Exception:
                pass
            try:
                if self.proc.stdout:
                    self.proc.stdout.close()
            except Exception:
                pass
            self._rx_buf.clear()
            if self.alive():
                if force:
                    _wait_proc_exit(self.proc)
                else:
                    try:
                        self.proc.terminate()
                    except Exception:
                        pass
                    _wait_proc_exit(self.proc, graceful_timeout=3.0)
        finally:
            if self._bridge_lease is not None:
                self._bridge_lease.release()
                self._bridge_lease = None


def _safe_profile_subpath(base: pathlib.Path, rel_posix: str) -> pathlib.Path | None:
    rel_path = pathlib.PurePosixPath(rel_posix)
    if rel_path.is_absolute() or not rel_path.parts or any(part in ("", ".", "..") for part in rel_path.parts):
        return None
    if len(rel_path.parts) > SNAPSHOT_MAX_DEPTH or len(rel_posix) > SNAPSHOT_MAX_PATH_LEN:
        return None
    target = base.joinpath(*rel_path.parts)
    try:
        target.relative_to(base)
    except ValueError:
        return None
    return target


def _extract_tx_profile_key(tx_dir: pathlib.Path) -> str | None:
    name = tx_dir.name
    if not name.startswith(".tx-"):
        return None
    parts = name[len(".tx-"):].split("-", 1)
    if parts and PROFILE_KEY_RE.match(parts[0]):
        return parts[0]
    return None


def _restore_file_from_backup(bak_path: pathlib.Path, target: pathlib.Path, tx_dir: pathlib.Path) -> None:
    """Idempotently restore target from durable WAL backup using temp files strictly inside tx_dir."""
    target.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    os.chmod(target.parent, 0o700)
    old_bytes = bak_path.read_bytes()
    tmp_restore: pathlib.Path | None = None
    try:
        with tempfile.NamedTemporaryFile(
            dir=str(tx_dir),
            prefix=".restore.",
            suffix=".tmp",
            delete=False,
        ) as handle:
            tmp_restore = pathlib.Path(handle.name)
            os.chmod(tmp_restore, 0o600)
            handle.write(old_bytes)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(tmp_restore, target)
        tmp_restore = None
    finally:
        if tmp_restore is not None:
            try:
                tmp_restore.unlink()
            except OSError:
                pass


def _recover_publish_transaction(data_dir: pathlib.Path, tx_dir: pathlib.Path) -> tuple[bool, str | None]:
    """Recover an uncommitted multi-file atomic publish transaction from its durable WAL."""
    fallback_key = _extract_tx_profile_key(tx_dir)
    manifest_path = tx_dir / "manifest.json"
    if not manifest_path.exists():
        # Must durably fsync tx_dir BEFORE removing WAL backups, and fsync data_dir AFTER rmtree.
        try:
            fsync_directory(tx_dir)
            shutil.rmtree(tx_dir)
            fsync_directory(data_dir)
        except OSError:
            return False, fallback_key
        return True, fallback_key
    try:
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
    except Exception:
        return False, fallback_key
    if not isinstance(manifest, dict):
        return False, fallback_key
    profile_key = manifest.get("profile_key")
    entries = manifest.get("entries")
    created_rel_dirs = manifest.get("created_dirs", [])
    if not isinstance(profile_key, str) or not PROFILE_KEY_RE.match(profile_key) or not isinstance(entries, list):
        return False, fallback_key
    profile_dir = data_dir / profile_key
    if profile_dir.is_symlink() or (profile_dir.exists() and not profile_dir.is_dir()):
        return False, profile_key

    base = profile_dir.resolve()
    synced_dirs: set[pathlib.Path] = set()
    if base.exists():
        synced_dirs.add(base)
    else:
        synced_dirs.add(data_dir)
    rollback_ok = True
    for entry in reversed(entries):
        if not isinstance(entry, dict):
            rollback_ok = False
            continue
        rel_posix = entry.get("rel")
        had_old = bool(entry.get("had_old"))
        bak_name = entry.get("bak")
        if not isinstance(rel_posix, str):
            rollback_ok = False
            continue
        target = _safe_profile_subpath(base, rel_posix)
        if target is None:
            rollback_ok = False
            continue
        try:
            if had_old:
                if not isinstance(bak_name, str) or "/" in bak_name or "\\" in bak_name or bak_name in ("", ".", ".."):
                    rollback_ok = False
                    continue
                bak_path = tx_dir / bak_name
                if not bak_path.exists():
                    rollback_ok = False
                    continue
                _restore_file_from_backup(bak_path, target, tx_dir)
                synced_dirs.add(target.parent)
            else:
                if target.exists() or target.is_symlink():
                    target.unlink()
                if target.parent.exists():
                    synced_dirs.add(target.parent)
        except OSError:
            rollback_ok = False

    if isinstance(created_rel_dirs, list):
        for rel_dir in reversed(created_rel_dirs):
            if not isinstance(rel_dir, str):
                continue
            dir_path = _safe_profile_subpath(base, rel_dir)
            if dir_path is not None:
                if dir_path.exists() and not dir_path.is_symlink():
                    try:
                        dir_path.rmdir()
                    except OSError:
                        rollback_ok = False
                if dir_path.parent.exists():
                    synced_dirs.add(dir_path.parent)

    for d in sorted(synced_dirs, key=lambda p: len(p.parts), reverse=True):
        if d.exists():
            try:
                fsync_directory(d)
            except OSError:
                rollback_ok = False

    if not rollback_ok:
        return False, profile_key
    try:
        manifest_path.unlink(missing_ok=True)
        fsync_directory(tx_dir)
        shutil.rmtree(tx_dir)
        fsync_directory(data_dir)
    except OSError:
        return False, profile_key
    return True, profile_key


def _recover_profile_backup_dir(data_dir: pathlib.Path, key: str, bdir: pathlib.Path) -> bool:
    """Recover or clean a single .backup-<key>-* directory with durability fsync before removing recovery evidence."""
    profile_dir = data_dir / key
    if profile_dir.is_symlink() or (profile_dir.exists() and not profile_dir.is_dir()):
        return False
    try:
        if not profile_dir.exists():
            os.rename(bdir, profile_dir)
            fsync_directory(profile_dir)
            fsync_directory(data_dir)
            return True
        # Replacement rename already put profile_dir in place, but post-rename fsync may have failed:
        # durably sync both profile_dir and data_dir BEFORE removing backup recovery evidence.
        fsync_directory(profile_dir)
        fsync_directory(data_dir)
        shutil.rmtree(bdir)
        fsync_directory(data_dir)
        return True
    except OSError:
        return False


def _recover_interrupted_backups(data_dir: pathlib.Path) -> set[str]:
    """If a previous restore or force-renew crashed, recover WAL transactions, clean staging dirs, and restore backups.

    Returns the set of profile keys whose recovery failed and must remain quarantined until cleanly recovered.
    """
    quarantined: set[str] = set()
    if not data_dir.exists():
        return quarantined
    tx_dirs: list[pathlib.Path] = []
    for entry in sorted(data_dir.iterdir(), key=lambda p: p.name):
        name = entry.name
        if name.startswith(".tx-"):
            if entry.is_dir() and not entry.is_symlink():
                tx_dirs.append(entry)
        elif name.startswith(".restore-") or name.startswith(".renew-"):
            shutil.rmtree(entry, ignore_errors=True)
        elif name.startswith(".backup-"):
            parts = name[len(".backup-"):].split("-", 1)
            if parts and PROFILE_KEY_RE.match(parts[0]):
                key = parts[0]
                if not _recover_profile_backup_dir(data_dir, key, entry):
                    quarantined.add(key)
    for tx_dir in tx_dirs:
        ok, key = _recover_publish_transaction(data_dir, tx_dir)
        if not ok and key is not None:
            quarantined.add(key)
    return quarantined


def _copy_profile_tree(src: pathlib.Path, dst: pathlib.Path) -> None:
    """Copy regular files from src profile directory into staging dst without following symlinks."""
    if src.is_symlink():
        raise ValueError("profile root cannot be a symlink")
    if not src.is_dir():
        raise RuntimeError("profile path is not a directory")
    base = src.resolve()
    dst_base = dst.resolve()
    file_count = 0
    total_bytes = 0
    for root, dirs, filenames in os.walk(base, followlinks=False):
        dirs.sort()
        filenames.sort()
        root_path = pathlib.Path(root)
        rel_root = root_path.relative_to(base)
        if len(rel_root.parts) > SNAPSHOT_MAX_DEPTH:
            raise ValueError("profile directory depth exceeds safety bounds")
        target_root = dst_base / rel_root
        if rel_root != pathlib.Path("."):
            target_root.mkdir(mode=0o700, parents=True, exist_ok=True)
            os.chmod(target_root, 0o700)
        for d in dirs:
            dp = root_path / d
            if dp.is_symlink():
                raise ValueError("symlink disallowed in profile directory")
        for fname in filenames:
            sp = root_path / fname
            st = os.lstat(sp)
            if stat.S_ISLNK(st.st_mode) or not stat.S_ISREG(st.st_mode):
                raise ValueError("only regular files are allowed in profile directory")
            rel_file = sp.resolve().relative_to(base)
            if len(rel_file.parts) > SNAPSHOT_MAX_DEPTH or len(rel_file.as_posix()) > SNAPSHOT_MAX_PATH_LEN:
                raise ValueError("profile file path exceeds safety bounds")
            file_count += 1
            total_bytes += st.st_size
            if file_count > SNAPSHOT_MAX_FILES or total_bytes > SNAPSHOT_MAX_BYTES:
                raise ValueError("profile exceeds safety size or file count limit")
            dp = target_root / fname
            shutil.copyfile(sp, dp)
            os.chmod(dp, 0o600)


def _validate_provision_response(resp: object, *, strict: bool) -> dict:
    if not isinstance(resp, dict):
        raise RuntimeError("APS provisioning worker returned malformed JSON")
    if resp.get("ok") is not True:
        raise RuntimeError(str(resp.get("error") or "APS provisioning failed"))
    device_id = resp.get("device_id")
    cert_pem = resp.get("certificate_pem")
    key_pem = resp.get("private_key_pem")
    token_hex = resp.get("push_token_hex")
    for field_name, field_val in (
        ("device_id", device_id),
        ("certificate_pem", cert_pem),
        ("private_key_pem", key_pem),
        ("push_token_hex", token_hex),
    ):
        if not isinstance(field_val, str) or not field_val.strip():
            raise RuntimeError(f"APS provisioning worker missing {field_name}")
    if strict:
        if "-----BEGIN CERTIFICATE-----" not in cert_pem or "-----END CERTIFICATE-----" not in cert_pem:
            raise RuntimeError("APS provisioning worker returned invalid certificate_pem")
        if (
            "-----BEGIN " not in key_pem
            or "PRIVATE KEY-----" not in key_pem
            or "-----END " not in key_pem
        ):
            raise RuntimeError("APS provisioning worker returned invalid private_key_pem")
        try:
            token_raw = bytes.fromhex(token_hex)
        except ValueError as exc:
            raise RuntimeError("APS provisioning worker returned invalid push_token_hex") from exc
        if len(token_raw) != 32:
            raise RuntimeError("APS provisioning worker returned invalid push_token_hex length")
    return {
        "device_id": device_id,
        "certificate_pem": cert_pem,
        "private_key_pem": key_pem,
        "push_token_hex": token_hex,
    }


def _collect_and_validate_staged_files(
    staging_dir: pathlib.Path,
    *,
    expected_push_token_hex: str,
) -> list[tuple[pathlib.PurePosixPath, bytes]]:
    if staging_dir.is_symlink() or not staging_dir.is_dir():
        raise RuntimeError("staging directory unavailable")
    base = staging_dir.resolve()
    collected: list[tuple[pathlib.PurePosixPath, bytes]] = []
    total_bytes = 0
    hw_bytes: bytes | None = None
    for root, dirs, filenames in os.walk(base, followlinks=False):
        dirs.sort()
        filenames.sort()
        root_path = pathlib.Path(root)
        for d in dirs:
            if (root_path / d).is_symlink():
                raise RuntimeError("symlink disallowed in staging directory")
        for fname in filenames:
            fp = root_path / fname
            st = os.lstat(fp)
            if stat.S_ISLNK(st.st_mode) or not stat.S_ISREG(st.st_mode):
                raise RuntimeError("non-regular file disallowed in staging directory")
            rel = fp.resolve().relative_to(base)
            if len(rel.parts) > SNAPSHOT_MAX_DEPTH or len(rel.as_posix()) > SNAPSHOT_MAX_PATH_LEN:
                raise RuntimeError("staging file path exceeds safety bounds")
            total_bytes += st.st_size
            if len(collected) >= SNAPSHOT_MAX_FILES or total_bytes > SNAPSHOT_MAX_BYTES:
                raise RuntimeError("staging profile exceeds safety bounds")
            data = fp.read_bytes()
            rel_posix = pathlib.PurePosixPath(*rel.parts)
            collected.append((rel_posix, data))
            if rel_posix.as_posix() == "hw_info.plist":
                hw_bytes = data
    if hw_bytes is None:
        raise RuntimeError("renewed hw_info.plist missing in staging directory")
    try:
        parsed_hw = plistlib.loads(hw_bytes)
    except Exception as exc:
        raise RuntimeError("renewed hw_info.plist is invalid") from exc
    if not isinstance(parsed_hw, dict):
        raise RuntimeError("renewed hw_info.plist is invalid")
    push = parsed_hw.get("push")
    if not isinstance(push, dict):
        raise RuntimeError("renewed hw_info.plist missing push credentials")
    token = push.get("token")
    keypair = push.get("keypair")
    if (
        not isinstance(token, (bytes, bytearray))
        or len(token) != 32
        or not isinstance(keypair, dict)
        or not isinstance(keypair.get("cert"), (bytes, bytearray))
        or not keypair.get("cert")
        or not isinstance(keypair.get("private"), (bytes, bytearray))
        or not keypair.get("private")
    ):
        raise RuntimeError("renewed hw_info.plist has incomplete APS credentials")
    if bytes(token).hex() != expected_push_token_hex.lower():
        raise RuntimeError("renewed hw_info.plist push token mismatch")
    return collected


def _fsync_tree(root_dir: pathlib.Path) -> None:
    """Fsync all regular files and directories under root_dir bottom-up."""
    dirs_to_sync: list[pathlib.Path] = []
    for root, _dirs, filenames in os.walk(root_dir, followlinks=False):
        root_path = pathlib.Path(root)
        for fname in filenames:
            fp = root_path / fname
            fd = os.open(str(fp), os.O_RDONLY)
            try:
                os.fsync(fd)
            finally:
                os.close(fd)
        dirs_to_sync.append(root_path)
    for d in reversed(dirs_to_sync):
        fsync_directory(d)


def _atomic_publish_staged_files(
    staged_files: list[tuple[pathlib.PurePosixPath, bytes]],
    profile_dir: pathlib.Path,
    *,
    on_mutated,
    on_rollback=None,
    on_quarantine=None,
) -> None:
    """Atomically publish changed files from staging into an existing profile_dir with transactional rollback.

    All temporary replacement files, WAL backups, and manifests live strictly inside tx_dir (same filesystem
    as profile_dir) so profile_dir never contains transient .tmp/.bak files and user dotfiles are untouched.
    """
    if profile_dir.is_symlink() or not profile_dir.is_dir():
        raise RuntimeError("profile target directory is invalid")
    base = profile_dir.resolve()
    changes: list[tuple[pathlib.Path, bytes, bytes | None, bool]] = []
    for rel_posix, data in staged_files:
        raw_target = base / pathlib.Path(*rel_posix.parts)
        cur_check = base
        for part in rel_posix.parts:
            cur_check = cur_check / part
            if cur_check.is_symlink():
                raise RuntimeError("profile file target cannot be a symlink")
        target = raw_target.resolve()
        try:
            target.relative_to(base)
        except ValueError as exc:
            raise RuntimeError("staged path escapes profile directory") from exc
        old_data: bytes | None = None
        if target.exists():
            st = os.lstat(target)
            if stat.S_ISLNK(st.st_mode) or not stat.S_ISREG(st.st_mode):
                raise RuntimeError("profile file target is not a regular file")
            old_data = target.read_bytes()
            if old_data == data:
                continue
        changes.append((target, data, old_data, rel_posix.as_posix() == "hw_info.plist"))

    if not changes:
        return

    # Publish auxiliary files first and hw_info.plist last.
    changes.sort(key=lambda item: (item[3], str(item[0])))

    tx_dir = pathlib.Path(tempfile.mkdtemp(prefix=f".tx-{base.name}-", dir=str(base.parent)))
    os.chmod(tx_dir, 0o700)
    manifest_path = tx_dir / "manifest.json"
    manifest_committed = False
    commit_point_uncertain = False
    planned_new_dirs: list[pathlib.Path] = []
    planned_new_dirs_set: set[pathlib.Path] = set()
    created_dirs: list[pathlib.Path] = []
    created_rel_dirs: list[str] = []
    prepared: list[tuple[pathlib.Path, pathlib.Path, pathlib.Path | None]] = []
    applied: list[tuple[pathlib.Path, pathlib.Path | None]] = []
    manifest_entries: list[dict] = []
    synced_dirs: set[pathlib.Path] = {base}
    try:
        # Phase 1: materialize and fsync all replacement files, WAL backups, and manifest strictly inside tx_dir.
        # Live profile_dir is completely untouched during Phase 1.
        for idx, (target, data, old_data, _is_hw) in enumerate(changes):
            missing_parents: list[pathlib.Path] = []
            cur = target.parent
            while cur != base and not cur.exists():
                if cur not in planned_new_dirs_set:
                    missing_parents.append(cur)
                cur = cur.parent
            for parent_dir in reversed(missing_parents):
                planned_new_dirs.append(parent_dir)
                planned_new_dirs_set.add(parent_dir)
                created_rel_dirs.append(parent_dir.relative_to(base).as_posix())

            new_path = tx_dir / f"new-{idx}"
            bak_path: pathlib.Path | None = None
            bak_name: str | None = None
            fd_new = os.open(new_path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            try:
                with os.fdopen(fd_new, "wb") as handle:
                    handle.write(data)
                    handle.flush()
                    os.fsync(handle.fileno())
            except Exception:
                try:
                    new_path.unlink()
                except OSError:
                    pass
                raise
            if old_data is not None:
                bak_name = f"bak-{idx}"
                bak_path = tx_dir / bak_name
                fd_bak = os.open(bak_path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
                try:
                    with os.fdopen(fd_bak, "wb") as bak_handle:
                        bak_handle.write(old_data)
                        bak_handle.flush()
                        os.fsync(bak_handle.fileno())
                except Exception:
                    try:
                        bak_path.unlink()
                    except OSError:
                        pass
                    raise
            prepared.append((new_path, target, bak_path))
            manifest_entries.append({
                "rel": target.relative_to(base).as_posix(),
                "had_old": old_data is not None,
                "bak": bak_name,
            })

        # Persist durable WAL manifest atomically before touching any live target directory or file.
        manifest_payload = json.dumps(
            {
                "profile_key": base.name,
                "created_dirs": created_rel_dirs,
                "entries": manifest_entries,
            },
            separators=(",", ":"),
        ).encode("utf-8")
        manifest_tmp: pathlib.Path | None = None
        try:
            with tempfile.NamedTemporaryFile(
                dir=str(tx_dir),
                prefix=".manifest.",
                suffix=".tmp",
                delete=False,
            ) as mhandle:
                manifest_tmp = pathlib.Path(mhandle.name)
                os.chmod(manifest_tmp, 0o600)
                mhandle.write(manifest_payload)
                mhandle.flush()
                os.fsync(mhandle.fileno())
            os.replace(manifest_tmp, manifest_path)
            manifest_tmp = None
        finally:
            if manifest_tmp is not None:
                try:
                    manifest_tmp.unlink()
                except OSError:
                    pass
        fsync_directory(tx_dir)
        fsync_directory(base.parent)

        # Phase 2: create required live subdirectories and atomically replace each live target from tx_dir.
        for parent_dir in planned_new_dirs:
            parent_dir.mkdir(mode=0o700)
            os.chmod(parent_dir, 0o700)
            created_dirs.append(parent_dir)
            synced_dirs.add(parent_dir.parent)
            synced_dirs.add(parent_dir)

        while prepared:
            new_path, target, bak_path = prepared[0]
            os.replace(new_path, target)
            prepared.pop(0)
            applied.append((target, bak_path))
            on_mutated()
            synced_dirs.add(target.parent)

        # Phase 3: fsync all affected live directories.
        for d in sorted(synced_dirs, key=lambda p: len(p.parts), reverse=True):
            fsync_directory(d)

        # Phase 4: durable commit point — unlink manifest AND fsync tx_dir BEFORE removing WAL backups.
        manifest_path.unlink()
        try:
            fsync_directory(tx_dir)
        except OSError as exc:
            commit_point_uncertain = True
            if on_quarantine is not None:
                on_quarantine()
            raise RuntimeError("failed to fsync publish commit point") from exc
        manifest_committed = True
        shutil.rmtree(tx_dir, ignore_errors=True)
        try:
            fsync_directory(base.parent)
        except OSError:
            pass
    except Exception:
        if commit_point_uncertain:
            # Never remove tx_dir or WAL backups when manifest unlink durability is uncertain.
            raise
        for new_path, _target, _bak_path in prepared:
            try:
                new_path.unlink()
            except OSError:
                pass
        if (applied or created_dirs) and not manifest_committed:
            rollback_ok = True
            for target, bak_path in reversed(applied):
                try:
                    if bak_path is not None:
                        _restore_file_from_backup(bak_path, target, tx_dir)
                    else:
                        target.unlink(missing_ok=True)
                except OSError:
                    # Keep bak_path and tx_dir durable on disk so recovery can retry safely.
                    rollback_ok = False
            for d in reversed(created_dirs):
                try:
                    d.rmdir()
                except OSError:
                    rollback_ok = False
            for d in sorted(synced_dirs, key=lambda p: len(p.parts), reverse=True):
                if d.exists():
                    try:
                        fsync_directory(d)
                    except OSError:
                        rollback_ok = False
            if rollback_ok:
                try:
                    manifest_path.unlink(missing_ok=True)
                    fsync_directory(tx_dir)
                    shutil.rmtree(tx_dir)
                except OSError:
                    rollback_ok = False
            if rollback_ok:
                try:
                    fsync_directory(base.parent)
                except OSError:
                    pass
                if on_rollback is not None:
                    on_rollback()
            else:
                if on_quarantine is not None:
                    on_quarantine()
        elif not applied and not created_dirs:
            shutil.rmtree(tx_dir, ignore_errors=True)
        raise


def _pack_profile_dir(profile_dir: pathlib.Path) -> tuple[bytes, str, int]:
    """Pack a profile directory into deterministic tar.gz with strict safety boundaries."""
    if profile_dir.is_symlink():
        raise ValueError("profile root cannot be a symlink")
    if not profile_dir.exists() or not profile_dir.is_dir():
        raise FileNotFoundError("profile directory not found")
    base = profile_dir.resolve()
    files: list[tuple[str, pathlib.Path, int]] = []
    total_bytes = 0
    for root, dirs, filenames in os.walk(base, followlinks=False):
        dirs.sort()
        filenames.sort()
        root_path = pathlib.Path(root)
        for d in list(dirs):
            p = root_path / d
            if p.is_symlink():
                raise ValueError("symlink disallowed in profile snapshot")
        for fname in filenames:
            p = root_path / fname
            st = os.lstat(p)
            if stat.S_ISLNK(st.st_mode) or not stat.S_ISREG(st.st_mode):
                raise ValueError("only regular files are allowed in profile snapshot")
            resolved = p.resolve()
            try:
                rel = resolved.relative_to(base)
            except ValueError as exc:
                raise ValueError("path escapes profile directory") from exc
            if len(rel.parts) > SNAPSHOT_MAX_DEPTH or len(rel.as_posix()) > SNAPSHOT_MAX_PATH_LEN:
                raise ValueError("profile file path exceeds safety bounds")
            size = st.st_size
            total_bytes += size
            if len(files) >= SNAPSHOT_MAX_FILES:
                raise ValueError(f"profile exceeds max file count ({SNAPSHOT_MAX_FILES})")
            if total_bytes > SNAPSHOT_MAX_BYTES:
                raise ValueError(f"profile exceeds max snapshot size ({SNAPSHOT_MAX_BYTES} bytes)")
            files.append((rel.as_posix(), p, size))

    buf = io.BytesIO()
    with gzip.GzipFile(filename="", mode="wb", fileobj=buf, mtime=0) as gz:
        with tarfile.open(fileobj=gz, mode="w", format=tarfile.PAX_FORMAT) as tf:
            for rel_name, path_obj, size in files:
                info = tarfile.TarInfo(name=rel_name)
                info.size = size
                info.mode = 0o600
                info.mtime = 0
                with path_obj.open("rb") as fh:
                    tf.addfile(info, fh)
    raw = buf.getvalue()
    digest = hashlib.sha256(raw).hexdigest()
    return raw, digest, len(files)


def _bounded_gunzip_and_verify_raw_tar(raw_tgz: bytes) -> bytes:
    """Decompress gzip stream with a strict byte ceiling and count ALL raw 512B tar headers (including PAX/GNU)."""
    decomp = zlib.decompressobj(16 + zlib.MAX_WBITS)
    chunks: list[bytes] = []
    total = 0
    mv = memoryview(raw_tgz)
    offset = 0
    chunk_size = 16384
    while offset < len(mv):
        piece = decomp.decompress(mv[offset : offset + chunk_size], SNAPSHOT_MAX_RAW_TAR_BYTES - total + 1)
        offset += chunk_size
        total += len(piece)
        if total > SNAPSHOT_MAX_RAW_TAR_BYTES:
            raise ValueError(f"decompressed snapshot exceeds {SNAPSHOT_MAX_RAW_TAR_BYTES} bytes")
        if piece:
            chunks.append(piece)
    tail = decomp.flush(SNAPSHOT_MAX_RAW_TAR_BYTES - total + 1)
    total += len(tail)
    if total > SNAPSHOT_MAX_RAW_TAR_BYTES:
        raise ValueError(f"decompressed snapshot exceeds {SNAPSHOT_MAX_RAW_TAR_BYTES} bytes")
    if tail:
        chunks.append(tail)
    if not decomp.eof:
        raise ValueError("truncated gzip stream")
    if decomp.unused_data and not all(b == 0 for b in decomp.unused_data):
        raise ValueError("trailing unexpected data after gzip stream")

    raw_tar = b"".join(chunks)
    if len(raw_tar) < 512 or len(raw_tar) % 512 != 0:
        raise ValueError("invalid tar block alignment")

    pos = 0
    raw_header_count = 0
    zero_block = b"\x00" * 512
    while pos + 512 <= len(raw_tar):
        hdr = raw_tar[pos : pos + 512]
        pos += 512
        if hdr == zero_block:
            break
        raw_header_count += 1
        if raw_header_count > SNAPSHOT_MAX_ENTRIES:
            raise ValueError(f"raw tar header count exceeds limit ({SNAPSHOT_MAX_ENTRIES})")
        typeflag = hdr[156:157]
        if typeflag in (b"x", b"g", b"L", b"K") and raw_header_count > SNAPSHOT_MAX_ENTRIES:
            raise ValueError("excessive extended tar headers")
        size_field = hdr[124:136]
        if size_field[0:1] in (b"\x80", b"\xff"):
            entry_size = int.from_bytes(size_field[1:], "big", signed=False)
        else:
            oct_str = size_field.rstrip(b"\x00 ").decode("ascii", errors="strict")
            entry_size = int(oct_str, 8) if oct_str else 0
        if entry_size < 0 or entry_size > SNAPSHOT_MAX_BYTES:
            raise ValueError("raw tar entry size exceeds limit")
        padded = ((entry_size + 511) // 512) * 512
        if pos + padded > len(raw_tar):
            raise ValueError("truncated tar entry payload")
        pos += padded
    return raw_tar


def _restore_profile_dir(
    profile_dir: pathlib.Path,
    raw_tgz: bytes,
    expected_sha256: str | None = None,
    *,
    on_quarantine=None,
) -> tuple[str, int]:
    """Stream-validate tar.gz with raw header/byte/entry/depth/size limits and atomically swap into profile_dir."""
    if profile_dir.is_symlink():
        raise ValueError("profile target cannot be a symlink")
    actual_sha256 = hashlib.sha256(raw_tgz).hexdigest()
    if expected_sha256 and not hmac.compare_digest(actual_sha256, expected_sha256.lower()):
        raise ValueError("snapshot sha256 mismatch")

    raw_tar = _bounded_gunzip_and_verify_raw_tar(raw_tgz)

    profile_dir.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    staging = profile_dir.parent / f".restore-{profile_dir.name}-{os.getpid()}-{int(time.monotonic()*1000)}"
    backup = profile_dir.parent / f".backup-{profile_dir.name}-{os.getpid()}-{int(time.monotonic()*1000)}"
    if staging.exists():
        shutil.rmtree(staging, ignore_errors=True)
    staging.mkdir(mode=0o700, parents=True)

    entry_count = 0
    file_count = 0
    total_bytes = 0
    seen_paths: set[str] = set()
    try:
        with tarfile.open(fileobj=io.BytesIO(raw_tar), mode="r:") as tf:
            for member in tf:
                entry_count += 1
                if entry_count > SNAPSHOT_MAX_ENTRIES:
                    raise ValueError(f"snapshot exceeds max entry count ({SNAPSHOT_MAX_ENTRIES})")
                if member.pax_headers and sum(len(str(k)) + len(str(v)) for k, v in member.pax_headers.items()) > 4096:
                    raise ValueError("oversized pax headers in snapshot")
                if member.issym() or member.islnk() or member.isdev() or member.isfifo():
                    raise ValueError("unsupported tar entry type in snapshot")
                raw_name = member.name
                if (
                    not raw_name
                    or len(raw_name) > SNAPSHOT_MAX_PATH_LEN
                    or raw_name.startswith("/")
                    or "\\" in raw_name
                    or ".." in pathlib.PurePosixPath(raw_name).parts
                ):
                    raise ValueError("unsafe path in snapshot")
                name = raw_name
                while name.startswith("./"):
                    name = name[2:]
                name = name.rstrip("/")
                parts = pathlib.PurePosixPath(name).parts
                if not name or not parts or len(parts) > SNAPSHOT_MAX_DEPTH or ".." in parts:
                    raise ValueError("unsafe path depth in snapshot")
                norm_name = pathlib.PurePosixPath(*parts).as_posix()
                if norm_name in seen_paths:
                    raise ValueError("duplicate entry path in snapshot")
                seen_paths.add(norm_name)

                target = (staging / norm_name).resolve()
                try:
                    target.relative_to(staging.resolve())
                except ValueError as exc:
                    raise ValueError("snapshot path escapes target directory") from exc
                if member.isdir():
                    target.mkdir(mode=0o700, parents=True, exist_ok=True)
                    continue
                if not member.isfile():
                    raise ValueError("non-regular file in snapshot")
                if member.size < 0 or member.size > SNAPSHOT_MAX_BYTES:
                    raise ValueError("snapshot file exceeds safety size limit")
                file_count += 1
                total_bytes += member.size
                if file_count > SNAPSHOT_MAX_FILES or total_bytes > SNAPSHOT_MAX_BYTES:
                    raise ValueError("snapshot exceeds safety size or file count limit")
                target.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
                extracted = tf.extractfile(member)
                if extracted is None:
                    raise ValueError("failed to extract snapshot file")
                data = extracted.read(member.size + 1)
                if len(data) != member.size:
                    raise ValueError("snapshot entry size mismatch")
                atomic_write_bytes(target, data, mode=0o600)

        fsync_directory(staging)
        if backup.exists():
            shutil.rmtree(backup, ignore_errors=True)
        had_existing = profile_dir.exists()
        if had_existing:
            os.rename(profile_dir, backup)
        try:
            os.rename(staging, profile_dir)
        except Exception:
            if had_existing and backup.exists():
                os.rename(backup, profile_dir)
            raise
        try:
            fsync_directory(profile_dir)
            fsync_directory(profile_dir.parent)
        except Exception:
            if on_quarantine is not None:
                on_quarantine()
            raise
        if backup.exists():
            shutil.rmtree(backup, ignore_errors=True)
        return actual_sha256, file_count
    except Exception:
        shutil.rmtree(staging, ignore_errors=True)
        raise


class SidecarManager:
    def __init__(
        self,
        data_dir: pathlib.Path | None = None,
        max_adi_workers: int | None = None,
        max_provision_concurrency: int | None = None,
        idle_ttl_seconds: int | None = None,
        worker_factory=None,
        bridge_pool: SocksBridgePool | None = None,
    ):
        self.data_dir = (data_dir or DATA_DIR).resolve()
        self.data_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
        self._quarantined_profiles: set[str] = set(_recover_interrupted_backups(self.data_dir))
        self.max_adi_workers = max_adi_workers or MAX_ADI_WORKERS
        self.max_provision_concurrency = max_provision_concurrency or MAX_PROVISION_CONCURRENCY
        self.idle_ttl_seconds = idle_ttl_seconds or IDLE_TTL_SECONDS
        self._bridge_pool = bridge_pool or DEFAULT_SOCKS_BRIDGE_POOL
        self._custom_worker_factory = worker_factory

        self._guard = threading.Lock()
        self._pool_cond = threading.Condition(self._guard)
        self._locks: dict[str, tuple[threading.Lock, int]] = {}
        self._workers: OrderedDict[str, ADIWorkerProcess] = OrderedDict()
        # Accounts for both starting and stopping workers so total live OS processes never exceed max_adi_workers.
        self._reserved_slots = 0
        self._provision_sem = threading.BoundedSemaphore(self.max_provision_concurrency)
        self._active_provisions = 0

        # Metrics counters
        self.starts_total = 0
        self.evictions_total = 0
        self.timeouts_total = 0
        self.provisions_total = 0

        self._stop = threading.Event()
        self._reaper = threading.Thread(target=self._reap_loop, daemon=True)
        self._reaper.start()

    def _create_worker(
        self,
        profile_dir: pathlib.Path,
        body: dict,
        deadline: float | None = None,
        *,
        exclude_key: str = "",
    ):
        if self._custom_worker_factory is not None:
            return self._custom_worker_factory(profile_dir, body)
        return ADIWorkerProcess(
            profile_dir,
            body,
            bridge_pool=self._bridge_pool,
            deadline=deadline,
            reclaim_bridge_capacity=lambda: self.evict_idle_workers_for_bridge_capacity(exclude_key=exclude_key),
        )

    def evict_idle_workers_for_bridge_capacity(self, *, exclude_key: str = "") -> int:
        """Evict dead workers or one LRU idle worker holding a bridge lease to free SocksBridgePool capacity."""
        evicted: list[ADIWorkerProcess] = []
        released_bridges = 0
        with self._pool_cond:
            for k in list(self._workers.keys()):
                if exclude_key and k == exclude_key:
                    continue
                w = self._workers[k]
                if not w.busy and not w.alive():
                    self._workers.pop(k, None)
                    self._reserved_slots += 1
                    if getattr(w, "_bridge_lease", None) is not None:
                        released_bridges += 1
                    evicted.append(w)
            victim_key = None
            for k, w in self._workers.items():
                if (exclude_key and k == exclude_key) or w.busy:
                    continue
                if getattr(w, "_bridge_lease", None) is not None:
                    victim_key = k
                    break
            if victim_key is not None:
                victim = self._workers.pop(victim_key)
                self._reserved_slots += 1
                self.evictions_total += 1
                released_bridges += 1
                evicted.append(victim)
        if not evicted:
            return 0
        self._close_workers_and_release(evicted)
        return released_bridges

    @contextmanager
    def _lock_for(self, key: str, deadline: float | None = None):
        with self._guard:
            lock, users = self._locks.get(key, (threading.Lock(), 0))
            self._locks[key] = (lock, users + 1)
        acquired = False
        try:
            if deadline is None:
                lock.acquire()
                acquired = True
            else:
                remaining = deadline - time.monotonic()
                if remaining <= 0 or not lock.acquire(timeout=remaining):
                    raise PoolBusyError("profile lock wait timed out")
                acquired = True
            yield
        finally:
            if acquired:
                lock.release()
            with self._guard:
                _, users = self._locks[key]
                if users == 1:
                    del self._locks[key]
                else:
                    self._locks[key] = (lock, users - 1)

    def _close_workers_and_release(self, workers: list[ADIWorkerProcess], force: bool = False):
        if not workers:
            return
        try:
            for w in workers:
                w.close(force=force)
        finally:
            with self._pool_cond:
                self._reserved_slots = max(0, self._reserved_slots - len(workers))
                self._pool_cond.notify_all()

    def _reap_loop(self):
        while not self._stop.wait(30):
            now = time.monotonic()
            to_close: list[ADIWorkerProcess] = []
            with self._pool_cond:
                for key in list(self._workers.keys()):
                    w = self._workers[key]
                    if w.busy:
                        continue
                    if not w.alive() or (now - w.last_used > self.idle_ttl_seconds):
                        self._workers.pop(key, None)
                        self._reserved_slots += 1
                        to_close.append(w)
            self._close_workers_and_release(to_close)
            self._bridge_pool.evict_expired()

    def close_all(self):
        self._stop.set()
        workers: list[ADIWorkerProcess] = []
        with self._pool_cond:
            for key in list(self._workers.keys()):
                w = self._workers[key]
                # Never double-close an in-flight busy worker; its adi_op will close it on exit.
                if w.busy:
                    continue
                self._workers.pop(key, None)
                self._reserved_slots += 1
                workers.append(w)
            self._pool_cond.notify_all()
        self._close_workers_and_release(workers)
        self._bridge_pool.close_idle()

    def diagnostics(self) -> dict:
        with self._guard:
            workers = tuple(self._workers.values())
            busy_workers = sum(1 for w in workers if w.busy)
            reserved = self._reserved_slots
            active_prov = self._active_provisions
            starts = self.starts_total
            evictions = self.evictions_total
            timeouts = self.timeouts_total
            provisions = self.provisions_total
            quarantined_count = len(self._quarantined_profiles)
        total_rss = sum(w.rss_bytes() for w in workers)
        bridge_stats = self._bridge_pool.snapshot_stats()
        nac_health = _nac_health_status()
        return {
            "status": "ok",
            "node_instance_id": NODE_INSTANCE_ID,
            "content_hash": EXPECTED_CONTENT_HASH,
            "library_sha256": expected_linux_sha256(),
            "egress_proxy_configured": bool(EGRESS_PROXY),
            "nac_mode": nac_health["nac_mode"],
            "nac_ready": nac_health["nac_ready"],
            "quarantined_profiles_count": quarantined_count,
            "adi_workers_active": len(workers),
            "adi_workers_busy": busy_workers,
            "adi_workers_reserved": reserved,
            "adi_workers_max": self.max_adi_workers,
            "adi_workers_rss_bytes": total_rss,
            "provision_active": active_prov,
            "provision_max": self.max_provision_concurrency,
            "idle_ttl_seconds": self.idle_ttl_seconds,
            "starts_total": starts,
            "evictions_total": evictions,
            "timeouts_total": timeouts,
            "provisions_total": provisions,
            "socks_bridges_active": bridge_stats["active_bridges"],
            "socks_bridges_max": bridge_stats["max_bridges"],
        }

    def _evict_for_capacity_locked(self, exclude_key: str) -> list[ADIWorkerProcess]:
        """Evict dead or LRU idle workers while holding self._pool_cond, counting them in _reserved_slots until exited."""
        evicted: list[ADIWorkerProcess] = []
        for k in list(self._workers.keys()):
            if k == exclude_key:
                continue
            w = self._workers[k]
            if not w.busy and not w.alive():
                self._workers.pop(k, None)
                self._reserved_slots += 1
                evicted.append(w)
        needed_to_free = (len(self._workers) + self._reserved_slots + 1) - self.max_adi_workers
        while needed_to_free > 0:
            victim_key = None
            for k, w in self._workers.items():
                if k != exclude_key and not w.busy:
                    victim_key = k
                    break
            if victim_key is None:
                break
            victim = self._workers.pop(victim_key)
            self._reserved_slots += 1
            self.evictions_total += 1
            evicted.append(victim)
            needed_to_free -= 1
        return evicted

    def _stop_worker_for_key(self, key: str):
        victim = None
        with self._pool_cond:
            victim = self._workers.pop(key, None)
            if victim is not None:
                self._reserved_slots += 1
        if victim is not None:
            self._close_workers_and_release([victim])

    def _quarantine_profile(self, key: str) -> None:
        with self._guard:
            self._quarantined_profiles.add(key)

    def _ensure_profile_clean_locked(self, key: str) -> None:
        """Caller must hold self._lock_for(key). Replays pending WAL/backup artifacts or blocks access if recovery fails."""
        tx_prefix = f".tx-{key}-"
        backup_prefix = f".backup-{key}-"
        tx_dirs: list[pathlib.Path] = []
        backup_dirs: list[pathlib.Path] = []
        if self.data_dir.exists():
            for entry in sorted(self.data_dir.iterdir(), key=lambda p: p.name):
                name = entry.name
                if name.startswith(tx_prefix) and entry.is_dir() and not entry.is_symlink():
                    tx_dirs.append(entry)
                elif name.startswith(backup_prefix) and entry.is_dir() and not entry.is_symlink():
                    backup_dirs.append(entry)
        with self._guard:
            was_quarantined = key in self._quarantined_profiles
        if not was_quarantined and not tx_dirs and not backup_dirs:
            return

        self._stop_worker_for_key(key)
        all_ok = True
        for bdir in backup_dirs:
            if not _recover_profile_backup_dir(self.data_dir, key, bdir):
                all_ok = False
        for tx_dir in tx_dirs:
            ok, _ = _recover_publish_transaction(self.data_dir, tx_dir)
            if not ok:
                all_ok = False
        if all_ok and was_quarantined:
            try:
                profile_dir = self.data_dir / key
                if profile_dir.is_symlink() or (profile_dir.exists() and not profile_dir.is_dir()):
                    all_ok = False
                else:
                    # When profile_dir exists, durably fsync it first; if it was legitimately
                    # removed/absent (no inode to open), the unconditional fsync_directory(data_dir)
                    # below durably commits its absence without causing an unrecoverable ENOENT loop.
                    if profile_dir.exists():
                        fsync_directory(profile_dir)
                    fsync_directory(self.data_dir)
            except OSError:
                all_ok = False

        if all_ok:
            with self._guard:
                self._quarantined_profiles.discard(key)
            return

        self._quarantine_profile(key)
        raise RuntimeError(f"profile {key} is quarantined pending WAL recovery")

    def provision_aps(self, key: str, body: dict, *, deadline: float | None = None) -> dict:
        requested_force_renew = isinstance(body, dict) and body.get("force_renew") is True
        profile_mutated = False

        def mark_mutated() -> None:
            nonlocal profile_mutated
            profile_mutated = True

        def clear_mutated() -> None:
            nonlocal profile_mutated
            profile_mutated = False

        def mark_quarantined() -> None:
            self._quarantine_profile(key)

        try:
            body = normalize_device_request(body)
            force_renew = body["force_renew"]
            profile_dir = self.data_dir / key

            now = time.monotonic()
            total_deadline = now + QUEUE_TIMEOUT_SECONDS + PROVISION_TIMEOUT_SECONDS
            if deadline is not None:
                total_deadline = min(total_deadline, deadline)
            queue_deadline = min(total_deadline, now + QUEUE_TIMEOUT_SECONDS)

            # Lock ordering invariant: acquire per-profile _lock_for(key) FIRST, then global _provision_sem!
            with self._lock_for(key, deadline=queue_deadline):
                self._ensure_profile_clean_locked(key)
                sem_wait = queue_deadline - time.monotonic()
                if sem_wait <= 0 or not self._provision_sem.acquire(timeout=sem_wait):
                    if total_deadline - time.monotonic() <= 0:
                        with self._guard:
                            self.timeouts_total += 1
                        raise WorkerTimeoutError("APS provisioning timed out waiting for slot")
                    raise PoolBusyError("provision worker pool is saturated")

                bridge_lease: SocksBridgeLease | None = None
                staging_dir: pathlib.Path | None = None
                try:
                    with self._guard:
                        self._active_provisions += 1
                    self._stop_worker_for_key(key)

                    work_profile_dir = profile_dir
                    had_existing_profile = False
                    if force_renew:
                        if profile_dir.is_symlink():
                            raise ValueError("profile target cannot be a symlink")
                        profile_dir.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
                        staging_dir = pathlib.Path(
                            tempfile.mkdtemp(prefix=f".renew-{key}-", dir=str(profile_dir.parent))
                        )
                        os.chmod(staging_dir, 0o700)
                        if profile_dir.exists():
                            had_existing_profile = True
                            _copy_profile_tree(profile_dir, staging_dir)
                        work_profile_dir = staging_dir

                    raw_proxy = body["proxy_url"]
                    raw_upstream = body.get("upstream_proxy_url", "")
                    if raw_proxy or raw_upstream:
                        try:
                            bridge_lease = _acquire_bridge_with_reclaim(
                                self._bridge_pool,
                                raw_proxy,
                                upstream_proxy_url=raw_upstream or None,
                                allow_5223=True,
                                force_bridge=True,
                                reclaim_bridge_capacity=lambda: self.evict_idle_workers_for_bridge_capacity(
                                    exclude_key=key
                                ),
                            )
                        except StoreBusyError as exc:
                            raise PoolBusyError(str(exc)) from exc
                    effective_proxy = bridge_lease.proxy_url if bridge_lease is not None else ""

                    fence_provision = bool(
                        effective_proxy
                        and (
                            _is_loopback_proxy_url(effective_proxy)
                            or body.get("require_proxy")
                            or (bridge_lease is not None and bridge_lease.bridged)
                        )
                    )
                    tunnel_5223_port = 0
                    tunnel_5223_v6_port = 0
                    tunnel_5223_auth = ""
                    if fence_provision and bridge_lease is not None:
                        raw_t4 = getattr(bridge_lease, "tunnel_port", 0)
                        raw_t6 = getattr(bridge_lease, "tunnel_v6_port", 0)
                        raw_tauth = getattr(bridge_lease, "tunnel_auth", "")
                        tunnel_5223_port = int(raw_t4) if isinstance(raw_t4, int) and not isinstance(raw_t4, bool) and 1 <= raw_t4 <= 65535 else 0
                        tunnel_5223_v6_port = int(raw_t6) if isinstance(raw_t6, int) and not isinstance(raw_t6, bool) and 1 <= raw_t6 <= 65535 else 0
                        tunnel_5223_auth = raw_tauth if isinstance(raw_tauth, str) else ""
                        if tunnel_5223_port == 0 and _is_loopback_proxy_url(effective_proxy):
                            parsed_eff = parse_proxy_url(effective_proxy)
                            if parsed_eff is not None and 1 <= parsed_eff[2] <= 65535:
                                tunnel_5223_port = parsed_eff[2]

                    payload = {
                        "identifier_b64": body["identifier_b64"],
                        "serial": body["serial"],
                        "mac_address_b64": body["mac_address_b64"],
                        "profile": str(work_profile_dir),
                        "library": LIBRARY_PATH,
                        "proxy_url": effective_proxy,
                        "upstream_proxy_url": "",
                        "identity_version": body["identity_version"],
                    }
                    if force_renew:
                        payload["force_renew"] = True
                    if body.get("hardware_profile"):
                        payload["hardware_profile"] = normalize_hardware_profile(body["hardware_profile"])
                    if body.get("user_agent"):
                        payload["user_agent"] = body["user_agent"]
                    if body.get("os_version"):
                        payload["os_version"] = body["os_version"]
                    if body.get("rom_hex"):
                        payload["rom_hex"] = body["rom_hex"]

                    run_timeout = min(PROVISION_TIMEOUT_SECONDS, total_deadline - time.monotonic())
                    if run_timeout <= 0:
                        with self._guard:
                            self.timeouts_total += 1
                        raise WorkerTimeoutError("APS provisioning timed out")

                    proc = _run_bounded_subprocess(
                        [sys.executable, str(APP_DIR / "worker_provision.py")],
                        input_text=json.dumps(payload, separators=(",", ":")),
                        env=build_worker_env(
                            with_fence=fence_provision,
                            proxy_url=effective_proxy,
                            block_non_loopback=fence_provision,
                            tunnel_5223_port=tunnel_5223_port,
                            tunnel_5223_v6_port=tunnel_5223_v6_port,
                            tunnel_5223_auth=tunnel_5223_auth,
                        ),
                        timeout=run_timeout,
                    )
                    if proc.returncode != 0:
                        err_tail = " ".join((proc.stderr or "").strip().split())
                        if not err_tail and (proc.stdout or "").strip():
                            last_line = (proc.stdout or "").strip().splitlines()[-1]
                            try:
                                parsed_err = json.loads(last_line)
                            except Exception:
                                parsed_err = None
                            if isinstance(parsed_err, dict):
                                raw_err = parsed_err.get("error")
                                if isinstance(raw_err, str) and raw_err.strip():
                                    err_tail = " ".join(raw_err.strip().split())
                                else:
                                    err_tail = "non-zero exit without structured error"
                            else:
                                err_tail = " ".join(last_line.split())
                        if err_tail:
                            lower_err = err_tail.lower()
                            if any(
                                tok in lower_err
                                for tok in (
                                    "private_key",
                                    "certificate_pem",
                                    "push_token",
                                    "-----begin",
                                    "mmeauthtoken",
                                    "authorization:",
                                )
                            ):
                                err_tail = "non-zero exit with redacted output"
                            else:
                                err_tail = re.sub(r"://[^/@\s]+@", "://<redacted>@", err_tail)[:160]
                        raise RuntimeError(f"APS provisioning worker exited {proc.returncode}: {err_tail}")
                    line = (proc.stdout or "").strip().splitlines()[-1] if (proc.stdout or "").strip() else ""
                    if not line:
                        raise RuntimeError("APS provisioning worker returned empty output")
                    try:
                        resp = json.loads(line)
                    except json.JSONDecodeError as exc:
                        raise RuntimeError("APS provisioning worker returned malformed JSON") from exc
                    validated = _validate_provision_response(resp, strict=force_renew)

                    if force_renew:
                        assert staging_dir is not None
                        staged_files = _collect_and_validate_staged_files(
                            staging_dir,
                            expected_push_token_hex=validated["push_token_hex"],
                        )
                        if had_existing_profile:
                            _atomic_publish_staged_files(
                                staged_files,
                                profile_dir,
                                on_mutated=mark_mutated,
                                on_rollback=clear_mutated,
                                on_quarantine=mark_quarantined,
                            )
                        else:
                            _fsync_tree(staging_dir)
                            os.rename(staging_dir, profile_dir)
                            staging_dir = None
                            mark_mutated()
                            try:
                                fsync_directory(profile_dir)
                                fsync_directory(profile_dir.parent)
                            except Exception:
                                mark_quarantined()
                                raise

                    with self._guard:
                        self.provisions_total += 1
                    return validated
                except subprocess.TimeoutExpired as exc:
                    with self._guard:
                        self.timeouts_total += 1
                    raise WorkerTimeoutError("APS provisioning timed out") from exc
                finally:
                    if staging_dir is not None:
                        shutil.rmtree(staging_dir, ignore_errors=True)
                    if bridge_lease is not None:
                        bridge_lease.release()
                    with self._guard:
                        self._active_provisions -= 1
                    self._provision_sem.release()
        except Exception as exc:
            if requested_force_renew:
                try:
                    setattr(exc, "profile_mutated", profile_mutated)
                except Exception:
                    pass
            raise

    def adi_op(self, key: str, op: str, body: dict, *, deadline: float | None = None) -> dict:
        if self._stop.is_set():
            raise PoolBusyError("sidecar shutting down")
        body = normalize_device_request(body)
        profile_dir = self.data_dir / key

        now = time.monotonic()
        total_deadline = now + QUEUE_TIMEOUT_SECONDS + INIT_TIMEOUT_SECONDS + RPC_TIMEOUT_SECONDS
        if deadline is not None:
            total_deadline = min(total_deadline, deadline)
        queue_deadline = min(total_deadline, now + QUEUE_TIMEOUT_SECONDS)

        with self._lock_for(key, deadline=queue_deadline):
            self._ensure_profile_clean_locked(key)
            worker = None
            reserved_for_start = False

            while True:
                to_close: list[ADIWorkerProcess] = []
                with self._pool_cond:
                    existing = self._workers.get(key)
                    if existing is not None and existing.alive() and existing.matches(body):
                        existing.busy = True
                        existing.last_used = time.monotonic()
                        self._workers.move_to_end(key)
                        worker = existing
                        break
                    if existing is not None:
                        self._workers.pop(key, None)
                        self._reserved_slots += 1
                        to_close.append(existing)

                    if not to_close:
                        if len(self._workers) + self._reserved_slots < self.max_adi_workers:
                            self._reserved_slots += 1
                            reserved_for_start = True
                            break
                        evicted = self._evict_for_capacity_locked(key)
                        if evicted:
                            to_close.extend(evicted)
                        else:
                            now_wait = time.monotonic()
                            if total_deadline - now_wait <= 0:
                                self.timeouts_total += 1
                                raise WorkerTimeoutError(f"ADI op {op} timed out waiting for worker pool")
                            remaining = queue_deadline - now_wait
                            if remaining <= 0:
                                raise PoolBusyError("ADI worker pool is saturated")
                            self._pool_cond.wait(timeout=min(remaining, 0.5))

                if to_close:
                    self._close_workers_and_release(to_close)

            if worker is None:
                init_deadline = min(total_deadline, time.monotonic() + INIT_TIMEOUT_SECONDS)
                try:
                    if init_deadline - time.monotonic() <= 0:
                        raise WorkerTimeoutError("ADI worker startup timed out: deadline exceeded")
                    worker = self._create_worker(profile_dir, body, deadline=init_deadline, exclude_key=key)
                    worker.busy = True
                    worker.last_used = time.monotonic()
                    shutting_down = False
                    with self._pool_cond:
                        if self._stop.is_set():
                            shutting_down = True
                            self._reserved_slots = max(0, self._reserved_slots - 1)
                            reserved_for_start = False
                            self._pool_cond.notify_all()
                        else:
                            self._workers[key] = worker
                            self._workers.move_to_end(key)
                            self._reserved_slots = max(0, self._reserved_slots - 1)
                            reserved_for_start = False
                            self.starts_total += 1
                            self._pool_cond.notify_all()
                    if shutting_down:
                        try:
                            worker.close(force=True)
                        finally:
                            worker = None
                        raise PoolBusyError("sidecar shutting down")
                except StoreBusyError as exc:
                    with self._pool_cond:
                        if reserved_for_start:
                            self._reserved_slots = max(0, self._reserved_slots - 1)
                        self._pool_cond.notify_all()
                    raise PoolBusyError(str(exc)) from exc
                except WorkerTimeoutError:
                    with self._pool_cond:
                        if reserved_for_start:
                            self._reserved_slots = max(0, self._reserved_slots - 1)
                        self.timeouts_total += 1
                        self._pool_cond.notify_all()
                    raise
                except Exception:
                    with self._pool_cond:
                        if reserved_for_start:
                            self._reserved_slots = max(0, self._reserved_slots - 1)
                        self._pool_cond.notify_all()
                    raise

            rpc_deadline = min(total_deadline, time.monotonic() + RPC_TIMEOUT_SECONDS)
            try:
                if rpc_deadline - time.monotonic() <= 0:
                    raise WorkerTimeoutError(f"ADI op {op} timed out: deadline exceeded")
                if getattr(worker, "supports_deadline", False):
                    resp = worker.request(op, deadline=rpc_deadline)
                else:
                    resp = worker.request(op)
                close_on_stop = False
                with self._pool_cond:
                    worker.last_used = time.monotonic()
                    worker.busy = False
                    if self._stop.is_set():
                        if self._workers.get(key) is worker:
                            self._workers.pop(key, None)
                            self._reserved_slots += 1
                            close_on_stop = True
                    elif self._workers.get(key) is worker:
                        self._workers.move_to_end(key)
                    self._pool_cond.notify_all()
                if close_on_stop:
                    self._close_workers_and_release([worker], force=True)
                return resp
            except WorkerTimeoutError:
                should_close = False
                with self._pool_cond:
                    worker.busy = False
                    if self._workers.get(key) is worker:
                        self._workers.pop(key, None)
                        self._reserved_slots += 1
                        should_close = True
                    self.timeouts_total += 1
                    self._pool_cond.notify_all()
                if should_close:
                    self._close_workers_and_release([worker], force=True)
                raise
            except ADIOperationError:
                # Business-level failure from a healthy worker: keep it pooled unless it died or shutting down.
                healthy = worker.alive() and not self._stop.is_set()
                should_close = False
                with self._pool_cond:
                    worker.busy = False
                    if healthy:
                        worker.last_used = time.monotonic()
                        if self._workers.get(key) is worker:
                            self._workers.move_to_end(key)
                    else:
                        if self._workers.get(key) is worker:
                            self._workers.pop(key, None)
                            self._reserved_slots += 1
                            should_close = True
                    self._pool_cond.notify_all()
                if should_close:
                    self._close_workers_and_release([worker], force=True)
                raise
            except Exception:
                should_close = False
                with self._pool_cond:
                    worker.busy = False
                    if self._workers.get(key) is worker:
                        self._workers.pop(key, None)
                        self._reserved_slots += 1
                        should_close = True
                    self._pool_cond.notify_all()
                if should_close:
                    self._close_workers_and_release([worker], force=True)
                raise

    def export_snapshot(self, key: str, *, deadline: float | None = None) -> dict:
        profile_dir = self.data_dir / key
        with self._lock_for(key, deadline=deadline):
            self._ensure_profile_clean_locked(key)
            self._stop_worker_for_key(key)
            raw, digest, file_count = _pack_profile_dir(profile_dir)
            return {
                "profile_key": key,
                "sha256": digest,
                "file_count": file_count,
                "size_bytes": len(raw),
                "archive_tgz_b64": base64.b64encode(raw).decode("ascii"),
            }

    def restore_snapshot(self, key: str, body: dict, *, deadline: float | None = None) -> dict:
        profile_dir = self.data_dir / key
        raw_tgz = base64.b64decode(body["archive_tgz_b64"], validate=True)
        expected_sha = str(body.get("sha256") or "").strip()
        with self._lock_for(key, deadline=deadline):
            self._ensure_profile_clean_locked(key)
            self._stop_worker_for_key(key)
            try:
                digest, file_count = _restore_profile_dir(
                    profile_dir,
                    raw_tgz,
                    expected_sha or None,
                    on_quarantine=lambda: self._quarantine_profile(key),
                )
            except Exception:
                if any(
                    entry.name.startswith(f".backup-{key}-")
                    for entry in self.data_dir.iterdir()
                ):
                    self._quarantine_profile(key)
                raise
            return {
                "profile_key": key,
                "sha256": digest,
                "file_count": file_count,
                "restored": True,
            }

    def delete_profile(self, key: str, *, deadline: float | None = None):
        profile_dir = self.data_dir / key
        with self._lock_for(key, deadline=deadline):
            self._ensure_profile_clean_locked(key)
            self._stop_worker_for_key(key)
            if profile_dir.is_symlink():
                profile_dir.unlink()
            elif profile_dir.exists():
                shutil.rmtree(profile_dir)
            if profile_dir.exists() or profile_dir.is_symlink():
                raise OSError(f"failed to delete profile directory: {key}")


class BoundedThreadingHTTPServer(ThreadingHTTPServer):
    """ThreadingHTTPServer with bounded accept backlog and max concurrent handler threads."""

    allow_reuse_address = True
    daemon_threads = True
    request_queue_size = HTTP_REQUEST_QUEUE_SIZE

    def __init__(
        self,
        server_address,
        RequestHandlerClass,
        bind_and_activate: bool = True,
        *,
        max_workers: int = MAX_HTTP_CONCURRENCY,
        request_queue_size: int | None = None,
        slot_wait_timeout: float | None = None,
    ):
        if request_queue_size is not None:
            self.request_queue_size = max(1, int(request_queue_size))
        self.max_workers = max(1, int(max_workers))
        self.slot_wait_timeout = (
            QUEUE_TIMEOUT_SECONDS if slot_wait_timeout is None else max(0.05, float(slot_wait_timeout))
        )
        # Leave room to parse a probe even when all business slots are busy.
        connection_limit = self.max_workers + 8
        self._conn_sem = threading.BoundedSemaphore(connection_limit)
        self._admission = threading.BoundedSemaphore(connection_limit - 1)
        self._work_sem = threading.BoundedSemaphore(self.max_workers)
        self._executor = ThreadPoolExecutor(
            max_workers=connection_limit,
            thread_name_prefix="sidecar-http",
        )
        self._closing = threading.Event()
        self.active_requests = 0
        self.peak_active_requests = 0
        self._active_lock = threading.Lock()
        super().__init__(server_address, RequestHandlerClass, bind_and_activate=bind_and_activate)

    def acquire_work(self) -> bool:
        if not self._admission.acquire(blocking=False):
            return False
        deadline = time.monotonic() + self.slot_wait_timeout
        while not self._closing.is_set():
            rem = deadline - time.monotonic()
            if rem <= 0:
                break
            if self._work_sem.acquire(timeout=min(0.1, rem)):
                with self._active_lock:
                    self.active_requests += 1
                    self.peak_active_requests = max(self.peak_active_requests, self.active_requests)
                return True
        self._admission.release()
        return False

    def release_work(self) -> None:
        with self._active_lock:
            self.active_requests -= 1
        self._work_sem.release()
        self._admission.release()

    def _run_request_bounded(self, request, client_address) -> None:
        try:
            self.process_request_thread(request, client_address)
        finally:
            self._conn_sem.release()

    def process_request(self, request, client_address) -> None:
        if not self._conn_sem.acquire(blocking=False):
            try:
                request.settimeout(2.0)
                request.sendall(
                    b"HTTP/1.1 503 Service Unavailable\r\n"
                    b"Content-Type: application/json\r\n"
                    b"Cache-Control: no-store\r\n"
                    b"Content-Length: 23\r\n"
                    b"Connection: close\r\n\r\n"
                    b'{"error":"server_busy"}'
                )
            except Exception:
                pass
            self.shutdown_request(request)
            return
        try:
            self._executor.submit(self._run_request_bounded, request, client_address)
        except RuntimeError:
            self._conn_sem.release()
            self.shutdown_request(request)

    def shutdown(self) -> None:
        self._closing.set()
        super().shutdown()

    def server_close(self) -> None:
        self._closing.set()
        try:
            self._executor.shutdown(wait=False, cancel_futures=True)
        except Exception:
            pass
        super().server_close()


MANAGER: SidecarManager | None = None
SAP_WORKER: SAPSignerPool | SAPSignerWorker = DEFAULT_SAP_WORKER


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def setup(self):
        super().setup()
        self._served_requests = 0
        try:
            self.request.settimeout(HTTP_IO_TIMEOUT_SECONDS)
        except Exception:
            pass

    def log_message(self, fmt, *args):
        return

    def handle_one_request(self):
        self._work_acquired = False
        self._auth_checked = False
        self._body_consumed = False
        if getattr(self, "_served_requests", 0) > 0:
            # Idle keep-alive wait: tighten the read timeout so idle sockets do not pin connection slots.
            try:
                self.request.settimeout(HTTP_KEEPALIVE_IDLE_SECONDS)
            except Exception:
                pass
        try:
            super().handle_one_request()
        finally:
            self._served_requests = getattr(self, "_served_requests", 0) + 1
            if self._work_acquired:
                self.server.release_work()

    def _has_unread_request_body(self) -> bool:
        if getattr(self, "_body_consumed", False):
            return False
        headers = getattr(self, "headers", None)
        if headers is None:
            return False
        if headers.get("Transfer-Encoding"):
            return True
        raw_cl = headers.get("Content-Length")
        if raw_cl is None or raw_cl == "":
            return False
        return raw_cl.strip() != "0"

    def parse_request(self):
        # Request line received: restore the full I/O timeout for headers/body/handler work.
        try:
            self.request.settimeout(HTTP_IO_TIMEOUT_SECONDS)
        except Exception:
            pass
        if not super().parse_request():
            return False
        if self.command == "GET" and self.path == "/healthz":
            self.close_connection = True
            return True
        # Authenticate BEFORE acquiring a worker slot so unauthenticated floods cannot exhaust _work_sem.
        if not self._check_auth():
            return False
        if isinstance(self.server, BoundedThreadingHTTPServer):
            self._work_acquired = self.server.acquire_work()
            if not self._work_acquired:
                self.close_connection = True
                self._send_json(503, {"error": "server_busy"})
                return False
        return True

    def _conn_slots_low(self) -> bool:
        """True when the server's connection semaphore has <= HTTP_CONN_LOW_WATERMARK free slots."""
        sem = getattr(self.server, "_conn_sem", None)
        if sem is None:
            return False
        # BoundedSemaphore has no public counter; _value is the free-slot count.
        free = getattr(sem, "_value", None)
        return isinstance(free, int) and free <= HTTP_CONN_LOW_WATERMARK

    def _send_json(self, code: int, data: dict):
        if code >= 400 and self._has_unread_request_body():
            self.close_connection = True
        raw = json.dumps(data, separators=(",", ":")).encode("utf-8")
        try:
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Cache-Control", "no-store")
            self.send_header("Content-Length", str(len(raw)))
            if not self.close_connection and self._conn_slots_low():
                self.close_connection = True
            if self.close_connection:
                self.send_header("Connection", "close")
            self.end_headers()
            self.wfile.write(raw)
        except (BrokenPipeError, ConnectionResetError):
            self.close_connection = True
            return

    def _check_auth(self) -> bool:
        if getattr(self, "_auth_checked", False):
            return True
        token = SHARED_TOKEN
        if len(token) < MIN_TOKEN_LENGTH:
            self._send_json(503, {"error": "sidecar_token_not_configured"})
            return False
        provided = self.headers.get("X-Sidecar-Token", "")
        if not hmac.compare_digest(provided, token):
            self._send_json(401, {"error": "unauthorized"})
            return False
        self._auth_checked = True
        return True

    def _read_body(self, limit: int = 65536, deadline: float | None = None) -> dict:
        if self.headers.get("Transfer-Encoding"):
            self.close_connection = True
            raise ValueError("unsupported transfer-encoding")
        if deadline is not None:
            rem = deadline - time.monotonic()
            if rem <= 0:
                self.close_connection = True
                raise TimeoutError("request body read deadline exceeded")
            try:
                self.request.settimeout(min(HTTP_IO_TIMEOUT_SECONDS, rem))
            except Exception:
                pass
        try:
            length = int(self.headers.get("Content-Length") or "0")
        except ValueError as exc:
            self.close_connection = True
            raise ValueError("invalid body length") from exc
        if length <= 0 or length > limit:
            self.close_connection = True
            raise ValueError("invalid body length")
        raw = self.rfile.read(length)
        if len(raw) != length:
            self.close_connection = True
            raise ValueError("truncated request body")
        self._body_consumed = True
        return json.loads(raw.decode("utf-8"))

    def _handle_route_error(
        self,
        exc: Exception,
        *,
        allow_not_found: bool = False,
        allow_key_error: bool = False,
        key_error_prefix: str = "",
        allow_value_error: bool = True,
        allow_timeout: bool = True,
        fallback_error: str | None = None,
        sanitize_nac: bool = False,
        extra_fields: dict | None = None,
    ) -> None:
        def _err_body(message: str) -> dict:
            payload: dict = {"error": message}
            if extra_fields:
                payload.update(extra_fields)
            return payload

        if isinstance(exc, (BrokenPipeError, ConnectionResetError)):
            self.close_connection = True
            return
        if allow_not_found and isinstance(exc, FileNotFoundError):
            self._send_json(404, _err_body("profile not found"))
            return
        if allow_key_error and isinstance(exc, KeyError):
            msg = f"{key_error_prefix}{exc}" if key_error_prefix else str(exc)
            self._send_json(400, _err_body(msg))
            return
        if allow_value_error and isinstance(exc, (StoreRequestRejectedError, ValueError)):
            self._send_json(400, _err_body(str(exc)))
            return
        if isinstance(exc, (PoolBusyError, StoreBusyError)):
            self._send_json(503, _err_body(str(exc)))
            return
        if allow_timeout and isinstance(exc, (WorkerTimeoutError, StoreTimeoutError, TimeoutError)):
            self._send_json(504, _err_body(str(exc)))
            return
        if isinstance(exc, StoreTransportError):
            self._send_json(502, _err_body(str(exc)))
            return
        if sanitize_nac:
            self._send_json(502, _err_body(_sanitize_nac_stderr(str(exc))))
            return
        self._send_json(502, _err_body(fallback_error if fallback_error is not None else str(exc)))

    def do_GET(self):
        req_start = time.monotonic()
        if self.path == "/healthz":
            nac_health = _nac_health_status()
            self._send_json(
                200,
                {
                    "status": "ok",
                    "node_instance_id": NODE_INSTANCE_ID,
                    "content_hash": EXPECTED_CONTENT_HASH,
                    "token_configured": len(SHARED_TOKEN) >= MIN_TOKEN_LENGTH,
                    "nac_mode": nac_health["nac_mode"],
                    "nac_ready": nac_health["nac_ready"],
                },
            )
            return
        if not self._check_auth():
            return
        if self.path == "/v1/diagnostics":
            self._send_json(200, MANAGER.diagnostics())
            return
        parts = [p for p in self.path.split("/") if p]
        if len(parts) == 4 and parts[0] == "v1" and parts[1] == "profiles" and PROFILE_KEY_RE.match(parts[2]) and parts[3] == "snapshot":
            snap_deadline = req_start + QUEUE_TIMEOUT_SECONDS + HTTP_IO_TIMEOUT_SECONDS
            try:
                self._send_json(200, MANAGER.export_snapshot(parts[2], deadline=snap_deadline))
            except Exception as exc:
                self._handle_route_error(exc, allow_not_found=True, allow_timeout=False)
            return
        self._send_json(404, {"error": "not found"})

    def do_PUT(self):
        req_start = time.monotonic()
        if not self._check_auth():
            return
        parts = [p for p in self.path.split("/") if p]
        if len(parts) == 4 and parts[0] == "v1" and parts[1] == "profiles" and PROFILE_KEY_RE.match(parts[2]) and parts[3] == "snapshot":
            snap_deadline = req_start + QUEUE_TIMEOUT_SECONDS + HTTP_IO_TIMEOUT_SECONDS
            try:
                body = self._read_body(limit=MAX_REQUEST_BODY_BYTES, deadline=snap_deadline)
                self._send_json(200, MANAGER.restore_snapshot(parts[2], body, deadline=snap_deadline))
            except Exception as exc:
                self._handle_route_error(exc, allow_key_error=True)
            return
        self._send_json(404, {"error": "not found"})

    def do_POST(self):
        req_start = time.monotonic()
        if not self._check_auth():
            return
        parts = [p for p in self.path.split("/") if p]
        if parts == ["v1", "store", "http"]:
            store_deadline = req_start + HTTP_IO_TIMEOUT_SECONDS + 45.0
            try:
                body = self._read_body(limit=MAX_STORE_HTTP_JSON_BYTES, deadline=store_deadline)
                resolve_proxy_chain(body, default_proxy=EGRESS_PROXY, default_upstream_proxy=UPSTREAM_PROXY)
                self._send_json(
                    200,
                    execute_store_http(
                        body,
                        default_proxy=EGRESS_PROXY,
                        default_upstream_proxy=UPSTREAM_PROXY,
                        deadline=store_deadline,
                    ),
                )
            except Exception as exc:
                self._handle_route_error(exc, fallback_error="store_transport_failed")
            return
        if parts == ["v1", "store", "sap-sign"]:
            sap_deadline = req_start + HTTP_IO_TIMEOUT_SECONDS + 45.0
            try:
                body = self._read_body(limit=MAX_STORE_HTTP_JSON_BYTES, deadline=sap_deadline)
                resolve_proxy_chain(body, default_proxy=EGRESS_PROXY, default_upstream_proxy=UPSTREAM_PROXY)
                self._send_json(
                    200,
                    SAP_WORKER.sign(
                        body,
                        default_proxy=EGRESS_PROXY,
                        default_upstream_proxy=UPSTREAM_PROXY,
                        deadline=sap_deadline,
                    ),
                )
            except Exception as exc:
                self._handle_route_error(exc, fallback_error="sap_sign_failed")
            return
        if len(parts) == 4 and parts[0] == "v1" and parts[1] == "accounts" and parts[3] == "nac":
            account_key = parts[2]
            if not ACCOUNT_KEY_RE.match(account_key):
                self._send_json(400, {"error": "invalid account_key"})
                return
            nac_deadline = req_start + NAC_TIMEOUT_SECONDS + 5.0
            try:
                content_len = int(self.headers.get("Content-Length") or "0")
                body = self._read_body(deadline=nac_deadline) if content_len > 0 else {}
                rem = max(1.0, nac_deadline - time.monotonic())
                self._send_json(
                    200,
                    generate_account_nac(
                        account_key,
                        body,
                        timeout=rem,
                        reclaim_bridge_capacity=(
                            MANAGER.evict_idle_workers_for_bridge_capacity
                            if MANAGER is not None
                            else None
                        ),
                    ),
                )
            except Exception as exc:
                self._handle_route_error(exc, sanitize_nac=True)
            return
        if len(parts) != 4 or parts[0] != "v1" or parts[1] != "profiles" or not PROFILE_KEY_RE.match(parts[2]):
            self._send_json(404, {"error": "not found"})
            return
        key, action = parts[2], parts[3]
        try:
            if action == "provision-aps":
                op_deadline = req_start + QUEUE_TIMEOUT_SECONDS + PROVISION_TIMEOUT_SECONDS
                body = self._read_body(deadline=op_deadline)
                self._send_json(200, MANAGER.provision_aps(key, body, deadline=op_deadline))
            elif action == "headers":
                op_deadline = req_start + QUEUE_TIMEOUT_SECONDS + INIT_TIMEOUT_SECONDS + RPC_TIMEOUT_SECONDS
                body = self._read_body(deadline=op_deadline)
                resp = MANAGER.adi_op(key, "headers", body, deadline=op_deadline)
                self._send_json(200, {"device_id": resp["device_id"], "headers": resp["headers"]})
            elif action == "code":
                op_deadline = req_start + QUEUE_TIMEOUT_SECONDS + INIT_TIMEOUT_SECONDS + RPC_TIMEOUT_SECONDS
                body = self._read_body(deadline=op_deadline)
                resp = MANAGER.adi_op(key, "code", body, deadline=op_deadline)
                self._send_json(200, {"device_id": resp["device_id"], "code": resp["code"]})
            else:
                self._send_json(404, {"error": "not found"})
        except Exception as exc:
            extra_fields = None
            if action == "provision-aps":
                mutated = getattr(exc, "profile_mutated", None)
                if isinstance(mutated, bool):
                    extra_fields = {"profile_mutated": mutated}
            self._handle_route_error(
                exc,
                allow_key_error=True,
                key_error_prefix="missing field: ",
                extra_fields=extra_fields,
            )

    def do_DELETE(self):
        req_start = time.monotonic()
        if not self._check_auth():
            return
        parts = [p for p in self.path.split("/") if p]
        if len(parts) != 3 or parts[0] != "v1" or parts[1] != "profiles" or not PROFILE_KEY_RE.match(parts[2]):
            self._send_json(404, {"error": "not found"})
            return
        del_deadline = req_start + QUEUE_TIMEOUT_SECONDS
        try:
            MANAGER.delete_profile(parts[2], deadline=del_deadline)
        except Exception as exc:
            self._handle_route_error(exc, allow_value_error=False, allow_timeout=False)
            return
        try:
            self.send_response(204)
            self.send_header("Content-Length", "0")
            if self._has_unread_request_body():
                self.close_connection = True
                self.send_header("Connection", "close")
            self.end_headers()
        except (BrokenPipeError, ConnectionResetError):
            self.close_connection = True
            return


def main():
    global MANAGER
    verify_and_record_library(LIBRARY_PATH)
    if not pathlib.Path(FENCE_PATH).is_file():
        raise RuntimeError("libfence.so missing")
    MANAGER = SidecarManager()
    host, port_str = LISTEN_ADDR.rsplit(":", 1)
    server = BoundedThreadingHTTPServer((host, int(port_str)), Handler)

    def handle_signal(*_):
        threading.Thread(target=server.shutdown, daemon=True).start()

    signal.signal(signal.SIGTERM, handle_signal)
    signal.signal(signal.SIGINT, handle_signal)
    try:
        server.serve_forever()
    finally:
        NAC_WORKER_POOL.close()
        SAP_WORKER.close()
        MANAGER.close_all()
        DEFAULT_SOCKS_BRIDGE_POOL.close_all()
        server.server_close()


if __name__ == "__main__":
    main()
