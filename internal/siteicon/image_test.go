package siteicon

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"testing"
)

func TestNormalizeSupportedFormats(t *testing.T) {
	t.Run("PNG small preserved without upscaling and metadata stripped", func(t *testing.T) {
		raw := makePNGWithTextChunk(t, 16, 16, color.NRGBA{R: 10, G: 120, B: 220, A: 255}, "SecretComment", "TOPSECRET")
		out, err := Normalize(raw)
		if err != nil {
			t.Fatalf("Normalize PNG failed: %v", err)
		}
		if bytes.Contains(out, []byte("TOPSECRET")) || bytes.Contains(out, []byte("SecretComment")) {
			t.Fatal("normalized PNG retained text metadata")
		}
		img := mustDecodePNG(t, out)
		if img.Bounds().Dx() != 16 || img.Bounds().Dy() != 16 {
			t.Fatalf("got %dx%d, want 16x16", img.Bounds().Dx(), img.Bounds().Dy())
		}
	})

	t.Run("PNG wide proportionally scaled to 64x32", func(t *testing.T) {
		raw := makePNG(t, 512, 256, color.NRGBA{R: 200, G: 50, B: 40, A: 255})
		out, err := Normalize(raw)
		if err != nil {
			t.Fatalf("Normalize wide PNG failed: %v", err)
		}
		img := mustDecodePNG(t, out)
		if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 32 {
			t.Fatalf("got %dx%d, want 64x32", img.Bounds().Dx(), img.Bounds().Dy())
		}
	})

	t.Run("PNG tall proportionally scaled to 32x64", func(t *testing.T) {
		raw := makePNG(t, 256, 512, color.NRGBA{R: 40, G: 200, B: 80, A: 255})
		out, err := Normalize(raw)
		if err != nil {
			t.Fatalf("Normalize tall PNG failed: %v", err)
		}
		img := mustDecodePNG(t, out)
		if img.Bounds().Dx() != 32 || img.Bounds().Dy() != 64 {
			t.Fatalf("got %dx%d, want 32x64", img.Bounds().Dx(), img.Bounds().Dy())
		}
	})

	t.Run("PNG at 1024x1024 boundary accepted and scaled to 64x64", func(t *testing.T) {
		raw := makePNG(t, 1024, 1024, color.NRGBA{R: 30, G: 60, B: 90, A: 255})
		out, err := Normalize(raw)
		if err != nil {
			t.Fatalf("Normalize 1024x1024 PNG failed: %v", err)
		}
		img := mustDecodePNG(t, out)
		if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 64 {
			t.Fatalf("got %dx%d, want 64x64", img.Bounds().Dx(), img.Bounds().Dy())
		}
	})

	t.Run("JPEG scaled and re-encoded as PNG", func(t *testing.T) {
		raw := makeJPEG(t, 128, 96, color.RGBA{R: 220, G: 100, B: 30, A: 255})
		out, err := Normalize(raw)
		if err != nil {
			t.Fatalf("Normalize JPEG failed: %v", err)
		}
		img := mustDecodePNG(t, out)
		if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 48 {
			t.Fatalf("got %dx%d, want 64x48", img.Bounds().Dx(), img.Bounds().Dy())
		}
	})

	t.Run("animated GIF uses only first frame", func(t *testing.T) {
		raw := makeAnimatedGIF(t, 128, 128)
		out, err := Normalize(raw)
		if err != nil {
			t.Fatalf("Normalize GIF failed: %v", err)
		}
		img := mustDecodePNG(t, out)
		if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 64 {
			t.Fatalf("got %dx%d, want 64x64", img.Bounds().Dx(), img.Bounds().Dy())
		}
		r, g, b, _ := img.At(32, 32).RGBA()
		if r < 0xc000 || b > 0x4000 || g > 0x4000 {
			t.Fatalf("expected red first frame, got RGBA=(%d,%d,%d)", r>>8, g>>8, b>>8)
		}
	})

	t.Run("WebP VP8L decoded and scaled to PNG", func(t *testing.T) {
		raw := makeSolidWebP(128, 64, color.NRGBA{R: 15, G: 180, B: 90, A: 255})
		out, err := Normalize(raw)
		if err != nil {
			t.Fatalf("Normalize WebP failed: %v", err)
		}
		img := mustDecodePNG(t, out)
		if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 32 {
			t.Fatalf("got %dx%d, want 64x32", img.Bounds().Dx(), img.Bounds().Dy())
		}
		c := color.NRGBAModel.Convert(img.At(10, 10)).(color.NRGBA)
		if c.R != 15 || c.G != 180 || c.B != 90 || c.A != 255 {
			t.Fatalf("unexpected WebP pixel: %+v", c)
		}
	})

	t.Run("ICO with embedded PNG frame", func(t *testing.T) {
		pngFrame := makePNG(t, 256, 256, color.NRGBA{R: 90, G: 40, B: 210, A: 200})
		raw := buildICO([]icoTestFrame{{w: 0, h: 0, bpp: 32, data: pngFrame}})
		out, err := Normalize(raw)
		if err != nil {
			t.Fatalf("Normalize PNG-ICO failed: %v", err)
		}
		img := mustDecodePNG(t, out)
		if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 64 {
			t.Fatalf("got %dx%d, want 64x64", img.Bounds().Dx(), img.Bounds().Dy())
		}
	})

	t.Run("ICO with 32-bit BGRA DIB frame preserves alpha", func(t *testing.T) {
		dib := makeDIB32(32, 32, true, true)
		raw := buildICO([]icoTestFrame{{w: 32, h: 32, bpp: 32, data: dib}})
		out, err := Normalize(raw)
		if err != nil {
			t.Fatalf("Normalize 32-bit DIB ICO failed: %v", err)
		}
		img := mustDecodePNG(t, out)
		if img.Bounds().Dx() != 32 || img.Bounds().Dy() != 32 {
			t.Fatalf("got %dx%d, want 32x32", img.Bounds().Dx(), img.Bounds().Dy())
		}
		topLeft := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA)
		if topLeft.A != 0 {
			t.Fatalf("expected transparent pixel (0,0), got %+v", topLeft)
		}
		opaque := color.NRGBAModel.Convert(img.At(1, 0)).(color.NRGBA)
		if opaque.R != 200 || opaque.G != 100 || opaque.B != 50 || opaque.A != 255 {
			t.Fatalf("unexpected opaque pixel (1,0): %+v", opaque)
		}
	})

	t.Run("ICO with 32-bit DIB without alpha uses AND mask", func(t *testing.T) {
		dib := makeDIB32(16, 16, false, true)
		raw := buildICO([]icoTestFrame{{w: 16, h: 16, bpp: 32, data: dib}})
		out, err := Normalize(raw)
		if err != nil {
			t.Fatalf("Normalize 32-bit legacy DIB ICO failed: %v", err)
		}
		img := mustDecodePNG(t, out)
		if c := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA); c.A != 0 {
			t.Fatalf("expected AND-masked transparent pixel at (0,0), got %+v", c)
		}
		if c := color.NRGBAModel.Convert(img.At(1, 0)).(color.NRGBA); c.A != 255 {
			t.Fatalf("expected opaque pixel at (1,0), got %+v", c)
		}
	})

	t.Run("ICO with 32-bit DIB without AND mask accepted", func(t *testing.T) {
		dib := makeDIB32(16, 16, true, false)
		raw := buildICO([]icoTestFrame{{w: 16, h: 16, bpp: 32, data: dib}})
		out, err := Normalize(raw)
		if err != nil {
			t.Fatalf("Normalize 32-bit DIB without AND mask failed: %v", err)
		}
		img := mustDecodePNG(t, out)
		if img.Bounds().Dx() != 16 || img.Bounds().Dy() != 16 {
			t.Fatalf("got %dx%d, want 16x16", img.Bounds().Dx(), img.Bounds().Dy())
		}
	})

	t.Run("ICO with 24-bit, 8-bit, 4-bit, and 1-bit DIB frames", func(t *testing.T) {
		for _, bpp := range []int{24, 8, 4, 1} {
			dib := makeDIBIndexedOr24(16, 16, bpp)
			raw := buildICO([]icoTestFrame{{w: 16, h: 16, bpp: bpp, data: dib}})
			out, err := Normalize(raw)
			if err != nil {
				t.Fatalf("Normalize %d-bit DIB ICO failed: %v", bpp, err)
			}
			img := mustDecodePNG(t, out)
			if img.Bounds().Dx() != 16 || img.Bounds().Dy() != 16 {
				t.Fatalf("%d-bit: got %dx%d, want 16x16", bpp, img.Bounds().Dx(), img.Bounds().Dy())
			}
			if c := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA); c.A != 0 {
				t.Fatalf("%d-bit: expected AND-masked transparent pixel at (0,0), got %+v", bpp, c)
			}
			if c := color.NRGBAModel.Convert(img.At(1, 0)).(color.NRGBA); c.A != 255 {
				t.Fatalf("%d-bit: expected opaque pixel at (1,0), got %+v", bpp, c)
			}
		}
	})

	t.Run("multi-frame ICO selects best 64px frame", func(t *testing.T) {
		f16 := makeDIB32(16, 16, true, true)
		f64 := makePNG(t, 64, 64, color.NRGBA{R: 11, G: 222, B: 33, A: 255})
		f256 := makePNG(t, 256, 256, color.NRGBA{R: 250, G: 0, B: 0, A: 255})
		raw := buildICO([]icoTestFrame{
			{w: 16, h: 16, bpp: 32, data: f16},
			{w: 0, h: 0, bpp: 32, data: f256},
			{w: 64, h: 64, bpp: 32, data: f64},
		})
		out, err := Normalize(raw)
		if err != nil {
			t.Fatalf("Normalize multi-frame ICO failed: %v", err)
		}
		img := mustDecodePNG(t, out)
		c := color.NRGBAModel.Convert(img.At(32, 32)).(color.NRGBA)
		if c.R != 11 || c.G != 222 || c.B != 33 {
			t.Fatalf("expected 64x64 green frame to be selected, got %+v", c)
		}
	})

	t.Run("high-entropy 64x64 output stays within 32 KiB limit", func(t *testing.T) {
		img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
		rng := rand.New(rand.NewPCG(1, 2))
		for i := range img.Pix {
			img.Pix[i] = byte(rng.Uint32())
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		out, err := Normalize(buf.Bytes())
		if err != nil {
			t.Fatalf("Normalize noisy 64x64 PNG failed: %v", err)
		}
		if len(out) > maxOutputBytes {
			t.Fatalf("output size %d exceeds %d", len(out), maxOutputBytes)
		}
	})
}

func TestNormalizeRejectsInvalidForgedAndOversized(t *testing.T) {
	pngOversize := makePNG(t, 1025, 16, color.NRGBA{R: 1, G: 2, B: 3, A: 255})
	forgedHugePNG := forgePNGHeader(5000, 5000)
	webpOversize := makeSolidWebP(1025, 16, color.NRGBA{R: 1, G: 2, B: 3, A: 255})
	validPNG := makePNG(t, 32, 32, color.NRGBA{R: 10, G: 20, B: 30, A: 255})

	// Out-of-bounds ICO frame offset.
	oobICO := buildICO([]icoTestFrame{{w: 16, h: 16, bpp: 32, data: makeDIB32(16, 16, true, true)}})
	binary.LittleEndian.PutUint32(oobICO[6+12:6+16], 999999)

	// Overlapping header ICO offset.
	overlapICO := buildICO([]icoTestFrame{{w: 16, h: 16, bpp: 32, data: makeDIB32(16, 16, true, true)}})
	binary.LittleEndian.PutUint32(overlapICO[6+12:6+16], 4)

	// ICO with >64 entries.
	tooManyEntriesICO := make([]byte, 6+65*16)
	binary.LittleEndian.PutUint16(tooManyEntriesICO[2:4], 1)
	binary.LittleEndian.PutUint16(tooManyEntriesICO[4:6], 65)

	// ICO with corrupt odd DIB height.
	oddHeightDIB := makeDIB32(16, 16, true, true)
	binary.LittleEndian.PutUint32(oddHeightDIB[8:12], 31)
	oddHeightICO := buildICO([]icoTestFrame{{w: 16, h: 16, bpp: 32, data: oddHeightDIB}})

	// ICO with DIB compression != 0.
	compDIB := makeDIB32(16, 16, true, true)
	binary.LittleEndian.PutUint32(compDIB[16:20], 1)
	compICO := buildICO([]icoTestFrame{{w: 16, h: 16, bpp: 32, data: compDIB}})

	// ICO with huge DIB width > 1024.
	hugeDIB := makeDIB32(16, 16, true, true)
	binary.LittleEndian.PutUint32(hugeDIB[4:8], 2048)
	hugeDIBICO := buildICO([]icoTestFrame{{w: 16, h: 16, bpp: 32, data: hugeDIB}})

	// ICO with truncated AND mask.
	truncDIB := makeDIBIndexedOr24(16, 16, 24)
	truncDIB = truncDIB[:len(truncDIB)-8]
	truncANDICO := buildICO([]icoTestFrame{{w: 16, h: 16, bpp: 24, data: truncDIB}})

	// Cursor (.cur) header instead of .ico.
	curBytes := buildICO([]icoTestFrame{{w: 16, h: 16, bpp: 32, data: makeDIB32(16, 16, true, true)}})
	binary.LittleEndian.PutUint16(curBytes[2:4], 2)

	tests := []struct {
		name string
		raw  []byte
	}{
		{name: "empty", raw: nil},
		{name: "over 512 KiB", raw: append(append([]byte{}, validPNG...), make([]byte, maxInputBytes+1-len(validPNG))...)},
		{name: "HTML document", raw: []byte("<!DOCTYPE html><html><body>login</body></html>")},
		{name: "SVG vector image", raw: []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)},
		{name: "JavaScript payload", raw: []byte("window.location='https://evil.example/'")},
		{name: "PE executable", raw: []byte("MZ\x90\x00\x03\x00\x00\x00executable")},
		{name: "ELF binary", raw: []byte("\x7fELF\x02\x01\x01\x00")},
		{name: "raw BMP outside ICO", raw: []byte("BM\x36\x00\x00\x00\x00\x00\x00\x00\x36\x00\x00\x00")},
		{name: "CUR cursor rejected", raw: curBytes},
		{name: "truncated PNG", raw: validPNG[:len(validPNG)/2]},
		{name: "corrupt JPEG", raw: append([]byte{0xff, 0xd8, 0xff, 0xe0}, []byte("not a jpeg")...)},
		{name: "corrupt GIF", raw: []byte("GIF89a\x10\x00\x10\x00corrupt")},
		{name: "corrupt WebP", raw: []byte("RIFF\x10\x00\x00\x00WEBPVP8L\x04\x00\x00\x00bad!")},
		{name: "PNG over 1024px", raw: pngOversize},
		{name: "forged 5000x5000 PNG header", raw: forgedHugePNG},
		{name: "WebP over 1024px", raw: webpOversize},
		{name: "ICO out-of-bounds frame", raw: oobICO},
		{name: "ICO overlapping header", raw: overlapICO},
		{name: "ICO too many entries", raw: tooManyEntriesICO},
		{name: "ICO odd DIB height", raw: oddHeightICO},
		{name: "ICO compressed DIB", raw: compICO},
		{name: "ICO DIB width over 1024", raw: hugeDIBICO},
		{name: "ICO truncated AND mask", raw: truncANDICO},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, err := Normalize(tc.raw)
			if err == nil {
				t.Fatalf("expected error, got %d bytes", len(out))
			}
			if len(out) != 0 {
				t.Fatalf("expected empty output on error, got %d bytes", len(out))
			}
		})
	}
}

func mustDecodePNG(t *testing.T, raw []byte) image.Image {
	t.Helper()
	if !bytes.HasPrefix(raw, pngSignature) {
		t.Fatal("output does not have PNG signature")
	}
	if len(raw) > maxOutputBytes {
		t.Fatalf("output size %d exceeds %d", len(raw), maxOutputBytes)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("output is not valid PNG: %v", err)
	}
	return img
}

func makePNG(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makePNGWithTextChunk(t *testing.T, w, h int, c color.NRGBA, key, val string) []byte {
	t.Helper()
	base := makePNG(t, w, h, c)
	// Insert a valid tEXt chunk right before IEND (last 12 bytes).
	payload := append(append([]byte(key), 0), []byte(val)...)
	var chunk bytes.Buffer
	_ = binary.Write(&chunk, binary.BigEndian, uint32(len(payload)))
	chunk.WriteString("tEXt")
	chunk.Write(payload)
	crc := crc32.ChecksumIEEE(append([]byte("tEXt"), payload...))
	_ = binary.Write(&chunk, binary.BigEndian, crc)

	iendStart := len(base) - 12
	var out bytes.Buffer
	out.Write(base[:iendStart])
	out.Write(chunk.Bytes())
	out.Write(base[iendStart:])
	return out.Bytes()
}

func forgePNGHeader(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.Write(pngSignature)
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 6 // RGBA
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(ihdr)))
	buf.WriteString("IHDR")
	buf.Write(ihdr)
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(append([]byte("IHDR"), ihdr...)))
	return buf.Bytes()
}

func makeJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeAnimatedGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	pal := color.Palette{
		color.RGBA{R: 255, G: 0, B: 0, A: 255},
		color.RGBA{R: 0, G: 0, B: 255, A: 255},
	}
	frame0 := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	frame1 := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	for i := range frame1.Pix {
		frame1.Pix[i] = 1
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &gif.GIF{
		Image: []*image.Paletted{frame0, frame1},
		Delay: []int{10, 10},
	}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type bitWriter struct {
	buf   []byte
	acc   uint64
	nbits uint
}

func (bw *bitWriter) write(val uint32, n uint) {
	bw.acc |= uint64(val) << bw.nbits
	bw.nbits += n
	for bw.nbits >= 8 {
		bw.buf = append(bw.buf, byte(bw.acc))
		bw.acc >>= 8
		bw.nbits -= 8
	}
}

func (bw *bitWriter) bytes() []byte {
	if bw.nbits > 0 {
		bw.buf = append(bw.buf, byte(bw.acc))
		bw.acc = 0
		bw.nbits = 0
	}
	return bw.buf
}

// makeSolidWebP encodes a minimal spec-compliant lossless VP8L WebP image.
func makeSolidWebP(w, h int, c color.NRGBA) []byte {
	var bw bitWriter
	bw.write(0x2f, 8)
	bw.write(uint32(w-1), 14)
	bw.write(uint32(h-1), 14)
	bw.write(1, 1) // alpha_is_used
	bw.write(0, 3) // version
	bw.write(0, 1) // no transforms
	bw.write(0, 1) // no color cache
	bw.write(0, 1) // no meta huffman

	// 5 single-symbol simple Huffman trees: Green, Red, Blue, Alpha, Distance.
	for _, sym := range []uint32{uint32(c.G), uint32(c.R), uint32(c.B), uint32(c.A), 0} {
		bw.write(1, 1)   // simple code length code
		bw.write(0, 1)   // 1 symbol (num_symbols - 1)
		bw.write(1, 1)   // 8-bit first symbol
		bw.write(sym, 8) // symbol value
	}
	vp8l := bw.bytes()

	chunkSize := uint32(len(vp8l))
	padded := vp8l
	if len(padded)%2 == 1 {
		padded = append(padded, 0)
	}
	riffSize := uint32(4 + 8 + len(padded))

	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, riffSize)
	out.WriteString("WEBP")
	out.WriteString("VP8L")
	_ = binary.Write(&out, binary.LittleEndian, chunkSize)
	out.Write(padded)
	return out.Bytes()
}

type icoTestFrame struct {
	w, h, bpp int
	data      []byte
}

func buildICO(frames []icoTestFrame) []byte {
	var out bytes.Buffer
	_ = binary.Write(&out, binary.LittleEndian, uint16(0))
	_ = binary.Write(&out, binary.LittleEndian, uint16(1))
	_ = binary.Write(&out, binary.LittleEndian, uint16(len(frames)))

	offset := uint32(6 + len(frames)*16)
	for _, f := range frames {
		out.WriteByte(byte(f.w))
		out.WriteByte(byte(f.h))
		out.WriteByte(0)
		out.WriteByte(0)
		_ = binary.Write(&out, binary.LittleEndian, uint16(1))
		_ = binary.Write(&out, binary.LittleEndian, uint16(f.bpp))
		_ = binary.Write(&out, binary.LittleEndian, uint32(len(f.data)))
		_ = binary.Write(&out, binary.LittleEndian, offset)
		offset += uint32(len(f.data))
	}
	for _, f := range frames {
		out.Write(f.data)
	}
	return out.Bytes()
}

func makeDIB32(w, h int, useAlpha, includeAND bool) []byte {
	xorRowStride := w * 4
	andRowStride := ((w + 31) / 32) * 4
	total := 40 + xorRowStride*h
	if includeAND {
		total += andRowStride * h
	}
	buf := make([]byte, total)
	binary.LittleEndian.PutUint32(buf[0:4], 40)
	binary.LittleEndian.PutUint32(buf[4:8], uint32(w))
	binary.LittleEndian.PutUint32(buf[8:12], uint32(h*2))
	binary.LittleEndian.PutUint16(buf[12:14], 1)
	binary.LittleEndian.PutUint16(buf[14:16], 32)

	for row := range h {
		y := h - 1 - row
		for x := range w {
			p := 40 + row*xorRowStride + x*4
			buf[p] = 50    // B
			buf[p+1] = 100 // G
			buf[p+2] = 200 // R
			if useAlpha {
				if x == 0 && y == 0 {
					buf[p+3] = 0
				} else {
					buf[p+3] = 255
				}
			}
		}
	}
	if includeAND {
		andBase := 40 + xorRowStride*h
		topRow := h - 1
		buf[andBase+topRow*andRowStride] = 0x80 // mark (0,0) transparent in AND mask
	}
	return buf
}

func makeDIBIndexedOr24(w, h, bpp int) []byte {
	paletteCount := 0
	if bpp <= 8 {
		paletteCount = 1 << bpp
	}
	xorRowStride := ((w*bpp + 31) / 32) * 4
	andRowStride := ((w + 31) / 32) * 4
	xorBase := 40 + paletteCount*4
	andBase := xorBase + xorRowStride*h
	buf := make([]byte, andBase+andRowStride*h)

	binary.LittleEndian.PutUint32(buf[0:4], 40)
	binary.LittleEndian.PutUint32(buf[4:8], uint32(w))
	binary.LittleEndian.PutUint32(buf[8:12], uint32(h*2))
	binary.LittleEndian.PutUint16(buf[12:14], 1)
	binary.LittleEndian.PutUint16(buf[14:16], uint16(bpp))

	if paletteCount > 0 {
		// Palette entry 1 = bright orange (B=20, G=140, R=240).
		p := 40 + 1*4
		buf[p] = 20
		buf[p+1] = 140
		buf[p+2] = 240
	}

	for row := range h {
		for x := range w {
			switch bpp {
			case 24:
				p := xorBase + row*xorRowStride + x*3
				buf[p] = 20
				buf[p+1] = 140
				buf[p+2] = 240
			case 8:
				buf[xorBase+row*xorRowStride+x] = 1
			case 4:
				buf[xorBase+row*xorRowStride+x/2] = 0x11
			case 1:
				buf[xorBase+row*xorRowStride+x/8] = 0xff
			}
		}
	}

	topRow := h - 1
	buf[andBase+topRow*andRowStride] = 0x80 // mark (0,0) transparent in AND mask
	return buf
}
