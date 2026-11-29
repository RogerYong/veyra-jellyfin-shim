from __future__ import annotations

import json
import socket
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any


@dataclass(frozen=True)
class PathMapping:
    source_prefix: str
    target_prefix: str


@dataclass
class AuthConfig:
    mode: str = "api_key"  # "api_key" | "password" | "quick_connect"
    api_key: str = ""
    user_id: str = ""
    username: str = ""
    password: str = ""


@dataclass
class ShimConfig:
    jellyfin_url: str
    auth: AuthConfig
    device_name: str = f"Veyra ({socket.gethostname()})"
    device_id: str = f"veyra-shim-{socket.gethostname().lower()}"
    client_name: str = "Veyra"
    client_version: str = "2.2.2"
    veyra_exe: str = ""
    veyra_args: list[str] = field(default_factory=list)
    ipc_pipe_name: str = "veyra-qml-ipc"
    prefer_smb_over_http: bool = True
    progress_interval_sec: float = 2.0
    tray: bool = True
    path_mappings: list[PathMapping] = field(default_factory=list)
    config_dir: Path = Path(".")


def _normalize_remote_prefix(prefix: str) -> str:
    p = prefix.strip().replace("\\", "/")
    if len(p) > 1 and not p.endswith("/"):
        p += "/"
    return p


def map_media_path(remote_path: str, mappings: list[PathMapping]) -> str | None:
    """Map a Jellyfin server path (e.g. /media/tv/ep1.mkv) to a local/SMB Windows path."""
    if not remote_path or not mappings:
        return None

    normalized_remote = remote_path.strip().replace("\\", "/")
    # Longest matching prefix wins
    sorted_maps = sorted(
        mappings,
        key=lambda m: len(_normalize_remote_prefix(m.source_prefix)),
        reverse=True,
    )
    for mapping in sorted_maps:
        src = _normalize_remote_prefix(mapping.source_prefix)
        if not src:
            continue
        # Compare without trailing slash if exact match, or with trailing slash for prefix
        src_no_slash = src.rstrip("/")
        if normalized_remote == src_no_slash or normalized_remote.startswith(src):
            rel = normalized_remote[len(src):] if normalized_remote.startswith(src) else ""
            rel_win = rel.lstrip("/").replace("/", "\\")
            target = mapping.target_prefix.strip().replace("/", "\\")
            if rel_win and not target.endswith("\\"):
                target += "\\"
            return target + rel_win
    return None


def load_config(path: str | Path) -> ShimConfig:
    cfg_path = Path(path).resolve()
    raw: dict[str, Any] = json.loads(cfg_path.read_text(encoding="utf-8"))

    auth_raw = raw.get("auth", {})
    auth = AuthConfig(
        mode=str(auth_raw.get("mode", "api_key")).strip().lower(),
        api_key=str(auth_raw.get("api_key", "")).strip(),
        user_id=str(auth_raw.get("user_id", "")).strip(),
        username=str(auth_raw.get("username", "")).strip(),
        password=str(auth_raw.get("password", "")),
    )

    mappings: list[PathMapping] = []
    for item in raw.get("path_mappings", []):
        src = str(item.get("from", "")).strip()
        dst = str(item.get("to", "")).strip()
        if src and dst:
            mappings.append(PathMapping(source_prefix=src, target_prefix=dst))

    url = str(raw.get("jellyfin_url", "")).strip().rstrip("/")
    if not url:
        raise ValueError("config.json missing 'jellyfin_url'")

    return ShimConfig(
        jellyfin_url=url,
        auth=auth,
        device_name=str(raw.get("device_name", f"Veyra ({socket.gethostname()})")).strip(),
        device_id=str(raw.get("device_id", f"veyra-shim-{socket.gethostname().lower()}")).strip(),
        client_name=str(raw.get("client_name", "Veyra")).strip(),
        client_version=str(raw.get("client_version", "2.2.2")).strip(),
        veyra_exe=str(raw.get("veyra_exe", "")).strip(),
        veyra_args=[str(x) for x in raw.get("veyra_args", [])],
        ipc_pipe_name=str(raw.get("ipc_pipe_name", "veyra-qml-ipc")).strip() or "veyra-qml-ipc",
        prefer_smb_over_http=bool(raw.get("prefer_smb_over_http", True)),
        progress_interval_sec=max(0.5, float(raw.get("progress_interval_sec", 2.0))),
        tray=bool(raw.get("tray", True)),
        path_mappings=mappings,
        config_dir=cfg_path.parent,
    )
