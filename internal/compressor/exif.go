package compressor

import (
	"encoding/binary"
	"image"
)

// readJPEGOrientation reports the EXIF orientation tag of a JPEG image. It
// returns 1 (no transform needed) for missing, unsupported, or malformed data
// and never panics.
func readJPEGOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1
	}

	i := 2
	for i+1 < len(data) {
		if data[i] != 0xFF {
			return 1
		}
		for i < len(data) && data[i] == 0xFF {
			i++
		}
		if i >= len(data) {
			return 1
		}
		marker := data[i]
		i++
		switch {
		case marker == 0xD8 || marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7):
			continue
		case marker == 0xD9 || marker == 0xDA:
			// End of image or start of scan: no EXIF found before pixel data.
			return 1
		}
		if i+2 > len(data) {
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(data[i : i+2]))
		if segLen < 2 || i+segLen > len(data) {
			return 1
		}
		seg := data[i+2 : i+segLen]
		if marker == 0xE1 && len(seg) >= 6 && string(seg[:6]) == "Exif\x00\x00" {
			return parseTIFFOrientation(seg[6:])
		}
		i += segLen
	}
	return 1
}

// parseTIFFOrientation reads IFD0 of an EXIF TIFF block and returns tag 0x0112.
// It returns 1 when the tag is absent or the block is malformed.
func parseTIFFOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 1
	}
	if bo.Uint16(tiff[2:4]) != 42 {
		return 1
	}
	off := int(bo.Uint32(tiff[4:8]))
	if off < 0 || off+2 > len(tiff) {
		return 1
	}
	count := int(bo.Uint16(tiff[off : off+2]))
	base := off + 2
	for k := range count {
		p := base + k*12
		if p+12 > len(tiff) {
			return 1
		}
		if bo.Uint16(tiff[p:p+2]) != 0x0112 {
			continue
		}
		typ := bo.Uint16(tiff[p+2 : p+4])
		n := bo.Uint32(tiff[p+4 : p+8])
		if typ != 3 || n < 1 {
			return 1
		}
		v := int(bo.Uint16(tiff[p+8 : p+10]))
		if v < 1 || v > 8 {
			return 1
		}
		return v
	}
	return 1
}

// orient applies the EXIF orientation transform so the result displays the way
// the camera intended. Orientations 5-8 swap the dimensions.
func orient(src image.Image, o int) image.Image {
	if o <= 1 || o > 8 {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}

	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := range dh {
		for x := range dw {
			var sx, sy int
			switch o {
			case 2:
				sx, sy = w-1-x, y
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sx, sy = x, h-1-y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			dst.Set(x, y, src.At(b.Min.X+sx, b.Min.Y+sy))
		}
	}
	return dst
}
