// Package compressor recompresses JPEG and PNG images inside a folder and
// writes the complete directory tree to a ZIP archive.
package compressor

import (
	"archive/zip"
	"bytes"
	"fmt"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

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

// CompressFolder recompresses the supported images below srcDir and writes the
// whole tree, including empty directories and symlinks, to destZip. The source
// tree is never modified. jpegQuality selects the JPEG encoder quality.
//
// progress is called once with (0,total,"") after scanning, then after every
// processed archive entry with done 1..total and current = path relative to
// srcDir ("." for the root). It may be nil and is called from the caller's
// goroutine.
func CompressFolder(srcDir, destZip string, jpegQuality int, progress func(done, total int, current string)) (Result, error) {
	var res Result
	if jpegQuality < 1 || jpegQuality > 100 {
		return res, fmt.Errorf("compressor: jpeg quality %d out of range 1-100", jpegQuality)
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
	ok := false
	defer func() {
		if !ok {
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
		if err := writeEntry(zw, rootName, e, jpegQuality, &res); err != nil {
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
	ok = true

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

func writeEntry(zw *zip.Writer, rootName string, e entry, jpegQuality int, res *Result) error {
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
	case mode.IsRegular() && isSupportedImage(e.abs):
		return writeImage(zw, name, e.abs, e.info, jpegQuality, res)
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
func writeImage(zw *zip.Writer, name, abs string, info fs.FileInfo, jpegQuality int, res *Result) error {
	orig, err := os.ReadFile(abs)
	if err != nil {
		return fmt.Errorf("compressor: read image %q: %w", abs, err)
	}
	res.ImageBytesBefore += int64(len(orig))

	payload := orig
	encoded, ok := reencode(orig, abs, jpegQuality)
	switch {
	case !ok:
		res.ImagesInvalid++
	case len(encoded) < len(orig):
		res.ImagesCompressed++
		payload = encoded
	default:
		res.ImagesKept++
	}
	res.ImageBytesAfter += int64(len(payload))

	return writeBytesEntry(zw, name, info, zip.Store, payload)
}

// reencode decodes data using the codec implied by the file extension and
// returns the re-encoded bytes. ok is false on any decode or encode failure.
func reencode(data []byte, abs string, jpegQuality int) ([]byte, bool) {
	ext := strings.ToLower(filepath.Ext(abs))
	var buf bytes.Buffer

	switch ext {
	case ".png":
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, false
		}
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(&buf, img); err != nil {
			return nil, false
		}
	default:
		img, err := jpeg.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, false
		}
		if o := readJPEGOrientation(data); o != 1 {
			img = orient(img, o)
		}
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegQuality}); err != nil {
			return nil, false
		}
	}
	return buf.Bytes(), true
}

func isSupportedImage(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".jpg", ".jpeg", ".jfif", ".png":
		return true
	}
	return false
}
