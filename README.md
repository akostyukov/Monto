# <img src="assets/monto.svg" width="32" height="32" alt=""> Monto

A simple video editor. Monto runs offline without an installer.

Video files can be dropped onto `Monto.exe` or into the editor window. Monto can crop the frame, cut out sections, and remove audio. On export, it joins the remaining clips and preserves the original frame rate.

**Input** — MP4, MKV, MOV, AVI.<br>
**Export** — original format or MP4.

## Compatibility

Monto was built and tested on **Windows 11 (x64)**. Windows 10 (x64, version 1607 or later) may also work but remains untested.

The tested build of libmpv requires `vulkan-1.dll`, usually installed with the graphics driver.

## Building from source

Building Monto requires Go 1.27 or later. The following Windows x64 files must be downloaded separately and placed in the project root.

- `libmpv-2.dll` from the [mpv-dev x86_64 archive](https://github.com/shinchiro/mpv-winbuild-cmake/releases)
- `ffmpeg.exe` and `ffprobe.exe` from the `bin` folder of the [FFmpeg Essentials archive](https://github.com/GyanD/codexffmpeg/releases)

```powershell
go build -tags nocgo -o Monto.exe .  # Development build
go run ./cmd/release                 # Release build in dist\Monto.exe
```
