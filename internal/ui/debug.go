package ui

import (
	"log"
	"os"
)

// debugf logs when TIRAMISU_DEBUG is set — used during the migration to trace
// PTY/nvim bring-up without cluttering normal runs.
var debugEnabled = os.Getenv("TIRAMISU_DEBUG") != ""

func debugf(format string, args ...any) {
	if debugEnabled {
		log.Printf("[ui] "+format, args...)
	}
}
