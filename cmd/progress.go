package cmd

import (
	"encoding/json"
	"io"
	"math"
	"os"
	"sync"
	"time"

	"github.com/schollz/progressbar/v3"
)

type downloadProgressEvent struct {
	Type            string  `json:"type"`
	DownloadedBytes int64   `json:"downloadedBytes"`
	TotalBytes      int64   `json:"totalBytes"`
	Percent         float64 `json:"percent"`
	BytesPerSecond  int64   `json:"bytesPerSecond,omitempty"`
}

func newDownloadProgress(interactive, jsonOutput, jsonProgress bool, stderr io.Writer) (*progressbar.ProgressBar, func()) {
	if jsonProgress {
		pb := progressbar.NewOptions64(-1,
			progressbar.OptionSetWriter(io.Discard),
			progressbar.OptionThrottle(200*time.Millisecond),
			progressbar.OptionSetRenderBlankState(false),
		)

		var (
			once     sync.Once
			wg       sync.WaitGroup
			done           = make(chan struct{})
			enc            = json.NewEncoder(stderr)
			lastDown int64 = -1
			lastMax  int64 = -1
			emitMu   sync.Mutex
		)

		emit := func() {
			emitMu.Lock()
			defer emitMu.Unlock()

			st := pb.State()
			if st.Max <= 0 && st.CurrentNum <= 0 {
				return
			}

			downloaded := st.CurrentNum
			if downloaded < 0 {
				downloaded = 0
			}
			if st.Max > 0 && downloaded > st.Max {
				downloaded = st.Max
			}

			if downloaded == lastDown && st.Max == lastMax {
				return
			}
			lastDown = downloaded
			lastMax = st.Max

			var percent float64
			if st.Max > 0 {
				percent = math.Round(float64(downloaded)*1000/float64(st.Max)) / 10
				if percent > 100 {
					percent = 100
				}
				if percent < 0 {
					percent = 0
				}
			}

			bps := int64(st.KBsPerSecond * 1024)
			if bps < 0 {
				bps = 0
			}

			_ = enc.Encode(downloadProgressEvent{
				Type:            "progress",
				DownloadedBytes: downloaded,
				TotalBytes:      st.Max,
				Percent:         percent,
				BytesPerSecond:  bps,
			})
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			ticker := time.NewTicker(250 * time.Millisecond)
			defer ticker.Stop()

			for {
				select {
				case <-done:
					return
				case <-ticker.C:
					emit()
				}
			}
		}()

		stop := func() {
			once.Do(func() {
				close(done)
				wg.Wait()
				emit()
			})
		}

		return pb, stop
	}

	if interactive && !jsonOutput {
		pb := progressbar.NewOptions64(1,
			progressbar.OptionSetDescription("downloading"),
			progressbar.OptionSetWriter(os.Stdout),
			progressbar.OptionShowBytes(true),
			progressbar.OptionSetWidth(20),
			progressbar.OptionFullWidth(),
			progressbar.OptionThrottle(65*time.Millisecond),
			progressbar.OptionShowCount(),
			progressbar.OptionClearOnFinish(),
			progressbar.OptionSpinnerType(14),
			progressbar.OptionSetRenderBlankState(true),
			progressbar.OptionSetElapsedTime(false),
			progressbar.OptionSetPredictTime(false),
		)
		return pb, func() {}
	}

	return nil, func() {}
}
