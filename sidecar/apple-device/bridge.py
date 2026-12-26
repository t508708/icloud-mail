"""Linux x86_64 FRB bridge for verified OpenBubbles librust_lib_bluebubbles.so."""
from __future__ import annotations

import ctypes as C
import hashlib
import logging
import os
import pathlib
import queue
import re
import stat
import struct
import tempfile
import threading
import uuid

EXPECTED_LINUX_SHA256 = "ce260415598b78c0810ae6b917145fbca804f6f19385ca9d34d55921d38210cf"
EXPECTED_CONTENT_HASH = -208244658
_SHA256_HEX_RE = re.compile(r"^[0-9a-f]{64}$")
_LOG = logging.getLogger(__name__)

# Exact bidirectional compatibility allowlists for historical preset corrections
# and legacy profile defaults. Never widen beyond these exact pairs.
_COMPATIBLE_BOARD_ID_PAIRS: frozenset[frozenset[str]] = frozenset({
    frozenset({"J623AP", "J624AP"}),
    frozenset({"J614cAP", "J614sAP"}),
    frozenset({"J616cAP", "J616sAP"}),
    frozenset({"J414cAP", "J414sAP"}),
    frozenset({"J456AP", "J434AP"}),
})
_DARWIN22_OS_BUILD_RE = re.compile(r"^22[A-Z][0-9A-Za-z]+$")
_COMPATIBLE_LEGACY_OS_BUILD_NUM_PAIR: frozenset[int] = frozenset({1800, 2000})
_COMPATIBLE_LEGACY_HELPER_UA_PAIR: frozenset[str] = frozenset({
    "com.apple.iCloudHelper/282 CFNetwork/1408.0.4 Darwin/22.5.0",
    "com.apple.iCloudHelper/282 CFNetwork/1399 Darwin/22.1.0",
})


def expected_linux_sha256() -> str:
    """Return pinned official SHA-256 or an explicit operator-built override via SIDECAR_LIBRARY_SHA256."""
    override = os.environ.get("SIDECAR_LIBRARY_SHA256", "").strip().lower()
    if not override:
        return EXPECTED_LINUX_SHA256
    if not _SHA256_HEX_RE.match(override):
        raise RuntimeError("invalid SIDECAR_LIBRARY_SHA256 (must be 64-char lowercase hex)")
    return override

LEGACY_HARDWARE_PROFILE = {
    "model_identifier": "MacBookPro15,1",
    "board_id": "Mac-937A206F2EE63C01",
    "os_version": "14.6.1",
    "os_build": "23G93",
    "os_build_num": 2000,
    "helper_user_agent": "com.apple.iCloudHelper/282 CFNetwork/1498.700.2 Darwin/23.6.0",
    "helper_version": "282",
}


def default_os_build_num(os_version: str | None) -> int:
    """Map macOS os_version to the Go-aligned os_build_num (13.x->1800, 14.x->2000, 15.x->2100)."""
    clean = str(os_version or "").strip()
    if not clean:
        return 2000
    head = clean.split(".", 1)[0]
    try:
        major = int(head)
    except ValueError:
        return 2000
    if major >= 15:
        return 2100
    if major == 14:
        return 2000
    if major <= 13:
        return 1800
    return 2000

_SAFE_MODEL_RE = re.compile(r"^[A-Za-z0-9,._-]{2,40}$")
_SAFE_BOARD_RE = re.compile(r"^[A-Za-z0-9._-]{2,64}$")
_SAFE_OS_VER_RE = re.compile(r"^[0-9]{1,3}(?:\.[0-9]{1,3}){1,2}$")
_SAFE_BUILD_RE = re.compile(r"^[A-Za-z0-9]{3,20}$")
_SAFE_UA_RE = re.compile(r"^[A-Za-z0-9./_ ()+;,-]{4,160}$")


def normalize_hardware_profile(raw: dict | None) -> dict:
    """Validate optional hardware_profile payload, defaulting to legacy profile for older accounts."""
    if not raw:
        return dict(LEGACY_HARDWARE_PROFILE)
    if not isinstance(raw, dict):
        raise ValueError("hardware_profile must be an object")
    model = str(raw.get("model_identifier") or "").strip()
    board = str(raw.get("board_id") or "").strip()
    os_ver = str(raw.get("os_version") or "").strip()
    os_build = str(raw.get("os_build") or "").strip()
    helper_ua = str(raw.get("helper_user_agent") or "").strip()
    helper_ver = str(raw.get("helper_version") or "282").strip()
    raw_build_num = raw.get("os_build_num")
    try:
        if raw_build_num is None or raw_build_num == "" or int(raw_build_num) == 0:
            os_build_num = default_os_build_num(os_ver)
        else:
            os_build_num = int(raw_build_num)
    except (TypeError, ValueError) as exc:
        raise ValueError("invalid hardware_profile os_build_num") from exc
    if (
        not _SAFE_MODEL_RE.match(model)
        or not _SAFE_BOARD_RE.match(board)
        or not _SAFE_OS_VER_RE.match(os_ver)
        or not _SAFE_BUILD_RE.match(os_build)
        or not _SAFE_UA_RE.match(helper_ua)
        or not _SAFE_BUILD_RE.match(helper_ver)
        or os_build_num < 100
        or os_build_num > 100000
    ):
        raise ValueError("invalid hardware_profile fields")
    return {
        "model_identifier": model,
        "board_id": board,
        "os_version": os_ver,
        "os_build": os_build,
        "os_build_num": os_build_num,
        "helper_user_agent": helper_ua,
        "helper_version": helper_ver,
    }


def merge_hardware_profile_overrides(
    raw: dict | None,
    *,
    os_version: str | None = None,
    user_agent: str | None = None,
) -> dict | None:
    """Apply optional top-level os_version / user_agent overrides onto hardware_profile."""
    clean_os = str(os_version or "").strip()
    clean_ua = str(user_agent or "").strip()
    if raw is None and not clean_os and not clean_ua:
        return None
    merged = dict(LEGACY_HARDWARE_PROFILE) if not raw else dict(raw)
    if clean_os and (not raw or not str(raw.get("os_version") or "").strip()):
        merged["os_version"] = clean_os
        if not raw or not raw.get("os_build_num"):
            merged["os_build_num"] = default_os_build_num(clean_os)
    if clean_ua and (not raw or not str(raw.get("helper_user_agent") or "").strip()):
        merged["helper_user_agent"] = clean_ua
    return normalize_hardware_profile(merged)


def hardware_profile_binding_tuple(raw: dict | None) -> tuple:
    p = normalize_hardware_profile(raw)
    return (
        p["model_identifier"],
        p["board_id"],
        p["os_version"],
        p["os_build"],
        p["os_build_num"],
        p["helper_user_agent"],
        p["helper_version"],
    )


def fsync_directory(dir_path: pathlib.Path) -> None:
    """Best-effort fsync on a directory so atomic renames survive power loss."""
    fd = os.open(str(dir_path), os.O_RDONLY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def atomic_write_bytes(path: pathlib.Path, data: bytes, *, mode: int = 0o600) -> None:
    """Atomically write bytes via sibling temp file + fsync + os.replace + dir fsync."""
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    tmp_path: pathlib.Path | None = None
    try:
        with tempfile.NamedTemporaryFile(
            dir=str(path.parent),
            prefix=f".{path.name}.",
            suffix=".tmp",
            delete=False,
        ) as handle:
            tmp_path = pathlib.Path(handle.name)
            os.chmod(tmp_path, mode)
            handle.write(data)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(tmp_path, path)
        tmp_path = None
        fsync_directory(path.parent)
    finally:
        if tmp_path is not None:
            try:
                tmp_path.unlink()
            except OSError:
                pass


def _parse_optional_mac_or_rom(val) -> bytes | None:
    if val is None:
        return None
    if isinstance(val, (bytes, bytearray)):
        return bytes(val)
    if isinstance(val, str):
        cleaned = val.replace(":", "").replace("-", "").strip()
        if len(cleaned) % 2 == 0 and cleaned:
            try:
                return bytes.fromhex(cleaned)
            except ValueError:
                return None
    return None


def _matches_os_build_value(val, hardware_profile: dict) -> bool:
    """Type-aware comparison for plist os_build / os_build_num fields."""
    if val is None:
        return True
    if isinstance(val, bool):
        return False
    if isinstance(val, int):
        return val == int(hardware_profile["os_build_num"])
    if isinstance(val, str):
        clean = val.strip()
        if not clean:
            return True
        return clean == str(hardware_profile["os_build"])
    return False


def _is_compatible_board_id_pair(existing: object, expected: object) -> bool:
    if not isinstance(existing, str) or not isinstance(expected, str):
        return False
    left = existing.strip()
    right = expected.strip()
    if not left or not right or left == right:
        return False
    return frozenset({left, right}) in _COMPATIBLE_BOARD_ID_PAIRS


def _parse_legacy_os_build_num(val: object) -> int | None:
    if isinstance(val, bool):
        return None
    if isinstance(val, int):
        return val
    if isinstance(val, str):
        clean = val.strip()
        if clean in ("1800", "2000"):
            return int(clean)
    return None


def _is_legacy_darwin22_profile(
    cfg_map: dict,
    inner_map: dict,
    hardware_profile: dict,
) -> bool:
    model = str(hardware_profile.get("model_identifier") or inner_map.get("product_name") or "").strip()
    if not model.startswith("MacBookPro"):
        return False
    build_candidates = (
        hardware_profile.get("os_build"),
        inner_map.get("os_build"),
        inner_map.get("os_build_num") if isinstance(inner_map.get("os_build_num"), str) else None,
    )
    return any(
        isinstance(candidate, str) and bool(_DARWIN22_OS_BUILD_RE.match(candidate.strip()))
        for candidate in build_candidates
    )


def _is_compatible_legacy_os_build_num(
    existing_val: object,
    cfg_map: dict,
    inner_map: dict,
    hardware_profile: dict,
) -> bool:
    existing_num = _parse_legacy_os_build_num(existing_val)
    if existing_num is None:
        return False
    try:
        expected_num = int(hardware_profile["os_build_num"])
    except (KeyError, TypeError, ValueError):
        return False
    if frozenset({existing_num, expected_num}) != _COMPATIBLE_LEGACY_OS_BUILD_NUM_PAIR:
        return False
    return _is_legacy_darwin22_profile(cfg_map, inner_map, hardware_profile)


def _is_compatible_legacy_helper_ua_pair(existing: object, expected: object) -> bool:
    if not isinstance(existing, str) or not isinstance(expected, str):
        return False
    left = existing.strip()
    right = expected.strip()
    if not left or not right or left == right:
        return False
    return frozenset({left, right}) == _COMPATIBLE_LEGACY_HELPER_UA_PAIR


def validate_hw_info_plist(
    hw: dict,
    *,
    device_id: str,
    serial: str,
    mac_address: bytes,
    hardware_profile: dict,
    explicit_profile: bool,
    identity_version: int = 0,
    rom_hex: str | None = None,
    check_serial: bool = True,
) -> None:
    """Validate persisted hw_info.plist fields against the requested device binding."""
    if not isinstance(hw, dict):
        raise RuntimeError("native hardware plist is not a dict")
    cfg_map = hw.get("os_config")
    if not isinstance(cfg_map, dict):
        raise RuntimeError("native hardware binding mismatch")
    inner_map = cfg_map.get("inner")
    if not isinstance(inner_map, dict):
        raise RuntimeError("native hardware binding mismatch")

    try:
        existing_device_id = str(uuid.UUID(str(cfg_map.get("device_id") or "")))
    except ValueError as exc:
        raise RuntimeError("native hardware binding mismatch") from exc
    if existing_device_id != device_id:
        raise RuntimeError("native hardware binding mismatch")

    if check_serial:
        existing_serial = str(inner_map.get("platform_serial_number") or "").strip().upper()
        if existing_serial != str(serial).strip().upper():
            raise RuntimeError("native hardware binding mismatch")

    for mac_key in ("mac_address", "io_mac_address", "hardware_address"):
        if mac_key in inner_map and inner_map[mac_key] is not None:
            existing_mac = _parse_optional_mac_or_rom(inner_map[mac_key])
            if existing_mac != bytes(mac_address):
                raise RuntimeError("native hardware MAC binding mismatch")

    expected_platform_uuid, expected_root_uuid = device_hardware_uuids(device_id, identity_version)
    if inner_map.get("platform_uuid"):
        if str(inner_map.get("platform_uuid")).strip().lower() != expected_platform_uuid.lower():
            raise RuntimeError("native hardware platform_uuid binding mismatch")
    if inner_map.get("root_disk_uuid"):
        if str(inner_map.get("root_disk_uuid")).strip().lower() != expected_root_uuid.lower():
            raise RuntimeError("native hardware root_disk_uuid binding mismatch")

    if "rom" in inner_map and inner_map["rom"] is not None:
        existing_rom = _parse_optional_mac_or_rom(inner_map["rom"])
        expected_rom = None
        if rom_hex:
            cleaned_rom = str(rom_hex).replace(":", "").strip()
            if len(cleaned_rom) == 12:
                try:
                    expected_rom = bytes.fromhex(cleaned_rom)
                except ValueError:
                    expected_rom = None
        if expected_rom is None and is_intel_mac_model(hardware_profile["model_identifier"]):
            if identity_version >= 3:
                expected_rom = derive_deterministic_rom(device_id, serial, mac_address)
            else:
                expected_rom = bytes(mac_address)
        if expected_rom is not None and existing_rom != expected_rom:
            raise RuntimeError("native hardware ROM binding mismatch")

    if explicit_profile:
        if inner_map.get("product_name") != hardware_profile["model_identifier"]:
            raise RuntimeError("native hardware preset mismatch")
        existing_board = inner_map.get("board_id")
        expected_board = hardware_profile["board_id"]
        if existing_board not in (None, "", expected_board):
            if _is_compatible_board_id_pair(existing_board, expected_board):
                _LOG.warning(
                    "hw_info.plist compatibility allowlist matched board_id existing=%s requested=%s device_id=%s",
                    existing_board,
                    expected_board,
                    device_id,
                )
            else:
                raise RuntimeError("native hardware board_id mismatch")
        existing_inner_build_num = inner_map.get("os_build_num")
        if not _matches_os_build_value(existing_inner_build_num, hardware_profile):
            if _is_compatible_legacy_os_build_num(existing_inner_build_num, cfg_map, inner_map, hardware_profile):
                _LOG.warning(
                    "hw_info.plist compatibility allowlist matched inner.os_build_num existing=%r requested=%r device_id=%s",
                    existing_inner_build_num,
                    hardware_profile["os_build_num"],
                    device_id,
                )
            else:
                raise RuntimeError("native hardware os_build mismatch")
        if inner_map.get("os_build") not in (None, "", hardware_profile["os_build"]):
            raise RuntimeError("native hardware os_build mismatch")
        if cfg_map.get("os_version") not in (None, "", hardware_profile["os_version"]):
            raise RuntimeError("native hardware os_version mismatch")
        existing_cfg_build_num = cfg_map.get("os_build_num")
        if not _matches_os_build_value(existing_cfg_build_num, hardware_profile):
            if _is_compatible_legacy_os_build_num(existing_cfg_build_num, cfg_map, inner_map, hardware_profile):
                _LOG.warning(
                    "hw_info.plist compatibility allowlist matched os_config.os_build_num existing=%r requested=%r device_id=%s",
                    existing_cfg_build_num,
                    hardware_profile["os_build_num"],
                    device_id,
                )
            else:
                raise RuntimeError("native hardware os_build_num mismatch")
        existing_ua = cfg_map.get("helper_user_agent")
        expected_ua = hardware_profile["helper_user_agent"]
        if existing_ua not in (None, "", expected_ua):
            if _is_compatible_legacy_helper_ua_pair(existing_ua, expected_ua):
                _LOG.warning(
                    "hw_info.plist compatibility allowlist matched helper_user_agent existing=%r requested=%r device_id=%s",
                    existing_ua,
                    expected_ua,
                    device_id,
                )
            else:
                raise RuntimeError("native hardware helper_user_agent mismatch")
        if cfg_map.get("helper_version") not in (None, "", hardware_profile["helper_version"]):
            raise RuntimeError("native hardware helper_version mismatch")


class SyncResult(C.Structure):
    _fields_ = [("ptr", C.c_void_p), ("length", C.c_int32)]


class ExternalData(C.Structure):
    _fields_ = [
        ("kind", C.c_int32),
        ("length", C.c_ssize_t),
        ("data", C.c_void_p),
        ("peer", C.c_void_p),
        ("callback", C.c_void_p),
    ]


class TypedData(C.Structure):
    _fields_ = [
        ("kind", C.c_int32),
        ("length", C.c_ssize_t),
        ("data", C.c_void_p),
    ]


class ObjectValue(C.Union):
    _fields_ = [
        ("external", ExternalData),
        ("typed", TypedData),
        ("align", C.c_uint64 * 5),
    ]


class Object(C.Structure):
    _fields_ = [("kind", C.c_int32), ("value", ObjectValue)]


def encode_string(value: str) -> bytes:
    raw = value.encode("utf-8")
    return struct.pack("<i", len(raw)) + raw


def varint(number: int) -> bytes:
    out = bytearray()
    while number > 127:
        out.append((number & 127) | 128)
        number >>= 7
    out.append(number)
    return bytes(out)


def proto_field(number: int, value) -> bytes:
    raw = value.encode("utf-8") if isinstance(value, str) else bytes(value)
    return varint((number << 3) | 2) + varint(len(raw)) + raw


_OPENCORE_BASE34 = "0123456789ABCDEFGHJKLMNPQRSTUVWXYZ"
_OPENCORE_WEEK_CHARS = "123456789CDFGHJKLMNPQRSTVW"
_OPENCORE_MLB_ALPHA = "ABCDEFGHJKLMNPQRSTUVWXYZ"
_OPENCORE_MLB_REV = "ABCDEFGHJKLMNPQRSTUVWXYZ123456789"

_INTEL_MAC_SPECS = (
    ("MacBookPro15,1", "C02", ("J1GH", "J1GJ", "KGYG", "L40G")),
    ("MacBookPro16,1", "C02", ("N72F", "N72G", "MD6H", "MD6J")),
    ("MacBookAir8,1", "FV9", ("KN2R", "KN2P", "KN2Q", "KN2T")),
    ("Macmini8,1", "C07", ("K41F", "K41G", "K41H", "K41J")),
    ("MacBookPro15,2", "C02", ("LVCG", "LVCH", "J1GQ", "J1GR")),
    ("MacBookPro15,4", "FV9", ("N3H7", "N3H8", "N3H9", "N3HC")),
    ("MacBookPro16,2", "C02", ("P43K", "P43L", "P43M", "P43N")),
    ("MacBookPro16,3", "C02", ("P29F", "P29G", "P29H", "P29J")),
    ("MacBookAir8,2", "FV9", ("MD7F", "MD7G", "MD7H", "MD7J")),
    ("MacBookAir9,1", "C02", ("P3Q6", "P3Q7", "P3Q8", "P3Q9")),
    ("iMac19,1", "C02", ("L9X6", "L9X7", "L9X8", "L9X9")),
    ("iMac20,1", "C02", ("Q11F", "Q11G", "Q11H", "Q11J")),
)

_APPLE_SILICON_PREFIXES = (
    "mac13,", "mac14,", "mac15,", "mac16,", "mac17,",
    "macbookair10,", "macbookpro17,", "macbookpro18,",
    "macmini9,", "imac21,",
)

_XNU_LOCK = threading.Lock()
_XNU_LOADED = False
_XNU_LIB = None


def is_intel_mac_model(model_identifier: str) -> bool:
    clean = str(model_identifier or "").strip().lower()
    if not clean:
        return False
    return not any(clean.startswith(p) for p in _APPLE_SILICON_PREFIXES)


def _lookup_intel_mac_spec(model_identifier: str, serial: str) -> tuple[str, tuple[str, ...]]:
    clean_model = str(model_identifier or "").strip().lower()
    for model, mlb_prefix, eee_codes in _INTEL_MAC_SPECS:
        if model.lower() == clean_model:
            return mlb_prefix, eee_codes
    clean_serial = str(serial or "").strip().upper()
    if clean_serial.startswith(("FVF", "FV9")):
        return _INTEL_MAC_SPECS[2][1], _INTEL_MAC_SPECS[2][2]
    if clean_serial.startswith("C07"):
        return _INTEL_MAC_SPECS[3][1], _INTEL_MAC_SPECS[3][2]
    return _INTEL_MAC_SPECS[0][1], _INTEL_MAC_SPECS[0][2]


def derive_opencore_mlb(model_identifier: str, serial: str) -> str:
    clean_model = str(model_identifier or "").strip().upper()
    clean_serial = str(serial or "").strip().upper()
    mlb_prefix, eee_codes = _lookup_intel_mac_spec(model_identifier, clean_serial)
    digest = hashlib.sha256(f"opencore-mlb-v1:{clean_model}:{clean_serial}".encode("utf-8")).digest()

    year_digit = "9"
    half_offset = 0
    if len(clean_serial) >= 4:
        hy = clean_serial[3]
        if hy == "W":
            year_digit, half_offset = "8", 0
        elif hy == "X":
            year_digit, half_offset = "8", 26
        elif hy == "Y":
            year_digit, half_offset = "9", 0
        elif hy == "Z":
            year_digit, half_offset = "9", 26
        elif hy == "C":
            year_digit, half_offset = "0", 0
        elif hy == "D":
            year_digit, half_offset = "0", 26
        elif hy == "F":
            year_digit, half_offset = "1", 0
        elif hy == "G":
            year_digit, half_offset = "1", 26

    week_num = (digest[6] % 52) + 1
    if len(clean_serial) >= 5:
        w_idx = _OPENCORE_WEEK_CHARS.find(clean_serial[4])
        if w_idx >= 0:
            week_num = half_offset + w_idx + 1
    week_str = f"{week_num:02d}"
    eee = eee_codes[digest[4] % len(eee_codes)]

    prefix16 = (
        mlb_prefix
        + year_digit
        + week_str
        + str(1 + (digest[0] % 7))
        + "0"
        + str(digest[1] % 10)
        + _OPENCORE_MLB_ALPHA[digest[2] % len(_OPENCORE_MLB_ALPHA)]
        + _OPENCORE_MLB_ALPHA[digest[3] % len(_OPENCORE_MLB_ALPHA)]
        + eee
        + _OPENCORE_MLB_REV[digest[5] % len(_OPENCORE_MLB_REV)]
    )
    total = 0
    for idx, ch in enumerate(prefix16):
        val = _OPENCORE_BASE34.find(ch)
        if val < 0:
            val = 0
        total += val * (3 if (idx % 2) == 1 else 1)
    check_idx = (34 - (total % 34)) % 34
    return prefix16 + _OPENCORE_BASE34[check_idx]


_VERIFIED_SO_CACHE_LOCK = threading.Lock()
_VERIFIED_SO_CACHE: set[tuple[str, int, int, int, int, str]] = set()
_VERIFIED_SO_CACHE_MAX = 64


def _file_sha256_chunked(fh, *, chunk_size: int = 1024 * 1024) -> str:
    hasher = hashlib.sha256()
    while True:
        chunk = fh.read(chunk_size)
        if not chunk:
            break
        hasher.update(chunk)
    return hasher.hexdigest()


def get_verified_library_fingerprint(
    library_path: str,
    *,
    expected_sha256: str = "",
) -> tuple[str, int, int, int, int, str]:
    """Validate library file safety/SHA-256 (with process-level stat cache) and return its verified fingerprint."""
    raw = str(library_path or "").strip()
    if not raw:
        raise RuntimeError("empty shared library path")
    p = pathlib.Path(raw)
    st = os.lstat(p)
    if stat.S_ISLNK(st.st_mode):
        raise RuntimeError("refusing to load symlink shared library")
    if not stat.S_ISREG(st.st_mode):
        raise RuntimeError("refusing to load non-regular shared library")
    if (st.st_mode & 0o022) != 0:
        raise RuntimeError("refusing to load group/world-writable shared library")
    resolved = p.resolve(strict=True)
    st_resolved = os.lstat(resolved)
    if not stat.S_ISREG(st_resolved.st_mode):
        raise RuntimeError("refusing to load non-regular shared library")
    if (st_resolved.st_mode & 0o022) != 0:
        raise RuntimeError("refusing to load group/world-writable shared library")

    clean_expected = ""
    if expected_sha256:
        clean_expected = expected_sha256.strip().lower()
        if not _SHA256_HEX_RE.match(clean_expected):
            raise RuntimeError("invalid expected SHA-256 digest")

    fingerprint = (
        str(resolved),
        st_resolved.st_dev,
        st_resolved.st_ino,
        st_resolved.st_size,
        st_resolved.st_mtime_ns,
        clean_expected,
    )
    if not clean_expected:
        return fingerprint

    with _VERIFIED_SO_CACHE_LOCK:
        if fingerprint in _VERIFIED_SO_CACHE:
            return fingerprint

    with resolved.open("rb") as fh:
        fst = os.fstat(fh.fileno())
        if not stat.S_ISREG(fst.st_mode):
            raise RuntimeError("refusing to load non-regular shared library")
        if (fst.st_mode & 0o022) != 0:
            raise RuntimeError("refusing to load group/world-writable shared library")
        digest = _file_sha256_chunked(fh)

    if digest != clean_expected:
        raise RuntimeError(f"native shared library SHA-256 mismatch (got {digest}, expected {clean_expected})")

    verified_fp = (
        str(resolved),
        fst.st_dev,
        fst.st_ino,
        fst.st_size,
        fst.st_mtime_ns,
        clean_expected,
    )
    with _VERIFIED_SO_CACHE_LOCK:
        if len(_VERIFIED_SO_CACHE) >= _VERIFIED_SO_CACHE_MAX:
            _VERIFIED_SO_CACHE.clear()
        _VERIFIED_SO_CACHE.add(verified_fp)
    return verified_fp


def validate_shared_library_file(
    library_path: str,
    *,
    expected_sha256: str = "",
) -> pathlib.Path:
    """Verify a native shared library is a non-symlink regular file without group/world write bits."""
    fp = get_verified_library_fingerprint(library_path, expected_sha256=expected_sha256)
    return pathlib.Path(fp[0])


def xnu_io_encrypt(raw: bytes) -> bytes | None:
    global _XNU_LOADED, _XNU_LIB
    if not raw:
        return None
    with _XNU_LOCK:
        if not _XNU_LOADED:
            _XNU_LOADED = True
            cand = os.environ.get("SIDECAR_NAC_XNU_LIB_PATH", "").strip() or "/app/nac-cache/libxnu_io_enc.so"
            expected_sha = os.environ.get("SIDECAR_NAC_XNU_LIB_SHA256", "").strip()
            try:
                safe_path = validate_shared_library_file(cand, expected_sha256=expected_sha)
                lib = C.CDLL(str(safe_path))
                lib.xnu_io_encrypt.argtypes = [C.c_char_p, C.c_size_t, C.c_void_p]
                lib.xnu_io_encrypt.restype = C.c_int32
                _XNU_LIB = lib
            except (OSError, RuntimeError):
                _XNU_LIB = None
        lib = _XNU_LIB
    if lib is None:
        return None
    out = (C.c_ubyte * 17)()
    rc = lib.xnu_io_encrypt(bytes(raw), len(raw), C.byref(out))
    if rc != 0:
        return None
    return bytes(out)


def derive_deterministic_rom(device_id: str, serial: str, mac_address: bytes) -> bytes:
    """Derive a 6-byte ROM distinct from mac_address for identity_version >= 3."""
    clean_dev = str(device_id or "").strip().upper()
    clean_serial = str(serial or "").strip().upper()
    mac_hex = bytes(mac_address).hex().lower()
    digest = hashlib.sha256(f"intel-rom-v1:{clean_dev}:{clean_serial}:{mac_hex}".encode("utf-8")).digest()
    rom = bytearray(digest[:6])
    if bytes(rom) == bytes(mac_address):
        rom[5] ^= 0xFF
    return bytes(rom)


def build_joined_os_config_bytes(
    mac_address: bytes,
    serial: str,
    device_id: str,
    hardware_profile: dict | None = None,
    identity_version: int = 0,
    rom_hex: str | None = None,
) -> bytes:
    hp = normalize_hardware_profile(hardware_profile)
    platform_uuid, root_uuid = device_hardware_uuids(device_id, identity_version)
    if is_intel_mac_model(hp["model_identifier"]):
        plat_obj = uuid.UUID(platform_uuid)
        root_obj = uuid.UUID(root_uuid)
        plat_str = str(plat_obj).upper()
        root_str = str(root_obj).upper()
        clean_serial = serial.strip().upper()
        rom = None
        if rom_hex:
            cleaned_rom = str(rom_hex).replace(":", "").strip()
            if len(cleaned_rom) == 12:
                try:
                    rom = bytes.fromhex(cleaned_rom)
                except ValueError:
                    rom = None
        if rom is None:
            if identity_version >= 3:
                rom = derive_deterministic_rom(device_id, clean_serial, mac_address)
            else:
                rom = bytes(mac_address)
        mlb = derive_opencore_mlb(hp["model_identifier"], clean_serial)
        fields = [
            proto_field(1, hp["model_identifier"]),
            proto_field(2, mac_address),
            proto_field(3, clean_serial),
            proto_field(4, plat_str),
            proto_field(5, root_str),
            proto_field(6, hp["board_id"]),
            proto_field(7, hp["os_build"]),
        ]
        serial_enc = xnu_io_encrypt(clean_serial.encode("ascii"))
        plat_enc = xnu_io_encrypt(plat_obj.bytes)
        root_enc = xnu_io_encrypt(root_obj.bytes)
        rom_enc = xnu_io_encrypt(rom)
        mlb_enc = xnu_io_encrypt(mlb.encode("ascii"))
        if serial_enc and plat_enc and root_enc and rom_enc and mlb_enc:
            fields.extend([
                proto_field(8, serial_enc),
                proto_field(9, plat_enc),
                proto_field(10, root_enc),
                proto_field(11, rom),
                proto_field(12, rom_enc),
                proto_field(13, mlb),
                proto_field(14, mlb_enc),
            ])
        else:
            fields.extend([
                proto_field(11, rom),
                proto_field(13, mlb),
            ])
        inner = b"".join(fields)
    else:
        inner = b"".join([
            proto_field(1, hp["model_identifier"]),
            proto_field(2, mac_address),
            proto_field(3, serial),
            proto_field(4, platform_uuid),
            proto_field(5, root_uuid),
            proto_field(6, hp["board_id"]),
            proto_field(7, hp["os_build"]),
        ])
    return b"".join([
        proto_field(1, inner),
        proto_field(2, hp["os_version"]),
        varint(3 << 3) + varint(hp["os_build_num"]),
        proto_field(4, device_id),
        proto_field(5, hp["helper_user_agent"]),
        proto_field(6, hp["helper_version"]),
    ])


def device_hardware_uuids(device_id: str, identity_version: int = 0) -> tuple[str, str]:
    if type(identity_version) is not int or identity_version not in (0, 1, 2, 3):
        raise ValueError("unsupported identity_version")
    if identity_version < 2:
        return device_id, device_id
    namespace = uuid.UUID(device_id)
    return (
        str(uuid.uuid5(namespace, "icloud-mail-platform-v2")),
        str(uuid.uuid5(namespace, "icloud-mail-root-v2")),
    )


def verify_library_sha256(library_path: str) -> pathlib.Path:
    expected = expected_linux_sha256()
    try:
        return validate_shared_library_file(library_path, expected_sha256=expected)
    except RuntimeError as exc:
        if "SHA-256 mismatch" in str(exc):
            raise RuntimeError(str(exc).replace("native shared library", "native Linux module")) from exc
        raise


class Bridge:
    def __init__(self, library_path: str):
        path = verify_library_sha256(library_path)
        self.library = C.CDLL(str(path))
        self.library.frb_get_rust_content_hash.restype = C.c_int32
        if self.library.frb_get_rust_content_hash() != EXPECTED_CONTENT_HASH:
            raise RuntimeError("native FRB content hash mismatch")
        self.library.rust_vec_u8_new.argtypes = [C.c_int32]
        self.library.rust_vec_u8_new.restype = C.c_void_p
        self.library.frb_pde_ffi_dispatcher_sync.argtypes = [
            C.c_int32, C.c_void_p, C.c_int32, C.c_int32,
        ]
        self.library.frb_pde_ffi_dispatcher_sync.restype = SyncResult
        self.library.free_wire_sync_rust2dart_sse.argtypes = [SyncResult]
        self.library.free_wire_sync_rust2dart_sse.restype = None
        self.library.frb_pde_ffi_dispatcher_primary.argtypes = [
            C.c_int32, C.c_int64, C.c_void_p, C.c_int32, C.c_int32,
        ]
        self.library.frb_pde_ffi_dispatcher_primary.restype = None
        self._port_lock = threading.Lock()
        self._next_port = 1
        self._pending: dict[int, queue.Queue] = {}

        def post(port, obj_ptr):
            if not obj_ptr:
                return False
            obj = obj_ptr.contents
            if obj.kind == 8:
                data = obj.value.external
                try:
                    if data.length < 0 or (data.length > 0 and not data.data):
                        return False
                    payload = C.string_at(data.data, data.length) if data.length > 0 else b""
                finally:
                    if data.callback:
                        C.CFUNCTYPE(None, C.c_void_p, C.c_void_p)(data.callback)(None, data.peer)
                with self._port_lock:
                    slot = self._pending.get(int(port))
                if slot is not None:
                    try:
                        slot.put_nowait(payload)
                    except queue.Full:
                        pass
                return True
            if obj.kind == 7:
                data = obj.value.typed
                if data.length < 0 or (data.length > 0 and not data.data):
                    return False
                payload = C.string_at(data.data, data.length) if data.length > 0 else b""
                with self._port_lock:
                    slot = self._pending.get(int(port))
                if slot is not None:
                    try:
                        slot.put_nowait(payload)
                    except queue.Full:
                        pass
                return True
            return False

        self.callback = C.CFUNCTYPE(C.c_bool, C.c_int64, C.POINTER(Object))(post)
        self.library.store_dart_post_cobject.argtypes = [C.c_void_p]
        self.library.store_dart_post_cobject(self.callback)

    def prepare(self, data: bytes):
        ptr = self.library.rust_vec_u8_new(len(data))
        if not ptr:
            raise RuntimeError("native buffer allocation returned NULL")
        if data:
            C.memmove(ptr, data, len(data))
        return ptr

    def unwrap(self, result: bytes) -> bytes:
        if not result or result[0] != 0:
            raise RuntimeError(f"native call failed status={result[0] if result else -1}")
        return result[1:]

    def sync(self, func: int, data: bytes = b"") -> bytes:
        res = self.library.frb_pde_ffi_dispatcher_sync(func, self.prepare(data), len(data), len(data))
        try:
            if res.length < 0 or (res.length > 0 and not res.ptr):
                raise RuntimeError("invalid native sync response")
            raw = C.string_at(res.ptr, res.length) if res.length > 0 else b""
        finally:
            self.library.free_wire_sync_rust2dart_sse(res)
        return self.unwrap(raw)

    def call(self, func: int, data: bytes = b"", timeout: float = 45.0) -> bytes:
        slot: queue.Queue = queue.Queue(maxsize=1)
        with self._port_lock:
            port = self._next_port
            self._next_port += 1
            self._pending[port] = slot
        try:
            self.library.frb_pde_ffi_dispatcher_primary(func, port, self.prepare(data), len(data), len(data))
            raw = slot.get(timeout=timeout)
        finally:
            with self._port_lock:
                self._pending.pop(port, None)
        return self.unwrap(raw)

    def handle(self, result: bytes, kind: str) -> "Handle":
        if len(result) != 12:
            raise RuntimeError("invalid native handle length")
        return Handle(self, struct.unpack("<Qi", result), kind)


class Handle:
    _ARC_PREFIX = (
        "frbgen_bluebubbles_rust_arc_"
    )
    _ARC_SUFFIX = (
        "_RustOpaque_flutter_rust_bridgefor_generatedRustAutoOpaqueInner"
    )

    def __init__(self, bridge: Bridge, value, kind: str):
        self.bridge = bridge
        self.value = value
        self.kind = kind
        self._lock = threading.Lock()
        self._consumed = False
        self._closed = False

    def pack(self, owned: bool = False) -> bytes:
        with self._lock:
            if self._closed or self._consumed:
                raise RuntimeError(f"native handle {self.kind} already released")
            ptr = self.value[0]
            if owned:
                self._consumed = True
                return struct.pack("<Q", ptr)
        sym = f"{self._ARC_PREFIX}increment_strong_count{self._ARC_SUFFIX}{self.kind}"
        inc = getattr(self.bridge.library, sym)
        inc.argtypes = [C.c_void_p]
        inc.restype = None
        inc(ptr)
        return struct.pack("<Q", ptr)

    def close(self) -> None:
        with self._lock:
            if self._closed or self._consumed:
                return
            self._closed = True
            ptr = self.value[0]
        if not ptr:
            return
        sym = f"{self._ARC_PREFIX}decrement_strong_count{self._ARC_SUFFIX}{self.kind}"
        dec = getattr(self.bridge.library, sym, None)
        if dec is None:
            return
        dec.argtypes = [C.c_void_p]
        dec.restype = None
        dec(ptr)

    def __enter__(self) -> "Handle":
        return self

    def __exit__(self, *_exc) -> None:
        self.close()

    def __del__(self) -> None:
        try:
            self.close()
        except Exception:
            pass
