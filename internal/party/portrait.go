// Package party reads private party exports and prepares the portraits The Lobby can show.
package party

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	PortraitSize       = 384
	MaxPortraitBytes   = 100_000
	MaxOriginalBytes   = 12_000_000
	maxOriginalDim     = 16_384
	maxPixels          = 16 << 20
	defaultJPEGQuality = 85
)

var (
	ErrInvalidPortrait  = errors.New("invalid portrait")
	ErrPortraitTooLarge = errors.New("portrait too large")
)

// RenderPortrait crops a local PNG, JPEG or WebP and encodes a new JPEG without source metadata.
func RenderPortrait(original []byte) ([]byte, error) {
	if len(original) > MaxOriginalBytes {
		return nil, ErrPortraitTooLarge
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(original))
	if err != nil || (format != "png" && format != "jpeg" && format != "webp") || cfg.Width < 1 || cfg.Height < 1 {
		return nil, ErrInvalidPortrait
	}
	// A progressive JPEG (SOF2) keeps coefficients between scans. Like a
	// 16-bit PNG, it needs a smaller pixel budget on a 256 MiB controller.
	limit := maxPixels
	if cfg.ColorModel == color.RGBA64Model || cfg.ColorModel == color.NRGBA64Model ||
		(format == "jpeg" && bytes.Contains(original, []byte{0xff, 0xc2})) {
		limit /= 2
	}
	if cfg.Width > maxOriginalDim || cfg.Height > maxOriginalDim || cfg.Width*cfg.Height > limit {
		return nil, ErrPortraitTooLarge
	}
	src, _, err := image.Decode(bytes.NewReader(original))
	if err != nil || src.Bounds().Dx() != cfg.Width || src.Bounds().Dy() != cfg.Height {
		return nil, ErrInvalidPortrait
	}

	side := min(cfg.Width, cfg.Height)
	top := src.Bounds().Min.Add(image.Pt((cfg.Width-side)/2, 0))
	crop := image.Rectangle{Min: top, Max: top.Add(image.Pt(side, side))}
	dst := image.NewRGBA(image.Rect(0, 0, PortraitSize, PortraitSize))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, crop, draw.Src, nil)
	var out bytes.Buffer
	for quality := defaultJPEGQuality; quality > 0; quality -= 10 {
		out.Reset()
		if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: quality}); err != nil {
			return nil, ErrInvalidPortrait
		}
		if out.Len() <= MaxPortraitBytes {
			return out.Bytes(), nil
		}
	}
	return nil, ErrPortraitTooLarge
}

// ValidatePortrait accepts only complete, metadata-free JPEGs in the cache's format.
func ValidatePortrait(data []byte) error {
	if len(data) > MaxPortraitBytes {
		return ErrPortraitTooLarge
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != PortraitSize || cfg.Height != PortraitSize || !cacheSegments(data) {
		return ErrInvalidPortrait
	}
	if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
		return ErrInvalidPortrait
	}
	return nil
}

// jpeg.Decode ignores application segments, comments and bytes after the end marker.
// Our encoder writes a baseline JPEG with one scan and no restart markers.
func cacheSegments(data []byte) bool {
	if !bytes.HasPrefix(data, []byte{0xff, 0xd8}) || !bytes.HasSuffix(data, []byte{0xff, 0xd9}) {
		return false
	}
	data = data[2 : len(data)-2]
	for len(data) >= 4 && data[0] == 0xff {
		marker := data[1]
		length := 2 + int(binary.BigEndian.Uint16(data[2:4]))
		if length < 4 || length > len(data) {
			return false
		}
		data = data[length:]
		switch marker {
		case 0xdb, 0xc0, 0xc4: // Quantization, baseline frame, Huffman tables.
		case 0xda:
			// A literal 0xff in scan data must be followed by a stuffing byte.
			for {
				i := bytes.IndexByte(data, 0xff)
				if i < 0 {
					return true
				}
				if i+1 >= len(data) || data[i+1] != 0 {
					return false
				}
				data = data[i+2:]
			}
		default:
			return false
		}
	}
	return false
}
