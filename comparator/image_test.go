package comparator

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/orisano/pixelmatch"
)

func encodePNGBytes(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("failed to encode PNG: %v", err)
	}
	return buf.Bytes()
}

// pngWithDeclaredSize は IHDR に width/height を宣言した最小 PNG（画素データなし）。
// フルデコードせずヘッダ寸法だけ見る上限チェックのテスト用 (Issue #237)。
func pngWithDeclaredSize(width, height uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // color type RGB
	writePNGChunk(&buf, []byte("IHDR"), ihdr)
	writePNGChunk(&buf, []byte("IEND"), nil)
	return buf.Bytes()
}

func writePNGChunk(buf *bytes.Buffer, typ, data []byte) {
	var lenbuf [4]byte
	binary.BigEndian.PutUint32(lenbuf[:], uint32(len(data)))
	buf.Write(lenbuf[:])
	crc := crc32.NewIEEE()
	crc.Write(typ)
	crc.Write(data)
	buf.Write(typ)
	buf.Write(data)
	var crcbuf [4]byte
	binary.BigEndian.PutUint32(crcbuf[:], crc.Sum32())
	buf.Write(crcbuf[:])
}

// pngWithRewrittenIHDR は小さな有効 PNG の IHDR 幅/高さを書き換え CRC を再計算する。
// 画素データは元のままなのでフルデコードすると壊れるか巨大確保になる。ヘッダ
// 寸法チェックが Decode より先に弾くことを検証する (Issue #273)。
func pngWithRewrittenIHDR(t *testing.T, src []byte, width, height uint32) []byte {
	t.Helper()
	out := append([]byte(nil), src...)
	if len(out) < 33 || string(out[12:16]) != "IHDR" {
		t.Fatalf("expected PNG with IHDR at offset 12, got %d bytes", len(out))
	}
	binary.BigEndian.PutUint32(out[16:20], width)
	binary.BigEndian.PutUint32(out[20:24], height)
	binary.BigEndian.PutUint32(out[29:33], crc32.ChecksumIEEE(out[12:29]))
	return out
}

func wantHeaderSizeError(label string, w, h int) string {
	return fmt.Sprintf("%s is %dx%d; maximum supported dimension is %d, resize the images before comparison",
		label, w, h, maxImageDimension)
}

// gifWithDeclaredSize は Logical Screen Descriptor に width/height を宣言した
// 最小 GIF ヘッダ（画素データなし）。CheckHeaderDimensions のテスト用。
func gifWithDeclaredSize(width, height uint16) []byte {
	buf := make([]byte, 10)
	copy(buf, []byte("GIF89a"))
	binary.LittleEndian.PutUint16(buf[6:8], width)
	binary.LittleEndian.PutUint16(buf[8:10], height)
	return buf
}

// TestCheckHeaderDimensions は PNG IHDR / GIF LSD の手動パースが、デコーダを
// 経由せず maxImageDimension 超過を弾き、通常サイズと非 PNG/GIF は通すことを
// 検証する (Issue #287)。
func TestCheckHeaderDimensions(t *testing.T) {
	t.Run("rejects_huge_png_ihdr", func(t *testing.T) {
		bomb := pngWithDeclaredSize(40000, 40000)
		err := CheckHeaderDimensions(bomb, "image A")
		if err == nil {
			t.Fatal("expected CheckHeaderDimensions to reject 40000x40000 PNG")
		}
		if got, want := err.Error(), wantHeaderSizeError("image A", 40000, 40000); got != want {
			t.Errorf("error: got %q want %q", got, want)
		}
	})

	t.Run("rejects_huge_gif_screen", func(t *testing.T) {
		bomb := gifWithDeclaredSize(40000, 1)
		err := CheckHeaderDimensions(bomb, "image B")
		if err == nil {
			t.Fatal("expected CheckHeaderDimensions to reject 40000x1 GIF")
		}
		if got, want := err.Error(), wantHeaderSizeError("image B", 40000, 1); got != want {
			t.Errorf("error: got %q want %q", got, want)
		}
	})

	t.Run("allows_normal_png", func(t *testing.T) {
		normal := encodePNGBytes(t, image.NewRGBA(image.Rect(0, 0, 32, 24)))
		if err := CheckHeaderDimensions(normal, "image A"); err != nil {
			t.Fatalf("normal PNG should pass: %v", err)
		}
	})

	t.Run("allows_normal_gif", func(t *testing.T) {
		if err := CheckHeaderDimensions(gifWithDeclaredSize(100, 80), "image A"); err != nil {
			t.Fatalf("normal GIF header should pass: %v", err)
		}
	})

	t.Run("allows_jpeg_without_header_parse", func(t *testing.T) {
		// JPEG は対象外。SOI だけの不完全データでもエラーにせず後段に任せる。
		jpegSOI := []byte{0xff, 0xd8, 0xff, 0xe0}
		if err := CheckHeaderDimensions(jpegSOI, "image A"); err != nil {
			t.Fatalf("JPEG stub should not be rejected by header check: %v", err)
		}
	})

	t.Run("ignores_malformed_ihdr_length", func(t *testing.T) {
		// IHDR のチャンク長が 13 でない壊れた PNG は、オフセットの数値を
		// 寸法と誤認せず後段の DecodeConfig に委ねる (Issue #287 review)。
		bad := pngWithDeclaredSize(40000, 40000)
		binary.BigEndian.PutUint32(bad[8:12], 8) // 不正な IHDR チャンク長
		if err := CheckHeaderDimensions(bad, "image A"); err != nil {
			t.Errorf("malformed IHDR length: got %v want nil", err)
		}
	})

	t.Run("short_or_unknown_is_nil", func(t *testing.T) {
		if err := CheckHeaderDimensions([]byte("not an image"), "image A"); err != nil {
			t.Errorf("unknown bytes: got %v want nil", err)
		}
		if err := CheckHeaderDimensions(pngSignature[:4], "image A"); err != nil {
			t.Errorf("short PNG sig: got %v want nil", err)
		}
	})
}

func wantSizeLimitError(label string, w, h int) string {
	return fmt.Sprintf("%s is %dx%d (%d pixels); maximum is %d total pixels (per-side limit is %dpx), resize or crop the images before comparison",
		label, w, h, int64(w)*int64(h), maxDecodeImagePixels, maxImageDimension)
}

// TestRunPixelMatch_AntiAliasExclusion verifies that with the default
// configuration (no IncludeAntiAlias option), pixelmatch excludes
// anti-aliased boundary pixels from the diff count, as documented in
// the README ("アンチエイリアスの境界は自動除外").
//
// This serves as a regression test for the removal of pixelmatch.IncludeAntiAlias
// from RunPixelMatch's option list. When IncludeAntiAlias is not passed,
// includeAA defaults to false, causing pixelmatch's isAntiAliased heuristic to
// skip anti-aliased edge pixels when counting diffs.
func TestRunPixelMatch_AntiAliasExclusion(t *testing.T) {
	const w, h = 12, 12
	black := color.RGBA{0, 0, 0, 255}
	white := color.RGBA{255, 255, 255, 255}
	grayDark := color.RGBA{64, 64, 64, 255}
	grayLight := color.RGBA{192, 192, 192, 255}

	// Sub-test 1: differences only at an anti-aliased luminance boundary.
	//
	//   Image A: cols 0-4 black, col 5 gray(64),  cols 6-11 white
	//   Image B: cols 0-4 black, col 5 gray(192), cols 6-11 white
	//
	// Column 5 pixels sit at the boundary between flat-black (col 4) and
	// flat-white (col 6) regions. pixelmatch's isAntiAliased heuristic
	// detects these as anti-aliased edge pixels (the gray pixel has
	// luminance contrast with both its dark and bright neighbours, and
	// those contrasting neighbours are in flat regions with many identical
	// siblings in both images). With includeAA=false (the default after
	// removing IncludeAntiAlias), all 12 boundary pixels are excluded
	// from diffCount.
	t.Run("AA_boundary_pixels_excluded", func(t *testing.T) {
		imgA := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(imgA, imgA.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)
		draw.Draw(imgA, image.Rect(0, 0, 5, h), &image.Uniform{black}, image.Point{}, draw.Src)
		draw.Draw(imgA, image.Rect(5, 0, 6, h), &image.Uniform{grayDark}, image.Point{}, draw.Src)

		imgB := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(imgB, imgB.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)
		draw.Draw(imgB, image.Rect(0, 0, 5, h), &image.Uniform{black}, image.Point{}, draw.Src)
		draw.Draw(imgB, image.Rect(5, 0, 6, h), &image.Uniform{grayLight}, image.Point{}, draw.Src)

		_, _, diffCount, _, _, _, _, _, _, _, err := RunPixelMatch(
			encodePNGBytes(t, imgA), encodePNGBytes(t, imgB),
			0.1, false, false, nil,
		)
		if err != nil {
			t.Fatalf("RunPixelMatch failed: %v", err)
		}
		if diffCount != 0 {
			t.Errorf("Expected diffCount=0 (AA boundary pixels excluded by default), got %d", diffCount)
		}

		_, _, included, _, _, _, _, _, _, _, err := RunPixelMatch(
			encodePNGBytes(t, imgA), encodePNGBytes(t, imgB),
			0.1, false, true, nil,
		)
		if err != nil {
			t.Fatalf("RunPixelMatch includeAA=true failed: %v", err)
		}
		if included <= diffCount {
			t.Errorf("Expected includeAA=true to count AA boundary diffs (diffCount > %d), got %d", diffCount, included)
		}
	})

	// Sub-test 2: a genuine difference in a flat region (not at any
	// luminance boundary) is still counted as a diff. This ensures the
	// AA exclusion does not mask real pixel differences.
	t.Run("non_AA_difference_counted", func(t *testing.T) {
		imgA := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(imgA, imgA.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)

		imgB := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(imgB, imgB.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)
		imgB.SetRGBA(6, 6, black) // single black pixel in flat white region

		_, _, diffCount, _, _, _, _, _, _, _, err := RunPixelMatch(
			encodePNGBytes(t, imgA), encodePNGBytes(t, imgB),
			0.1, false, false, nil,
		)
		if err != nil {
			t.Fatalf("RunPixelMatch failed: %v", err)
		}
		if diffCount == 0 {
			t.Errorf("Expected diffCount>0 (non-AA difference should be counted), got 0")
		}
	})
}

// TestRunPixelMatch_UnsupportedFormatHint verifies that decode failures caused
// by unsupported image formats (e.g. SVG) include a hint about the
// supported formats (PNG, JPEG, GIF, WebP) in the error message, so callers can
// determine the corrective action (format conversion) without an extra
// round-trip (Issue #122).
func TestRunPixelMatch_UnsupportedFormatHint(t *testing.T) {
	// SVG は image.RegisterFormat されていないため image.ErrFormat になる。
	svgBytes := []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" width="2" height="2"/>`)
	pngBytes := encodePNGBytes(t, image.NewRGBA(image.Rect(0, 0, 2, 2)))

	for _, tc := range []struct {
		name        string
		imgA, imgB  []byte
		wantKeyword string
	}{
		{"svg_as_design_image", svgBytes, pngBytes, "failed to decode image A"},
		{"svg_as_web_screenshot", pngBytes, svgBytes, "failed to decode image B"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// RunPixelMatch は10戻り値 (matchRate, totalPixels, diffPixels, diffImage,
			// outOfBounds, imageSize, diffRegions, diffRegionsTotal, warnings, err) を返すため、デコードエラー時の
			// 不要な戻り値も含めて受ける。
			_, _, _, _, _, _, _, _, _, _, err := RunPixelMatch(tc.imgA, tc.imgB, 0.1, false, false, nil)
			if err == nil {
				t.Fatal("expected decode error for SVG bytes, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantKeyword) {
				t.Errorf("expected error to contain %q, got %q", tc.wantKeyword, err.Error())
			}
			if !strings.Contains(err.Error(), UnsupportedImageFormatHint) {
				t.Errorf("expected error to contain supported-format hint, got %q", err.Error())
			}
		})
	}
}

// TestRunPixelMatch_CorruptImageOmitsFormatHint verifies that decode failures
// for a recognized but corrupted/truncated PNG (image.ErrFormat ではない失敗、
// 例: unexpected EOF) do NOT append UnsupportedImageFormatHint. PNG/JPEG/GIF/WebP
// だが破損・途中切れのファイルで「SVG and animated WebP are not supported」と
// 読める文面が付くと、原因を形式違いだと誤認するためである (Issue #122)。
func TestRunPixelMatch_CorruptImageOmitsFormatHint(t *testing.T) {
	// PNG シグネチャは有効だが途中で切れたバイト列 → image.Decode は
	// "unexpected EOF" を返し image.ErrFormat ではない。
	corruptBytes := encodePNGBytes(t, image.NewRGBA(image.Rect(0, 0, 4, 4)))[:20]
	validBytes := encodePNGBytes(t, image.NewRGBA(image.Rect(0, 0, 2, 2)))

	_, _, _, _, _, _, _, _, _, _, err := RunPixelMatch(corruptBytes, validBytes, 0.1, false, false, nil)
	if err == nil {
		t.Fatal("expected decode error for truncated PNG bytes, got nil")
	}
	if !strings.Contains(err.Error(), "failed to decode image A") {
		t.Errorf("expected decode error prefix, got %q", err.Error())
	}
	if strings.Contains(err.Error(), UnsupportedImageFormatHint) {
		t.Errorf("expected no unsupported-format hint for a corrupted image, got %q", err.Error())
	}
}

// newIgnoreRegionTestImages は ignore_region の範囲外検出テストで使う
// 200x200 の画像ペア (A: 白地に左上100x100の黒矩形 / B: 全面白) を返す。
func newIgnoreRegionTestImages() (image.Image, image.Image) {
	const w, h = 200, 200
	white := color.RGBA{255, 255, 255, 255}
	black := color.RGBA{0, 0, 0, 255}
	imgA := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(imgA, imgA.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)
	draw.Draw(imgA, image.Rect(0, 0, 100, 100), &image.Uniform{black}, image.Point{}, draw.Src)
	imgB := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(imgB, imgB.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)
	return imgA, imgB
}

// TestRunPixelMatch_IgnoreRegionOutOfBounds verifies that ignore regions which
// do not intersect the image at all (silently clipped away by draw.Draw and
// thus masking nothing) are detected and returned as "x,y,w,h" strings, while
// in-bounds and partially clipped regions are not reported.
func TestRunPixelMatch_IgnoreRegionOutOfBounds(t *testing.T) {
	t.Run("out_of_bounds_region_reported", func(t *testing.T) {
		imgA, imgB := newIgnoreRegionTestImages()
		_, _, _, _, outOfBounds, _, _, _, _, partial, err := RunPixelMatch(
			encodePNGBytes(t, imgA), encodePNGBytes(t, imgB),
			0.1, false, false, []Region{{X: 500, Y: 500, W: 100, H: 100}},
		)
		if err != nil {
			t.Fatalf("RunPixelMatch failed: %v", err)
		}
		if len(outOfBounds) != 1 || outOfBounds[0] != "500,500,100,100" {
			t.Errorf("Expected outOfBounds=[500,500,100,100], got %v", outOfBounds)
		}
		// 全く交差しない領域は partially out-of-bounds には含めない (既存の意味を維持)
		if len(partial) != 0 {
			t.Errorf("Expected no partiallyOutOfBounds for non-intersecting region, got %v", partial)
		}
	})

	t.Run("overflowing_region_does_not_mask_entire_image", func(t *testing.T) {
		imgA, imgB := newIgnoreRegionTestImages()
		// x+w が int の最大値を超える値。image.Rect に渡すと正規化で全面マスクになる。
		x := math.MaxInt/2 + 1
		_, _, diffCount, _, outOfBounds, _, _, _, _, _, err := RunPixelMatch(
			encodePNGBytes(t, imgA), encodePNGBytes(t, imgB),
			0.1, false, false, []Region{{X: x, Y: 0, W: x, H: 10}},
		)
		if err != nil {
			t.Fatalf("RunPixelMatch failed: %v", err)
		}
		if diffCount == 0 {
			t.Errorf("Expected remaining diffs (overflow region must not white-out the whole image), got 0")
		}
		if len(outOfBounds) != 1 {
			t.Errorf("Expected overflowing region reported as out-of-bounds, got %v", outOfBounds)
		}
	})

	t.Run("in_bounds_and_partial_regions_not_reported", func(t *testing.T) {
		imgA, imgB := newIgnoreRegionTestImages()
		// "0,0,100,100" は画像内 / "150,150,100,100" は右下が画像外にはみ出すが
		// 一部だけクリップされてマスクは機能するため、いずれも outOfBounds の対象外。
		// はみ出す方だけが partiallyOutOfBounds として返る (Issue #1059)。
		_, _, _, _, outOfBounds, _, _, _, _, partial, err := RunPixelMatch(
			encodePNGBytes(t, imgA), encodePNGBytes(t, imgB),
			0.1, false, false, []Region{{X: 0, Y: 0, W: 100, H: 100}, {X: 150, Y: 150, W: 100, H: 100}},
		)
		if err != nil {
			t.Fatalf("RunPixelMatch failed: %v", err)
		}
		if len(outOfBounds) != 0 {
			t.Errorf("Expected no outOfBounds for in-bounds/partially-clipped regions, got %v", outOfBounds)
		}
		if len(partial) != 1 || partial[0] != "150,150,100,100" {
			t.Errorf("Expected partiallyOutOfBounds=[150,150,100,100], got %v", partial)
		}
	})

	t.Run("region_touching_edge_not_partial", func(t *testing.T) {
		imgA, imgB := newIgnoreRegionTestImages()
		// 右下端ちょうどまで (x+w == 200, y+h == 200) は画像内に収まるため報告しない。
		_, _, _, _, outOfBounds, _, _, _, _, partial, err := RunPixelMatch(
			encodePNGBytes(t, imgA), encodePNGBytes(t, imgB),
			0.1, false, false, []Region{{X: 100, Y: 100, W: 100, H: 100}},
		)
		if err != nil {
			t.Fatalf("RunPixelMatch failed: %v", err)
		}
		if len(outOfBounds) != 0 || len(partial) != 0 {
			t.Errorf("Expected no outOfBounds/partiallyOutOfBounds for region ending at image edge, got %v / %v", outOfBounds, partial)
		}
	})
}

// TestRunPixelMatch_ImageSize verifies that the compared dimensions are
// returned as "WxH" so callers can echo them without reconstructing from
// totalPixels (w*h) alone.
func TestRunPixelMatch_ImageSize(t *testing.T) {
	imgA, imgB := newIgnoreRegionTestImages()
	_, totalPixels, _, _, _, imageSize, _, _, _, _, err := RunPixelMatch(
		encodePNGBytes(t, imgA), encodePNGBytes(t, imgB),
		0.1, false, false, nil,
	)
	if err != nil {
		t.Fatalf("RunPixelMatch failed: %v", err)
	}
	if imageSize != "200x200" {
		t.Errorf("Expected imageSize=200x200, got %q", imageSize)
	}
	if totalPixels != 200*200 {
		t.Errorf("Expected totalPixels=40000, got %d", totalPixels)
	}
}

// TestRunPixelMatch_IdenticalGenerateDiff は同一画像でも generateDiff=true なら
// 差分 PNG を返すこと。pixelmatch の同一画像 fast path は WriteTo を差し替えない
// ため、nil 時は image A の薄いグレースケール (不透明) を自前生成する (Issue #659)。
func TestRunPixelMatch_IdenticalGenerateDiff(t *testing.T) {
	solid := color.RGBA{200, 200, 200, 255}
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	draw.Draw(img, img.Bounds(), &image.Uniform{solid}, image.Point{}, draw.Src)
	pngBytes := encodePNGBytes(t, img)

	_, _, diffCount, diffURI, _, _, regions, regionsTotal, _, _, err := RunPixelMatch(pngBytes, pngBytes, 0.1, true, false, nil)
	if err != nil {
		t.Fatalf("RunPixelMatch failed: %v", err)
	}
	if diffCount != 0 {
		t.Errorf("Expected diffCount=0 for identical images, got %d", diffCount)
	}
	if len(regions) != 0 || regionsTotal != 0 {
		t.Errorf("Expected no diff_regions for identical images, got regions=%v total=%d", regions, regionsTotal)
	}
	if !strings.HasPrefix(diffURI, "data:image/png;base64,") {
		t.Fatalf("Expected PNG data URI for generateDiff=true, got %q", diffURI)
	}

	raw, ok := strings.CutPrefix(diffURI, "data:image/png;base64,")
	if !ok {
		t.Fatalf("Expected data URI prefix, got %q", diffURI)
	}
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		t.Fatalf("Failed to decode diff_image base64: %v", err)
	}
	diffImg, err := png.Decode(bytes.NewReader(decoded))
	if err != nil {
		t.Fatalf("Failed to decode diff_image PNG: %v", err)
	}

	// 単色 RGB(200,200,200) → pixelmatch 既定 alpha=0.1 に不透明ピクセルのアルファ
	// (16-bit 展開で ≒256) を掛けた実効係数 (~0.1) で v=249 の不透明グレー。
	const wantV uint8 = 249
	bounds := diffImg.Bounds()
	if bounds.Dx() != 16 || bounds.Dy() != 16 {
		t.Errorf("Expected 16x16 diff image, got %dx%d", bounds.Dx(), bounds.Dy())
	}
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b, a := diffImg.At(x, y).RGBA()
			r8, g8, b8, a8 := uint8(r>>8), uint8(g>>8), uint8(b>>8), uint8(a>>8)
			if a8 != 255 {
				t.Fatalf("Expected opaque alpha=255 at (%d,%d), got %d", x, y, a8)
			}
			if r8 != wantV || g8 != wantV || b8 != wantV {
				t.Fatalf("Expected solid gray (%d,%d,%d) at (%d,%d), got (%d,%d,%d)",
					wantV, wantV, wantV, x, y, r8, g8, b8)
			}
		}
	}
}

// TestRunPixelMatch_IdenticalGenerateDiffFalse は同一画像 + generateDiff=false で
// 差分画像を生成せず diff_image が空文字のままであること (Issue #1504)。
func TestRunPixelMatch_IdenticalGenerateDiffFalse(t *testing.T) {
	solid := color.RGBA{200, 200, 200, 255}
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	draw.Draw(img, img.Bounds(), &image.Uniform{solid}, image.Point{}, draw.Src)
	pngBytes := encodePNGBytes(t, img)

	_, _, diffCount, diffURI, _, _, regions, regionsTotal, _, _, err := RunPixelMatch(pngBytes, pngBytes, 0.1, false, false, nil)
	if err != nil {
		t.Fatalf("RunPixelMatch failed: %v", err)
	}
	if diffCount != 0 {
		t.Errorf("Expected diffCount=0 for identical images, got %d", diffCount)
	}
	if diffURI != "" {
		t.Errorf("Expected empty diff URI for generateDiff=false, got %q", diffURI)
	}
	if len(regions) != 0 || regionsTotal != 0 {
		t.Errorf("Expected no diff_regions for identical images, got regions=%v total=%d", regions, regionsTotal)
	}
}

// TestFadedGrayscaleFromImage_MatchesPixelmatch は fadedGrayscaleFromImage が
// pixelmatch の一致ピクセル描画と同じ式であることを、WriteTo が返す実際の一致
// ピクセルと突き合わせて固定する (Issue #659)。不透明だけでなく半透明・完全透明も
// 含める。pixelmatch は一致ピクセルを blend(y, (alpha/255)*a) で描くため、
// 不透明ピクセルの実効係数は alpha/255 ではなく約 0.1 になる。
func TestFadedGrayscaleFromImage_MatchesPixelmatch(t *testing.T) {
	cases := []struct {
		name string
		c    color.NRGBA
	}{
		{"opaque_gray", color.NRGBA{R: 200, G: 200, B: 200, A: 255}},
		{"opaque_black", color.NRGBA{R: 0, G: 0, B: 0, A: 255}},
		{"opaque_saturated", color.NRGBA{R: 12, G: 240, B: 33, A: 255}},
		{"semi_transparent", color.NRGBA{R: 12, G: 240, B: 33, A: 128}},
		{"fully_transparent", color.NRGBA{R: 0, G: 0, B: 0, A: 0}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
			draw.Draw(img, img.Bounds(), &image.Uniform{tc.c}, image.Point{}, draw.Src)

			// 1 ピクセルだけ変えて isIdentical の fast path を外し、pixelmatch に
			// 一致ピクセルを描かせる。
			other := image.NewNRGBA(img.Bounds())
			draw.Draw(other, other.Bounds(), &image.Uniform{tc.c}, image.Point{}, draw.Src)
			other.SetNRGBA(0, 0, color.NRGBA{R: 255 - tc.c.R, G: tc.c.G, B: tc.c.B, A: 255})

			var want image.Image
			if _, err := pixelmatch.MatchPixel(img, other, pixelmatch.WriteTo(&want)); err != nil {
				t.Fatalf("pixelmatch.MatchPixel failed: %v", err)
			}
			if want == nil {
				t.Fatal("Expected pixelmatch to fill the diff image")
			}

			got := fadedGrayscaleFromImage(img)
			bounds := got.Bounds()
			for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
				for x := bounds.Min.X; x < bounds.Max.X; x++ {
					if x == 0 && y == 0 {
						continue // 差分ピクセルは pixelmatch が赤で描く
					}
					gr, gg, gb, ga := got.At(x, y).RGBA()
					wr, wg, wb, wa := want.At(x, y).RGBA()
					if gr != wr || gg != wg || gb != wb {
						t.Fatalf("pixel (%d,%d): faded = (%d,%d,%d), pixelmatch = (%d,%d,%d)",
							x, y, gr>>8, gg>>8, gb>>8, wr>>8, wg>>8, wb>>8)
					}
					if ga != 0xffff || wa != 0xffff {
						t.Fatalf("pixel (%d,%d): expected opaque match, got faded a=%d pixelmatch a=%d",
							x, y, ga>>8, wa>>8)
					}
				}
			}
		})
	}
}

// TestRunPixelMatch_UniformImageWarnings は差分 0 かつ両画像が単色ベタ塗りのとき
// status / match_rate は変えず warnings で空洞比較を通知することを検証する
// (Issue #227)。
func TestRunPixelMatch_UniformImageWarnings(t *testing.T) {
	white := color.RGBA{255, 255, 255, 255}
	black := color.RGBA{0, 0, 0, 255}

	t.Run("identical_white_pair_warns", func(t *testing.T) {
		img := image.NewRGBA(image.Rect(0, 0, 16, 16))
		draw.Draw(img, img.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)
		pngBytes := encodePNGBytes(t, img)

		matchRate, _, diffCount, _, _, _, _, _, warnings, _, err := RunPixelMatch(pngBytes, pngBytes, 0.1, false, false, nil)
		if err != nil {
			t.Fatalf("RunPixelMatch failed: %v", err)
		}
		if diffCount != 0 || matchRate != 100 {
			t.Errorf("Expected diffCount=0 matchRate=100 (status/match_rate unchanged), got diffCount=%d matchRate=%v", diffCount, matchRate)
		}
		if len(warnings) != 1 || warnings[0] != degenerateStrictUniformWarning {
			t.Errorf("Expected uniform warning, got %v", warnings)
		}
	})

	t.Run("transparent_pair_composited_on_white_warns", func(t *testing.T) {
		img := image.NewRGBA(image.Rect(0, 0, 16, 16))
		pngBytes := encodePNGBytes(t, img)

		_, _, diffCount, _, _, _, _, _, warnings, _, err := RunPixelMatch(pngBytes, pngBytes, 0.1, false, false, nil)
		if err != nil {
			t.Fatalf("RunPixelMatch failed: %v", err)
		}
		if diffCount != 0 {
			t.Errorf("Expected diffCount=0 for identical transparent images, got %d", diffCount)
		}
		if len(warnings) != 1 || warnings[0] != degenerateStrictUniformWarning {
			t.Errorf("Expected uniform warning after white compositing, got %v", warnings)
		}
	})

	t.Run("full_ignore_region_mask_warns", func(t *testing.T) {
		imgA := image.NewRGBA(image.Rect(0, 0, 20, 20))
		draw.Draw(imgA, image.Rect(0, 0, 10, 20), &image.Uniform{white}, image.Point{}, draw.Src)
		draw.Draw(imgA, image.Rect(10, 0, 20, 20), &image.Uniform{black}, image.Point{}, draw.Src)
		imgB := image.NewRGBA(image.Rect(0, 0, 20, 20))
		draw.Draw(imgB, imgB.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)

		_, _, diffCount, _, _, _, _, _, warnings, _, err := RunPixelMatch(
			encodePNGBytes(t, imgA), encodePNGBytes(t, imgB),
			0.1, false, false, []Region{{X: 0, Y: 0, W: 20, H: 20}},
		)
		if err != nil {
			t.Fatalf("RunPixelMatch failed: %v", err)
		}
		if diffCount != 0 {
			t.Errorf("Expected diffCount=0 after full-image ignore_region, got %d", diffCount)
		}
		wantCoverage := ignoreRegionCoverageWarning(400, 400)
		if len(warnings) != 2 || warnings[0] != degenerateStrictUniformWarning || warnings[1] != wantCoverage {
			t.Errorf("Expected uniform and coverage warnings after over-broad ignore_region, got %v", warnings)
		}
	})

	t.Run("non_uniform_identical_pair_no_warnings", func(t *testing.T) {
		img := image.NewRGBA(image.Rect(0, 0, 32, 32))
		draw.Draw(img, image.Rect(0, 0, 16, 32), &image.Uniform{white}, image.Point{}, draw.Src)
		draw.Draw(img, image.Rect(16, 0, 32, 32), &image.Uniform{black}, image.Point{}, draw.Src)
		pngBytes := encodePNGBytes(t, img)

		_, _, diffCount, _, _, _, _, _, warnings, _, err := RunPixelMatch(pngBytes, pngBytes, 0.1, false, false, nil)
		if err != nil {
			t.Fatalf("RunPixelMatch failed: %v", err)
		}
		if diffCount != 0 {
			t.Errorf("Expected diffCount=0 for identical non-uniform images, got %d", diffCount)
		}
		if len(warnings) != 0 {
			t.Errorf("Expected no warnings for non-uniform pair, got %v", warnings)
		}
	})
}

// TestRunPixelMatch_IgnoreRegionCoverageWarning は ignore_region の被覆面積合計が
// 画像の 50% 以上のとき、非一様な同一ペアの success でも warnings で通知することを
// 検証する (Issue #1055)。
func TestRunPixelMatch_IgnoreRegionCoverageWarning(t *testing.T) {
	white := color.RGBA{255, 255, 255, 255}
	black := color.RGBA{0, 0, 0, 255}
	// 20x20 の左半分白・右半分黒。どの行も非一様なので、マスクの残りが 1 行でも
	// 単色警告 (degenerateStrictUniformWarning) は出ない。
	img := image.NewRGBA(image.Rect(0, 0, 20, 20))
	draw.Draw(img, image.Rect(0, 0, 10, 20), &image.Uniform{white}, image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(10, 0, 20, 20), &image.Uniform{black}, image.Point{}, draw.Src)
	pngBytes := encodePNGBytes(t, img)

	cases := []struct {
		name    string
		regions []Region
		want    []string
	}{
		{"covers_90_percent_warns", []Region{{X: 0, Y: 0, W: 20, H: 18}},
			[]string{"ignore_region masks up to about 90% of the image (upper bound: overlapping regions are counted twice); the remaining pixels may not prove layout fidelity"}},
		{"exactly_50_percent_warns", []Region{{X: 0, Y: 0, W: 20, H: 10}},
			[]string{"ignore_region masks up to about 50% of the image (upper bound: overlapping regions are counted twice); the remaining pixels may not prove layout fidelity"}},
		{"just_below_50_percent_no_warning", []Region{{X: 0, Y: 0, W: 20, H: 9}, {X: 0, Y: 9, W: 19, H: 1}}, nil},
		{"small_region_no_warning", []Region{{X: 0, Y: 0, W: 5, H: 5}}, nil},
		{"clipped_to_image_area", []Region{{X: 0, Y: 10, W: 20, H: 1000}},
			[]string{"ignore_region masks up to about 50% of the image (upper bound: overlapping regions are counted twice); the remaining pixels may not prove layout fidelity"}},
		{"overlap_counted_twice_capped_at_100", []Region{{X: 0, Y: 0, W: 20, H: 19}, {X: 0, Y: 0, W: 20, H: 19}},
			[]string{"ignore_region masks up to about 100% of the image (upper bound: overlapping regions are counted twice); the remaining pixels may not prove layout fidelity"}},
		{"out_of_bounds_not_counted", []Region{{X: 100, Y: 100, W: 50, H: 50}}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			matchRate, _, diffCount, _, _, _, _, _, warnings, _, err := RunPixelMatch(pngBytes, pngBytes, 0.1, false, false, tc.regions)
			if err != nil {
				t.Fatalf("RunPixelMatch failed: %v", err)
			}
			if diffCount != 0 || matchRate != 100 {
				t.Errorf("Expected diffCount=0 matchRate=100 (status/match_rate unchanged), got diffCount=%d matchRate=%v", diffCount, matchRate)
			}
			if !reflect.DeepEqual(warnings, tc.want) {
				t.Errorf("warnings = %q, want %q", warnings, tc.want)
			}
		})
	}
}

// TestCalculateLayoutSimilarityWithDiff_IgnoreRegionOutOfBounds verifies the
// same out-of-bounds detection for the perceptual (aHash) comparison path.
// 両画像の寸法が異なる場合は、いずれかの画像で範囲外の領域も報告される
// (片方の画像でしかマスクされず除外が完全には効かないため)。
func TestCalculateLayoutSimilarityWithDiff_IgnoreRegionOutOfBounds(t *testing.T) {
	white := color.RGBA{255, 255, 255, 255}
	imgA := image.NewRGBA(image.Rect(0, 0, 100, 100)) // 100x100
	draw.Draw(imgA, imgA.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)
	imgB := image.NewRGBA(image.Rect(0, 0, 200, 200)) // 200x200
	draw.Draw(imgB, imgB.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)

	// 両画像とも範囲外の領域は報告される
	_, _, _, outOfBounds, _, _, _, _, err := CalculateLayoutSimilarityWithDiff(imgA, imgB, false, []Region{{X: 500, Y: 500, W: 100, H: 100}})
	if err != nil {
		t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
	}
	if len(outOfBounds) != 1 || outOfBounds[0] != "500,500,100,100" {
		t.Errorf("Expected outOfBounds=[500,500,100,100], got %v", outOfBounds)
	}

	// 範囲内の領域は報告されない
	_, _, _, outOfBounds, _, _, _, _, err = CalculateLayoutSimilarityWithDiff(imgA, imgB, false, []Region{{X: 0, Y: 0, W: 100, H: 100}})
	if err != nil {
		t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
	}
	if len(outOfBounds) != 0 {
		t.Errorf("Expected no outOfBounds for in-bounds region, got %v", outOfBounds)
	}

	// 範囲内の領域は partially out-of-bounds にも報告されない
	_, _, _, _, _, _, _, partial, err := CalculateLayoutSimilarityWithDiff(imgA, imgB, false, []Region{{X: 0, Y: 0, W: 100, H: 100}})
	if err != nil {
		t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
	}
	if len(partial) != 0 {
		t.Errorf("Expected no partiallyOutOfBounds for in-bounds region, got %v", partial)
	}

	// 画像A (100x100) からだけ一部はみ出す領域は partially out-of-bounds として報告される (Issue #1059)
	_, _, _, outOfBounds, _, _, _, partial, err = CalculateLayoutSimilarityWithDiff(imgA, imgB, false, []Region{{X: 50, Y: 50, W: 100, H: 100}})
	if err != nil {
		t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
	}
	if len(outOfBounds) != 0 {
		t.Errorf("Expected no outOfBounds for partially clipped region, got %v", outOfBounds)
	}
	if len(partial) != 1 || partial[0] != "50,50,100,100" {
		t.Errorf("Expected partiallyOutOfBounds=[50,50,100,100], got %v", partial)
	}

	// 画像B (200x200) には範囲内だが画像A (100x100) では範囲外の領域も報告される
	_, _, _, outOfBounds, _, _, _, _, err = CalculateLayoutSimilarityWithDiff(imgA, imgB, false, []Region{{X: 150, Y: 150, W: 50, H: 50}})
	if err != nil {
		t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
	}
	if len(outOfBounds) != 1 || outOfBounds[0] != "150,150,50,50" {
		t.Errorf("Expected outOfBounds=[150,150,50,50] (out of bounds only for image A), got %v", outOfBounds)
	}
}

// TestCalculateLayoutSimilarityWithDiff_UniformImageWarning verifies that
// uniform (solid-color) images are detected and reported as warnings while the
// match rate itself is left unchanged. aHash は各画像自身の平均輝度で2値化
// するため、一様 (ベタ塗り) 画像は全セルが同一ビットになり、全面白 vs 全面黒
// でも diffBits=0 → 一致率100% となる。status/match_rate は変えずに警告で
// 呼び出し側に気付かせる (Issue #131)。
func TestCalculateLayoutSimilarityWithDiff_UniformImageWarning(t *testing.T) {
	white := color.RGBA{255, 255, 255, 255}
	black := color.RGBA{0, 0, 0, 255}

	t.Run("solid_white_vs_solid_black_warns_both", func(t *testing.T) {
		imgA := image.NewRGBA(image.Rect(0, 0, 100, 100))
		draw.Draw(imgA, imgA.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)
		imgB := image.NewRGBA(image.Rect(0, 0, 100, 100))
		draw.Draw(imgB, imgB.Bounds(), &image.Uniform{black}, image.Point{}, draw.Src)

		matchRate, _, _, _, warnings, _, _, _, err := CalculateLayoutSimilarityWithDiff(imgA, imgB, false, nil)
		if err != nil {
			t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
		}
		// 挙動は変えない: aHash が退化するため全面白 vs 全面黒でも一致率100%のまま
		if matchRate != 100 {
			t.Errorf("Expected matchRate=100 (status/match_rate unchanged), got %v", matchRate)
		}
		// 両画像とも一様のため、A/B それぞれの警告が返る
		want := []string{
			"degenerate aHash: image A is uniform; perceptual match may be unreliable",
			"degenerate aHash: image B is uniform; perceptual match may be unreliable",
		}
		if len(warnings) != 2 || warnings[0] != want[0] || warnings[1] != want[1] {
			t.Errorf("Expected warnings=%v, got %v", want, warnings)
		}
	})

	t.Run("uniform_A_only_warns_A", func(t *testing.T) {
		// A: 全面白 (一様) / B: 左白・右黒 (非一様)
		imgA := image.NewRGBA(image.Rect(0, 0, 100, 100))
		draw.Draw(imgA, imgA.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)
		imgB := image.NewRGBA(image.Rect(0, 0, 100, 100))
		draw.Draw(imgB, image.Rect(0, 0, 50, 100), &image.Uniform{white}, image.Point{}, draw.Src)
		draw.Draw(imgB, image.Rect(50, 0, 100, 100), &image.Uniform{black}, image.Point{}, draw.Src)

		_, _, _, _, warnings, _, _, _, err := CalculateLayoutSimilarityWithDiff(imgA, imgB, false, nil)
		if err != nil {
			t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
		}
		if len(warnings) != 1 || warnings[0] != "degenerate aHash: image A is uniform; perceptual match may be unreliable" {
			t.Errorf("Expected only image A warning, got %v", warnings)
		}
	})

	t.Run("non_uniform_pair_no_warnings", func(t *testing.T) {
		// 左右分割 (A) vs 上下分割 (B) の通常の明暗パターンを持つペアは警告されない
		imgA := image.NewRGBA(image.Rect(0, 0, 100, 100))
		draw.Draw(imgA, image.Rect(0, 0, 50, 100), &image.Uniform{white}, image.Point{}, draw.Src)
		draw.Draw(imgA, image.Rect(50, 0, 100, 100), &image.Uniform{black}, image.Point{}, draw.Src)
		imgB := image.NewRGBA(image.Rect(0, 0, 100, 100))
		draw.Draw(imgB, image.Rect(0, 0, 100, 50), &image.Uniform{white}, image.Point{}, draw.Src)
		draw.Draw(imgB, image.Rect(0, 50, 100, 100), &image.Uniform{black}, image.Point{}, draw.Src)

		_, _, _, _, warnings, _, _, _, err := CalculateLayoutSimilarityWithDiff(imgA, imgB, false, nil)
		if err != nil {
			t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
		}
		if len(warnings) != 0 {
			t.Errorf("Expected no warnings for non-uniform pair, got %v", warnings)
		}
	})
}

// TestCalculateLayoutSimilarityWithDiff_AspectRatioMismatchWarning verifies that
// pairs whose aspect ratios (w/h) differ by more than 2.0 are reported in
// warnings while match_rate is left unchanged. perceptual は各画像を独立に
// 16x16 へ引き伸ばすため、幾何が大きく違うペアでも明暗パターンが似ていれば
// 高一致率になる。status/match_rate は変えずに警告で気付かせる (Issue #199)。
func TestCalculateLayoutSimilarityWithDiff_AspectRatioMismatchWarning(t *testing.T) {
	white := color.RGBA{255, 255, 255, 255}
	black := color.RGBA{0, 0, 0, 255}

	// 左右分割の非一様パターンを塗り、一様画像警告と混ざらないようにする。
	splitLR := func(w, h int) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(img, image.Rect(0, 0, w/2, h), &image.Uniform{white}, image.Point{}, draw.Src)
		draw.Draw(img, image.Rect(w/2, 0, w, h), &image.Uniform{black}, image.Point{}, draw.Src)
		return img
	}

	t.Run("mismatched_aspect_warns", func(t *testing.T) {
		imgA := splitLR(100, 100)  // aspect 1.00
		imgB := splitLR(1000, 100) // aspect 10.00
		_, _, _, _, warnings, _, _, _, err := CalculateLayoutSimilarityWithDiff(imgA, imgB, false, nil)
		if err != nil {
			t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
		}
		want := "aspect ratio mismatch: image A is 100x100 (aspect 1.00), image B is 1000x100 (aspect 10.00); perceptual comparison stretches both to 16x16"
		found := false
		for _, w := range warnings {
			if w == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("Expected warnings to contain %q, got %v", want, warnings)
		}
	})

	t.Run("same_aspect_no_warning", func(t *testing.T) {
		imgA := splitLR(100, 100) // aspect 1.00
		imgB := splitLR(200, 200) // aspect 1.00
		_, _, _, _, warnings, _, _, _, err := CalculateLayoutSimilarityWithDiff(imgA, imgB, false, nil)
		if err != nil {
			t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
		}
		for _, w := range warnings {
			if strings.Contains(w, "aspect ratio mismatch") {
				t.Errorf("Expected no aspect ratio warning for same-aspect pair, got %v", warnings)
			}
		}
	})
}

// TestCalculateLayoutSimilarityWithDiff_TransparentCompositesOntoWhite verifies
// that fully transparent pixels are composited onto white before aHash
// (Issue #168)。RGBA() は premultiplied 値を返すため透過部分をそのまま輝度化
// すると RGB=0（黒）になり、白背景の Web スクショと大規模な誤不一致になる。
// aHash は各画像自身の平均輝度で2値化するため、全面透過 vs 全面白のような
// 一様なペアは合成の有無にかかわらず全セルが同一ビット (diffBits=0) になり
// 回帰を検出できない。そこで非一様な内容で検証する: 「透過背景＋右半分に黒
// 矩形」vs「白背景＋同じ黒矩形」は、白合成されていれば 100% 一致し、合成が
// 壊れて透過が黒として扱われると透過側がほぼ全面黒になって約半分のセルが
// 不一致になる。
func TestCalculateLayoutSimilarityWithDiff_TransparentCompositesOntoWhite(t *testing.T) {
	black := color.RGBA{0, 0, 0, 255}
	white := color.RGBA{255, 255, 255, 255}

	// A: 透過背景 + 右半分に黒矩形 (Figma の背景透過書き出しを模擬)。
	// NewRGBA はゼロ初期化のため、矩形を描いていない左半分は全面透過のまま。
	imgA := image.NewRGBA(image.Rect(0, 0, 64, 64))
	draw.Draw(imgA, image.Rect(32, 0, 64, 64), &image.Uniform{black}, image.Point{}, draw.Src)

	// B: 白背景 + 同じ黒矩形 (不透明な Web スクショ)。
	imgB := image.NewRGBA(image.Rect(0, 0, 64, 64))
	draw.Draw(imgB, imgB.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)
	draw.Draw(imgB, image.Rect(32, 0, 64, 64), &image.Uniform{black}, image.Point{}, draw.Src)

	matchRate, diffBits, _, _, _, _, _, _, err := CalculateLayoutSimilarityWithDiff(imgA, imgB, false, nil)
	if err != nil {
		t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
	}
	if matchRate != 100 {
		t.Errorf("Expected matchRate=100 (transparent-bg content vs white-bg content after white compositing), got %v", matchRate)
	}
	if diffBits != 0 {
		t.Errorf("Expected diffBits=0, got %d", diffBits)
	}
}

// TestCalculateLayoutSimilarityWithDiff_DiffBits verifies that the number of
// differing aHash cells (diffBits) is returned alongside the match rate so
// callers can report it as "N of 256 blocks differ" (Issue #141)。
// 左右分割 (A) vs 上下分割 (B) のペアは 16x16 グリッドで不一致セルが
// 右上・左下の 2 象限 = ちょうど 128 個になる。
func TestCalculateLayoutSimilarityWithDiff_DiffBits(t *testing.T) {
	white := color.RGBA{255, 255, 255, 255}
	black := color.RGBA{0, 0, 0, 255}

	// A: 左白・右黒 / B: 上白・下黒
	imgA := image.NewRGBA(image.Rect(0, 0, 200, 200))
	draw.Draw(imgA, image.Rect(0, 0, 100, 200), &image.Uniform{white}, image.Point{}, draw.Src)
	draw.Draw(imgA, image.Rect(100, 0, 200, 200), &image.Uniform{black}, image.Point{}, draw.Src)
	imgB := image.NewRGBA(image.Rect(0, 0, 200, 200))
	draw.Draw(imgB, image.Rect(0, 0, 200, 100), &image.Uniform{white}, image.Point{}, draw.Src)
	draw.Draw(imgB, image.Rect(0, 100, 200, 200), &image.Uniform{black}, image.Point{}, draw.Src)

	matchRate, diffBits, _, _, _, _, _, _, err := CalculateLayoutSimilarityWithDiff(imgA, imgB, false, nil)
	if err != nil {
		t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
	}
	if diffBits != 128 {
		t.Errorf("Expected diffBits=128 (half of 256 cells differ), got %d", diffBits)
	}
	if matchRate != 50 {
		t.Errorf("Expected matchRate=50 ((256-128)/256), got %v", matchRate)
	}

	// 同一画像同士は全セル一致のため diffBits=0
	_, diffBits, _, _, _, _, _, _, err = CalculateLayoutSimilarityWithDiff(imgA, imgA, false, nil)
	if err != nil {
		t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
	}
	if diffBits != 0 {
		t.Errorf("Expected diffBits=0 for identical images, got %d", diffBits)
	}
}

// TestCalculateLayoutSimilarityWithDiff_DiffCells verifies that mismatched
// aHash cells are returned as 16x16 grid coordinates in row-major order, even
// when generateDiff is false (Issue #186)。左右分割 vs 上下分割は右上・左下
// の 2 象限 = 128 セルが不一致になる。
func TestCalculateLayoutSimilarityWithDiff_DiffCells(t *testing.T) {
	white := color.RGBA{255, 255, 255, 255}
	black := color.RGBA{0, 0, 0, 255}

	imgA := image.NewRGBA(image.Rect(0, 0, 200, 200))
	draw.Draw(imgA, image.Rect(0, 0, 100, 200), &image.Uniform{white}, image.Point{}, draw.Src)
	draw.Draw(imgA, image.Rect(100, 0, 200, 200), &image.Uniform{black}, image.Point{}, draw.Src)
	imgB := image.NewRGBA(image.Rect(0, 0, 200, 200))
	draw.Draw(imgB, image.Rect(0, 0, 200, 100), &image.Uniform{white}, image.Point{}, draw.Src)
	draw.Draw(imgB, image.Rect(0, 100, 200, 200), &image.Uniform{black}, image.Point{}, draw.Src)

	_, diffBits, _, _, _, diffCells, _, _, err := CalculateLayoutSimilarityWithDiff(imgA, imgB, false, nil)
	if err != nil {
		t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
	}
	want := expectedLeftRightVsTopBottomDiffCells()
	if diffBits != len(want) {
		t.Errorf("Expected diffBits=%d, got %d", len(want), diffBits)
	}
	if len(diffCells) != len(want) {
		t.Fatalf("Expected %d diffCells, got %d", len(want), len(diffCells))
	}
	for i, cell := range diffCells {
		if cell != want[i] {
			t.Errorf("diffCells[%d]=%v, want %v", i, cell, want[i])
			break
		}
	}

	_, _, _, _, _, sameCells, _, _, err := CalculateLayoutSimilarityWithDiff(imgA, imgA, false, nil)
	if err != nil {
		t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
	}
	if len(sameCells) != 0 {
		t.Errorf("Expected no diffCells for identical images, got %v", sameCells)
	}
}

// TestCalculateLayoutSimilarityWithDiff_DiffRegion verifies that mismatched
// aHash cells are reported as one image-A pixel bounding box "x,y,w,h"
// (Issue #253)。16x16 画像で左上 1 セルだけ不一致なら画素 [0,1)×[0,1)。
func TestCalculateLayoutSimilarityWithDiff_DiffRegion(t *testing.T) {
	white := color.RGBA{255, 255, 255, 255}
	black := color.RGBA{0, 0, 0, 255}

	imgA := image.NewRGBA(image.Rect(0, 0, 16, 16))
	draw.Draw(imgA, imgA.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)
	imgA.Set(0, 0, black)
	imgB := image.NewRGBA(image.Rect(0, 0, 16, 16))
	draw.Draw(imgB, imgB.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)

	_, diffBits, _, _, _, _, diffRegion, _, err := CalculateLayoutSimilarityWithDiff(imgA, imgB, false, nil)
	if err != nil {
		t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
	}
	if diffBits != 1 {
		t.Fatalf("Expected diffBits=1 (top-left cell), got %d", diffBits)
	}
	if diffRegion != "0,0,1,1" {
		t.Errorf("Expected diffRegion=0,0,1,1, got %q", diffRegion)
	}

	_, _, _, _, _, _, sameRegion, _, err := CalculateLayoutSimilarityWithDiff(imgA, imgA, false, nil)
	if err != nil {
		t.Fatalf("CalculateLayoutSimilarityWithDiff failed: %v", err)
	}
	if sameRegion != "" {
		t.Errorf("Expected empty diffRegion for identical images, got %q", sameRegion)
	}
}

func expectedLeftRightVsTopBottomDiffCells() []DiffCell {
	var cells []DiffCell
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			bitA := x < 8 // left half white
			bitB := y < 8 // top half white
			if bitA != bitB {
				cells = append(cells, DiffCell{GridX: x, GridY: y})
			}
		}
	}
	return cells
}

// TestMaxImageDimensionLimit verifies that images whose width or height
// exceeds maxImageDimension are rejected with an explicit, actionable error
// instead of being processed. 巨大または圧縮爆弾的な画像は image.Decode だけでも
// 数百MB〜数GB を確保し、maskRegions の RGBA コピーや pixelmatch の差分画像で
// 追加確保されるため、長時間稼働する MCP サーバープロセスが OOM で落ちない
// よう修復可能なエラーとして弾く (Issue #158)。
func TestMaxImageDimensionLimit(t *testing.T) {
	// strict モード: 上限を 1px 超える 8193x1 の PNG はエラーになる
	t.Run("RunPixelMatch_rejects_oversized", func(t *testing.T) {
		img := image.NewRGBA(image.Rect(0, 0, maxImageDimension+1, 1))
		_, _, _, _, _, _, _, _, _, _, err := RunPixelMatch(
			encodePNGBytes(t, img), encodePNGBytes(t, img),
			0.1, false, false, nil,
		)
		if err == nil {
			t.Fatal("Expected an error for an oversized image (8193x1), got nil")
		}
		want := wantHeaderSizeError("image A", maxImageDimension+1, 1)
		if err.Error() != want {
			t.Errorf("Expected error %q, got %q", want, err.Error())
		}
	})

	// strict モード: 上限ピッタリ (8192x1) はエラーにならない (実用画像を弾かない)
	t.Run("RunPixelMatch_allows_max_dimension", func(t *testing.T) {
		img := image.NewRGBA(image.Rect(0, 0, maxImageDimension, 1))
		_, _, diffCount, _, _, _, _, _, _, _, err := RunPixelMatch(
			encodePNGBytes(t, img), encodePNGBytes(t, img),
			0.1, false, false, nil,
		)
		if err != nil {
			t.Fatalf("RunPixelMatch failed for a %dx1 image: %v", maxImageDimension, err)
		}
		if diffCount != 0 {
			t.Errorf("Expected diffCount=0 for identical images, got %d", diffCount)
		}
	})

	// perceptual モード: 幅・高さのいずれかが上限を超えたら A/B それぞれエラーになる
	t.Run("CalculateLayoutSimilarityWithDiff_rejects_oversized", func(t *testing.T) {
		oversized := image.NewRGBA(image.Rect(0, 0, 1, maxImageDimension+1))
		small := image.NewRGBA(image.Rect(0, 0, 100, 100))

		_, _, _, _, _, _, _, _, err := CalculateLayoutSimilarityWithDiff(oversized, small, false, nil)
		if err == nil {
			t.Fatal("Expected an error for oversized image A (1x8193), got nil")
		}
		wantA := fmt.Sprintf("image A is 1x%d; maximum supported dimension is %d, resize the images before comparison", maxImageDimension+1, maxImageDimension)
		if err.Error() != wantA {
			t.Errorf("Expected error %q, got %q", wantA, err.Error())
		}

		_, _, _, _, _, _, _, _, err = CalculateLayoutSimilarityWithDiff(small, oversized, false, nil)
		if err == nil {
			t.Fatal("Expected an error for oversized image B (1x8193), got nil")
		}
		wantB := fmt.Sprintf("image B is 1x%d; maximum supported dimension is %d, resize the images before comparison", maxImageDimension+1, maxImageDimension)
		if err.Error() != wantB {
			t.Errorf("Expected error %q, got %q", wantB, err.Error())
		}
	})
}

// strict と perceptual の両モードで共有される対応フォーマットヒント (Issue #122)。
const supportedImageFormatsHint = "(supported: PNG, JPEG, GIF, WebP; SVG and animated WebP are not supported)"

// TestRunPixelMatch_DecodeErrorListsSupportedFormats verifies that undecodable
// input (empty bytes or a text payload) reports the formats callers can retry
// with, matching the self-repair pattern used for unknown comparison modes.
func TestRunPixelMatch_DecodeErrorListsSupportedFormats(t *testing.T) {
	valid := encodePNGBytes(t, image.NewRGBA(image.Rect(0, 0, 2, 2)))

	t.Run("empty_design_bytes", func(t *testing.T) {
		_, _, _, _, _, _, _, _, _, _, err := RunPixelMatch(nil, valid, 0.1, false, false, nil)
		if err == nil {
			t.Fatal("Expected decode error for empty design image bytes, got nil")
		}
		if !strings.Contains(err.Error(), "failed to decode image A") {
			t.Errorf("Expected design-image decode prefix, got %q", err.Error())
		}
		if !strings.Contains(err.Error(), supportedImageFormatsHint) {
			t.Errorf("Expected supported-formats hint, got %q", err.Error())
		}
	})

	t.Run("text_web_screenshot", func(t *testing.T) {
		_, _, _, _, _, _, _, _, _, _, err := RunPixelMatch(valid, []byte("this is not an image"), 0.1, false, false, nil)
		if err == nil {
			t.Fatal("Expected decode error for text web screenshot bytes, got nil")
		}
		if !strings.Contains(err.Error(), "failed to decode image B") {
			t.Errorf("Expected web-screenshot decode prefix, got %q", err.Error())
		}
		if !strings.Contains(err.Error(), supportedImageFormatsHint) {
			t.Errorf("Expected supported-formats hint, got %q", err.Error())
		}
	})
}

// TestCollectDiffRegions verifies 4-neighborhood components, yellow AA exclusion,
// ranking by pixel count, and the max-10 cap (Issue #187).
func TestCollectDiffRegions(t *testing.T) {
	red := color.RGBA{255, 0, 0, 255}
	yellow := color.RGBA{255, 255, 0, 255}
	gray := color.RGBA{200, 200, 200, 255}

	t.Run("yellow_excluded_and_4_neighborhood", func(t *testing.T) {
		img := image.NewRGBA(image.Rect(0, 0, 8, 8))
		draw.Draw(img, img.Bounds(), &image.Uniform{gray}, image.Point{}, draw.Src)
		img.SetRGBA(1, 1, red)
		img.SetRGBA(2, 2, red) // 斜めのみ接続 → 別成分
		img.SetRGBA(4, 1, yellow)

		got, total := collectDiffRegions(img)
		if len(got) != 2 || total != 2 {
			t.Fatalf("Expected 2 red 4-neighborhood regions (yellow ignored), got %v total=%d", got, total)
		}
		for _, r := range got {
			if r.W != 1 || r.H != 1 || r.DiffPixels != 1 {
				t.Errorf("Expected 1x1 regions, got %+v", r)
			}
		}
	})

	t.Run("ranked_by_diff_pixels_capped_at_10", func(t *testing.T) {
		img := image.NewRGBA(image.Rect(0, 0, 40, 4))
		draw.Draw(img, img.Bounds(), &image.Uniform{gray}, image.Point{}, draw.Src)
		// 11 個の孤立した赤ピクセル列 (1 行目、偶数列)。11 件目は捨てられる。
		for i := 0; i < 11; i++ {
			img.SetRGBA(i*2, 0, red)
		}
		// より大きい成分を (0,2)-(4,2) に置き、先頭になることを確認する。
		for x := 0; x < 5; x++ {
			img.SetRGBA(x, 2, red)
		}

		got, total := collectDiffRegions(img)
		if len(got) != maxDiffRegions {
			t.Fatalf("Expected %d regions, got %d: %v", maxDiffRegions, len(got), got)
		}
		// 11 孤立 + 1 大成分 = 12。応答側の diff_region_count と同じ切り詰め前総数 (Issue #918)。
		if total != 12 {
			t.Fatalf("Expected total 12 before cap, got %d", total)
		}
		if got[0] != (DiffRegion{X: 0, Y: 2, W: 5, H: 1, DiffPixels: 5}) {
			t.Errorf("Expected largest region first, got %+v", got[0])
		}
	})

	// 画素単位のスタックへ戻ると、確保量がマスク (1 画素 1 バイト) を大きく超える。
	t.Run("whole_image_without_per_pixel_stack", func(t *testing.T) {
		const w, h = 1000, 1000
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(img, img.Bounds(), &image.Uniform{red}, image.Point{}, draw.Src)

		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		got, total := collectDiffRegions(img)
		runtime.ReadMemStats(&after)

		want := []DiffRegion{{X: 0, Y: 0, W: w, H: h, DiffPixels: w * h}}
		if !reflect.DeepEqual(got, want) || total != 1 {
			t.Errorf("got %v total=%d, want %v total=1", got, total, want)
		}
		if allocated := after.TotalAlloc - before.TotalAlloc; allocated > w*h+64<<10 {
			t.Errorf("allocated %d bytes for %d pixels", allocated, w*h)
		}
	})

	t.Run("random_images_match_per_pixel_flood_fill", func(t *testing.T) {
		rng := rand.New(rand.NewSource(1))
		for i := 0; i < 2000; i++ {
			w, h := 1+rng.Intn(16), 1+rng.Intn(16)
			density := rng.Float64()
			img := image.NewRGBA(image.Rect(0, 0, w, h))
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					if rng.Float64() < density {
						img.SetRGBA(x, y, red)
					}
				}
			}

			got, total := collectDiffRegions(img)
			want, wantTotal := floodFillDiffRegions(img)
			if !reflect.DeepEqual(got, want) || total != wantTotal {
				t.Fatalf("image %d (%dx%d): got %v total=%d, want %v total=%d", i, w, h, got, total, want, wantTotal)
			}
		}
	})
}

// floodFillDiffRegions は collectDiffRegions と突き合わせるための素朴な画素単位の実装。
func floodFillDiffRegions(img *image.RGBA) ([]DiffRegion, int) {
	seen := map[image.Point]bool{}
	isRed := func(p image.Point) bool {
		return p.In(img.Bounds()) && isPixelmatchDiffColor(img.At(p.X, p.Y))
	}
	var regions []DiffRegion
	for y := 0; y < img.Bounds().Dy(); y++ {
		for x := 0; x < img.Bounds().Dx(); x++ {
			start := image.Pt(x, y)
			if seen[start] || !isRed(start) {
				continue
			}
			seen[start] = true
			box := image.Rectangle{Min: start, Max: start.Add(image.Pt(1, 1))}
			queue := []image.Point{start}
			for i := 0; i < len(queue); i++ {
				p := queue[i]
				box = box.Union(image.Rectangle{Min: p, Max: p.Add(image.Pt(1, 1))})
				for _, d := range []image.Point{{X: 1}, {X: -1}, {Y: 1}, {Y: -1}} {
					if n := p.Add(d); !seen[n] && isRed(n) {
						seen[n] = true
						queue = append(queue, n)
					}
				}
			}
			regions = append(regions, DiffRegion{X: box.Min.X, Y: box.Min.Y, W: box.Dx(), H: box.Dy(), DiffPixels: len(queue)})
		}
	}
	sort.Slice(regions, func(i, j int) bool {
		a, b := regions[i], regions[j]
		if a.DiffPixels != b.DiffPixels {
			return a.DiffPixels > b.DiffPixels
		}
		if a.Y != b.Y {
			return a.Y < b.Y
		}
		return a.X < b.X
	})
	return regions[:min(len(regions), maxDiffRegions)], len(regions)
}

// TestRunPixelMatch_DiffRegions は左上 100x100 の黒矩形 vs 全面白で
// generateDiff の真偽に依らず同じ bounding box が返り、false では
// diff 画像 URI だけ空になること (Issue #499)。
func TestRunPixelMatch_DiffRegions(t *testing.T) {
	imgA, imgB := newIgnoreRegionTestImages()
	want := DiffRegion{X: 0, Y: 0, W: 100, H: 100, DiffPixels: 10000}

	t.Run("top_left_100x100_when_generate_diff", func(t *testing.T) {
		_, _, diffCount, diffURI, _, _, regions, _, _, _, err := RunPixelMatch(
			encodePNGBytes(t, imgA), encodePNGBytes(t, imgB),
			0.1, true, false, nil,
		)
		if err != nil {
			t.Fatalf("RunPixelMatch failed: %v", err)
		}
		if diffCount == 0 {
			t.Fatal("Expected positive diffCount")
		}
		if diffURI == "" {
			t.Fatal("Expected non-empty diff URI when generateDiff=true")
		}
		if len(regions) != 1 {
			t.Fatalf("Expected 1 diff region, got %v", regions)
		}
		if regions[0] != want {
			t.Errorf("Expected %+v, got %+v", want, regions[0])
		}
	})

	t.Run("regions_without_image_when_generate_diff_false", func(t *testing.T) {
		_, _, diffCount, diffURI, _, _, regions, _, _, _, err := RunPixelMatch(
			encodePNGBytes(t, imgA), encodePNGBytes(t, imgB),
			0.1, false, false, nil,
		)
		if err != nil {
			t.Fatalf("RunPixelMatch failed: %v", err)
		}
		if diffCount == 0 {
			t.Fatal("Expected positive diffCount even without a diff image")
		}
		if diffURI != "" {
			t.Errorf("Expected empty diff URI when generateDiff=false, got len=%d", len(diffURI))
		}
		if len(regions) != 1 {
			t.Fatalf("Expected 1 diff region when generateDiff=false, got %v", regions)
		}
		if regions[0] != want {
			t.Errorf("Expected %+v, got %+v", want, regions[0])
		}
	})
}

// TestRunPixelMatch_DiffRegionCount は切り詰め前の連結成分総数を返し、warnings には
// 切り捨てを載せないことを検証する (Issue #918)。ちょうど上限以下のときも総数は返る。
func TestRunPixelMatch_DiffRegionCount(t *testing.T) {
	white := color.RGBA{255, 255, 255, 255}
	black := color.RGBA{0, 0, 0, 255}
	// 幅 40 の 1 行に孤立した黒ピクセルを n 個置く。4 近傍で連結しないため
	// 連結成分はちょうど n 件になる。
	dottedImage := func(n int) image.Image {
		img := image.NewRGBA(image.Rect(0, 0, 40, 4))
		draw.Draw(img, img.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)
		for i := 0; i < n; i++ {
			img.SetRGBA(i*2, 0, black)
		}
		return img
	}

	tests := []struct {
		name string
		dots int
		want int
	}{
		{"truncated_returns_total_before_cap", 11, 11},
		{"at_cap_returns_total_equal_to_shown", maxDiffRegions, maxDiffRegions},
		{"below_cap_returns_total", 1, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, _, _, _, regions, regionsTotal, warnings, _, err := RunPixelMatch(
				encodePNGBytes(t, dottedImage(0)), encodePNGBytes(t, dottedImage(tc.dots)),
				0.1, false, false, nil,
			)
			if err != nil {
				t.Fatalf("RunPixelMatch failed: %v", err)
			}
			wantShown := tc.dots
			if wantShown > maxDiffRegions {
				wantShown = maxDiffRegions
			}
			if len(regions) != wantShown {
				t.Fatalf("Expected %d diff_regions, got %d: %v", wantShown, len(regions), regions)
			}
			if regionsTotal != tc.want {
				t.Fatalf("Expected total %d before cap, got %d", tc.want, regionsTotal)
			}
			// 切り捨ては warnings に載せない (Issue #918)。warnings は空のまま。
			if len(warnings) != 0 {
				t.Errorf("Expected no warnings for diff region count, got %v", warnings)
			}
		})
	}
}

// TestRunPixelMatch_PreDecodeSizeLimit verifies that IHDR-declared oversized
// images are rejected before image.Decode (Issue #237). A header-only PNG would
// OOM if fully expanded at 30000x30000.
func TestRunPixelMatch_PreDecodeSizeLimit(t *testing.T) {
	small := encodePNGBytes(t, image.NewRGBA(image.Rect(0, 0, 2, 2)))

	t.Run("rejects_over_dimension", func(t *testing.T) {
		huge := pngWithDeclaredSize(uint32(maxImageDimension)+1, 1)
		if err := ValidateImageSizeLimit(huge, "design image"); err == nil {
			t.Fatal("expected size-limit error from ValidateImageSizeLimit")
		} else if got, want := err.Error(), wantHeaderSizeError("design image", maxImageDimension+1, 1); got != want {
			t.Errorf("ValidateImageSizeLimit error: got %q want %q", got, want)
		}

		// 30001x1 も辺上限 (8192) 超過なので ValidateImageSizeLimit が同じ文面で弾く。
		veryWide := pngWithDeclaredSize(30001, 1)
		if err := ValidateImageSizeLimit(veryWide, "design image"); err == nil {
			t.Fatal("expected size-limit error from ValidateImageSizeLimit for 30001x1")
		} else if got, want := err.Error(), wantHeaderSizeError("design image", 30001, 1); got != want {
			t.Errorf("ValidateImageSizeLimit 30001x1 error: got %q want %q", got, want)
		}

		_, _, _, _, _, _, _, _, _, _, err := RunPixelMatch(huge, small, 0.1, false, false, nil)
		if err == nil {
			t.Fatal("expected RunPixelMatch to reject oversized design image")
		}
		if got, want := err.Error(), wantHeaderSizeError("image A", maxImageDimension+1, 1); got != want {
			t.Errorf("RunPixelMatch A error: got %q want %q", got, want)
		}

		_, _, _, _, _, _, _, _, _, _, err = RunPixelMatch(small, huge, 0.1, false, false, nil)
		if err == nil {
			t.Fatal("expected RunPixelMatch to reject oversized web screenshot")
		}
		if got, want := err.Error(), wantHeaderSizeError("image B", maxImageDimension+1, 1); got != want {
			t.Errorf("RunPixelMatch B error: got %q want %q", got, want)
		}
	})

	t.Run("rejects_over_total_pixels", func(t *testing.T) {
		// 8000x7000 = 56,000,000 > 50,000,000。各辺は 8192 未満なので #273 ではなく画素上限。
		huge := pngWithDeclaredSize(8000, 7000)
		_, _, _, _, _, _, _, _, _, _, err := RunPixelMatch(huge, small, 0.1, false, false, nil)
		if err == nil {
			t.Fatal("expected RunPixelMatch to reject image over total pixel limit")
		}
		if got, want := err.Error(), wantSizeLimitError("image A", 8000, 7000); got != want {
			t.Errorf("RunPixelMatch pixel-limit error: got %q want %q", got, want)
		}
	})

	t.Run("undecodable_header_is_not_a_size_error", func(t *testing.T) {
		if err := ValidateImageSizeLimit([]byte("not an image"), "design image"); err != nil {
			t.Errorf("expected nil when DecodeConfig fails, got %v", err)
		}
	})
}

// TestRunPixelMatch_BombPNG は小さな有効 PNG の IHDR を 40000x40000 に
// 書き換えた圧縮爆弾を、フルデコードせず "maximum supported dimension" で弾く
// ことを検証する (Issue #273)。
func TestRunPixelMatch_BombPNG(t *testing.T) {
	small := encodePNGBytes(t, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	bomb := pngWithRewrittenIHDR(t, small, 40000, 40000)

	_, _, _, _, _, _, _, _, _, _, err := RunPixelMatch(bomb, small, 0.1, false, false, nil)
	if err == nil {
		t.Fatal("expected RunPixelMatch to reject bomb design image")
	}
	if got, want := err.Error(), wantHeaderSizeError("image A", 40000, 40000); got != want {
		t.Errorf("RunPixelMatch A error: got %q want %q", got, want)
	}

	_, _, _, _, _, _, _, _, _, _, err = RunPixelMatch(small, bomb, 0.1, false, false, nil)
	if err == nil {
		t.Fatal("expected RunPixelMatch to reject bomb web screenshot")
	}
	if got, want := err.Error(), wantHeaderSizeError("image B", 40000, 40000); got != want {
		t.Errorf("RunPixelMatch B error: got %q want %q", got, want)
	}
}

func testdataWebPBytes(t *testing.T, name string) []byte {
	t.Helper()
	path := filepath.Join("..", "testdata", name)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("missing WebP fixture %s: %v", path, err)
	}
	return b
}

// TestRunPixelMatch_WebP_VP8AndVP8L は golang.org/x/image/webp で VP8 / VP8L を
// デコードし、同一バイト列同士の strict 比較が成功することを確認する (Issue #232)。
func TestRunPixelMatch_WebP_VP8AndVP8L(t *testing.T) {
	for _, tc := range []struct {
		name, file, chunk string
	}{
		{"vp8", "webp-vp8.webp", "VP8 "},
		{"vp8l", "webp-vp8l.webp", "VP8L"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := testdataWebPBytes(t, tc.file)
			if !bytes.Contains(data, []byte(tc.chunk)) {
				t.Fatalf("%s: expected %s chunk", tc.file, tc.chunk)
			}
			matchRate, _, diffCount, _, _, _, _, _, _, _, err := RunPixelMatch(data, data, 0.1, false, false, nil)
			if err != nil {
				t.Fatalf("RunPixelMatch failed for %s: %v", tc.file, err)
			}
			if diffCount != 0 {
				t.Errorf("expected 0 diff pixels for identical WebP, got %d", diffCount)
			}
			if matchRate != 100 {
				t.Errorf("expected 100%% match for identical WebP, got %v", matchRate)
			}
		})
	}
}

// TestMaxImageBase64Bytes は base64 ペイロード上限が MaxInputFileBytes の 4/3
// （デコード後がファイル上限を超えない換算）であることを固定する (Issue #740)。
func TestMaxImageBase64Bytes(t *testing.T) {
	want := MaxInputFileBytes * 4 / 3
	if MaxImageBase64Bytes != want {
		t.Errorf("MaxImageBase64Bytes = %d, want MaxInputFileBytes*4/3 = %d", MaxImageBase64Bytes, want)
	}
	if MaxImageBase64Bytes <= MaxInputFileBytes {
		t.Errorf("MaxImageBase64Bytes (%d) must exceed MaxInputFileBytes (%d)", MaxImageBase64Bytes, MaxInputFileBytes)
	}
}

func TestLimitDiffCells(t *testing.T) {
	cells := []DiffCell{{GridX: 0, GridY: 0}, {GridX: 1, GridY: 0}, {GridX: 2, GridY: 0}, {GridX: 0, GridY: 1}}

	t.Run("max_2_truncates_keeping_leading_cells", func(t *testing.T) {
		got, omitted := LimitDiffCells(cells, 2)
		if omitted != 2 {
			t.Fatalf("omitted=%d, want 2", omitted)
		}
		if !reflect.DeepEqual(got, cells[:2]) {
			t.Errorf("got %#v, want %#v", got, cells[:2])
		}
	})

	t.Run("zero_keeps_all", func(t *testing.T) {
		got, omitted := LimitDiffCells(cells, 0)
		if omitted != 0 {
			t.Fatalf("omitted=%d, want 0", omitted)
		}
		if !reflect.DeepEqual(got, cells) {
			t.Errorf("got %#v, want %#v", got, cells)
		}
	})

	t.Run("cap_at_or_above_len_keeps_all", func(t *testing.T) {
		for _, c := range []int{len(cells), len(cells) + 1} {
			got, omitted := LimitDiffCells(cells, c)
			if omitted != 0 {
				t.Fatalf("cap=%d omitted=%d, want 0", c, omitted)
			}
			if !reflect.DeepEqual(got, cells) {
				t.Errorf("cap=%d got %#v, want %#v", c, got, cells)
			}
		}
	})

	t.Run("nil_or_empty_unchanged", func(t *testing.T) {
		got, omitted := LimitDiffCells(nil, 2)
		if got != nil || omitted != 0 {
			t.Errorf("nil input: got %#v omitted=%d", got, omitted)
		}
		got, omitted = LimitDiffCells([]DiffCell{}, 2)
		if len(got) != 0 || omitted != 0 {
			t.Errorf("empty input: got %#v omitted=%d", got, omitted)
		}
	})
}

func fastPathTestImages(w, h int) (*image.RGBA, *image.NRGBA, *image.Gray) {
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	nrgba := image.NewNRGBA(image.Rect(0, 0, w, h))
	gray := image.NewGray(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := uint8((x*7 + y*13) % 256)
			nrgba.SetNRGBA(x, y, color.NRGBA{v, v, v, 255})
			rgba.SetRGBA(x, y, color.RGBA{v, v, v, 255})
			gray.SetGray(x, y, color.Gray{v})
		}
	}
	return rgba, nrgba, gray
}

func TestResizeTo16x16GrayFastPathsMatchGeneric(t *testing.T) {
	rgba, nrgba, gray := fastPathTestImages(100, 77)
	want := resizeTo16x16Gray(gray)
	if got := resizeTo16x16Gray(rgba); !bytes.Equal(got, want) {
		t.Errorf("RGBA gray differs from Gray: %v vs %v", got, want)
	}
	if got := resizeTo16x16Gray(nrgba); !bytes.Equal(got, want) {
		t.Errorf("NRGBA gray differs from Gray: %v vs %v", got, want)
	}
}

func TestResizeTo16x16GrayFastPathsMatchAtWithAlpha(t *testing.T) {
	w, h := 50, 40
	rgba := image.NewRGBA(image.Rect(3, 5, 3+w, 5+h))
	nrgba := image.NewNRGBA(image.Rect(3, 5, 3+w, 5+h))
	for y := 5; y < 5+h; y++ {
		for x := 3; x < 3+w; x++ {
			c := color.NRGBA{uint8(x * 11), uint8(y * 17), uint8(x * y), uint8((x*5 + y*3) % 256)}
			nrgba.SetNRGBA(x, y, c)
			rgba.Set(x, y, c)
		}
	}
	// *image.RGBA を At 経路のみの型で包んで従来経路の値を得る。
	type atOnly struct{ image.Image }
	if got, want := resizeTo16x16Gray(rgba), resizeTo16x16Gray(atOnly{rgba}); !bytes.Equal(got, want) {
		t.Errorf("RGBA fast path differs from At path")
	}
	if got, want := resizeTo16x16Gray(nrgba), resizeTo16x16Gray(atOnly{nrgba}); !bytes.Equal(got, want) {
		t.Errorf("NRGBA fast path differs from At path")
	}
}

func BenchmarkResizeTo16x16Gray(b *testing.B) {
	rgba, nrgba, gray := fastPathTestImages(2000, 2000)
	for name, img := range map[string]image.Image{"RGBA": rgba, "NRGBA": nrgba, "Gray": gray} {
		b.Run(name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				resizeTo16x16Gray(img)
			}
		})
	}
}

func BenchmarkCollectDiffRegions(b *testing.B) {
	const n = 1500
	rgba := image.NewRGBA(image.Rect(0, 0, n, n))
	for i := 0; i < len(rgba.Pix); i += 4 {
		rgba.Pix[i], rgba.Pix[i+3] = 255, 255
	}
	for name, img := range map[string]image.Image{"RGBA": rgba, "At": struct{ image.Image }{rgba}} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				collectDiffRegions(img)
			}
		})
	}
}

func TestCollectDiffRegionsRGBAMatchesAtPath(t *testing.T) {
	rgba := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for i := 0; i < len(rgba.Pix); i += 4 {
		rgba.Pix[i+3] = 255
	}
	red := func(x, y int) { rgba.SetRGBA(x, y, color.RGBA{R: 255, A: 255}) }
	for x := 2; x < 12; x++ {
		red(x, 3)
	}
	red(20, 10)
	red(21, 11) // 斜めは別成分
	rgba.SetRGBA(30, 5, color.RGBA{R: 255, G: 255, A: 255})
	for y := 0; y < 30; y++ {
		red(39, y)
	}
	got, gotTotal := collectDiffRegions(rgba)
	want, wantTotal := collectDiffRegions(struct{ image.Image }{rgba})
	if !reflect.DeepEqual(got, want) || gotTotal != wantTotal {
		t.Errorf("RGBA path %v (%d) != At path %v (%d)", got, gotTotal, want, wantTotal)
	}
	if gotTotal != 4 || got[0].DiffPixels != 30 {
		t.Errorf("unexpected regions: %v total=%d", got, gotTotal)
	}
}
