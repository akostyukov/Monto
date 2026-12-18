# <img src="assets/monto.svg" width="32" height="32" alt=""> Monto

A simple video editor. Monto runs offline without an installer.

Video files can be dropped onto `Monto.exe` or into the editor window. Monto can crop the frame, cut out sections, and remove audio. On export, it joins the remaining clips and preserves the original frame rate.

**Input** — MP4, MKV, MOV, AVI.<br>
**Export** — original format or MP4.

## Compatibility

Monto was built and tested on **Windows 11 (x64)**. Windows 10 (x64, version 1607 or later) may also work but remains untested.

The bundled libmpv requires `vulkan-1.dll`, usually installed with the graphics driver.

## Building from source

Building Monto requires Go 1.27 or later. The project root must contain the Windows x64 versions of [`libmpv-2.dll`](https://github.com/shinchiro/mpv-winbuild-cmake/releases), [`ffmpeg.exe` and `ffprobe.exe`](https://github.com/GyanD/codexffmpeg/releases).

```powershell
go build -tags nocgo -o Monto.exe .  # Development build
go run ./cmd/release                 # Release build in dist\Monto.exe
```
