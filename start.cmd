@echo off
setlocal
set "TMP=F:\tmp"
set "TEMP=F:\tmp"
set "UV_CACHE_DIR=F:\tmp\uv-cache"
set "PATH=F:\Qt\6.8.3\msvc2022_64\bin;F:\code\veyra-deps\vcpkg\installed\x64-windows\bin;%PATH%"
cd /d "F:\code\veyra-jellyfin-shim"
"F:\code\veyra-jellyfin-shim\.venv\Scripts\veyra-jellyfin-shim.exe" --config config.json %*
