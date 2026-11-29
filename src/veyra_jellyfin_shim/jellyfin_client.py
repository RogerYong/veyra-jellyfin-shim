from __future__ import annotations

import asyncio
import json
import logging
from dataclasses import dataclass
from pathlib import Path
from typing import Any
from urllib.parse import urlencode, urlparse, urlunparse

import httpx

from .config import ShimConfig, map_media_path

log = logging.getLogger("veyra.jellyfin")

TICKS_PER_SECOND = 10_000_000


@dataclass
class ResolvedMedia:
    item_id: str
    media_source_id: str
    target_path: str
    subtitle_path: str | None
    is_local: bool
    play_method: str  # "DirectPlay" | "DirectStream"


class JellyfinClient:
    def __init__(self, cfg: ShimConfig) -> None:
        self.cfg = cfg
        self.token: str = ""
        self.user_id: str = cfg.auth.user_id
        self._state_file = cfg.config_dir / "auth_state.json"
        self._http = httpx.AsyncClient(base_url=cfg.jellyfin_url, timeout=15.0, trust_env=False)

    async def close(self) -> None:
        await self._http.aclose()

    def _auth_header(self, with_token: bool = True) -> str:
        parts = [
            f'MediaBrowser Client="{self.cfg.client_name}"',
            f'Device="{self.cfg.device_name}"',
            f'DeviceId="{self.cfg.device_id}"',
            f'Version="{self.cfg.client_version}"',
        ]
        if with_token and self.token:
            parts.append(f'Token="{self.token}"')
        return ", ".join(parts)

    def _headers(self, with_token: bool = True) -> dict[str, str]:
        h = {
            "Authorization": self._auth_header(with_token=with_token),
            "Accept": "application/json",
        }
        if with_token and self.token:
            h["X-MediaBrowser-Token"] = self.token
        return h

    def _load_cached_auth(self) -> bool:
        if not self._state_file.is_file():
            return False
        try:
            data = json.loads(self._state_file.read_text(encoding="utf-8"))
            if data.get("jellyfin_url") == self.cfg.jellyfin_url and data.get("token"):
                self.token = data["token"]
                if not self.user_id:
                    self.user_id = data.get("user_id", "")
                return True
        except Exception:
            pass
        return False

    def _save_cached_auth(self) -> None:
        try:
            self._state_file.write_text(
                json.dumps(
                    {
                        "jellyfin_url": self.cfg.jellyfin_url,
                        "token": self.token,
                        "user_id": self.user_id,
                    },
                    indent=2,
                ),
                encoding="utf-8",
            )
        except Exception as exc:
            log.warning("Failed to save auth_state.json: %s", exc)

    async def authenticate(self) -> None:
        mode = self.cfg.auth.mode
        if mode == "api_key":
            if not self.cfg.auth.api_key:
                raise ValueError("auth.mode='api_key' requires auth.api_key")
            self.token = self.cfg.auth.api_key
            if not self.user_id:
                await self._resolve_user_id()
            return

        if self._load_cached_auth():
            try:
                r = await self._http.get("/Users/Me", headers=self._headers())
                if r.status_code == 200:
                    me = r.json()
                    self.user_id = me.get("Id", self.user_id)
                    log.info("Reused cached Jellyfin session for user %s", me.get("Name", self.user_id))
                    return
            except Exception:
                pass
            self.token = ""

        if mode == "password":
            if not self.cfg.auth.username:
                raise ValueError("auth.mode='password' requires auth.username")
            resp = await self._http.post(
                "/Users/AuthenticateByName",
                headers=self._headers(with_token=False),
                json={"Username": self.cfg.auth.username, "Pw": self.cfg.auth.password},
            )
            resp.raise_for_status()
            data = resp.json()
            self.token = data["AccessToken"]
            self.user_id = data["User"]["Id"]
            self._save_cached_auth()
            log.info("Authenticated as %s (%s)", data["User"].get("Name"), self.user_id)
            return

        if mode == "quick_connect":
            init_resp = await self._http.post(
                "/QuickConnect/Initiate",
                headers=self._headers(with_token=False),
            )
            init_resp.raise_for_status()
            qc = init_resp.json()
            secret = qc["Secret"]
            code = qc["Code"]
            log.warning("Quick Connect code: %s (enter in Jellyfin -> Quick Connect)", code)
            print(f"\n>>> Jellyfin Quick Connect Code: {code} <<<\n", flush=True)
            while True:
                await asyncio.sleep(2.0)
                chk = await self._http.get(
                    "/QuickConnect/Connect",
                    params={"Secret": secret},
                    headers=self._headers(with_token=False),
                )
                chk.raise_for_status()
                if chk.json().get("Authenticated"):
                    break
            auth_resp = await self._http.post(
                "/Users/AuthenticateWithQuickConnect",
                headers=self._headers(with_token=False),
                json={"Secret": secret},
            )
            auth_resp.raise_for_status()
            data = auth_resp.json()
            self.token = data["AccessToken"]
            self.user_id = data["User"]["Id"]
            self._save_cached_auth()
            log.info("Quick Connect authenticated as %s", data["User"].get("Name"))
            return

        raise ValueError(f"Unsupported auth.mode: {mode}")

    async def _resolve_user_id(self) -> None:
        resp = await self._http.get("/Users", headers=self._headers())
        resp.raise_for_status()
        users = resp.json()
        if not users:
            raise RuntimeError("No Jellyfin users returned by /Users")
        if self.cfg.auth.username:
            for u in users:
                if u.get("Name", "").lower() == self.cfg.auth.username.lower():
                    self.user_id = u["Id"]
                    return
        self.user_id = users[0]["Id"]
        log.info("Resolved Jellyfin user_id=%s (%s)", self.user_id, users[0].get("Name"))

    def websocket_url(self) -> str:
        parsed = urlparse(self.cfg.jellyfin_url)
        ws_scheme = "wss" if parsed.scheme == "https" else "ws"
        query = urlencode({"api_key": self.token, "deviceId": self.cfg.device_id})
        base_path = parsed.path.rstrip("/") + "/socket"
        return urlunparse((ws_scheme, parsed.netloc, base_path, "", query, ""))

    async def register_capabilities(self) -> None:
        payload = {
            "PlayableMediaTypes": ["Video", "Audio"],
            "SupportedCommands": [
                "Play",
                "PlayState",
                "PlayNext",
                "PlayMediaSource",
                "DisplayMessage",
                "SetAudioStreamIndex",
                "SetSubtitleStreamIndex",
            ],
            "SupportsMediaControl": True,
            "SupportsPersistentIdentifier": True,
        }
        resp = await self._http.post(
            "/Sessions/Capabilities/Full",
            headers=self._headers(),
            json=payload,
        )
        resp.raise_for_status()
        log.info("Registered Jellyfin cast device '%s' (id=%s)", self.cfg.device_name, self.cfg.device_id)

    async def get_playback_info(self, item_id: str, media_source_id: str | None = None) -> dict[str, Any]:
        params: dict[str, Any] = {}
        if self.user_id:
            params["UserId"] = self.user_id
        if media_source_id:
            params["MediaSourceId"] = media_source_id
        resp = await self._http.post(
            f"/Items/{item_id}/PlaybackInfo",
            headers=self._headers(),
            params=params,
            json={"UserId": self.user_id} if self.user_id else {},
        )
        resp.raise_for_status()
        return resp.json()

    def resolve_media_target(
        self,
        item_id: str,
        playback_info: dict[str, Any],
        media_source_id: str | None = None,
        subtitle_index: int | None = None,
    ) -> ResolvedMedia:
        sources = playback_info.get("MediaSources") or []
        chosen: dict[str, Any] | None = None
        if media_source_id:
            for s in sources:
                if s.get("Id") == media_source_id:
                    chosen = s
                    break
        if chosen is None and sources:
            chosen = sources[0]

        resolved_source_id = (chosen or {}).get("Id") or media_source_id or item_id
        remote_path = (chosen or {}).get("Path", "")

        mapped_video: str | None = None
        if self.cfg.prefer_smb_over_http and remote_path:
            mapped_video = map_media_path(remote_path, self.cfg.path_mappings)

        mapped_sub: str | None = None
        if chosen and subtitle_index is not None and subtitle_index >= 0:
            for stream in chosen.get("MediaStreams", []):
                if stream.get("Type") == "Subtitle" and stream.get("Index") == subtitle_index:
                    if stream.get("IsExternal") and stream.get("Path"):
                        mapped_sub = map_media_path(stream["Path"], self.cfg.path_mappings)
                    break

        if mapped_video:
            return ResolvedMedia(
                item_id=item_id,
                media_source_id=resolved_source_id,
                target_path=mapped_video,
                subtitle_path=mapped_sub,
                is_local=True,
                play_method="DirectPlay",
            )

        query = urlencode(
            {
                "static": "true",
                "MediaSourceId": resolved_source_id,
                "api_key": self.token,
            }
        )
        stream_url = f"{self.cfg.jellyfin_url}/Videos/{item_id}/stream?{query}"
        return ResolvedMedia(
            item_id=item_id,
            media_source_id=resolved_source_id,
            target_path=stream_url,
            subtitle_path=mapped_sub,
            is_local=False,
            play_method="DirectStream",
        )

    async def report_playing(
        self,
        item_id: str,
        media_source_id: str,
        play_session_id: str,
        position_sec: float,
        paused: bool,
        play_method: str = "DirectPlay",
        playlist_item_id: str | None = None,
        now_playing_queue: list[dict[str, str]] | None = None,
    ) -> None:
        payload: dict[str, Any] = {
            "ItemId": item_id,
            "MediaSourceId": media_source_id,
            "PlaySessionId": play_session_id,
            "PositionTicks": max(0, int(position_sec * TICKS_PER_SECOND)),
            "IsPaused": paused,
            "CanSeek": True,
            "PlayMethod": play_method,
        }
        if playlist_item_id:
            payload["PlaylistItemId"] = playlist_item_id
        if now_playing_queue:
            payload["NowPlayingQueue"] = now_playing_queue
        resp = await self._http.post("/Sessions/Playing", headers=self._headers(), json=payload)
        resp.raise_for_status()

    async def report_progress(
        self,
        item_id: str,
        media_source_id: str,
        play_session_id: str,
        position_sec: float,
        paused: bool,
        play_method: str = "DirectPlay",
        playlist_item_id: str | None = None,
        now_playing_queue: list[dict[str, str]] | None = None,
    ) -> None:
        payload: dict[str, Any] = {
            "ItemId": item_id,
            "MediaSourceId": media_source_id,
            "PlaySessionId": play_session_id,
            "PositionTicks": max(0, int(position_sec * TICKS_PER_SECOND)),
            "IsPaused": paused,
            "CanSeek": True,
            "PlayMethod": play_method,
        }
        if playlist_item_id:
            payload["PlaylistItemId"] = playlist_item_id
        if now_playing_queue:
            payload["NowPlayingQueue"] = now_playing_queue
        resp = await self._http.post("/Sessions/Playing/Progress", headers=self._headers(), json=payload)
        resp.raise_for_status()

    async def report_stopped(
        self,
        item_id: str,
        media_source_id: str,
        play_session_id: str,
        position_sec: float,
        playlist_item_id: str | None = None,
    ) -> None:
        payload: dict[str, Any] = {
            "ItemId": item_id,
            "MediaSourceId": media_source_id,
            "PlaySessionId": play_session_id,
            "PositionTicks": max(0, int(position_sec * TICKS_PER_SECOND)),
        }
        if playlist_item_id:
            payload["PlaylistItemId"] = playlist_item_id
        resp = await self._http.post("/Sessions/Playing/Stopped", headers=self._headers(), json=payload)
        resp.raise_for_status()
