package compressor

import (
	"image"
	"image/color"
	"image/draw"
	"sort"
)

// quantBits is the histogram resolution per channel: 5 bits give 32 levels,
// which bounds the bucket map while keeping palette colours accurate.
const quantBits = 5

const quantShift = 8 - quantBits

// quantMaxColours is the palette size of an adaptive quantisation.
const quantMaxColours = 256

// bucket is one histogram cell: a 5-bit RGBA key plus the weighted sums of the
// exact pixels behind it.
type bucket struct {
	key        uint32
	count      uint64
	r, g, b, a uint64
}

// box is one median-cut cell: a contiguous bucket range and the channel ranges
// it spans.
type box struct {
	from, to int
	rng      [4][2]uint8
	priority uint64
}

// quantise builds an adaptive 256-colour palette with a median cut and maps the
// image onto it, dithering when dither is set to hide the banding.
func quantise(img image.Image, dither bool) image.Image {
	buckets := histogram(img)
	if len(buckets) == 0 {
		return img
	}
	dst := image.NewPaletted(img.Bounds(), medianCut(buckets))
	if dither {
		draw.FloydSteinberg.Draw(dst, dst.Bounds(), img, img.Bounds().Min)
	} else {
		draw.Draw(dst, dst.Bounds(), img, img.Bounds().Min, draw.Src)
	}
	return dst
}

// histogram counts the image colours in 5-bit buckets, sorted by key so the
// palette never depends on map iteration order.
func histogram(img image.Image) []bucket {
	acc := make(map[uint32]*bucket, 1024)
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			key := uint32(c.R>>quantShift)<<15 | uint32(c.G>>quantShift)<<10 |
				uint32(c.B>>quantShift)<<5 | uint32(c.A>>quantShift)
			entry := acc[key]
			if entry == nil {
				entry = &bucket{key: key}
				acc[key] = entry
			}
			entry.count++
			entry.r += uint64(c.R)
			entry.g += uint64(c.G)
			entry.b += uint64(c.B)
			entry.a += uint64(c.A)
		}
	}
	out := make([]bucket, 0, len(acc))
	for _, entry := range acc {
		out = append(out, *entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key < out[j].key })
	return out
}

// medianCut splits the cell with the largest weighted extent along its widest
// channel axis at the weighted median until the palette is full.
func medianCut(buckets []bucket) color.Palette {
	boxes := []box{newBox(buckets, 0, len(buckets))}
	for len(boxes) < quantMaxColours {
		target := -1
		for i := range boxes {
			if boxes[i].to-boxes[i].from < 2 || boxes[i].priority == 0 {
				continue
			}
			if target < 0 || boxes[i].priority > boxes[target].priority {
				target = i
			}
		}
		if target < 0 {
			break
		}

		cell := boxes[target]
		axis := longestAxis(cell.rng)
		sort.SliceStable(buckets[cell.from:cell.to], func(i, j int) bool {
			return bucketChannel(buckets[cell.from+i], axis) < bucketChannel(buckets[cell.from+j], axis)
		})

		var total uint64
		for i := cell.from; i < cell.to; i++ {
			total += buckets[i].count
		}
		var seen uint64
		split := cell.from + (cell.to-cell.from)/2
		for i := cell.from; i < cell.to-1; i++ {
			seen += buckets[i].count
			if seen*2 >= total {
				split = i + 1
				break
			}
		}
		boxes[target] = newBox(buckets, cell.from, split)
		boxes = append(boxes, newBox(buckets, split, cell.to))
	}

	palette := make(color.Palette, 0, len(boxes))
	for _, cell := range boxes {
		palette = append(palette, boxColor(buckets, cell))
	}
	return palette
}

// newBox measures one bucket range.
func newBox(buckets []bucket, from, to int) box {
	cell := box{from: from, to: to}
	for axis := range cell.rng {
		cell.rng[axis] = [2]uint8{255, 0}
	}
	var total, extent uint64
	for i := from; i < to; i++ {
		entry := buckets[i]
		total += entry.count
		for axis := range cell.rng {
			v := bucketChannel(entry, axis)
			if v < cell.rng[axis][0] {
				cell.rng[axis][0] = v
			}
			if v > cell.rng[axis][1] {
				cell.rng[axis][1] = v
			}
		}
	}
	for axis := range cell.rng {
		if width := uint64(cell.rng[axis][1]) - uint64(cell.rng[axis][0]); width > extent {
			extent = width
		}
	}
	cell.priority = total * extent
	return cell
}

// boxColor averages the pixels of one cell into a palette colour.
func boxColor(buckets []bucket, cell box) color.NRGBA {
	var count, r, g, b, a uint64
	for i := cell.from; i < cell.to; i++ {
		entry := buckets[i]
		count += entry.count
		r += entry.r
		g += entry.g
		b += entry.b
		a += entry.a
	}
	if count == 0 {
		return color.NRGBA{A: 255}
	}
	return color.NRGBA{
		R: uint8(r / count),
		G: uint8(g / count),
		B: uint8(b / count),
		A: uint8(a / count),
	}
}

// bucketChannel reports the average of one channel of a histogram cell. The
// axes are red, green, blue and alpha.
func bucketChannel(entry bucket, axis int) uint8 {
	switch axis {
	case 0:
		return uint8(entry.r / entry.count)
	case 1:
		return uint8(entry.g / entry.count)
	case 2:
		return uint8(entry.b / entry.count)
	default:
		return uint8(entry.a / entry.count)
	}
}

// longestAxis reports the channel axis with the widest range.
func longestAxis(rng [4][2]uint8) int {
	axis, extent := 0, 0
	for i := range rng {
		if width := int(rng[i][1]) - int(rng[i][0]); width > extent {
			axis, extent = i, width
		}
	}
	return axis
}
