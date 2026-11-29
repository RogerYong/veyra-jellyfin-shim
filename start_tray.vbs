Set WshShell = CreateObject("WScript.Shell")
Set procEnv = WshShell.Environment("PROCESS")
procEnv("TMP") = "F:\tmp"
procEnv("TEMP") = "F:\tmp"
procEnv("UV_CACHE_DIR") = "F:\tmp\uv-cache"
procEnv("PATH") = "F:\Qt\6.8.3\msvc2022_64\bin;F:\code\veyra-deps\vcpkg\installed\x64-windows\bin;" & procEnv("PATH")

WshShell.CurrentDirectory = "F:\code\veyra-jellyfin-shim"
cmd = """F:\code\veyra-jellyfin-shim\.venv\Scripts\pythonw.exe"" -m veyra_jellyfin_shim.main --config ""F:\code\veyra-jellyfin-shim\config.json"""
WshShell.Run cmd, 0, False
