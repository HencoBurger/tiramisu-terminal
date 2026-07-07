package ui

import (
	"os"
	"strconv"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
)

// showDebugLog opens a window tailing the app log file (replaces the web debug
// drawer). The log path is the process log written by the entry point.
func (u *UI) showDebugLog() {
	data, err := os.ReadFile("tiramisu-fyne.log")
	if err != nil {
		dialog.ShowInformation("Debug log", "No log file found ("+err.Error()+").", u.win)
		return
	}
	// Show the tail — the last ~400 lines are plenty.
	text := tailLines(string(data), 400)
	entry := widget.NewMultiLineEntry()
	entry.SetText(text)
	entry.Wrapping = fyne.TextWrapOff

	refresh := widget.NewButton("Refresh", func() {
		if d, err := os.ReadFile("tiramisu-fyne.log"); err == nil {
			entry.SetText(tailLines(string(d), 400))
		}
	})
	d := dialog.NewCustom("Debug log", "Close",
		container.NewBorder(refresh, nil, nil, nil, container.NewScroll(entry)), u.win)
	d.Resize(fyne.NewSize(900, 600))
	d.Show()
}

func tailLines(s string, n int) string {
	count := 0
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '\n' {
			count++
			if count > n {
				return s[i+1:]
			}
		}
	}
	return s
}

// fmtFloat formats a float with a fixed number of decimals.
func fmtFloat(f float64, prec int) string {
	return strconv.FormatFloat(f, 'f', prec, 64)
}

// fmtTokens abbreviates a token count (1234 → "1.2k"), matching ChatPanel.vue.
func fmtTokens(n int) string {
	if n >= 1000 {
		if n >= 10000 {
			return strconv.Itoa(n/1000) + "k"
		}
		return fmtFloat(float64(n)/1000, 1) + "k"
	}
	return strconv.Itoa(n)
}

// fmtElapsed renders a duration in ms as "42s" / "1m 12s" / "1h 3m".
func fmtElapsed(ms int64) string {
	s := ms / 1000
	switch {
	case s < 60:
		return strconv.FormatInt(s, 10) + "s"
	case s < 3600:
		return strconv.FormatInt(s/60, 10) + "m " + strconv.FormatInt(s%60, 10) + "s"
	default:
		return strconv.FormatInt(s/3600, 10) + "h " + strconv.FormatInt((s%3600)/60, 10) + "m"
	}
}
