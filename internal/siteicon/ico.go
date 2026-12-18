package siteicon

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
)

const (
	icoHeaderSize = 6
	icoEntrySize  = 16
	maxICOEntries = 64
)

type icoEntry struct {
	width    int
	height   int
	bitCount int
	offset   int
	size     int
	isPNG    bool
}

func decodeICO(raw []byte) (image.Image, error) {
	if len(raw) < icoHeaderSize {
		return nil, errInvalidImage
	}
	reserved := binary.LittleEndian.Uint16(raw[0:2])
	icoType := binary.LittleEndian.Uint16(raw[2:4])
	count := int(binary.LittleEndian.Uint16(raw[4:6]))
	if reserved != 0 || icoType != 1 || count < 1 || count > maxICOEntries {
		return nil, errInvalidImage
	}
	dirEnd := icoHeaderSize + count*icoEntrySize
	if dirEnd > len(raw) {
		return nil, errInvalidImage
	}

	entries := make([]icoEntry, 0, count)
	for i := range count {
		base := icoHeaderSize + i*icoEntrySize
		w := int(raw[base])
		if w == 0 {
			w = 256
		}
		h := int(raw[base+1])
		if h == 0 {
			h = 256
		}
		bitCount := int(binary.LittleEndian.Uint16(raw[base+6 : base+8]))
		size := uint64(binary.LittleEndian.Uint32(raw[base+8 : base+12]))
		offset := uint64(binary.LittleEndian.Uint32(raw[base+12 : base+16]))
		if size == 0 || offset < uint64(dirEnd) || offset > uint64(len(raw)) || size > uint64(len(raw))-offset {
			return nil, errInvalidImage
		}
		frame := raw[offset : offset+size]
		entries = append(entries, icoEntry{
			width:    w,
			height:   h,
			bitCount: bitCount,
			offset:   int(offset),
			size:     int(size),
			isPNG:    bytes.HasPrefix(frame, pngSignature),
		})
	}

	best := entries[0]
	for _, candidate := range entries[1:] {
		if betterICOEntry(candidate, best) {
			best = candidate
		}
	}

	frame := raw[best.offset : best.offset+best.size]
	if best.isPNG {
		return decodePNG(frame)
	}
	return decodeICODIB(frame)
}

func betterICOEntry(a, b icoEntry) bool {
	aMax := max(a.width, a.height)
	bMax := max(b.width, b.height)
	aMeets := aMax >= maxOutputDimension
	bMeets := bMax >= maxOutputDimension
	if aMeets != bMeets {
		return aMeets
	}
	if aMeets {
		if aMax != bMax {
			return aMax < bMax
		}
	} else {
		if aMax != bMax {
			return aMax > bMax
		}
	}
	if a.bitCount != b.bitCount {
		return a.bitCount > b.bitCount
	}
	return a.isPNG && !b.isPNG
}

func decodePNG(raw []byte) (image.Image, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, errInvalidImage
	}
	if err := checkDimensions(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, errInvalidImage
	}
	return img, nil
}

func decodeICODIB(frame []byte) (image.Image, error) {
	if len(frame) < 40 {
		return nil, errInvalidImage
	}
	headerSizeRaw := binary.LittleEndian.Uint32(frame[0:4])
	if headerSizeRaw < 40 || uint64(headerSizeRaw) > uint64(len(frame)) {
		return nil, errInvalidImage
	}
	headerSize := int(headerSizeRaw)
	width := int(int32(binary.LittleEndian.Uint32(frame[4:8])))
	rawHeight := int(int32(binary.LittleEndian.Uint32(frame[8:12])))
	planes := binary.LittleEndian.Uint16(frame[12:14])
	bpp := int(binary.LittleEndian.Uint16(frame[14:16]))
	compression := binary.LittleEndian.Uint32(frame[16:20])
	clrUsedRaw := binary.LittleEndian.Uint32(frame[32:36])

	if rawHeight <= 0 || rawHeight%2 != 0 {
		return nil, errInvalidImage
	}
	height := rawHeight / 2
	if err := checkDimensions(width, height); err != nil {
		return nil, err
	}
	if planes != 1 || compression != 0 {
		return nil, errInvalidImage
	}
	switch bpp {
	case 1, 4, 8, 24, 32:
	default:
		return nil, errInvalidImage
	}

	var paletteCount int
	if bpp <= 8 {
		if clrUsedRaw == 0 {
			paletteCount = 1 << bpp
		} else if clrUsedRaw > 256 {
			return nil, errInvalidImage
		} else {
			paletteCount = int(clrUsedRaw)
		}
	} else {
		if clrUsedRaw > 256 {
			return nil, errInvalidImage
		}
		paletteCount = int(clrUsedRaw)
	}

	xorOffset := headerSize + paletteCount*4
	if xorOffset > len(frame) {
		return nil, errInvalidImage
	}
	xorRowStride := ((width*bpp + 31) / 32) * 4
	xorSize := xorRowStride * height
	andOffset := xorOffset + xorSize
	if andOffset > len(frame) {
		return nil, errInvalidImage
	}
	andRowStride := ((width + 31) / 32) * 4
	andSize := andRowStride * height

	hasANDMask := false
	switch {
	case andOffset+andSize <= len(frame):
		hasANDMask = true
	case bpp == 32 && andOffset == len(frame):
		hasANDMask = false
	default:
		return nil, errInvalidImage
	}

	hasAlpha := false
	if bpp == 32 {
		for row := range height {
			rowBase := xorOffset + row*xorRowStride
			for x := range width {
				if frame[rowBase+x*4+3] != 0 {
					hasAlpha = true
					break
				}
			}
			if hasAlpha {
				break
			}
		}
	}

	andTransparent := func(row, x int) bool {
		if !hasANDMask {
			return false
		}
		maskByte := frame[andOffset+row*andRowStride+x/8]
		return (maskByte>>uint(7-(x%8)))&1 == 1
	}

	dst := image.NewNRGBA(image.Rect(0, 0, width, height))
	for row := range height {
		y := height - 1 - row
		rowBase := xorOffset + row*xorRowStride
		for x := range width {
			var c color.NRGBA
			switch bpp {
			case 32:
				p := rowBase + x*4
				a := frame[p+3]
				if !hasAlpha {
					a = 255
					if andTransparent(row, x) {
						a = 0
					}
				}
				c = color.NRGBA{R: frame[p+2], G: frame[p+1], B: frame[p], A: a}
			case 24:
				p := rowBase + x*3
				a := uint8(255)
				if andTransparent(row, x) {
					a = 0
				}
				c = color.NRGBA{R: frame[p+2], G: frame[p+1], B: frame[p], A: a}
			case 8:
				idx := int(frame[rowBase+x])
				if idx >= paletteCount {
					return nil, errInvalidImage
				}
				p := headerSize + idx*4
				a := uint8(255)
				if andTransparent(row, x) {
					a = 0
				}
				c = color.NRGBA{R: frame[p+2], G: frame[p+1], B: frame[p], A: a}
			case 4:
				val := frame[rowBase+x/2]
				var idx int
				if x%2 == 0 {
					idx = int(val >> 4)
				} else {
					idx = int(val & 0x0f)
				}
				if idx >= paletteCount {
					return nil, errInvalidImage
				}
				p := headerSize + idx*4
				a := uint8(255)
				if andTransparent(row, x) {
					a = 0
				}
				c = color.NRGBA{R: frame[p+2], G: frame[p+1], B: frame[p], A: a}
			case 1:
				val := frame[rowBase+x/8]
				idx := int((val >> uint(7-(x%8))) & 1)
				if idx >= paletteCount {
					return nil, errInvalidImage
				}
				p := headerSize + idx*4
				a := uint8(255)
				if andTransparent(row, x) {
					a = 0
				}
				c = color.NRGBA{R: frame[p+2], G: frame[p+1], B: frame[p], A: a}
			}
			dst.SetNRGBA(x, y, c)
		}
	}

	return dst, nil
}
