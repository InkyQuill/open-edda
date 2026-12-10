package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/InkyQuill/open-edda/fileproject"
	"golang.org/x/term"
)

type syncOutput struct {
	mu          sync.Mutex
	writer      io.Writer
	diagnostic  io.Writer
	interactive bool
	width       int
	active      bool
}

func (w *syncOutput) clearLocked() {
	if w.active {
		fmt.Fprint(w.diagnostic, "\r\x1b[2K")
		w.active = false
	}
}
func (w *syncOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.clearLocked()
	return w.writer.Write(p)
}
func (w *syncOutput) progress(line string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.interactive {
		fmt.Fprint(w.diagnostic, "\r\x1b[2K", shortProgress(line, w.width))
		w.active = true
	} else {
		fmt.Fprintln(w.diagnostic, line)
	}
}

type syncDiagnostic struct{ owner *syncOutput }

func (d syncDiagnostic) Write(p []byte) (int, error) {
	d.owner.mu.Lock()
	defer d.owner.mu.Unlock()
	d.owner.clearLocked()
	return d.owner.diagnostic.Write(p)
}

// The command owns the heartbeat and joins it before returning. Slow requests
// remain visible even when no bytes have arrived; no guessed overall percentage.
func observeSync(ctx context.Context, output io.Writer, quiet bool) (context.Context, io.Writer, func()) {
	if quiet {
		return ctx, output, func() {}
	}
	diagnostic := diagnostics(output)
	fd, interactive := terminalFD(diagnostic)
	width := 80
	if interactive {
		if w, _, err := term.GetSize(fd); err == nil && w > 0 {
			width = w
		}
	}
	writer := &syncOutput{writer: output, diagnostic: diagnostic, interactive: interactive, width: width}
	interval := time.Second
	if interactive {
		interval = 100 * time.Millisecond
	}
	var mu sync.Mutex
	var latest fileproject.Progress
	var started, last time.Time
	var emitted fileproject.Progress
	var lastLine string
	emit := func() {
		if latest.Phase == "" {
			return
		}
		var line strings.Builder
		elapsed := time.Since(started).Round(time.Second)
		if interactive {
			if latest.Total > 0 {
				filled := int(12 * latest.Done / latest.Total)
				if filled > 12 {
					filled = 12
				}
				if filled < 0 {
					filled = 0
				}
				fmt.Fprintf(&line, "[%s%s] ", strings.Repeat("#", filled), strings.Repeat("-", 12-filled))
			} else {
				frames := []string{"|", "/", "-", "\\"}
				fmt.Fprintf(&line, "%s ", frames[int(time.Since(started)/interval)%len(frames)])
			}
		}
		if latest.Total > 0 {
			fmt.Fprintf(&line, "%s: %d/%d (%d%%), %.1f MiB, %s", latest.Phase, latest.Done, latest.Total, 100*latest.Done/latest.Total, float64(latest.Bytes)/(1<<20), elapsed)
		} else if latest.Done > 0 || latest.Bytes > 0 {
			fmt.Fprintf(&line, "%s: %d entries, %.1f MiB, %s", latest.Phase, latest.Done, float64(latest.Bytes)/(1<<20), elapsed)
		} else {
			fmt.Fprintf(&line, "%s: %s", latest.Phase, elapsed)
		}
		if latest.Path != "" {
			fmt.Fprintf(&line, " — %q", latest.Path)
		}
		if line.String() == lastLine {
			return
		}
		writer.progress(line.String())
		lastLine = line.String()
		emitted = latest
		last = time.Now()
	}
	observe := func(p fileproject.Progress) {
		mu.Lock()
		defer mu.Unlock()
		changed := p.Phase != latest.Phase
		if changed {
			if latest.Phase != "" && latest != emitted {
				emit()
			}
			started = time.Now()
		}
		latest = p
		if changed || time.Since(last) >= interval || p.Total > 0 && p.Done == p.Total {
			emit()
		}
	}
	done, joined := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(joined)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				mu.Lock()
				if time.Since(last) >= interval {
					emit()
				}
				mu.Unlock()
			}
		}
	}()
	var once sync.Once
	return fileproject.WithProgress(ctx, observe), writer, func() {
		once.Do(func() {
			close(done)
			<-joined
			writer.mu.Lock()
			defer writer.mu.Unlock()
			writer.clearLocked()
		})
	}
}
func syncPhase(ctx context.Context, phase string) {
	fileproject.ReportProgress(ctx, fileproject.Progress{Phase: phase})
}

// Report bytes as the transport consumes them, including while one large file
// is in flight. The observer throttles display independently of reads.
type progressReader struct {
	io.Reader
	advance func(int)
}

func (r progressReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		r.advance(n)
	}
	return n, err
}
