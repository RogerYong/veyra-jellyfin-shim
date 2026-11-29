from __future__ import annotations

import asyncio
import json
import logging
import uuid
from dataclasses import dataclass
from typing import Any, Callable

import websockets

from .config import ShimConfig
from .jellyfin_client import JellyfinClient, TICKS_PER_SECOND
from .veyra_ipc import VeyraIpcClient

log = logging.getLogger("veyra.bridge")


@dataclass
class ActiveSession:
    item_id: str
    media_source_id: str
    play_session_id: str
    target_path: str
    play_method: str
    last_position_sec: float = 0.0
    last_paused: bool = False
    started_reported: bool = False


class JellyfinVeyraBridge:
    def __init__(
        self,
        cfg: ShimConfig,
        on_state_change: Callable[[str], None] | None = None,
    ) -> None:
        self.cfg = cfg
        self.jf = JellyfinClient(cfg)
        self.ipc = VeyraIpcClient(
            pipe_name=cfg.ipc_pipe_name,
            veyra_exe=cfg.veyra_exe,
            extra_args=cfg.veyra_args,
        )
        self.session: ActiveSession | None = None
        self._stop_event = asyncio.Event()
        self._on_state_change = on_state_change
        self._session_lock = asyncio.Lock()

    def request_stop(self) -> None:
        self._stop_event.set()

    def _notify(self, text: str) -> None:
        if self._on_state_change:
            try:
                self._on_state_change(text)
            except Exception:
                pass

    async def run(self) -> None:
        await self.jf.authenticate()
        progress_task = asyncio.create_task(self._progress_loop())
        try:
            backoff = 1.0
            while not self._stop_event.is_set():
                ws_url = self.jf.websocket_url()
                try:
                    log.info("Connecting Jellyfin WebSocket...")
                    self._notify("Connecting...")
                    async with websockets.connect(
                        ws_url,
                        ping_interval=None,
                        proxy=None,
                        additional_headers={"Authorization": self.jf._auth_header()},
                    ) as ws:
                        await self.jf.register_capabilities()
                        backoff = 1.0
                        self._notify(f"Connected: {self.cfg.device_name}")
                        await self._ws_loop(ws)
                except asyncio.CancelledError:
                    raise
                except Exception as exc:
                    if self._stop_event.is_set():
                        break
                    log.warning("WebSocket disconnected (%s); retrying in %.1fs", exc, backoff)
                    self._notify(f"Reconnecting ({backoff:.0f}s)...")
                    try:
                        await asyncio.wait_for(self._stop_event.wait(), timeout=backoff)
                    except asyncio.TimeoutError:
                        pass
                    backoff = min(30.0, backoff * 2.0)
        finally:
            progress_task.cancel()
            await asyncio.gather(progress_task, return_exceptions=True)
            await self._finalize_active_session()
            await self.jf.close()

    async def _ws_loop(self, ws: Any) -> None:
        while not self._stop_event.is_set():
            recv_task = asyncio.create_task(ws.recv())
            stop_task = asyncio.create_task(self._stop_event.wait())
            done, pending = await asyncio.wait(
                {recv_task, stop_task},
                return_when=asyncio.FIRST_COMPLETED,
            )
            for p in pending:
                p.cancel()
            if stop_task in done:
                return
            raw = recv_task.result()
            if not raw:
                continue
            try:
                msg = json.loads(raw)
            except json.JSONDecodeError:
                continue
            msg_type = msg.get("MessageType", "")
            data = msg.get("Data")
            if msg_type == "ForceKeepAlive":
                await ws.send(json.dumps({"MessageType": "KeepAlive"}))
            elif msg_type == "KeepAlive":
                pass
            elif msg_type in ("Play", "PlayNow"):
                if isinstance(data, dict):
                    await self._handle_play(data)
            elif msg_type == "Playstate":
                if isinstance(data, dict):
                    await self._handle_playstate(data)

    async def _handle_play(self, data: dict[str, Any]) -> None:
        item_ids = data.get("ItemIds") or []
        if not item_ids:
            log.warning("Received Play without ItemIds: %s", data)
            return
        item_id = str(item_ids[0])
        media_source_id = data.get("MediaSourceId")
        start_ticks = int(data.get("StartPositionTicks") or 0)
        start_sec = start_ticks / TICKS_PER_SECOND if start_ticks > 0 else 0.0
        sub_idx = data.get("SubtitleStreamIndex")

        async with self._session_lock:
            await self._finalize_active_session()
            info = await self.jf.get_playback_info(item_id, media_source_id)
            resolved = self.jf.resolve_media_target(
                item_id=item_id,
                playback_info=info,
                media_source_id=media_source_id,
                subtitle_index=sub_idx if isinstance(sub_idx, int) else None,
            )
            play_session_id = str(info.get("PlaySessionId") or uuid.uuid4().hex)
            log.info(
                "Cast Play item=%s method=%s start=%.1fs target=%s sub=%s",
                item_id,
                resolved.play_method,
                start_sec,
                resolved.target_path,
                resolved.subtitle_path,
            )
            await self.ipc.open_media(
                path=resolved.target_path,
                start_position_sec=start_sec,
                subtitle_path=resolved.subtitle_path,
                activate=True,
            )
            self.session = ActiveSession(
                item_id=item_id,
                media_source_id=resolved.media_source_id,
                play_session_id=play_session_id,
                target_path=resolved.target_path,
                play_method=resolved.play_method,
                last_position_sec=start_sec,
                last_paused=False,
                started_reported=False,
            )
            self._notify(f"Playing: {item_id}")

    async def _handle_playstate(self, data: dict[str, Any]) -> None:
        cmd = str(data.get("Command", "")).strip()
        log.info("Received Playstate command: %s", cmd)
        if cmd == "Pause":
            await self.ipc.pause()
        elif cmd == "Unpause":
            await self.ipc.resume()
        elif cmd == "PlayPause":
            await self.ipc.toggle_pause()
        elif cmd == "Stop":
            await self.ipc.stop()
            async with self._session_lock:
                await self._finalize_active_session()
        elif cmd == "Seek":
            ticks = int(data.get("SeekPositionTicks") or 0)
            await self.ipc.seek(ticks / TICKS_PER_SECOND)

    async def _finalize_active_session(self) -> None:
        sess = self.session
        if sess is None:
            return
        self.session = None
        if sess.started_reported:
            try:
                await self.jf.report_stopped(
                    item_id=sess.item_id,
                    media_source_id=sess.media_source_id,
                    play_session_id=sess.play_session_id,
                    position_sec=sess.last_position_sec,
                )
                log.info("Reported Stopped item=%s pos=%.1fs", sess.item_id, sess.last_position_sec)
            except Exception as exc:
                log.warning("Failed to report Stopped: %s", exc)
        self._notify(f"Connected: {self.cfg.device_name}")

    async def _progress_loop(self) -> None:
        while not self._stop_event.is_set():
            await asyncio.sleep(self.cfg.progress_interval_sec)
            async with self._session_lock:
                sess = self.session
                if sess is None:
                    continue
                try:
                    st = await self.ipc.status()
                except OSError:
                    await self._finalize_active_session()
                    continue
                if not st.get("ok"):
                    continue

                state = st.get("state", "idle")
                pos = float(st.get("positionSec", 0.0))
                paused = bool(st.get("paused", False))

                if state in ("stopped", "idle") and sess.started_reported:
                    await self._finalize_active_session()
                    continue

                if state in ("playing", "paused"):
                    sess.last_position_sec = pos
                    sess.last_paused = paused
                    try:
                        if not sess.started_reported:
                            await self.jf.report_playing(
                                item_id=sess.item_id,
                                media_source_id=sess.media_source_id,
                                play_session_id=sess.play_session_id,
                                position_sec=pos,
                                paused=paused,
                                play_method=sess.play_method,
                            )
                            sess.started_reported = True
                            log.info("Reported Playing item=%s pos=%.1fs", sess.item_id, pos)
                        else:
                            await self.jf.report_progress(
                                item_id=sess.item_id,
                                media_source_id=sess.media_source_id,
                                play_session_id=sess.play_session_id,
                                position_sec=pos,
                                paused=paused,
                                play_method=sess.play_method,
                            )
                    except Exception as exc:
                        log.warning("Progress sync error: %s", exc)
