package comparator

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"math"
	"sort"

	"github.com/orisano/pixelmatch"
	_ "golang.org/x/image/webp"
)

// Region は画像比較時に除外（マスク）する矩形領域を表す（ピクセル座標）。
type Region struct {
	X int
	Y int
	W int
	H int
}

// AHashGridSize は perceptual (aHash) 比較のグリッド一辺のセル数。
// AHashBlocks はセル総数。比較ループ・平均輝度・一致率と、main.go の
// total_blocks / details 応答はここを単一の情報源とする。
const (
	AHashGridSize = 16
	AHashBlocks   = AHashGridSize * AHashGridSize
)

// DiffCell は aHash グリッド上の不一致セル（0–AHashGridSize-1、行優先）。
// perceptual 応答の diff_cells として機械可読な位置を返す。セル (grid_x, grid_y)
// は差分画像の対応するセル矩形にマップされる。
type DiffCell struct {
	GridX int `json:"grid_x"`
	GridY int `json:"grid_y"`
}

// LimitDiffCells は perceptual の diff_cells を maxCells 件に切り詰める。
// maxCells <= 0 のときは無制限（全件）。先頭（行優先順）から maxCells 件を残し、
// 省略件数を omitted で返す（0 のときは応答に diff_cells_omitted を載せる必要なし）。
// diff_blocks / total_blocks / diff_region は触らない（呼び出し側が全不一致セルのまま返す）。
func LimitDiffCells(cells []DiffCell, maxCells int) (limited []DiffCell, omitted int) {
	keep, omitted := limitMaxKeep(len(cells), maxCells)
	if omitted == 0 {
		return cells, 0
	}
	return cells[:keep], omitted
}

// DiffRegion は strict 応答の diff_regions として返す差分の bounding box。
// pixelmatch 差分画像上の赤ピクセル (既定 diffColor) を 4 近傍連結成分に
// 分割した各領域のピクセル座標と差分ピクセル数。アンチエイリアス除外の黄は含めない。
type DiffRegion struct {
	X          int `json:"x"`
	Y          int `json:"y"`
	W          int `json:"w"`
	H          int `json:"h"`
	DiffPixels int `json:"diff_pixels"`
}

// maxDiffRegions は応答に含める連結成分の上限（差分ピクセル数の多い順）。
const maxDiffRegions = 10

// pixelmatch 既定の差分色 (color.RGBA{R: 255} → 不透明赤として描画される)。
func isPixelmatchDiffColor(c color.Color) bool {
	r, g, b, _ := c.RGBA()
	return r == 0xffff && g == 0 && b == 0
}

// maxImageDimension は比較可能な画像の幅・高さの上限 (8192 = 8K スクショ相当)。
// 巨大または圧縮爆弾的な PNG は image.Decode だけでも数百MB〜数GB を確保し、
// さらに maskRegions の RGBA コピーや pixelmatch の差分画像でメモリ確保が数倍に
// 増幅される。長時間稼働する MCP サーバープロセスが OOM で落ちるのを防ぐため、
// 上限を超えた画像は修復可能な明示的エラーとして弾く (Issue #158)。
const maxImageDimension = 8192

// maxDecodeImagePixels は image.Decode によるフル展開の前に image.DecodeConfig で
// 見る総ピクセル上限 (Issue #237)。辺ごとの上限は maxImageDimension (8192) で、
// こちらは dimensionLimitError がより前に適用する。本定数は総ピクセルの上限のみを
// 担い、30000x30000 級の画像を Decode 時点で数GB 確保して OOM するのを防ぐ。
const maxDecodeImagePixels = 50_000_000

// MaxInputFileBytes は path 入力でファイル全体を読む前のバイトサイズ上限 (512 MiB)。
// 寸法・総ピクセル上限とは別に、os.ReadFile 到達前の安全網 (Issue #489)。
// 8192×8192 画像を符号化した現実的な最大サイズより十分大きく、正常な入力は拒否しない。
const MaxInputFileBytes = 512 << 20

// MaxImageBase64Bytes は base64 画像ペイロードのデコード前文字列長上限。
// デコード後が MaxInputFileBytes を超えないよう base64 膨張率 4/3 で換算する (Issue #740)。
const MaxImageBase64Bytes = MaxInputFileBytes * 4 / 3

// pngSignature は PNG ファイルシグネチャ (8 バイト)。IHDR の幅・高さは
// シグネチャ直後のチャンク先頭からオフセット 16–23 のビッグエンディアン。
var pngSignature = []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}

// CheckHeaderDimensions は PNG / GIF の先頭数十バイトだけを読んで寸法上限を
// 検査する。image.Decode / DecodeConfig を呼ばないため、IHDR に巨大寸法を
// 宣言した数 KB の PNG がデコーダ内でラスタ全体を確保する前に弾ける
// (Issue #287)。label は CheckImageHeaderSize / ValidateImageSizeLimit と同様に
// エラー文面へ入力識別 (例: "image A", "image_path_a") を残すための名前。
// JPEG (SOF) / WebP (VP8X) はヘッダ走査が必要なため対象外（後段の
// DecodeConfig / 展開後チェックがバックストップ）。PNG/GIF 以外、または
// ヘッダ不足は nil。
func CheckHeaderDimensions(data []byte, label string) error {
	if w, h, ok := pngHeaderDimensions(data); ok {
		return dimensionLimitError(label, w, h)
	}
	if w, h, ok := gifHeaderDimensions(data); ok {
		return dimensionLimitError(label, w, h)
	}
	return nil
}

// dimensionLimitError は #158 の maxImageDimension (8192) を超える寸法を共通の
// 文面でエラーにする。上限内なら nil。CheckHeaderDimensions /
// CheckImageHeaderSize / RunPixelMatch / CalculateLayoutSimilarityWithDiff が
// 同じ上限値・文面を共有できるようエラー生成を 1 箇所に集約する。
func dimensionLimitError(label string, w, h int) error {
	if w > maxImageDimension || h > maxImageDimension {
		return fmt.Errorf("%s is %dx%d; maximum supported dimension is %d, resize the images before comparison", label, w, h, maxImageDimension)
	}
	return nil
}

func pngHeaderDimensions(data []byte) (w, h int, ok bool) {
	// signature(8) + length(4) + "IHDR"(4) + width(4) + height(4) = 24
	if len(data) < 24 || !bytes.Equal(data[:8], pngSignature) {
		return 0, 0, false
	}
	// IHDR のチャンク長は 13 (幅4 + 高さ4 + bit depth + color type + compression +
	// filter + interlace)。壊れた長さのチャンクを寸法超過と誤診しないよう、
	// 長さが一致しない場合は手動パースを諦めて後段の DecodeConfig に任せる。
	if binary.BigEndian.Uint32(data[8:12]) != 13 {
		return 0, 0, false
	}
	if string(data[12:16]) != "IHDR" {
		return 0, 0, false
	}
	return int(binary.BigEndian.Uint32(data[16:20])), int(binary.BigEndian.Uint32(data[20:24])), true
}

func gifHeaderDimensions(data []byte) (w, h int, ok bool) {
	// "GIF87a"/"GIF89a"(6) + width LE(2) + height LE(2) = 10
	if len(data) < 10 {
		return 0, 0, false
	}
	sig := string(data[:6])
	if sig != "GIF87a" && sig != "GIF89a" {
		return 0, 0, false
	}
	return int(binary.LittleEndian.Uint16(data[6:8])), int(binary.LittleEndian.Uint16(data[8:10])), true
}

// decodeImageConfig は画像ヘッダだけを読み image.Config を返す。
// CheckImageHeaderSize / ValidateImageSizeLimit が同じ DecodeConfig 結果を
// 共有し、辺上限と総画素上限を二重パースせず判定できるようにする (Issue #599)。
func decodeImageConfig(data []byte) (image.Config, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	return cfg, err
}

// CheckImageHeaderSize は画像ヘッダ (DecodeConfig) だけを読んで寸法上限を検査する。
// #158 の maxImageDimension (8192) をフルデコード前に適用し、圧縮爆弾的な
// PNG がピクセルバッファを確保する前に修復可能なエラーで弾く (Issue #273)。
// ヘッダが読めない場合は nil を返し、後続の image.Decode に任せる。
func CheckImageHeaderSize(data []byte, label string) error {
	cfg, err := decodeImageConfig(data)
	if err != nil {
		return nil
	}
	return dimensionLimitError(label, cfg.Width, cfg.Height)
}

// ValidateImageSizeLimit はヘッダだけ読んで幅・高さを確認し、上限を超えていれば
// フルデコードせずエラーを返す。1 回の DecodeConfig 結果で先に #158 の辺上限
// (8192) を適用し、各辺が比較上限内でも総画素が大きすぎる画像は #237 の画素
// 上限で弾く。ヘッダが読めない場合は nil を返し、後続の image.Decode に既存の
// 形式・破損エラーを任せる。
func ValidateImageSizeLimit(data []byte, label string) error {
	cfg, err := decodeImageConfig(data)
	if err != nil {
		return nil
	}
	if err := dimensionLimitError(label, cfg.Width, cfg.Height); err != nil {
		return err
	}
	w, h := cfg.Width, cfg.Height
	pixels := int64(w) * int64(h)
	if pixels > maxDecodeImagePixels {
		return fmt.Errorf("%s is %dx%d (%d pixels); maximum is %d total pixels (per-side limit is %dpx), resize or crop the images before comparison",
			label, w, h, pixels, maxDecodeImagePixels, maxImageDimension)
	}
	return nil
}

// UnsupportedImageFormatHint は image.Decode 失敗エラーに付ける対応フォーマットの
// ヒント (Issue #122 の指定文面)。strict (RunPixelMatch) と perceptual (main.go)
// の両モードで同じ文面を使うため exported の共有定数とし、文面修正はこの
// 1 箇所で済むようにする。
const UnsupportedImageFormatHint = "(supported: PNG, JPEG, GIF, WebP; SVG and animated WebP are not supported)"

// DecodeImageErrorMessage は image.Decode の失敗メッセージを組み立てる。
// 対応外の画像形式 (image.ErrFormat) のときだけ UnsupportedImageFormatHint を
// 付ける。PNG/JPEG/GIF/WebP だが破損・途中切れのファイル (例: unexpected EOF)
// では「SVG and animated WebP are not supported」と読める文面が原因を形式違い
// だと誤認させるため、ヒントは付けない (Issue #122)。strict / perceptual の
// 案内文面を揃えるため、文字列版をこの 1 箇所に集約する (Issue #592)。
func DecodeImageErrorMessage(what string, err error) string {
	if errors.Is(err, image.ErrFormat) {
		return fmt.Sprintf("failed to decode %s: %v %s", what, err, UnsupportedImageFormatHint)
	}
	return fmt.Sprintf("failed to decode %s: %v", what, err)
}

// decodeImageError は DecodeImageErrorMessage の error 版。
func decodeImageError(what string, err error) error {
	return errors.New(DecodeImageErrorMessage(what, err))
}

// RunPixelMatch performs strict pixel-by-pixel VRT using pixelmatch. When
// generateDiff is false, PNG/base64 encoding is skipped and an empty string
// is returned instead of a diff image data URI, but diff_regions are still
// derived from the in-memory WriteTo raster (Issue #499). When includeAA is
// true, anti-aliased boundary pixels are counted as diffs
// (pixelmatch.IncludeAntiAlias). The default false matches pixelmatch's
// includeAA=false and excludes those pixels from the diff count.
// ignoreRegions are masked with white on both images before comparison so
// their content is ignored.
// ignoreRegions のうち画像矩形と全く交差しない領域は draw.Draw の自動クリップ
// により何もマスクされないため、"x,y,w,h" 形式の文字列リストとして検出結果を
// 返す (layout_tree モードの unmatched_ignores と同様のフィードバック)。
// 成功時の 6 番目の戻り値は比較した画像の寸法 ("WxH")。ensureSameSize 後の
// 同一サイズなので A/B を分けず image_size として応答へ echo できる。
// diffCount>0 のとき、7 番目に赤ピクセルの連結成分 bounding box (最大 10 件)
// を返し、8 番目に切り詰め前の総数を返す (generateDiff の真偽に依らない)。
// 9 番目は warnings。diffCount==0 かつマスク後の両画像が単色ベタ塗りのとき、
// 空洞比較の可能性を status / match_rate は変えずに通知する (Issue #227)。
// ignore_region の被覆面積合計 (重なりは二重計上) が画像の 50% 以上のときも
// 同様に warnings で通知する (Issue #1055)。
// 切り捨てられたかどうかは切り詰め前の総数 (8 番目) で知らせる (Issue #918)。
// warnings には載せない (SKILL.md が「空でない間は検証未完了」と扱うため)。
// 10 番目は画像矩形と交差するが完全には収まらない ignoreRegions の "x,y,w,h"
// リスト (クリップされて意図より狭くマスクされた領域、Issue #1059)。
func RunPixelMatch(imgABytes, imgBBytes []byte, threshold float64, generateDiff, includeAA bool, ignoreRegions []Region) (float64, int, int, string, []string, string, []DiffRegion, int, []string, []string, error) {
	if err := ValidateImageSizeLimit(imgABytes, "design image"); err != nil {
		return 0, 0, 0, "", nil, "", nil, 0, nil, nil, err
	}
	imgA, _, err := image.Decode(bytes.NewReader(imgABytes))
	if err != nil {
		return 0, 0, 0, "", nil, "", nil, 0, nil, nil, decodeImageError("image A", err)
	}

	if err := ValidateImageSizeLimit(imgBBytes, "web screenshot"); err != nil {
		return 0, 0, 0, "", nil, "", nil, 0, nil, nil, err
	}
	imgB, _, err := image.Decode(bytes.NewReader(imgBBytes))
	if err != nil {
		return 0, 0, 0, "", nil, "", nil, 0, nil, nil, decodeImageError("image B", err)
	}

	normA, normB, err := ensureSameSize(imgA, imgB)
	if err != nil {
		return 0, 0, 0, "", nil, "", nil, 0, nil, nil, err
	}

	bounds := normA.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	imageSize := fmt.Sprintf("%dx%d", w, h)
	// 0次元画像は totalPixels=0 となり一致率計算が0除算 (NaN) になるため、
	// 明示的なエラーとして報告する。
	if w == 0 || h == 0 {
		return 0, 0, 0, "", nil, imageSize, nil, 0, nil, nil, fmt.Errorf("image dimensions are zero (%dx%d); strict comparison requires non-zero image size", w, h)
	}
	// 幅・高さのどちらかが上限を超えたら、maskRegions の RGBA コピーや
	// pixelmatch の差分画像による追加確保の前に修復可能なエラーとして弾く
	// (ensureSameSize 済みのため両画像の寸法は同一)。
	if err := dimensionLimitError("image", w, h); err != nil {
		return 0, 0, 0, "", nil, imageSize, nil, 0, nil, nil, err
	}
	totalPixels := w * h

	// 除外領域 (ignore_region) を両画像とも白でマスクしてから比較する。
	// 画像矩形と全く交差しない領域は何もマスクされないため、"x,y,w,h" 形式の
	// 文字列リストとして検出し、応答で警告できるよう呼び出し側へ返す。
	// 一部だけ画像外へはみ出す領域も同じ形式で別リストとして返す (Issue #1059)。
	// 同一寸法の両画像には同じ面積がマスクされるため、被覆面積は A 側の値を使う。
	var outOfBounds, partiallyOutOfBounds []string
	maskedArea := 0
	if len(ignoreRegions) > 0 {
		var oobA, oobB, partialA, partialB []string
		normA, oobA, partialA, maskedArea = maskRegions(normA, ignoreRegions)
		normB, oobB, partialB, _ = maskRegions(normB, ignoreRegions)
		outOfBounds = mergeOutOfBoundsRegions(oobA, oobB)
		partiallyOutOfBounds = mergeOutOfBoundsRegions(partialA, partialB)
	}

	opts := []pixelmatch.MatchOption{
		pixelmatch.Threshold(threshold),
	}
	// デフォルト (includeAA=false) では IncludeAntiAlias を渡さず、
	// アンチエイリアス境界ピクセルは差分カウントから自動除外される。
	// includeAA=true のときだけ pixelmatch 本来の AA 差分検知を有効にする。
	if includeAA {
		opts = append(opts, pixelmatch.IncludeAntiAlias)
	}
	// generate_diff の真偽に関わらず WriteTo で差分ラスタを得る。
	// diff_regions はここから算出し、PNG/base64 は generateDiff のときだけ行う
	// (Issue #499)。EnableDiffMask は行またぎで赤が残る実装不具合があり使わない。
	var diffImg image.Image
	opts = append(opts, pixelmatch.WriteTo(&diffImg))

	diffCount, err := pixelmatch.MatchPixel(normA, normB, opts...)
	if err != nil {
		return 0, 0, 0, "", nil, imageSize, nil, 0, nil, nil, fmt.Errorf("pixelmatch error: %w", err)
	}

	matchRate := float64(totalPixels-diffCount) / float64(totalPixels) * 100.0
	// 差分 0 の合格は「中身が同じ」と「両方ベタ塗りで比較が空洞」を区別できない。
	// 全面走査は diffCount==0 のときだけ行い、status / match_rate は変えない。
	var warnings []string
	if diffCount == 0 && isUniformImage(normA) && isUniformImage(normB) {
		warnings = append(warnings, degenerateStrictUniformWarning)
	}
	// ignore_region が画像の大半を覆うと、残りの一致だけで success になり得る (Issue #1055)。
	if w := ignoreRegionCoverageWarning(maskedArea, totalPixels); w != "" {
		warnings = append(warnings, w)
	}

	// pixelmatch は差分描画用に内部で NewRGBA し WriteTo へ差し替えるが、同一画像の
	// fast path では差し替えずに return する。事前確保をやめたためその場合は nil。
	// nil のときは pixelmatch の一致ピクセル描画と同じ薄いグレースケールを自前生成し、
	// README の「差分がなかった箇所は image A の輝度を白寄りに薄める」説明と揃える (Issue #659)。
	if diffImg == nil {
		diffImg = fadedGrayscaleFromImage(normA)
	}

	// 差分があるとき赤ピクセルの連結成分を返す (generate_diff に依らない)。
	// 黄 (アンチエイリアス除外) は差分カウント対象外のため領域にも含めない。
	// regionsTotal は maxDiffRegions での切り詰め前の総数 (Issue #573)。
	var regions []DiffRegion
	var regionsTotal int
	if diffCount > 0 {
		regions, regionsTotal = collectDiffRegions(diffImg)
	}

	if !generateDiff {
		return matchRate, totalPixels, diffCount, "", outOfBounds, imageSize, regions, regionsTotal, warnings, partiallyOutOfBounds, nil
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, diffImg); err != nil {
		return 0, 0, 0, "", nil, imageSize, nil, 0, nil, nil, fmt.Errorf("failed to encode diff PNG: %w", err)
	}
	diffDataURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())

	return matchRate, totalPixels, diffCount, diffDataURI, outOfBounds, imageSize, regions, regionsTotal, warnings, partiallyOutOfBounds, nil
}

// pixelmatchDiffAlpha は pixelmatch 既定の alpha（一致ピクセルを白寄りに薄める係数）。
const pixelmatchDiffAlpha = 0.1

// fadedGrayscaleFromImage は pixelmatch の一致ピクセル描画と同じ式で、img の輝度を
// グレースケール化して白寄りに薄めた不透明 RGBA を返す。WriteTo が nil のまま返る
// 同一画像 fast path を README 記載の見た目に揃える (Issue #659)。
//
// pixelmatch は一致ピクセルを
//
//	blend(rgbaToY(r, g, b), (alpha/255)*a)
//
// で描く (a は 16-bit 展開したアルファを 256 で割った値)。アルファを掛けるため
// 不透明ピクセルの実効係数は約 0.1 で、alpha/255 単体 (~0.0004) ではない。
// チャネルも pixelmatch の rgbaFromColor と同じ 16-bit/256 で 0-255 に落とす。
func fadedGrayscaleFromImage(img image.Image) *image.RGBA {
	bounds := img.Bounds()
	out := image.NewRGBA(bounds)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b, a := img.At(x, y).RGBA()
			// RGBA() の 16-bit 値を pixelmatch の rgbaFromColor と同じ 1/256 で落とす。
			rf := float64(r) / 256
			gf := float64(g) / 256
			bf := float64(b) / 256
			af := float64(a) / 256
			yVal := rf*0.29889531 + gf*0.58662247 + bf*0.11448223
			v := uint8(255 + (yVal-255)*(pixelmatchDiffAlpha/255)*af)
			i := out.PixOffset(x, y)
			out.Pix[i+0] = v
			out.Pix[i+1] = v
			out.Pix[i+2] = v
			out.Pix[i+3] = 255
		}
	}
	return out
}

// diffRedMask は bounds 内の各画素が isPixelmatchDiffColor を満たすかを行優先で返す。
// *image.RGBA は Pix を直接読む。プレマルチプライの不変条件 R<=A から、
// R=255,G=0,B=0 は At().RGBA() の (0xffff,0,0) と同値。それ以外の型は At 経由。
func diffRedMask(img image.Image, bounds image.Rectangle) []bool {
	w, h := bounds.Dx(), bounds.Dy()
	mask := make([]bool, w*h)
	if rgba, ok := img.(*image.RGBA); ok {
		for y := 0; y < h; y++ {
			row := rgba.Pix[rgba.PixOffset(bounds.Min.X, bounds.Min.Y+y):]
			for x := 0; x < w; x++ {
				p := row[x*4 : x*4+3 : x*4+3]
				mask[y*w+x] = p[0] == 0xff && p[1] == 0 && p[2] == 0
			}
		}
		return mask
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			mask[y*w+x] = isPixelmatchDiffColor(img.At(bounds.Min.X+x, bounds.Min.Y+y))
		}
	}
	return mask
}

// collectDiffRegions は差分画像の赤ピクセルを 4 近傍連結成分に分割し、
// bounding box とピクセル数を差分ピクセル数の多い順（同数なら y, x）に最大
// maxDiffRegions 件返す。戻り値の int は切り詰め前の連結成分総数
// (Issue #573)。座標は画像原点からのピクセル座標。
func collectDiffRegions(img image.Image) ([]DiffRegion, int) {
	if img == nil {
		return nil, 0
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w == 0 || h == 0 {
		return nil, 0
	}

	// pending[i] は「赤で未探索」。探索済みにしたら false に戻す。
	pending := diffRedMask(img, bounds)
	var regions []DiffRegion
	var stack []int

	for oy := 0; oy < h; oy++ {
		for ox := 0; ox < w; ox++ {
			start := oy*w + ox
			if !pending[start] {
				continue
			}
			minX, minY, maxX, maxY := ox, oy, ox, oy
			count := 0
			stack = append(stack[:0], start)
			pending[start] = false
			for len(stack) > 0 {
				cur := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				count++
				px, py := cur%w, cur/w
				if px < minX {
					minX = px
				}
				if py < minY {
					minY = py
				}
				if px > maxX {
					maxX = px
				}
				if py > maxY {
					maxY = py
				}
				if px+1 < w && pending[cur+1] {
					pending[cur+1] = false
					stack = append(stack, cur+1)
				}
				if px > 0 && pending[cur-1] {
					pending[cur-1] = false
					stack = append(stack, cur-1)
				}
				if py+1 < h && pending[cur+w] {
					pending[cur+w] = false
					stack = append(stack, cur+w)
				}
				if py > 0 && pending[cur-w] {
					pending[cur-w] = false
					stack = append(stack, cur-w)
				}
			}
			regions = append(regions, DiffRegion{
				X:          minX,
				Y:          minY,
				W:          maxX - minX + 1,
				H:          maxY - minY + 1,
				DiffPixels: count,
			})
		}
	}

	sort.Slice(regions, func(i, j int) bool {
		if regions[i].DiffPixels != regions[j].DiffPixels {
			return regions[i].DiffPixels > regions[j].DiffPixels
		}
		if regions[i].Y != regions[j].Y {
			return regions[i].Y < regions[j].Y
		}
		return regions[i].X < regions[j].X
	})
	total := len(regions)
	if len(regions) > maxDiffRegions {
		regions = regions[:maxDiffRegions]
	}
	if len(regions) == 0 {
		return nil, 0
	}
	return regions, total
}

// CalculateLayoutSimilarityWithDiff calculates aHash (16x16) similarity and, when
// generateDiff is true, renders a diff-visualization PNG (256x256) and returns it
// as a base64 data URI. Each cell is rendered as a 16x16 pixel block (256x256
// total): matching cells show the grayscale value from image A; mismatching
// cells are highlighted in red. ignoreRegions are masked with white on both
// images before hashing so their content is ignored. Returns the match rate and
// an empty string when generateDiff is false. The diff image is kept in memory
// (一時ファイルは作成しない), so repeated comparisons never accumulate PNG files
// in the temp directory. ignoreRegions のうち画像矩形と全く交差しない領域は
// draw.Draw の自動クリップにより何もマスクされないため、"x,y,w,h" 形式の
// 文字列リストとして検出結果を返す (両画像の寸法は異なり得るため、いずれかの
// 画像で範囲外の領域を報告する)。grayA / grayB のいずれかが一様 (ベタ塗り) の
// 場合は aHash が退化するため、status / match_rate には影響させず警告
// メッセージのリスト (warnings) を返す (非一様な通常のペアでは空)。
// 両画像のアスペクト比 (w/h) の max/min が aspectRatioMismatchThreshold を
// 超える場合も、16x16 への引き伸ばしで幾何が歪むため同様に warnings へ追加する
// (status / match_rate は変えない)。
// あわせて不一致セル数 (diffBits) を 0–256 の int で返す (aHash は 16x16 =
// 256 セルのため画像サイズによらず固定)。一致率はこの 256 段階の離散値から
// 算出されるため、呼び出し側が "N of 256 blocks differ" のように数量として
// 報告できる (strict モードの差分ピクセル数 diffCount に対応する情報)。
// 不一致セルの 16x16 グリッド座標は行優先・決定論的順序の DiffCell スライス
// として返し、generateDiff が false でも空でなければ呼び出し側が画像なしで
// 差分位置を特定できる。
// 不一致セルの bounding box は画像 A のピクセル座標 "x,y,w,h"
// (ignore_region と同じ書式) として返す。セル bx は画素
// [bx*W/16, (bx+1)*W/16) に対応する。diffBits==0 なら空文字列。
// 最後の []string は、いずれかの画像で矩形と交差するが完全には収まらない
// ignoreRegions の "x,y,w,h" リスト (Issue #1059)。
func CalculateLayoutSimilarityWithDiff(imgA, imgB image.Image, generateDiff bool, ignoreRegions []Region) (float64, int, string, []string, []string, []DiffCell, string, []string, error) {
	// 0次元画像は意味のある比較ができないため明示的なエラーとする。
	if b := imgA.Bounds(); b.Dx() == 0 || b.Dy() == 0 {
		return 0, 0, "", nil, nil, nil, "", nil, fmt.Errorf("image A dimensions are zero (%dx%d); perceptual comparison requires non-zero image size", b.Dx(), b.Dy())
	}
	if b := imgB.Bounds(); b.Dx() == 0 || b.Dy() == 0 {
		return 0, 0, "", nil, nil, nil, "", nil, fmt.Errorf("image B dimensions are zero (%dx%d); perceptual comparison requires non-zero image size", b.Dx(), b.Dy())
	}
	// 幅・高さのどちらかが上限を超えたら、maskRegions の RGBA コピーによる
	// 追加確保の前に修復可能なエラーとして弾く (OOM 防止、Issue #158)。
	if b := imgA.Bounds(); b.Dx() > maxImageDimension || b.Dy() > maxImageDimension {
		return 0, 0, "", nil, nil, nil, "", nil, dimensionLimitError("image A", b.Dx(), b.Dy())
	}
	if b := imgB.Bounds(); b.Dx() > maxImageDimension || b.Dy() > maxImageDimension {
		return 0, 0, "", nil, nil, nil, "", nil, dimensionLimitError("image B", b.Dx(), b.Dy())
	}

	// 除外領域 (ignore_region) を両画像とも白でマスクしてから比較する。
	// 両画像の寸法は異なり得るため、いずれかの画像で範囲外の領域 (完全には
	// マスクされない) を "x,y,w,h" 形式の文字列リストとして検出して返す。
	// いずれかの画像で一部だけはみ出す領域も別リストとして返す (Issue #1059)。
	var outOfBounds, partiallyOutOfBounds []string
	if len(ignoreRegions) > 0 {
		var oobA, oobB, partialA, partialB []string
		imgA, oobA, partialA, _ = maskRegions(imgA, ignoreRegions)
		imgB, oobB, partialB, _ = maskRegions(imgB, ignoreRegions)
		outOfBounds = mergeOutOfBoundsRegions(oobA, oobB)
		partiallyOutOfBounds = mergeOutOfBoundsRegions(partialA, partialB)
	}

	grayA := resizeTo16x16Gray(imgA)
	grayB := resizeTo16x16Gray(imgB)

	var sumA, sumB uint32
	for i := 0; i < AHashBlocks; i++ {
		sumA += uint32(grayA[i])
		sumB += uint32(grayB[i])
	}
	avgA := byte(sumA / AHashBlocks)
	avgB := byte(sumB / AHashBlocks)

	// aHash は各画像自身の平均輝度で2値化するため、一様 (ベタ塗り) な画像では
	// 全セルが同一ビットになる (255>=255 も 0>=0 も true)。全面白 vs 全面黒の
	// ようなペアでも diffBits=0 → 一致率100% となり、撮影失敗・真っ黒スクショ等が
	// 無検証で合格する。status / match_rate は変えず、一様な画像を検出して
	// 警告として呼び出し側に通知する。
	var warnings []string
	if isUniformGray(grayA) {
		warnings = append(warnings, "degenerate aHash: image A is uniform; perceptual match may be unreliable")
	}
	if isUniformGray(grayB) {
		warnings = append(warnings, "degenerate aHash: image B is uniform; perceptual match may be unreliable")
	}
	if msg := aspectRatioMismatchWarning(imgA, imgB); msg != "" {
		warnings = append(warnings, msg)
	}

	const cellScale = 16 // each aHash cell rendered as 16x16 px → 256x256 image
	var diffImg *image.RGBA
	if generateDiff {
		diffImg = image.NewRGBA(image.Rect(0, 0, AHashGridSize*cellScale, AHashGridSize*cellScale))
	}

	diffBits := 0
	var diffCells []DiffCell
	minBX, minBY := AHashGridSize, AHashGridSize
	maxBX, maxBY := -1, -1
	for y := 0; y < AHashGridSize; y++ {
		for x := 0; x < AHashGridSize; x++ {
			i := y*AHashGridSize + x
			bitA := grayA[i] >= avgA
			bitB := grayB[i] >= avgB
			diff := bitA != bitB
			if diff {
				diffBits++
				diffCells = append(diffCells, DiffCell{GridX: x, GridY: y})
				if x < minBX {
					minBX = x
				}
				if x > maxBX {
					maxBX = x
				}
				if y < minBY {
					minBY = y
				}
				if y > maxBY {
					maxBY = y
				}
			}

			if generateDiff {
				var clr color.Color
				if diff {
					clr = color.RGBA{255, 0, 0, 255} // red highlight for mismatched cells
				} else {
					v := grayA[i]
					clr = color.RGBA{v, v, v, 255} // grayscale from image A
				}
				rect := image.Rect(x*cellScale, y*cellScale, (x+1)*cellScale, (y+1)*cellScale)
				draw.Draw(diffImg, rect, &image.Uniform{clr}, image.Point{}, draw.Src)
			}
		}
	}

	var diffDataURI string
	if generateDiff {
		var buf bytes.Buffer
		if err := png.Encode(&buf, diffImg); err != nil {
			return 0, 0, "", nil, nil, nil, "", nil, fmt.Errorf("failed to encode diff PNG: %w", err)
		}
		diffDataURI = "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
	}

	var diffRegion string
	if diffBits > 0 {
		wA := imgA.Bounds().Dx()
		hA := imgA.Bounds().Dy()
		rx := minBX * wA / AHashGridSize
		ry := minBY * hA / AHashGridSize
		rw := (maxBX+1)*wA/AHashGridSize - rx
		rh := (maxBY+1)*hA/AHashGridSize - ry
		if rw <= 0 {
			rw = 1
		}
		if rh <= 0 {
			rh = 1
		}
		diffRegion = fmt.Sprintf("%d,%d,%d,%d", rx, ry, rw, rh)
	}

	similarity := float64(AHashBlocks-diffBits) / float64(AHashBlocks) * 100.0
	return similarity, diffBits, diffDataURI, outOfBounds, warnings, diffCells, diffRegion, partiallyOutOfBounds, nil
}

// maskRegions returns a copy of img with the given regions filled with white,
// along with the list of regions that do not intersect the image rectangle at
// all, formatted as "x,y,w,h" strings. 画像矩形と全く交差しない領域は
// draw.Draw の自動クリップにより何もマスクされないため、警告対象として検出して
// 返す。零サイズ領域の入力レベル拒否は parseIgnoreRegions 側の役割である。
// 3 番目の戻り値は画像矩形と交差するが完全には収まらない (クリップされて
// 意図より狭くマスクされた) 領域の同形式のリスト (Issue #1059)。
// 4 番目の戻り値は画像矩形にクリップした各領域の面積の合計。領域同士の重なりは
// 二重に数えるため、実際にマスクされた面積の上限値である (Issue #1055)。
func maskRegions(img image.Image, regions []Region) (image.Image, []string, []string, int) {
	bounds := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	draw.Draw(dst, dst.Bounds(), img, bounds.Min, draw.Src)
	white := &image.Uniform{color.RGBA{255, 255, 255, 255}}
	var outOfBounds, partiallyOutOfBounds []string
	maskedArea := 0
	for _, r := range regions {
		rect, ok := regionRect(r)
		// 加算オーバーフローや画像矩形と全く交差しない領域はマスクしない。
		// 前者を image.Rect に渡すと正規化で全面マスクになり誤 pass するため。
		clipped := rect.Intersect(dst.Bounds())
		if !ok || clipped.Empty() {
			outOfBounds = append(outOfBounds, fmt.Sprintf("%d,%d,%d,%d", r.X, r.Y, r.W, r.H))
			continue
		}
		if clipped != rect {
			partiallyOutOfBounds = append(partiallyOutOfBounds, fmt.Sprintf("%d,%d,%d,%d", r.X, r.Y, r.W, r.H))
		}
		draw.Draw(dst, rect, white, image.Point{}, draw.Src)
		maskedArea += clipped.Dx() * clipped.Dy()
	}
	return dst, outOfBounds, partiallyOutOfBounds, maskedArea
}

// ignoreRegionCoverageWarnRatio は strict 比較で ignore_region の被覆率を警告する
// 下限 (画像全体に対する割合)。
const ignoreRegionCoverageWarnRatio = 0.5

// ignoreRegionCoverageWarning は maskRegions が返した被覆面積の合計が画像全体の
// ignoreRegionCoverageWarnRatio 以上のとき警告文を返す。未満なら空文字。
// 重なりを二重に数えた合計は 100% を超え得るため、表示は 100% で頭打ちにする。
func ignoreRegionCoverageWarning(maskedArea, totalPixels int) string {
	if totalPixels <= 0 {
		return ""
	}
	ratio := float64(maskedArea) / float64(totalPixels)
	if ratio < ignoreRegionCoverageWarnRatio {
		return ""
	}
	pct := min(int(math.Round(ratio*100)), 100)
	return fmt.Sprintf("ignore_region masks up to about %d%% of the image (upper bound: overlapping regions are counted twice); the remaining pixels may not prove layout fidelity", pct)
}

// regionRect builds the ignore rectangle without overflowing x+w / y+h.
// Overflowing addition wraps to a negative Max, and image.Rect then
// normalizes into a huge covering rectangle that would mask the whole image.
func regionRect(r Region) (image.Rectangle, bool) {
	if r.W <= 0 || r.H <= 0 || r.X < 0 || r.Y < 0 {
		return image.Rectangle{}, false
	}
	if r.X > math.MaxInt-r.W || r.Y > math.MaxInt-r.H {
		return image.Rectangle{}, false
	}
	return image.Rect(r.X, r.Y, r.X+r.W, r.Y+r.H), true
}

// mergeOutOfBoundsRegions merges the out-of-bounds region lists detected on
// each image into one deduplicated list. RunPixelMatch では ensureSameSize に
// より両画像の寸法が同一のため同じリストが渡り、重複除去により 1 つにまとまる。
// CalculateLayoutSimilarityWithDiff では両画像の寸法が異なり得るため、
// いずれかの画像で範囲外の領域 (完全にはマスクされない) を報告する。
func mergeOutOfBoundsRegions(lists ...[]string) []string {
	var merged []string
	seen := make(map[string]bool)
	for _, list := range lists {
		for _, s := range list {
			if seen[s] {
				continue
			}
			seen[s] = true
			merged = append(merged, s)
		}
	}
	return merged
}

// aspectRatioMismatchThreshold は perceptual 比較で警告するアスペクト比の
// 相対差 (大きい方 / 小さい方)。16x16 への独立リサイズは縦横比を捨てるため、
// この倍率を超えるペアは一致率が高くても幾何が全く異なる可能性がある。
const aspectRatioMismatchThreshold = 2.0

// aspectRatioMismatchWarning は両画像のアスペクト比 (幅/高さ) の比が
// aspectRatioMismatchThreshold を超えるとき警告文を返す。超えない場合は空文字。
func aspectRatioMismatchWarning(imgA, imgB image.Image) string {
	bA, bB := imgA.Bounds(), imgB.Bounds()
	wA, hA := bA.Dx(), bA.Dy()
	wB, hB := bB.Dx(), bB.Dy()
	aspectA := float64(wA) / float64(hA)
	aspectB := float64(wB) / float64(hB)
	minAspect, maxAspect := aspectA, aspectB
	if minAspect > maxAspect {
		minAspect, maxAspect = maxAspect, minAspect
	}
	if minAspect == 0 || maxAspect/minAspect <= aspectRatioMismatchThreshold {
		return ""
	}
	return fmt.Sprintf("aspect ratio mismatch: image A is %dx%d (aspect %.2f), image B is %dx%d (aspect %.2f); perceptual comparison stretches both to %dx%d", wA, hA, aspectA, wB, hB, aspectB, AHashGridSize, AHashGridSize)
}

// isUniformGray は 16x16 グレースケール配列の最小値と最大値が一致する
// (一様 = ベタ塗り) かどうかを判定する。aHash は各画像自身の平均輝度で
// 2値化するため、一様な画像は全セルが同一ビットになり (255>=255 も 0>=0 も
// true)、画像間で内容が全く異なっても diffBits=0 (一致率100%) になってしまう。
func isUniformGray(gray []byte) bool {
	minVal, maxVal := gray[0], gray[0]
	for _, v := range gray[1:] {
		if v < minVal {
			minVal = v
		}
		if v > maxVal {
			maxVal = v
		}
	}
	return minVal == maxVal
}

// degenerateStrictUniformWarning は strict 比較が差分 0 かつ両画像が単色ベタ塗りの
// ときの警告文。真っ白スクショの撮影失敗や ignore_region の全面マスクでも
// diffPixels=0 → 一致率100% になるため、合否は変えず呼び出し側へ通知する。
const degenerateStrictUniformWarning = "degenerate comparison: both images are uniform; strict match may be vacuous (blank capture failure or over-broad ignore_region)"

// compositeOnWhite は premultiplied RGBA を白背景に合成した RGB を返す。
// RGBA() は premultiplied 値を返すため透過部分は (0,0,0) になり、アルファを
// 無視すると透過が「黒」として扱われる。pixelmatch と同じ白背景前提に揃え、
// 背景透過 PNG と不透明スクショの組での誤判定を防ぐ (Issue #134)。
// premultiplied 値は r,g,b ≤ a が保証されるため 0xffff-a を加えても桁あふれしない。
func compositeOnWhite(c color.Color) (r, g, b uint32) {
	r, g, b, a := c.RGBA()
	if a != 0xffff {
		r += 0xffff - a
		g += 0xffff - a
		b += 0xffff - a
	}
	return r, g, b
}

// isUniformImage は白合成後の RGB が全ピクセル同一（単色ベタ塗り）かを判定する。
func isUniformImage(img image.Image) bool {
	bounds := img.Bounds()
	if bounds.Empty() {
		return false
	}
	firstR, firstG, firstB := compositeOnWhite(img.At(bounds.Min.X, bounds.Min.Y))
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b := compositeOnWhite(img.At(x, y))
			if r != firstR || g != firstG || b != firstB {
				return false
			}
		}
	}
	return true
}

func resizeTo16x16Gray(img image.Image) []byte {
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	gray := make([]byte, AHashBlocks)

	for y := 0; y < AHashGridSize; y++ {
		for x := 0; x < AHashGridSize; x++ {
			startX := bounds.Min.X + (x*w)/AHashGridSize
			endX := bounds.Min.X + ((x+1)*w)/AHashGridSize
			startY := bounds.Min.Y + (y*h)/AHashGridSize
			endY := bounds.Min.Y + ((y+1)*h)/AHashGridSize

			if endX <= startX {
				endX = startX + 1
			}
			if endY <= startY {
				endY = startY + 1
			}

			var sumR, sumG, sumB uint32
			var count uint32

			for py := startY; py < endY; py++ {
				for px := startX; px < endX; px++ {
					var r, g, b uint32
					switch src := img.(type) {
					case *image.RGBA:
						i := src.PixOffset(px, py)
						a := uint32(src.Pix[i+3]) * 0x101
						r = uint32(src.Pix[i])*0x101 + 0xffff - a
						g = uint32(src.Pix[i+1])*0x101 + 0xffff - a
						b = uint32(src.Pix[i+2])*0x101 + 0xffff - a
					case *image.NRGBA:
						i := src.PixOffset(px, py)
						a8 := uint32(src.Pix[i+3])
						a := a8 * 0x101
						r = uint32(src.Pix[i])*0x101*a8/0xff + 0xffff - a
						g = uint32(src.Pix[i+1])*0x101*a8/0xff + 0xffff - a
						b = uint32(src.Pix[i+2])*0x101*a8/0xff + 0xffff - a
					default:
						r, g, b = compositeOnWhite(img.At(px, py))
					}
					sumR += r >> 8
					sumG += g >> 8
					sumB += b >> 8
					count++
				}
			}

			avgR := sumR / count
			avgG := sumG / count
			avgB := sumB / count

			yVal := uint32(0.299*float64(avgR) + 0.587*float64(avgG) + 0.114*float64(avgB))
			gray[y*AHashGridSize+x] = byte(yVal)
		}
	}
	return gray
}

// ensureSameSize verifies that both images have identical dimensions and returns
// them unchanged. Size differences are reported as an error instead of being
// silently padded, so that strict pixel comparison never counts padding as matches.
// エラーメッセージには対処ヒント (同一ビューポートサイズ・DPR で両スクショを撮り
// 直す、またはサイズ違いが意図的 (例: デバイスピクセル比の差) な場合は 16x16 に
// 縮小してマクロレイアウトを比較する perceptual モードを使う) を含め、エージェン
// トが自己解決できるようにする (Retina 環境の DPR 差やフルページ撮影によるサイズ
// 違いは頻出の失敗のため) (Issue #155)。
func ensureSameSize(imgA, imgB image.Image) (image.Image, image.Image, error) {
	boundsA := imgA.Bounds()
	boundsB := imgB.Bounds()
	wA, hA := boundsA.Dx(), boundsA.Dy()
	wB, hB := boundsB.Dx(), boundsB.Dy()

	if wA != wB || hA != hB {
		return nil, nil, fmt.Errorf("image size mismatch: image A is %dx%d, image B is %dx%d; strict comparison requires identical sizes; capture both screenshots at the same viewport size and device pixel ratio, or if the images intentionally differ in size (e.g. device pixel ratio) use the perceptual mode, which compares macro layout after downscaling both to %dx%d", wA, hA, wB, hB, AHashGridSize, AHashGridSize)
	}
	return imgA, imgB, nil
}
