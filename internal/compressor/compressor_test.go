package compressor

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/HugoSmits86/nativewebp"
	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
	"golang.org/x/image/webp"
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

// noiseImage builds a deterministic opaque image that resists compression.
func noiseImage(w, h int) *image.RGBA {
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

// gradientImage builds a deterministic opaque image with smooth colour changes.
// fourColourImage builds flat artwork: four colours plus a transparent tile.
func fourColourImage(w, h int) *image.NRGBA {
	palette := []color.NRGBA{
		{R: 255, A: 255},
		{G: 255, A: 255},
		{B: 255, A: 255},
		{A: 0},
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, palette[(x/8+y/8)%len(palette)])
		}
	}
	return img
}

func gradientImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(x * 255 / max(w-1, 1)),
				G: uint8(y * 255 / max(h-1, 1)),
				B: 128,
				A: 255,
			})
		}
	}
	return img
}

func jpegBytes(t *testing.T, img image.Image, quality int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func pngBytes(t *testing.T, img image.Image, level png.CompressionLevel) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: level}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func tiffBytes(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := tiff.Encode(&buf, img, &tiff.Options{Compression: tiff.Uncompressed}); err != nil {
		t.Fatalf("encode tiff: %v", err)
	}
	return buf.Bytes()
}

func bmpBytes(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := bmp.Encode(&buf, img); err != nil {
		t.Fatalf("encode bmp: %v", err)
	}
	return buf.Bytes()
}

func webpBytes(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	opts := nativewebp.Options{CompressionLevel: nativewebp.BestCompression}
	if err := nativewebp.Encode(&buf, img, &opts); err != nil {
		t.Fatalf("encode webp: %v", err)
	}
	return buf.Bytes()
}

func palettedFrame(w, h int, shade uint8) *image.Paletted {
	pal := color.Palette{color.RGBA{R: shade, A: 255}, color.RGBA{B: 255 - shade, A: 255}}
	frame := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	for y := range h {
		for x := range w {
			frame.SetColorIndex(x, y, uint8((x/4+y/4)%2))
		}
	}
	return frame
}

func gifBytes(t *testing.T, frames ...*image.Paletted) []byte {
	t.Helper()
	var buf bytes.Buffer
	if len(frames) == 1 {
		if err := gif.Encode(&buf, frames[0], nil); err != nil {
			t.Fatalf("encode gif: %v", err)
		}
		return buf.Bytes()
	}
	delays := make([]int, len(frames))
	for i := range delays {
		delays[i] = 7
	}
	if err := gif.EncodeAll(&buf, &gif.GIF{Image: frames, Delay: delays}); err != nil {
		t.Fatalf("encode gif: %v", err)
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

// treeSnapshot maps every path below root to its bytes (or "dir").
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

func TestCompressFolderPreservesTree(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Theme")
	mustWrite(t, filepath.Join(root, "photo.jpg"), jpegBytes(t, noiseImage(160, 160), 100))
	mustWrite(t, filepath.Join(root, "logos", "logo.png"), pngBytes(t, fourColourImage(96, 96), png.DefaultCompression))
	mustWrite(t, filepath.Join(root, "scans", "page.tiff"), tiffBytes(t, gradientImage(400, 400)))
	mustWrite(t, filepath.Join(root, "anim.gif"), gifBytes(t, palettedFrame(24, 24, 0), palettedFrame(24, 24, 200)))
	mustWrite(t, filepath.Join(root, "still.gif"), gifBytes(t, palettedFrame(16, 16, 40)))
	mustWrite(t, filepath.Join(root, "icon.BMP"), bmpBytes(t, gradientImage(32, 32)))
	mustWrite(t, filepath.Join(root, "art.webp"), webpBytes(t, gradientImage(32, 32)))
	mustWrite(t, filepath.Join(root, "notes.txt"), []byte("xin chào\n"))
	mustWrite(t, filepath.Join(root, "broken.jpg"), []byte{0xFF, 0xD8, 0x00, 0x01, 0x02})
	mustMkdir(t, filepath.Join(root, "empty"))

	before := treeSnapshot(t, root)
	zipPath := filepath.Join(t.TempDir(), "out.zip")
	res, err := CompressFolder(root, zipPath, LevelBalanced, nil)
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
	if !bytes.Equal(data["Theme/broken.jpg"], []byte(before["broken.jpg"])) {
		t.Error("corrupt jpeg was modified")
	}
	if !bytes.Equal(data["Theme/icon.BMP"], []byte(before["icon.BMP"])) {
		t.Error("bmp bytes changed; it cannot be re-encoded losslessly")
	}
	if res.ImagesInvalid != 1 {
		t.Errorf("ImagesInvalid = %d, want 1", res.ImagesInvalid)
	}
	if res.FilesCopied != 1 {
		t.Errorf("FilesCopied = %d, want 1", res.FilesCopied)
	}
	if res.ImagesCompressed < 3 {
		t.Errorf("ImagesCompressed = %d, want at least 3 (jpeg, png, tiff)", res.ImagesCompressed)
	}
	if res.ArchiveSize <= 0 {
		t.Errorf("ArchiveSize = %d, want > 0", res.ArchiveSize)
	}

	anim, err := gif.DecodeAll(bytes.NewReader(data["Theme/anim.gif"]))
	if err != nil {
		t.Fatalf("stored animated gif does not decode: %v", err)
	}
	if len(anim.Image) != 2 {
		t.Errorf("animated gif has %d frames, want 2", len(anim.Image))
	}
	if _, err := png.Decode(bytes.NewReader(data["Theme/logos/logo.png"])); err != nil {
		t.Errorf("stored png does not decode: %v", err)
	}
	if _, err := tiff.Decode(bytes.NewReader(data["Theme/scans/page.tiff"])); err != nil {
		t.Errorf("stored tiff does not decode: %v", err)
	}
	if _, err := webp.Decode(bytes.NewReader(data["Theme/art.webp"])); err != nil {
		t.Errorf("stored webp does not decode: %v", err)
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

// insertPNGTextChunk splices a tEXt chunk holding text just before the first
// IDAT chunk, mimicking the metadata bloat found in themed nine-patch files.
func insertPNGTextChunk(t *testing.T, data, text []byte) []byte {
	t.Helper()
	at := bytes.Index(data, []byte("IDAT"))
	if at < 4 {
		t.Fatalf("no IDAT chunk in %d-byte PNG", len(data))
	}
	chunk := make([]byte, 0, len(text)+12)
	var word [4]byte
	binary.BigEndian.PutUint32(word[:], uint32(len(text)))
	chunk = append(chunk, word[:]...)
	chunk = append(chunk, "tEXt"...)
	chunk = append(chunk, text...)
	binary.BigEndian.PutUint32(word[:], crc32.ChecksumIEEE(chunk[len(chunk)-len(text)-4:]))
	chunk = append(chunk, word[:]...)
	out := make([]byte, 0, len(data)+len(chunk))
	out = append(out, data[:at-4]...)
	out = append(out, chunk...)
	return append(out, data[at-4:]...)
}

// assertValidNinePatch checks the border rules the platform enforces: corners
// fully transparent, every other border pixel either transparent or opaque
// black, and at least one stretch marker on the top and left edges.
func assertValidNinePatch(t *testing.T, img image.Image) {
	t.Helper()
	b := img.Bounds()
	if b.Dx() < 3 || b.Dy() < 3 {
		t.Fatalf("nine-patch too small: %v", b)
	}
	px := func(x, y int) color.NRGBA {
		return color.NRGBAModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA)
	}
	for _, c := range [][2]int{{0, 0}, {b.Dx() - 1, 0}, {0, b.Dy() - 1}, {b.Dx() - 1, b.Dy() - 1}} {
		if got := px(c[0], c[1]); got.A != 0 {
			t.Errorf("corner (%d,%d) alpha = %d, want 0", c[0], c[1], got.A)
		}
	}
	top, left := 0, 0
	check := func(x, y int) {
		got := px(x, y)
		if got.A == 0 {
			return
		}
		if got != (color.NRGBA{A: 255}) {
			t.Errorf("border pixel (%d,%d) = %v, want transparent or opaque black", x, y, got)
		}
	}
	for x := 1; x < b.Dx()-1; x++ {
		check(x, 0)
		check(x, b.Dy()-1)
		if px(x, 0).A == 255 {
			top++
		}
	}
	for y := 1; y < b.Dy()-1; y++ {
		check(0, y)
		check(b.Dx()-1, y)
		if px(0, y).A == 255 {
			left++
		}
	}
	if top == 0 || left == 0 {
		t.Errorf("stretch markers missing: top=%d left=%d, want both > 0", top, left)
	}
}

// TestNinePatchSyntheticGradientStaysValid proves *.9.png (and a bare 9.png)
// still compress — the encoder strips ancillary text chunks and re-encodes
// at best compression — while every pixel, border markers included, survives
// identical, so the stored file is still a valid nine-patch. The gradient
// interior holds over 256 colours, so the balanced level would quantise a
// regular PNG; a nine-patch must never take that path.
func TestNinePatchSyntheticGradientStaysValid(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 160, 160))
	grad := gradientImage(160, 160)
	for y := range 160 {
		for x := range 160 {
			src.SetNRGBA(x, y, color.NRGBAModel.Convert(grad.At(x, y)).(color.NRGBA))
		}
	}
	black, clear := color.NRGBA{A: 255}, color.NRGBA{}
	for i := range 160 {
		src.SetNRGBA(i, 0, clear)
		src.SetNRGBA(i, 159, clear)
		src.SetNRGBA(0, i, clear)
		src.SetNRGBA(159, i, clear)
	}
	for i := 10; i <= 50; i++ {
		src.SetNRGBA(i, 0, black)
		src.SetNRGBA(0, i, black)
	}
	for i := 20; i <= 120; i++ {
		src.SetNRGBA(159, i, black)
		src.SetNRGBA(i, 159, black)
	}
	assertValidNinePatch(t, src)

	payload := insertPNGTextChunk(t, pngBytes(t, src, png.DefaultCompression), bytes.Repeat([]byte("x"), 900))
	root := filepath.Join(t.TempDir(), "Theme")
	names := []string{"button.9.png", "9.png", "ICON.9.PNG"}
	for _, name := range names {
		mustWrite(t, filepath.Join(root, name), payload)
	}
	mustWrite(t, filepath.Join(root, "normal.png"), pngBytes(t, fourColourImage(96, 96), png.DefaultCompression))

	zipPath := filepath.Join(t.TempDir(), "out.zip")
	res, err := CompressFolder(root, zipPath, LevelBalanced, nil)
	if err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}
	data, _ := zipEntries(t, zipPath)
	for _, name := range names {
		stored, ok := data["Theme/"+name]
		if !ok {
			t.Errorf("entry %q missing from archive", name)
			continue
		}
		if len(stored) >= len(payload) {
			t.Errorf("%s stored %d bytes, want < original %d", name, len(stored), len(payload))
		}
		decoded, err := png.Decode(bytes.NewReader(stored))
		if err != nil {
			t.Errorf("%s does not decode after compression: %v", name, err)
			continue
		}
		if !pixelsIdentical(src, decoded) {
			t.Errorf("%s pixels changed by compression", name)
		}
		assertValidNinePatch(t, decoded)
	}
	if res.FilesCopied != 0 {
		t.Errorf("FilesCopied = %d, want 0", res.FilesCopied)
	}
	if res.ImagesCompressed != len(names)+1 || res.ImagesKept != 0 || res.ImagesInvalid != 0 {
		t.Errorf("compressed/kept/invalid = %d/%d/%d, want %d/0/0", res.ImagesCompressed, res.ImagesKept, res.ImagesInvalid, len(names)+1)
	}
}

// stageTestdata copies the named testdata files into a fresh Theme tree and
// compresses it at level, returning the stored ZIP entries by entry name.
func stageTestdata(t *testing.T, level Level, rels ...string) map[string][]byte {
	t.Helper()
	root := filepath.Join(t.TempDir(), "Theme")
	for _, rel := range rels {
		data, err := os.ReadFile(filepath.Join("testdata", rel))
		if err != nil {
			t.Fatalf("read testdata %s: %v", rel, err)
		}
		mustWrite(t, filepath.Join(root, filepath.Base(rel)), data)
	}
	zipPath := filepath.Join(t.TempDir(), "out.zip")
	if _, err := CompressFolder(root, zipPath, level, nil); err != nil {
		t.Fatalf("CompressFolder(%s): %v", level, err)
	}
	data, _ := zipEntries(t, zipPath)
	return data
}

func testdataNinePatchNames(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join("testdata", "ninepatch"))
	if err != nil {
		t.Fatalf("read ninepatch testdata: %v", err)
	}
	var rels []string
	for _, e := range entries {
		if !e.IsDir() {
			rels = append(rels, "ninepatch/"+e.Name())
		}
	}
	if len(rels) == 0 {
		t.Fatal("no nine-patch samples in testdata/ninepatch")
	}
	return rels
}

// TestNinePatchRealThemeFilesStayValid compresses real nine-patch files from
// a shipped theme (testdata/ninepatch) at the palette-quantising levels and
// proves each stored file is smaller, pixel-identical (border included) and
// still a valid nine-patch.
func TestNinePatchRealThemeFilesStayValid(t *testing.T) {
	rels := testdataNinePatchNames(t)
	for _, level := range []Level{LevelBalanced, LevelStrong} {
		t.Run(string(level), func(t *testing.T) {
			stored := stageTestdata(t, level, rels...)
			for _, rel := range rels {
				name := filepath.Base(rel)
				origBytes, err := os.ReadFile(filepath.Join("testdata", rel))
				if err != nil {
					t.Fatalf("read %s: %v", rel, err)
				}
				got, ok := stored["Theme/"+name]
				if !ok {
					t.Errorf("%s missing from archive", name)
					continue
				}
				if len(got) >= len(origBytes) {
					t.Errorf("%s stored %d bytes, want < original %d", name, len(got), len(origBytes))
				}
				origImg, err := png.Decode(bytes.NewReader(origBytes))
				if err != nil {
					t.Fatalf("%s: decode original: %v", name, err)
				}
				gotImg, err := png.Decode(bytes.NewReader(got))
				if err != nil {
					t.Errorf("%s: decode stored: %v", name, err)
					continue
				}
				if !pixelsIdentical(origImg, gotImg) {
					t.Errorf("%s pixels changed by compression", name)
				}
				assertValidNinePatch(t, gotImg)
			}
		})
	}
}

// TestRealThemeSamplesAllFormatsStayDecodable compresses real samples of
// every image format the source theme ships — PNG, nine-patch PNG and JPEG
// (the theme holds no GIF/WebP/TIFF/BMP; those are covered synthetically in
// TestCompressFolderPreservesTree) — and proves each stored entry still
// decodes at the original dimensions.
func TestRealThemeSamplesAllFormatsStayDecodable(t *testing.T) {
	rels := append([]string{"images/264.jpg", "images/font_clock.png"}, testdataNinePatchNames(t)...)
	stored := stageTestdata(t, LevelBalanced, rels...)
	for _, rel := range rels {
		name := filepath.Base(rel)
		origBytes, err := os.ReadFile(filepath.Join("testdata", rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		got, ok := stored["Theme/"+name]
		if !ok {
			t.Errorf("%s missing from archive", name)
			continue
		}
		decode := png.Decode
		if strings.HasSuffix(strings.ToLower(name), ".jpg") {
			decode = jpeg.Decode
		}
		origImg, err := decode(bytes.NewReader(origBytes))
		if err != nil {
			t.Fatalf("%s: decode original: %v", name, err)
		}
		gotImg, err := decode(bytes.NewReader(got))
		if err != nil {
			t.Errorf("%s: stored file does not decode: %v", name, err)
			continue
		}
		if gotImg.Bounds() != origImg.Bounds() {
			t.Errorf("%s dimensions %v, want %v", name, gotImg.Bounds(), origImg.Bounds())
		}
	}
}

func TestJPEGRecompressesSmaller(t *testing.T) {
	root := filepath.Join(t.TempDir(), "jpgs")
	orig := jpegBytes(t, noiseImage(400, 400), 100)
	mustWrite(t, filepath.Join(root, "big.jpg"), orig)

	zipPath := filepath.Join(t.TempDir(), "out.zip")
	res, err := CompressFolder(root, zipPath, LevelBalanced, nil)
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

func TestPNGLossless(t *testing.T) {
	root := filepath.Join(t.TempDir(), "pngs")
	src := gradientImage(128, 128)
	mustWrite(t, filepath.Join(root, "art.png"), pngBytes(t, src, png.DefaultCompression))

	zipPath := filepath.Join(t.TempDir(), "out.zip")
	res, err := CompressFolder(root, zipPath, LevelLossless, nil)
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
	if !samePixels(out, src) {
		t.Error("png pixels changed")
	}
}

func TestPNGLowColourBecomesIndexed(t *testing.T) {
	// Four-colour artwork: indexed PNG data should beat any truecolour encoding.
	src := fourColourImage(96, 96)
	orig := pngBytes(t, src, png.DefaultCompression)

	root := filepath.Join(t.TempDir(), "art")
	mustWrite(t, filepath.Join(root, "badge.png"), orig)
	zipPath := filepath.Join(t.TempDir(), "out.zip")
	res, err := CompressFolder(root, zipPath, LevelBalanced, nil)
	if err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}
	if res.ImagesCompressed != 1 {
		t.Fatalf("ImagesCompressed = %d, want 1", res.ImagesCompressed)
	}

	data, _ := zipEntries(t, zipPath)
	out := data["art/badge.png"]
	if len(out) >= len(orig) {
		t.Fatalf("indexed png %d bytes, not smaller than %d", len(out), len(orig))
	}
	t.Logf("low-colour png: %d -> %d bytes", len(orig), len(out))

	decoded, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("stored png does not decode: %v", err)
	}
	if _, ok := decoded.(*image.Paletted); !ok {
		t.Errorf("stored png decoded as %T, want *image.Paletted", decoded)
	}
	if !samePixels(decoded, src) {
		t.Error("png pixels changed")
	}
}

// TestPNGQuantisationLowersSize proves the libimagequant path: when the level
// allows quantisation, the palette encoding beats the truecolour encoding.
func TestPNGQuantisationLowersSize(t *testing.T) {
	photo := noiseImage(256, 256)
	cfg := settings{pngPalette: true, pngDither: true}

	target := pngTarget(photo, cfg)
	paletted, ok := target.(*image.Paletted)
	if !ok {
		t.Fatalf("pngTarget returned %T, want *image.Paletted", target)
	}
	if len(paletted.Palette) > 256 {
		t.Errorf("palette holds %d colours, want at most 256", len(paletted.Palette))
	}

	truecolour := pngBytes(t, photo, png.BestCompression)
	quantised := pngBytes(t, paletted, png.BestCompression)
	t.Logf("png: truecolour=%d quantised=%d bytes", len(truecolour), len(quantised))
	if len(quantised) >= len(truecolour) {
		t.Fatalf("quantised png %d bytes not smaller than truecolour %d", len(quantised), len(truecolour))
	}
}

// TestHighLevelKeepsPNGTrueColour covers the level gate: the high-quality level
// never quantises, so the pixels survive untouched.
func TestHighLevelKeepsPNGTrueColour(t *testing.T) {
	src := noiseImage(192, 192)
	orig := pngBytes(t, src, png.DefaultCompression)

	root := filepath.Join(t.TempDir(), "noise")
	mustWrite(t, filepath.Join(root, "grain.png"), orig)
	zipPath := filepath.Join(t.TempDir(), "out.zip")
	res, err := CompressFolder(root, zipPath, LevelHighQuality, nil)
	if err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}
	if res.ImagesInvalid != 0 || res.ImagesCompressed+res.ImagesKept != 1 {
		t.Fatalf("invalid/compressed+kept = %d/%d, want 0/1", res.ImagesInvalid, res.ImagesCompressed+res.ImagesKept)
	}

	data, _ := zipEntries(t, zipPath)
	decoded, err := png.Decode(bytes.NewReader(data["noise/grain.png"]))
	if err != nil {
		t.Fatalf("stored png does not decode: %v", err)
	}
	if _, ok := decoded.(*image.Paletted); ok {
		t.Error("high-quality level quantised the png")
	}
	if !samePixels(decoded, src) {
		t.Error("png pixels changed")
	}
}

func TestLosslessLevelKeepsJPEGBytes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "lossless")
	orig := jpegBytes(t, noiseImage(200, 200), 100)
	mustWrite(t, filepath.Join(root, "photo.jpg"), orig)
	mustWrite(t, filepath.Join(root, "logo.png"), pngBytes(t, gradientImage(64, 64), png.DefaultCompression))

	zipPath := filepath.Join(t.TempDir(), "out.zip")
	res, err := CompressFolder(root, zipPath, LevelLossless, nil)
	if err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}
	if res.ImagesKept != 1 || res.ImagesCompressed != 1 {
		t.Fatalf("kept/compressed = %d/%d, want 1/1", res.ImagesKept, res.ImagesCompressed)
	}

	data, _ := zipEntries(t, zipPath)
	if !bytes.Equal(data["lossless/photo.jpg"], orig) {
		t.Error("lossless level modified the jpeg bytes")
	}
	decoded, err := png.Decode(bytes.NewReader(data["lossless/logo.png"]))
	if err != nil {
		t.Fatalf("stored png does not decode: %v", err)
	}
	if !samePixels(decoded, gradientImage(64, 64)) {
		t.Error("lossless level changed png pixels")
	}
}

func TestUnknownLevelRejected(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "a.txt"), []byte("x"))
	if _, err := CompressFolder(dir, filepath.Join(t.TempDir(), "out.zip"), Level("extreme"), nil); err == nil {
		t.Error("unknown level accepted")
	}
}

func TestPNGManyColoursStayTruecolour(t *testing.T) {
	src := gradientImage(128, 128) // far more than 256 distinct colours
	if _, ok := pngPaletted(src); ok {
		t.Fatal("pngPaletted accepted an image with thousands of colours")
	}
	root := filepath.Join(t.TempDir(), "many")
	mustWrite(t, filepath.Join(root, "photo.png"), pngBytes(t, src, png.DefaultCompression))

	zipPath := filepath.Join(t.TempDir(), "out.zip")
	if _, err := CompressFolder(root, zipPath, LevelLossless, nil); err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}
	data, _ := zipEntries(t, zipPath)
	decoded, err := png.Decode(bytes.NewReader(data["many/photo.png"]))
	if err != nil {
		t.Fatalf("stored png does not decode: %v", err)
	}
	if _, ok := decoded.(*image.Paletted); ok {
		t.Error("many-colour png was quantised to a palette")
	}
	if !samePixels(decoded, src) {
		t.Error("png pixels changed")
	}
}

func TestTIFFRecompressed(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tiffs")
	orig := tiffBytes(t, gradientImage(400, 400))
	mustWrite(t, filepath.Join(root, "scan.tif"), orig)

	zipPath := filepath.Join(t.TempDir(), "out.zip")
	res, err := CompressFolder(root, zipPath, LevelBalanced, nil)
	if err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}
	if res.ImagesCompressed != 1 {
		t.Fatalf("ImagesCompressed = %d, want 1", res.ImagesCompressed)
	}

	data, _ := zipEntries(t, zipPath)
	out := data["tiffs/scan.tif"]
	if len(out) >= len(orig) {
		t.Fatalf("compressed tiff %d bytes, not smaller than %d", len(out), len(orig))
	}
	img, err := tiff.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("stored tiff does not decode: %v", err)
	}
	if !samePixels(img, gradientImage(400, 400)) {
		t.Error("tiff pixels changed")
	}
}

func TestTIFFMultiPageKept(t *testing.T) {
	root := filepath.Join(t.TempDir(), "pages")
	single := tiffBytes(t, gradientImage(40, 40))
	// Link a second IFD so the file advertises two pages.
	multi := append([]byte{}, single...)
	off := len(multi)
	var link [4]byte
	link[0], link[1], link[2], link[3] = byte(off), byte(off>>8), byte(off>>16), byte(off>>24)
	copy(multi[4:8], link[:]) // IFD0 now points at the appended page

	mustWrite(t, filepath.Join(root, "multi.tif"), multi)
	zipPath := filepath.Join(t.TempDir(), "out.zip")
	res, err := CompressFolder(root, zipPath, LevelBalanced, nil)
	if err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}
	if res.ImagesCompressed != 0 {
		t.Errorf("ImagesCompressed = %d, want 0 for a multi-page tiff", res.ImagesCompressed)
	}
	data, _ := zipEntries(t, zipPath)
	if !bytes.Equal(data["pages/multi.tif"], multi) {
		t.Error("multi-page tiff bytes changed")
	}
}

func TestGIFStaysDecodable(t *testing.T) {
	root := filepath.Join(t.TempDir(), "gifs")
	mustWrite(t, filepath.Join(root, "one.gif"), gifBytes(t, palettedFrame(24, 24, 90)))

	zipPath := filepath.Join(t.TempDir(), "out.zip")
	if _, err := CompressFolder(root, zipPath, LevelBalanced, nil); err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}
	data, _ := zipEntries(t, zipPath)
	g, err := gif.DecodeAll(bytes.NewReader(data["gifs/one.gif"]))
	if err != nil {
		t.Fatalf("stored gif does not decode: %v", err)
	}
	if len(g.Image) != 1 {
		t.Errorf("frames = %d, want 1", len(g.Image))
	}
}

// withOrientation splices an EXIF APP1 block carrying orientation o into a JPEG.
func withOrientation(jpegData []byte, o byte) []byte {
	tiff := []byte{
		'I', 'I', 42, 0, 8, 0, 0, 0, // little endian, magic 42, IFD0 at 8
		1, 0, // one entry
		0x12, 0x01, 3, 0, 1, 0, 0, 0, o, 0, 0, 0, 0, 0, // tag 0x0112, SHORT, count 1, value
	}
	payload := append([]byte("Exif\x00\x00"), tiff...)
	segLen := len(payload) + 2
	out := []byte{0xFF, 0xD8, 0xFF, 0xE1, byte(segLen >> 8), byte(segLen)}
	out = append(out, payload...)
	return append(out, jpegData[2:]...)
}

func TestJPEGOrientationApplied(t *testing.T) {
	base := jpegBytes(t, gradientImage(40, 20), 100)
	root := filepath.Join(t.TempDir(), "exif")
	mustWrite(t, filepath.Join(root, "rotated.jpg"), withOrientation(base, 6))
	mustWrite(t, filepath.Join(root, "plain.jpg"), base)

	zipPath := filepath.Join(t.TempDir(), "out.zip")
	if _, err := CompressFolder(root, zipPath, LevelBalanced, nil); err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}
	data, _ := zipEntries(t, zipPath)

	rot, err := jpeg.DecodeConfig(bytes.NewReader(data["exif/rotated.jpg"]))
	if err != nil {
		t.Fatalf("stored rotated jpeg does not decode: %v", err)
	}
	if rot.Width != 20 || rot.Height != 40 {
		t.Errorf("oriented jpeg = %dx%d, want 20x40", rot.Width, rot.Height)
	}

	plain, err := jpeg.DecodeConfig(bytes.NewReader(data["exif/plain.jpg"]))
	if err != nil {
		t.Fatalf("stored plain jpeg does not decode: %v", err)
	}
	if plain.Width != 40 || plain.Height != 20 {
		t.Errorf("plain jpeg = %dx%d, want 40x20", plain.Width, plain.Height)
	}
}

type progressCall struct {
	done, total int
	current     string
}

func TestCompressFolderProgress(t *testing.T) {
	root := filepath.Join(t.TempDir(), "prog")
	mustWrite(t, filepath.Join(root, "a.jpg"), jpegBytes(t, noiseImage(32, 32), 100))
	mustWrite(t, filepath.Join(root, "b.txt"), []byte("hello"))
	mustMkdir(t, filepath.Join(root, "sub"))

	expected := countTreeEntries(t, root)
	var calls []progressCall
	zipPath := filepath.Join(t.TempDir(), "out.zip")
	if _, err := CompressFolder(root, zipPath, LevelBalanced, func(done, total int, current string) {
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

func TestCompressFolderRejectsBadSource(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(t.TempDir(), "out.zip")
	mustWrite(t, filepath.Join(dir, "a.txt"), []byte("x"))

	if _, err := CompressFolder(filepath.Join(dir, "a.txt"), zipPath, LevelBalanced, nil); err == nil {
		t.Error("regular file accepted as source")
	}
	if _, err := CompressFolder(filepath.Join(dir, "missing"), zipPath, LevelBalanced, nil); err == nil {
		t.Error("missing directory accepted as source")
	}
	if _, err := CompressFolder("/", zipPath, LevelBalanced, nil); err == nil {
		t.Error("filesystem root accepted as source")
	}
}

func TestTIFFPageCount(t *testing.T) {
	single := tiffBytes(t, gradientImage(8, 8))
	if got := tiffPageCount(single); got != 1 {
		t.Errorf("single page tiff reported %d pages, want 1", got)
	}
	for name, data := range map[string][]byte{
		"empty":      nil,
		"short":      {0x49, 0x49},
		"bad order":  {0x58, 0x58, 42, 0, 8, 0, 0, 0},
		"bad magic":  {0x49, 0x49, 43, 0, 8, 0, 0, 0},
		"bad offset": {0x49, 0x49, 42, 0, 0xFF, 0xFF, 0, 0},
		"truncated":  single[:10],
	} {
		if got := tiffPageCount(data); got != 0 {
			t.Errorf("%s: pages = %d, want 0", name, got)
		}
	}
}

// TestCJPEGBinaryUsed proves the mozjpeg path runs whenever a cjpeg binary is
// present: the stub copies a ready-made JPEG to stdout, so the stored bytes
// must match that payload instead of a standard-library encoding.
func TestCJPEGBinaryUsed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stub cjpeg is a shell script")
	}
	stubDir := t.TempDir()
	stubJPEG := jpegBytes(t, gradientImage(8, 8), 30)
	mustWrite(t, filepath.Join(stubDir, "payload.jpg"), stubJPEG)

	script := "#!/bin/sh\ncat > /dev/null\nexec cat \"$(dirname \"$0\")/payload.jpg\"\n"
	if err := os.WriteFile(filepath.Join(stubDir, "cjpeg"), []byte(script), 0o755); err != nil {
		t.Fatalf("write stub cjpeg: %v", err)
	}
	t.Setenv(cjpegEnv, stubDir)

	root := filepath.Join(t.TempDir(), "stub")
	mustWrite(t, filepath.Join(root, "photo.jpg"), jpegBytes(t, noiseImage(160, 160), 100))
	zipPath := filepath.Join(t.TempDir(), "out.zip")
	if _, err := CompressFolder(root, zipPath, LevelBalanced, nil); err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}

	data, _ := zipEntries(t, zipPath)
	if !bytes.Equal(data["stub/photo.jpg"], stubJPEG) {
		t.Error("stored jpeg came from the standard library, not from cjpeg")
	}
}

func TestCJPEGFallsBackToStdlib(t *testing.T) {
	t.Setenv(cjpegEnv, filepath.Join(t.TempDir(), "missing"))
	t.Setenv("PATH", "")

	root := filepath.Join(t.TempDir(), "fallback")
	orig := jpegBytes(t, noiseImage(160, 160), 100)
	mustWrite(t, filepath.Join(root, "photo.jpg"), orig)

	zipPath := filepath.Join(t.TempDir(), "out.zip")
	res, err := CompressFolder(root, zipPath, LevelBalanced, nil)
	if err != nil {
		t.Fatalf("CompressFolder: %v", err)
	}
	if res.ImagesCompressed != 1 {
		t.Fatalf("ImagesCompressed = %d, want 1", res.ImagesCompressed)
	}

	data, _ := zipEntries(t, zipPath)
	out := data["fallback/photo.jpg"]
	if bytes.Equal(out, orig) {
		t.Fatal("stored jpeg is the original; no encoder ran")
	}
	if _, err := jpeg.Decode(bytes.NewReader(out)); err != nil {
		t.Fatalf("stored jpeg does not decode: %v", err)
	}
}

// TestCJEGPDirPrefersShippedBinary covers the lookup order: an explicit env
// directory wins, then a cjpeg next to the executable, otherwise PATH.
func TestCJPEGDirLookup(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(cjpegEnv, dir)
	if got := cjpegDir(); got != dir {
		t.Errorf("cjpegDir() = %q, want %q", got, dir)
	}
	t.Setenv(cjpegEnv, "")
	// The test binary has no cjpeg beside it, so the lookup falls back to PATH.
	if got := cjpegDir(); got != "" {
		if _, err := os.Stat(filepath.Join(got, "cjpeg")); err != nil {
			t.Errorf("cjpegDir() = %q without a cjpeg binary", got)
		}
	}
}
