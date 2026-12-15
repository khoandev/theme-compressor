//go:build ignore

// Throwaway fixture generator for the manual GUI smoke test.
package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"

	"github.com/HugoSmits86/nativewebp"
	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
)

func noise(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	state := uint32(7)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			state = state*1664525 + 1013904223
			img.SetRGBA(x, y, color.RGBA{uint8(state >> 24), uint8(state >> 16), uint8(state >> 8), 255})
		}
	}
	return img
}

func gradient(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{uint8(x * 255 / (w - 1)), uint8(y * 255 / (h - 1)), 128, 255})
		}
	}
	return img
}

func frame(shade uint8) *image.Paletted {
	pal := color.Palette{color.RGBA{shade, 0, 0, 255}, color.RGBA{0, 0, 255 - shade, 255}}
	f := image.NewPaletted(image.Rect(0, 0, 32, 32), pal)
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			f.SetColorIndex(x, y, uint8((x/4+y/4)%2))
		}
	}
	return f
}

func write(root, rel string, data []byte) {
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		panic(err)
	}
	fmt.Printf("%-16s %d bytes\n", rel, len(data))
}

func main() {
	if len(os.Args) != 2 {
		panic("usage: mkfixture <dir>")
	}
	root := os.Args[1]
	if err := os.RemoveAll(root); err != nil {
		panic(err)
	}
	var buf bytes.Buffer

	buf.Reset()
	_ = jpeg.Encode(&buf, noise(400, 400), &jpeg.Options{Quality: 100})
	write(root, "photo.jpg", buf.Bytes())

	buf.Reset()
	_ = png.Encode(&buf, gradient(256, 256))
	write(root, "logo.png", buf.Bytes())

	buf.Reset()
	_ = tiff.Encode(&buf, gradient(400, 400), &tiff.Options{Compression: tiff.Uncompressed})
	write(root, "scan.tiff", buf.Bytes())

	buf.Reset()
	_ = gif.EncodeAll(&buf, &gif.GIF{Image: []*image.Paletted{frame(0), frame(200)}, Delay: []int{10, 10}})
	write(root, "anim.gif", buf.Bytes())

	buf.Reset()
	_ = bmp.Encode(&buf, gradient(64, 64))
	write(root, "icon.bmp", buf.Bytes())

	buf.Reset()
	_ = nativewebp.Encode(&buf, gradient(64, 64), &nativewebp.Options{CompressionLevel: nativewebp.BestCompression})
	write(root, "art.webp", buf.Bytes())

	write(root, "notes.txt", []byte("xin chào\n"))
	write(root, "sub/inner.txt", []byte("inner\n"))
	write(root, "broken.jpg", []byte{0xFF, 0xD8, 0x00, 0x01})
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o755); err != nil {
		panic(err)
	}
}
