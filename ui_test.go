package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPickFolder(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	got, err := pickFolder([]string{sub})
	if err != nil {
		t.Fatalf("directory rejected: %v", err)
	}
	if got != sub {
		t.Errorf("got %q, want %q", got, sub)
	}

	if _, err := pickFolder([]string{file}); err == nil {
		t.Error("file accepted, want error")
	}
	if _, err := pickFolder(nil); err == nil {
		t.Error("empty input accepted, want error")
	}

	got, err = pickFolder([]string{file, filepath.Join(dir, "missing"), sub})
	if err != nil {
		t.Fatalf("mixed input rejected: %v", err)
	}
	if got != sub {
		t.Errorf("mixed input got %q, want %q", got, sub)
	}
}

func TestHumanBytes(t *testing.T) {
	cases := map[int64]string{
		0:          "0 B",
		1023:       "1023 B",
		1024:       "1.0 KB",
		1536:       "1.5 KB",
		1048576:    "1.0 MB",
		1073741824: "1.0 GB",
	}
	for in, want := range cases {
		if got := humanBytes(in); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", in, got, want)
		}
	}
}
