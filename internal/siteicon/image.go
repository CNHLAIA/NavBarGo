package siteicon

import (
	"bytes"
	"errors"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

const (
	maxInputBytes      = 512 << 10
	maxOutputBytes     = 32 << 10
	maxDimension       = 1024
	maxDecodedPixels   = maxDimension * maxDimension
	maxOutputDimension = 64
)

var (
	pngSignature = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	jpgSignature = []byte{0xff, 0xd8, 0xff}
	gif87aSig    = []byte("GIF87a")
	gif89aSig    = []byte("GIF89a")
	icoSignature = []byte{0x00, 0x00, 0x01, 0x00}

	errEmptyImage       = errors.New("图片内容为空")
	errImageTooLarge    = errors.New("图片体积超过 512 KiB 上限")
	errUnsupportedImage = errors.New("不支持的图片格式")
	errImageDimensions  = errors.New("图片尺寸超出 1024 像素限制")
	errInvalidImage     = errors.New("图片内容损坏或无法解码")
	errEncodedTooLarge  = errors.New("重编码后的 PNG 超过 32 KiB 上限")
)

// Normalize validates raw image bytes (PNG, JPEG, first frame of GIF, WebP, or
// PNG/DIB ICO), scales the image proportionally so its longest side is at most
// 64 pixels, and re-encodes it as a compact PNG up to 32 KiB.
// Shared by remote fetching and manual icon upload.
func Normalize(raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, errEmptyImage
	}
	if len(raw) > maxInputBytes {
		return nil, errImageTooLarge
	}

	img, err := decodeStrict(raw)
	if err != nil {
		return nil, err
	}
	if img == nil {
		return nil, errInvalidImage
	}

	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if err := checkDimensions(w, h); err != nil {
		return nil, err
	}

	dstW, dstH := fitDimensions(w, h, maxOutputDimension)
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	if dstW == w && dstH == h {
		xdraw.Copy(dst, image.Point{}, img, bounds, xdraw.Src, nil)
	} else {
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, bounds, xdraw.Src, nil)
	}

	var buf bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestCompression}
	if err := encoder.Encode(&buf, dst); err != nil {
		return nil, errInvalidImage
	}
	out := buf.Bytes()
	if len(out) == 0 {
		return nil, errInvalidImage
	}
	if len(out) > maxOutputBytes {
		return nil, errEncodedTooLarge
	}
	return out, nil
}

func decodeStrict(raw []byte) (image.Image, error) {
	switch {
	case bytes.HasPrefix(raw, pngSignature):
		return decodePNG(raw)
	case bytes.HasPrefix(raw, jpgSignature):
		return decodeJPEG(raw)
	case bytes.HasPrefix(raw, gif87aSig) || bytes.HasPrefix(raw, gif89aSig):
		return decodeGIFFirstFrame(raw)
	case isWebP(raw):
		return decodeWebP(raw)
	case bytes.HasPrefix(raw, icoSignature):
		return decodeICO(raw)
	default:
		return nil, errUnsupportedImage
	}
}

func isWebP(raw []byte) bool {
	return len(raw) >= 12 &&
		raw[0] == 'R' && raw[1] == 'I' && raw[2] == 'F' && raw[3] == 'F' &&
		raw[8] == 'W' && raw[9] == 'E' && raw[10] == 'B' && raw[11] == 'P'
}

func decodeJPEG(raw []byte) (image.Image, error) {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, errInvalidImage
	}
	if err := checkDimensions(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}
	img, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, errInvalidImage
	}
	return img, nil
}

func decodeGIFFirstFrame(raw []byte) (image.Image, error) {
	cfg, err := gif.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, errInvalidImage
	}
	if err := checkDimensions(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}
	img, err := gif.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, errInvalidImage
	}
	return img, nil
}

func decodeWebP(raw []byte) (image.Image, error) {
	cfg, err := webp.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, errInvalidImage
	}
	if err := checkDimensions(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}
	img, err := webp.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, errInvalidImage
	}
	return img, nil
}

func checkDimensions(width, height int) error {
	if width <= 0 || height <= 0 {
		return errInvalidImage
	}
	if width > maxDimension || height > maxDimension {
		return errImageDimensions
	}
	if int64(width)*int64(height) > maxDecodedPixels {
		return errImageDimensions
	}
	return nil
}

func fitDimensions(width, height, limit int) (int, int) {
	if width <= limit && height <= limit {
		return width, height
	}
	if width >= height {
		scaled := int(math.Round(float64(height) * float64(limit) / float64(width)))
		return limit, clamp(scaled, 1, limit)
	}
	scaled := int(math.Round(float64(width) * float64(limit) / float64(height)))
	return clamp(scaled, 1, limit), limit
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
