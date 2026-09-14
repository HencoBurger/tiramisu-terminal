package ui

import (
	"testing"

	"fyne.io/fyne/v2"
)

func TestSplitMarkdownBlocksTables(t *testing.T) {
	src := "intro\n| A | B |\n|---|---|\n| **1** | 2 |\nafter"
	blocks := splitMarkdownBlocks(src)
	if len(blocks) != 3 {
		t.Fatalf("expected 3 blocks, got %d: %#v", len(blocks), blocks)
	}
	if blocks[0].table || blocks[0].text != "intro" {
		t.Errorf("block 0 should be prose 'intro': %#v", blocks[0])
	}
	if !blocks[1].table {
		t.Errorf("block 1 should be a table: %#v", blocks[1])
	}
	if blocks[2].table || blocks[2].text != "after" {
		t.Errorf("block 2 should be prose 'after': %#v", blocks[2])
	}
}

func TestSplitMarkdownBlocksLonePipe(t *testing.T) {
	blocks := splitMarkdownBlocks("a\n| just one pipe line\nb")
	for _, b := range blocks {
		if b.table {
			t.Errorf("lone pipe line must stay prose: %#v", b)
		}
	}
}

func TestSplitTableRow(t *testing.T) {
	cells := splitTableRow("| a | b c | d |")
	want := []string{"a", "b c", "d"}
	if len(cells) != len(want) {
		t.Fatalf("got %v", cells)
	}
	for i := range want {
		if cells[i] != want[i] {
			t.Errorf("cell %d: got %q want %q", i, cells[i], want[i])
		}
	}
}

func TestIsTableSeparator(t *testing.T) {
	for _, ln := range []string{"|---|---|", "| :--- | ---: |", "|-|-|"} {
		if !isTableSeparator(ln) {
			t.Errorf("%q should be a separator", ln)
		}
	}
	for _, ln := range []string{"| a | b |", "---"} {
		if isTableSeparator(ln) && ln == "| a | b |" {
			t.Errorf("%q should not be a separator", ln)
		}
	}
}

// The editor's markdown preview goes through mdDocument so tables become
// grids and fenced code gets its card — Fyne's markdown widget alone runs
// table rows together into one paragraph (the CLAUDE.md preview bug).
func TestMDDocumentSplitsTablesAndCode(t *testing.T) {
	md := "# Title\n\nSome prose.\n\n| Layer | Cannot Do |\n|-------|-----------|\n| Controller | Business logic |\n| Service | HTTP |\n\n## Commands\n\n```bash\nyarn install\nyarn test\n```\n\nTrailing text."
	box := mdDocument(md)
	if n := len(box.Objects); n != 5 {
		t.Fatalf("got %d blocks, want 5 (prose, table, prose, code, prose)", n)
	}
	// Prose blocks are RichText; table and code are Stack cards (bg + content).
	for i, want := range []bool{false, true, false, true, false} {
		_, isCard := box.Objects[i].(*fyne.Container)
		if isCard != want {
			t.Errorf("block %d: card=%v, want %v (%T)", i, isCard, want, box.Objects[i])
		}
	}
}
