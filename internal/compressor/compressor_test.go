package compressor

import (
	"archive/zip"
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
}

// patternImage builds a deterministic pseudo-random opaque image that resists
// compression.
func patternImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	state := uint32(12345)
	for y := range h {
		for x := range w {
			state = state*1664525 + 1013904223
			img.SetRGBA(x, y, color.RGBA{R: uint8(state >> 24), G: uint8(state >> 16), B: uint8(state >> 8), A: 255})
		}
	}
	return img
}

func jpegBytes(t *testing.T, w, h, quality int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, patternImage(w, h), &jpeg.Options{Quality: quality}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func pngBytes(t *testing.T, w, h int, level png.CompressionLevel) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: level}
	if err := enc.Encode(&buf, patternImage(w, h)); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func zipEntries(t *testing.T, path string) (map[string][]byte, []string) {
	t.Helper()
	r, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open zip %s: %v", path, err)
	}
	defer r.Close()

	data := make(map[string][]byte, len(r.File))
	names := make([]string, 0, len(r.File))
	for _, f := range r.File {
		names = append(names, f.Name)
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open entry %s: %v", f.Name, err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read entry %s: %v", f.Name, err)
		}
		data[f.Name] = b
	}
	return data, names
}

// treeSnapshot maps every path below root to its size/bytes fingerprint.
func treeSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	snapshot := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			snapshot[rel] = "dir"
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		snapshot[rel] = string(b)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return snapshot
}

func countTreeEntries(t *testing.T, root string) int {
	t.Helper()
	n := 0
	if err := filepath.WalkDir(root, func(string, os.DirEntry, error) error {
		n++
		return nil
	}); err != nil {
		t.Fatalf("count %s: %v", root, err)
	}
	return n
}

func TestCompressFolderPreservesTree(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Theme")
	mustWrite(t, filepath.Join(root, "photo.jpg"), jpegBytes(t, 160, 160, 100))
	mustWrite(t, filepath.Join(root, "sub", "logo.png"), pngBytes(t, 64, 64, png.BestCompression))
	mustWrite(t, filepath.Join(root, "sub", "deep", "UPPER.JPG"), jpegBytes(t, 96, 96, 100))
	mustWrite(t, filepath.Join(root, "notes.txt"), []byte("xin chào\n"))
	mustWrite(t, filepath.Join(root, "broken.jpg"), []byte{0xFF, 0xD8, 0x00, 0x01, 0x02})
	mustMkdir(t, filepath.Join(root, "empty"))

	before := treeSnapshot(t, root)
	zipPath := filepath.Join(t.TempDir(), "out.zip")
	res, err := CompressFolder(root, zipPath, 80, nil)
	if err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}

	data, names := zipEntries(t, zipPath)
	present := map[string]bool{}
	for _, n := range names {
		if strings.HasPrefix(n, "/") || strings.Contains(n, "\\") {
			t.Fatalf("invalid entry name %q", n)
		}
		present[n] = true
	}

	for rel, kind := range before {
		want := "Theme"
		if rel != "." {
			want = "Theme/" + filepath.ToSlash(rel)
		}
		if kind == "dir" {
			want += "/"
		}
		if !present[want] {
			t.Errorf("missing entry %q (from %q)", want, rel)
		}
	}
	if !present["Theme/empty/"] {
		t.Error("empty directory entry missing")
	}
	if got, want := data["Theme/notes.txt"], []byte("xin chào\n"); !bytes.Equal(got, want) {
		t.Errorf("notes.txt bytes changed: %q", got)
	}
	if orig := before["broken.jpg"]; !bytes.Equal(data["Theme/broken.jpg"], []byte(orig)) {
		t.Error("corrupt jpeg was modified")
	}
	if res.ImagesInvalid != 1 {
		t.Errorf("ImagesInvalid = %d, want 1", res.ImagesInvalid)
	}
	if res.FilesCopied != 1 {
		t.Errorf("FilesCopied = %d, want 1", res.FilesCopied)
	}
	if res.ArchiveSize <= 0 {
		t.Errorf("ArchiveSize = %d, want > 0", res.ArchiveSize)
	}

	after := treeSnapshot(t, root)
	if len(before) != len(after) {
		t.Fatalf("source tree changed: %d entries before, %d after", len(before), len(after))
	}
	for rel, v := range before {
		if after[rel] != v {
			t.Errorf("source entry %q modified", rel)
		}
	}
}

func TestJPEGRecompressesSmaller(t *testing.T) {
	root := filepath.Join(t.TempDir(), "jpgs")
	orig := jpegBytes(t, 400, 400, 100)
	mustWrite(t, filepath.Join(root, "big.jpg"), orig)

	zipPath := filepath.Join(t.TempDir(), "out.zip")
	res, err := CompressFolder(root, zipPath, 60, nil)
	if err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}
	if res.ImagesCompressed != 1 {
		t.Fatalf("ImagesCompressed = %d, want 1", res.ImagesCompressed)
	}
	if res.ImagesKept != 0 || res.ImagesInvalid != 0 {
		t.Fatalf("kept/invalid = %d/%d, want 0/0", res.ImagesKept, res.ImagesInvalid)
	}
	if res.ImageBytesAfter >= res.ImageBytesBefore {
		t.Fatalf("after %d not smaller than before %d", res.ImageBytesAfter, res.ImageBytesBefore)
	}

	data, _ := zipEntries(t, zipPath)
	out := data["jpgs/big.jpg"]
	if len(out) >= len(orig) {
		t.Fatalf("recompressed jpeg %d bytes, not smaller than %d", len(out), len(orig))
	}
	if _, err := jpeg.Decode(bytes.NewReader(out)); err != nil {
		t.Fatalf("recompressed jpeg does not decode: %v", err)
	}
}

func samePixels(a, b image.Image) bool {
	if a.Bounds() != b.Bounds() {
		return false
	}
	bnd := a.Bounds()
	for y := bnd.Min.Y; y < bnd.Max.Y; y++ {
		for x := bnd.Min.X; x < bnd.Max.X; x++ {
			ar, ag, ab, aa := a.At(x, y).RGBA()
			br, bg, bb, ba := b.At(x, y).RGBA()
			if ar != br || ag != bg || ab != bb || aa != ba {
				return false
			}
		}
	}
	return true
}

func TestPNGLossless(t *testing.T) {
	root := filepath.Join(t.TempDir(), "pngs")
	mustWrite(t, filepath.Join(root, "art.png"), pngBytes(t, 128, 128, png.DefaultCompression))

	zipPath := filepath.Join(t.TempDir(), "out.zip")
	res, err := CompressFolder(root, zipPath, 80, nil)
	if err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}
	if res.ImagesCompressed+res.ImagesKept != 1 {
		t.Fatalf("compressed+kept = %d, want 1", res.ImagesCompressed+res.ImagesKept)
	}

	data, _ := zipEntries(t, zipPath)
	out, err := png.Decode(bytes.NewReader(data["pngs/art.png"]))
	if err != nil {
		t.Fatalf("stored png does not decode: %v", err)
	}
	if !samePixels(out, patternImage(128, 128)) {
		t.Error("png pixels changed")
	}
}

func TestPNGKeptWhenNotSmaller(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tight")
	orig := pngBytes(t, 32, 32, png.BestCompression)
	mustWrite(t, filepath.Join(root, "tight.png"), orig)

	zipPath := filepath.Join(t.TempDir(), "out.zip")
	res, err := CompressFolder(root, zipPath, 80, nil)
	if err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}
	if res.ImagesKept != 1 || res.ImagesCompressed != 0 {
		t.Fatalf("kept/compressed = %d/%d, want 1/0", res.ImagesKept, res.ImagesCompressed)
	}
	data, _ := zipEntries(t, zipPath)
	if !bytes.Equal(data["tight/tight.png"], orig) {
		t.Error("kept png bytes differ from the original")
	}
	if res.ImageBytesBefore != res.ImageBytesAfter {
		t.Errorf("before/after = %d/%d, want equal", res.ImageBytesBefore, res.ImageBytesAfter)
	}
}

type progressCall struct {
	done, total int
	current     string
}

func TestCompressFolderProgress(t *testing.T) {
	root := filepath.Join(t.TempDir(), "prog")
	mustWrite(t, filepath.Join(root, "a.jpg"), jpegBytes(t, 32, 32, 100))
	mustWrite(t, filepath.Join(root, "b.txt"), []byte("hello"))
	mustMkdir(t, filepath.Join(root, "sub"))

	expected := countTreeEntries(t, root)
	var calls []progressCall
	zipPath := filepath.Join(t.TempDir(), "out.zip")
	if _, err := CompressFolder(root, zipPath, 80, func(done, total int, current string) {
		calls = append(calls, progressCall{done, total, current})
	}); err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}

	if len(calls) != expected+1 {
		t.Fatalf("got %d progress calls, want %d", len(calls), expected+1)
	}
	if calls[0] != (progressCall{0, expected, ""}) {
		t.Fatalf("first call = %+v, want (0,%d,\"\")", calls[0], expected)
	}
	for i, c := range calls[1:] {
		if c.total != expected {
			t.Fatalf("call %d total = %d, want %d", i+1, c.total, expected)
		}
		if c.done != i+1 {
			t.Fatalf("call %d done = %d, want %d", i+1, c.done, i+1)
		}
	}
	if last := calls[len(calls)-1]; last.done != expected {
		t.Fatalf("final done = %d, want %d", last.done, expected)
	}
}

func TestCompressFolderRejectsBadQuality(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "a.txt"), []byte("x"))
	zipPath := filepath.Join(t.TempDir(), "out.zip")
	for _, q := range []int{-1, 0, 101, 1000} {
		if _, err := CompressFolder(dir, zipPath, q, nil); err == nil {
			t.Errorf("quality %d accepted, want error", q)
		}
	}
}

// jpegWithEXIFOrientation builds a minimal JPEG carrying an EXIF APP1 block
// with the given orientation tag.
func jpegWithEXIFOrientation(o byte) []byte {
	tiff := []byte{
		'I', 'I', 42, 0, 8, 0, 0, 0, // little endian, magic 42, IFD0 at 8
		1, 0, // one entry
		0x12, 0x01, 3, 0, 1, 0, 0, 0, o, 0, 0, 0, 0, 0, // tag 0x0112, SHORT, count 1, value, next IFD
	}
	payload := append([]byte("Exif\x00\x00"), tiff...)
	segLen := len(payload) + 2
	out := []byte{0xFF, 0xD8, 0xFF, 0xE1, byte(segLen >> 8), byte(segLen)}
	out = append(out, payload...)
	out = append(out, 0xFF, 0xDA, 0x00, 0x02)
	return out
}

func TestReadJPEGOrientation(t *testing.T) {
	if got := readJPEGOrientation(jpegWithEXIFOrientation(6)); got != 6 {
		t.Fatalf("orientation = %d, want 6", got)
	}
	if got := readJPEGOrientation(jpegWithEXIFOrientation(1)); got != 1 {
		t.Fatalf("orientation = %d, want 1", got)
	}

	malformed := map[string][]byte{
		"empty":            nil,
		"not jpeg":         []byte("GIF89a"),
		"truncated app1":   {0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x40, 'E', 'x', 'i', 'f'},
		"zero length":      {0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x00},
		"oversized length": {0xFF, 0xD8, 0xFF, 0xE1, 0xFF, 0xFF, 'E', 'x', 'i', 'f'},
		"bad tiff order":   {0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x0C, 'E', 'x', 'i', 'f', 0, 0, 'X', 'X', 0, 0, 0, 0},
	}
	for name, data := range malformed {
		if got := readJPEGOrientation(data); got != 1 {
			t.Errorf("%s: orientation = %d, want 1", name, got)
		}
	}

	full := jpegWithEXIFOrientation(6)
	for n := range len(full) {
		if got := readJPEGOrientation(full[:n]); got < 1 || got > 8 {
			t.Fatalf("prefix %d: orientation %d out of range", n, got)
		}
	}
}

func TestOrient(t *testing.T) {
	red := color.RGBA{R: 255, A: 255}
	green := color.RGBA{G: 255, A: 255}
	blue := color.RGBA{B: 255, A: 255}
	yellow := color.RGBA{R: 255, G: 255, A: 255}
	magenta := color.RGBA{R: 255, B: 255, A: 255}
	cyan := color.RGBA{G: 255, B: 255, A: 255}

	src := image.NewRGBA(image.Rect(0, 0, 2, 3))
	src.Set(0, 0, red)
	src.Set(1, 0, green)
	src.Set(0, 1, blue)
	src.Set(1, 1, yellow)
	src.Set(0, 2, magenta)
	src.Set(1, 2, cyan)

	if got := orient(src, 1); got != image.Image(src) {
		t.Error("orientation 1 should leave the image untouched")
	}

	rot := orient(src, 6)
	if b := rot.Bounds(); b.Dx() != 3 || b.Dy() != 2 {
		t.Fatalf("orientation 6 bounds = %dx%d, want 3x2", b.Dx(), b.Dy())
	}
	if !samePixels1(rot.At(0, 0), magenta) {
		t.Errorf("orientation 6 corner (0,0) = %v, want magenta", rot.At(0, 0))
	}
	if !samePixels1(rot.At(2, 1), green) {
		t.Errorf("orientation 6 corner (2,1) = %v, want green", rot.At(2, 1))
	}

	flipped := orient(src, 2)
	if !samePixels1(flipped.At(0, 0), green) || !samePixels1(flipped.At(1, 0), red) {
		t.Error("orientation 2 should flip horizontally")
	}

	half := orient(src, 3)
	if !samePixels1(half.At(0, 0), cyan) || !samePixels1(half.At(1, 2), red) {
		t.Error("orientation 3 should rotate 180 degrees")
	}
}

func samePixels1(got, want color.Color) bool {
	gr, gg, gb, ga := got.RGBA()
	wr, wg, wb, wa := want.RGBA()
	return gr == wr && gg == wg && gb == wb && ga == wa
}
