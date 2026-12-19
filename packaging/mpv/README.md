# mpv Windows x64 便携引擎

在仓库根目录使用 Python 3.9 或更新版本执行下列命令。脚本只用标准库，无需安装 7-Zip、编解码器或系统组件。

```sh
python3 packaging/mpv/prepare.py
python3 packaging/mpv/prepare.py --offline
```

首次运行下载并校验上游压缩包和许可文件。默认输出目录为 `~/.cache/qplay-mpv/player/`。构建时把整个 `player/` 复制到启动器旁边。可用 `--cache PATH` 指定专用空目录。离线复用时保留压缩包和缓存根目录内的许可文件。若哈希不一致，脚本会停止，复核来源后再移走损坏的缓存文件。

## 版本及兼容性

选用 [mpv 0.42.0 正式版](https://github.com/mpv-player/mpv/releases/tag/v0.42.0) 的 `mpv-v0.42.0-x86_64-w64-mingw32-full.zip`，大小为 65,699,428 字节。该构建采用常规 x86-64 目标，使用 [官方 MinGW 构建脚本](https://github.com/mpv-player/mpv/blob/v0.42.0/ci/build-mingw64-full.sh)。GitHub Release 给出的 SHA-256 已固定在脚本及 [SOURCES.txt](SOURCES.txt) 中。解压后还会单独校验原始 `mpv.exe` 和 `LICENSE.GPL`。

- 启动器直接调用图形程序 `player/mpv.exe`。已省略控制台包装器 `mpv.com`、文件关联批处理和蓝光 BD-J 菜单所需的 Java 文件。
- 检查 PE 导入表后，未发现对独立 Vulkan 加载器、VC++ 运行库或外部 FFmpeg DLL 的直接依赖。Windows 10 建议使用 22H2 或同等更新版本。程序直接导入 [SetThreadDescription](https://learn.microsoft.com/windows/win32/api/processthreadsapi/nf-processthreadsapi-setthreaddescription)，Windows 10 1607 及更早版本可能无法启动。
- 在目标 Windows 机器上可用 PowerShell 检查进程能否加载。正常退出码为 0。该测试不验证远端视频能否播放。

```powershell
$process = Start-Process -FilePath '.\player\mpv.exe' -ArgumentList '--no-config','--version' -Wait -PassThru
$process.ExitCode
```

## 许可与来源

保留原包的 `LICENSE.GPL`，附带上游版权及许可证说明。mpv 默认采用 GPL-2.0-or-later。此构建静态链接的 FFmpeg 显示 GPL version 3 or later。向外分发时需遵守适用的许可条款，向接收者提供完整对应源代码，包括所需依赖与构建脚本。当前脚本可复现上游二进制的下载和裁剪步骤，未归档所有静态依赖的完整源码。精确的 mpv 和 FFmpeg 源码提交、构建入口及哈希记录见 [SOURCES.txt](SOURCES.txt)。
