package ui

import "testing"

func TestScanOSC133DBasic(t *testing.T) {
	exits, _ := scanOSC133D(nil, []byte("prompt$ \x1b]133;D;0\x07next"))
	if len(exits) != 1 || exits[0] != 0 {
		t.Fatalf("got %v", exits)
	}
	exits, _ = scanOSC133D(nil, []byte("\x1b]133;D;127\x1b\\"))
	if len(exits) != 1 || exits[0] != 127 {
		t.Fatalf("ST terminator: got %v", exits)
	}
	exits, _ = scanOSC133D(nil, []byte("\x1b]133;D\x07")) // no code
	if len(exits) != 1 || exits[0] != 0 {
		t.Fatalf("missing code: got %v", exits)
	}
}

func TestScanOSC133DTwoInOneChunk(t *testing.T) {
	exits, _ := scanOSC133D(nil, []byte("\x1b]133;D;1\x07 middle \x1b]133;D;2\x07"))
	if len(exits) != 2 || exits[0] != 1 || exits[1] != 2 {
		t.Fatalf("got %v", exits)
	}
}

// A marker split at every possible byte boundary must fire exactly once.
func TestScanOSC133DSplitEveryByte(t *testing.T) {
	marker := []byte("out\x1b]133;D;42\x07more")
	for cut := 0; cut <= len(marker); cut++ {
		var tail []byte
		var all []int
		exits, tail := scanOSC133D(nil, marker[:cut])
		all = append(all, exits...)
		exits, _ = scanOSC133D(tail, marker[cut:])
		all = append(all, exits...)
		if len(all) != 1 || all[0] != 42 {
			t.Fatalf("cut=%d: got %v", cut, all)
		}
	}
}

// A complete marker sitting entirely inside the carried tail must not re-fire.
func TestScanOSC133DNoDoubleFire(t *testing.T) {
	exits, tail := scanOSC133D(nil, []byte("\x1b]133;D;5\x07"))
	if len(exits) != 1 {
		t.Fatalf("first pass: %v", exits)
	}
	exits, _ = scanOSC133D(tail, []byte("plain output"))
	if len(exits) != 0 {
		t.Fatalf("tail re-fired: %v", exits)
	}
}

func TestScanOSC133DMalformed(t *testing.T) {
	// Unexpected byte after the prefix must not loop or fire.
	exits, _ := scanOSC133D(nil, []byte("\x1b]133;Dxyz and then \x1b]133;D;3\x07"))
	if len(exits) != 1 || exits[0] != 3 {
		t.Fatalf("got %v", exits)
	}
}

// Mark offsets point just past each terminator, in the new data's coordinates
// even when the marker began in the carried tail.
func TestScanOSC133DMarksEnd(t *testing.T) {
	data := []byte("a\x1b]133;D;1\x07bc\x1b]133;D\x1b\\d")
	marks, _ := scanOSC133DMarks(nil, data)
	if len(marks) != 2 || string(data[:marks[0].end]) != "a\x1b]133;D;1\x07" ||
		string(data[marks[1].end:]) != "d" || marks[0].exit != 1 {
		t.Fatalf("got %+v", marks)
	}
	_, tail := scanOSC133DMarks(nil, []byte("x\x1b]133;D;"))
	marks, _ = scanOSC133DMarks(tail, []byte("9\x07$ "))
	if len(marks) != 1 || marks[0].end != 2 || marks[0].exit != 9 {
		t.Fatalf("split: got %+v", marks)
	}
}
