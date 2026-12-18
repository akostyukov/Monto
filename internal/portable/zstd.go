package portable

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"

	"github.com/klauspost/compress/zstd"
)

// Keep the encoder out of the launcher. Each ZIP entry holds an independent
// Zstandard frame, and the launcher schedules the three decoders itself.
const (
	zstdMethod = zstd.ZipMethodWinZip
	zstdLevel  = 18
	windowSize = 4 << 20
	chunkSize  = 1 << 20
)

var openZstd = zstd.ZipDecompressor(zstd.WithDecoderMaxWindow(windowSize))

type stream struct {
	src  io.Reader
	dst  io.Writer
	left int64
}

// Alternate 1 MiB from each tool to keep matching code inside the 4 MiB
// history window. The same schedule splits the stream on extraction, even
// when one tool is larger than the other or ends with a partial chunk.
func transfer(streams []stream) error {
	for {
		done := true
		for i := range streams {
			s := &streams[i]
			if s.left == 0 {
				continue
			}
			n := min(s.left, chunkSize)
			if _, err := io.CopyN(s.dst, s.src, n); err != nil {
				return err
			}
			s.left -= n
			done = done && s.left == 0
		}
		if done {
			return nil
		}
	}
}

func writeBlock(dst io.Writer, files []component, sources map[string]*os.File) error {
	streams := make([]stream, len(files))
	hashes := make([]hash.Hash, len(files))
	for i, f := range files {
		hashes[i] = sha256.New()
		streams[i] = stream{sources[f.Name], io.MultiWriter(dst, hashes[i]), f.Size}
	}
	if err := transfer(streams); err != nil {
		return err
	}
	for i, f := range files {
		if err := checkEnd(sources[f.Name]); err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
		files[i].SHA256 = hex.EncodeToString(hashes[i].Sum(nil))
	}
	return nil
}

// CopyN can stop just before the decoder reports a bad checksum. Always
// consume the final EOF and reject any bytes beyond the declared sizes.
func checkEnd(r io.Reader) error {
	if _, err := io.CopyN(io.Discard, r, 1); err != nil {
		if err == io.EOF {
			return nil
		}
		return err
	}
	return errors.New("данных больше, чем указано в описании файла")
}
