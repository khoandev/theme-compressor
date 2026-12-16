// Package compressor recompresses the images inside a folder and writes the
// complete directory tree to a ZIP archive.
package compressor

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/HugoSmits86/nativewebp"
	"github.com/disintegration/imaging"
	"github.com/nickalie/go-mozjpegbin"
	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
	"golang.org/x/image/webp"
)

// Level selects how aggressively the images are re-encoded.
type Level string

const (
	// LevelHighQuality keeps the most detail.
	LevelHighQuality Level = "high"
	// LevelBalanced is the default quality/size trade-off.
	LevelBalanced Level = "balanced"
	// LevelStrong produces the smallest files.
	LevelStrong Level = "strong"
	// LevelLossless never throws a pixel away; JPEG data stays untouched
	// because re-encoding it is lossy by nature.
	LevelLossless Level = "lossless"
)

// settings holds the encoder knobs of one level.
type settings struct {
	jpegQuality int  // 0 keeps JPEG data untouched
	pngPalette  bool // allow an adaptive 256-colour palette
	pngDither   bool // dither the palette mapping instead of nearest colour
}

// levels maps each level to its encoder settings.
var levels = map[Level]settings{
	LevelHighQuality: {jpegQuality: 92},
	LevelBalanced:    {jpegQuality: 82, pngPalette: true, pngDither: true},
	LevelStrong:      {jpegQuality: 72, pngPalette: true},
	LevelLossless:    {},
}

// cjpegEnv names a directory holding a cjpeg binary; it overrides the binary
// shipped next to the executable, which is how release builds find mozjpeg.
const cjpegEnv = "THEME_COMPRESSOR_CJPEG"

// imageExtensions lists the formats the compressor decodes and re-encodes.
var imageExtensions = map[string]bool{
	".jpg":  true,
	".jpeg": true,
	".jfif": true,
	".jpe":  true,
	".png":  true,
	".webp": true,
	".gif":  true,
	".tif":  true,
	".tiff": true,
	".bmp":  true,
}

// isNinePatchPNG reports whether path names an Android nine-patch image:
// "<name>.9.png" (or a bare "9.png"). Its one-pixel border encodes the
// stretch and content regions: marker pixels must stay opaque black and
// corners transparent, or the platform rejects the patch. Nine-patch files
// therefore only ever get a pixel-exact lossless re-encode (see
// encodeNinePatchPNG), never quantisation.
func isNinePatchPNG(path string) bool {
	name := strings.ToLower(filepath.Base(path))
	return name == "9.png" || strings.HasSuffix(name, ".9.png")
}

// Result summarises one compression run.
type Result struct {
	ImagesCompressed int
	ImagesKept       int // valid image kept because re-encoding was not smaller
	ImagesInvalid    int // decode/encode failed; original copied
	FilesCopied      int // regular non-image files
	Symlinks         int
	SpecialSkipped   int // sockets, FIFOs, devices
	ImageBytesBefore int64
	ImageBytesAfter  int64
	ArchiveSize      int64
}

// entry is one filesystem object found while scanning the source tree.
type entry struct {
	rel  string // slash-separated path relative to the source root; "." for the root
	abs  string
	info fs.FileInfo
}

// CompressFolder recompresses the images below srcDir and writes the whole tree,
// including empty directories and symlinks, to destZip. Every format gets the
// balanced settings of its own encoder; files that cannot shrink are stored
// with their original bytes, and non-image files are copied unchanged. The
// source tree is never modified.
//
// progress is called once with (0,total,"") after scanning, then after every
// processed archive entry with done 1..total and current = path relative to
// srcDir ("." for the root). It may be nil and is called from the caller's
// goroutine.
func CompressFolder(srcDir, destZip string, level Level, progress func(done, total int, current string)) (Result, error) {
	var res Result

	cfg, ok := levels[level]
	if !ok {
		return res, fmt.Errorf("compressor: unknown compression level %q", level)
	}

	absSrc, err := filepath.Abs(filepath.Clean(srcDir))
	if err != nil {
		return res, fmt.Errorf("compressor: resolve source %q: %w", srcDir, err)
	}
	info, err := os.Stat(absSrc)
	if err != nil {
		return res, fmt.Errorf("compressor: stat source %q: %w", absSrc, err)
	}
	if !info.IsDir() {
		return res, fmt.Errorf("compressor: source %q is not a directory", absSrc)
	}
	if filepath.Dir(absSrc) == absSrc {
		return res, fmt.Errorf("compressor: refusing to archive filesystem root %q", absSrc)
	}

	// Walk the resolved tree so a symlinked source directory is not treated as
	// a single symlink entry, while the archive root keeps the name the user sees.
	rootName := filepath.Base(absSrc)
	realSrc, err := filepath.EvalSymlinks(absSrc)
	if err != nil {
		return res, fmt.Errorf("compressor: resolve source %q: %w", absSrc, err)
	}
	entries, err := scan(realSrc)
	if err != nil {
		return res, err
	}

	f, err := os.Create(destZip)
	if err != nil {
		return res, fmt.Errorf("compressor: create archive %q: %w", destZip, err)
	}
	written := false
	defer func() {
		if !written {
			f.Close()
			os.Remove(destZip)
		}
	}()

	zw := zip.NewWriter(f)
	total := len(entries)
	if progress != nil {
		progress(0, total, "")
	}
	for i, e := range entries {
		if err := writeEntry(zw, rootName, e, cfg, &res); err != nil {
			zw.Close()
			return res, err
		}
		if progress != nil {
			progress(i+1, total, e.rel)
		}
	}
	if err := zw.Close(); err != nil {
		return res, fmt.Errorf("compressor: finalise archive %q: %w", destZip, err)
	}
	if err := f.Close(); err != nil {
		return res, fmt.Errorf("compressor: close archive %q: %w", destZip, err)
	}
	written = true

	stat, err := os.Stat(destZip)
	if err != nil {
		return res, fmt.Errorf("compressor: stat archive %q: %w", destZip, err)
	}
	res.ArchiveSize = stat.Size()
	return res, nil
}

// scan collects every object below root in walk order.
func scan(root string) ([]entry, error) {
	var entries []entry
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, statErr := d.Info()
		if statErr != nil {
			return statErr
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return relErr
		}
		entries = append(entries, entry{rel: filepath.ToSlash(rel), abs: p, info: fi})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("compressor: scan %q: %w", root, err)
	}
	return entries, nil
}

func writeEntry(zw *zip.Writer, rootName string, e entry, cfg settings, res *Result) error {
	name := rootName
	if e.rel != "." {
		name = rootName + "/" + e.rel
	}
	mode := e.info.Mode()

	switch {
	case e.info.IsDir():
		return writeBytesEntry(zw, name+"/", e.info, zip.Store, nil)
	case mode&fs.ModeSymlink != 0:
		target, err := os.Readlink(e.abs)
		if err != nil {
			return fmt.Errorf("compressor: read symlink %q: %w", e.abs, err)
		}
		res.Symlinks++
		return writeBytesEntry(zw, name, e.info, zip.Store, []byte(target))
	case mode.IsRegular() && imageExtensions[strings.ToLower(filepath.Ext(e.abs))]:
		return writeImage(zw, name, e.abs, e.info, cfg, res)
	case mode.IsRegular():
		res.FilesCopied++
		return writeFile(zw, name, e.abs)
	default:
		res.SpecialSkipped++
		return nil
	}
}

func writeBytesEntry(zw *zip.Writer, name string, info fs.FileInfo, method uint16, content []byte) error {
	hdr, err := zip.FileInfoHeader(info)
	if err != nil {
		return fmt.Errorf("compressor: header for %q: %w", name, err)
	}
	hdr.Name = name
	hdr.Method = method
	if mt := info.ModTime(); !mt.IsZero() {
		hdr.Modified = mt
	}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return fmt.Errorf("compressor: create entry %q: %w", name, err)
	}
	if len(content) == 0 {
		return nil
	}
	if _, err := w.Write(content); err != nil {
		return fmt.Errorf("compressor: write entry %q: %w", name, err)
	}
	return nil
}

func writeFile(zw *zip.Writer, name, abs string) error {
	src, err := os.Open(abs)
	if err != nil {
		return fmt.Errorf("compressor: open %q: %w", abs, err)
	}
	defer src.Close()

	fi, err := src.Stat()
	if err != nil {
		return fmt.Errorf("compressor: stat %q: %w", abs, err)
	}
	hdr, err := zip.FileInfoHeader(fi)
	if err != nil {
		return fmt.Errorf("compressor: header for %q: %w", abs, err)
	}
	hdr.Name = name
	hdr.Method = zip.Deflate
	if mt := fi.ModTime(); !mt.IsZero() {
		hdr.Modified = mt
	}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return fmt.Errorf("compressor: create entry %q: %w", name, err)
	}
	if _, err := io.Copy(w, src); err != nil {
		return fmt.Errorf("compressor: copy %q: %w", abs, err)
	}
	return nil
}

// writeImage re-encodes a supported image and falls back to the original bytes
// whenever the new encoding is not strictly smaller or fails.
func writeImage(zw *zip.Writer, name, abs string, info fs.FileInfo, cfg settings, res *Result) error {
	orig, err := os.ReadFile(abs)
	if err != nil {
		return fmt.Errorf("compressor: read image %q: %w", abs, err)
	}
	res.ImageBytesBefore += int64(len(orig))

	payload := orig
	var encoded []byte
	var reencoded, valid bool
	if isNinePatchPNG(abs) {
		encoded, reencoded, valid = encodeNinePatchPNG(orig)
	} else {
		encoded, reencoded, valid = encodeImage(orig, strings.ToLower(filepath.Ext(abs)), cfg)
	}
	switch {
	case !valid:
		res.ImagesInvalid++
	case reencoded && len(encoded) < len(orig):
		res.ImagesCompressed++
		payload = encoded
	default:
		res.ImagesKept++
	}
	res.ImageBytesAfter += int64(len(payload))

	return writeBytesEntry(zw, name, info, zip.Store, payload)
}

// encodeImage re-encodes an image with the settings of its format and level.
// reencoded reports whether payload holds a fresh encoding; valid reports
// whether the source decoded at all. Formats whose encoders cannot beat the
// source (or would lose data) are validated and left with their original bytes.
func encodeImage(data []byte, ext string, cfg settings) (payload []byte, reencoded, valid bool) {
	var buf bytes.Buffer
	src := bytes.NewReader(data)

	switch ext {
	case ".jpg", ".jpeg", ".jfif", ".jpe":
		// AutoOrientation bakes the EXIF rotation into the pixels.
		img, err := imaging.Decode(src, imaging.AutoOrientation(true))
		if err != nil {
			return nil, false, false
		}
		if cfg.jpegQuality == 0 {
			// Lossless level: a JPEG re-encode cannot return the same pixels.
			return nil, false, true
		}
		if err := encodeJPEG(&buf, img, cfg.jpegQuality); err != nil {
			return nil, false, false
		}

	case ".png":
		img, err := png.Decode(src)
		if err != nil {
			return nil, false, false
		}
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(&buf, pngTarget(img, cfg)); err != nil {
			return nil, false, false
		}

	case ".webp":
		img, err := webp.Decode(src)
		if err != nil {
			return nil, false, false
		}
		opts := nativewebp.Options{CompressionLevel: nativewebp.BestCompression}
		if err := nativewebp.Encode(&buf, img, &opts); err != nil {
			return nil, false, false
		}

	case ".gif":
		// EncodeAll keeps every frame, delay and palette: still images and
		// animations both survive the round trip.
		g, err := gif.DecodeAll(src)
		if err != nil {
			return nil, false, false
		}
		if err := gif.EncodeAll(&buf, g); err != nil {
			return nil, false, false
		}

	case ".tif", ".tiff":
		if tiffPageCount(data) != 1 {
			// A single-page encoder would drop the remaining pages; validate and
			// keep the original instead.
			if _, err := tiff.Decode(src); err != nil {
				return nil, false, false
			}
			return nil, false, true
		}
		img, err := tiff.Decode(src)
		if err != nil {
			return nil, false, false
		}
		opts := tiff.Options{Compression: tiff.Deflate, Predictor: true}
		if err := tiff.Encode(&buf, img, &opts); err != nil {
			return nil, false, false
		}

	case ".bmp":
		if _, err := bmp.Decode(src); err != nil {
			return nil, false, false
		}
		// BMP keeps pixels uncompressed, so re-encoding cannot shrink the file
		// and the encoder drops alpha; keep the original bytes.
		return nil, false, true

	default:
		return nil, false, false
	}

	return buf.Bytes(), true, true
}

// encodeNinePatchPNG re-encodes a nine-patch PNG losslessly at best
// compression, with no ancillary metadata chunks. It tries an exact palette
// first and then the decoded image itself: a palette round trip can drop
// the RGB of fully or partly transparent pixels, and a candidate is kept
// only when every pixel — border markers included — decodes identical to
// the source. When no candidate verifies, the original bytes are kept.
// Sixteen-bit sources are validated and kept as-is.
func encodeNinePatchPNG(data []byte) (payload []byte, reencoded, valid bool) {
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, false, false
	}
	switch img.(type) {
	case *image.Gray16, *image.RGBA64, *image.NRGBA64:
		return nil, false, true
	}
	candidates := []image.Image{img}
	if paletted, ok := pngPaletted(img); ok {
		candidates = append([]image.Image{paletted}, candidates...)
	}
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	for _, target := range candidates {
		var buf bytes.Buffer
		if err := enc.Encode(&buf, target); err != nil {
			continue
		}
		decoded, err := png.Decode(bytes.NewReader(buf.Bytes()))
		if err == nil && pixelsIdentical(img, decoded) {
			return buf.Bytes(), true, true
		}
	}
	return nil, false, true
}

// pixelsIdentical reports whether two images have the same bounds and the
// same colour at every pixel.
func pixelsIdentical(a, b image.Image) bool {
	if a.Bounds() != b.Bounds() {
		return false
	}
	bounds := a.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			ca := color.NRGBAModel.Convert(a.At(x, y)).(color.NRGBA)
			cb := color.NRGBAModel.Convert(b.At(x, y)).(color.NRGBA)
			if ca != cb {
				return false
			}
		}
	}
	return true
}

// pngTarget picks the smallest representation the level allows: an exact
// palette when the image holds at most 256 colours, an adaptive palette when
// the level allows quantisation, and the decoded image itself otherwise.
func pngTarget(img image.Image, cfg settings) image.Image {
	if _, ok := img.(*image.Paletted); ok {
		return img
	}
	if paletted, ok := pngPaletted(img); ok {
		return paletted
	}
	if !cfg.pngPalette {
		return img
	}
	return quantise(img, cfg.pngDither)
}

// encodeJPEG writes a JPEG with mozjpeg's cjpeg when a binary is available and
// falls back to the standard library encoder otherwise.
func encodeJPEG(buf *bytes.Buffer, img image.Image, quality int) error {
	mozjpegbin.Dest(cjpegDir())
	opts := mozjpegbin.Options{Quality: uint(quality), Optimize: true}
	if err := mozjpegbin.Encode(buf, img, &opts); err == nil {
		return nil
	}
	buf.Reset()
	return jpeg.Encode(buf, img, &jpeg.Options{Quality: quality})
}

// cjpegDir reports the directory that holds a bundled cjpeg binary, or "" when
// the binary has to come from PATH.
func cjpegDir() string {
	if dir := os.Getenv(cjpegEnv); dir != "" {
		return dir
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	dir := filepath.Dir(exe)
	name := "cjpeg"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
		return dir
	}
	return ""
}

// pngPaletted converts img to indexed colour when it holds at most 256 distinct
// colours. A palette stores 8-bit channels, so 16-bit sources are skipped.
func pngPaletted(img image.Image) (*image.Paletted, bool) {
	switch img.(type) {
	case *image.Gray16, *image.RGBA64, *image.NRGBA64:
		return nil, false
	}

	bounds := img.Bounds()
	paletted := image.NewPaletted(bounds, make(color.Palette, 0, 256))
	index := make(map[uint32]uint8, 256)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			key := uint32(c.R)<<24 | uint32(c.G)<<16 | uint32(c.B)<<8 | uint32(c.A)
			i, seen := index[key]
			if !seen {
				if len(paletted.Palette) == 256 {
					return nil, false
				}
				i = uint8(len(paletted.Palette))
				index[key] = i
				paletted.Palette = append(paletted.Palette, c)
			}
			paletted.SetColorIndex(x, y, i)
		}
	}
	return paletted, true
}

// tiffPageCount reports how many IFDs (pages) a TIFF file declares, or 0 when
// the header is malformed or uses a layout this walker does not understand.
func tiffPageCount(data []byte) int {
	if len(data) < 8 {
		return 0
	}
	var order binary.ByteOrder
	switch string(data[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0
	}
	if order.Uint16(data[2:4]) != 42 {
		return 0
	}

	off := int(order.Uint32(data[4:8]))
	pages := 0
	for off != 0 {
		if pages == 256 || off < 0 || off+2 > len(data) {
			return 0
		}
		entries := int(order.Uint16(data[off : off+2]))
		next := off + 2 + entries*12
		if next+4 > len(data) {
			return 0
		}
		pages++
		off = int(order.Uint32(data[next : next+4]))
	}
	return pages
}
