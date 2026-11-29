from __future__ import annotations

import asyncio
import json
import logging
import os
import subprocess
import time
from pathlib import Path
from typing import Any

log = logging.getLogger("veyra.ipc")


class VeyraIpcError(RuntimeError):
    pass


class VeyraIpcClient:
    """Client for Veyra's QLocalServer NDJSON named pipe."""

    def __init__(
        self,
        pipe_name: str = "veyra-qml-ipc",
        veyra_exe: str = "",
        extra_args: list[str] | None = None,
    ) -> None:
        self.pipe_name = pipe_name
        self.pipe_path = rf"\\.\pipe\{pipe_name}"
        self.veyra_exe = veyra_exe
        self.extra_args = extra_args or []

    def _send_sync(self, payload: dict[str, Any]) -> dict[str, Any]:
        line = (json.dumps(payload, ensure_ascii=False) + "\n").encode("utf-8")
        with open(self.pipe_path, "r+b", buffering=0) as pipe:
            pipe.write(line)
            buf = bytearray()
            while True:
                ch = pipe.read(1)
                if not ch or ch == b"\n":
                    break
                buf.extend(ch)
        if not buf:
            raise VeyraIpcError("Empty IPC response from Veyra")
        return json.loads(buf.decode("utf-8"))

    async def send(self, payload: dict[str, Any]) -> dict[str, Any]:
        return await asyncio.to_thread(self._send_sync, payload)

    async def ping(self) -> bool:
        try:
            res = await self.send({"cmd": "ping"})
            return bool(res.get("ok"))
        except OSError:
            return False

    async def ensure_running(self, timeout_sec: float = 20.0) -> None:
        if await self.ping():
            return
        if not self.veyra_exe:
            raise VeyraIpcError("Veyra is not running and 'veyra_exe' is not configured")
        exe_path = Path(self.veyra_exe)
        if not exe_path.is_file():
            raise VeyraIpcError(f"Veyra executable not found: {exe_path}")

        args = [str(exe_path), *self.extra_args]
        if "--ipc-name" not in args and not any(a.startswith("--ipc-name=") for a in args):
            args.extend(["--ipc-name", self.pipe_name])

        env = os.environ.copy()
        env.setdefault("TMP", r"F:\tmp")
        env.setdefault("TEMP", r"F:\tmp")

        log.info("Launching Veyra: %s", args)
        subprocess.Popen(
            args,
            cwd=str(exe_path.parent),
            env=env,
            creationflags=getattr(subprocess, "DETACHED_PROCESS", 0),
        )

        deadline = time.monotonic() + timeout_sec
        while time.monotonic() < deadline:
            if await self.ping():
                log.info("Veyra IPC pipe ready: %s", self.pipe_path)
                return
            await asyncio.sleep(0.10)
        raise VeyraIpcError(f"Timed out waiting for Veyra IPC pipe '{self.pipe_name}'")

    async def open_media(
        self,
        path: str,
        start_position_sec: float = -1.0,
        subtitle_path: str | None = None,
        activate: bool = True,
    ) -> dict[str, Any]:
        await self.ensure_running()
        req: dict[str, Any] = {
            "cmd": "open",
            "path": path,
            "activate": activate,
        }
        if start_position_sec >= 0.0:
            req["startPositionSec"] = start_position_sec
        if subtitle_path:
            req["subtitlePath"] = subtitle_path
        res = await self.send(req)
        if not res.get("ok"):
            raise VeyraIpcError(f"IPC open failed: {res}")
        return res

    async def pause(self) -> dict[str, Any]:
        return await self.send({"cmd": "pause"})

    async def resume(self) -> dict[str, Any]:
        return await self.send({"cmd": "resume"})

    async def toggle_pause(self) -> dict[str, Any]:
        return await self.send({"cmd": "toggle_pause"})

    async def stop(self) -> dict[str, Any]:
        return await self.send({"cmd": "stop"})

    async def seek(self, position_sec: float) -> dict[str, Any]:
        return await self.send({"cmd": "seek", "positionSec": max(0.0, position_sec)})

    async def status(self) -> dict[str, Any]:
        return await self.send({"cmd": "status"})

    async def playlist_clear(self) -> dict[str, Any]:
        return await self.send({"cmd": "playlist_clear"})

    async def playlist_set(
        self,
        paths: list[str],
        auto_advance: bool = False,
        clear: bool = True,
    ) -> dict[str, Any]:
        return await self.send(
            {
                "cmd": "playlist_set",
                "paths": paths,
                "autoAdvance": auto_advance,
                "clear": clear,
            }
        )

    async def playlist_append(self, paths: list[str]) -> dict[str, Any]:
        return await self.send({"cmd": "playlist_append", "paths": paths})

    async def playlist_next(self) -> dict[str, Any]:
        return await self.send({"cmd": "playlist_next"})

    async def playlist_prev(self) -> dict[str, Any]:
        return await self.send({"cmd": "playlist_prev"})
