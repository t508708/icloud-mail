"""One-shot native Linux worker that mints a Mac APS client cert/key + 32B push token."""
import base64
import datetime
import json
import os
import pathlib
import plistlib
import struct
import sys
import uuid

rpc_output = sys.stdout


def _redirect_stdio_for_worker() -> None:
    global rpc_output
    rpc_output = os.fdopen(os.dup(sys.stdout.fileno()), "w", encoding="utf-8", buffering=1)
    null_fd = os.open(os.devnull, os.O_RDWR)
    try:
        os.dup2(null_fd, sys.stdout.fileno())
        os.dup2(null_fd, sys.stderr.fileno())
    finally:
        os.close(null_fd)


try:
    from cryptography import x509
    from cryptography.hazmat.primitives import serialization
except ImportError:  # pragma: no cover - installed in container image; stubbed in host unit tests
    x509 = None
    serialization = None

from bridge import (
    Bridge,
    build_joined_os_config_bytes,
    encode_string,
    fsync_directory,
    merge_hardware_profile_overrides,
    normalize_hardware_profile,
    validate_hw_info_plist,
)
from store_http import _release_subprocess_proxy_lease, activate_native_proxy_bridge


def write_json(obj):
    rpc_output.write(json.dumps(obj, separators=(",", ":")) + "\n")
    rpc_output.flush()


def _cert_not_after_utc(cert) -> datetime.datetime:
    """Return timezone-aware UTC expiry across both legacy (<42) and modern (>=42) cryptography."""
    dt = getattr(cert, "not_valid_after_utc", None)
    if dt is None:
        dt = cert.not_valid_after
    if dt.tzinfo is None:
        return dt.replace(tzinfo=datetime.timezone.utc)
    return dt.astimezone(datetime.timezone.utc)


def _load_crypto_modules():
    global x509, serialization
    if x509 is None or serialization is None:
        from cryptography import x509 as _x509
        from cryptography.hazmat.primitives import serialization as _serialization
        x509 = _x509
        serialization = _serialization
    return x509, serialization


def provision_request(req: dict) -> dict:
    x509_mod, serialization_mod = _load_crypto_modules()
    raw_force_renew = req.get("force_renew", False)
    if not isinstance(raw_force_renew, bool):
        raise RuntimeError("invalid force_renew")
    force_renew = raw_force_renew

    identifier = base64.b64decode(req["identifier_b64"], validate=True)
    mac_address = base64.b64decode(req["mac_address_b64"], validate=True)
    serial = str(req["serial"]).strip()
    if len(identifier) != 16 or len(mac_address) != 6 or (mac_address[0] & 1) != 0 or not serial:
        raise RuntimeError("invalid hardware binding input")

    device_id = str(uuid.UUID(bytes=identifier))
    profile = pathlib.Path(req["profile"]).resolve()
    profile.mkdir(mode=0o700, parents=True, exist_ok=True)
    hw_path = profile / "hw_info.plist"

    merged_profile = merge_hardware_profile_overrides(
        req.get("hardware_profile"),
        os_version=req.get("os_version"),
        user_agent=req.get("user_agent"),
    )
    hardware_profile = normalize_hardware_profile(merged_profile)
    explicit_profile = bool(req.get("hardware_profile"))
    activate_native_proxy_bridge(
        req.get("proxy_url"),
        idle_timeout=75.0,
        upstream_proxy_url=req.get("upstream_proxy_url"),
    )

    b = Bridge(req["library"])
    identity_version = req.get("identity_version", 0)
    rom_hex = req.get("rom_hex")
    generated = None
    initial_hw = plistlib.loads(hw_path.read_bytes()) if hw_path.exists() else None
    has_existing_keypair = bool(initial_hw and initial_hw.get("push", {}).get("keypair"))
    old_not_after: datetime.datetime | None = None
    if initial_hw is not None:
        try:
            validate_hw_info_plist(
                initial_hw,
                device_id=device_id,
                serial=serial,
                mac_address=mac_address,
                hardware_profile=hardware_profile,
                explicit_profile=explicit_profile and (has_existing_keypair or force_renew),
                identity_version=identity_version,
                rom_hex=rom_hex,
                check_serial=has_existing_keypair or force_renew,
            )
        except RuntimeError as exc:
            if has_existing_keypair:
                raise RuntimeError(f"existing activated profile {exc}") from exc
            raise RuntimeError(f"existing profile {exc}") from exc

        if force_renew:
            old_push = initial_hw.get("push")
            old_keypair = old_push.get("keypair") if isinstance(old_push, dict) else None
            old_cert_der = old_keypair.get("cert") if isinstance(old_keypair, dict) else None
            if not isinstance(old_cert_der, (bytes, bytearray)) or not old_cert_der:
                raise RuntimeError("existing APS certificate missing for force_renew")
            try:
                old_cert = x509_mod.load_der_x509_certificate(bytes(old_cert_der))
                old_not_after = _cert_not_after_utc(old_cert)
            except Exception as exc:
                raise RuntimeError(f"existing APS certificate unreadable for force_renew: {exc}") from exc
    elif force_renew:
        raise RuntimeError("existing APS certificate missing for force_renew")

    config = None
    identity = None
    state = None
    try:
        if initial_hw is None or not has_existing_keypair:
            encoded = build_joined_os_config_bytes(
                mac_address,
                serial,
                device_id,
                hardware_profile,
                identity_version,
                rom_hex=rom_hex,
            )
            config = b.handle(b.call(51, struct.pack("<i", len(encoded)) + encoded), "JoinedOSConfig")
            identity = b.handle(b.sync(150), "IDSNGMIdentity")
            b.call(198, encode_string(str(profile)) + config.pack() + identity.pack())
            generated = (config, identity)

        hw = plistlib.loads(hw_path.read_bytes())
        if generated:
            config, identity = generated
            state_arg = b"\x00"
        else:
            raw_hw = b.sync(166, encode_string(str(profile)))
            if not raw_hw or raw_hw[0] != 1:
                raise RuntimeError("saved hardware state unreadable")
            with b.handle(raw_hw[1:], "SavedHardwareState") as hardware:
                config = b.handle(b.sync(18, hardware.pack()), "JoinedOSConfig")
                identity = b.handle(b.sync(17, hardware.pack()), "IDSNGMIdentity")
                if not force_renew and hw.get("push", {}).get("keypair"):
                    state = b.handle(b.sync(19, hardware.pack()), "APSState")
                    state_arg = b"\x01" + state.pack(owned=True)
                else:
                    state_arg = b"\x00"

        res = b.call(201, config.pack() + identity.pack() + state_arg + encode_string(str(profile)), timeout=60.0)
        if len(res) < 13 or res[12] != 0:
            raise RuntimeError("Mac APS certificate provisioning failed")
        if len(res) >= 12:
            with b.handle(res[:12], "APSConnection"):
                pass
    finally:
        if state is not None:
            state.close()
        if identity is not None:
            identity.close()
        if config is not None:
            config.close()

    fsync_directory(profile)
    fresh = plistlib.loads(hw_path.read_bytes())
    push = fresh.get("push", {})
    token = push.get("token") or b""
    keypair = push.get("keypair") or {}
    if len(token) != 32 or not keypair.get("cert") or not keypair.get("private"):
        raise RuntimeError("incomplete APS credentials returned")

    key = serialization_mod.load_der_private_key(keypair["private"], password=None)
    cert = x509_mod.load_der_x509_certificate(keypair["cert"])
    if key.public_key().public_numbers() != cert.public_key().public_numbers():
        raise RuntimeError("minted APS certificate and private key mismatch")

    if force_renew:
        new_not_after = _cert_not_after_utc(cert)
        if old_not_after is None or not (new_not_after > old_not_after):
            raise RuntimeError("renewed APS certificate did not extend expiry")

    cert_pem = cert.public_bytes(serialization_mod.Encoding.PEM).decode("ascii")
    key_pem = key.private_bytes(
        serialization_mod.Encoding.PEM,
        serialization_mod.PrivateFormat.TraditionalOpenSSL,
        serialization_mod.NoEncryption(),
    ).decode("ascii")

    return {
        "ok": True,
        "device_id": device_id,
        "certificate_pem": cert_pem,
        "private_key_pem": key_pem,
        "push_token_hex": token.hex(),
    }


def main():
    req = json.loads(sys.stdin.readline(65537))
    write_json(provision_request(req))


if __name__ == "__main__":
    _redirect_stdio_for_worker()
    try:
        main()
    except Exception as exc:
        write_json({"ok": False, "error": type(exc).__name__ + ": " + str(exc)})
        raise SystemExit(1)
    finally:
        _release_subprocess_proxy_lease()
