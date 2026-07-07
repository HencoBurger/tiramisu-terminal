package main

// Spike B of the Fyne migration (plan Phase 0, hard gate): measures the cost of
// streaming chat rendering in Fyne. Preloads a 50-message (~200KB) transcript
// rendered as markdown, then streams into 3 concurrent messages, converting
// each message to markdown when it completes.
//
// Streaming strategy v2 (v1 failed the gate): a growing message is rendered as
// FROZEN CHUNKS that never refresh again plus one small TAIL label that is the
// only widget refreshed per tick — per-tick cost stays constant instead of
// growing with message length. v1 (refresh one ever-growing segment) hit ~200%
// CPU with 195ms ticks; the re-wrap of the whole message every 33ms was the
// bottleneck.
//
// Gate: CPU well under one core, per-tick UI work a few ms, typing in the
// probe box stays responsive while all 3 streams run over a 200KB transcript.
//
// Throwaway code — deleted after the Phase 0 gate.

import (
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

const (
	tickInterval   = 33 * time.Millisecond
	charsPerTick   = 100  // per stream
	freezeChunkAt  = 1500 // chars: tail freezes into an immutable widget
	streamFinishAt = 24000
	preloadCount   = 50
)

// sampleMD is a typical "assistant message" fragment (~1KB) used as the
// streaming source and, repeated, as the finished-transcript filler.
var sampleMD = strings.TrimSpace(`
## Analysis of the request

The parser handles **three cases**: plain text, fenced code, and lists. Here is
the relevant excerpt with a few *inline* touches like ` + "`safeEmit`" + ` and links.

` + "```go" + `
func (a *App) safeEmit(eventName string, data ...interface{}) {
	a.closingMu.RLock()
	defer a.closingMu.RUnlock()
	if a.closing {
		return
	}
	a.bus.Emit(eventName, data...)
}
` + "```" + `

1. First we validate the input against the schema
2. Then we coalesce deltas into ~50ms batches
3. Finally the renderer swaps plain text for markdown on completion

- streaming keeps the UI thread cheap
- markdown parse happens once per message
- long transcripts collapse behind a button

> The webview needed IPC batching to survive; the native UI only needs a
> refresh throttle. That is the hypothesis this spike tests.

Some closing prose to pad the message toward a realistic size, including a
table-free paragraph of ordinary text that wraps across several lines when the
window is narrow enough to force wrapping behavior in the RichText widget.
`)

// stream renders one in-flight assistant message as frozen chunks + live tail.
type stream struct {
	box     *fyne.Container // frozen chunk widgets + tail
	tail    *widget.Label   // the only widget refreshed per tick
	tailBuf strings.Builder
	full    strings.Builder
	pos     int
}

func newLabelWrapped(text string) *widget.Label {
	l := widget.NewLabel(text)
	l.Wrapping = fyne.TextWrapWord
	return l
}

func (s *stream) reset(list *fyne.Container) {
	s.tail = newLabelWrapped("")
	s.box = container.NewVBox(s.tail)
	s.tailBuf.Reset()
	s.full.Reset()
	list.Add(widget.NewLabel("assistant · streaming"))
	list.Add(s.box)
}

// step appends n chars; returns true when the message finished and was
// converted to markdown. Must run on the UI thread.
func (s *stream) step(n int) bool {
	for i := 0; i < n; i++ {
		c := sampleMD[s.pos]
		s.tailBuf.WriteByte(c)
		s.full.WriteByte(c)
		s.pos = (s.pos + 1) % len(sampleMD)
	}
	if s.tailBuf.Len() >= freezeChunkAt {
		// Freeze the tail into an immutable widget (never refreshed again)
		// and start a fresh, empty tail.
		frozen := newLabelWrapped(s.tailBuf.String())
		s.box.Remove(s.tail)
		s.box.Add(frozen)
		s.tail = newLabelWrapped("")
		s.box.Add(s.tail)
		s.tailBuf.Reset()
	} else {
		s.tail.SetText(s.tailBuf.String())
	}
	if s.full.Len() >= streamFinishAt {
		s.box.RemoveAll()
		s.box.Add(widget.NewRichTextFromMarkdown(s.full.String()))
		return true
	}
	return false
}

func main() {
	a := app.NewWithID("com.tiramisu.spikemd")
	w := a.NewWindow("Spike B v2 — chunked markdown streaming")
	w.Resize(fyne.NewSize(900, 800))

	historyMD := strings.Repeat(sampleMD+"\n\n", 4) // ~4KB per finished message
	list := container.NewVBox()
	for i := 0; i < preloadCount; i++ {
		list.Add(widget.NewLabel(fmt.Sprintf("assistant · history %d", i+1)))
		list.Add(widget.NewRichTextFromMarkdown(historyMD))
	}
	scroll := container.NewVScroll(list)

	streams := make([]*stream, 3)
	for i := range streams {
		streams[i] = &stream{pos: (i * 977) % len(sampleMD)}
		streams[i].reset(list)
	}

	running := atomic.Bool{}
	running.Store(true)
	toggle := widget.NewButton("Pause", nil)
	toggle.OnTapped = func() {
		running.Store(!running.Load())
		if running.Load() {
			toggle.SetText("Pause")
		} else {
			toggle.SetText("Resume")
		}
	}
	addHistory := widget.NewButton("+50 history", func() {
		for i := 0; i < 50; i++ {
			list.Add(widget.NewRichTextFromMarkdown(historyMD))
		}
		list.Refresh()
	})
	probe := widget.NewEntry()
	probe.SetPlaceHolder("type here to feel input latency…")

	stats := widget.NewLabel("measuring…")

	// CPU meter: getrusage delta over wall time; UI-work = time inside the
	// batched per-tick refresh (the number that must stay flat and small).
	var uiWorkTotal, uiWorkMax atomic.Int64
	go func() {
		cpuOf := func() time.Duration {
			var ru syscall.Rusage
			_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
			return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
		}
		lastCPU, lastWall := cpuOf(), time.Now()
		for range time.Tick(2 * time.Second) {
			cpu, now := cpuOf(), time.Now()
			pct := float64(cpu-lastCPU) / float64(now.Sub(lastWall)) * 100
			lastCPU, lastWall = cpu, now
			work := time.Duration(uiWorkTotal.Swap(0))
			maxWork := time.Duration(uiWorkMax.Swap(0))
			text := fmt.Sprintf("CPU %.0f%% of one core · UI work %s/2s (max %s/tick) · %d widgets",
				pct, work.Round(time.Millisecond), maxWork.Round(time.Millisecond), len(list.Objects))
			log.Print(text)
			fyne.Do(func() { stats.SetText(text) })
		}
	}()

	// Streaming ticker: one fyne.Do per tick batching all streams + scroll.
	go func() {
		for range time.Tick(tickInterval) {
			if !running.Load() {
				continue
			}
			fyne.Do(func() {
				start := time.Now()
				for _, s := range streams {
					if s.step(charsPerTick) {
						s.reset(list) // finished: keep streaming in a new message
					}
				}
				scroll.ScrollToBottom()
				d := time.Since(start)
				uiWorkTotal.Add(int64(d))
				if int64(d) > uiWorkMax.Load() {
					uiWorkMax.Store(int64(d))
				}
			})
		}
	}()

	w.SetContent(container.NewBorder(
		container.NewVBox(container.NewHBox(toggle, addHistory), stats, probe),
		nil, nil, nil,
		scroll,
	))
	w.ShowAndRun()
}
