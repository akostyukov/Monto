package portable

import (
	"io"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

func TestPrepareLimitsParallelExtraction(t *testing.T) {
	b, root := testBundle(t, "a"), t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		var started atomic.Int32
		release := make(chan struct{})
		b.archive.RegisterDecompressor(93, func(r io.Reader) io.ReadCloser {
			started.Add(1)
			<-release
			return openZstd(r)
		})
		go func() {
			_, lease, err := b.prepare(root)
			if err != nil {
				t.Error(err)
				return
			}
			lease.Close()
		}()

		// All three streams must open before any decoder can finish.
		synctest.Wait()
		if got := started.Load(); got != 3 {
			t.Errorf("started %d extractions before release, want 3", got)
		}
		close(release)
		synctest.Wait()
		if got := started.Load(); got != 3 {
			t.Errorf("started %d extractions in total, want 3", got)
		}
	})
}
