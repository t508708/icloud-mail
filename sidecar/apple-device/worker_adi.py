"""Persistent LD_PRELOAD-fenced ClearADI worker for one account profile."""
import base64
import hashlib
import json
import os
import pathlib
import plistlib
import struct
import sys
import uuid

rpc_output = os.fdopen(os.dup(sys.stdout.fileno()), "w", encoding="utf-8", buffering=1)
null_fd = os.open(os.devnull, os.O_RDWR)
os.dup2(null_fd, sys.stdout.fileno())
os.dup2(null_fd, sys.stderr.fileno())

from bridge import (
    Bridge,
    atomic_write_bytes,
    build_joined_os_config_bytes,
    encode_string,
    merge_hardware_profile_overrides,
    normalize_hardware_profile,
    validate_hw_info_plist,
)
from store_http import _release_subprocess_proxy_lease, activate_native_proxy_bridge


def send(obj):
    rpc_output.write(json.dumps(obj, separators=(",", ":")) + "\n")
    rpc_output.flush()


class Reader:
    def __init__(self, data: bytes):
        self.data = data
        self.pos = 0

    def take(self, n: int) -> bytes:
        if n < 0 or self.pos + n > len(self.data):
            raise RuntimeError("truncated native header payload")
        chunk = self.data[self.pos : self.pos + n]
        self.pos += n
        return chunk

    def integer(self) -> int:
        return struct.unpack("<i", self.take(4))[0]

    def string(self) -> str:
        n = self.integer()
        if n > 8192:
            raise RuntimeError("oversized native header value")
        return self.take(n).decode("utf-8")

    def finish(self):
        if self.pos != len(self.data):
            raise RuntimeError("trailing bytes in native header payload")


class Provider:
    def __init__(self, req: dict):
        self.identifier = base64.b64decode(req["identifier_b64"], validate=True)
        self.push_token = base64.b64decode(req["push_token_b64"], validate=True)
        self.mac_address = base64.b64decode(req["mac_address_b64"], validate=True)
        self.serial = str(req["serial"]).strip()
        if (
            len(self.identifier) != 16
            or len(self.push_token) != 32
            or len(self.mac_address) != 6
            or (self.mac_address[0] & 1) != 0
            or not self.serial
        ):
            raise RuntimeError("invalid native ADI identity")

        self.device_id = str(uuid.UUID(bytes=self.identifier))
        self.md_lu = hashlib.sha256(self.identifier).hexdigest()
        merged_profile = merge_hardware_profile_overrides(
            req.get("hardware_profile"),
            os_version=req.get("os_version"),
            user_agent=req.get("user_agent"),
        )
        self.hardware_profile = normalize_hardware_profile(merged_profile)
        self.explicit_profile = bool(req.get("hardware_profile"))
        self.profile = pathlib.Path(req["profile"]).resolve()
        self.profile.mkdir(mode=0o700, parents=True, exist_ok=True)
        activate_native_proxy_bridge(
            req.get("proxy_url"),
            upstream_proxy_url=req.get("upstream_proxy_url"),
        )
        self.bridge = b = Bridge(req["library"])

        hw_path = self.profile / "hw_info.plist"
        identity_version = req.get("identity_version", 0)
        rom_hex = req.get("rom_hex")
        if not hw_path.exists():
            encoded = build_joined_os_config_bytes(
                self.mac_address,
                self.serial,
                self.device_id,
                self.hardware_profile,
                identity_version,
                rom_hex=rom_hex,
            )
            with b.handle(b.call(51, struct.pack("<i", len(encoded)) + encoded), "JoinedOSConfig") as cfg:
                with b.handle(b.sync(150), "IDSNGMIdentity") as ident:
                    b.call(198, encode_string(str(self.profile)) + cfg.pack() + ident.pack())

        hw = plistlib.loads(hw_path.read_bytes())
        validate_hw_info_plist(
            hw,
            device_id=self.device_id,
            serial=self.serial,
            mac_address=self.mac_address,
            hardware_profile=self.hardware_profile,
            explicit_profile=self.explicit_profile,
            identity_version=identity_version,
            rom_hex=rom_hex,
            check_serial=True,
        )
        hw.setdefault("push", {})["token"] = self.push_token
        atomic_write_bytes(hw_path, plistlib.dumps(hw))

        raw_hw = b.sync(166, encode_string(str(self.profile)))
        if not raw_hw or raw_hw[0] != 1:
            raise RuntimeError("saved native profile invalid")
        self.config = None
        self.anisette = None
        with b.handle(raw_hw[1:], "SavedHardwareState") as hw_handle:
            self.config = b.handle(b.sync(18, hw_handle.pack()), "JoinedOSConfig")
            with b.handle(b.sync(17, hw_handle.pack()), "IDSNGMIdentity") as identity:
                with b.handle(b.sync(19, hw_handle.pack()), "APSState") as push:
                    conn_res = b.call(
                        201,
                        self.config.pack()
                        + identity.pack()
                        + b"\x01"
                        + push.pack(owned=True)
                        + encode_string(str(self.profile)),
                    )
                    if len(conn_res) < 13 or conn_res[12] != 1:
                        raise RuntimeError("LD_PRELOAD transport fence did not block port 5223")
                    with b.handle(conn_res[:12], "APSConnection") as connection:
                        self.anisette = b.handle(
                            b.call(130, encode_string(str(self.profile)) + self.config.pack() + connection.pack()),
                            "ArcAnisetteClientDefaultAnisetteProvider",
                        )
        ani_dir = self.profile / "anisette_test"
        ani_dir.mkdir(mode=0o700, exist_ok=True)
        state_path = ani_dir / "state.plist"
        if not state_path.exists():
            atomic_write_bytes(state_path, plistlib.dumps({"keychain_identifier": self.identifier}))
        state = plistlib.loads(state_path.read_bytes())
        if state.get("keychain_identifier") != self.identifier:
            raise RuntimeError("native provisioning identity mismatch")

    def close(self) -> None:
        if getattr(self, "anisette", None) is not None:
            self.anisette.close()
        if getattr(self, "config", None) is not None:
            self.config.close()

    def code(self) -> str:
        res = self.bridge.call(103, self.anisette.pack())
        if len(res) != 4:
            raise RuntimeError("invalid 2FA code response")
        val = struct.unpack("<I", res)[0]
        if val > 999999:
            raise RuntimeError("2FA code out of range")
        return f"{val:06d}"

    def headers(self) -> dict:
        raw = self.bridge.call(106, self.anisette.pack() + self.config.pack())
        reader = Reader(raw)
        count = reader.integer()
        if count < 1 or count > 64:
            raise RuntimeError("invalid native header count")
        headers = {}
        for _ in range(count):
            k = reader.string()
            v = reader.string()
            headers[k] = v
        reader.finish()
        client_info = headers.get("X-Mme-Client-Info", "")
        if "<macOS;" in client_info:
            headers["X-Mme-Client-Info"] = client_info.replace("<macOS;", "<Mac OS X;")
        native_device_id = headers.get("X-Mme-Device-Id", "")
        if not native_device_id or str(uuid.UUID(native_device_id)) != self.device_id:
            raise RuntimeError("native header device_id mismatch")
        # Preserve the exact casing emitted by ClearADI for X-Mme-Device-Id;
        # uppercasing it breaks Apple GSA's MD binding and yields ec=-22410.
        if not headers.get("X-Apple-I-MD-LU"):
            headers["X-Apple-I-MD-LU"] = self.md_lu
        headers["X-Apple-I-SRL-NO"] = self.serial
        return headers


def main():
    init_line = sys.stdin.readline(65537)
    if not init_line:
        raise RuntimeError("missing init request")
    provider = Provider(json.loads(init_line))
    try:
        send({"id": 0, "ready": True, "device_id": provider.device_id})
        for line in sys.stdin:
            line = line.strip()
            if not line:
                continue
            req = json.loads(line)
            op = req.get("op")
            req_id = req.get("id", 0)
            try:
                if op == "headers":
                    send({"id": req_id, "ok": True, "device_id": provider.device_id, "headers": provider.headers()})
                elif op == "code":
                    send({"id": req_id, "ok": True, "device_id": provider.device_id, "code": provider.code()})
                elif op == "shutdown":
                    send({"id": req_id, "ok": True, "device_id": provider.device_id, "shutdown": True})
                    break
                else:
                    send({"id": req_id, "ok": False, "error": "unknown op"})
            except Exception as exc:
                send({"id": req_id, "ok": False, "error": type(exc).__name__ + ": " + str(exc)})
    finally:
        provider.close()


if __name__ == "__main__":
    try:
        main()
    except Exception as exc:
        send({"id": 0, "ready": False, "error": type(exc).__name__ + ": " + str(exc)})
        raise SystemExit(1)
    finally:
        _release_subprocess_proxy_lease()
