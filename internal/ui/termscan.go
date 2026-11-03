package ui

import "bytes"

// osc133TailMax bounds the bytes carried between output chunks — enough to
// hold any incomplete `ESC]133;D;<code>` marker split across a chunk edge.
const osc133TailMax = 32

var osc133DPrefix = []byte("\x1b]133;D")

// scanOSC133D finds shell-integration command-finished markers
// (`ESC ] 133 ; D [; exitcode] (BEL | ESC \)`) in tail+data. Only matches
// whose terminator lands inside the new data are reported, so bytes carried
// in the tail never fire twice. Returns the exit codes (0 when the marker
// omits one) and the tail to carry into the next call.
func scanOSC133D(tail, data []byte) ([]int, []byte) {
	marks, tail := scanOSC133DMarks(tail, data)
	var exits []int
	for _, m := range marks {
		exits = append(exits, m.exit)
	}
	return exits, tail
}

// osc133D is one command-finished marker found by scanOSC133DMarks.
type osc133D struct {
	exit int // 0 when the marker omits one
	end  int // offset in data just past the terminator
}

// scanOSC133DMarks is scanOSC133D that also reports where in data each
// marker ends, for callers that act at that point in the stream.
func scanOSC133DMarks(tail, data []byte) ([]osc133D, []byte) {
	buf := append(append([]byte{}, tail...), data...)
	var marks []osc133D
	i := 0
	for {
		j := bytes.Index(buf[i:], osc133DPrefix)
		if j < 0 {
			break
		}
		start := i + j
		k := start + len(osc133DPrefix)
		code := 0
		if k < len(buf) && buf[k] == ';' {
			k++
			for k < len(buf) && buf[k] >= '0' && buf[k] <= '9' {
				code = code*10 + int(buf[k]-'0')
				k++
			}
		}
		end := -1
		if k < len(buf) {
			switch {
			case buf[k] == 0x07:
				end = k + 1
			case buf[k] == 0x1b && k+1 < len(buf) && buf[k+1] == '\\':
				end = k + 2
			default:
				// Malformed marker (unexpected byte): skip past the prefix so
				// the scan can't loop forever.
				i = start + len(osc133DPrefix)
				continue
			}
		}
		if end < 0 {
			break // incomplete at buffer end; the tail carry preserves it
		}
		if end > len(tail) {
			marks = append(marks, osc133D{exit: code, end: end - len(tail)})
		}
		i = end
	}
	newTail := buf
	if len(newTail) > osc133TailMax {
		newTail = newTail[len(newTail)-osc133TailMax:]
	}
	return marks, append([]byte{}, newTail...)
}
