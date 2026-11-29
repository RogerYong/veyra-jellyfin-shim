from __future__ import annotations

import asyncio
import json
import logging
import os
import uuid
from dataclasses import dataclass
from typing import Any, Callable

import websockets

from .config import ShimConfig
from .jellyfin_client import JellyfinClient, TICKS_PER_SECOND
from .veyra_ipc import VeyraIpcClient

log = logging.getLogger("veyra.bridge")


def _norm_path(path: str) -> str:
    return os.path.normcase(os.path.normpath(path)) if path else ""


@dataclass
class QueueItem:
    item_id: str
    playlist_item_id: str
    media_source_id: str | None = None
    subtitle_index: int | None = None
    target_path: str = ""


@dataclass
class ActiveSession:
    item_id: str
    media_source_id: str
    play_session_id: str
    target_path: str
    play_method: str
    playlist_item_id: str = ""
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
        self.queue: list[QueueItem] = []
        self.queue_index: int = -1
        self._user_stopped: bool = False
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

    def _now_playing_queue(self) -> list[dict[str, str]]:
        return [{"Id": q.item_id, "PlaylistItemId": q.playlist_item_id} for q in self.queue]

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

    async def _resolve_queue_paths(self, items: list[QueueItem]) -> list[str]:
        paths: list[str] = []
        for q in items:
            if not q.target_path:
                try:
                    info = await self.jf.get_playback_info(q.item_id, q.media_source_id)
                    resolved = self.jf.resolve_media_target(
                        item_id=q.item_id,
                        playback_info=info,
                        media_source_id=q.media_source_id,
                        subtitle_index=q.subtitle_index,
                    )
                    q.target_path = resolved.target_path
                    if not q.media_source_id:
                        q.media_source_id = resolved.media_source_id
                except Exception as exc:
                    log.debug("Failed pre-resolving queue item %s: %s", q.item_id, exc)
            if q.target_path:
                paths.append(q.target_path)
        return paths

    async def _sync_veyra_playlist(self) -> None:
        if not self.queue:
            try:
                await self.ipc.playlist_clear()
            except Exception:
                pass
            return
        paths = await self._resolve_queue_paths(self.queue)
        if not paths:
            return
        try:
            # Keep Veyra's local autoAdvance disabled while Jellyfin shim owns queue progression
            await self.ipc.playlist_set(paths=paths, auto_advance=False, clear=True)
        except Exception as exc:
            log.debug("Veyra playlist sync skipped (%s)", exc)

    async def _open_queue_index(self, index: int, start_sec: float = 0.0) -> None:
        if index < 0 or index >= len(self.queue):
            return
        q = self.queue[index]
        self.queue_index = index
        self._user_stopped = False

        await self._finalize_active_session()
        info = await self.jf.get_playback_info(q.item_id, q.media_source_id)
        resolved = self.jf.resolve_media_target(
            item_id=q.item_id,
            playback_info=info,
            media_source_id=q.media_source_id,
            subtitle_index=q.subtitle_index,
        )
        q.target_path = resolved.target_path
        q.media_source_id = resolved.media_source_id
        play_session_id = str(info.get("PlaySessionId") or uuid.uuid4().hex)
        log.info(
            "Cast Play [%d/%d] item=%s method=%s start=%.1fs target=%s sub=%s",
            index + 1,
            len(self.queue),
            q.item_id,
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
            item_id=q.item_id,
            media_source_id=resolved.media_source_id,
            play_session_id=play_session_id,
            target_path=resolved.target_path,
            play_method=resolved.play_method,
            playlist_item_id=q.playlist_item_id,
            last_position_sec=start_sec,
            last_paused=False,
            started_reported=False,
        )
        self._notify(f"Playing [{index + 1}/{len(self.queue)}]: {q.item_id}")

    async def _handle_play(self, data: dict[str, Any]) -> None:
        raw_ids = data.get("ItemIds") or []
        if not raw_ids:
            log.warning("Received Play without ItemIds: %s", data)
            return

        play_cmd = str(data.get("PlayCommand") or "PlayNow").strip()
        media_source_id = data.get("MediaSourceId")
        sub_idx = data.get("SubtitleStreamIndex")
        sub_int = sub_idx if isinstance(sub_idx, int) else None
        start_ticks = int(data.get("StartPositionTicks") or 0)
        start_sec = start_ticks / TICKS_PER_SECOND if start_ticks > 0 else 0.0
        start_index = int(data.get("StartIndex") or 0)

        new_items = [
            QueueItem(
                item_id=str(iid),
                playlist_item_id=f"playlistItem{i}_{uuid.uuid4().hex[:8]}",
                media_source_id=media_source_id if i == 0 else None,
                subtitle_index=sub_int if i == 0 else None,
            )
            for i, iid in enumerate(raw_ids)
        ]

        async with self._session_lock:
            if play_cmd == "PlayNext" and self.session is not None and 0 <= self.queue_index < len(self.queue):
                insert_pos = self.queue_index + 1
                self.queue[insert_pos:insert_pos] = new_items
                log.info("Queued %d item(s) as PlayNext at index %d", len(new_items), insert_pos)
                await self._sync_veyra_playlist()
                return

            if play_cmd == "PlayLast" and self.session is not None and 0 <= self.queue_index < len(self.queue):
                self.queue.extend(new_items)
                log.info("Appended %d item(s) as PlayLast (total=%d)", len(new_items), len(self.queue))
                await self._sync_veyra_playlist()
                return

            self.queue = new_items
            clamped_idx = max(0, min(start_index, len(self.queue) - 1))
            await self._open_queue_index(clamped_idx, start_sec=start_sec)
            if len(self.queue) > 1:
                await self._sync_veyra_playlist()
            else:
                try:
                    await self.ipc.playlist_clear()
                except Exception:
                    pass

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
            self._user_stopped = True
            await self.ipc.stop()
            async with self._session_lock:
                self.queue.clear()
                self.queue_index = -1
                await self._finalize_active_session()
        elif cmd == "Seek":
            ticks = int(data.get("SeekPositionTicks") or 0)
            await self.ipc.seek(ticks / TICKS_PER_SECOND)
        elif cmd == "NextTrack":
            async with self._session_lock:
                if self.queue_index + 1 < len(self.queue):
                    await self._open_queue_index(self.queue_index + 1, start_sec=0.0)
                else:
                    log.info("NextTrack ignored: already at end of queue")
        elif cmd == "PreviousTrack":
            async with self._session_lock:
                if self.queue_index > 0:
                    await self._open_queue_index(self.queue_index - 1, start_sec=0.0)
                else:
                    log.info("PreviousTrack ignored: already at start of queue")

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
                    playlist_item_id=sess.playlist_item_id or None,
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
                ended = bool(st.get("ended", False))
                pos = float(st.get("positionSec", 0.0))
                dur = float(st.get("durationSec", 0.0))
                paused = bool(st.get("paused", False))
                cur_path = str(st.get("path", ""))

                # Detect manual track switch inside Veyra's own Playlist UI
                if cur_path and _norm_path(cur_path) != _norm_path(sess.target_path):
                    matched_idx = next(
                        (
                            idx
                            for idx, q in enumerate(self.queue)
                            if q.target_path and _norm_path(q.target_path) == _norm_path(cur_path)
                        ),
                        None,
                    )
                    if matched_idx is not None and matched_idx != self.queue_index:
                        log.info(
                            "Detected Veyra UI playlist switch -> [%d/%d] %s",
                            matched_idx + 1,
                            len(self.queue),
                            self.queue[matched_idx].item_id,
                        )
                        await self._finalize_active_session()
                        q = self.queue[matched_idx]
                        self.queue_index = matched_idx
                        info = await self.jf.get_playback_info(q.item_id, q.media_source_id)
                        resolved = self.jf.resolve_media_target(
                            item_id=q.item_id,
                            playback_info=info,
                            media_source_id=q.media_source_id,
                            subtitle_index=q.subtitle_index,
                        )
                        sess = ActiveSession(
                            item_id=q.item_id,
                            media_source_id=resolved.media_source_id,
                            play_session_id=str(info.get("PlaySessionId") or uuid.uuid4().hex),
                            target_path=resolved.target_path,
                            play_method=resolved.play_method,
                            playlist_item_id=q.playlist_item_id,
                            last_position_sec=pos,
                            last_paused=paused,
                            started_reported=False,
                        )
                        self.session = sess

                if ended and not self._user_stopped:
                    if dur > 0:
                        sess.last_position_sec = dur
                    await self._finalize_active_session()
                    if self.queue_index + 1 < len(self.queue):
                        try:
                            await self._open_queue_index(self.queue_index + 1, start_sec=0.0)
                        except Exception as exc:
                            log.warning("Auto-advance failed: %s", exc)
                    continue

                if state in ("stopped", "idle") and sess.started_reported:
                    await self._finalize_active_session()
                    continue

                if state in ("playing", "paused"):
                    sess.last_position_sec = pos
                    sess.last_paused = paused
                    queue_payload = self._now_playing_queue() if len(self.queue) > 1 else None
                    try:
                        if not sess.started_reported:
                            await self.jf.report_playing(
                                item_id=sess.item_id,
                                media_source_id=sess.media_source_id,
                                play_session_id=sess.play_session_id,
                                position_sec=pos,
                                paused=paused,
                                play_method=sess.play_method,
                                playlist_item_id=sess.playlist_item_id or None,
                                now_playing_queue=queue_payload,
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
                                playlist_item_id=sess.playlist_item_id or None,
                                now_playing_queue=queue_payload,
                            )
                    except Exception as exc:
                        log.warning("Progress sync error: %s", exc)
