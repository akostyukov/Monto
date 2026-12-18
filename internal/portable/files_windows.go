package portable

// WindowsFiles is the complete, ordered allowlist shared by builder and launcher.
func WindowsFiles() []string {
	return []string{"Monto.exe", "libmpv-2.dll", "ffmpeg.exe", "ffprobe.exe"}
}
