package app

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 1x1 transparent PNG.
var tinyPNG = "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte{
	0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D,
	0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4, 0x89,
})

func TestAnnotateAttachments(t *testing.T) {
	dir := t.TempDir()
	turn := ChatTurn{Role: "user", Content: "draw this dog as an illustration", Images: []string{tinyPNG}}
	annotateAttachments(dir, &turn)

	if !strings.Contains(turn.Content, "attachments/att-") {
		t.Fatalf("content missing attachment path note: %q", turn.Content)
	}
	if !strings.Contains(turn.Content, "source_images") {
		t.Errorf("note should teach the model to use source_images: %q", turn.Content)
	}
	// The referenced file must exist and hold the decoded bytes.
	entries, err := os.ReadDir(filepath.Join(dir, "attachments"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("attachments dir: entries=%v err=%v", entries, err)
	}
	if turn.Images == nil {
		t.Error("Images should be preserved for vision-capable models")
	}
}

func TestAnnotateAttachmentsNoImages(t *testing.T) {
	turn := ChatTurn{Role: "user", Content: "hello"}
	annotateAttachments(t.TempDir(), &turn)
	if turn.Content != "hello" {
		t.Errorf("content must be untouched without images: %q", turn.Content)
	}
}

func TestExtractSavedPaths(t *testing.T) {
	dir := t.TempDir()
	p1 := filepath.Join(dir, "img-1.png")
	p2 := filepath.Join(dir, "img-2.png")
	_ = os.WriteFile(p1, []byte("x"), 0644)
	_ = os.WriteFile(p2, []byte("x"), 0644)

	out := "Image saved to " + p1 + ", " + p2 + " and already displayed to the user.\nModel note: nice"
	got := extractSavedPaths(out, "Image saved to ")
	if len(got) != 2 || got[0] != p1 || got[1] != p2 {
		t.Fatalf("got %v", got)
	}
	// Deleted files are dropped.
	_ = os.Remove(p2)
	got = extractSavedPaths(out, "Image saved to ")
	if len(got) != 1 || got[0] != p1 {
		t.Fatalf("deleted file should be dropped: %v", got)
	}
	// Non-matching output yields nothing.
	if got := extractSavedPaths("Refused.", "Image saved to "); got != nil {
		t.Fatalf("want nil, got %v", got)
	}
}
