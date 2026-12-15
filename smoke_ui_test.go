//go:build smoke

package main

import (
	"archive/zip"
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"github.com/HugoSmits86/nativewebp"
	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"

	"github.com/khoandev/theme-compressor/internal/compressor"
)

// TestSmokeUI drives the real widget tree through Fyne's software renderer: it
// compresses a self-made fixture folder, checks the resulting state and writes
// screenshots of the initial and finished window to the temporary directory.
func TestSmokeUI(t *testing.T) {
	fixture := buildFixture(t)

	a := test.NewApp()
	defer a.Quit()

	win := test.NewWindow(nil)
	defer win.Close()
	win.Resize(fyne.NewSize(760, 620))

	u := newCompressorUI(win, a.Preferences())
	win.SetContent(u.content)
	u.content.Refresh()

	capture := func(name string) {
		img := win.Canvas().Capture()
		if img == nil {
			t.Fatalf("capture %s returned nil", name)
		}
		path := filepath.Join(os.TempDir(), name)
		f, err := os.Create(path)
		if err != nil {
			t.Fatalf("create %s: %v", path, err)
		}
		defer f.Close()
		if err := png.Encode(f, img); err != nil {
			t.Fatalf("encode %s: %v", path, err)
		}
		t.Logf("captured %s (%dx%d)", path, img.Bounds().Dx(), img.Bounds().Dy())
	}

	capture("tc-initial.png")

	if got := len(u.levelSelect.Options); got != len(levelChoices) {
		t.Errorf("level select has %d options, want %d", got, len(levelChoices))
	}
	if u.level != compressor.LevelBalanced {
		t.Errorf("default level = %q, want %q", u.level, compressor.LevelBalanced)
	}
	u.levelSelect.SetSelected(levelChoices[2].label)
	if u.level != compressor.LevelStrong {
		t.Fatalf("level after selecting %q = %q", levelChoices[2].label, u.level)
	}
	if got := a.Preferences().String(levelPreference); got != string(compressor.LevelStrong) {
		t.Errorf("stored preference = %q, want %q", got, compressor.LevelStrong)
	}
	u.levelSelect.SetSelected(levelChoices[1].label)
	if got := a.Preferences().String(levelPreference); got != string(compressor.LevelBalanced) {
		t.Errorf("stored preference = %q, want %q", got, compressor.LevelBalanced)
	}

	if !u.startButton.Disabled() {
		t.Error("start button enabled before a folder is selected")
	}
	if !u.saveButton.Disabled() {
		t.Error("save button enabled before a run")
	}

	u.selectFolder(fixture)
	if u.startButton.Disabled() {
		t.Fatal("start button disabled after selecting a folder")
	}

	u.onStart()

	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) && u.running {
		time.Sleep(50 * time.Millisecond)
	}

	summary, status, zipPath := u.summaryLabel.Text, u.statusLabel.Text, u.tempZip
	t.Logf("status=%q", status)
	t.Logf("summary=%q", summary)
	if zipPath == "" || u.running {
		t.Fatalf("compression never finished: status %q", status)
	}
	if u.saveButton.Disabled() {
		t.Error("save button disabled after a run")
	}
	if !strings.Contains(summary, "ảnh đã nén") {
		t.Fatalf("summary = %q", summary)
	}

	capture("tc-done.png")
	defer os.Remove(zipPath)

	r, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("open zip %s: %v", zipPath, err)
	}
	defer r.Close()

	names := map[string]bool{}
	for _, f := range r.File {
		names[f.Name] = true
	}
	root := filepath.Base(fixture)
	for _, want := range []string{
		root + "/",
		root + "/photo.jpg",
		root + "/logo.png",
		root + "/scan.tiff",
		root + "/anim.gif",
		root + "/icon.bmp",
		root + "/art.webp",
		root + "/notes.txt",
		root + "/sub/inner.txt",
		root + "/empty/",
	} {
		if !names[want] {
			t.Errorf("zip missing %q", want)
		}
	}
}

// buildFixture writes one folder holding every supported format plus files that
// must survive untouched.
func buildFixture(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "Theme")

	solid := func(w, h int, c color.RGBA) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := range h {
			for x := range w {
				img.SetRGBA(x, y, color.RGBA{
					R: uint8(min(255, int(c.R)+x*4)),
					G: uint8(min(255, int(c.G)+y*4)),
					B: c.B,
					A: 255,
				})
			}
		}
		return img
	}

	writeEncoded := func(rel string, encode func(*bytes.Buffer) error) {
		var buf bytes.Buffer
		if err := encode(&buf); err != nil {
			t.Fatalf("encode %s: %v", rel, err)
		}
		mustSmokeWrite(t, filepath.Join(root, rel), buf.Bytes())
	}

	writeEncoded("photo.jpg", func(b *bytes.Buffer) error {
		return jpeg.Encode(b, solid(300, 300, color.RGBA{R: 40, G: 90, B: 160}), &jpeg.Options{Quality: 100})
	})
	writeEncoded("logo.png", func(b *bytes.Buffer) error {
		return png.Encode(b, solid(256, 256, color.RGBA{G: 60}))
	})
	writeEncoded("scan.tiff", func(b *bytes.Buffer) error {
		return tiff.Encode(b, solid(400, 400, color.RGBA{B: 90}), &tiff.Options{Compression: tiff.Uncompressed})
	})
	writeEncoded("anim.gif", func(b *bytes.Buffer) error {
		frames := []*image.Paletted{palettedTile(0), palettedTile(200)}
		return gif.EncodeAll(b, &gif.GIF{Image: frames, Delay: []int{10, 10}})
	})
	writeEncoded("icon.bmp", func(b *bytes.Buffer) error {
		return bmp.Encode(b, solid(64, 64, color.RGBA{R: 120}))
	})
	writeEncoded("art.webp", func(b *bytes.Buffer) error {
		return nativewebp.Encode(b, solid(64, 64, color.RGBA{R: 200, B: 40}), &nativewebp.Options{CompressionLevel: nativewebp.BestCompression})
	})

	mustSmokeWrite(t, filepath.Join(root, "notes.txt"), []byte("xin chào\n"))
	mustSmokeWrite(t, filepath.Join(root, "sub", "inner.txt"), []byte("inner\n"))
	mustSmokeWrite(t, filepath.Join(root, "broken.jpg"), []byte{0xFF, 0xD8, 0x00, 0x01})
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatalf("mkdir empty: %v", err)
	}
	return root
}

func palettedTile(shade uint8) *image.Paletted {
	pal := color.Palette{color.RGBA{R: shade, A: 255}, color.RGBA{B: 255 - shade, A: 255}}
	frame := image.NewPaletted(image.Rect(0, 0, 32, 32), pal)
	for y := range 32 {
		for x := range 32 {
			frame.SetColorIndex(x, y, uint8((x/4+y/4)%2))
		}
	}
	return frame
}

func mustSmokeWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
