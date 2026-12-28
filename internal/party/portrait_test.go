package party

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"testing"
)

func mustEncodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func mustEncodeJPEG(t *testing.T, img image.Image, quality int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

// Tiny drawings encoded with libwebp. Go's x/image/webp is a decoder only.
func webpDrawing(t *testing.T, encoded string) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func injectJPEGSegment(raw []byte, marker byte, payload []byte) []byte {
	var seg bytes.Buffer
	seg.Write([]byte{0xFF, marker})
	_ = binary.Write(&seg, binary.BigEndian, uint16(len(payload)+2))
	seg.Write(payload)

	var out bytes.Buffer
	out.Write(raw[:2]) // SOI
	out.Write(seg.Bytes())
	out.Write(raw[2:])
	return out.Bytes()
}

func injectPNGTextChunk(raw []byte, keyword, value string) []byte {
	// Insert a tEXt chunk right before IEND (the last 12 bytes of a valid PNG).
	payload := append([]byte(keyword), 0)
	payload = append(payload, []byte(value)...)
	var chunk bytes.Buffer
	_ = binary.Write(&chunk, binary.BigEndian, uint32(len(payload)))
	chunk.WriteString("tEXt")
	chunk.Write(payload)
	crc := crc32.ChecksumIEEE(append([]byte("tEXt"), payload...))
	_ = binary.Write(&chunk, binary.BigEndian, crc)

	split := len(raw) - 12
	var out bytes.Buffer
	out.Write(raw[:split])
	out.Write(chunk.Bytes())
	out.Write(raw[split:])
	return out.Bytes()
}

func buildPNGHeaderOnly(width, height uint32, bitDepth, colorType byte) []byte {
	var out bytes.Buffer
	out.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	var ihdr bytes.Buffer
	_ = binary.Write(&ihdr, binary.BigEndian, width)
	_ = binary.Write(&ihdr, binary.BigEndian, height)
	ihdr.Write([]byte{bitDepth, colorType, 0, 0, 0})
	_ = binary.Write(&out, binary.BigEndian, uint32(ihdr.Len()))
	out.WriteString("IHDR")
	out.Write(ihdr.Bytes())
	crc := crc32.ChecksumIEEE(append([]byte("IHDR"), ihdr.Bytes()...))
	_ = binary.Write(&out, binary.BigEndian, crc)
	return out.Bytes()
}

func buildJPEGHeaderOnly(t *testing.T, width, height uint16) []byte {
	t.Helper()
	raw := mustEncodeJPEG(t, image.NewRGBA(image.Rect(0, 0, 1, 1)), 80)
	sof := bytes.Index(raw, []byte{0xFF, 0xC0})
	if sof < 0 || sof+9 > len(raw) {
		t.Fatal("missing SOF0 marker in generated JPEG")
	}
	out := append([]byte(nil), raw...)
	binary.BigEndian.PutUint16(out[sof+5:sof+7], height)
	binary.BigEndian.PutUint16(out[sof+7:sof+9], width)
	return out
}

func buildWebPVp8xHeaderOnly(width, height uint32) []byte {
	vp8x := make([]byte, 10)
	w, h := width-1, height-1
	vp8x[4], vp8x[5], vp8x[6] = byte(w), byte(w>>8), byte(w>>16)
	vp8x[7], vp8x[8], vp8x[9] = byte(h), byte(h>>8), byte(h>>16)
	var body bytes.Buffer
	body.WriteString("WEBP")
	body.WriteString("VP8X")
	_ = binary.Write(&body, binary.LittleEndian, uint32(len(vp8x)))
	body.Write(vp8x)
	var riff bytes.Buffer
	riff.WriteString("RIFF")
	_ = binary.Write(&riff, binary.LittleEndian, uint32(body.Len()))
	riff.Write(body.Bytes())
	return riff.Bytes()
}

func assertRGBClose(t *testing.T, img image.Image, x, y int, wantR, wantG, wantB uint8) {
	t.Helper()
	r16, g16, b16, _ := img.At(x, y).RGBA()
	gotR, gotG, gotB := int(r16>>8), int(g16>>8), int(b16>>8)
	diff := func(a, b int) int {
		if a > b {
			return a - b
		}
		return b - a
	}
	if diff(gotR, int(wantR)) > 20 || diff(gotG, int(wantG)) > 20 || diff(gotB, int(wantB)) > 20 {
		t.Fatalf("pixel (%d,%d) = (%d,%d,%d), want ~(%d,%d,%d)", x, y, gotR, gotG, gotB, wantR, wantG, wantB)
	}
}

func TestRenderPortraitCropsTallTopCenterAndWideCenter(t *testing.T) {
	// Tall 300x600: top half red, bottom half blue -> top-center crop must keep red only.
	tall := image.NewNRGBA(image.Rect(0, 0, 300, 600))
	for y := 0; y < 600; y++ {
		c := color.NRGBA{R: 255, G: 0, B: 0, A: 255}
		if y >= 300 {
			c = color.NRGBA{R: 0, G: 0, B: 255, A: 255}
		}
		for x := 0; x < 300; x++ {
			tall.SetNRGBA(x, y, c)
		}
	}

	// Wide 600x200: left red, middle green, right blue -> center crop must keep green only.
	wide := image.NewNRGBA(image.Rect(0, 0, 600, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 600; x++ {
			c := color.NRGBA{R: 255, G: 0, B: 0, A: 255}
			if x >= 200 && x < 400 {
				c = color.NRGBA{R: 0, G: 255, B: 0, A: 255}
			} else if x >= 400 {
				c = color.NRGBA{R: 0, G: 0, B: 255, A: 255}
			}
			wide.SetNRGBA(x, y, c)
		}
	}

	formats := []struct {
		name      string
		tallBytes []byte
		wideBytes []byte
	}{
		{"png", mustEncodePNG(t, tall), mustEncodePNG(t, wide)},
		{"jpeg", mustEncodeJPEG(t, tall, 95), mustEncodeJPEG(t, wide, 95)},
		{"webp", webpDrawing(t, "UklGRiAAAABXRUJQVlA4TBMAAAAvA8ABAA8Q87//8x8O5iGi//EAAA=="), webpDrawing(t, "UklGRjAAAABXRUJQVlA4TCQAAAAvC8AAABcgEEjaH3qN+RcQFPk/2vwHXwoEAoRJk0I1RPQ/kgE=")},
	}

	for _, tc := range formats {
		t.Run(tc.name+"/tall", func(t *testing.T) {
			out, err := RenderPortrait(tc.tallBytes)
			if err != nil {
				t.Fatalf("RenderPortrait(%s tall): %v", tc.name, err)
			}
			if err := ValidatePortrait(out); err != nil {
				t.Fatalf("ValidatePortrait(%s tall): %v", tc.name, err)
			}
			decoded, err := jpeg.Decode(bytes.NewReader(out))
			if err != nil {
				t.Fatalf("jpeg.Decode: %v", err)
			}
			for _, pt := range [][2]int{{10, 10}, {192, 192}, {192, 370}, {370, 370}} {
				assertRGBClose(t, decoded, pt[0], pt[1], 255, 0, 0)
			}
		})

		t.Run(tc.name+"/wide", func(t *testing.T) {
			out, err := RenderPortrait(tc.wideBytes)
			if err != nil {
				t.Fatalf("RenderPortrait(%s wide): %v", tc.name, err)
			}
			if err := ValidatePortrait(out); err != nil {
				t.Fatalf("ValidatePortrait(%s wide): %v", tc.name, err)
			}
			decoded, err := jpeg.Decode(bytes.NewReader(out))
			if err != nil {
				t.Fatalf("jpeg.Decode: %v", err)
			}
			for _, pt := range [][2]int{{10, 192}, {192, 192}, {370, 192}} {
				assertRGBClose(t, decoded, pt[0], pt[1], 0, 255, 0)
			}
		})
	}
}

func TestRenderPortraitHandlesSquareQuadrantsAlphaAnd16BitPNG(t *testing.T) {
	sq := image.NewNRGBA(image.Rect(0, 0, 500, 500))
	for y := 0; y < 500; y++ {
		for x := 0; x < 500; x++ {
			switch {
			case x < 250 && y < 250:
				sq.SetNRGBA(x, y, color.NRGBA{R: 220, G: 20, B: 20, A: 255})
			case x >= 250 && y < 250:
				sq.SetNRGBA(x, y, color.NRGBA{R: 20, G: 210, B: 20, A: 255})
			case x < 250 && y >= 250:
				sq.SetNRGBA(x, y, color.NRGBA{R: 20, G: 20, B: 220, A: 255})
			default:
				// Transparent with hidden bright red RGB: must become dark, not leak red.
				sq.SetNRGBA(x, y, color.NRGBA{R: 255, G: 0, B: 0, A: 0})
			}
		}
	}

	out, err := RenderPortrait(mustEncodePNG(t, sq))
	if err != nil {
		t.Fatalf("RenderPortrait(square): %v", err)
	}
	if err := ValidatePortrait(out); err != nil {
		t.Fatalf("ValidatePortrait(square): %v", err)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("jpeg.Decode: %v", err)
	}
	assertRGBClose(t, decoded, 96, 96, 220, 20, 20)
	assertRGBClose(t, decoded, 288, 96, 20, 210, 20)
	assertRGBClose(t, decoded, 96, 288, 20, 20, 220)
	assertRGBClose(t, decoded, 288, 288, 0, 0, 0)

	// 16-bit NRGBA64 PNG inside memory budget succeeds.
	img16 := image.NewNRGBA64(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img16.SetNRGBA64(x, y, color.NRGBA64{R: 0xFFFF, G: 0x8000, B: 0, A: 0xFFFF})
		}
	}
	out16, err := RenderPortrait(mustEncodePNG(t, img16))
	if err != nil {
		t.Fatalf("RenderPortrait(16-bit PNG): %v", err)
	}
	if err := ValidatePortrait(out16); err != nil {
		t.Fatalf("ValidatePortrait(16-bit PNG): %v", err)
	}

	lossyWebP := webpDrawing(t, "UklGRjwAAABXRUJQVlA4IDAAAADQAQCdASoEAAQAAUAmJaACdLoB+AADsAD+8ut//NgVzXPv9//S4P0uD9Lg/9KQAAA=")
	outVP8, err := RenderPortrait(lossyWebP)
	if err != nil {
		t.Fatalf("RenderPortrait(lossy VP8 WebP): %v", err)
	}
	if err := ValidatePortrait(outVP8); err != nil {
		t.Fatalf("ValidatePortrait(lossy VP8 WebP): %v", err)
	}
}

func TestRenderPortraitStripsMetadataFromAllFormats(t *testing.T) {
	base := image.NewNRGBA(image.Rect(0, 0, 128, 128))
	for y := 0; y < 128; y++ {
		for x := 0; x < 128; x++ {
			base.SetNRGBA(x, y, color.NRGBA{R: 0, G: 255, B: 255, A: 255})
		}
	}

	const secret = "SECRET-PLAYER-EXIF-MARKER"

	jpegWithMeta := mustEncodeJPEG(t, base, 90)
	jpegWithMeta = injectJPEGSegment(jpegWithMeta, 0xE1, []byte("Exif\x00\x00"+secret))
	jpegWithMeta = injectJPEGSegment(jpegWithMeta, 0xE2, []byte("ICC_PROFILE\x00"+secret))
	jpegWithMeta = injectJPEGSegment(jpegWithMeta, 0xFE, []byte(secret))

	pngWithMeta := injectPNGTextChunk(mustEncodePNG(t, base), "Author", secret)
	webpWithMeta := webpDrawing(t, "UklGRnwAAABXRUJQVlA4WAoAAAAMAAAAAwAAAwAAVlA4TA8AAAAvA8AAAAcQ/Y/+ByKi/wEARVhJRhkAAABTRUNSRVQtUExBWUVSLUVYSUYtTUFSS0VSAFhNUCAkAAAAPHhtcD5TRUNSRVQtUExBWUVSLUVYSUYtTUFSS0VSPC94bXA+")

	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"jpeg", jpegWithMeta},
		{"png", pngWithMeta},
		{"webp", webpWithMeta},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !bytes.Contains(tc.data, []byte(secret)) {
				t.Fatal("missing metadata in input")
			}
			out, err := RenderPortrait(tc.data)
			if err != nil {
				t.Fatalf("RenderPortrait(%s): %v", tc.name, err)
			}
			if err := ValidatePortrait(out); err != nil {
				t.Fatalf("ValidatePortrait(%s): %v", tc.name, err)
			}
			if bytes.Contains(out, []byte(secret)) {
				t.Fatalf("rendered JPEG leaked metadata from %s input", tc.name)
			}
		})
	}
}

func TestRenderPortraitFitsNoisyInputWithin100000Bytes(t *testing.T) {
	rng := rand.New(rand.NewPCG(42, 99))
	noisy := image.NewRGBA(image.Rect(0, 0, PortraitSize, PortraitSize))
	for y := 0; y < PortraitSize; y++ {
		for x := 0; x < PortraitSize; x++ {
			v := rng.Uint32()
			noisy.SetRGBA(x, y, color.RGBA{
				R: uint8(v),
				G: uint8(v >> 8),
				B: uint8(v >> 16),
				A: 255,
			})
		}
	}

	// Confirm default quality would exceed the 100,000-byte budget so this test
	// genuinely exercises quality reduction.
	atDefault := mustEncodeJPEG(t, noisy, defaultJPEGQuality)
	if len(atDefault) <= MaxPortraitBytes {
		t.Fatalf("expected noisy image at q=%d to exceed %d bytes, got %d", defaultJPEGQuality, MaxPortraitBytes, len(atDefault))
	}

	out, err := RenderPortrait(mustEncodePNG(t, noisy))
	if err != nil {
		t.Fatalf("RenderPortrait(noisy): %v", err)
	}
	if len(out) > MaxPortraitBytes {
		t.Fatalf("rendered noisy portrait is %d bytes, want <= %d", len(out), MaxPortraitBytes)
	}
	if err := ValidatePortrait(out); err != nil {
		t.Fatalf("ValidatePortrait(noisy): %v", err)
	}
}

func TestRenderPortraitEnforcesInputAndDecodedMemoryLimits(t *testing.T) {
	// Over MaxOriginalBytes (12 MB + 1 byte) rejected before decode.
	oversized := make([]byte, MaxOriginalBytes+1)
	copy(oversized, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	if _, err := RenderPortrait(oversized); !errors.Is(err, ErrPortraitTooLarge) {
		t.Fatalf("oversized original: got %v, want %v", err, ErrPortraitTooLarge)
	}

	// 10000x10000 8-bit RGBA PNG decompression bomb (400 MiB decoded) rejected before decode.
	bombRGBA := buildPNGHeaderOnly(10000, 10000, 8, 6)
	if _, err := RenderPortrait(bombRGBA); !errors.Is(err, ErrPortraitTooLarge) {
		t.Fatalf("10000x10000 bomb: got %v, want %v", err, ErrPortraitTooLarge)
	}

	// 3000x3000 16-bit RGBA64 PNG (72 MiB decoded > 64 MiB limit) rejected before decode.
	bomb16Bit := buildPNGHeaderOnly(3000, 3000, 16, 6)
	if _, err := RenderPortrait(bomb16Bit); !errors.Is(err, ErrPortraitTooLarge) {
		t.Fatalf("16-bit bomb: got %v, want %v", err, ErrPortraitTooLarge)
	}

	// Dimension > maxOriginalDim rejected even when total pixels are small.
	skinnyBomb := buildPNGHeaderOnly(maxOriginalDim+1, 2, 8, 6)
	if _, err := RenderPortrait(skinnyBomb); !errors.Is(err, ErrPortraitTooLarge) {
		t.Fatalf("skinny dimension bomb: got %v, want %v", err, ErrPortraitTooLarge)
	}

	// JPEG and WebP pixel bombs are also rejected before decode.
	if _, err := RenderPortrait(buildJPEGHeaderOnly(t, 10000, 10000)); !errors.Is(err, ErrPortraitTooLarge) {
		t.Fatalf("jpeg bomb: got %v, want %v", err, ErrPortraitTooLarge)
	}
	progressive := bytes.Replace(buildJPEGHeaderOnly(t, 4000, 3000), []byte{0xff, 0xc0}, []byte{0xff, 0xc2}, 1)
	if _, err := RenderPortrait(progressive); !errors.Is(err, ErrPortraitTooLarge) {
		t.Fatalf("large progressive JPEG: got %v, want %v", err, ErrPortraitTooLarge)
	}
	if _, err := RenderPortrait(buildWebPVp8xHeaderOnly(10000, 10000)); !errors.Is(err, ErrPortraitTooLarge) {
		t.Fatalf("webp bomb: got %v, want %v", err, ErrPortraitTooLarge)
	}
}

func TestRenderPortraitRejectsMalformedAndUnsupportedInputs(t *testing.T) {
	var gifBuf bytes.Buffer
	if err := gif.Encode(&gifBuf, image.NewPaletted(image.Rect(0, 0, 8, 8), color.Palette{color.Black}), nil); err != nil {
		t.Fatalf("gif.Encode: %v", err)
	}
	validPNG := mustEncodePNG(t, image.NewRGBA(image.Rect(0, 0, 16, 16)))
	validJPEG := mustEncodeJPEG(t, image.NewRGBA(image.Rect(0, 0, 16, 16)), 80)

	cases := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"text", []byte("not an image")},
		{"svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)},
		{"gif", gifBuf.Bytes()},
		{"truncated_png", validPNG[:len(validPNG)/2]},
		{"truncated_jpeg", validJPEG[:len(validJPEG)/2]},
		{"truncated_webp", []byte("RIFF\x10\x00\x00\x00WEBP")},
		{"zero_dim_png", buildPNGHeaderOnly(0, 100, 8, 6)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := RenderPortrait(tc.data); !errors.Is(err, ErrInvalidPortrait) {
				t.Fatalf("RenderPortrait(%s): got %v, want %v", tc.name, err, ErrInvalidPortrait)
			}
		})
	}
}

func TestValidatePortraitAcceptsValidCacheAndRejectsInvalidCache(t *testing.T) {
	validImg := image.NewRGBA(image.Rect(0, 0, PortraitSize, PortraitSize))
	validCache := mustEncodeJPEG(t, validImg, 85)
	if err := ValidatePortrait(validCache); err != nil {
		t.Fatalf("ValidatePortrait(valid): %v", err)
	}

	wrongSize := mustEncodeJPEG(t, image.NewRGBA(image.Rect(0, 0, 383, 384)), 85)
	png384 := mustEncodePNG(t, validImg)
	trailing := append(append([]byte(nil), validCache...), 0x00)
	truncated := validCache[:len(validCache)-2]
	withAPP0 := injectJPEGSegment(validCache, 0xE0, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00"))
	withEXIF := injectJPEGSegment(validCache, 0xE1, []byte("Exif\x00\x00secret"))
	withICC := injectJPEGSegment(validCache, 0xE2, []byte("ICC_PROFILE\x00data"))
	withCOM := injectJPEGSegment(validCache, 0xFE, []byte("comment"))

	// Valid structure and 384x384 header, but truncated/corrupt entropy scan payload.
	sosIdx := bytes.Index(validCache, []byte{0xFF, 0xDA})
	if sosIdx < 0 {
		t.Fatal("missing SOS marker in test JPEG")
	}
	sosLen := int(binary.BigEndian.Uint16(validCache[sosIdx+2 : sosIdx+4]))
	corruptScan := append(append([]byte(nil), validCache[:sosIdx+2+sosLen]...), 0x00, 0xFF, 0xD9)

	// Over 100,000-byte cached JPEG fails with ErrPortraitTooLarge.
	rng := rand.New(rand.NewPCG(7, 13))
	noisy := image.NewRGBA(image.Rect(0, 0, PortraitSize, PortraitSize))
	for y := 0; y < PortraitSize; y++ {
		for x := 0; x < PortraitSize; x++ {
			v := rng.Uint32()
			noisy.SetRGBA(x, y, color.RGBA{R: uint8(v), G: uint8(v >> 8), B: uint8(v >> 16), A: 255})
		}
	}
	tooBigCache := mustEncodeJPEG(t, noisy, 95)
	if len(tooBigCache) <= MaxPortraitBytes {
		t.Fatalf("expected oversized cache fixture > %d bytes, got %d", MaxPortraitBytes, len(tooBigCache))
	}
	if err := ValidatePortrait(tooBigCache); !errors.Is(err, ErrPortraitTooLarge) {
		t.Fatalf("ValidatePortrait(tooBig): got %v, want %v", err, ErrPortraitTooLarge)
	}

	invalidCases := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"wrong_dimensions", wrongSize},
		{"png_instead_of_jpeg", png384},
		{"trailing_bytes", trailing},
		{"truncated_no_eoi", truncated},
		{"app0_jfif", withAPP0},
		{"app1_exif", withEXIF},
		{"app2_icc", withICC},
		{"com_comment", withCOM},
		{"corrupt_scan", corruptScan},
		{"garbage", []byte{0xFF, 0xD8, 0xFF, 0xD9}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidatePortrait(tc.data); !errors.Is(err, ErrInvalidPortrait) {
				t.Fatalf("ValidatePortrait(%s): got %v, want %v", tc.name, err, ErrInvalidPortrait)
			}
		})
	}
}
