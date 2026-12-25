"""Bounded OpenSSL HTTP/1.1 raw pass-through transport for Apple Store endpoints.

Preserves exact signed/unsigned request bytes, multi-value Set-Cookie headers,
and per-account HTTP/HTTPS/SOCKS5 proxy isolation without automatic redirects
or implicit Accept-Encoding injection.
"""
from __future__ import annotations

import atexit
import base64
from collections import OrderedDict
import hashlib
import hmac
import http.client
import ipaddress
import os
import re
import secrets
import select
import selectors
import socket
import socketserver
import ssl
import threading
import time
from typing import Callable
from urllib.parse import unquote, urlsplit

ProxySpec = tuple[str, str, int, str, str]

# Pod IDs 1..65535 (decimal without leading zeros; excludes 0 and >65535).
STORE_BUY_POD_RE = re.compile(
    r"^p(?:[1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5])-buy\.itunes\.apple\.com\Z",
    re.IGNORECASE,
)
ALLOWED_STORE_HOSTS = frozenset(
    {
        "init.itunes.apple.com",
        "auth.itunes.apple.com",
        "buy.itunes.apple.com",
        "speedysub.itunes.apple.com",
        "fpinit.itunes.apple.com",
        "s.mzstatic.com",
    }
)
ALLOWED_STORE_METHODS = frozenset({"GET", "POST", "HEAD"})
HEADER_NAME_RE = re.compile(r"^[!#$%&'*+\-.^_`|~0-9A-Za-z]{1,128}\Z")
BLOCKED_REQUEST_HEADERS = frozenset(
    {
        "host",
        "content-length",
        "transfer-encoding",
        "connection",
        "keep-alive",
        "proxy-authorization",
        "proxy-connection",
        "upgrade",
    }
)
STRIPPED_RESPONSE_HEADERS = frozenset(
    {
        "content-length",
        "transfer-encoding",
        "connection",
        "keep-alive",
    }
)

STORE_MAX_REQ_BODY_BYTES = 512 * 1024
STORE_MAX_RESP_BODY_BYTES = 2 * 1024 * 1024
STORE_DEFAULT_TIMEOUT_SEC = 20.0
STORE_MIN_TIMEOUT_SEC = 2.0
STORE_MAX_TIMEOUT_SEC = 45.0
MAX_STORE_CONCURRENCY = 16

MAX_SOCKS_BRIDGES = max(1, min(512, int(os.environ.get("SIDECAR_MAX_SOCKS_BRIDGES", "64"))))
SOCKS_BRIDGE_IDLE_TTL_SEC = max(5.0, float(os.environ.get("SIDECAR_SOCKS_BRIDGE_IDLE_TTL_SEC", "60")))

STORE_MAX_IDLE_CONNS = max(1, min(256, int(os.environ.get("SIDECAR_STORE_MAX_IDLE_CONNS", "64"))))
STORE_MAX_IDLE_PER_KEY = max(1, min(16, int(os.environ.get("SIDECAR_STORE_MAX_IDLE_PER_KEY", "2"))))
STORE_CONN_IDLE_TTL_SEC = max(1.0, float(os.environ.get("SIDECAR_STORE_CONN_IDLE_TTL_SEC", "30")))

_STORE_SEM = threading.BoundedSemaphore(MAX_STORE_CONCURRENCY)


class StoreRequestRejectedError(ValueError):
    """Raised when URL, method, headers, body, or proxy fail strict validation."""


class StoreBusyError(RuntimeError):
    """Raised when concurrent Store HTTP requests or bridge slots exceed the sidecar limit."""


class StoreTimeoutError(TimeoutError):
    """Raised when upstream Store or proxy I/O exceeds the request timeout."""


class StoreTransportError(RuntimeError):
    """Raised on upstream network, TLS, or HTTP protocol failures."""


def _remaining_seconds(deadline: float | None, fallback: float) -> float:
    if deadline is None:
        return max(0.001, fallback)
    rem = deadline - time.monotonic()
    if rem <= 0:
        raise StoreTimeoutError("store_transport_timeout")
    return min(fallback, rem) if fallback > 0 else rem


def validate_store_url(raw_url: str) -> tuple[str, int, str]:
    if not isinstance(raw_url, str) or not raw_url.strip() or len(raw_url) > 4096:
        raise StoreRequestRejectedError("unsupported_store_endpoint")
    parsed = urlsplit(raw_url.strip())
    if parsed.scheme.lower() != "https" or parsed.username or parsed.password or parsed.fragment:
        raise StoreRequestRejectedError("unsupported_store_endpoint")
    host = (parsed.hostname or "").lower()
    if not host:
        raise StoreRequestRejectedError("unsupported_store_endpoint")
    try:
        port = parsed.port
    except ValueError as exc:
        raise StoreRequestRejectedError("unsupported_store_endpoint") from exc
    if port not in (None, 443):
        raise StoreRequestRejectedError("unsupported_store_endpoint")
    if host not in ALLOWED_STORE_HOSTS and not STORE_BUY_POD_RE.fullmatch(host):
        raise StoreRequestRejectedError("unsupported_store_endpoint")
    path = parsed.path or "/"
    if not path.startswith("/") or "\r" in path or "\n" in path or " " in path:
        raise StoreRequestRejectedError("unsupported_store_endpoint")
    if parsed.query:
        if "\r" in parsed.query or "\n" in parsed.query or " " in parsed.query:
            raise StoreRequestRejectedError("unsupported_store_endpoint")
        target = f"{path}?{parsed.query}"
    else:
        target = path
    return host, 443, target


def parse_proxy_url(raw_proxy: str) -> tuple[str, str, int, str, str] | None:
    raw = (raw_proxy or "").strip()
    if not raw:
        return None
    if len(raw) > 2048 or "\r" in raw or "\n" in raw:
        raise StoreRequestRejectedError("unsupported_store_proxy")
    parsed = urlsplit(raw)
    scheme = (parsed.scheme or "").lower()
    if scheme not in {"http", "https", "socks5", "socks5h"}:
        raise StoreRequestRejectedError("unsupported_store_proxy")
    if parsed.fragment or parsed.query or parsed.path not in {"", "/"}:
        raise StoreRequestRejectedError("unsupported_store_proxy")
    host = parsed.hostname or ""
    try:
        port = parsed.port
    except ValueError as exc:
        raise StoreRequestRejectedError("unsupported_store_proxy") from exc
    if not host or port is None or not (1 <= port <= 65535):
        raise StoreRequestRejectedError("unsupported_store_proxy")
    username = unquote(parsed.username) if parsed.username is not None else ""
    password = unquote(parsed.password) if parsed.password is not None else ""
    return scheme, host, port, username, password


def _normalize_headers(raw_headers) -> tuple[list[tuple[str, str]], bool]:
    if raw_headers is None:
        return [], False
    if not isinstance(raw_headers, dict) or len(raw_headers) > 64:
        raise StoreRequestRejectedError("invalid_store_headers")
    pairs: list[tuple[str, str]] = []
    has_accept_encoding = False
    for raw_name, raw_vals in raw_headers.items():
        if not isinstance(raw_name, str) or not HEADER_NAME_RE.fullmatch(raw_name):
            raise StoreRequestRejectedError("invalid_store_headers")
        lower = raw_name.lower()
        if lower in BLOCKED_REQUEST_HEADERS:
            continue
        if lower == "accept-encoding":
            has_accept_encoding = True
        if isinstance(raw_vals, str):
            values = [raw_vals]
        elif isinstance(raw_vals, list) and all(isinstance(v, str) for v in raw_vals):
            values = raw_vals
        else:
            raise StoreRequestRejectedError("invalid_store_headers")
        for val in values:
            if "\r" in val or "\n" in val or "\x00" in val or len(val) > 16384:
                raise StoreRequestRejectedError("invalid_store_headers")
            pairs.append((raw_name, val))
    return pairs, has_accept_encoding


def _recv_exact(sock: socket.socket, count: int, deadline: float | None = None) -> bytes:
    buf = bytearray()
    while len(buf) < count:
        if deadline is not None:
            sock.settimeout(_remaining_seconds(deadline, 45.0))
        chunk = sock.recv(count - len(buf))
        if not chunk:
            raise StoreTransportError("unexpected_eof_during_tunnel_handshake")
        buf.extend(chunk)
    return bytes(buf)


def _tunnel_http_connect(
    sock: socket.socket,
    target_host: str,
    target_port: int,
    username: str,
    password: str,
    deadline: float | None = None,
) -> bytes:
    cleaned_host = target_host.strip("[]")
    host_hdr = f"[{cleaned_host}]" if ":" in cleaned_host else cleaned_host
    authority = f"{host_hdr}:{target_port}"
    lines = [
        f"CONNECT {authority} HTTP/1.1",
        f"Host: {authority}",
        "Proxy-Connection: close",
    ]
    if username or password:
        token = base64.b64encode(f"{username}:{password}".encode("utf-8")).decode("ascii")
        lines.append(f"Proxy-Authorization: Basic {token}")
    payload = ("\r\n".join(lines) + "\r\n\r\n").encode("ascii")
    if deadline is not None:
        sock.settimeout(_remaining_seconds(deadline, 45.0))
    sock.sendall(payload)

    resp_buf = bytearray()
    while True:
        marker_idx = resp_buf.find(b"\r\n\r\n")
        if marker_idx != -1:
            if marker_idx > 16384:
                raise StoreTransportError("proxy_connect_header_too_large")
            break
        if len(resp_buf) > 16384:
            raise StoreTransportError("proxy_connect_header_too_large")
        if deadline is not None:
            sock.settimeout(_remaining_seconds(deadline, 45.0))
        chunk = sock.recv(4096)
        if not chunk:
            raise StoreTransportError("proxy_connect_closed")
        resp_buf.extend(chunk)

    header_end = marker_idx + 4
    raw_headers = bytes(resp_buf[:header_end])
    leftover = bytes(resp_buf[header_end:])

    status_line = raw_headers.split(b"\r\n", 1)[0].decode("iso-8859-1", errors="replace")
    parts = status_line.split()
    if len(parts) < 2 or not parts[1].isdigit() or not (200 <= int(parts[1]) < 300):
        raise StoreTransportError("proxy_connect_rejected")
    return leftover


def _tunnel_socks5(
    sock: socket.socket,
    target_host: str,
    target_port: int,
    username: str,
    password: str,
    deadline: float | None = None,
) -> None:
    cleaned_host = target_host.strip("[]")
    try:
        parsed_ip = ipaddress.ip_address(cleaned_host)
    except ValueError:
        parsed_ip = None
    if parsed_ip is None:
        if not cleaned_host:
            raise StoreRequestRejectedError("unsupported_store_endpoint")
        try:
            host_bytes = cleaned_host.encode("idna")
        except UnicodeError as exc:
            raise StoreRequestRejectedError("unsupported_store_endpoint") from exc
        if len(host_bytes) > 255:
            raise StoreRequestRejectedError("unsupported_store_endpoint")
        addr_part = bytes([0x03, len(host_bytes)]) + host_bytes
    elif isinstance(parsed_ip, ipaddress.IPv4Address):
        addr_part = bytes([0x01]) + parsed_ip.packed
    elif parsed_ip.ipv4_mapped is not None:
        addr_part = bytes([0x01]) + parsed_ip.ipv4_mapped.packed
    else:
        addr_part = bytes([0x04]) + parsed_ip.packed
    has_auth = bool(username or password)
    if deadline is not None:
        sock.settimeout(_remaining_seconds(deadline, 45.0))
    if has_auth:
        user_bytes = username.encode("utf-8")
        pass_bytes = password.encode("utf-8")
        if len(user_bytes) > 255 or len(pass_bytes) > 255:
            raise StoreRequestRejectedError("unsupported_store_proxy")
        sock.sendall(b"\x05\x02\x00\x02")
    else:
        sock.sendall(b"\x05\x01\x00")

    ver, method = _recv_exact(sock, 2, deadline=deadline)
    if ver != 0x05 or method == 0xFF:
        raise StoreTransportError("socks5_method_rejected")
    if method == 0x02:
        if not has_auth:
            raise StoreTransportError("socks5_auth_required")
        sock.sendall(
            bytes([0x01, len(user_bytes)]) + user_bytes + bytes([len(pass_bytes)]) + pass_bytes
        )
        auth_ver, auth_status = _recv_exact(sock, 2, deadline=deadline)
        if auth_ver != 0x01 or auth_status != 0x00:
            raise StoreTransportError("socks5_auth_failed")
    elif method != 0x00:
        raise StoreTransportError("socks5_unsupported_method")

    req = bytes([0x05, 0x01, 0x00]) + addr_part + target_port.to_bytes(2, "big")
    if deadline is not None:
        sock.settimeout(_remaining_seconds(deadline, 45.0))
    sock.sendall(req)
    rep_ver, rep_code, _rsv, atyp = _recv_exact(sock, 4, deadline=deadline)
    if rep_ver != 0x05 or rep_code != 0x00:
        raise StoreTransportError("socks5_connect_rejected")
    if atyp == 0x01:
        _recv_exact(sock, 4 + 2, deadline=deadline)
    elif atyp == 0x03:
        addr_len = _recv_exact(sock, 1, deadline=deadline)[0]
        _recv_exact(sock, addr_len + 2, deadline=deadline)
    elif atyp == 0x04:
        _recv_exact(sock, 16 + 2, deadline=deadline)
    else:
        raise StoreTransportError("socks5_invalid_address_type")


def _default_tls_context() -> ssl.SSLContext:
    ctx = ssl.create_default_context()
    ctx.minimum_version = ssl.TLSVersion.TLSv1_2
    ctx.set_alpn_protocols(["http/1.1"])
    return ctx


def _default_proxy_tls_context() -> ssl.SSLContext:
    ctx = ssl.create_default_context()
    ctx.minimum_version = ssl.TLSVersion.TLSv1_2
    return ctx


def _poll_wait_fd(sock_or_fd, events: int, timeout: float) -> bool:
    """Wait on a single socket or file descriptor using select.poll() (no 1024 FD limit)."""
    fd = sock_or_fd if isinstance(sock_or_fd, int) else sock_or_fd.fileno()
    if fd < 0:
        return False
    poller = select.poll()
    poller.register(fd, events)
    timeout_ms = 0 if timeout <= 0 else max(1, int(timeout * 1000))
    return bool(poller.poll(timeout_ms))


def _nonblocking_sendall(sock: socket.socket, data: bytes, deadline: float) -> None:
    view = memoryview(data)
    sent_total = 0
    while sent_total < len(view):
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise TimeoutError("relay write deadline exceeded")
        try:
            n = sock.send(view[sent_total:])
            if n <= 0:
                raise OSError("socket closed during send")
            sent_total += n
        except ssl.SSLWantWriteError:
            _poll_wait_fd(sock, select.POLLOUT, min(0.25, remaining))
        except ssl.SSLWantReadError:
            _poll_wait_fd(sock, select.POLLIN, min(0.25, remaining))
        except BlockingIOError:
            _poll_wait_fd(sock, select.POLLOUT, min(0.25, remaining))


def _proxy_spec_digest(specs: list[ProxySpec]) -> str:
    """Hash normalized proxy chain specs so credentials never appear in keys or logs."""
    if not specs:
        return "direct"
    h = hashlib.sha256()
    for scheme, host, port, user, pwd in specs:
        h.update(f"{scheme}|{host.lower()}|{port}|{user}|{pwd}\x00".encode("utf-8"))
    return h.hexdigest()


def _pump_socketpair_tls_tunnel(
    relay_sock: socket.socket,
    outer_sock: socket.socket,
    deadline: float,
    initial_from_outer: bytes = b"",
    idle_timeout: float | None = None,
) -> None:
    """Relay bytes between inner raw socketpair end and outer proxy socket (e.g. SSLSocket)."""
    sel: selectors.BaseSelector | None = None
    try:
        relay_sock.setblocking(False)
        outer_sock.setblocking(False)
        active_deadline = deadline
        if idle_timeout is not None:
            active_deadline = max(active_deadline, time.monotonic() + idle_timeout)
        if initial_from_outer:
            _nonblocking_sendall(relay_sock, initial_from_outer, active_deadline)

        sel = selectors.DefaultSelector()
        open_readers: list[socket.socket] = [relay_sock, outer_sock]
        for s in open_readers:
            sel.register(s, selectors.EVENT_READ)
        is_outer_ssl = isinstance(outer_sock, ssl.SSLSocket)
        while open_readers:
            remaining = active_deadline - time.monotonic()
            if remaining <= 0:
                break

            readable: list[socket.socket] = []
            if is_outer_ssl and outer_sock in open_readers and outer_sock.pending() > 0:
                readable.append(outer_sock)
                if relay_sock in open_readers and _poll_wait_fd(relay_sock, select.POLLIN, 0.0):
                    readable.append(relay_sock)
            else:
                events = sel.select(timeout=min(0.5, remaining))
                for key, _mask in events:
                    readable.append(key.fileobj)

            if not readable:
                continue

            for src in readable:
                if src not in open_readers:
                    continue
                dst = outer_sock if src is relay_sock else relay_sock
                try:
                    data = src.recv(16384)
                except (ssl.SSLWantReadError, BlockingIOError):
                    continue
                except ssl.SSLWantWriteError:
                    rem = active_deadline - time.monotonic()
                    if rem > 0:
                        _poll_wait_fd(src, select.POLLOUT, min(0.2, rem))
                    continue
                except ssl.SSLZeroReturnError:
                    data = b""
                except OSError:
                    data = b""

                if not data:
                    open_readers.remove(src)
                    try:
                        sel.unregister(src)
                    except Exception:
                        pass
                    try:
                        if isinstance(dst, ssl.SSLSocket):
                            socket.socket.shutdown(dst, socket.SHUT_WR)
                        else:
                            dst.shutdown(socket.SHUT_WR)
                    except OSError:
                        pass
                    continue

                if idle_timeout is not None:
                    active_deadline = time.monotonic() + idle_timeout
                _nonblocking_sendall(dst, data, active_deadline)
    except Exception:
        pass
    finally:
        if sel is not None:
            try:
                sel.close()
            except Exception:
                pass
        for s in (relay_sock, outer_sock):
            try:
                s.close()
            except Exception:
                pass


def _tunnel_one_hop(
    raw_sock: socket.socket,
    proxy_spec: ProxySpec,
    next_host: str,
    next_port: int,
    timeout_sec: float,
    effective_deadline: float,
    proxy_tls_context_factory: Callable[[], ssl.SSLContext],
    relay_idle_timeout: float,
) -> socket.socket:
    """Advance an already-connected proxy socket through one hop to (next_host, next_port)."""
    scheme, p_host, _p_port, p_user, p_pass = proxy_spec
    raw_sock.settimeout(_remaining_seconds(effective_deadline, timeout_sec))

    if scheme == "https":
        proxy_ctx = proxy_tls_context_factory()
        tls_proxy_sock = proxy_ctx.wrap_socket(raw_sock, server_hostname=p_host)
        tls_proxy_sock.settimeout(_remaining_seconds(effective_deadline, timeout_sec))
        leftover = _tunnel_http_connect(
            tls_proxy_sock,
            next_host,
            next_port,
            p_user,
            p_pass,
            deadline=effective_deadline,
        )
        inner_raw, relay_sock = socket.socketpair()
        pump_deadline = max(effective_deadline, time.monotonic() + max(1.0, relay_idle_timeout))
        pump = threading.Thread(
            target=_pump_socketpair_tls_tunnel,
            args=(relay_sock, tls_proxy_sock, pump_deadline, leftover, relay_idle_timeout),
            name="https-proxy-tls-relay",
            daemon=True,
        )
        pump.start()
        return inner_raw

    if scheme == "http":
        leftover = _tunnel_http_connect(
            raw_sock,
            next_host,
            next_port,
            p_user,
            p_pass,
            deadline=effective_deadline,
        )
        if leftover:
            inner_raw, relay_sock = socket.socketpair()
            pump_deadline = max(effective_deadline, time.monotonic() + max(1.0, relay_idle_timeout))
            pump = threading.Thread(
                target=_pump_socketpair_tls_tunnel,
                args=(relay_sock, raw_sock, pump_deadline, leftover, relay_idle_timeout),
                name="http-proxy-leftover-relay",
                daemon=True,
            )
            pump.start()
            return inner_raw
        return raw_sock

    _tunnel_socks5(
        raw_sock,
        next_host,
        next_port,
        p_user,
        p_pass,
        deadline=effective_deadline,
    )
    return raw_sock


def _dial_tcp_via_proxies(
    target_host: str,
    target_port: int,
    proxy_specs: list[ProxySpec],
    timeout_sec: float,
    *,
    proxy_tls_context_factory: Callable[[], ssl.SSLContext] = _default_proxy_tls_context,
    deadline: float | None = None,
    relay_idle_timeout: float = 75.0,
) -> socket.socket:
    """Open a TCP stream to (target_host, target_port) directly or through 1..N chained proxies."""
    effective_deadline = deadline if deadline is not None else (time.monotonic() + timeout_sec)
    raw_sock: socket.socket | None = None
    try:
        if not proxy_specs:
            conn_timeout = _remaining_seconds(effective_deadline, timeout_sec)
            return socket.create_connection((target_host, target_port), timeout=conn_timeout)

        first_host, first_port = proxy_specs[0][1], proxy_specs[0][2]
        conn_timeout = _remaining_seconds(effective_deadline, timeout_sec)
        raw_sock = socket.create_connection((first_host, first_port), timeout=conn_timeout)
        for idx, spec in enumerate(proxy_specs):
            if idx + 1 < len(proxy_specs):
                next_host, next_port = proxy_specs[idx + 1][1], proxy_specs[idx + 1][2]
            else:
                next_host, next_port = target_host, target_port
            raw_sock = _tunnel_one_hop(
                raw_sock,
                spec,
                next_host,
                next_port,
                timeout_sec,
                effective_deadline,
                proxy_tls_context_factory,
                relay_idle_timeout,
            )
        raw_sock.settimeout(_remaining_seconds(effective_deadline, timeout_sec))
        return raw_sock
    except (StoreTimeoutError, socket.timeout, TimeoutError) as exc:
        if raw_sock is not None:
            try:
                raw_sock.close()
            except Exception:
                pass
        if isinstance(exc, StoreTimeoutError):
            raise
        raise StoreTimeoutError("store_transport_timeout") from exc
    except StoreRequestRejectedError:
        if raw_sock is not None:
            try:
                raw_sock.close()
            except Exception:
                pass
        raise
    except Exception as exc:
        if raw_sock is not None:
            try:
                raw_sock.close()
            except Exception:
                pass
        if isinstance(exc, StoreTransportError):
            raise
        raise StoreTransportError("store_dial_failed") from exc


def _dial_store_tls(
    target_host: str,
    target_port: int,
    proxy_spec: ProxySpec | None,
    timeout_sec: float,
    tls_context_factory: Callable[[], ssl.SSLContext] = _default_tls_context,
    *,
    proxy_tls_context_factory: Callable[[], ssl.SSLContext] = _default_proxy_tls_context,
    deadline: float | None = None,
    upstream_proxy_spec: ProxySpec | None = None,
    relay_idle_timeout: float | None = None,
) -> ssl.SSLSocket:
    effective_deadline = deadline if deadline is not None else (time.monotonic() + timeout_sec)
    eff_relay_idle = (
        float(relay_idle_timeout)
        if relay_idle_timeout is not None
        else max(timeout_sec, STORE_CONN_IDLE_TTL_SEC + 15.0)
    )
    proxy_specs = [spec for spec in (upstream_proxy_spec, proxy_spec) if spec is not None]
    raw_sock: socket.socket | None = None
    try:
        raw_sock = _dial_tcp_via_proxies(
            target_host,
            target_port,
            proxy_specs,
            timeout_sec,
            proxy_tls_context_factory=proxy_tls_context_factory,
            deadline=effective_deadline,
            relay_idle_timeout=eff_relay_idle,
        )
        raw_sock.settimeout(_remaining_seconds(effective_deadline, timeout_sec))
        ctx = tls_context_factory()
        tls_sock = ctx.wrap_socket(raw_sock, server_hostname=target_host)
        tls_sock.settimeout(_remaining_seconds(effective_deadline, timeout_sec))
        return tls_sock
    except (StoreTimeoutError, socket.timeout, TimeoutError) as exc:
        if raw_sock is not None:
            try:
                raw_sock.close()
            except Exception:
                pass
        if isinstance(exc, StoreTimeoutError):
            raise
        raise StoreTimeoutError("store_transport_timeout") from exc
    except StoreRequestRejectedError:
        if raw_sock is not None:
            try:
                raw_sock.close()
            except Exception:
                pass
        raise
    except Exception as exc:
        if raw_sock is not None:
            try:
                raw_sock.close()
            except Exception:
                pass
        if isinstance(exc, StoreTransportError):
            raise
        raise StoreTransportError("store_dial_failed") from exc


def _is_idle_socket_healthy(sock: socket.socket | None) -> bool:
    if sock is None:
        return False
    try:
        if isinstance(sock, ssl.SSLSocket) and sock.pending() > 0:
            return False
        fd = sock.fileno()
        if fd < 0:
            return False
        poller = select.poll()
        poller.register(fd, select.POLLIN | select.POLLERR | select.POLLHUP | select.POLLNVAL)
        if poller.poll(0):
            return False
        return True
    except Exception:
        return False


class _StoreHTTPConnectionPool:
    """Bounded per-(account, proxy-chain, host, port) keep-alive connection pool with idle TTL."""

    def __init__(
        self,
        max_total: int = STORE_MAX_IDLE_CONNS,
        max_per_key: int = STORE_MAX_IDLE_PER_KEY,
        idle_ttl_sec: float = STORE_CONN_IDLE_TTL_SEC,
    ) -> None:
        self.max_total = max(1, int(max_total))
        self.max_per_key = max(1, int(max_per_key))
        self.idle_ttl_sec = max(0.0, float(idle_ttl_sec))
        self._lock = threading.Lock()
        self._buckets: OrderedDict[tuple, list[tuple[http.client.HTTPConnection, float]]] = OrderedDict()
        self._total = 0

    @staticmethod
    def _close_quietly(conns: list[http.client.HTTPConnection]) -> None:
        for conn in conns:
            try:
                conn.close()
            except Exception:
                pass

    def _evict_expired_locked(self, now: float) -> list[http.client.HTTPConnection]:
        stale: list[http.client.HTTPConnection] = []
        for key in list(self._buckets.keys()):
            items = self._buckets[key]
            kept: list[tuple[http.client.HTTPConnection, float]] = []
            for conn, ts in items:
                if (now - ts) >= self.idle_ttl_sec:
                    stale.append(conn)
                    self._total = max(0, self._total - 1)
                else:
                    kept.append((conn, ts))
            if kept:
                self._buckets[key] = kept
            else:
                self._buckets.pop(key, None)
        return stale

    def checkout(self, key: tuple) -> http.client.HTTPConnection | None:
        now = time.monotonic()
        discard: list[http.client.HTTPConnection] = []
        chosen: http.client.HTTPConnection | None = None
        with self._lock:
            discard.extend(self._evict_expired_locked(now))
            items = self._buckets.get(key)
            while items:
                conn, _ts = items.pop()
                self._total = max(0, self._total - 1)
                if _is_idle_socket_healthy(conn.sock):
                    chosen = conn
                    break
                discard.append(conn)
            if items is not None:
                if items:
                    self._buckets.move_to_end(key)
                else:
                    self._buckets.pop(key, None)
        self._close_quietly(discard)
        return chosen

    def checkin(self, key: tuple, conn: http.client.HTTPConnection) -> None:
        if self.idle_ttl_sec <= 0 or not _is_idle_socket_healthy(conn.sock):
            self._close_quietly([conn])
            return
        now = time.monotonic()
        discard: list[http.client.HTTPConnection] = []
        with self._lock:
            discard.extend(self._evict_expired_locked(now))
            items = self._buckets.get(key)
            if items is None:
                items = []
                self._buckets[key] = items
            else:
                self._buckets.move_to_end(key)
            while len(items) >= self.max_per_key:
                old_conn, _ts = items.pop(0)
                self._total = max(0, self._total - 1)
                discard.append(old_conn)
            while self._total >= self.max_total and self._buckets:
                lru_key = next(iter(self._buckets))
                lru_items = self._buckets[lru_key]
                if lru_items:
                    old_conn, _ts = lru_items.pop(0)
                    self._total = max(0, self._total - 1)
                    discard.append(old_conn)
                if not lru_items:
                    self._buckets.pop(lru_key, None)
            items = self._buckets.setdefault(key, [])
            items.append((conn, now))
            self._total += 1
        self._close_quietly(discard)

    def evict_expired(self) -> int:
        with self._lock:
            stale = self._evict_expired_locked(time.monotonic())
        self._close_quietly(stale)
        return len(stale)

    def close_all(self) -> None:
        all_conns: list[http.client.HTTPConnection] = []
        with self._lock:
            for items in self._buckets.values():
                for conn, _ts in items:
                    all_conns.append(conn)
            self._buckets.clear()
            self._total = 0
        self._close_quietly(all_conns)

    def snapshot_stats(self) -> dict[str, int]:
        with self._lock:
            return {
                "idle_conns": self._total,
                "idle_buckets": len(self._buckets),
                "max_idle_conns": self.max_total,
            }


DEFAULT_STORE_CONN_POOL = _StoreHTTPConnectionPool()
atexit.register(DEFAULT_STORE_CONN_POOL.close_all)


def _validate_optional_text(raw, err_code: str, max_len: int = 512) -> str:
    if raw is None or raw == "":
        return ""
    if not isinstance(raw, str):
        raise StoreRequestRejectedError(err_code)
    val = raw.strip()
    if len(val) > max_len or "\r" in val or "\n" in val or "\x00" in val:
        raise StoreRequestRejectedError(err_code)
    return val


def execute_store_http(
    payload: dict,
    default_proxy: str = "",
    dial_tls_fn: Callable | None = None,
    *,
    default_upstream_proxy: str = "",
    conn_pool: _StoreHTTPConnectionPool | None = None,
    deadline: float | None = None,
) -> dict:
    """Execute one strictly validated OpenSSL HTTP/1.1 Store request with bounded keep-alive reuse."""
    if not isinstance(payload, dict):
        raise StoreRequestRejectedError("invalid_store_payload")

    method = str(payload.get("method") or "").strip().upper()
    if method not in ALLOWED_STORE_METHODS:
        raise StoreRequestRejectedError("unsupported_store_method")

    host, port, target = validate_store_url(str(payload.get("url") or ""))
    headers, _has_accept_encoding = _normalize_headers(payload.get("headers"))

    opt_ua = _validate_optional_text(payload.get("user_agent"), "invalid_store_headers", max_len=512)
    _validate_optional_text(payload.get("os_version"), "invalid_store_headers", max_len=64)
    if opt_ua and not any(h_name.lower() == "user-agent" for h_name, _ in headers):
        headers.append(("User-Agent", opt_ua))

    raw_body_b64 = payload.get("body_b64")
    if raw_body_b64 is None:
        raw_body_b64 = payload.get("body") or ""
    if not isinstance(raw_body_b64, str):
        raise StoreRequestRejectedError("invalid_store_body")
    try:
        body = base64.b64decode(raw_body_b64, validate=True) if raw_body_b64 else b""
    except Exception as exc:
        raise StoreRequestRejectedError("invalid_store_body") from exc
    if len(body) > STORE_MAX_REQ_BODY_BYTES:
        raise StoreRequestRejectedError("store_request_body_too_large")

    direct_egress = bool(payload.get("direct_egress"))
    require_proxy = bool(payload.get("require_proxy"))

    raw_proxy = payload.get("proxy_url")
    if raw_proxy is None or raw_proxy == "":
        raw_proxy = "" if direct_egress else default_proxy
    if not isinstance(raw_proxy, str):
        raise StoreRequestRejectedError("unsupported_store_proxy")
    proxy_spec = parse_proxy_url(raw_proxy)

    raw_upstream = payload.get("upstream_proxy_url")
    if raw_upstream is None or raw_upstream == "":
        raw_upstream = "" if direct_egress else default_upstream_proxy
    if not isinstance(raw_upstream, str):
        raise StoreRequestRejectedError("unsupported_store_proxy")
    upstream_proxy_spec = parse_proxy_url(raw_upstream)

    if require_proxy and proxy_spec is None and upstream_proxy_spec is None:
        raise StoreRequestRejectedError("SIDECAR_PROXY_REQUIRED")

    account_key = _validate_optional_text(
        payload.get("account_key") if payload.get("account_key") is not None else payload.get("profile_key"),
        "invalid_store_payload",
        max_len=128,
    )

    timeout_ms = payload.get("timeout_ms")
    if timeout_ms is None:
        timeout_sec = STORE_DEFAULT_TIMEOUT_SEC
    else:
        if isinstance(timeout_ms, bool):
            raise StoreRequestRejectedError("invalid_store_timeout")
        try:
            timeout_sec = float(timeout_ms) / 1000.0
        except (TypeError, ValueError) as exc:
            raise StoreRequestRejectedError("invalid_store_timeout") from exc
        timeout_sec = max(STORE_MIN_TIMEOUT_SEC, min(STORE_MAX_TIMEOUT_SEC, timeout_sec))

    now = time.monotonic()
    effective_deadline = now + timeout_sec
    if deadline is not None:
        effective_deadline = min(effective_deadline, deadline)

    sem_wait = min(5.0, _remaining_seconds(effective_deadline, timeout_sec))
    if not _STORE_SEM.acquire(timeout=sem_wait):
        if effective_deadline - time.monotonic() <= 0:
            raise StoreTimeoutError("store_transport_timeout")
        raise StoreBusyError("store_transport_busy")

    active_pool = conn_pool if conn_pool is not None else DEFAULT_STORE_CONN_POOL
    disable_keepalive = bool(payload.get("disable_keepalive"))
    # Anonymous requests have no account binding, so never reuse a connection
    # that could have been opened by another caller.
    if not account_key:
        disable_keepalive = True
    proxy_specs = [s for s in (upstream_proxy_spec, proxy_spec) if s is not None]
    pool_key = (
        account_key,
        _proxy_spec_digest(proxy_specs),
        host,
        port,
        id(dial_tls_fn) if dial_tls_fn is not None else 0,
    )

    conn: http.client.HTTPConnection | None = None
    tls_sock = None
    returned_to_pool = False
    try:
        for attempt in range(2):
            conn = None
            tls_sock = None
            reused = False
            if attempt == 0 and not disable_keepalive:
                conn = active_pool.checkout(pool_key)
                if conn is not None:
                    reused = True
                    tls_sock = conn.sock

            if conn is None:
                remaining = _remaining_seconds(effective_deadline, timeout_sec)
                if dial_tls_fn is None:
                    tls_sock = _dial_store_tls(
                        host,
                        port,
                        proxy_spec,
                        remaining,
                        deadline=effective_deadline,
                        upstream_proxy_spec=upstream_proxy_spec,
                        relay_idle_timeout=max(timeout_sec, active_pool.idle_ttl_sec + 15.0),
                    )
                else:
                    tls_sock = dial_tls_fn(host, port, proxy_spec, remaining)
                remaining = _remaining_seconds(effective_deadline, timeout_sec)
                conn = http.client.HTTPConnection(host, port, timeout=remaining)
                conn.sock = tls_sock

            remaining = _remaining_seconds(effective_deadline, timeout_sec)
            try:
                tls_sock.settimeout(remaining)
            except Exception:
                pass
            conn.timeout = remaining

            request_sent = False
            can_replay = method in ("GET", "HEAD")
            try:
                conn.putrequest(
                    method,
                    target,
                    skip_host=False,
                    skip_accept_encoding=True,
                )
                for h_name, h_val in headers:
                    conn.putheader(h_name, h_val)
                if body or method == "POST":
                    conn.putheader("Content-Length", str(len(body)))
                conn.putheader("Connection", "close" if disable_keepalive else "keep-alive")
                request_sent = True
                conn.endheaders(body if body else None)

                try:
                    tls_sock.settimeout(_remaining_seconds(effective_deadline, timeout_sec))
                except Exception:
                    pass
                resp = conn.getresponse()
            except (
                http.client.RemoteDisconnected,
                http.client.BadStatusLine,
                http.client.CannotSendRequest,
                BrokenPipeError,
                ConnectionResetError,
                ssl.SSLEOFError,
                OSError,
            ) as exc:
                if (
                    reused
                    and attempt == 0
                    and (can_replay or not request_sent)
                    and (effective_deadline - time.monotonic()) > 0
                ):
                    try:
                        conn.close()
                    except Exception:
                        pass
                    conn = None
                    tls_sock = None
                    continue
                if isinstance(exc, (socket.timeout, TimeoutError)):
                    raise StoreTimeoutError("store_transport_timeout") from exc
                raise StoreTransportError("store_transport_failed") from exc

            chunks: list[bytes] = []
            total = 0
            if method != "HEAD":
                while True:
                    try:
                        tls_sock.settimeout(_remaining_seconds(effective_deadline, timeout_sec))
                    except StoreTimeoutError:
                        raise
                    except Exception:
                        pass
                    part = resp.read(16384)
                    if not part:
                        break
                    total += len(part)
                    if total > STORE_MAX_RESP_BODY_BYTES:
                        raise StoreRequestRejectedError("store_response_too_large")
                    chunks.append(part)
            else:
                resp.read()

            out_headers: dict[str, list[str]] = {}
            seen_lower: dict[str, str] = {}
            for raw_key, raw_val in resp.getheaders():
                lower_key = raw_key.lower()
                if lower_key in STRIPPED_RESPONSE_HEADERS:
                    continue
                canon_key = seen_lower.setdefault(lower_key, raw_key)
                out_headers.setdefault(canon_key, []).append(raw_val)

            proto = "HTTP/1.1" if resp.version == 11 else "HTTP/1.0"
            if (
                not disable_keepalive
                and resp.version == 11
                and not resp.will_close
                and resp.isclosed()
                and conn.sock is not None
            ):
                active_pool.checkin(pool_key, conn)
                returned_to_pool = True

            return {
                "status": int(resp.status),
                "proto": proto,
                "headers": out_headers,
                "body_b64": base64.b64encode(b"".join(chunks)).decode("ascii"),
            }

        raise StoreTransportError("store_transport_failed")
    except (StoreRequestRejectedError, StoreTimeoutError, StoreTransportError):
        raise
    except (socket.timeout, TimeoutError) as exc:
        raise StoreTimeoutError("store_transport_timeout") from exc
    except Exception as exc:
        raise StoreTransportError("store_transport_failed") from exc
    finally:
        if not returned_to_pool:
            if conn is not None:
                try:
                    conn.close()
                except Exception:
                    pass
            elif tls_sock is not None:
                try:
                    tls_sock.close()
                except Exception:
                    pass
        _STORE_SEM.release()


def _pump_bidirectional(left: socket.socket, right: socket.socket, idle_timeout: float = 75.0) -> None:
    sel: selectors.BaseSelector | None = None
    open_readers = [left, right]
    try:
        sel = selectors.DefaultSelector()
        for s in open_readers:
            sel.register(s, selectors.EVENT_READ)
        while open_readers:
            events = sel.select(timeout=idle_timeout)
            if not events:
                break
            for key, _mask in events:
                src = key.fileobj
                if src not in open_readers:
                    continue
                dst = right if src is left else left
                try:
                    data = src.recv(16384)
                except OSError:
                    data = b""
                if not data:
                    if src in open_readers:
                        open_readers.remove(src)
                    try:
                        sel.unregister(src)
                    except Exception:
                        pass
                    try:
                        dst.shutdown(socket.SHUT_WR)
                    except OSError:
                        pass
                    continue
                dst.sendall(data)
    except Exception:
        pass
    finally:
        if sel is not None:
            try:
                sel.close()
            except Exception:
                pass


MAX_BRIDGE_CONNS_PER_SERVER = 64


class _BoundedBridgeTCPServerMixin:
    max_concurrent_conns: int = MAX_BRIDGE_CONNS_PER_SERVER

    def __init__(self, *args, max_concurrent_conns: int | None = None, **kwargs) -> None:
        cap = self.max_concurrent_conns if max_concurrent_conns is None else int(max_concurrent_conns)
        self._bridge_conn_sem = threading.BoundedSemaphore(max(1, cap))
        super().__init__(*args, **kwargs)

    def process_request(self, request, client_address) -> None:
        if not self._bridge_conn_sem.acquire(blocking=False):
            try:
                request.settimeout(1.0)
                request.sendall(
                    b"HTTP/1.1 503 Service Unavailable\r\n"
                    b"Content-Length: 0\r\n"
                    b"Connection: close\r\n\r\n"
                )
            except Exception:
                pass
            self.shutdown_request(request)
            return
        try:
            super().process_request(request, client_address)
        except Exception:
            self._bridge_conn_sem.release()
            self.shutdown_request(request)

    def process_request_thread(self, request, client_address) -> None:
        try:
            super().process_request_thread(request, client_address)
        finally:
            self._bridge_conn_sem.release()


class _SocksBridgeTCPServer(_BoundedBridgeTCPServerMixin, socketserver.ThreadingTCPServer):
    allow_reuse_address = True
    daemon_threads = True
    request_queue_size = 32


class _SocksBridgeIPv6TCPServer(_BoundedBridgeTCPServerMixin, socketserver.ThreadingTCPServer):
    address_family = socket.AF_INET6
    allow_reuse_address = True
    daemon_threads = True
    request_queue_size = 32

    def server_bind(self) -> None:
        self.socket.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
        super().server_bind()


_APPLE_APNS_IPV4_NET = ipaddress.ip_network("17.0.0.0/8")
_APPLE_APNS_IPV6_NETS = (
    ipaddress.ip_network("2620:149::/32"),
    ipaddress.ip_network("2403:300::/32"),
)
_ALLOWED_BRIDGE_DOMAIN_SUFFIXES = (
    "apple.com",
    "apple.com.cn",
    "icloud.com",
    "icloud.com.cn",
    "mzstatic.com",
    "apple-cloudkit.com",
    "icloud-content.com",
    "cdn-apple.com",
    "me.com",
    "aaplimg.com",
)
_BRIDGE_HOP_BY_HOP_HEADERS = frozenset(
    {
        "proxy-authorization",
        "proxy-connection",
        "connection",
        "keep-alive",
        "te",
        "trailer",
        "transfer-encoding",
        "upgrade",
    }
)


def _is_apple_apns_connect_target(host: str) -> bool:
    cleaned = (host or "").strip().strip("[]")
    if not cleaned or len(cleaned) > 253 or any(ch.isspace() or ord(ch) < 32 for ch in cleaned):
        return False
    try:
        ip = ipaddress.ip_address(cleaned)
    except ValueError:
        domain = cleaned.lower().rstrip(".")
        return domain == "push.apple.com" or domain.endswith(".push.apple.com")
    if isinstance(ip, ipaddress.IPv4Address):
        return ip in _APPLE_APNS_IPV4_NET
    if ip.ipv4_mapped is not None:
        return ip.ipv4_mapped in _APPLE_APNS_IPV4_NET
    return any(ip in net for net in _APPLE_APNS_IPV6_NETS)


def _is_allowed_bridge_host(host: str) -> bool:
    cleaned = (host or "").strip().strip("[]")
    if not cleaned or len(cleaned) > 253 or any(ch.isspace() or ord(ch) < 32 or ord(ch) == 127 for ch in cleaned):
        return False
    try:
        ip = ipaddress.ip_address(cleaned)
    except ValueError:
        domain = cleaned.lower().rstrip(".")
        if not domain or ".." in domain or domain.startswith("."):
            return False
        for suffix in _ALLOWED_BRIDGE_DOMAIN_SUFFIXES:
            if domain == suffix or domain.endswith("." + suffix):
                return True
        return False
    if isinstance(ip, ipaddress.IPv4Address):
        return ip in _APPLE_APNS_IPV4_NET
    if ip.ipv4_mapped is not None:
        return ip.ipv4_mapped in _APPLE_APNS_IPV4_NET
    return any(ip in net for net in _APPLE_APNS_IPV6_NETS)


def _is_allowed_bridge_target(
    host: str,
    port: int,
    *,
    allow_5223: bool,
    is_connect: bool,
) -> bool:
    if not (1 <= port <= 65535):
        return False
    if port == 5223:
        return is_connect and allow_5223 and _is_apple_apns_connect_target(host)
    if is_connect:
        return port == 443 and _is_allowed_bridge_host(host)
    return port in (80, 443) and _is_allowed_bridge_host(host)


class _SocksBridgeEntry:
    def __init__(
        self,
        key: str,
        server: _SocksBridgeTCPServer,
        local_url: str,
        *,
        v4_port: int = 0,
        v6_server: _SocksBridgeIPv6TCPServer | None = None,
        v6_port: int = 0,
        tunnel_auth: str = "",
        proxy_authorization: str = "",
    ) -> None:
        self.key = key
        self.server = server
        self.local_url = local_url
        self.v4_port = int(v4_port)
        self.v6_server = v6_server
        self.v6_port = int(v6_port)
        self.tunnel_auth = tunnel_auth
        self.proxy_authorization = proxy_authorization
        self.ref_count = 0
        self.active_conns = 0
        self.last_used = time.monotonic()
        self.closed = False


class SocksBridgeLease:
    """Reference-counted ownership handle for a loopback HTTP->SOCKS5/HTTP proxy bridge."""

    def __init__(
        self,
        pool: SocksBridgePool | None,
        key: str,
        proxy_url: str,
        *,
        bridged: bool,
        tunnel_port: int = 0,
        tunnel_v6_port: int = 0,
        tunnel_auth: str = "",
        proxy_authorization: str = "",
    ) -> None:
        self._pool = pool
        self._key = key
        self.proxy_url = proxy_url
        self.bridged = bridged
        self.tunnel_port = int(tunnel_port)
        self.tunnel_v6_port = int(tunnel_v6_port)
        self.tunnel_auth = tunnel_auth
        self.proxy_authorization = proxy_authorization
        self._released = False
        self._lock = threading.Lock()

    def release(self) -> None:
        with self._lock:
            if self._released:
                return
            self._released = True
        if self._pool is not None and self.bridged:
            self._pool._release_key(self._key)


def _start_proxy_http_bridge_pair(
    proxy_specs: list[ProxySpec],
    idle_timeout: float = 75.0,
    on_conn_delta: Callable[[int], None] | None = None,
    proxy_tls_context_factory: Callable[[], ssl.SSLContext] = _default_proxy_tls_context,
    *,
    allow_5223: bool = False,
) -> tuple[_SocksBridgeTCPServer, str, int, _SocksBridgeIPv6TCPServer | None, int, str, str]:
    effective_idle = max(30.0, float(idle_timeout or 75.0))
    chain = list(proxy_specs)
    auth_token = secrets.token_urlsafe(24)
    tunnel_auth = base64.b64encode(f"sidecar:{auth_token}".encode("ascii")).decode("ascii")
    expected_auth = f"Basic {tunnel_auth}"

    class Handler(socketserver.BaseRequestHandler):
        def handle(self) -> None:
            if on_conn_delta is not None:
                on_conn_delta(1)
            client = self.request
            client.settimeout(effective_idle)
            upstream: socket.socket | None = None
            tunnel_established = False
            try:
                head = bytearray()
                while b"\r\n\r\n" not in head:
                    chunk = client.recv(4096)
                    if not chunk:
                        return
                    head.extend(chunk)
                    if len(head) > 32768:
                        client.sendall(b"HTTP/1.1 431 Request Header Fields Too Large\r\nConnection: close\r\n\r\n")
                        return
                header_end = head.index(b"\r\n\r\n") + 4
                raw_header = bytes(head[:header_end])
                leftover = bytes(head[header_end:])
                lines = raw_header.split(b"\r\n")
                req_parts = lines[0].decode("iso-8859-1", errors="replace").split(" ")
                if len(req_parts) != 3:
                    client.sendall(b"HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n")
                    return
                method, target, version = req_parts

                provided_auth = ""
                for hline in lines[1:]:
                    if b":" not in hline:
                        continue
                    hname, hval = hline.split(b":", 1)
                    if hname.strip().lower() == b"proxy-authorization":
                        provided_auth = hval.strip().decode("iso-8859-1", errors="replace")
                        break
                if not provided_auth or not hmac.compare_digest(provided_auth, expected_auth):
                    client.sendall(
                        b"HTTP/1.1 407 Proxy Authentication Required\r\n"
                        b'Proxy-Authenticate: Basic realm="sidecar-bridge"\r\n'
                        b"Content-Length: 0\r\n"
                        b"Connection: close\r\n\r\n"
                    )
                    return

                if method.upper() == "CONNECT":
                    host_port = target.rsplit(":", 1)
                    if len(host_port) != 2 or not host_port[1].isdigit():
                        client.sendall(b"HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n")
                        return
                    raw_host = host_port[0]
                    if raw_host.startswith("["):
                        if not raw_host.endswith("]"):
                            client.sendall(b"HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n")
                            return
                        target_host = raw_host[1:-1]
                    else:
                        if "[" in raw_host or "]" in raw_host or ":" in raw_host:
                            client.sendall(b"HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n")
                            return
                        target_host = raw_host
                    if (
                        not target_host
                        or len(target_host) > 253
                        or any(ch.isspace() or ord(ch) < 32 or ord(ch) == 127 for ch in target_host)
                    ):
                        client.sendall(b"HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n")
                        return
                    target_port = int(host_port[1])
                    if not _is_allowed_bridge_target(
                        target_host,
                        target_port,
                        allow_5223=allow_5223,
                        is_connect=True,
                    ):
                        client.sendall(b"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
                        return
                    nonblock_tunnel = (
                        target_port == 5223
                        and allow_5223
                        and any(
                            hline.lower().split(b":", 1)[0].strip() == b"x-sidecar-fence-nonblock"
                            and hline.split(b":", 1)[1].strip() == b"1"
                            for hline in lines[1:]
                            if b":" in hline
                        )
                    )
                    if nonblock_tunnel:
                        # Release non-blocking connect() callers immediately after
                        # allowlist validation so remote upstream proxy dialing runs
                        # on this dedicated bridge handler thread instead of blocking
                        # the caller's event loop.
                        client.sendall(b"HTTP/1.1 200 Connection Established\r\n\r\n")
                        tunnel_established = True
                    upstream = _dial_tcp_via_proxies(
                        target_host,
                        target_port,
                        chain,
                        timeout_sec=15.0,
                        proxy_tls_context_factory=proxy_tls_context_factory,
                        deadline=time.monotonic() + 20.0,
                        relay_idle_timeout=effective_idle,
                    )
                    upstream.settimeout(effective_idle)
                    if not tunnel_established:
                        client.sendall(b"HTTP/1.1 200 Connection Established\r\n\r\n")
                        tunnel_established = True
                    if leftover:
                        upstream.sendall(leftover)
                    _pump_bidirectional(client, upstream, idle_timeout=effective_idle)
                    return

                parsed = urlsplit(target)
                if parsed.scheme.lower() != "http" or not parsed.hostname:
                    client.sendall(b"HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n")
                    return
                target_host = parsed.hostname
                target_port = parsed.port or 80
                if not _is_allowed_bridge_target(
                    target_host,
                    target_port,
                    allow_5223=False,
                    is_connect=False,
                ):
                    client.sendall(b"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
                    return
                origin_path = parsed.path or "/"
                if parsed.query:
                    origin_path = f"{origin_path}?{parsed.query}"
                upstream = _dial_tcp_via_proxies(
                    target_host,
                    target_port,
                    chain,
                    timeout_sec=15.0,
                    proxy_tls_context_factory=proxy_tls_context_factory,
                    deadline=time.monotonic() + 20.0,
                    relay_idle_timeout=effective_idle,
                )
                upstream.settimeout(effective_idle)
                out_lines = [f"{method} {origin_path} {version}".encode("iso-8859-1")]
                for hline in lines[1:]:
                    if not hline:
                        continue
                    if b":" in hline:
                        hname_lower = hline.split(b":", 1)[0].strip().decode("iso-8859-1", errors="replace").lower()
                        if hname_lower in _BRIDGE_HOP_BY_HOP_HEADERS:
                            continue
                    out_lines.append(hline)
                out_lines.append(b"Connection: close")
                upstream.sendall(b"\r\n".join(out_lines) + b"\r\n\r\n" + leftover)
                _pump_bidirectional(client, upstream, idle_timeout=effective_idle)
            except Exception:
                if not tunnel_established:
                    try:
                        client.sendall(b"HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
                    except Exception:
                        pass
            finally:
                if upstream is not None:
                    try:
                        upstream.close()
                    except Exception:
                        pass
                if on_conn_delta is not None:
                    on_conn_delta(-1)

    srv = _SocksBridgeTCPServer(("127.0.0.1", 0), Handler)
    v4_thread: threading.Thread | None = None
    v4_started = False
    v6_srv: _SocksBridgeIPv6TCPServer | None = None
    v6_port = 0
    try:
        v4_thread = threading.Thread(
            target=srv.serve_forever,
            kwargs={"poll_interval": 0.1},
            name="socks-http-bridge",
            daemon=True,
        )
        v4_thread.start()
        v4_started = True
        v4_port = int(srv.server_address[1])
        local_url = f"http://sidecar:{auth_token}@127.0.0.1:{v4_port}"

        if allow_5223:
            try:
                v6_srv = _SocksBridgeIPv6TCPServer(("::1", 0), Handler)
            except OSError:
                v6_srv = None
                v6_port = 0
            if v6_srv is not None:
                v6_thread = threading.Thread(
                    target=v6_srv.serve_forever,
                    kwargs={"poll_interval": 0.1},
                    name="socks-http-bridge-v6",
                    daemon=True,
                )
                v6_thread.start()
                v6_port = int(v6_srv.server_address[1])
    except BaseException:
        if v6_srv is not None:
            try:
                v6_srv.server_close()
            except Exception:
                pass
        if v4_started:
            try:
                srv.shutdown()
            except Exception:
                pass
        try:
            srv.server_close()
        except Exception:
            pass
        if v4_started and v4_thread is not None:
            v4_thread.join(timeout=1.0)
        raise

    return srv, local_url, v4_port, v6_srv, v6_port, tunnel_auth, expected_auth


def _start_proxy_http_bridge(
    proxy_specs: list[ProxySpec],
    idle_timeout: float = 75.0,
    on_conn_delta: Callable[[int], None] | None = None,
    proxy_tls_context_factory: Callable[[], ssl.SSLContext] = _default_proxy_tls_context,
    *,
    allow_5223: bool = False,
) -> tuple[_SocksBridgeTCPServer, str]:
    srv, local_url, _v4_port, v6_srv, _v6_port, _tunnel_auth, _expected_auth = _start_proxy_http_bridge_pair(
        proxy_specs,
        idle_timeout=idle_timeout,
        on_conn_delta=on_conn_delta,
        proxy_tls_context_factory=proxy_tls_context_factory,
        allow_5223=allow_5223,
    )
    if v6_srv is not None:
        try:
            v6_srv.shutdown()
            v6_srv.server_close()
        except Exception:
            pass
    return srv, local_url


def _start_socks_http_bridge(
    proxy_host: str,
    proxy_port: int,
    username: str,
    password: str,
    idle_timeout: float = 75.0,
    on_conn_delta: Callable[[int], None] | None = None,
) -> tuple[_SocksBridgeTCPServer, str]:
    return _start_proxy_http_bridge(
        [("socks5h", proxy_host, proxy_port, username, password)],
        idle_timeout=idle_timeout,
        on_conn_delta=on_conn_delta,
    )


class SocksBridgePool:
    """Reference-counted, capacity-bounded loopback HTTP->SOCKS5 bridge pool with idle eviction.

    Never reads or mutates os.environ; callers explicitly pass proxy_url and hold SocksBridgeLease.
    """

    def __init__(
        self,
        max_bridges: int = MAX_SOCKS_BRIDGES,
        idle_ttl_sec: float = SOCKS_BRIDGE_IDLE_TTL_SEC,
        sweep_interval_sec: float | None = None,
    ) -> None:
        self.max_bridges = max(1, int(max_bridges))
        self.idle_ttl_sec = max(0.0, float(idle_ttl_sec))
        self.sweep_interval_sec = (
            float(sweep_interval_sec)
            if sweep_interval_sec is not None
            else max(1.0, min(15.0, self.idle_ttl_sec / 2.0 if self.idle_ttl_sec > 0 else 5.0))
        )
        self._lock = threading.Lock()
        self._cond = threading.Condition(self._lock)
        self._entries: OrderedDict[str, _SocksBridgeEntry] = OrderedDict()
        self._creating_count = 0
        self._closing_count = 0
        self._stop = threading.Event()
        self._reaper: threading.Thread | None = None

    def _ensure_reaper_locked(self) -> None:
        if self._reaper is not None and self._reaper.is_alive():
            return
        self._stop.clear()
        self._reaper = threading.Thread(
            target=self._reap_loop,
            name="socks-bridge-reaper",
            daemon=True,
        )
        self._reaper.start()

    def _shutdown_entries(self, entries: list[_SocksBridgeEntry]) -> None:
        if not entries:
            return
        for entry in entries:
            for srv in (entry.server, entry.v6_server):
                if srv is None:
                    continue
                try:
                    srv.shutdown()
                except Exception:
                    pass
                try:
                    srv.server_close()
                except Exception:
                    pass
            with self._cond:
                self._closing_count = max(0, self._closing_count - 1)
                self._cond.notify_all()

    def _collect_expired_locked(self, now: float) -> list[_SocksBridgeEntry]:
        expired: list[_SocksBridgeEntry] = []
        for k in list(self._entries.keys()):
            entry = self._entries[k]
            if entry.ref_count == 0 and entry.active_conns == 0 and (now - entry.last_used) >= self.idle_ttl_sec:
                entry.closed = True
                self._entries.pop(k, None)
                self._closing_count += 1
                expired.append(entry)
        return expired

    def _reap_loop(self) -> None:
        while not self._stop.wait(self.sweep_interval_sec):
            with self._cond:
                expired = self._collect_expired_locked(time.monotonic())
            self._shutdown_entries(expired)

    def evict_expired(self) -> int:
        with self._cond:
            expired = self._collect_expired_locked(time.monotonic())
        self._shutdown_entries(expired)
        return len(expired)

    def acquire(
        self,
        raw_proxy: str | None,
        idle_timeout: float = 75.0,
        *,
        upstream_proxy_url: str | None = None,
        proxy_tls_context_factory: Callable[[], ssl.SSLContext] = _default_proxy_tls_context,
        allow_5223: bool = False,
        force_bridge: bool = False,
    ) -> SocksBridgeLease | None:
        candidate = (raw_proxy or "").strip()
        upstream_candidate = (upstream_proxy_url or "").strip()
        parsed_exit = parse_proxy_url(candidate)
        parsed_upstream = parse_proxy_url(upstream_candidate)
        if parsed_exit is None and parsed_upstream is None:
            return None

        proxy_specs: list[ProxySpec] = [s for s in (parsed_upstream, parsed_exit) if s is not None]
        if (
            not force_bridge
            and not allow_5223
            and len(proxy_specs) == 1
            and proxy_specs[0][0] not in {"socks5", "socks5h"}
        ):
            direct_url = candidate if parsed_exit is not None else upstream_candidate
            return SocksBridgeLease(None, "", direct_url, bridged=False)

        eff_idle = int(max(30.0, float(idle_timeout or 75.0)))
        cache_key = f"chain:{_proxy_spec_digest(proxy_specs)}|idle={eff_idle}|apns5223={1 if allow_5223 else 0}"

        wait_deadline = time.monotonic() + 5.0
        while True:
            to_close: list[_SocksBridgeEntry] = []
            with self._cond:
                now = time.monotonic()
                to_close.extend(self._collect_expired_locked(now))
                existing = self._entries.get(cache_key)
                if existing is not None and not existing.closed:
                    existing.ref_count += 1
                    existing.last_used = now
                    self._entries.move_to_end(cache_key)
                    lease = SocksBridgeLease(
                        self,
                        cache_key,
                        existing.local_url,
                        bridged=True,
                        tunnel_port=existing.v4_port,
                        tunnel_v6_port=existing.v6_port,
                        tunnel_auth=existing.tunnel_auth,
                        proxy_authorization=existing.proxy_authorization,
                    )
                else:
                    lease = None
                    if not to_close:
                        total = len(self._entries) + self._creating_count + self._closing_count
                        if total < self.max_bridges:
                            self._creating_count += 1
                            break
                        victim_key = None
                        for k, entry in self._entries.items():
                            if entry.ref_count == 0 and entry.active_conns == 0:
                                victim_key = k
                                break
                        if victim_key is not None:
                            victim = self._entries.pop(victim_key)
                            victim.closed = True
                            self._closing_count += 1
                            to_close.append(victim)
                        elif self._closing_count > 0 or self._creating_count > 0:
                            rem = wait_deadline - time.monotonic()
                            if rem <= 0:
                                raise StoreBusyError("socks_bridge_pool_exhausted")
                            self._cond.wait(timeout=min(0.1, rem))
                        else:
                            raise StoreBusyError("socks_bridge_pool_exhausted")

            if to_close:
                self._shutdown_entries(to_close)
            if lease is not None:
                return lease

        entry_box: list[_SocksBridgeEntry] = []

        def on_conn_delta(delta: int) -> None:
            with self._cond:
                if entry_box:
                    e = entry_box[0]
                    e.active_conns = max(0, e.active_conns + delta)
                    e.last_used = time.monotonic()
                    if e.active_conns == 0:
                        self._cond.notify_all()

        try:
            srv, local_url, v4_port, v6_srv, v6_port, tunnel_auth, proxy_authorization = _start_proxy_http_bridge_pair(
                proxy_specs,
                idle_timeout=idle_timeout,
                on_conn_delta=on_conn_delta,
                proxy_tls_context_factory=proxy_tls_context_factory,
                allow_5223=allow_5223,
            )
        except Exception:
            with self._cond:
                self._creating_count = max(0, self._creating_count - 1)
                self._cond.notify_all()
            raise

        new_entry = _SocksBridgeEntry(
            cache_key,
            srv,
            local_url,
            v4_port=v4_port,
            v6_server=v6_srv,
            v6_port=v6_port,
            tunnel_auth=tunnel_auth,
            proxy_authorization=proxy_authorization,
        )
        new_entry.ref_count = 1
        entry_box.append(new_entry)

        duplicate_to_close: list[_SocksBridgeEntry] = []
        with self._cond:
            self._creating_count = max(0, self._creating_count - 1)
            raced = self._entries.get(cache_key)
            if raced is not None and not raced.closed:
                raced.ref_count += 1
                raced.last_used = time.monotonic()
                self._entries.move_to_end(cache_key)
                new_entry.closed = True
                self._closing_count += 1
                duplicate_to_close.append(new_entry)
                chosen_url = raced.local_url
                chosen_v4_port = raced.v4_port
                chosen_v6_port = raced.v6_port
                chosen_tunnel_auth = raced.tunnel_auth
                chosen_proxy_auth = raced.proxy_authorization
            else:
                self._entries[cache_key] = new_entry
                self._ensure_reaper_locked()
                chosen_url = local_url
                chosen_v4_port = v4_port
                chosen_v6_port = v6_port
                chosen_tunnel_auth = tunnel_auth
                chosen_proxy_auth = proxy_authorization
            self._cond.notify_all()

        if duplicate_to_close:
            self._shutdown_entries(duplicate_to_close)

        return SocksBridgeLease(
            self,
            cache_key,
            chosen_url,
            bridged=True,
            tunnel_port=chosen_v4_port,
            tunnel_v6_port=chosen_v6_port,
            tunnel_auth=chosen_tunnel_auth,
            proxy_authorization=chosen_proxy_auth,
        )

    def _release_key(self, key: str) -> None:
        to_close: list[_SocksBridgeEntry] = []
        with self._cond:
            entry = self._entries.get(key)
            if entry is None:
                return
            entry.ref_count = max(0, entry.ref_count - 1)
            entry.last_used = time.monotonic()
            if entry.ref_count == 0 and entry.active_conns == 0 and self.idle_ttl_sec == 0:
                entry.closed = True
                self._entries.pop(key, None)
                self._closing_count += 1
                to_close.append(entry)
            self._cond.notify_all()
        self._shutdown_entries(to_close)

    def snapshot_stats(self) -> dict[str, int]:
        with self._lock:
            return {
                "active_bridges": len(self._entries),
                "referenced_bridges": sum(1 for e in self._entries.values() if e.ref_count > 0),
                "idle_bridges": sum(1 for e in self._entries.values() if e.ref_count == 0),
                "total_refs": sum(e.ref_count for e in self._entries.values()),
                "closing_bridges": self._closing_count,
                "max_bridges": self.max_bridges,
            }

    def close_idle(self) -> int:
        to_close: list[_SocksBridgeEntry] = []
        with self._lock:
            for k in list(self._entries.keys()):
                entry = self._entries[k]
                if entry.ref_count == 0 and entry.active_conns == 0:
                    entry.closed = True
                    self._entries.pop(k, None)
                    self._closing_count += 1
                    to_close.append(entry)
        self._shutdown_entries(to_close)
        return len(to_close)

    def close_all(self) -> None:
        self._stop.set()
        with self._lock:
            all_entries = list(self._entries.values())
            for e in all_entries:
                e.closed = True
            self._entries.clear()
            self._closing_count += len(all_entries)
        self._shutdown_entries(all_entries)


DEFAULT_SOCKS_BRIDGE_POOL = SocksBridgePool()
_SUBPROCESS_LEASE_LOCK = threading.Lock()
_SUBPROCESS_ACTIVE_LEASE: SocksBridgeLease | None = None


def _release_subprocess_proxy_lease() -> None:
    global _SUBPROCESS_ACTIVE_LEASE
    with _SUBPROCESS_LEASE_LOCK:
        prev = _SUBPROCESS_ACTIVE_LEASE
        _SUBPROCESS_ACTIVE_LEASE = None
    if prev is not None:
        prev.release()


atexit.register(_release_subprocess_proxy_lease)


def activate_native_proxy_bridge(
    raw_proxy: str | None = None,
    idle_timeout: float = 75.0,
    *,
    upstream_proxy_url: str | None = None,
) -> str | None:
    """Configure worker-subprocess HTTP(S)_PROXY before loading the Rust FRB library.

    MUST ONLY be called inside isolated worker subprocesses (worker_adi.py / worker_provision.py),
    never inside the parent server.py process.
    """
    global _SUBPROCESS_ACTIVE_LEASE
    candidate = raw_proxy
    if candidate is None:
        candidate = os.environ.get("HTTPS_PROXY") or os.environ.get("HTTP_PROXY") or os.environ.get("ALL_PROXY") or ""
    candidate = candidate.strip()
    upstream_candidate = (upstream_proxy_url or "").strip()

    new_lease = DEFAULT_SOCKS_BRIDGE_POOL.acquire(
        candidate,
        idle_timeout=idle_timeout,
        upstream_proxy_url=upstream_candidate or None,
    )
    with _SUBPROCESS_LEASE_LOCK:
        old_lease = _SUBPROCESS_ACTIVE_LEASE
        _SUBPROCESS_ACTIVE_LEASE = new_lease
    if old_lease is not None:
        old_lease.release()

    if new_lease is None:
        for key in ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"):
            os.environ.pop(key, None)
        return None

    effective_url = new_lease.proxy_url
    for key in ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"):
        os.environ[key] = effective_url
    os.environ["NO_PROXY"] = "127.0.0.1,localhost"
    os.environ["no_proxy"] = "127.0.0.1,localhost"
    return effective_url
