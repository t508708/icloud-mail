"""Shared subprocess, file-descriptor polling, and field validation utilities."""
from __future__ import annotations

import os
import select
import subprocess
import time
from typing import Callable


def poll_fd(sock_or_fd, events: int, timeout_sec: float) -> bool:
    """Wait on a single socket or file descriptor using select.poll() (no 1024 FD limit)."""
    fd = sock_or_fd if isinstance(sock_or_fd, int) else sock_or_fd.fileno()
    if fd < 0:
        return False
    poller = select.poll()
    poller.register(fd, events)
    timeout_ms = 0 if timeout_sec <= 0 else max(1, int(timeout_sec * 1000))
    return bool(poller.poll(timeout_ms))


def readline_fd_with_timeout(
    stream,
    timeout: float,
    *,
    deadline: float | None = None,
    rx_buf: bytearray | None = None,
    max_bytes: int = 512 * 1024,
    strip_newline: bool = False,
    decode_errors: str = "strict",
    timeout_exc_factory: Callable[[], Exception] | None = None,
    oversize_exc_factory: Callable[[], Exception] | None = None,
    eof_returns_partial: bool = False,
    eof_exc_factory: Callable[[], Exception] | None = None,
) -> str:
    """Read one newline-terminated line using 4KiB os.read chunks and a monotonic deadline."""
    fd = stream.fileno()
    effective_deadline = deadline if deadline is not None else (time.monotonic() + max(0.05, timeout))
    buf = rx_buf if rx_buf is not None else bytearray()

    def _timeout_exc() -> Exception:
        if timeout_exc_factory is not None:
            return timeout_exc_factory()
        return TimeoutError(f"worker response timed out after {timeout:.1f}s")

    def _oversize_exc() -> Exception:
        if oversize_exc_factory is not None:
            return oversize_exc_factory()
        return RuntimeError(f"worker response exceeded {max_bytes}B line limit")

    def _eof_exc() -> Exception:
        if eof_exc_factory is not None:
            return eof_exc_factory()
        return EOFError("worker_eof")

    while True:
        nl = buf.find(b"\n")
        if nl != -1:
            line_len = nl if strip_newline else (nl + 1)
            if line_len > max_bytes:
                buf.clear()
                raise _oversize_exc()
            raw_line = bytes(buf[:line_len])
            del buf[: nl + 1]
            return raw_line.decode("utf-8", errors=decode_errors)

        if len(buf) > max_bytes:
            buf.clear()
            raise _oversize_exc()

        remaining = effective_deadline - time.monotonic()
        if remaining <= 0:
            raise _timeout_exc()
        if not poll_fd(fd, select.POLLIN | select.POLLHUP | select.POLLERR, remaining):
            raise _timeout_exc()
        chunk = os.read(fd, 4096)
        if not chunk:
            if eof_returns_partial:
                if len(buf) > max_bytes:
                    buf.clear()
                    raise _oversize_exc()
                raw_line = bytes(buf)
                buf.clear()
                return raw_line.decode("utf-8", errors=decode_errors)
            raise _eof_exc()
        buf.extend(chunk)


def write_all_fd_with_deadline(
    fd: int,
    payload: bytes,
    *,
    deadline: float,
    timeout_exc_factory: Callable[[], Exception],
    closed_msg: str = "worker_stdin_closed",
) -> None:
    """Write all bytes to a non-blocking fd before deadline using select.poll(POLLOUT)."""
    data = memoryview(payload)
    while data:
        remaining = deadline - time.monotonic()
        if remaining <= 0 or not poll_fd(fd, select.POLLOUT, remaining):
            raise timeout_exc_factory()
        try:
            written = os.write(fd, data)
        except BlockingIOError:
            continue
        if written <= 0:
            raise OSError(closed_msg)
        data = data[written:]


def wait_process_exit(proc: subprocess.Popen, graceful_timeout: float = 0.0) -> None:
    """Ensure a terminated/killed subprocess has completely exited before releasing its slot."""
    if graceful_timeout > 0:
        try:
            proc.wait(timeout=graceful_timeout)
            return
        except subprocess.TimeoutExpired:
            pass
        except (ChildProcessError, OSError):
            return
    while True:
        try:
            if proc.poll() is not None:
                return
            proc.kill()
            proc.wait(timeout=1.0)
            return
        except subprocess.TimeoutExpired:
            continue
        except (ChildProcessError, OSError):
            return


def terminate_and_wait_proc(proc: subprocess.Popen | None, *, graceful_timeout: float = 0.0) -> None:
    """Close stdio pipes, kill/terminate, and reap a detached subprocess outside locks."""
    if proc is None:
        return
    try:
        if proc.stdin:
            proc.stdin.close()
    except Exception:
        pass
    try:
        if proc.poll() is None:
            if graceful_timeout > 0:
                proc.terminate()
            else:
                proc.kill()
    except Exception:
        pass
    wait_process_exit(proc, graceful_timeout=graceful_timeout)
    for stream in (proc.stdout, proc.stderr):
        try:
            if stream:
                stream.close()
        except Exception:
            pass


def validate_optional_text(
    raw,
    *,
    max_len: int = 512,
    exc_factory: Callable[[], Exception] | None = None,
) -> str:
    """Validate an optional single-line text field without CR/LF/NUL control bytes."""
    if raw is None or raw == "":
        return ""
    if not isinstance(raw, str):
        raise (exc_factory() if exc_factory is not None else ValueError("invalid text"))
    val = raw.strip()
    if len(val) > max_len or "\r" in val or "\n" in val or "\x00" in val:
        raise (exc_factory() if exc_factory is not None else ValueError("invalid text"))
    return val
