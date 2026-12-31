package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"design-compare/comparator"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
)

// メモリ上で指定サイズのベタ塗り画像を生成するヘルパー
func generateSolidImage(w, h int, clr color.Color) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), &image.Uniform{clr}, image.Point{}, draw.Src)
	return img
}

// 画像の半分を指定色で塗りつぶす（明暗パターンを作る）ヘルパー
func generateSplitImage(w, h int, leftColor, rightColor color.Color) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	// 左半分
	draw.Draw(img, image.Rect(0, 0, w/2, h), &image.Uniform{leftColor}, image.Point{}, draw.Src)
	// 右半分
	draw.Draw(img, image.Rect(w/2, 0, w, h), &image.Uniform{rightColor}, image.Point{}, draw.Src)
	return img
}

// 画像を一時保存してパスを返すヘルパー
func saveTempImage(t *testing.T, dir, filename string, img image.Image) string {
	path := filepath.Join(dir, filename)
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("failed to create temp image file: %v", err)
	}
	defer f.Close()

	if err := png.Encode(f, img); err != nil {
		t.Fatalf("failed to encode image: %v", err)
	}
	return path
}

// 画像をPNG base64文字列に変換するヘルパー
func encodePNGBase64(t *testing.T, img image.Image) string {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("failed to encode image: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// MIME スタイルに 76 文字ごとに改行を入れ、行頭スペースも混ぜる。
func wrapBase64MIME(s string) string {
	const lineLen = 76
	var b strings.Builder
	for i := 0; i < len(s); i += lineLen {
		end := i + lineLen
		if end > len(s) {
			end = len(s)
		}
		if i > 0 {
			b.WriteString("\n ")
		}
		b.WriteString(s[i:end])
	}
	return b.String()
}

// perceptual モードの応答に含まれる差分画像が base64 data URI であることを検証する
func assertDiffDataURI(t *testing.T, result map[string]interface{}) {
	t.Helper()
	diffImage, ok := result["diff_image"].(string)
	if !ok || !strings.HasPrefix(diffImage, "data:image/png;base64,") {
		t.Errorf("Expected diff_image as PNG data URI, got %v", result["diff_image"])
	}
}

// diff_image_content=true のとき content が Text + Image(png) になり、
// image の payload が JSON の diff_image data URI と一致することを検証する。
func assertDiffImageContent(t *testing.T, res *mcp.CallToolResult, result map[string]interface{}) {
	t.Helper()
	if len(res.Content) != 2 {
		t.Fatalf("Expected 2 content blocks (text + image), got %d", len(res.Content))
	}
	if _, ok := res.Content[0].(mcp.TextContent); !ok {
		t.Fatalf("Expected TextContent as content[0], got %T", res.Content[0])
	}
	img, ok := res.Content[1].(mcp.ImageContent)
	if !ok {
		t.Fatalf("Expected ImageContent as content[1], got %T", res.Content[1])
	}
	if img.MIMEType != "image/png" {
		t.Errorf("Expected MIMEType image/png, got %q", img.MIMEType)
	}
	diffImage, _ := result["diff_image"].(string)
	payload, ok := pngPayloadFromDiffImage(diffImage)
	if !ok {
		t.Fatalf("Expected PNG data URI in JSON diff_image, got %v", result["diff_image"])
	}
	if img.Data != payload {
		t.Errorf("Image content data does not match JSON diff_image payload")
	}
}

// pathA (左右分割) vs pathD (上下分割) の perceptual 不一致セル: 右上・左下の 128 セル。
func assertPerceptualPathDDiffCells(t *testing.T, result map[string]interface{}) {
	t.Helper()
	raw, ok := result["diff_cells"].([]interface{})
	if !ok {
		t.Fatalf("Expected diff_cells array, got %v", result["diff_cells"])
	}
	if len(raw) != 128 {
		t.Fatalf("Expected 128 diff_cells, got %d", len(raw))
	}
	idx := 0
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			if (x < 8) == (y < 8) {
				continue
			}
			cell, ok := raw[idx].(map[string]interface{})
			if !ok {
				t.Fatalf("diff_cells[%d] is %T, want object", idx, raw[idx])
			}
			if cell["grid_x"] != float64(x) || cell["grid_y"] != float64(y) {
				t.Errorf("diff_cells[%d]={grid_x:%v,grid_y:%v}, want {%d,%d}", idx, cell["grid_x"], cell["grid_y"], x, y)
				return
			}
			idx++
		}
	}
}

// /tmp 内の差分PNG一時ファイル（perceptual-diff-*.png）の数を数える
func countDiffTempFiles() (int, error) {
	matches, err := filepath.Glob(filepath.Join(os.TempDir(), "perceptual-diff-*.png"))
	if err != nil {
		return 0, err
	}
	return len(matches), nil
}

func TestVRTUnifiedCompare(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "vrt-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// A: 200x200 左白・右黒
	imgA := generateSplitImage(200, 200, color.White, color.Black)
	pathA := saveTempImage(t, tmpDir, "imageA.png", imgA)

	// C: 200x200 左薄グレー・右濃グレー (微細な色/輝度差のみ)
	imgC := generateSplitImage(200, 200, color.RGBA{220, 220, 220, 255}, color.RGBA{30, 30, 30, 255})
	pathC := saveTempImage(t, tmpDir, "imageC.png", imgC)

	// D: 200x200 上白・下黒 (配置/レイアウト構造が異なる)
	imgD := image.NewRGBA(image.Rect(0, 0, 200, 200))
	draw.Draw(imgD, image.Rect(0, 0, 200, 100), &image.Uniform{color.White}, image.Point{}, draw.Src)
	draw.Draw(imgD, image.Rect(0, 100, 200, 200), &image.Uniform{color.Black}, image.Point{}, draw.Src)
	pathD := saveTempImage(t, tmpDir, "imageD.png", imgD)

	// E: 200x200 白地に左上100x100の黒矩形 (ignore_region テスト用の既知差分領域)
	imgE := image.NewRGBA(image.Rect(0, 0, 200, 200))
	draw.Draw(imgE, imgE.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	draw.Draw(imgE, image.Rect(0, 0, 100, 100), &image.Uniform{color.Black}, image.Point{}, draw.Src)
	pathE := saveTempImage(t, tmpDir, "imageE.png", imgE)

	// F: 200x200 全面白 (Eとの差分は左上100x100のみ)
	imgF := generateSolidImage(200, 200, color.White)
	pathF := saveTempImage(t, tmpDir, "imageF.png", imgF)

	// =================================================================
	// 1. layout_tree モード (構造ツリー比較) のテスト
	// =================================================================
	t.Run("LayoutTree_Compare", func(t *testing.T) {
		figmaLayout := `[
			{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"id": "2", "name": "logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "1"},
			{"id": "3", "name": "nav", "x": 600, "y": 10, "w": 380, "h": 80, "parent": "1"}
		]`

		// Web側: セレクタ名や親ノードの指定方法が少し違うが、相対位置はほぼ同じ
		webLayoutCorrect := `[
			{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"selector": ".logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "#header"},
			{"selector": ".nav", "x": 600, "y": 10, "w": 380, "h": 80, "parent": "#header"}
		]`

		// Web側: navの位置が著しく左にズレているケース (不一致になるはず)
		webLayoutIncorrect := `[
			{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"selector": ".logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "#header"},
			{"selector": ".nav", "x": 200, "y": 10, "w": 380, "h": 80, "parent": "#header"}
		]`

		// A: 一致するはずのケース
		reqMatch := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutCorrect,
					"threshold":    0.15,
				},
			},
		}
		resMatch, err := compareDesignHandler(context.Background(), reqMatch)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultMatch map[string]interface{}
		json.Unmarshal([]byte(resMatch.Content[0].(mcp.TextContent).Text), &resultMatch)
		if resultMatch["status"] != "success" || resultMatch["match_rate"] != "100.00%" {
			t.Errorf("Expected LayoutTree success and 100%% match, got status=%v, rate=%v", resultMatch["status"], resultMatch["match_rate"])
		}
		// 構造化されたノード数フィールドの検証
		if got := resultMatch["matched_nodes"]; got != float64(3) {
			t.Errorf("Expected matched_nodes=3, got %v", got)
		}
		if got := resultMatch["total_nodes"]; got != float64(3) {
			t.Errorf("Expected total_nodes=3, got %v", got)
		}

		// 数値一致率と実効パラメータの出力検証
		if got := resultMatch["match_rate_value"]; got != float64(100) {
			t.Errorf("Expected match_rate_value=100, got %v", got)
		}
		if got := resultMatch["effective_threshold"]; got != 0.15 {
			t.Errorf("Expected effective_threshold=0.15, got %v", got)
		}
		if got := resultMatch["pass_rate"]; got != float64(98) {
			t.Errorf("Expected pass_rate=98 (default), got %v", got)
		}
		if got := resultMatch["ignored_count"]; got != float64(0) {
			t.Errorf("Expected ignored_count=0, got %v", got)
		}
		if _, ok := resultMatch["ignored_nodes"]; ok {
			t.Errorf("Expected no ignored_nodes when ignored_count=0, got %v", resultMatch["ignored_nodes"])
		}
		if _, ok := resultMatch["zero_geometry_warning"]; ok {
			t.Errorf("Expected no zero_geometry_warning for valid w/h keys, got %v", resultMatch["zero_geometry_warning"])
		}
		if _, ok := resultMatch["unresolved_parent_refs"]; ok {
			t.Errorf("Expected no unresolved_parent_refs for valid parent ids, got %v", resultMatch["unresolved_parent_refs"])
		}
		if _, ok := resultMatch["mismatched_nodes"]; ok {
			t.Errorf("Expected no mismatched_nodes when all pairs match, got %v", resultMatch["mismatched_nodes"])
		}
		if _, ok := resultMatch["mismatched_pairs"]; ok {
			t.Errorf("Expected no mismatched_pairs when all pairs match, got %v", resultMatch["mismatched_pairs"])
		}
		// 一致ペアが matched_pairs に構造化されることの検証（figma_name / web_selector）
		matchedPairs, ok := resultMatch["matched_pairs"].([]interface{})
		if !ok || len(matchedPairs) != 3 {
			t.Fatalf("Expected 3 matched_pairs, got %v", resultMatch["matched_pairs"])
		}
		wantMatched := []struct{ name, sel string }{
			{"header", "#header"},
			{"logo", ".logo"},
			{"nav", ".nav"},
		}
		for i, want := range wantMatched {
			mp, ok := matchedPairs[i].(map[string]interface{})
			if !ok {
				t.Fatalf("Expected matched_pairs[%d] object, got %v", i, matchedPairs[i])
			}
			if mp["figma_name"] != want.name || mp["web_selector"] != want.sel {
				t.Errorf("matched_pairs[%d]=%v, want figma_name=%s web_selector=%s", i, mp, want.name, want.sel)
			}
		}
		// 一致ペアが details に出力されることの検証
		detailsMatch, ok := resultMatch["details"].([]interface{})
		if !ok {
			t.Fatalf("Expected details array in result, got %v", resultMatch["details"])
		}
		foundPair := false
		for _, d := range detailsMatch {
			if s, ok := d.(string); ok && strings.Contains(s, "Matched: 'nav' ↔ '.nav'") {
				foundPair = true
				break
			}
		}
		if !foundPair {
			t.Errorf("Expected details to contain matched pair \"Matched: 'nav' ↔ '.nav'\", got %v", detailsMatch)
		}

		// B: 不一致になるはずのケース
		reqMismatch := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutIncorrect,
					"threshold":    0.15,
				},
			},
		}
		resMismatch, err := compareDesignHandler(context.Background(), reqMismatch)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultMismatch map[string]interface{}
		json.Unmarshal([]byte(resMismatch.Content[0].(mcp.TextContent).Text), &resultMismatch)
		if resultMismatch["status"] != "mismatch" {
			t.Errorf("Expected LayoutTree mismatch, got status=%v", resultMismatch["status"])
		}
		// nav が不一致で、header と logo の2ノードのみ一致
		if got := resultMismatch["matched_nodes"]; got != float64(2) {
			t.Errorf("Expected matched_nodes=2, got %v", got)
		}
		if got := resultMismatch["total_nodes"]; got != float64(3) {
			t.Errorf("Expected total_nodes=3, got %v", got)
		}
		// 不一致でも一致した 2 ペアは matched_pairs に残る
		matchedOnMismatch, ok := resultMismatch["matched_pairs"].([]interface{})
		if !ok || len(matchedOnMismatch) != 2 {
			t.Fatalf("Expected 2 matched_pairs on partial match, got %v", resultMismatch["matched_pairs"])
		}
		mismatched, ok := resultMismatch["mismatched_nodes"].([]interface{})
		if !ok || len(mismatched) != 1 {
			t.Fatalf("Expected 1 mismatched_nodes entry, got %v", resultMismatch["mismatched_nodes"])
		}
		mn, ok := mismatched[0].(map[string]interface{})
		if !ok {
			t.Fatalf("Expected mismatched_nodes[0] object, got %v", mismatched[0])
		}
		if mn["figma_name"] != "nav" || mn["web_selector"] != ".nav" {
			t.Errorf("Expected figma_name=nav web_selector=.nav, got %v", mn)
		}
		// 親付き nav は相対空間（親幅 1000 に対する比率）。dx=0.40 は px ではなく比率。
		if mn["space"] != "relative" {
			t.Errorf("Expected space=relative for parented nav pair, got %v", mn["space"])
		}
		dx, _ := mn["dx"].(float64)
		dy, _ := mn["dy"].(float64)
		dw, _ := mn["dw"].(float64)
		dh, _ := mn["dh"].(float64)
		diff, _ := mn["diff"].(float64)
		// 親付き nav は親比率で比較されるため、詳細は絶対 px でなく比率を出す。
		// Figma: x=600/1000=0.6 y=10/100=0.1 w=380/1000=0.38 h=80/100=0.8、Web: x=200/1000=0.2。
		detailLine := fmt.Sprintf("geometric diff %.2f exceeds tolerance %.2f (relative: compared as parent ratios (figma: x=%.3f y=%.3f w=%.3f h=%.3f / web: x=%.3f y=%.3f w=%.3f h=%.3f); dx: %.2f (ratio), dy: %.2f (ratio), dw: %.2f (ratio), dh: %.2f (ratio))",
			diff, 0.15, 0.6, 0.1, 0.38, 0.8, 0.2, 0.1, 0.38, 0.8, dx, dy, dw, dh)
		detailsMismatch, _ := resultMismatch["details"].([]interface{})
		foundGeom := false
		for _, d := range detailsMismatch {
			if s, ok := d.(string); ok && strings.Contains(s, detailLine) {
				foundGeom = true
				break
			}
		}
		if !foundGeom {
			t.Errorf("Expected details to contain %q (same numbers as mismatched_nodes), got %v", detailLine, detailsMismatch)
		}
		pairs, ok := resultMismatch["mismatched_pairs"].([]interface{})
		if !ok || len(pairs) != 1 {
			t.Fatalf("Expected 1 mismatched_pairs entry, got %v", resultMismatch["mismatched_pairs"])
		}
		mp, ok := pairs[0].(map[string]interface{})
		if !ok {
			t.Fatalf("Expected mismatched_pairs[0] object, got %v", pairs[0])
		}
		if mp["figma_name"] != "nav" || mp["web_selector"] != ".nav" || mp["reason"] != "exceeds_tolerance" {
			t.Errorf("Expected figma_name=nav web_selector=.nav reason=exceeds_tolerance, got %v", mp)
		}
		if mp["space"] != "relative" {
			t.Errorf("Expected mismatched_pairs space=relative, got %v", mp["space"])
		}
		if mp["geometric_diff"] != diff || mp["tolerance"] != 0.15 {
			t.Errorf("Expected geometric_diff=%v tolerance=0.15, got geometric_diff=%v tolerance=%v", diff, mp["geometric_diff"], mp["tolerance"])
		}

		// C: 除外項目を指定して一致させるケース (Figma node名 "nav" または Web selector ".nav" を除外)
		reqIgnore := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutIncorrect,
					"threshold":    0.15,
					"ignore_nodes": "nav", // Figma node name "nav"
				},
			},
		}
		resIgnore, err := compareDesignHandler(context.Background(), reqIgnore)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultIgnore map[string]interface{}
		json.Unmarshal([]byte(resIgnore.Content[0].(mcp.TextContent).Text), &resultIgnore)
		if resultIgnore["status"] != "success" || resultIgnore["match_rate"] != "100.00%" {
			t.Errorf("Expected LayoutTree success and 100%% match after ignoring 'nav', got status=%v, rate=%v", resultIgnore["status"], resultIgnore["match_rate"])
		}
		// Figma "nav" と Web ".nav" の2ノードが除外されたことを報告する
		if got := resultIgnore["ignored_count"]; got != float64(2) {
			t.Errorf("Expected ignored_count=2 after ignoring 'nav', got %v", got)
		}
		ignoredNodes, ok := resultIgnore["ignored_nodes"].([]interface{})
		if !ok || len(ignoredNodes) != 2 {
			t.Errorf("Expected ignored_nodes length to match ignored_count=2, got %v", resultIgnore["ignored_nodes"])
		} else if ignoredNodes[0] != "figma:3" || ignoredNodes[1] != "web:.nav" {
			t.Errorf("Expected ignored_nodes=[figma:3 web:.nav], got %v", ignoredNodes)
		}
		if _, ok := resultIgnore["unmatched_ignores"]; ok {
			t.Errorf("Expected no unmatched_ignores for valid entry 'nav', got %v", resultIgnore["unmatched_ignores"])
		}

		// C2: '.' 付きの ".nav" は Web selector ".nav" だけを除外し、Figma 名 "nav" は残る (Issue #1127)
		reqIgnoreWeb := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutIncorrect,
					"threshold":    0.15,
					"ignore_nodes": ".nav", // Web selector ".nav"
				},
			},
		}
		resIgnoreWeb, err := compareDesignHandler(context.Background(), reqIgnoreWeb)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultIgnoreWeb map[string]interface{}
		json.Unmarshal([]byte(resIgnoreWeb.Content[0].(mcp.TextContent).Text), &resultIgnoreWeb)
		if resultIgnoreWeb["status"] == "success" {
			t.Errorf("Expected LayoutTree not success while Figma 'nav' remains after ignoring '.nav', got status=%v, rate=%v", resultIgnoreWeb["status"], resultIgnoreWeb["match_rate"])
		}
		if got := resultIgnoreWeb["ignored_count"]; got != float64(1) {
			t.Errorf("Expected ignored_count=1 (web .nav only) after ignoring '.nav', got %v", got)
		}
		ignoredWeb, ok := resultIgnoreWeb["ignored_nodes"].([]interface{})
		if !ok || len(ignoredWeb) != 1 || ignoredWeb[0] != "web:.nav" {
			t.Errorf("Expected ignored_nodes=[web:.nav], got %v", resultIgnoreWeb["ignored_nodes"])
		}

		// C3: 有効なエントリと無効なエントリ（スペルミス）を混在させたケース。
		// 有効分は除外され、無効分は unmatched_ignores として報告される。
		reqIgnoreMixed := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutIncorrect,
					"threshold":    0.15,
					"ignore_nodes": "nav, .does_not_exist",
				},
			},
		}
		resIgnoreMixed, err := compareDesignHandler(context.Background(), reqIgnoreMixed)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultIgnoreMixed map[string]interface{}
		json.Unmarshal([]byte(resIgnoreMixed.Content[0].(mcp.TextContent).Text), &resultIgnoreMixed)
		if resultIgnoreMixed["status"] != "success" {
			t.Errorf("Expected success with mixed ignore entries, got status=%v, rate=%v", resultIgnoreMixed["status"], resultIgnoreMixed["match_rate"])
		}
		if got := resultIgnoreMixed["ignored_count"]; got != float64(2) {
			t.Errorf("Expected ignored_count=2 with mixed ignore entries, got %v", got)
		}
		unmatched, ok := resultIgnoreMixed["unmatched_ignores"].([]interface{})
		if !ok || len(unmatched) != 1 || unmatched[0] != ".does_not_exist" {
			t.Errorf("Expected unmatched_ignores=[.does_not_exist], got %v", resultIgnoreMixed["unmatched_ignores"])
		}

		// C4: どのノードにも一致しない ignore エントリのみ指定したケース。
		// 除外は1件も発生せず、エントリが unmatched_ignores で報告される。
		reqIgnoreNothing := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutIncorrect,
					"threshold":    0.15,
					"ignore_nodes": "nope",
				},
			},
		}
		resIgnoreNothing, err := compareDesignHandler(context.Background(), reqIgnoreNothing)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultIgnoreNothing map[string]interface{}
		json.Unmarshal([]byte(resIgnoreNothing.Content[0].(mcp.TextContent).Text), &resultIgnoreNothing)
		if resultIgnoreNothing["status"] != "mismatch" {
			t.Errorf("Expected mismatch when ignore entry matches nothing, got status=%v, rate=%v", resultIgnoreNothing["status"], resultIgnoreNothing["match_rate"])
		}
		if got := resultIgnoreNothing["ignored_count"]; got != float64(0) {
			t.Errorf("Expected ignored_count=0 when ignore entry matches nothing, got %v", got)
		}
		if _, ok := resultIgnoreNothing["ignored_nodes"]; ok {
			t.Errorf("Expected no ignored_nodes when ignore entry matches nothing, got %v", resultIgnoreNothing["ignored_nodes"])
		}
		unmatchedNothing, ok := resultIgnoreNothing["unmatched_ignores"].([]interface{})
		if !ok || len(unmatchedNothing) != 1 || unmatchedNothing[0] != "nope" {
			t.Errorf("Expected unmatched_ignores=[nope], got %v", resultIgnoreNothing["unmatched_ignores"])
		}

		// C5: 末尾 '*' のプレフィックス一致エントリで除外するケース。
		// '.na*' は Web セレクタ ".nav"（raw prefix）と Figma ノード名 "nav"（clean prefix）の
		// 両方に一致し、命名規則に従うグループを列挙なしで除外できる。
		reqIgnorePrefix := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutIncorrect,
					"threshold":    0.15,
					"ignore_nodes": ".na*", // prefix match (ends with '*')
				},
			},
		}
		resIgnorePrefix, err := compareDesignHandler(context.Background(), reqIgnorePrefix)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultIgnorePrefix map[string]interface{}
		json.Unmarshal([]byte(resIgnorePrefix.Content[0].(mcp.TextContent).Text), &resultIgnorePrefix)
		if resultIgnorePrefix["status"] != "success" || resultIgnorePrefix["match_rate"] != "100.00%" {
			t.Errorf("Expected LayoutTree success and 100%% match after ignoring '.na*', got status=%v, rate=%v", resultIgnorePrefix["status"], resultIgnorePrefix["match_rate"])
		}
		// Figma "nav" と Web ".nav" の2ノードがプレフィックス一致で除外されたことを報告する
		if got := resultIgnorePrefix["ignored_count"]; got != float64(2) {
			t.Errorf("Expected ignored_count=2 after ignoring '.na*', got %v", got)
		}
		if _, ok := resultIgnorePrefix["unmatched_ignores"]; ok {
			t.Errorf("Expected no unmatched_ignores for matching prefix '.na*', got %v", resultIgnorePrefix["unmatched_ignores"])
		}
	})

	// Issue #488: layout_integrity でも除外ノード識別子を ignored_nodes で返す
	//（プレフィックス除外の過剰一致を件数以外で検証できるようにする）。
	t.Run("LayoutIntegrity_IgnoredNodes", func(t *testing.T) {
		webLayout := `[
			{"selector":"body","x":0,"y":0,"w":768,"h":100},
			{"selector":"body > .ad","x":0,"y":100,"w":100,"h":50},
			{"selector":"#ok","x":0,"y":200,"w":100,"h":50}
		]`
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_integrity",
					"web_layout":   webLayout,
					"ignore_nodes": "body*",
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("unexpected error: %s", res.Content[0].(mcp.TextContent).Text)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" {
			t.Fatalf("status=%v details=%v", result["status"], result["details"])
		}
		if got := result["ignored_count"]; got != float64(2) {
			t.Errorf("Expected ignored_count=2 after ignoring 'body*', got %v", got)
		}
		ignoredNodes, ok := result["ignored_nodes"].([]interface{})
		if !ok || len(ignoredNodes) != 2 {
			t.Fatalf("Expected ignored_nodes length to match ignored_count=2, got %v", result["ignored_nodes"])
		}
		if ignoredNodes[0] != "web:body" || ignoredNodes[1] != "web:body > .ad" {
			t.Errorf("Expected ignored_nodes=[web:body web:body > .ad], got %v", ignoredNodes)
		}
		if float64(len(ignoredNodes)) != result["ignored_count"] {
			t.Errorf("ignored_nodes length %d != ignored_count %v", len(ignoredNodes), result["ignored_count"])
		}
	})

	// D: pass_rate を下げて不一致ケースを成功に切り替えるテスト
	t.Run("LayoutTree_PassRate", func(t *testing.T) {
		figmaLayout := `[
			{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"id": "2", "name": "logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "1"},
			{"id": "3", "name": "nav", "x": 600, "y": 10, "w": 380, "h": 80, "parent": "1"}
		]`

		// nav の位置がズレている (一致率 66.67%)
		webLayoutIncorrect := `[
			{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"selector": ".logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "#header"},
			{"selector": ".nav", "x": 200, "y": 10, "w": 380, "h": 80, "parent": "#header"}
		]`

		// pass_rate を 50% に下げれば成功になるはず
		reqPass := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutIncorrect,
					"threshold":    0.15,
					"pass_rate":    50.0,
				},
			},
		}
		resPass, err := compareDesignHandler(context.Background(), reqPass)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultPass map[string]interface{}
		json.Unmarshal([]byte(resPass.Content[0].(mcp.TextContent).Text), &resultPass)
		if resultPass["status"] != "success" {
			t.Errorf("Expected success with pass_rate=50, got status=%v, rate=%v", resultPass["status"], resultPass["match_rate"])
		}

		// pass_rate を 70% に上げれば不一致になるはず
		reqFail := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutIncorrect,
					"threshold":    0.15,
					"pass_rate":    70.0,
				},
			},
		}
		resFail, err := compareDesignHandler(context.Background(), reqFail)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultFail map[string]interface{}
		json.Unmarshal([]byte(resFail.Content[0].(mcp.TextContent).Text), &resultFail)
		if resultFail["status"] != "mismatch" {
			t.Errorf("Expected mismatch with pass_rate=70, got status=%v, rate=%v", resultFail["status"], resultFail["match_rate"])
		}

		// 生値は 66.666...% で 66.67 未満だが、表示は 66.67%。判定も表示桁に合わせる (Issue #233)
		reqRounded := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutIncorrect,
					"threshold":    0.15,
					"pass_rate":    66.67,
				},
			},
		}
		resRounded, err := compareDesignHandler(context.Background(), reqRounded)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultRounded map[string]interface{}
		json.Unmarshal([]byte(resRounded.Content[0].(mcp.TextContent).Text), &resultRounded)
		if resultRounded["match_rate"] != "66.67%" {
			t.Errorf("Expected displayed match_rate=66.67%%, got %v", resultRounded["match_rate"])
		}
		if resultRounded["status"] != "success" {
			t.Errorf("Expected success when displayed match_rate equals pass_rate=66.67, got status=%v value=%v", resultRounded["status"], resultRounded["match_rate_value"])
		}
		if got, want := resultRounded["match_rate_value"], float64(2)/3*100; got != want {
			t.Errorf("Expected raw match_rate_value=%v, got %v", want, got)
		}
		if got := resultRounded["judged_match_rate"]; got != 66.67 {
			t.Errorf("Expected judged_match_rate=66.67 (rounded value used for the verdict), got %v", got)
		}
	})

	// =================================================================
	// 2.4.1. layout_tree モード: 必須フィールド欠落は入力エラー / 明示ゼロは警告
	// =================================================================
	t.Run("LayoutTree_MissingRequiredFields", func(t *testing.T) {
		// w/h の代わりに width/height を使うと必須キー欠落として入力エラーになる。
		figmaWrongKeys := `[
			{"id": "1", "name": "header", "x": 0, "y": 0, "width": 1000, "height": 100}
		]`
		webValid := `[{"selector":"#header","x":0,"y":0,"w":1000,"h":100}]`
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaWrongKeys,
					"web_layout":   webValid,
					"threshold":    0.15,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Fatal("expected IsError for missing required field 'w'")
		}
		got := res.Content[0].(mcp.TextContent).Text
		if !strings.Contains(got, "Figma layout node at index 0 is missing required field 'w'") {
			t.Errorf("got %q", got)
		}
	})

	t.Run("LayoutTree_ZeroGeometryWarning", func(t *testing.T) {
		// 必須キーは揃っているが過半数が明示的な w/h=0 のとき、status は変えず警告する。
		figmaZeros := `[
			{"id": "1", "name": "header", "x": 0, "y": 0, "w": 0, "h": 0},
			{"id": "2", "name": "logo", "x": 10, "y": 10, "w": 0, "h": 0, "parent": "1"}
		]`
		webZeros := `[
			{"selector": "#header", "x": 0, "y": 0, "w": 0, "h": 0},
			{"selector": ".logo", "x": 10, "y": 10, "w": 0, "h": 0, "parent": "#header"}
		]`
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaZeros,
					"web_layout":   webZeros,
					"threshold":    0.15,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" {
			t.Errorf("Expected status to remain success, got %v", result["status"])
		}
		if result["match_rate"] != "100.00%" {
			t.Errorf("Expected match_rate 100.00%% (all-zero geometry still matches), got %v", result["match_rate"])
		}
		got, ok := result["zero_geometry_warning"].(string)
		if !ok || !strings.Contains(got, `{"id","name","x","y","w","h","parent"}`) {
			t.Errorf("Expected zero_geometry_warning about layout JSON keys, got %v", result["zero_geometry_warning"])
		}
	})

	t.Run("LayoutTree_ZeroGeometryNodes", func(t *testing.T) {
		figmaLayout := `[
			{"id":"1","name":"Card","x":0,"y":0,"w":400,"h":300},
			{"id":"2","name":"Button","x":100,"y":100,"w":200,"h":50,"parent":"1"}
		]`
		webLayout := `[
			{"selector":"#card","x":0,"y":0,"w":400,"h":300},
			{"selector":"#card .btn","x":0,"y":0,"w":0,"h":0,"parent":"#card"}
		]`
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayout,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "mismatch" {
			t.Errorf("Expected status mismatch, got %v", result["status"])
		}
		if result["match_rate"] != "50.00%" {
			t.Errorf("Expected match_rate 50.00%%, got %v", result["match_rate"])
		}
		if result["zero_geometry_nodes"] != float64(1) {
			t.Errorf("Expected zero_geometry_nodes=1, got %v", result["zero_geometry_nodes"])
		}
		details, _ := result["details"].([]interface{})
		found := false
		for _, d := range details {
			if s, ok := d.(string); ok && strings.Contains(s, "zero width/height") && strings.Contains(s, "ignore_nodes") {
				found = true
			}
		}
		if !found {
			t.Errorf("Expected zero geometry note in details, got %v", details)
		}
	})

	t.Run("LayoutTree_ZeroGeometryNodes_omitted_when_zero", func(t *testing.T) {
		figmaLayout := `[{"id":"1","name":"Card","x":0,"y":0,"w":400,"h":300}]`
		webLayout := `[{"selector":"#card","x":0,"y":0,"w":400,"h":300}]`
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayout,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if _, ok := result["zero_geometry_nodes"]; ok {
			t.Errorf("Expected zero_geometry_nodes to be omitted when 0, got %v", result["zero_geometry_nodes"])
		}
	})

	t.Run("LayoutTree_CanvasOffsetWarning", func(t *testing.T) {
		figmaLayout := `[
			{"id":"1","name":"frame","x":100,"y":50,"w":400,"h":300},
			{"id":"2","name":"child","x":150,"y":100,"w":100,"h":50,"parent":"1"}
		]`
		webLayout := `[
			{"selector":".frame","x":0,"y":0,"w":400,"h":300},
			{"selector":".child","x":50,"y":50,"w":100,"h":50,"parent":".frame"}
		]`
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayout,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "mismatch" {
			t.Errorf("Expected status to remain mismatch, got %v", result["status"])
		}
		got, ok := result["canvas_offset_warning"].(string)
		if !ok || !strings.Contains(got, "dx: 100 px, dy: 50 px") {
			t.Errorf("Expected canvas_offset_warning with uniform offset, got %v", result["canvas_offset_warning"])
		}
	})

	// =================================================================
	// 2.4.2. layout_tree モード: 解決できない parent 参照の通知
	// =================================================================
	t.Run("LayoutTree_UnresolvedParentRefs", func(t *testing.T) {
		figmaLayout := `[
			{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"id": "2", "name": "logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "999"}
		]`
		webLayout := `[
			{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"selector": ".logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": ".foo"}
		]`
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayout,
					"threshold":    0.15,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" {
			t.Errorf("Expected status to remain success, got %v", result["status"])
		}
		if result["match_rate"] != "100.00%" {
			t.Errorf("Expected match_rate 100.00%% with absolute-coordinate fallback, got %v", result["match_rate"])
		}
		refs, ok := result["unresolved_parent_refs"].([]interface{})
		if !ok || len(refs) != 2 || refs[0] != "Figma: '999'" || refs[1] != "Web: '.foo'" {
			t.Errorf("Expected unresolved_parent_refs=[Figma: '999' Web: '.foo'], got %v", result["unresolved_parent_refs"])
		}
		if _, ok := result["duplicate_node_identifiers"]; ok {
			t.Errorf("duplicate_node_identifiers should be omitted when empty: %v", result["duplicate_node_identifiers"])
		}
		if _, ok := result["duplicate_web_selectors"]; ok {
			t.Errorf("duplicate_web_selectors should be omitted when empty: %v", result["duplicate_web_selectors"])
		}
		if _, ok := result["duplicate_ids"]; ok {
			t.Errorf("duplicate_ids should be omitted when empty: %v", result["duplicate_ids"])
		}
		if _, ok := result["duplicate_selectors"]; ok {
			t.Errorf("duplicate_selectors should be omitted when empty: %v", result["duplicate_selectors"])
		}
	})

	// =================================================================
	// 2.4.3. layout_tree モード: 重複 id / selector の通知
	// =================================================================
	t.Run("LayoutTree_DuplicateNodeIdentifiers", func(t *testing.T) {
		figmaLayout := `[
			{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"id": "1", "name": "header-dup", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"id": "2", "name": "logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "1"}
		]`
		webLayout := `[
			{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"selector": ".item", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "#header"},
			{"selector": ".item", "x": 200, "y": 200, "w": 50, "h": 50}
		]`
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayout,
					"threshold":    0.15,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		dups, ok := result["duplicate_node_identifiers"].([]interface{})
		if !ok || len(dups) != 2 || dups[0] != "Figma: '1'" || dups[1] != "Web: '.item'" {
			t.Errorf("Expected duplicate_node_identifiers=[Figma: '1' Web: '.item'], got %v", result["duplicate_node_identifiers"])
		}
		webDups, ok := result["duplicate_web_selectors"].([]interface{})
		if !ok || len(webDups) != 1 || webDups[0] != ".item" {
			t.Errorf("Expected duplicate_web_selectors=[.item], got %v", result["duplicate_web_selectors"])
		}
		// Issue #1041: 接頭辞なし一覧 duplicate_ids / duplicate_selectors。
		dupIDs, ok := result["duplicate_ids"].([]interface{})
		if !ok || len(dupIDs) != 1 || dupIDs[0] != "1" {
			t.Errorf("Expected duplicate_ids=[1], got %v", result["duplicate_ids"])
		}
		dupSels, ok := result["duplicate_selectors"].([]interface{})
		if !ok || len(dupSels) != 1 || dupSels[0] != ".item" {
			t.Errorf("Expected duplicate_selectors=[.item], got %v", result["duplicate_selectors"])
		}
	})

	// Issue #790: layout_integrity でも重複 selector を duplicate_web_selectors
	// で返し、status / issue_count は変えない。
	t.Run("LayoutIntegrity_DuplicateWebSelectors", func(t *testing.T) {
		webLayout := `[
			{"selector": ".card", "x": 0, "y": 0, "w": 300, "h": 100},
			{"selector": ".card", "x": 0, "y": 200, "w": 300, "h": 100}
		]`
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":       "layout_integrity",
					"web_layout": webLayout,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" || result["issue_count"] != float64(0) {
			t.Errorf("Expected status / issue_count unchanged, got status=%v issue_count=%v", result["status"], result["issue_count"])
		}
		webDups, ok := result["duplicate_web_selectors"].([]interface{})
		if !ok || len(webDups) != 1 || webDups[0] != ".card" {
			t.Errorf("Expected duplicate_web_selectors=[.card], got %v", result["duplicate_web_selectors"])
		}
		// Issue #1041: layout_integrity でも duplicate_selectors を返す。
		dupSels, ok := result["duplicate_selectors"].([]interface{})
		if !ok || len(dupSels) != 1 || dupSels[0] != ".card" {
			t.Errorf("Expected duplicate_selectors=[.card], got %v", result["duplicate_selectors"])
		}
		// Issue #1424: layout_integrity でも duplicate_node_identifiers を返す。
		dups, ok := result["duplicate_node_identifiers"].([]interface{})
		if !ok || len(dups) != 1 || dups[0] != "Web: '.card'" {
			t.Errorf("Expected duplicate_node_identifiers=[Web: '.card'], got %v", result["duplicate_node_identifiers"])
		}

		// 重複がない入力ではフィールド自体を返さない。
		uniqueReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":       "layout_integrity",
					"web_layout": `[{"selector": ".card", "x": 0, "y": 0, "w": 300, "h": 100}]`,
				},
			},
		}
		uniqueRes, err := compareDesignHandler(context.Background(), uniqueReq)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var uniqueResult map[string]interface{}
		json.Unmarshal([]byte(uniqueRes.Content[0].(mcp.TextContent).Text), &uniqueResult)
		if _, ok := uniqueResult["duplicate_web_selectors"]; ok {
			t.Errorf("duplicate_web_selectors should be omitted when empty: %v", uniqueResult["duplicate_web_selectors"])
		}
		if _, ok := uniqueResult["duplicate_selectors"]; ok {
			t.Errorf("duplicate_selectors should be omitted when empty: %v", uniqueResult["duplicate_selectors"])
		}
		if _, ok := uniqueResult["duplicate_node_identifiers"]; ok {
			t.Errorf("duplicate_node_identifiers should be omitted when empty: %v", uniqueResult["duplicate_node_identifiers"])
		}
	})

	// =================================================================
	// 2.5. layout_tree モード: 重複マッチ防止のテスト
	// =================================================================
	t.Run("LayoutTree_NoDuplicateMatch", func(t *testing.T) {
		// Figma側に3ノードあるが、Web側には実質2ノードしかない（childA と childB が同じ位置を指す）。
		// 従来は複数のFigmaノードが同一Webノードにマッチし一致率が水増しされていた。
		// 修正後は1対1対応が保証され、一致率が正しく下がるはず。
		figmaLayout := `[
			{"id": "1", "name": "container", "x": 0, "y": 0, "w": 500, "h": 500},
			{"id": "2", "name": "childA", "x": 10, "y": 10, "w": 480, "h": 480, "parent": "1"},
			{"id": "3", "name": "childB", "x": 10, "y": 10, "w": 480, "h": 480, "parent": "1"}
		]`

		// Web側: container と childA の2ノードのみ（childB に対応するノードがない）
		webLayoutDuplicate := `[
			{"selector": "#container", "x": 0, "y": 0, "w": 500, "h": 500},
			{"selector": ".childA", "x": 10, "y": 10, "w": 480, "h": 480, "parent": "#container"}
		]`

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutDuplicate,
					"threshold":    0.15,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)

		// Figma 3ノード中、Webノードは2つしかないため、1ノードはマッチできない。
		// 重複マッチが防止されていれば一致率は 66.67% 以下になるはず。
		if result["match_rate"] == "100.00%" {
			t.Errorf("Expected match rate to be less than 100%% (duplicate match prevention), got %v", result["match_rate"])
		}
		if result["status"] != "mismatch" {
			t.Errorf("Expected mismatch status due to unmatched node, got status=%v, rate=%v", result["status"], result["match_rate"])
		}
	})

	// =================================================================
	// 2.6. layout_tree モード: Web側未マッチノードの報告テスト
	// =================================================================
	t.Run("LayoutTree_UnmatchedWebNode", func(t *testing.T) {
		// Figma側に2ノード、Web側に3ノード（余分な .banner がある）。
		// Figmaノードはすべてマッチするが、.banner はどのFigmaノードにも
		// 対応付けられないため、details に報告されるはず。
		figmaLayout := `[
			{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"id": "2", "name": "logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "1"}
		]`

		webLayoutExtra := `[
			{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"selector": ".logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "#header"},
			{"selector": ".banner", "x": 400, "y": 300, "w": 200, "h": 100, "parent": "#header"}
		]`

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutExtra,
					"threshold":    0.15,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)

		// Figma側のノードはすべてマッチするため一致率は100%
		if result["status"] != "success" || result["match_rate"] != "100.00%" {
			t.Errorf("Expected success and 100%% match (all Figma nodes matched), got status=%v, rate=%v", result["status"], result["match_rate"])
		}

		// 余分な .banner が未マッチWebノードとして details に報告されるはず
		details, ok := result["details"].([]interface{})
		if !ok {
			t.Fatalf("Expected details array in result, got %v", result["details"])
		}
		found := false
		for _, d := range details {
			if s, ok := d.(string); ok && strings.Contains(s, ".banner") && strings.Contains(s, "did not match any Figma node") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("Expected details to report unmatched Web node '.banner', got %v", details)
		}

		// 余分な Web ノードは構造化フィールド (extra_web_count / extra_web_nodes) でも
		// 報告されるはず（クライアントは文字列パースなしで対象を特定できる）
		if got := result["extra_web_count"]; got != float64(1) {
			t.Errorf("Expected extra_web_count=1, got %v", got)
		}
		extraNodes, hasExtra := result["extra_web_nodes"].([]interface{})
		if !hasExtra || len(extraNodes) != 1 || extraNodes[0] != ".banner" {
			t.Errorf("Expected extra_web_nodes=[\".banner\"], got %v", result["extra_web_nodes"])
		}
	})

	// =================================================================
	// 2.7. layout_tree モード: ignore_nodes で全件除外された場合の skipped
	// =================================================================
	t.Run("LayoutTree_AllIgnored_Skipped", func(t *testing.T) {
		figmaLayout := `[
			{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"id": "2", "name": "logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "1"}
		]`
		webLayout := `[
			{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"selector": ".logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "#header"}
		]`

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayout,
					"ignore_nodes": "header, #header, logo, .logo",
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "skipped" {
			t.Errorf("Expected skipped status when all nodes are excluded by ignore_nodes, got status=%v", result["status"])
		}
		if got := result["ignored_count"]; got != float64(4) {
			t.Errorf("Expected ignored_count=4, got %v", got)
		}
		ignoredAll, ok := result["ignored_nodes"].([]interface{})
		if !ok || len(ignoredAll) != 4 {
			t.Errorf("Expected ignored_nodes length to match ignored_count=4, got %v", result["ignored_nodes"])
		}
		details, ok := result["details"].([]interface{})
		if !ok || len(details) == 0 {
			t.Fatalf("Expected details array, got %v", result["details"])
		}
		if s, ok := details[0].(string); !ok || !strings.Contains(s, "ignore_nodes") {
			t.Errorf("Expected details to mention ignore_nodes exclusion, got %v", details)
		}
	})

	// =================================================================
	// 2.8. layout_tree モード: 空入力時にどちら側が空かを明示
	// =================================================================
	t.Run("LayoutTree_EmptySideMessages", func(t *testing.T) {
		figmaOnly := `[{"id":"1","name":"a","x":0,"y":0,"w":100,"h":100}]`
		webOnly := `[{"selector":".a","x":0,"y":0,"w":100,"h":100}]`

		cases := []struct {
			figma   string
			web     string
			wantMsg string
		}{
			{"[]", webOnly, "Figma layout node data is empty"},
			{figmaOnly, "[]", "Web layout node data is empty"},
			{"[]", "[]", "Both Figma and Web layout node data are empty"},
		}
		for _, c := range cases {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "layout_tree",
						"figma_layout": c.figma,
						"web_layout":   c.web,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "mismatch" {
				t.Errorf("Expected mismatch for empty input (%q), got status=%v", c.wantMsg, result["status"])
			}
			details, ok := result["details"].([]interface{})
			if !ok || len(details) != 1 {
				t.Fatalf("Expected exactly 1 detail, got %v", result["details"])
			}
			if s, ok := details[0].(string); !ok || s != c.wantMsg {
				t.Errorf("Expected detail %q, got %v", c.wantMsg, details[0])
			}
		}
	})

	// =================================================================
	// 2.8b. layout_tree: Web 空 + Figma 側だけ ignore しても空側を誤報しない
	// =================================================================
	t.Run("LayoutTree_EmptyWebWithIgnoredFigma", func(t *testing.T) {
		figmaLayout := `[
			{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"id": "2", "name": "logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "1"}
		]`
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   "[]",
					"ignore_nodes": "logo",
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "mismatch" {
			t.Errorf("Expected mismatch when Web layout is empty, got status=%v", result["status"])
		}
		if got := result["ignored_count"]; got != float64(1) {
			t.Errorf("Expected ignored_count=1, got %v", got)
		}
		details, ok := result["details"].([]interface{})
		if !ok || len(details) == 0 {
			t.Fatalf("Expected details array, got %v", result["details"])
		}
		s, _ := details[0].(string)
		if !strings.Contains(s, "Web layout node data is empty") {
			t.Errorf("Expected details to point at empty Web input, got %v", details)
		}
		if strings.Contains(s, "All Web nodes were excluded") {
			t.Errorf("Did not expect all-excluded skipped message for originally empty Web, got %v", details)
		}
	})

	// =================================================================
	// 2.9. layout_tree モード: サイズ0の親を持つ子ノードの比較
	// =================================================================
	t.Run("LayoutTree_ZeroSizeParent", func(t *testing.T) {
		figmaLayout := `[
			{"id": "1", "name": "collapsed", "x": 0, "y": 0, "w": 0, "h": 0},
			{"id": "2", "name": "child", "x": 10, "y": 10, "w": 50, "h": 50, "parent": "1"}
		]`

		// 子の絶対座標が大きく異なるケース: サイズ0の親を持つ子は従来 (0,0,0,0) 同士で
		// 常に一致扱いになったが、絶対座標フォールバックにより不一致になる
		webFar := `[
			{"selector": "#collapsed", "x": 0, "y": 0, "w": 0, "h": 0},
			{"selector": ".child", "x": 500, "y": 400, "w": 50, "h": 50, "parent": "#collapsed"}
		]`
		reqFar := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webFar,
					"threshold":    0.15,
				},
			},
		}
		resFar, err := compareDesignHandler(context.Background(), reqFar)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultFar map[string]interface{}
		json.Unmarshal([]byte(resFar.Content[0].(mcp.TextContent).Text), &resultFar)
		if resultFar["status"] != "mismatch" {
			t.Errorf("Expected mismatch when child of zero-size parent is far away, got status=%v, rate=%v", resultFar["status"], resultFar["match_rate"])
		}

		// 子の絶対座標が同じケース: 一致扱いになる
		webSame := `[
			{"selector": "#collapsed", "x": 0, "y": 0, "w": 0, "h": 0},
			{"selector": ".child", "x": 10, "y": 10, "w": 50, "h": 50, "parent": "#collapsed"}
		]`
		reqSame := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webSame,
					"threshold":    0.15,
				},
			},
		}
		resSame, err := compareDesignHandler(context.Background(), reqSame)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultSame map[string]interface{}
		json.Unmarshal([]byte(resSame.Content[0].(mcp.TextContent).Text), &resultSame)
		if resultSame["status"] != "success" || resultSame["match_rate"] != "100.00%" {
			t.Errorf("Expected success and 100%% match for same absolute coords, got status=%v, rate=%v", resultSame["status"], resultSame["match_rate"])
		}
	})

	// =================================================================
	// 2.9.1. layout_tree モード: 片側だけ絶対座標モードの場合の対称な比較
	// =================================================================
	// 親なし（またはサイズ0の親）のノードは絶対座標モード、通常の親を持つノードは
	// 相対比率 (0-1) モードで比較される。従来はペアの片側だけ絶対座標モードの場合に
	// 絶対px値と比率を直接比較して常に不一致になっていたが、両側を絶対座標にそろえる
	// ことで対称化されることを検証する。
	t.Run("LayoutTree_MixedModeSymmetricCompare", func(t *testing.T) {
		// ケース1: Figma側の親参照がリスト内に存在しない（親なし扱い = 絶対座標モード）、
		// Web側は通常の親（相対比率モード）。絶対座標が同一なら一致する。
		// 修正前は (100,100,50,50) vs 比率 (0.2,0.2,0.1,0.1) の非対称比較で必ず不一致だった。
		figmaOrphanParent := `[
			{"id": "2", "name": "child", "x": 100, "y": 100, "w": 50, "h": 50, "parent": "1"}
		]`
		webNormalParent := `[
			{"selector": "#wrapper", "x": 0, "y": 0, "w": 500, "h": 500},
			{"selector": ".child", "x": 100, "y": 100, "w": 50, "h": 50, "parent": "#wrapper"}
		]`
		req1 := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaOrphanParent,
					"web_layout":   webNormalParent,
					"threshold":    0.15,
				},
			},
		}
		res1, err := compareDesignHandler(context.Background(), req1)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result1 map[string]interface{}
		json.Unmarshal([]byte(res1.Content[0].(mcp.TextContent).Text), &result1)
		if result1["status"] != "success" || result1["match_rate"] != "100.00%" {
			t.Errorf("Expected success and 100%% match for symmetric absolute compare, got status=%v, rate=%v", result1["status"], result1["match_rate"])
		}
		if got := result1["matched_nodes"]; got != float64(1) {
			t.Errorf("Expected matched_nodes=1, got %v", got)
		}
		if got := result1["absolute_mode_pairs"]; got != float64(1) {
			t.Errorf("Expected absolute_mode_pairs=1, got %v", got)
		}
		// absolute_mode_pairs の内訳として、絶対座標で比較した Figma ノード名を返す
		if nodes, ok := result1["absolute_mode_nodes"].([]interface{}); !ok || len(nodes) != 1 || nodes[0] != "child" {
			t.Errorf("Expected absolute_mode_nodes=[child], got %v", result1["absolute_mode_nodes"])
		}

		// 絶対座標比較が 0 件なら absolute_mode_nodes は省略する（ルートを除外して相対比較のみにする）
		reqRel := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": `[{"id": "1", "name": "wrapper", "x": 0, "y": 0, "w": 500, "h": 500}, {"id": "2", "name": "child", "x": 100, "y": 100, "w": 50, "h": 50, "parent": "1"}]`,
					"web_layout":   webNormalParent,
					"threshold":    0.15,
					"ignore_nodes": "wrapper,#wrapper",
				},
			},
		}
		resRel, err := compareDesignHandler(context.Background(), reqRel)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultRel map[string]interface{}
		json.Unmarshal([]byte(resRel.Content[0].(mcp.TextContent).Text), &resultRel)
		if got := resultRel["absolute_mode_pairs"]; got != float64(0) {
			t.Errorf("Expected absolute_mode_pairs=0 with only relative pairs, got %v (details=%v)", got, resultRel["details"])
		}
		if _, ok := resultRel["absolute_mode_nodes"]; ok {
			t.Errorf("Expected no absolute_mode_nodes when absolute_mode_pairs=0, got %v", resultRel["absolute_mode_nodes"])
		}

		// ケース2: 同じ構成だが絶対座標が実際に異なる場合は不一致のまま
		// （対称化によって誤一致が生まれないことの保証）
		webShifted := `[
			{"selector": "#wrapper", "x": 0, "y": 0, "w": 500, "h": 500},
			{"selector": ".child", "x": 300, "y": 200, "w": 50, "h": 50, "parent": "#wrapper"}
		]`
		req2 := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaOrphanParent,
					"web_layout":   webShifted,
					"threshold":    0.15,
				},
			},
		}
		res2, err := compareDesignHandler(context.Background(), req2)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result2 map[string]interface{}
		json.Unmarshal([]byte(res2.Content[0].(mcp.TextContent).Text), &result2)
		if result2["status"] != "mismatch" {
			t.Errorf("Expected mismatch when absolute coords differ, got status=%v, rate=%v", result2["status"], result2["match_rate"])
		}
		if got := result2["matched_nodes"]; got != float64(0) {
			t.Errorf("Expected matched_nodes=0, got %v", got)
		}
		if _, ok := result2["matched_pairs"]; ok {
			t.Errorf("Expected no matched_pairs when matched_nodes=0, got %v", result2["matched_pairs"])
		}

		// ケース3: Figma側だけサイズ0の親（絶対座標モード）、Web側は通常の親。
		// 子の絶対座標が同じなら一致ペアが作られる（0x0のcollapsed自体は不一致のまま）。
		figmaZeroParent := `[
			{"id": "1", "name": "collapsed", "x": 0, "y": 0, "w": 0, "h": 0},
			{"id": "2", "name": "child", "x": 100, "y": 100, "w": 50, "h": 50, "parent": "1"}
		]`
		req3 := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaZeroParent,
					"web_layout":   webNormalParent,
					"threshold":    0.15,
				},
			},
		}
		res3, err := compareDesignHandler(context.Background(), req3)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result3 map[string]interface{}
		json.Unmarshal([]byte(res3.Content[0].(mcp.TextContent).Text), &result3)
		if got := result3["matched_nodes"]; got != float64(1) {
			t.Errorf("Expected matched_nodes=1 (child pair), got %v", got)
		}
		if got := result3["total_nodes"]; got != float64(2) {
			t.Errorf("Expected total_nodes=2, got %v", got)
		}
		if result3["match_rate"] != "50.00%" {
			t.Errorf("Expected match_rate=50.00%% (1 of 2), got %v", result3["match_rate"])
		}
		details3, ok := result3["details"].([]interface{})
		if !ok {
			t.Fatalf("Expected details array in result, got %v", result3["details"])
		}
		foundPair3 := false
		for _, d := range details3 {
			if s, ok := d.(string); ok && strings.Contains(s, "Matched: 'child' ↔ '.child'") {
				foundPair3 = true
				break
			}
		}
		if !foundPair3 {
			t.Errorf("Expected details to contain matched pair \"Matched: 'child' ↔ '.child'\", got %v", details3)
		}

		// ケース4: 逆向き - Figma側は通常の親（相対比率モード）、Web側だけサイズ0の親
		// （絶対座標モード）。子の絶対座標が同じなら一致ペアが作られる。
		figmaNormalParent := `[
			{"id": "1", "name": "frame", "x": 0, "y": 0, "w": 500, "h": 500},
			{"id": "2", "name": "child", "x": 100, "y": 100, "w": 50, "h": 50, "parent": "1"}
		]`
		webZeroParent := `[
			{"selector": "#collapsed", "x": 0, "y": 0, "w": 0, "h": 0},
			{"selector": ".child", "x": 100, "y": 100, "w": 50, "h": 50, "parent": "#collapsed"}
		]`
		req4 := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaNormalParent,
					"web_layout":   webZeroParent,
					"threshold":    0.15,
				},
			},
		}
		res4, err := compareDesignHandler(context.Background(), req4)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result4 map[string]interface{}
		json.Unmarshal([]byte(res4.Content[0].(mcp.TextContent).Text), &result4)
		if got := result4["matched_nodes"]; got != float64(1) {
			t.Errorf("Expected matched_nodes=1 (child pair), got %v", got)
		}
		if result4["match_rate"] != "50.00%" {
			t.Errorf("Expected match_rate=50.00%% (1 of 2), got %v", result4["match_rate"])
		}
		details4, ok := result4["details"].([]interface{})
		if !ok {
			t.Fatalf("Expected details array in result, got %v", result4["details"])
		}
		foundPair4 := false
		for _, d := range details4 {
			if s, ok := d.(string); ok && strings.Contains(s, "Matched: 'child' ↔ '.child'") {
				foundPair4 = true
				break
			}
		}
		if !foundPair4 {
			t.Errorf("Expected details to contain matched pair \"Matched: 'child' ↔ '.child'\", got %v", details4)
		}
	})

	// =================================================================
	// 2.10. layout_tree モード: 余分なWebノードの一致率反映 (count_extra_web)
	// =================================================================
	t.Run("LayoutTree_CountExtraWeb", func(t *testing.T) {
		figmaLayout := `[
			{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"id": "2", "name": "logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "1"}
		]`
		webLayoutExtra := `[
			{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"selector": ".logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "#header"},
			{"selector": ".banner", "x": 400, "y": 300, "w": 200, "h": 100, "parent": "#header"}
		]`

		// count_extra_web=true: 余分な .banner が分母に加算され 2/3=66.67% で mismatch
		reqOn := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":            "layout_tree",
					"figma_layout":    figmaLayout,
					"web_layout":      webLayoutExtra,
					"threshold":       0.15,
					"count_extra_web": true,
				},
			},
		}
		resOn, err := compareDesignHandler(context.Background(), reqOn)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultOn map[string]interface{}
		json.Unmarshal([]byte(resOn.Content[0].(mcp.TextContent).Text), &resultOn)
		if resultOn["status"] != "mismatch" || resultOn["match_rate"] != "66.67%" {
			t.Errorf("Expected mismatch with 66.67%% when count_extra_web=true, got status=%v, rate=%v", resultOn["status"], resultOn["match_rate"])
		}
		if got := resultOn["matched_nodes"]; got != float64(2) {
			t.Errorf("Expected matched_nodes=2, got %v", got)
		}
		if got := resultOn["total_nodes"]; got != float64(3) {
			t.Errorf("Expected total_nodes=3 (extra web node counted), got %v", got)
		}
		if got := resultOn["extra_web_count"]; got != float64(1) {
			t.Errorf("Expected extra_web_count=1, got %v", got)
		}
		if got := resultOn["count_extra_web"]; got != true {
			t.Errorf("Expected count_extra_web=true in response, got %v", got)
		}
		extraOn, hasExtraOn := resultOn["extra_web_nodes"].([]interface{})
		if !hasExtraOn || len(extraOn) != 1 || extraOn[0] != ".banner" {
			t.Errorf("Expected extra_web_nodes=[\".banner\"], got %v", resultOn["extra_web_nodes"])
		}

		// count_extra_web 未指定 (デフォルト false): 一致率には影響しない
		reqOff := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutExtra,
					"threshold":    0.15,
				},
			},
		}
		resOff, err := compareDesignHandler(context.Background(), reqOff)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultOff map[string]interface{}
		json.Unmarshal([]byte(resOff.Content[0].(mcp.TextContent).Text), &resultOff)
		if resultOff["status"] != "success" || resultOff["match_rate"] != "100.00%" {
			t.Errorf("Expected success with 100%% when count_extra_web is off, got status=%v, rate=%v", resultOff["status"], resultOff["match_rate"])
		}
		if got := resultOff["total_nodes"]; got != float64(2) {
			t.Errorf("Expected total_nodes=2 when count_extra_web is off, got %v", got)
		}

		// count_extra_web が false でも、余分な Web ノードの構造化レポートは返る
		// （分母への加算のみが本フラグで制御される）
		if got := resultOff["extra_web_count"]; got != float64(1) {
			t.Errorf("Expected extra_web_count=1 even when count_extra_web is off, got %v", got)
		}
		if got := resultOff["count_extra_web"]; got != false {
			t.Errorf("Expected count_extra_web=false in response when unset, got %v", got)
		}
		extraOff, hasExtraOff := resultOff["extra_web_nodes"].([]interface{})
		if !hasExtraOff || len(extraOff) != 1 || extraOff[0] != ".banner" {
			t.Errorf("Expected extra_web_nodes=[\".banner\"] even when count_extra_web is off, got %v", resultOff["extra_web_nodes"])
		}
	})

	// =================================================================
	// 2.10b. layout_tree モード: max_details で details を切り詰める
	// =================================================================
	t.Run("LayoutTree_MaxDetails", func(t *testing.T) {
		figmaLayout := `[
			{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"id": "2", "name": "logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "1"},
			{"id": "3", "name": "nav", "x": 600, "y": 10, "w": 380, "h": 80, "parent": "1"}
		]`
		webLayout := `[
			{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"selector": ".logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "#header"},
			{"selector": ".nav", "x": 600, "y": 10, "w": 380, "h": 80, "parent": "#header"}
		]`

		reqAll := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayout,
					"threshold":    0.15,
				},
			},
		}
		resAll, err := compareDesignHandler(context.Background(), reqAll)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultAll map[string]interface{}
		json.Unmarshal([]byte(resAll.Content[0].(mcp.TextContent).Text), &resultAll)
		detailsAll, ok := resultAll["details"].([]interface{})
		if !ok {
			t.Fatalf("Expected details array, got %v", resultAll["details"])
		}
		if len(detailsAll) != 5 {
			t.Fatalf("Expected 5 details when max_details is omitted (summary + abs-mode note + 3 pairs), got %d: %v", len(detailsAll), detailsAll)
		}
		if _, ok := resultAll["details_omitted"]; ok {
			t.Errorf("details_omitted should be absent when max_details is omitted, got %v", resultAll["details_omitted"])
		}

		reqCap := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayout,
					"threshold":    0.15,
					"max_details":  2.0,
				},
			},
		}
		resCap, err := compareDesignHandler(context.Background(), reqCap)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultCap map[string]interface{}
		json.Unmarshal([]byte(resCap.Content[0].(mcp.TextContent).Text), &resultCap)
		detailsCap, ok := resultCap["details"].([]interface{})
		if !ok {
			t.Fatalf("Expected details array, got %v", resultCap["details"])
		}
		if len(detailsCap) != 4 {
			t.Fatalf("Expected summary + 2 kept details + omit line, got %d: %v", len(detailsCap), detailsCap)
		}
		summary, _ := detailsCap[0].(string)
		if !strings.Contains(summary, "Matched 3 out of 3 layout nodes (required pass rate: 98.00%)") {
			t.Errorf("Expected summary line with pass rate first, got %v", detailsCap[0])
		}
		omit, _ := detailsCap[len(detailsCap)-1].(string)
		if omit != "... and 2 more details omitted (max_details=2)" {
			t.Errorf("Expected omit line, got %q", omit)
		}
		if got := resultCap["details_omitted"]; got != float64(2) {
			t.Errorf("details_omitted=%v, want 2", got)
		}
	})

	t.Run("LayoutTree_MaxMatchedDetails", func(t *testing.T) {
		var figmaB, webB strings.Builder
		figmaB.WriteString("[")
		webB.WriteString("[")
		for i := 0; i < 25; i++ {
			if i > 0 {
				figmaB.WriteString(",")
				webB.WriteString(",")
			}
			fmt.Fprintf(&figmaB, `{"id":"%d","name":"n%d","x":%d,"y":0,"w":10,"h":10}`, i, i, i*20)
			fmt.Fprintf(&webB, `{"selector":".n%d","x":%d,"y":0,"w":10,"h":10}`, i, i*20)
		}
		figmaB.WriteString("]")
		webB.WriteString("]")
		call := func(extra map[string]any) map[string]interface{} {
			args := map[string]any{"mode": "layout_tree", "figma_layout": figmaB.String(), "web_layout": webB.String(), "absolute_tolerance_px": 5.0}
			for k, v := range extra {
				args[k] = v
			}
			res, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: args}})
			if err != nil {
				t.Fatal(err)
			}
			if res.IsError {
				t.Fatalf("handler error: %s", res.Content[0].(mcp.TextContent).Text)
			}
			var m map[string]interface{}
			if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &m); err != nil {
				t.Fatal(err)
			}
			return m
		}
		matchedLines := func(m map[string]interface{}) (int, string) {
			details, _ := m["details"].([]interface{})
			n := 0
			omit := ""
			for _, d := range details {
				s, _ := d.(string)
				if strings.HasPrefix(s, "Matched:") {
					n++
				}
				if strings.Contains(s, "more matched pairs omitted") {
					omit = s
				}
			}
			return n, omit
		}
		// 未指定 = 既定 20。matched_nodes は 25 のまま。
		m := call(nil)
		if n, omit := matchedLines(m); n != 20 || omit != "... and 5 more matched pairs omitted (max_matched_details=20)" {
			t.Errorf("default: matched lines=%d omit=%q", n, omit)
		}
		if m["matched_nodes"] != float64(25) {
			t.Errorf("matched_nodes=%v, want 25", m["matched_nodes"])
		}
		// 明示 0 = 無制限、明示 5 = 上限 5。
		if n, omit := matchedLines(call(map[string]any{"max_matched_details": 0.0})); n != 25 || omit != "" {
			t.Errorf("explicit 0: matched=%d omit=%q", n, omit)
		}
		if n, omit := matchedLines(call(map[string]any{"max_matched_details": 5.0})); n != 5 || omit != "... and 20 more matched pairs omitted (max_matched_details=5)" {
			t.Errorf("explicit 5: matched=%d omit=%q", n, omit)
		}
		// 負数はエラー。
		res, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: map[string]any{"mode": "layout_tree", "figma_layout": figmaB.String(), "web_layout": webB.String(), "max_matched_details": -1.0}}})
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError || !strings.Contains(res.Content[0].(mcp.TextContent).Text, "max_matched_details must be >= 0") {
			t.Errorf("negative max_matched_details should error, got %v", res.Content[0].(mcp.TextContent).Text)
		}
	})

	// =================================================================
	// 2.10c. layout_tree モード: max_details で mismatched_pairs 等も切り詰める
	// =================================================================
	t.Run("LayoutTree_MaxDetails_StructuredArrays", func(t *testing.T) {
		// exceeds_tolerance のペアは usedWeb に入らないため、ずれノードだけでは
		// extra_web_nodes が膨れる。pairs と extras は別フィクスチャで検証する。
		t.Run("matched_pairs", func(t *testing.T) {
			figmaLayout := `[
				{"id": "1", "name": "a", "x": 0, "y": 0, "w": 100, "h": 40},
				{"id": "2", "name": "b", "x": 0, "y": 50, "w": 100, "h": 40},
				{"id": "3", "name": "c", "x": 0, "y": 100, "w": 100, "h": 40},
				{"id": "4", "name": "d", "x": 0, "y": 150, "w": 100, "h": 40}
			]`
			webLayout := `[
				{"selector": "#a", "x": 0, "y": 0, "w": 100, "h": 40},
				{"selector": "#b", "x": 0, "y": 50, "w": 100, "h": 40},
				{"selector": "#c", "x": 0, "y": 100, "w": 100, "h": 40},
				{"selector": "#d", "x": 0, "y": 150, "w": 100, "h": 40}
			]`
			call := func(extra map[string]any) map[string]interface{} {
				args := map[string]any{"mode": "layout_tree", "figma_layout": figmaLayout, "web_layout": webLayout}
				for k, v := range extra {
					args[k] = v
				}
				res, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: args}})
				if err != nil {
					t.Fatalf("handler failed: %v", err)
				}
				var out map[string]interface{}
				json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &out)
				return out
			}

			all := call(nil)
			if pairs, ok := all["matched_pairs"].([]interface{}); !ok || len(pairs) != 4 {
				t.Fatalf("Expected 4 matched_pairs without cap, got %v", all["matched_pairs"])
			}
			if _, ok := all["matched_pairs_omitted"]; ok {
				t.Errorf("matched_pairs_omitted should be absent without cap, got %v", all["matched_pairs_omitted"])
			}

			capped := call(map[string]any{"max_details": 2.0})
			if pairs, ok := capped["matched_pairs"].([]interface{}); !ok || len(pairs) != 2 {
				t.Fatalf("Expected 2 matched_pairs with max_details=2, got %v", capped["matched_pairs"])
			}
			if got := capped["matched_pairs_omitted"]; got != float64(2) {
				t.Errorf("matched_pairs_omitted=%v, want 2", got)
			}
			if got := capped["matched_nodes"]; got != float64(4) {
				t.Errorf("matched_nodes=%v, want 4 (full count)", got)
			}
		})

		t.Run("mismatched_pairs", func(t *testing.T) {
			figmaLayout := `[
				{"id": "1", "name": "a", "x": 0, "y": 0, "w": 100, "h": 40},
				{"id": "2", "name": "b", "x": 0, "y": 50, "w": 100, "h": 40},
				{"id": "3", "name": "c", "x": 0, "y": 100, "w": 100, "h": 40},
				{"id": "4", "name": "d", "x": 0, "y": 150, "w": 100, "h": 40}
			]`
			webLayout := `[
				{"selector": "#a", "x": 80, "y": 0, "w": 100, "h": 40},
				{"selector": "#b", "x": 80, "y": 50, "w": 100, "h": 40},
				{"selector": "#c", "x": 80, "y": 100, "w": 100, "h": 40},
				{"selector": "#d", "x": 80, "y": 150, "w": 100, "h": 40}
			]`

			reqAll := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "layout_tree",
						"figma_layout": figmaLayout,
						"web_layout":   webLayout,
						"threshold":    0.01,
					},
				},
			}
			resAll, err := compareDesignHandler(context.Background(), reqAll)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var resultAll map[string]interface{}
			json.Unmarshal([]byte(resAll.Content[0].(mcp.TextContent).Text), &resultAll)
			pairsAll, ok := resultAll["mismatched_pairs"].([]interface{})
			if !ok || len(pairsAll) != 4 {
				t.Fatalf("Expected 4 mismatched_pairs without cap, got %v", resultAll["mismatched_pairs"])
			}
			if _, ok := resultAll["mismatched_pairs_omitted"]; ok {
				t.Errorf("mismatched_pairs_omitted should be absent without cap, got %v", resultAll["mismatched_pairs_omitted"])
			}

			reqCap := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "layout_tree",
						"figma_layout": figmaLayout,
						"web_layout":   webLayout,
						"threshold":    0.01,
						"max_details":  2.0,
					},
				},
			}
			resCap, err := compareDesignHandler(context.Background(), reqCap)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var resultCap map[string]interface{}
			json.Unmarshal([]byte(resCap.Content[0].(mcp.TextContent).Text), &resultCap)

			pairsCap, ok := resultCap["mismatched_pairs"].([]interface{})
			if !ok || len(pairsCap) != 2 {
				t.Fatalf("Expected 2 mismatched_pairs with max_details=2, got %v", resultCap["mismatched_pairs"])
			}
			if got := resultCap["mismatched_pairs_omitted"]; got != float64(2) {
				t.Errorf("mismatched_pairs_omitted=%v, want 2", got)
			}
			nodesCap, ok := resultCap["mismatched_nodes"].([]interface{})
			if !ok || len(nodesCap) != 2 {
				t.Fatalf("Expected 2 mismatched_nodes with max_details=2, got %v", resultCap["mismatched_nodes"])
			}
			if got := resultCap["mismatched_nodes_omitted"]; got != float64(2) {
				t.Errorf("mismatched_nodes_omitted=%v, want 2", got)
			}
			if _, ok := resultAll["mismatched_nodes_omitted"]; ok {
				t.Errorf("mismatched_nodes_omitted should be absent without cap, got %v", resultAll["mismatched_nodes_omitted"])
			}
		})

		t.Run("mismatched_nodes_omitted_differs_from_pairs", func(t *testing.T) {
			// Figma 4 / Web 3: 3 件が tolerance 超過、1 件が候補枯渇 → pairs 4 件・nodes 3 件
			figmaLayout := `[
				{"id": "1", "name": "a", "x": 0, "y": 0, "w": 100, "h": 40},
				{"id": "2", "name": "b", "x": 0, "y": 50, "w": 100, "h": 40},
				{"id": "3", "name": "c", "x": 0, "y": 100, "w": 100, "h": 40},
				{"id": "4", "name": "d", "x": 0, "y": 150, "w": 100, "h": 40}
			]`
			webLayout := `[
				{"selector": "#a", "x": 80, "y": 0, "w": 100, "h": 40},
				{"selector": "#b", "x": 80, "y": 50, "w": 100, "h": 40},
				{"selector": "#c", "x": 80, "y": 100, "w": 100, "h": 40}
			]`
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "layout_tree",
						"figma_layout": figmaLayout,
						"web_layout":   webLayout,
						"threshold":    0.01,
						"max_details":  2.0,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if got := result["mismatched_pairs_omitted"]; got != float64(2) {
				t.Errorf("mismatched_pairs_omitted=%v, want 2", got)
			}
			if got := result["mismatched_nodes_omitted"]; got != float64(1) {
				t.Errorf("mismatched_nodes_omitted=%v, want 1", got)
			}
		})

		t.Run("extra_web_nodes", func(t *testing.T) {
			// 全ペア一致 + 余分 Web 3 件 → extra_web_nodes だけが切り詰め対象
			figmaLayout := `[
				{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100}
			]`
			webLayout := `[
				{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
				{"selector": ".extra1", "x": 0, "y": 200, "w": 10, "h": 10},
				{"selector": ".extra2", "x": 20, "y": 200, "w": 10, "h": 10},
				{"selector": ".extra3", "x": 40, "y": 200, "w": 10, "h": 10}
			]`

			reqAll := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "layout_tree",
						"figma_layout": figmaLayout,
						"web_layout":   webLayout,
						"threshold":    0.15,
					},
				},
			}
			resAll, err := compareDesignHandler(context.Background(), reqAll)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var resultAll map[string]interface{}
			json.Unmarshal([]byte(resAll.Content[0].(mcp.TextContent).Text), &resultAll)
			extraAll, ok := resultAll["extra_web_nodes"].([]interface{})
			if !ok || len(extraAll) != 3 {
				t.Fatalf("Expected 3 extra_web_nodes without cap, got %v", resultAll["extra_web_nodes"])
			}

			reqCap := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "layout_tree",
						"figma_layout": figmaLayout,
						"web_layout":   webLayout,
						"threshold":    0.15,
						"max_details":  2.0,
					},
				},
			}
			resCap, err := compareDesignHandler(context.Background(), reqCap)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var resultCap map[string]interface{}
			json.Unmarshal([]byte(resCap.Content[0].(mcp.TextContent).Text), &resultCap)

			extraCap, ok := resultCap["extra_web_nodes"].([]interface{})
			if !ok || len(extraCap) != 2 {
				t.Fatalf("Expected 2 extra_web_nodes with max_details=2, got %v", resultCap["extra_web_nodes"])
			}
			if got := resultCap["extra_web_nodes_omitted"]; got != float64(1) {
				t.Errorf("extra_web_nodes_omitted=%v, want 1", got)
			}
			if got := resultCap["extra_web_count"]; got != float64(3) {
				t.Errorf("extra_web_count=%v, want 3 (full count)", got)
			}
		})
	})

	// =================================================================
	// 2.11. layout_tree モード: threshold=0 / pass_rate=0 は有効値
	// =================================================================
	t.Run("LayoutTree_ZeroThresholdAndPassRate", func(t *testing.T) {
		figmaLayout := `[
			{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"id": "2", "name": "logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "1"},
			{"id": "3", "name": "nav", "x": 600, "y": 10, "w": 380, "h": 80, "parent": "1"}
		]`
		webLayoutCorrect := `[
			{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"selector": ".logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "#header"},
			{"selector": ".nav", "x": 600, "y": 10, "w": 380, "h": 80, "parent": "#header"}
		]`
		webLayoutIncorrect := `[
			{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"selector": ".logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "#header"},
			{"selector": ".nav", "x": 200, "y": 10, "w": 380, "h": 80, "parent": "#header"}
		]`

		// threshold=0 (完全一致要求) はデフォルト 0.15 へ上書きされず、正確に一致していれば成功
		reqZeroT := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutCorrect,
					"threshold":    0.0,
				},
			},
		}
		resZeroT, err := compareDesignHandler(context.Background(), reqZeroT)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultZeroT map[string]interface{}
		json.Unmarshal([]byte(resZeroT.Content[0].(mcp.TextContent).Text), &resultZeroT)
		if resultZeroT["status"] != "success" || resultZeroT["match_rate"] != "100.00%" {
			t.Errorf("Expected success with threshold=0 for exact match, got status=%v, rate=%v", resultZeroT["status"], resultZeroT["match_rate"])
		}

		// pass_rate=0 はデフォルト 98.0 へ上書きされず、66.67% でも成功扱いになる
		reqZeroP := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutIncorrect,
					"pass_rate":    0.0,
				},
			},
		}
		resZeroP, err := compareDesignHandler(context.Background(), reqZeroP)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultZeroP map[string]interface{}
		json.Unmarshal([]byte(resZeroP.Content[0].(mcp.TextContent).Text), &resultZeroP)
		if resultZeroP["status"] != "success" {
			t.Errorf("Expected success with pass_rate=0 despite 66.67%% match, got status=%v", resultZeroP["status"])
		}
	})

	// =================================================================
	// 2.12. layout_tree モード: レイアウトJSONのファイルパス指定
	// =================================================================
	t.Run("LayoutTree_LayoutFilePath", func(t *testing.T) {
		figmaLayout := `[
			{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"id": "2", "name": "logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "1"}
		]`
		webLayout := `[
			{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"selector": ".logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "#header"}
		]`
		figmaPath := filepath.Join(tmpDir, "figma-layout.json")
		if err := os.WriteFile(figmaPath, []byte(figmaLayout), 0o644); err != nil {
			t.Fatalf("failed to write figma layout file: %v", err)
		}
		webPath := filepath.Join(tmpDir, "web-layout.json")
		if err := os.WriteFile(webPath, []byte(webLayout), 0o644); err != nil {
			t.Fatalf("failed to write web layout file: %v", err)
		}

		// パス指定のみ: インライン指定と同等の結果になる
		reqPath := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":              "layout_tree",
					"figma_layout_path": figmaPath,
					"web_layout_path":   webPath,
				},
			},
		}
		resPath, err := compareDesignHandler(context.Background(), reqPath)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultPath map[string]interface{}
		json.Unmarshal([]byte(resPath.Content[0].(mcp.TextContent).Text), &resultPath)
		if resultPath["status"] != "success" || resultPath["match_rate"] != "100.00%" {
			t.Errorf("Expected success and 100%% match via layout file paths, got status=%v, rate=%v", resultPath["status"], resultPath["match_rate"])
		}

		// インラインとパスの同時指定はエラー
		reqBoth := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":              "layout_tree",
					"figma_layout":      figmaLayout,
					"figma_layout_path": figmaPath,
					"web_layout":        webLayout,
				},
			},
		}
		resBoth, err := compareDesignHandler(context.Background(), reqBoth)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !resBoth.IsError {
			t.Errorf("Expected error when both figma_layout and figma_layout_path are specified, got content=%v", resBoth.Content[0].(mcp.TextContent).Text)
		}

		// figma側をどちらも指定しない場合はエラー
		reqNeither := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":       "layout_tree",
					"web_layout": webLayout,
				},
			},
		}
		resNeither, err := compareDesignHandler(context.Background(), reqNeither)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !resNeither.IsError {
			t.Errorf("Expected error when neither figma_layout nor figma_layout_path is specified, got content=%v", resNeither.Content[0].(mcp.TextContent).Text)
		}
	})

	// =================================================================
	// 2.12b. layout_tree モード: UTF-8 BOM 付き JSON（インライン / パス）
	// =================================================================
	t.Run("LayoutTree_UTF8BOM", func(t *testing.T) {
		figmaLayout := `[{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100}]`
		webLayout := `[{"selector":"#header","x":0,"y":0,"w":1000,"h":100}]`
		bomFigma := "\uFEFF" + figmaLayout
		bomWeb := "\uFEFF" + webLayout

		reqInline := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": bomFigma,
					"web_layout":   bomWeb,
				},
			},
		}
		resInline, err := compareDesignHandler(context.Background(), reqInline)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if resInline.IsError {
			t.Fatalf("Expected BOM-prefixed inline JSON to parse, got error: %v", resInline.Content[0].(mcp.TextContent).Text)
		}
		var resultInline map[string]interface{}
		json.Unmarshal([]byte(resInline.Content[0].(mcp.TextContent).Text), &resultInline)
		if resultInline["status"] != "success" || resultInline["match_rate"] != "100.00%" {
			t.Errorf("Expected success and 100%% match with BOM-prefixed inline JSON, got status=%v, rate=%v", resultInline["status"], resultInline["match_rate"])
		}

		figmaPath := filepath.Join(tmpDir, "figma-layout-bom.json")
		if err := os.WriteFile(figmaPath, []byte(bomFigma), 0o644); err != nil {
			t.Fatalf("failed to write figma layout file: %v", err)
		}
		webPath := filepath.Join(tmpDir, "web-layout-bom.json")
		if err := os.WriteFile(webPath, []byte(bomWeb), 0o644); err != nil {
			t.Fatalf("failed to write web layout file: %v", err)
		}

		reqPath := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":              "layout_tree",
					"figma_layout_path": figmaPath,
					"web_layout_path":   webPath,
				},
			},
		}
		resPath, err := compareDesignHandler(context.Background(), reqPath)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if resPath.IsError {
			t.Fatalf("Expected BOM-prefixed layout files to parse, got error: %v", resPath.Content[0].(mcp.TextContent).Text)
		}
		var resultPath map[string]interface{}
		json.Unmarshal([]byte(resPath.Content[0].(mcp.TextContent).Text), &resultPath)
		if resultPath["status"] != "success" || resultPath["match_rate"] != "100.00%" {
			t.Errorf("Expected success and 100%% match via BOM-prefixed layout file paths, got status=%v, rate=%v", resultPath["status"], resultPath["match_rate"])
		}
	})

	// =================================================================
	// 2.12c. layout_tree モード: 配列内の JSON null は入力エラー
	// =================================================================
	t.Run("LayoutTree_NullArrayElement", func(t *testing.T) {
		validFigma := `[{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100}]`
		validWeb := `[{"selector":"#header","x":0,"y":0,"w":1000,"h":100}]`

		reqFigma := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": `[{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},null]`,
					"web_layout":   validWeb,
				},
			},
		}
		resFigma, err := compareDesignHandler(context.Background(), reqFigma)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !resFigma.IsError {
			t.Fatal("expected IsError for null element in figma_layout")
		}
		gotFigma := resFigma.Content[0].(mcp.TextContent).Text
		if !strings.Contains(gotFigma, "failed to parse Figma layout JSON: element at index 1 is null") {
			t.Errorf("got %q", gotFigma)
		}

		reqWeb := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": validFigma,
					"web_layout":   `[null]`,
				},
			},
		}
		resWeb, err := compareDesignHandler(context.Background(), reqWeb)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !resWeb.IsError {
			t.Fatal("expected IsError for null element in web_layout")
		}
		gotWeb := resWeb.Content[0].(mcp.TextContent).Text
		if !strings.Contains(gotWeb, "failed to parse Web layout JSON: element at index 0 is null") {
			t.Errorf("got %q", gotWeb)
		}
	})

	// =================================================================
	// 2.12d. layout_tree モード: ネイティブ JSON 配列のインライン入力
	// =================================================================
	t.Run("LayoutTree_NativeJSONArray", func(t *testing.T) {
		figmaNative := []any{
			map[string]any{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100},
			map[string]any{"id": "2", "name": "logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "1"},
		}
		webNative := []any{
			map[string]any{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
			map[string]any{"selector": ".logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "#header"},
		}
		webString := `[{"selector":"#header","x":0,"y":0,"w":1000,"h":100},{"selector":".logo","x":10,"y":10,"w":100,"h":80,"parent":"#header"}]`

		reqNative := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaNative,
					"web_layout":   webNative,
				},
			},
		}
		resNative, err := compareDesignHandler(context.Background(), reqNative)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if resNative.IsError {
			t.Fatalf("Expected native JSON arrays to compare, got error: %v", resNative.Content[0].(mcp.TextContent).Text)
		}
		var resultNative map[string]interface{}
		json.Unmarshal([]byte(resNative.Content[0].(mcp.TextContent).Text), &resultNative)
		if resultNative["status"] != "success" || resultNative["match_rate"] != "100.00%" {
			t.Errorf("Expected success and 100%% match with native arrays, got status=%v, rate=%v", resultNative["status"], resultNative["match_rate"])
		}

		// 片側だけネイティブ配列、片側は従来の文字列でも成功する
		reqMixed := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaNative,
					"web_layout":   webString,
				},
			},
		}
		resMixed, err := compareDesignHandler(context.Background(), reqMixed)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if resMixed.IsError {
			t.Fatalf("Expected mixed string/array layout input to compare, got error: %v", resMixed.Content[0].(mcp.TextContent).Text)
		}
		var resultMixed map[string]interface{}
		json.Unmarshal([]byte(resMixed.Content[0].(mcp.TextContent).Text), &resultMixed)
		if resultMixed["status"] != "success" || resultMixed["match_rate"] != "100.00%" {
			t.Errorf("Expected success with mixed string/array input, got status=%v, rate=%v", resultMixed["status"], resultMixed["match_rate"])
		}

		reqBadType := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": 123,
					"web_layout":   webString,
				},
			},
		}
		resBadType, err := compareDesignHandler(context.Background(), reqBadType)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !resBadType.IsError {
			t.Fatal("expected IsError when figma_layout is a number")
		}
		gotBad := resBadType.Content[0].(mcp.TextContent).Text
		if !strings.Contains(gotBad, "figma_layout must be a JSON-encoded string or a JSON array") {
			t.Errorf("got %q", gotBad)
		}

		// ネイティブ単一オブジェクトは配列必須の明示エラーにする
		// ({"nodes":[...]} のような API レスポンス全体との曖昧さを避け、
		// かつては 1 要素配列へ包んでいたが明示拒否に揃えた)。
		figmaOne := map[string]any{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100}
		webOne := map[string]any{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100}
		reqNativeObj := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaOne,
					"web_layout":   webOne,
				},
			},
		}
		resNativeObj, err := compareDesignHandler(context.Background(), reqNativeObj)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !resNativeObj.IsError {
			t.Fatal("expected IsError when figma_layout/web_layout are native JSON objects")
		}
		gotNativeObj := resNativeObj.Content[0].(mcp.TextContent).Text
		if !strings.Contains(gotNativeObj, "figma_layout") || !strings.Contains(gotNativeObj, "array") {
			t.Errorf("got %q", gotNativeObj)
		}
		if strings.Contains(gotNativeObj, "cannot unmarshal") || strings.Contains(gotNativeObj, "[]json.RawMessage") {
			t.Errorf("error should not expose Go internal type name: %q", gotNativeObj)
		}

		// {"nodes":[...]} のようなラッパー object も同様に配列必須エラー
		// (1 要素配列へ包んだうえで後段のキー検証に落とさない)。
		reqObject := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode": "layout_tree",
					"figma_layout": map[string]any{
						"nodes": figmaNative,
					},
					"web_layout": webString,
				},
			},
		}
		resObject, err := compareDesignHandler(context.Background(), reqObject)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !resObject.IsError {
			t.Fatal("expected IsError when figma_layout is a wrapper object")
		}
		gotObject := resObject.Content[0].(mcp.TextContent).Text
		if !strings.Contains(gotObject, "figma_layout") || !strings.Contains(gotObject, "array") {
			t.Errorf("got %q", gotObject)
		}
		if strings.Contains(gotObject, "cannot unmarshal") || strings.Contains(gotObject, "missing required field") {
			t.Errorf("expected array-required error, not unwrap/unmarshal path: %q", gotObject)
		}
	})

	// =================================================================
	// 2.12e. layout_tree モード: オブジェクト入力は配列必須の明示エラー
	// =================================================================
	// ネイティブ object / オブジェクト文字列はいずれも配列しか受け付けないため
	// 「配列が必要」と分かる文言にする。かつては []json.RawMessage 向け
	// Unmarshal の内部型名エラー、または 1 要素配列への包み込みだった。
	t.Run("LayoutTree_JSONObjectRejected", func(t *testing.T) {
		webOK := `[{"selector":"#c","x":0,"y":0,"w":10,"h":10}]`
		figmaOK := `[{"id":"1","name":"c","x":0,"y":0,"w":10,"h":10}]`

		cases := []struct {
			name string
			args map[string]any
			want string
		}{
			{
				name: "string_figma_object",
				args: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": `{"id":"1","name":"c","x":0,"y":0,"w":10,"h":10}`,
					"web_layout":   webOK,
				},
				want: "figma_layout must be a JSON array of node objects",
			},
			{
				name: "string_web_object",
				args: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaOK,
					"web_layout":   `{"selector":"#c","x":0,"y":0,"w":10,"h":10}`,
				},
				want: "web_layout must be a JSON array of node objects",
			},
			{
				name: "native_figma_object",
				args: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": map[string]any{"id": "1", "name": "c", "x": 0, "y": 0, "w": 10, "h": 10},
					"web_layout":   webOK,
				},
				want: "figma_layout must be a JSON array of node objects",
			},
			{
				name: "native_web_object",
				args: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaOK,
					"web_layout":   map[string]any{"selector": "#c", "x": 0, "y": 0, "w": 10, "h": 10},
				},
				want: "web_layout must be a JSON array of node objects",
			},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				res, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{
					Params: mcp.CallToolParams{Arguments: c.args},
				})
				if err != nil {
					t.Fatalf("handler failed: %v", err)
				}
				if !res.IsError {
					t.Fatal("expected IsError for JSON object layout input")
				}
				got := res.Content[0].(mcp.TextContent).Text
				if !strings.Contains(got, c.want) {
					t.Errorf("got %q, want substring %q", got, c.want)
				}
				if strings.Contains(got, "[]json.RawMessage") {
					t.Errorf("error should not expose Go internal type name: %q", got)
				}
			})
		}
	})

	t.Run("LayoutTree_JSONNullRejected", func(t *testing.T) {
		webOK := `[{"selector":"#c","x":0,"y":0,"w":10,"h":10}]`
		figmaOK := `[{"id":"1","name":"c","x":0,"y":0,"w":10,"h":10}]`

		cases := []struct {
			name string
			args map[string]any
			want string
		}{
			{
				name: "figma_null",
				args: map[string]any{"mode": "layout_tree", "figma_layout": `null`, "web_layout": webOK},
				want: "figma_layout must be a JSON array of node objects (got null)",
			},
			{
				name: "web_null",
				args: map[string]any{"mode": "layout_tree", "figma_layout": figmaOK, "web_layout": `null`},
				want: "web_layout must be a JSON array of node objects (got null)",
			},
			{
				name: "integrity_web_null",
				args: map[string]any{"mode": "layout_integrity", "web_layout": `null`},
				want: "web_layout must be a JSON array of node objects (got null)",
			},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				res, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{
					Params: mcp.CallToolParams{Arguments: c.args},
				})
				if err != nil {
					t.Fatalf("handler failed: %v", err)
				}
				if !res.IsError {
					t.Fatal("expected IsError for top-level null layout input")
				}
				got := res.Content[0].(mcp.TextContent).Text
				if !strings.Contains(got, c.want) {
					t.Errorf("got %q, want substring %q", got, c.want)
				}
			})
		}
	})

	t.Run("LayoutFile_JSONObjectRejectedWithPathParam", func(t *testing.T) {
		dir := t.TempDir()
		wrapped := filepath.Join(dir, "wrapped.json")
		if err := os.WriteFile(wrapped, []byte("\uFEFF"+`{"nodes":[]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		webOK := `[{"selector":"#c","x":0,"y":0,"w":10,"h":10}]`
		figmaOK := `[{"id":"1","name":"c","x":0,"y":0,"w":10,"h":10}]`

		cases := []struct {
			name string
			args map[string]any
			want []string
		}{
			{
				name: "layout_tree_figma",
				args: map[string]any{"mode": "layout_tree", "figma_layout_path": wrapped, "web_layout": webOK},
				want: []string{"figma_layout_path must be a JSON array of node objects", `[{"id"`},
			},
			{
				name: "layout_tree_web",
				args: map[string]any{"mode": "layout_tree", "figma_layout": figmaOK, "web_layout_path": wrapped},
				want: []string{"web_layout_path must be a JSON array of node objects", `[{"selector"`},
			},
			{
				name: "layout_integrity_web",
				args: map[string]any{"mode": "layout_integrity", "web_layout_path": wrapped},
				want: []string{"web_layout_path must be a JSON array of node objects", `[{"selector"`},
			},
		}

		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				res, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{
					Params: mcp.CallToolParams{Arguments: c.args},
				})
				if err != nil {
					t.Fatalf("handler failed: %v", err)
				}
				if !res.IsError {
					t.Fatal("expected IsError for JSON object layout file")
				}
				got := res.Content[0].(mcp.TextContent).Text
				for _, want := range c.want {
					if !strings.Contains(got, want) {
						t.Errorf("got %q, want substring %q", got, want)
					}
				}
			})
		}
	})

	// =================================================================
	// 2.12f. layout_tree モード: 形状エラーは内部型名を出さず配列形式を案内する
	// =================================================================
	// 配列でない文字列や要素が object でない配列は、ツール実行エラーとして
	// そのままクライアントに返る。Go の内部型名（[]json.RawMessage /
	// comparator.FigmaNode）ではなく、配列形式に直せる文面を返す。
	t.Run("LayoutTree_ShapeErrorsGuideArrayFormat", func(t *testing.T) {
		figmaOK := `[{"id":"1","name":"c","x":0,"y":0,"w":10,"h":10}]`
		webOK := `[{"selector":"#c","x":0,"y":0,"w":10,"h":10}]`

		cases := []struct {
			name string
			args map[string]any
			want []string
		}{
			{
				name: "figma_string_payload_not_array",
				args: map[string]any{"mode": "layout_tree", "figma_layout": `123`, "web_layout": webOK},
				want: []string{"figma_layout must be a JSON array of node objects", `[{"id"`},
			},
			{
				name: "web_element_not_object",
				args: map[string]any{"mode": "layout_tree", "figma_layout": figmaOK, "web_layout": `[1]`},
				want: []string{"web_layout element at index 0 must be a JSON object"},
			},
		}

		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				res, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{
					Params: mcp.CallToolParams{Arguments: c.args},
				})
				if err != nil {
					t.Fatalf("handler failed: %v", err)
				}
				if !res.IsError {
					t.Fatal("expected IsError for wrong layout JSON shape")
				}
				got := res.Content[0].(mcp.TextContent).Text
				for _, want := range c.want {
					if !strings.Contains(got, want) {
						t.Errorf("got %q, want substring %q", got, want)
					}
				}
				for _, internal := range []string{"cannot unmarshal", "comparator.", "[]json.RawMessage"} {
					if strings.Contains(got, internal) {
						t.Errorf("error should not expose %q: %q", internal, got)
					}
				}
			})
		}
	})

	// CompareLayoutTrees のエラーは必須キー欠落等の入力 JSON の不備であり、
	// 比較の失敗ではない。同ハンドラ内の他の入力エラー・layout_integrity と
	// 同じく "Layout tree mode input error:" 接頭辞で返す（Issue #1025）。
	t.Run("LayoutTree_InvalidLayoutInputError", func(t *testing.T) {
		figmaOK := `[{"id":"1","name":"c","x":0,"y":0,"w":10,"h":10}]`
		webOK := `[{"selector":"#c","x":0,"y":0,"w":10,"h":10}]`
		cases := []struct {
			name string
			args map[string]any
			want string
		}{
			{
				name: "figma_missing_w",
				args: map[string]any{"mode": "layout_tree", "figma_layout": `[{"id":"1","name":"c","x":0,"y":0,"width":10,"h":10}]`, "web_layout": webOK},
				want: "Layout tree mode input error: Figma layout node at index 0 is missing required field 'w'",
			},
			{
				name: "web_missing_w",
				args: map[string]any{"mode": "layout_tree", "figma_layout": figmaOK, "web_layout": `[{"selector":"#c","x":0,"y":0,"width":10,"h":10}]`},
				want: "Layout tree mode input error: Web layout node at index 0 is missing required field 'w'",
			},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				res, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{
					Params: mcp.CallToolParams{Arguments: c.args},
				})
				if err != nil {
					t.Fatalf("handler failed: %v", err)
				}
				if !res.IsError {
					t.Fatal("expected IsError for invalid layout JSON")
				}
				got := res.Content[0].(mcp.TextContent).Text
				if !strings.HasPrefix(got, c.want) {
					t.Fatalf("error text=%q, want prefix %q", got, c.want)
				}
			})
		}
	})

	// =================================================================
	// 2.13. layout_tree モード: ignore_region による領域除外
	// =================================================================
	// 画像モードと同じ ignore_region を layout_tree でも受け付ける。
	// BoundingBox の中心点が領域内にあるノードは両側とも比較から除外され、
	// 除外数は ignored_count に加算される。全件除外時は ignore_nodes と同じ
	// skipped 判定になる。
	t.Run("LayoutTree_IgnoreRegion", func(t *testing.T) {
		figmaLayout := `[
			{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"id": "2", "name": "banner", "x": 400, "y": 400, "w": 200, "h": 80}
		]`
		webLayout := `[
			{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"selector": ".banner", "x": 650, "y": 420, "w": 200, "h": 80}
		]`

		// banner は Figma 側 (中心 500,440) と Web 側 (中心 750,460) で位置が大きく
		// 異なるため、除外が効かない場合は mismatch になる。
		cases := []struct {
			region        string
			wantStatus    string
			wantIgnored   float64
			wantMatchRate string
		}{
			// 両側の banner の中心点のみを含む領域 [400,900)x[400,500):
			// banner が両側から除外され、残った header 同士は一致する
			{"400,400,500,100", "success", 2, "100.00%"},
			// banner と重なるが中心点を含まない領域 [600,700)x[400,500):
			// 中心点ベースの判定のため除外されず mismatch のまま
			{"600,400,100,100", "mismatch", 0, "50.00%"},
			// 全ノードの中心点を含む領域: ignore_nodes と同じ skipped 判定になる
			{"0,0,2000,2000", "skipped", 4, "0.00%"},
		}

		for _, c := range cases {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":          "layout_tree",
						"figma_layout":  figmaLayout,
						"web_layout":    webLayout,
						"threshold":     0.15,
						"ignore_region": c.region,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("Expected no error for ignore_region=%q, got content=%v", c.region, res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != c.wantStatus {
				t.Errorf("ignore_region=%q: expected status=%v, got %v", c.region, c.wantStatus, result["status"])
			}
			if got := result["ignored_count"]; got != c.wantIgnored {
				t.Errorf("ignore_region=%q: expected ignored_count=%v, got %v", c.region, c.wantIgnored, got)
			}
			if got := result["match_rate"]; got != c.wantMatchRate {
				t.Errorf("ignore_region=%q: expected match_rate=%v, got %v", c.region, c.wantMatchRate, got)
			}
			// 中心点に当たらない領域だけ unmatched_ignore_regions に出る（非空時のみ）。
			if c.region == "600,400,100,100" {
				gotRegions, ok := result["unmatched_ignore_regions"].([]interface{})
				if !ok || len(gotRegions) != 1 || gotRegions[0] != "600,400,100,100" {
					t.Errorf("ignore_region=%q: expected unmatched_ignore_regions=[600,400,100,100], got %v", c.region, result["unmatched_ignore_regions"])
				}
			} else if _, ok := result["unmatched_ignore_regions"]; ok {
				t.Errorf("ignore_region=%q: expected no unmatched_ignore_regions, got %v", c.region, result["unmatched_ignore_regions"])
			}
		}

		// 全件除外 (skipped) でも、1件も当たらない領域は unmatched_ignore_regions に残る。
		reqSkipped := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "layout_tree",
					"figma_layout":  figmaLayout,
					"web_layout":    webLayout,
					"threshold":     0.15,
					"ignore_region": "0,0,2000,2000;9000,9000,50,50",
				},
			},
		}
		resSkipped, err := compareDesignHandler(context.Background(), reqSkipped)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if resSkipped.IsError {
			t.Fatalf("Expected no error for skipped unmatched ignore_region, got content=%v", resSkipped.Content[0].(mcp.TextContent).Text)
		}
		var skippedResult map[string]interface{}
		json.Unmarshal([]byte(resSkipped.Content[0].(mcp.TextContent).Text), &skippedResult)
		if skippedResult["status"] != "skipped" {
			t.Errorf("expected status=skipped, got %v", skippedResult["status"])
		}
		gotSkipped, ok := skippedResult["unmatched_ignore_regions"].([]interface{})
		if !ok || len(gotSkipped) != 1 || gotSkipped[0] != "9000,9000,50,50" {
			t.Errorf("expected unmatched_ignore_regions=[9000,9000,50,50] on skipped, got %v", skippedResult["unmatched_ignore_regions"])
		}
	})

	// =================================================================
	// 1.5. layout_integrity モード (Issue #271: iPad 縦/横の崩れ検知)
	// =================================================================
	t.Run("LayoutIntegrity_Compare", func(t *testing.T) {
		inBounds := `[{"selector":"#page","x":0,"y":0,"w":768,"h":200}]`
		overflow := `[{"selector":"#wide","x":0,"y":0,"w":900,"h":100}]`
		parentOverflow := `[{"selector":"#card","x":0,"y":0,"w":400,"h":200},{"selector":"#child","x":0,"y":0,"w":500,"h":50,"parent":"#card"}]`
		tall := `[{"selector":"#tall","x":0,"y":0,"w":768,"h":2000}]`
		landscapeOverflow := `[{"selector":"#wide","x":0,"y":0,"w":1100,"h":100}]`

		t.Run("InBounds_DefaultPortrait", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": inBounds,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected error: %s", res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "success" || result["mode"] != "layout_integrity" {
				t.Fatalf("got %#v", result)
			}
			if result["viewport_width"] != float64(768) || result["viewport_height"] != float64(1024) {
				t.Errorf("default viewport got %v x %v", result["viewport_width"], result["viewport_height"])
			}
			// 未指定でも既定プリセット名をエコーする (Issue #825)。
			if result["viewport_preset"] != "ipad_portrait" {
				t.Errorf("default preset echo=%v, want ipad_portrait", result["viewport_preset"])
			}
			if result["issue_count"] != float64(0) {
				t.Errorf("issue_count=%v", result["issue_count"])
			}
			if result["parent_checked_nodes"] != float64(0) {
				t.Errorf("parent_checked_nodes=%v, want 0", result["parent_checked_nodes"])
			}
			// Issue #954: ゼロ幾何除外が無くても常時返す。
			if v, ok := result["skipped_zero_geometry_nodes"]; !ok || v != float64(0) {
				t.Errorf("skipped_zero_geometry_nodes=%v (present=%v), want 0", v, ok)
			}
			// Issue #960: 旧フィールド skipped_zero_geometry は 0 のとき省略する。
			if v, ok := result["skipped_zero_geometry"]; ok {
				t.Errorf("skipped_zero_geometry should be omitted when 0, got %v", v)
			}
			if _, ok := result["unresolved_parent_refs"]; ok {
				t.Errorf("unresolved_parent_refs should be omitted when empty: %v", result["unresolved_parent_refs"])
			}
			details, _ := result["details"].([]interface{})
			foundNote := false
			for _, d := range details {
				if s, ok := d.(string); ok && strings.Contains(s, "parent_overflow was not applied") {
					foundNote = true
				}
			}
			if !foundNote {
				t.Errorf("expected parent_overflow skip note in details, got %v", details)
			}
			if _, ok := result["issues"]; ok {
				t.Errorf("issues should be omitted: %v", result["issues"])
			}
			if _, ok := result["match_rate"]; ok {
				t.Errorf("match_rate should not be present: %v", result["match_rate"])
			}
		})

		// Issue #954: ゼロ幾何ノードがあるとき応答マップにも件数を載せる（status は変えない）。
		t.Run("ZeroGeometrySkippedNodesReported", func(t *testing.T) {
			mixed := `[{"selector":"#hidden","x":0,"y":0,"w":0,"h":0},{"selector":"#ok","x":0,"y":0,"w":100,"h":50}]`
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": mixed,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected error: %s", res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "success" || result["checked_nodes"] != float64(1) {
				t.Fatalf("got %#v", result)
			}
			// Issue #1020: 解析総数 2 を常時返し、checked_nodes=1 が全件でないと分かる。
			if result["parsed_nodes"] != float64(2) {
				t.Errorf("parsed_nodes=%v, want 2", result["parsed_nodes"])
			}
			if result["skipped_zero_geometry_nodes"] != float64(1) {
				t.Errorf("skipped_zero_geometry_nodes=%v, want 1", result["skipped_zero_geometry_nodes"])
			}
			// Issue #960: 1 件除外のとき旧フィールドも 1 を載せる。
			if result["skipped_zero_geometry"] != float64(1) {
				t.Errorf("skipped_zero_geometry=%v, want 1", result["skipped_zero_geometry"])
			}
			details, _ := result["details"].([]interface{})
			wantLine := "1 nodes were not checked because their width/height is 0 (hidden elements or mis-keyed geometry)"
			if len(details) < 2 || details[1] != wantLine {
				t.Errorf("details[1] should be %q, got %v", wantLine, details)
			}
		})

		t.Run("ViewportOverflow_Portrait", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": overflow,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "mismatch" {
				t.Fatalf("status=%v", result["status"])
			}
			issues, _ := result["issues"].([]interface{})
			if len(issues) < 1 {
				t.Fatalf("expected issues, got %#v", result)
			}
			issue := issues[0].(map[string]interface{})
			if issue["type"] != "viewport_overflow_x" || issue["selector"] != "#wide" {
				t.Errorf("issue=%v", issue)
			}
		})

		t.Run("Wide900_OK_OnLandscapePreset", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":            "layout_integrity",
						"web_layout":      overflow,
						"viewport_preset": "ipad_landscape",
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected error: %s", res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "success" {
				t.Fatalf("900px should fit landscape 1024, got %#v", result)
			}
			if result["viewport_width"] != float64(1024) || result["viewport_height"] != float64(768) {
				t.Errorf("landscape size got %v x %v", result["viewport_width"], result["viewport_height"])
			}
			if result["viewport_preset"] != "ipad_landscape" {
				t.Errorf("preset echo=%v", result["viewport_preset"])
			}
		})

		t.Run("LandscapePresetWithSpaces_EchoesTrimmedName", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":            "layout_integrity",
						"web_layout":      overflow,
						"viewport_preset": " ipad_landscape ",
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected error: %s", res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["viewport_preset"] != "ipad_landscape" {
				t.Errorf("preset echo=%v, want trimmed ipad_landscape", result["viewport_preset"])
			}
		})

		t.Run("LandscapePreset_Overridden_OmitsPreset", func(t *testing.T) {
			for _, tc := range []struct {
				name  string
				args  map[string]any
				wantW float64
				wantH float64
			}{
				{"height_override", map[string]any{"viewport_height": 900.0}, 1024.0, 900.0},
				{"width_override", map[string]any{"viewport_width": 1200.0}, 1200.0, 768.0},
			} {
				t.Run(tc.name, func(t *testing.T) {
					args := map[string]any{
						"mode":            "layout_integrity",
						"web_layout":      overflow,
						"viewport_preset": "ipad_landscape",
					}
					for k, v := range tc.args {
						args[k] = v
					}
					req := mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: args}}
					res, err := compareDesignHandler(context.Background(), req)
					if err != nil {
						t.Fatalf("handler failed: %v", err)
					}
					if res.IsError {
						t.Fatalf("unexpected error: %s", res.Content[0].(mcp.TextContent).Text)
					}
					var result map[string]interface{}
					json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
					if result["viewport_width"] != tc.wantW || result["viewport_height"] != tc.wantH {
						t.Errorf("effective size got %v x %v, want %v x %v", result["viewport_width"], result["viewport_height"], tc.wantW, tc.wantH)
					}
					if _, ok := result["viewport_preset"]; ok {
						t.Errorf("viewport_preset should be omitted when explicit size differs from preset: %v", result["viewport_preset"])
					}
					if result["viewport_preset_overridden"] != true {
						t.Errorf("viewport_preset_overridden=%v, want true when explicit size differs from preset", result["viewport_preset_overridden"])
					}
				})
			}
		})

		t.Run("LandscapePreset_ExactOverride_EchoesPreset", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":            "layout_integrity",
						"web_layout":      overflow,
						"viewport_preset": "ipad_landscape",
						"viewport_width":  1024.0,
						"viewport_height": 768.0,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected error: %s", res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["viewport_preset"] != "ipad_landscape" {
				t.Errorf("preset echo=%v, want ipad_landscape when explicit size exactly matches preset", result["viewport_preset"])
			}
			if _, ok := result["viewport_preset_overridden"]; ok {
				t.Errorf("viewport_preset_overridden should be omitted when explicit size exactly matches preset: %v", result["viewport_preset_overridden"])
			}
		})

		t.Run("Wide1100_Mismatch_Landscape", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":            "layout_integrity",
						"web_layout":      landscapeOverflow,
						"viewport_width":  1024.0,
						"viewport_height": 768.0,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "mismatch" {
				t.Fatalf("got %#v", result)
			}
			// プリセット未指定でも実効サイズが既定プリセットから変わる上書きでは
			// プリセット名を含めない (Issue #923)。
			if _, ok := result["viewport_preset"]; ok {
				t.Errorf("viewport_preset should be omitted when explicit size differs from preset: %v", result["viewport_preset"])
			}
			if result["viewport_preset_overridden"] != true {
				t.Errorf("viewport_preset_overridden=%v, want true when explicit size differs from default preset", result["viewport_preset_overridden"])
			}
		})

		t.Run("ParentOverflow", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": parentOverflow,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "mismatch" {
				t.Fatalf("status=%v", result["status"])
			}
			if result["parent_checked_nodes"] != float64(1) {
				t.Errorf("parent_checked_nodes=%v, want 1", result["parent_checked_nodes"])
			}
			if _, ok := result["unresolved_parent_refs"]; ok {
				t.Errorf("unresolved_parent_refs should be omitted for valid parent: %v", result["unresolved_parent_refs"])
			}
			issues, _ := result["issues"].([]interface{})
			foundParent := false
			for _, raw := range issues {
				issue := raw.(map[string]interface{})
				if issue["type"] == "parent_overflow" && issue["selector"] == "#child" {
					foundParent = true
				}
				if issue["type"] == "viewport_overflow_x" {
					t.Errorf("unexpected viewport overflow: %v", issue)
				}
			}
			if !foundParent {
				t.Fatalf("issues=%v", issues)
			}
		})

		// Issue #440: 親キー無しのフラット DOM でも parent_checked_nodes=0 と details 注記を返す。
		t.Run("NoParentRefs_ParentCheckedZero", func(t *testing.T) {
			flat := `[{"selector":"#a","x":0,"y":0,"w":768,"h":100},{"selector":"#b","x":10,"y":10,"w":100,"h":50}]`
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": flat,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected error: %s", res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "success" {
				t.Fatalf("got %#v", result)
			}
			if result["parent_checked_nodes"] != float64(0) {
				t.Errorf("parent_checked_nodes=%v, want 0", result["parent_checked_nodes"])
			}
			if result["checked_nodes"] != float64(2) {
				t.Errorf("checked_nodes=%v", result["checked_nodes"])
			}
			if _, ok := result["unresolved_parent_refs"]; ok {
				t.Errorf("unresolved_parent_refs should be omitted: %v", result["unresolved_parent_refs"])
			}
			details, _ := result["details"].([]interface{})
			foundNote := false
			for _, d := range details {
				if s, ok := d.(string); ok && strings.Contains(s, "parent_checked_nodes=0") {
					foundNote = true
				}
			}
			if !foundNote {
				t.Errorf("expected parent_checked_nodes=0 note in details, got %v", details)
			}
		})

		// Issue #440 / #460: parent 綴り違いでも status は変えず診断フィールドで通知する。
		t.Run("UnresolvedParentTypo", func(t *testing.T) {
			typo := `[{"selector":"#card","x":0,"y":0,"w":400,"h":200},{"selector":"#child","x":0,"y":0,"w":500,"h":50,"parent":"#card-typo"}]`
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": typo,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected error: %s", res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "success" {
				t.Fatalf("got %#v", result)
			}
			if result["parent_checked_nodes"] != float64(0) {
				t.Errorf("parent_checked_nodes=%v, want 0", result["parent_checked_nodes"])
			}
			refs, ok := result["unresolved_parent_refs"].([]interface{})
			if !ok || len(refs) != 1 || refs[0] != "Web: '#card-typo'" {
				t.Errorf("unresolved_parent_refs=%v, want [Web: '#card-typo']", result["unresolved_parent_refs"])
			}
		})

		// Issue #460: 解決できない parent は status を変えず unresolved_parent_refs で通知する。
		t.Run("UnresolvedParentRefs", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": `[{"selector":"#child","x":0,"y":0,"w":100,"h":100,"parent":"#missing"}]`,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected error: %s", res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "success" {
				t.Fatalf("status must stay success, got %#v", result)
			}
			if result["issue_count"] != float64(0) {
				t.Errorf("issue_count=%v", result["issue_count"])
			}
			if result["parent_checked_nodes"] != float64(0) {
				t.Errorf("parent_checked_nodes=%v, want 0", result["parent_checked_nodes"])
			}
			refs, ok := result["unresolved_parent_refs"].([]interface{})
			if !ok || len(refs) != 1 || refs[0] != "Web: '#missing'" {
				t.Errorf("Expected unresolved_parent_refs=[Web: '#missing'], got %v", result["unresolved_parent_refs"])
			}
			if _, ok := result["parent_overflow_skipped_zero_geom"]; ok {
				t.Errorf("expected no parent_overflow_skipped_zero_geom, got %v", result["parent_overflow_skipped_zero_geom"])
			}
		})

		// Issue #606: 自己参照 parent も unresolved_parent_refs に載せ、非空時のみ応答キーを出す。
		t.Run("SelfReferentialParentUnresolved", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": `[{"selector":"#self","x":0,"y":0,"w":100,"h":50,"parent":"#self"}]`,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected error: %s", res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "success" {
				t.Fatalf("status must stay success, got %#v", result)
			}
			refs, ok := result["unresolved_parent_refs"].([]interface{})
			if !ok || len(refs) != 1 || refs[0] != "Web: '#self'" {
				t.Errorf("Expected unresolved_parent_refs=[Web: '#self'], got %v", result["unresolved_parent_refs"])
			}
			if result["parent_checked_nodes"] != float64(0) {
				t.Errorf("parent_checked_nodes=%v, want 0", result["parent_checked_nodes"])
			}
		})

		// Issue #1220: 親 selector が重複しているとき誤った parent_overflow を出さず件数で可視化する。
		t.Run("ParentOverflowSkippedAmbiguousParent", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": `[{"selector":".card","x":0,"y":0,"w":300,"h":200},{"selector":".card","x":400,"y":0,"w":300,"h":200},{"selector":".card .title","x":410,"y":10,"w":100,"h":30,"parent":".card"}]`,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "success" || result["issue_count"] != float64(0) {
				t.Fatalf("expected success with no issues, got %#v", result)
			}
			if result["parent_overflow_skipped_ambiguous_parent"] != float64(1) {
				t.Errorf("parent_overflow_skipped_ambiguous_parent=%v, want 1", result["parent_overflow_skipped_ambiguous_parent"])
			}
			if result["parent_checked_nodes"] != float64(0) {
				t.Errorf("parent_checked_nodes=%v, want 0", result["parent_checked_nodes"])
			}
			dups, ok := result["duplicate_web_selectors"].([]interface{})
			if !ok || len(dups) != 1 || dups[0] != ".card" {
				t.Errorf("duplicate_web_selectors=%v, want [.card]", result["duplicate_web_selectors"])
			}
		})

		// Issue #435: 親の w/h が 0 のとき status は success のまま件数で可視化する。
		t.Run("ParentOverflowSkippedZeroGeom", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": `[{"selector":"#card","x":0,"y":0,"w":0,"h":0},{"selector":"#child","x":0,"y":0,"w":100,"h":50,"parent":"#card"}]`,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected error: %s", res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "success" {
				t.Fatalf("status must stay success, got %#v", result)
			}
			if _, ok := result["unresolved_parent_refs"]; ok {
				t.Errorf("zero-geometry parent must not appear in unresolved_parent_refs: %v", result["unresolved_parent_refs"])
			}
			if result["parent_checked_nodes"] != float64(0) {
				t.Errorf("parent_checked_nodes=%v, want 0", result["parent_checked_nodes"])
			}
			if result["parent_overflow_skipped_zero_geom"] != float64(1) {
				t.Errorf("parent_overflow_skipped_zero_geom=%v", result["parent_overflow_skipped_zero_geom"])
			}
			// Issue #1014: スキップした子の selector を非空時のみ返す。
			refs, ok := result["skipped_parent_refs"].([]interface{})
			if !ok || len(refs) != 1 || refs[0] != "#child" {
				t.Errorf("skipped_parent_refs=%v, want [#child]", result["skipped_parent_refs"])
			}
			details, _ := result["details"].([]interface{})
			if len(details) == 0 {
				t.Fatalf("expected details, got %v", result["details"])
			}
			summary, _ := details[0].(string)
			if !strings.Contains(summary, "every parent has zero width/height (parent_checked_nodes=0)") {
				t.Errorf("expected zero-geometry reason on summary line, got %q", summary)
			}
			if strings.Contains(summary, "no usable parent references were resolved") {
				t.Errorf("zero-geometry parent must not be reported as unresolved, got %q", summary)
			}
		})

		// Issue #460: ignore_nodes で除外した親は unresolved にしない（索引は除外前の元リスト）。
		t.Run("IgnoredParentNotUnresolved", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "layout_integrity",
						"web_layout":   `[{"selector":"#card","x":0,"y":0,"w":400,"h":200},{"selector":"#child","x":10,"y":10,"w":100,"h":50,"parent":"#card"}]`,
						"ignore_nodes": "#card",
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected error: %s", res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "success" {
				t.Fatalf("got %#v", result)
			}
			if _, ok := result["unresolved_parent_refs"]; ok {
				t.Errorf("ignored parent must not appear in unresolved_parent_refs: %v", result["unresolved_parent_refs"])
			}
		})

		t.Run("ViewportWidthZero", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":           "layout_integrity",
						"web_layout":     inBounds,
						"viewport_width": 0.0,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Fatal("expected error")
			}
			got := res.Content[0].(mcp.TextContent).Text
			if !strings.Contains(got, "viewport_width must be greater than 0") {
				t.Errorf("got %q", got)
			}
		})

		t.Run("MissingWebLayout", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode": "layout_integrity",
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Fatal("expected error")
			}
			got := res.Content[0].(mcp.TextContent).Text
			if !strings.Contains(got, "either web_layout or web_layout_path is required") {
				t.Errorf("got %q", got)
			}
		})

		// layout_tree と同じ経路で、web_layout はネイティブ JSON 配列でも指定できる。
		// request.GetString だと非文字列は空文字に落ち、web_layout を指定済みなのに
		// "either web_layout or web_layout_path is required" という誤解を招くエラーに
		// なるため、inlineLayoutJSON 経由で受け付ける。
		t.Run("LayoutIntegrity_NativeJSONArray", func(t *testing.T) {
			webNative := []any{
				map[string]any{"selector": "#page", "x": 0, "y": 0, "w": 768, "h": 200},
			}

			reqNative := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": webNative,
					},
				},
			}
			resNative, err := compareDesignHandler(context.Background(), reqNative)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if resNative.IsError {
				t.Fatalf("Expected a native JSON array web_layout to be accepted, got error: %v", resNative.Content[0].(mcp.TextContent).Text)
			}
			var resultNative map[string]interface{}
			json.Unmarshal([]byte(resNative.Content[0].(mcp.TextContent).Text), &resultNative)
			if resultNative["status"] != "success" || resultNative["checked_nodes"] != float64(1) {
				t.Fatalf("got status=%v checked_nodes=%v", resultNative["status"], resultNative["checked_nodes"])
			}

			// 文字列・配列・オブジェクト以外の型は専用のエラーメッセージになる
			// (web_layout 指定済みなのに required と言われる誤解を招く文言にはならない)。
			reqBadType := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": 123,
					},
				},
			}
			resBadType, err := compareDesignHandler(context.Background(), reqBadType)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !resBadType.IsError {
				t.Fatal("expected IsError when web_layout is a number")
			}
			gotBad := resBadType.Content[0].(mcp.TextContent).Text
			if !strings.Contains(gotBad, "web_layout must be a JSON-encoded string or a JSON array") {
				t.Errorf("got %q", gotBad)
			}
		})

		// ネイティブ object / オブジェクト文字列は layout_tree と同じく配列必須エラー。
		t.Run("LayoutIntegrity_JSONObjectRejected", func(t *testing.T) {
			cases := []struct {
				name string
				web  any
			}{
				{
					name: "native_object",
					web:  map[string]any{"selector": "#page", "x": 0, "y": 0, "w": 768, "h": 200},
				},
				{
					name: "string_object",
					web:  `{"selector":"#page","x":0,"y":0,"w":768,"h":200}`,
				},
			}
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					res, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{
						Params: mcp.CallToolParams{
							Arguments: map[string]any{
								"mode":       "layout_integrity",
								"web_layout": c.web,
							},
						},
					})
					if err != nil {
						t.Fatalf("handler failed: %v", err)
					}
					if !res.IsError {
						t.Fatal("expected IsError for JSON object web_layout")
					}
					got := res.Content[0].(mcp.TextContent).Text
					if !strings.Contains(got, "web_layout") || !strings.Contains(got, "array") {
						t.Errorf("got %q", got)
					}
					if strings.Contains(got, "[]json.RawMessage") || strings.Contains(got, "cannot unmarshal") {
						t.Errorf("error should not expose Go internal type name: %q", got)
					}
				})
			}
		})

		t.Run("FigmaLayoutUnsupported", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "layout_integrity",
						"web_layout":   inBounds,
						"figma_layout": `[{"id":"1","name":"a","x":0,"y":0,"w":10,"h":10}]`,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Fatal("expected error")
			}
			got := res.Content[0].(mcp.TextContent).Text
			if !strings.Contains(got, "parameter 'figma_layout' is not supported in mode 'layout_integrity'") {
				t.Errorf("got %q", got)
			}
		})

		t.Run("UnknownPreset", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":            "layout_integrity",
						"web_layout":      inBounds,
						"viewport_preset": "iphone",
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Fatal("expected error")
			}
			got := res.Content[0].(mcp.TextContent).Text
			if !strings.Contains(got, "unknown viewport_preset") {
				t.Errorf("got %q", got)
			}
		})

		t.Run("TallPage_Success", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": tall,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "success" || result["issue_count"] != float64(0) {
				t.Fatalf("got %#v", result)
			}
		})

		// キー名ミスは無言のゼロ幾何ではなく入力エラーにする（Issue #481）。
		t.Run("WrongGeometryKeys_InputError", func(t *testing.T) {
			wrongKeys := `[{"selector":"#a","x":0,"y":0,"width":100,"height":50}]`
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": wrongKeys,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Fatal("expected IsError for mistyped width/height keys")
			}
			got := res.Content[0].(mcp.TextContent).Text
			if !strings.Contains(got, "Layout integrity mode input error: Web layout node at index 0 is missing required field 'w'") {
				t.Fatalf("error text=%q", got)
			}
		})

		// layout_tree と同じ parseWebLayoutNodes 検証を通り、ラップ文言も
		// "Layout integrity mode input error:" に揃う（Issue #921）。
		t.Run("InvalidWebLayout_InputError", func(t *testing.T) {
			cases := []struct{ name, webLayout, want string }{
				{"null_element", `[null,{"selector":"#ok","x":0,"y":0,"w":100,"h":50}]`, "Layout integrity mode input error: failed to parse Web layout JSON: element at index 0 is null"},
				{"empty_selector", `[{"selector":"","x":0,"y":0,"w":100,"h":50}]`, "Layout integrity mode input error: Web layout node at index 0 has empty required field 'selector'"},
				{"missing_w", `[{"selector":"#a","x":0,"y":0,"h":50}]`, "Layout integrity mode input error: Web layout node at index 0 is missing required field 'w'"},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					req := mcp.CallToolRequest{
						Params: mcp.CallToolParams{
							Arguments: map[string]any{
								"mode":       "layout_integrity",
								"web_layout": tc.webLayout,
							},
						},
					}
					res, err := compareDesignHandler(context.Background(), req)
					if err != nil {
						t.Fatalf("handler failed: %v", err)
					}
					if !res.IsError {
						t.Fatal("expected IsError for invalid web layout")
					}
					got := res.Content[0].(mcp.TextContent).Text
					if !strings.HasPrefix(got, tc.want) {
						t.Fatalf("error text=%q, want prefix %q", got, tc.want)
					}
					if n := strings.Count(got, "failed to parse Web layout JSON:"); tc.name == "null_element" && n != 1 {
						t.Fatalf("failed-to-parse prefix count=%d, got=%q", n, got)
					}
				})
			}
		})

		// 必須キーは揃っているが幾何が全て 0 の場合、「データが空」ではなく
		// 幾何欠落として区別されたメッセージが details に流れることを確認する。
		t.Run("ZeroGeometry_DistinctDetail", func(t *testing.T) {
			zeroGeom := `[{"selector":"#a","x":0,"y":0,"w":0,"h":0}]`
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": zeroGeom,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "mismatch" {
				t.Fatalf("status=%v", result["status"])
			}
			details, _ := result["details"].([]interface{})
			if len(details) != 1 || !strings.Contains(details[0].(string), "no Web nodes have non-zero geometry") {
				t.Fatalf("details=%v", details)
			}
		})

		t.Run("UnmatchedIgnoreRegions_Response", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":          "layout_integrity",
						"web_layout":    inBounds,
						"ignore_region": "900,900,10,10",
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != "success" {
				t.Fatalf("status=%v", result["status"])
			}
			got, _ := result["unmatched_ignore_regions"].([]interface{})
			if len(got) != 1 || got[0] != "900,900,10,10" {
				t.Fatalf("unmatched_ignore_regions=%v", got)
			}
		})

		// Issue #629 / #679 / #698: max_details で details と issues を切り詰め
		// （issue_count は実件数のまま、省略数は issues_omitted）
		t.Run("MaxDetails", func(t *testing.T) {
			manyOverflow := `[
				{"selector":"#a","x":0,"y":0,"w":900,"h":50},
				{"selector":"#b","x":0,"y":60,"w":900,"h":50},
				{"selector":"#c","x":0,"y":120,"w":900,"h":50}
			]`

			reqAll := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":       "layout_integrity",
						"web_layout": manyOverflow,
					},
				},
			}
			resAll, err := compareDesignHandler(context.Background(), reqAll)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var resultAll map[string]interface{}
			json.Unmarshal([]byte(resAll.Content[0].(mcp.TextContent).Text), &resultAll)
			detailsAll, ok := resultAll["details"].([]interface{})
			if !ok {
				t.Fatalf("Expected details array, got %v", resultAll["details"])
			}
			// summary（未適用注記込み）+ 3 viewport_overflow_x
			if len(detailsAll) != 4 {
				t.Fatalf("Expected 4 details when max_details is omitted, got %d: %v", len(detailsAll), detailsAll)
			}
			if resultAll["issue_count"] != float64(3) {
				t.Fatalf("issue_count=%v", resultAll["issue_count"])
			}
			issuesAll, _ := resultAll["issues"].([]interface{})
			if len(issuesAll) != 3 {
				t.Fatalf("issues=%d when max_details omitted, want 3", len(issuesAll))
			}
			if _, ok := resultAll["issues_omitted"]; ok {
				t.Errorf("issues_omitted should be absent without cap, got %v", resultAll["issues_omitted"])
			}
			if _, ok := resultAll["details_omitted"]; ok {
				t.Errorf("details_omitted should be absent without cap, got %v", resultAll["details_omitted"])
			}
			if resultAll["parent_checked_nodes"] != float64(0) {
				t.Errorf("parent_checked_nodes=%v, want 0", resultAll["parent_checked_nodes"])
			}

			reqZero := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":        "layout_integrity",
						"web_layout":  manyOverflow,
						"max_details": 0.0,
					},
				},
			}
			resZero, err := compareDesignHandler(context.Background(), reqZero)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var resultZero map[string]interface{}
			json.Unmarshal([]byte(resZero.Content[0].(mcp.TextContent).Text), &resultZero)
			detailsZero, _ := resultZero["details"].([]interface{})
			if len(detailsZero) != 4 {
				t.Fatalf("Expected 4 details when max_details=0, got %d: %v", len(detailsZero), detailsZero)
			}
			issuesZero, _ := resultZero["issues"].([]interface{})
			if len(issuesZero) != 3 {
				t.Fatalf("issues=%d when max_details=0, want 3", len(issuesZero))
			}
			if _, ok := resultZero["issues_omitted"]; ok {
				t.Errorf("issues_omitted should be absent when max_details=0, got %v", resultZero["issues_omitted"])
			}
			if _, ok := resultZero["details_omitted"]; ok {
				t.Errorf("details_omitted should be absent when max_details=0, got %v", resultZero["details_omitted"])
			}

			reqCap := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":        "layout_integrity",
						"web_layout":  manyOverflow,
						"max_details": 2.0,
					},
				},
			}
			resCap, err := compareDesignHandler(context.Background(), reqCap)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var resultCap map[string]interface{}
			json.Unmarshal([]byte(resCap.Content[0].(mcp.TextContent).Text), &resultCap)
			detailsCap, ok := resultCap["details"].([]interface{})
			if !ok {
				t.Fatalf("Expected details array, got %v", resultCap["details"])
			}
			// 要約行は常に残し、issue detail は先頭 max_details 件 + omit 行
			if len(detailsCap) != 4 {
				t.Fatalf("Expected summary + 2 kept issue details + omit line, got %d: %v", len(detailsCap), detailsCap)
			}
			summary, _ := detailsCap[0].(string)
			if !strings.Contains(summary, "Found 3 layout issue(s)") {
				t.Errorf("Expected summary line first, got %v", detailsCap[0])
			}
			// 未適用注記は summary 行に連結されるため、切り詰めても issue の detail が残る。
			if !strings.Contains(summary, "parent_checked_nodes=0") {
				t.Errorf("Expected parent_checked_nodes=0 note on the summary line, got %q", summary)
			}
			if kept, _ := detailsCap[1].(string); !strings.Contains(kept, "#a") || !strings.Contains(kept, "overflows the right edge") {
				t.Errorf("Expected the first issue detail to survive truncation, got %q", kept)
			}
			omit, _ := detailsCap[len(detailsCap)-1].(string)
			if omit != "... and 1 more details omitted (max_details=2)" {
				t.Errorf("Expected omit line, got %q", omit)
			}
			// issue_count は総数のまま、issues は同じ max_details で打ち切り（Issue #679）
			if resultCap["issue_count"] != float64(3) {
				t.Errorf("issue_count should remain full, got %v", resultCap["issue_count"])
			}
			issues, _ := resultCap["issues"].([]interface{})
			if len(issues) != 2 {
				t.Errorf("issues should truncate to max_details=2, got %d", len(issues))
			}
			if len(issues) >= 1 {
				first, _ := issues[0].(map[string]interface{})
				if first["selector"] != "#a" {
					t.Errorf("expected first kept issue #a, got %#v", first)
				}
			}
			// 省略件数は issues_omitted（非空時のみ。Issue #698）
			if got := resultCap["issues_omitted"]; got != float64(1) {
				t.Errorf("issues_omitted=%v, want 1", got)
			}
			if got := resultCap["details_omitted"]; got != float64(1) {
				t.Errorf("details_omitted=%v, want 1", got)
			}

			// ゼロ幾何の説明行は max_details=1 でも残る（Issue #1187）
			zeroGeom := `[
				{"selector":"#a","x":2000,"y":0,"w":100,"h":100},
				{"selector":"#b","x":3000,"y":0,"w":100,"h":100},
				{"selector":"#c","x":0,"y":0,"w":0,"h":0},
				{"selector":"#d","x":0,"y":0,"w":0,"h":0},
				{"selector":"#e","x":0,"y":0,"w":0,"h":0}
			]`
			resZero1, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":        "layout_integrity",
						"web_layout":  zeroGeom,
						"max_details": 1.0,
					},
				},
			})
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var resultZero1 map[string]interface{}
			json.Unmarshal([]byte(resZero1.Content[0].(mcp.TextContent).Text), &resultZero1)
			detailsZero1, _ := resultZero1["details"].([]interface{})
			foundZeroGeom := false
			for _, d := range detailsZero1 {
				if s, _ := d.(string); strings.Contains(s, "3 of 5 Web nodes have zero width/height and were excluded from checks (checked_nodes=2)") {
					foundZeroGeom = true
				}
			}
			if !foundZeroGeom {
				t.Errorf("zero-geometry explanation line must survive max_details=1, got %v", detailsZero1)
			}
			if omit, _ := detailsZero1[len(detailsZero1)-1].(string); omit != "... and 1 more details omitted (max_details=1)" {
				t.Errorf("Expected omit line last, got %q", omit)
			}
		})
	})

	// =================================================================
	// 1.5a. layout_integrity モード: 過半数ゼロ幾何の警告（Issue #498）
	// =================================================================
	t.Run("LayoutIntegrity_ZeroGeometryWarning", func(t *testing.T) {
		webLayout := `[
			{"selector":"#page","x":0,"y":0,"w":768,"h":200},
			{"selector":"#hidden-a","x":0,"y":0,"w":0,"h":0},
			{"selector":"#hidden-b","x":0,"y":0,"w":0,"h":0}
		]`
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":       "layout_integrity",
					"web_layout": webLayout,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" {
			t.Errorf("Expected status success (non-destructive), got %v", result["status"])
		}
		if result["issue_count"] != float64(0) {
			t.Errorf("Expected issue_count 0, got %v", result["issue_count"])
		}
		if result["checked_nodes"] != float64(1) {
			t.Errorf("Expected checked_nodes 1, got %v", result["checked_nodes"])
		}
		got, ok := result["zero_geometry_warning"].(string)
		if !ok || !strings.Contains(got, `{"selector","x","y","w","h","parent"}`) {
			t.Errorf("Expected zero_geometry_warning about Web layout JSON keys, got %v", result["zero_geometry_warning"])
		}
		details, _ := result["details"].([]interface{})
		found := false
		for _, raw := range details {
			d, _ := raw.(string)
			if strings.Contains(d, "2 of 3 Web nodes have zero width/height") &&
				strings.Contains(d, "checked_nodes=1") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("details should explain checked_nodes vs input gap, got %v", details)
		}
	})

	// =================================================================
	// 1.5b. layout_integrity モード: UTF-8 BOM 付き JSON（インライン / パス）
	// =================================================================
	t.Run("LayoutIntegrity_UTF8BOM", func(t *testing.T) {
		webLayout := `[{"selector":"#page","x":0,"y":0,"w":768,"h":200}]`
		bomWeb := "\uFEFF" + webLayout

		reqInline := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":       "layout_integrity",
					"web_layout": bomWeb,
				},
			},
		}
		resInline, err := compareDesignHandler(context.Background(), reqInline)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if resInline.IsError {
			t.Fatalf("Expected BOM-prefixed inline JSON to parse, got error: %v", resInline.Content[0].(mcp.TextContent).Text)
		}
		var resultInline map[string]interface{}
		json.Unmarshal([]byte(resInline.Content[0].(mcp.TextContent).Text), &resultInline)
		if resultInline["status"] != "success" || resultInline["mode"] != "layout_integrity" {
			t.Errorf("Expected success with BOM-prefixed inline JSON, got status=%v, mode=%v", resultInline["status"], resultInline["mode"])
		}
		if resultInline["issue_count"] != float64(0) {
			t.Errorf("issue_count=%v", resultInline["issue_count"])
		}

		webPath := filepath.Join(tmpDir, "web-layout-integrity-bom.json")
		if err := os.WriteFile(webPath, []byte(bomWeb), 0o644); err != nil {
			t.Fatalf("failed to write web layout file: %v", err)
		}

		reqPath := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":            "layout_integrity",
					"web_layout_path": webPath,
				},
			},
		}
		resPath, err := compareDesignHandler(context.Background(), reqPath)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if resPath.IsError {
			t.Fatalf("Expected BOM-prefixed layout file to parse, got error: %v", resPath.Content[0].(mcp.TextContent).Text)
		}
		var resultPath map[string]interface{}
		json.Unmarshal([]byte(resPath.Content[0].(mcp.TextContent).Text), &resultPath)
		if resultPath["status"] != "success" || resultPath["mode"] != "layout_integrity" {
			t.Errorf("Expected success via BOM-prefixed layout file path, got status=%v, mode=%v", resultPath["status"], resultPath["mode"])
		}
		if resultPath["issue_count"] != float64(0) {
			t.Errorf("issue_count=%v", resultPath["issue_count"])
		}
	})

	// =================================================================
	// 2. perceptual モード (知覚的画像比較) のテスト
	// =================================================================
	t.Run("Perceptual_Layout_Match", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathC, // 微小な輝度差
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" || result["match_rate"] != "100.00%" {
			t.Errorf("Expected perceptual layout success, got status=%v, rate=%v", result["status"], result["match_rate"])
		}
		if _, ok := result["diff_cells"]; ok {
			t.Errorf("Expected no diff_cells on full match, got %v", result["diff_cells"])
		}
		if _, ok := result["diff_region"]; ok {
			t.Errorf("Expected no diff_region on full match, got %v", result["diff_region"])
		}
		assertDiffDataURI(t, result)
		// 数値一致率フィールドの検証
		if got := result["match_rate_value"]; got != float64(100) {
			t.Errorf("Expected match_rate_value=100, got %v", got)
		}
		// 実効パラメータ min_match (デフォルト 98.0) が応答に含まれることの検証
		if got := result["min_match"]; got != float64(98) {
			t.Errorf("Expected min_match=98 (default), got %v", got)
		}
		// details は全モードで文字列配列に統一されている (perceptual は単一要素)
		details, ok := result["details"].([]interface{})
		if !ok {
			t.Fatalf("Expected details array in perceptual result, got %v", result["details"])
		}
		if len(details) != 1 {
			t.Errorf("Expected 1 detail entry in perceptual result, got %d: %v", len(details), details)
		}
	})

	t.Run("Perceptual_Layout_Mismatch", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathD, // 配置が異なる (左右 vs 上下)
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "mismatch" {
			t.Errorf("Expected perceptual layout mismatch, got status=%v", result["status"])
		}
		assertDiffDataURI(t, result)
		assertPerceptualPathDDiffCells(t, result)
	})

	// max_diff_cells: diff_cells のみ先頭から切り詰め、diff_blocks / diff_region は不変
	t.Run("Perceptual_MaxDiffCells", func(t *testing.T) {
		call := func(extra map[string]any) (map[string]interface{}, *mcp.CallToolResult) {
			t.Helper()
			args := map[string]any{
				"mode":         "perceptual",
				"image_path_a": pathA,
				"image_path_b": pathD,
			}
			for k, v := range extra {
				args[k] = v
			}
			res, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{
				Params: mcp.CallToolParams{Arguments: args},
			})
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			return result, res
		}

		full, _ := call(nil)
		assertPerceptualPathDDiffCells(t, full)
		fullCells := full["diff_cells"].([]interface{})
		if _, ok := full["diff_cells_omitted"]; ok {
			t.Errorf("diff_cells_omitted should be absent when max_diff_cells is unset, got %v", full["diff_cells_omitted"])
		}

		for _, limit := range []float64{0, 1000} {
			result, _ := call(map[string]any{"max_diff_cells": limit})
			assertPerceptualPathDDiffCells(t, result)
			if _, ok := result["diff_cells_omitted"]; ok {
				t.Errorf("max_diff_cells=%v: diff_cells_omitted should be absent, got %v", limit, result["diff_cells_omitted"])
			}
		}

		limited, _ := call(map[string]any{"max_diff_cells": 32.0})
		cells, ok := limited["diff_cells"].([]interface{})
		if !ok || len(cells) != 32 {
			t.Fatalf("Expected 32 diff_cells with max_diff_cells=32, got %v", limited["diff_cells"])
		}
		if fmt.Sprint(cells) != fmt.Sprint(fullCells[:32]) {
			t.Errorf("Expected the first 32 cells of the full list, got %v", cells)
		}
		if limited["diff_cells_omitted"] != float64(96) {
			t.Errorf("diff_cells_omitted=%v, want 96", limited["diff_cells_omitted"])
		}
		if limited["diff_blocks"] != full["diff_blocks"] {
			t.Errorf("diff_blocks=%v, want unchanged %v", limited["diff_blocks"], full["diff_blocks"])
		}
		if limited["diff_region"] != full["diff_region"] {
			t.Errorf("diff_region=%v, want unchanged %v", limited["diff_region"], full["diff_region"])
		}

		_, resNeg := call(map[string]any{"max_diff_cells": -1.0})
		if !resNeg.IsError {
			t.Fatalf("Expected error for max_diff_cells=-1")
		}
		if msg := resNeg.Content[0].(mcp.TextContent).Text; msg != "max_diff_cells must be >= 0 (0 = unlimited)." {
			t.Errorf("unexpected error message: %q", msg)
		}
	})

	// generate_diff=false で差分画像の生成を省略し、temp ファイルを作らない
	t.Run("Perceptual_GenerateDiff_False", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "perceptual",
					"image_path_a":  pathA,
					"image_path_b":  pathD,
					"generate_diff": false,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] == "" {
			t.Errorf("Expected a comparison result with generate_diff=false, got %v", result)
		}
		if diffImg, ok := result["diff_image"].(string); !ok || diffImg != "" {
			t.Errorf("Expected empty diff_image with generate_diff=false, got %v", result["diff_image"])
		}
		assertPerceptualPathDDiffCells(t, result)
	})

	// diff_on_mismatch=true: 成功時のみ diff_image を空にし、不一致では生成する
	t.Run("Perceptual_DiffOnMismatch", func(t *testing.T) {
		reqMatch := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":             "perceptual",
					"image_path_a":     pathA,
					"image_path_b":     pathC,
					"diff_on_mismatch": true,
				},
			},
		}
		resMatch, err := compareDesignHandler(context.Background(), reqMatch)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultMatch map[string]interface{}
		json.Unmarshal([]byte(resMatch.Content[0].(mcp.TextContent).Text), &resultMatch)
		if resultMatch["status"] != "success" {
			t.Fatalf("Expected perceptual success, got status=%v", resultMatch["status"])
		}
		if diffImg, ok := resultMatch["diff_image"].(string); !ok || diffImg != "" {
			t.Errorf("Expected empty diff_image on success with diff_on_mismatch=true, got %v", resultMatch["diff_image"])
		}

		reqMismatch := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":             "perceptual",
					"image_path_a":     pathA,
					"image_path_b":     pathD,
					"diff_on_mismatch": true,
				},
			},
		}
		resMismatch, err := compareDesignHandler(context.Background(), reqMismatch)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultMismatch map[string]interface{}
		json.Unmarshal([]byte(resMismatch.Content[0].(mcp.TextContent).Text), &resultMismatch)
		if resultMismatch["status"] != "mismatch" {
			t.Errorf("Expected perceptual mismatch, got status=%v", resultMismatch["status"])
		}
		assertDiffDataURI(t, resultMismatch)

		// generate_diff=false と併用すると不一致でも diff_image は空のまま
		reqBothFalse := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":             "perceptual",
					"image_path_a":     pathA,
					"image_path_b":     pathD,
					"generate_diff":    false,
					"diff_on_mismatch": true,
				},
			},
		}
		resBoth, err := compareDesignHandler(context.Background(), reqBothFalse)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultBoth map[string]interface{}
		json.Unmarshal([]byte(resBoth.Content[0].(mcp.TextContent).Text), &resultBoth)
		if resultBoth["status"] != "mismatch" {
			t.Errorf("Expected perceptual mismatch, got status=%v", resultBoth["status"])
		}
		if diffImg, ok := resultBoth["diff_image"].(string); !ok || diffImg != "" {
			t.Errorf("Expected empty diff_image with generate_diff=false even on mismatch, got %v", resultBoth["diff_image"])
		}
	})

	// diff_image_content=true: 差分 PNG を MCP image コンテンツでも返す (Issue #219)
	t.Run("Perceptual_DiffImageContent", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":               "perceptual",
					"image_path_a":       pathA,
					"image_path_b":       pathD,
					"diff_image_content": true,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("Expected success, got error %v", res.Content[0].(mcp.TextContent).Text)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "mismatch" {
			t.Fatalf("Expected perceptual mismatch, got status=%v", result["status"])
		}
		assertDiffDataURI(t, result)
		assertDiffImageContent(t, res, result)

		// 既定 (false) では content は JSON テキストのみ
		reqDefault := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathD,
				},
			},
		}
		resDefault, err := compareDesignHandler(context.Background(), reqDefault)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if len(resDefault.Content) != 1 {
			t.Errorf("Expected 1 content block by default, got %d", len(resDefault.Content))
		}

		// generate_diff=false では差分が無いので image ブロックを付けない
		reqNoDiff := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":               "perceptual",
					"image_path_a":       pathA,
					"image_path_b":       pathD,
					"generate_diff":      false,
					"diff_image_content": true,
				},
			},
		}
		resNoDiff, err := compareDesignHandler(context.Background(), reqNoDiff)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if len(resNoDiff.Content) != 1 {
			t.Errorf("Expected 1 content block when generate_diff=false, got %d", len(resNoDiff.Content))
		}
	})

	// ignore_region: 既知の差分領域をマスクして比較する
	t.Run("Perceptual_IgnoreRegion", func(t *testing.T) {
		// 指定なし: 左上の黒矩形 (pathE) と全面白 (pathF) は一致率75%で mismatch
		reqNoRegion := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathE,
					"image_path_b": pathF,
				},
			},
		}
		resNoRegion, err := compareDesignHandler(context.Background(), reqNoRegion)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultNoRegion map[string]interface{}
		json.Unmarshal([]byte(resNoRegion.Content[0].(mcp.TextContent).Text), &resultNoRegion)
		if resultNoRegion["status"] != "mismatch" {
			t.Errorf("Expected mismatch without ignore_region, got status=%v, rate=%v", resultNoRegion["status"], resultNoRegion["match_rate"])
		}
		if got := resultNoRegion["ignored_regions"]; got != float64(0) {
			t.Errorf("Expected ignored_regions=0 when ignore_region is omitted, got %v", got)
		}

		// 指定あり: 黒矩形領域をマスクすると完全一致で success
		reqRegion := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "perceptual",
					"image_path_a":  pathE,
					"image_path_b":  pathF,
					"ignore_region": "0,0,100,100",
				},
			},
		}
		resRegion, err := compareDesignHandler(context.Background(), reqRegion)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultRegion map[string]interface{}
		json.Unmarshal([]byte(resRegion.Content[0].(mcp.TextContent).Text), &resultRegion)
		if resultRegion["status"] != "success" || resultRegion["match_rate"] != "100.00%" {
			t.Errorf("Expected success and 100%% match with ignore_region, got status=%v, rate=%v", resultRegion["status"], resultRegion["match_rate"])
		}
		if got := resultRegion["ignored_regions"]; got != float64(1) {
			t.Errorf("Expected ignored_regions=1 with one ignore_region, got %v", got)
		}
		// 範囲内の ignore_region では警告フィールド (out_of_bounds_regions) は出ない
		if _, ok := resultRegion["out_of_bounds_regions"]; ok {
			t.Errorf("Expected no out_of_bounds_regions for in-bounds ignore_region, got %v", resultRegion["out_of_bounds_regions"])
		}
		if _, ok := resultRegion["partially_out_of_bounds_regions"]; ok {
			t.Errorf("Expected no partially_out_of_bounds_regions for in-bounds ignore_region, got %v", resultRegion["partially_out_of_bounds_regions"])
		}

		// 空セグメントはパース時にスキップされ、有効領域数だけ ignored_regions に入る
		reqEmptySeg := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "perceptual",
					"image_path_a":  pathE,
					"image_path_b":  pathF,
					"ignore_region": "0,0,100,100;;",
				},
			},
		}
		resEmptySeg, err := compareDesignHandler(context.Background(), reqEmptySeg)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultEmptySeg map[string]interface{}
		json.Unmarshal([]byte(resEmptySeg.Content[0].(mcp.TextContent).Text), &resultEmptySeg)
		if got := resultEmptySeg["ignored_regions"]; got != float64(1) {
			t.Errorf("Expected ignored_regions=1 when empty segments are skipped, got %v", got)
		}

		// 画像範囲外の ignore_region は何もマスクされず差分が残るため、座標ミスが
		// 分かるよう out_of_bounds_regions として応答で警告される (Issue #128)
		reqOutOfBounds := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "perceptual",
					"image_path_a":  pathE,
					"image_path_b":  pathF,
					"ignore_region": "500,500,100,100",
				},
			},
		}
		resOutOfBounds, err := compareDesignHandler(context.Background(), reqOutOfBounds)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultOutOfBounds map[string]interface{}
		json.Unmarshal([]byte(resOutOfBounds.Content[0].(mcp.TextContent).Text), &resultOutOfBounds)
		// 200x200 画像に対する "500,500,100,100" は全く交差しないため差分が残る
		if resultOutOfBounds["status"] != "mismatch" {
			t.Errorf("Expected mismatch with out-of-bounds ignore_region (nothing masked), got status=%v", resultOutOfBounds["status"])
		}
		gotRegions, ok := resultOutOfBounds["out_of_bounds_regions"].([]interface{})
		if !ok || len(gotRegions) != 1 || gotRegions[0] != "500,500,100,100" {
			t.Errorf("Expected out_of_bounds_regions=[500,500,100,100], got %v", resultOutOfBounds["out_of_bounds_regions"])
		}
		if got := resultOutOfBounds["ignored_regions"]; got != float64(1) {
			t.Errorf("Expected ignored_regions=1 for out-of-bounds region, got %v", got)
		}

		// 一部だけ画像外へはみ出す ignore_region はクリップされて意図より狭くマスク
		// されるため、partially_out_of_bounds_regions として応答で通知される (Issue #1059)
		reqPartial := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "perceptual",
					"image_path_a":  pathE,
					"image_path_b":  pathF,
					"ignore_region": "150,150,100,100",
				},
			},
		}
		resPartial, err := compareDesignHandler(context.Background(), reqPartial)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultPartial map[string]interface{}
		json.Unmarshal([]byte(resPartial.Content[0].(mcp.TextContent).Text), &resultPartial)
		gotPartial, ok := resultPartial["partially_out_of_bounds_regions"].([]interface{})
		if !ok || len(gotPartial) != 1 || gotPartial[0] != "150,150,100,100" {
			t.Errorf("Expected partially_out_of_bounds_regions=[150,150,100,100], got %v", resultPartial["partially_out_of_bounds_regions"])
		}
		if _, ok := resultPartial["out_of_bounds_regions"]; ok {
			t.Errorf("Expected no out_of_bounds_regions for partially clipped ignore_region, got %v", resultPartial["out_of_bounds_regions"])
		}
	})

	// perceptual で A/B のサイズが異なる場合、ignore_region は各画像の絶対ピクセルで
	// 適用されるため details に注記を出す (Issue #164)
	t.Run("Perceptual_IgnoreRegion_DifferentImageSizes", func(t *testing.T) {
		pathSmallWhite := saveTempImage(t, tmpDir, "imageSmallWhite.png", generateSolidImage(100, 100, color.White))
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "perceptual",
					"image_path_a":  pathE, // 200x200
					"image_path_b":  pathSmallWhite,
					"ignore_region": "0,0,100,100",
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if got := result["ignored_regions"]; got != float64(1) {
			t.Errorf("Expected ignored_regions=1, got %v", got)
		}
		details, ok := result["details"].([]interface{})
		if !ok || len(details) != 2 {
			t.Fatalf("Expected 2 detail entries when image sizes differ, got %v", result["details"])
		}
		note, ok := details[1].(string)
		if !ok || note != "note: image A is 200x200, image B is 100x100; ignore_region is applied in absolute pixels of each image" {
			t.Errorf("Expected size-mismatch ignore_region note, got %v", details[1])
		}
		if result["image_size_a"] != "200x200" || result["image_size_b"] != "100x100" {
			t.Errorf("Expected image_size_a=200x200 image_size_b=100x100, got a=%v b=%v", result["image_size_a"], result["image_size_b"])
		}
		const wantIgnoreSizeWarning = "ignore_region is applied to each image's own pixel coordinates; image sizes differ (A 200x200, B 100x100), so the same region may mask different areas"
		gotWarnings, ok := result["warnings"].([]interface{})
		if !ok {
			t.Fatalf("Expected warnings when ignore_region is set and image sizes differ, got %v", result["warnings"])
		}
		found := false
		for _, w := range gotWarnings {
			if w == wantIgnoreSizeWarning {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("Expected warnings to include %q, got %v", wantIgnoreSizeWarning, gotWarnings)
		}
	})

	// サイズ差だけでは ignore_region 座標の取り違えは起きないため、当該 warning は出さない。
	// details の ignore_region note も未指定時は出さない (Issue #305)。
	t.Run("Perceptual_DifferentImageSizes_NoIgnoreRegion_NoSizeWarning", func(t *testing.T) {
		pathSmallWhite := saveTempImage(t, tmpDir, "imageSmallWhiteNoRegion.png", generateSolidImage(100, 100, color.White))
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathE, // 200x200
					"image_path_b": pathSmallWhite,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if got := result["ignored_regions"]; got != float64(0) {
			t.Errorf("Expected ignored_regions=0, got %v", got)
		}
		if details, ok := result["details"].([]interface{}); ok {
			for _, d := range details {
				s, _ := d.(string)
				if strings.Contains(s, "ignore_region") {
					t.Errorf("Expected no ignore_region note in details without ignore_region, got %v", details)
				}
			}
		}
		if warnings, ok := result["warnings"].([]interface{}); ok {
			for _, w := range warnings {
				s, _ := w.(string)
				if strings.Contains(s, "ignore_region is applied to each image's own pixel coordinates") {
					t.Errorf("Expected no ignore_region size-mismatch warning without ignore_region, got %v", warnings)
				}
			}
		}
	})

	// diff_blocks / total_blocks: aHash の差分セル数を数量として応答へ含める
	// (strict の diff_pixels / total_pixels に対応。Issue #141)
	t.Run("Perceptual_DiffBlocks", func(t *testing.T) {
		// 指定なし: pathE (左上100x100の黒矩形) vs pathF (全面白) は
		// 16x16 グリッドの左上 8x8 = 64 セルが不一致 (一致率75%)
		reqNoRegion := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathE,
					"image_path_b": pathF,
				},
			},
		}
		resNoRegion, err := compareDesignHandler(context.Background(), reqNoRegion)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultNoRegion map[string]interface{}
		json.Unmarshal([]byte(resNoRegion.Content[0].(mcp.TextContent).Text), &resultNoRegion)

		totalBlocks, ok := resultNoRegion["total_blocks"].(float64)
		if !ok {
			t.Fatalf("Expected numeric total_blocks, got %T: %v", resultNoRegion["total_blocks"], resultNoRegion["total_blocks"])
		}
		if totalBlocks != 256 {
			t.Errorf("Expected total_blocks=256 (16x16 aHash grid), got %v", totalBlocks)
		}
		diffBlocks, ok := resultNoRegion["diff_blocks"].(float64)
		if !ok {
			t.Fatalf("Expected numeric diff_blocks, got %T: %v", resultNoRegion["diff_blocks"], resultNoRegion["diff_blocks"])
		}
		if diffBlocks != 64 {
			t.Errorf("Expected diff_blocks=64 (top-left 8x8 cells differ), got %v", diffBlocks)
		}
		// diff_blocks / total_blocks から算出される一致率と match_rate_value が整合すること
		if got, want := resultNoRegion["match_rate_value"], float64(256-64)/256*100; got != want {
			t.Errorf("Expected match_rate_value=%v consistent with diff_blocks/total_blocks, got %v", want, got)
		}
		// details は差分セル数を "N of 256 blocks differ" として含み、
		// 非空の diff_region があるとき場所の1文を追記する (Issue #253)
		details, ok := resultNoRegion["details"].([]interface{})
		if !ok || len(details) != 2 {
			t.Fatalf("Expected 2 detail entries in perceptual result, got %v", resultNoRegion["details"])
		}
		if s, ok := details[0].(string); !ok || !strings.Contains(s, "64 of 256 blocks differ") {
			t.Errorf("Expected details to contain '64 of 256 blocks differ', got %v", details[0])
		}
		if resultNoRegion["diff_region"] != "0,0,100,100" {
			t.Errorf("Expected diff_region=0,0,100,100 (top-left 8x8 cells on 200x200), got %v", resultNoRegion["diff_region"])
		}
		if s, ok := details[1].(string); !ok || !strings.Contains(s, "0,0,100,100") {
			t.Errorf("Expected details to mention diff_region 0,0,100,100, got %v", details[1])
		}
		if resultNoRegion["image_size_a"] != "200x200" || resultNoRegion["image_size_b"] != "200x200" {
			t.Errorf("Expected image_size_a/b=200x200, got a=%v b=%v", resultNoRegion["image_size_a"], resultNoRegion["image_size_b"])
		}

		// ignore_region で既知の差分領域をマスクすると diff_blocks=0
		reqRegion := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "perceptual",
					"image_path_a":  pathE,
					"image_path_b":  pathF,
					"ignore_region": "0,0,100,100",
				},
			},
		}
		resRegion, err := compareDesignHandler(context.Background(), reqRegion)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultRegion map[string]interface{}
		json.Unmarshal([]byte(resRegion.Content[0].(mcp.TextContent).Text), &resultRegion)
		if got := resultRegion["diff_blocks"]; got != float64(0) {
			t.Errorf("Expected diff_blocks=0 with ignore_region, got %v", got)
		}
		if detailsRegion, ok := resultRegion["details"].([]interface{}); !ok || len(detailsRegion) != 1 {
			t.Fatalf("Expected 1 detail entry with ignore_region, got %v", resultRegion["details"])
		} else if str, ok := detailsRegion[0].(string); !ok || !strings.Contains(str, "0 of 256 blocks differ") {
			t.Errorf("Expected details to contain '0 of 256 blocks differ', got %v", detailsRegion[0])
		}
		if _, ok := resultRegion["diff_region"]; ok {
			t.Errorf("Expected no diff_region when all cells match, got %v", resultRegion["diff_region"])
		}
	})

	// 一様画像 (ベタ塗り) のペアは aHash が退化し、全面白 vs 全面黒でも一致率100%で
	// 合格してしまう。status / match_rate は変えず warnings で気付かせる (Issue #131)
	t.Run("Perceptual_UniformImage_Warnings", func(t *testing.T) {
		pathBlack := saveTempImage(t, tmpDir, "imageUniformBlack.png", generateSolidImage(200, 200, color.Black))

		// pathF (全面白) vs 全面黒: 挙動は success/100% のまま warnings が付く
		reqUniform := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathF,
					"image_path_b": pathBlack,
				},
			},
		}
		resUniform, err := compareDesignHandler(context.Background(), reqUniform)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultUniform map[string]interface{}
		json.Unmarshal([]byte(resUniform.Content[0].(mcp.TextContent).Text), &resultUniform)
		if resultUniform["status"] != "success" || resultUniform["match_rate"] != "100.00%" {
			t.Errorf("Expected success and 100%% match for uniform pair (behavior unchanged), got status=%v, rate=%v", resultUniform["status"], resultUniform["match_rate"])
		}
		gotWarnings, ok := resultUniform["warnings"].([]interface{})
		if !ok || len(gotWarnings) != 2 {
			t.Fatalf("Expected 2 warnings for all-white vs all-black, got %v", resultUniform["warnings"])
		}
		if gotWarnings[0] != "degenerate aHash: image A is uniform; perceptual match may be unreliable" {
			t.Errorf("Unexpected warning for image A: %v", gotWarnings[0])
		}
		if gotWarnings[1] != "degenerate aHash: image B is uniform; perceptual match may be unreliable" {
			t.Errorf("Unexpected warning for image B: %v", gotWarnings[1])
		}

		// 通常の明暗パターンを持つペアでは warnings フィールドは含まれない
		reqNormal := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathC,
				},
			},
		}
		resNormal, err := compareDesignHandler(context.Background(), reqNormal)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultNormal map[string]interface{}
		json.Unmarshal([]byte(resNormal.Content[0].(mcp.TextContent).Text), &resultNormal)
		if _, ok := resultNormal["warnings"]; ok {
			t.Errorf("Expected no warnings for non-uniform pair, got %v", resultNormal["warnings"])
		}
	})

	// strict の差分 0 合格は両画像が単色ベタ塗りでも success・100% になる。
	// status / match_rate は変えず warnings で空洞比較を通知する (Issue #227)
	t.Run("Strict_UniformImage_Warnings", func(t *testing.T) {
		const wantWarning = "degenerate comparison: both images are uniform; strict match may be vacuous (blank capture failure or over-broad ignore_region)"

		reqUniform := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "strict",
					"image_path_a": pathF,
					"image_path_b": pathF,
				},
			},
		}
		resUniform, err := compareDesignHandler(context.Background(), reqUniform)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultUniform map[string]interface{}
		json.Unmarshal([]byte(resUniform.Content[0].(mcp.TextContent).Text), &resultUniform)
		if resultUniform["status"] != "success" || resultUniform["match_rate"] != "100.00%" {
			t.Errorf("Expected success and 100%% match for all-white pair (behavior unchanged), got status=%v, rate=%v", resultUniform["status"], resultUniform["match_rate"])
		}
		gotWarnings, ok := resultUniform["warnings"].([]interface{})
		if !ok || len(gotWarnings) != 1 || gotWarnings[0] != wantWarning {
			t.Errorf("Expected warnings=[%q], got %v", wantWarning, resultUniform["warnings"])
		}

		reqNormal := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "strict",
					"image_path_a": pathA,
					"image_path_b": pathA,
				},
			},
		}
		resNormal, err := compareDesignHandler(context.Background(), reqNormal)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultNormal map[string]interface{}
		json.Unmarshal([]byte(resNormal.Content[0].(mcp.TextContent).Text), &resultNormal)
		if resultNormal["status"] != "success" {
			t.Errorf("Expected success for identical non-uniform pair, got status=%v", resultNormal["status"])
		}
		if _, ok := resultNormal["warnings"]; ok {
			t.Errorf("Expected no warnings for non-uniform pair, got %v", resultNormal["warnings"])
		}
	})

	// 背景透過PNG (Figma のフレーム書き出し等) の透過ピクセルを白背景に合成して
	// から輝度化することを検証する (Issue #134)。アルファを無視して透過部分を
	// 「黒」として扱うと、strict (pixelmatch は白背景に合成して比較) だけが通り、
	// perceptual だけが大差分の誤不一致になっていた。
	t.Run("Perceptual_TransparentBackground_WhiteComposite", func(t *testing.T) {
		// 全面透過 200x200 (全ピクセル alpha=0) vs 全面白 (pathF):
		// 白合成後は同じ全面白のため 100% 一致する (両画像とも一様のため
		// uniform 警告は発火するが合否には影響しない)。
		pathTransparent := saveTempImage(t, tmpDir, "imageTransparent.png", image.NewRGBA(image.Rect(0, 0, 200, 200)))

		reqFull := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathTransparent,
					"image_path_b": pathF,
				},
			},
		}
		resFull, err := compareDesignHandler(context.Background(), reqFull)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultFull map[string]interface{}
		json.Unmarshal([]byte(resFull.Content[0].(mcp.TextContent).Text), &resultFull)
		if resultFull["status"] != "success" || resultFull["match_rate"] != "100.00%" {
			t.Errorf("Expected full transparent vs full white to match 100%% after white compositing, got status=%v, rate=%v", resultFull["status"], resultFull["match_rate"])
		}

		// 透過背景 + 右半分に黒矩形 (Figma の背景透過書き出しを模擬) vs
		// pathA (白背景 + 同じ黒矩形): 透過部分が「黒」として扱われると透過側が
		// 一様な全面黒になり 50% の誤不一致になるが、白合成されれば 100% 一致する。
		imgTransparentContent := image.NewRGBA(image.Rect(0, 0, 200, 200))
		draw.Draw(imgTransparentContent, image.Rect(100, 0, 200, 200), &image.Uniform{color.Black}, image.Point{}, draw.Src)
		pathTransparentContent := saveTempImage(t, tmpDir, "imageTransparentContent.png", imgTransparentContent)

		reqContent := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathTransparentContent,
					"image_path_b": pathA,
				},
			},
		}
		resContent, err := compareDesignHandler(context.Background(), reqContent)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultContent map[string]interface{}
		json.Unmarshal([]byte(resContent.Content[0].(mcp.TextContent).Text), &resultContent)
		if resultContent["status"] != "success" || resultContent["match_rate"] != "100.00%" {
			t.Errorf("Expected transparent-bg content vs white-bg content to match 100%% after white compositing, got status=%v, rate=%v", resultContent["status"], resultContent["match_rate"])
		}
	})

	// 差分PNG一時ファイルが /tmp に蓄積しないことを確認する（Issue #32）。
	t.Run("Perceptual_NoDiffTempFiles", func(t *testing.T) {
		before, err := countDiffTempFiles()
		if err != nil {
			t.Fatalf("failed to list temp dir: %v", err)
		}

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathD,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		assertDiffDataURI(t, result)

		after, err := countDiffTempFiles()
		if err != nil {
			t.Fatalf("failed to list temp dir: %v", err)
		}
		if after != before {
			t.Errorf("expected no new perceptual-diff-*.png files in %s, before=%d after=%d", os.TempDir(), before, after)
		}
	})

	t.Run("Perceptual_Threshold_Too_Low", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathC,
					"threshold":    0.1, // strict モードと同じ感覚で 0.1 を渡す誤用
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Errorf("Expected error result for perceptual threshold below 1.0, got content=%v", res.Content[0].(mcp.TextContent).Text)
		}
	})

	// min_match パラメータ (perceptual モード専用) のテスト
	t.Run("Perceptual_MinMatch_Success", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathC,
					"min_match":    98.0,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" {
			t.Errorf("Expected success with min_match=98.0, got status=%v", result["status"])
		}
		if v, ok := result["min_match"].(float64); !ok || v != 98.0 {
			t.Errorf("Expected min_match=98.0 in response, got %v", result["min_match"])
		}
	})

	t.Run("Perceptual_MinMatch_Mismatch", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathD,
					"min_match":    98.0,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "mismatch" {
			t.Errorf("Expected mismatch with min_match=98.0, got status=%v", result["status"])
		}
	})

	t.Run("Perceptual_MinMatch_DisplayRounding", func(t *testing.T) {
		// 16x16 の左右分割で 5 セルだけ反転すると一致率は 98.046875% → 表示 98.05%
		imgBase := generateSplitImage(16, 16, color.White, color.Black)
		imgFlip := generateSplitImage(16, 16, color.White, color.Black)
		rgba, ok := imgFlip.(*image.RGBA)
		if !ok {
			t.Fatalf("expected *image.RGBA from generateSplitImage")
		}
		for i := 0; i < 5; i++ {
			rgba.Set(i, 0, color.Black)
		}
		pathBase := saveTempImage(t, tmpDir, "perceptual-round-base.png", imgBase)
		pathFlip := saveTempImage(t, tmpDir, "perceptual-round-flip.png", imgFlip)

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathBase,
					"image_path_b": pathFlip,
					"min_match":    98.05,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["diff_blocks"] != float64(5) {
			t.Fatalf("Expected diff_blocks=5, got %v", result["diff_blocks"])
		}
		wantRaw := float64(256-5) / 256 * 100
		if got := result["match_rate_value"]; got != wantRaw {
			t.Errorf("Expected raw match_rate_value=%v, got %v", wantRaw, got)
		}
		if result["match_rate"] != "98.05%" {
			t.Errorf("Expected displayed match_rate=98.05%%, got %v", result["match_rate"])
		}
		if result["status"] != "success" {
			t.Errorf("Expected success when displayed match_rate equals min_match=98.05, got status=%v", result["status"])
		}
		if got := result["judged_match_rate"]; got != 98.05 {
			t.Errorf("Expected judged_match_rate=98.05 (rounded value used for the verdict), got %v", got)
		}
	})

	// Issue #647: details の Minimum required は合否に使う min_match を %.2f で表示する
	// (%.1f だと 98.55 が 98.5% になり、表示上は閾値を満たしているように見えるが mismatch になり得る)
	t.Run("Perceptual_MinMatch_DetailsTwoDecimals", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathA,
					"min_match":    98.55,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" {
			t.Errorf("Expected success for identical images, got status=%v", result["status"])
		}
		details, ok := result["details"].([]interface{})
		if !ok || len(details) == 0 {
			t.Fatalf("Expected non-empty details, got %v", result["details"])
		}
		detail0, _ := details[0].(string)
		const want = "Minimum required: 98.55%"
		if !strings.Contains(detail0, want) {
			t.Errorf("Expected details to contain %q, got %q", want, detail0)
		}
	})

	t.Run("Perceptual_MinMatch_AcceptsLowValue", func(t *testing.T) {
		// min_match は 0.0-100.0 を許容する (threshold と異なり 1.0 未満でもエラーにしない)
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathD,
					"min_match":    0.5,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if res.IsError {
			t.Errorf("Expected no error for min_match=0.5, got content=%v", res.Content[0].(mcp.TextContent).Text)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		// 0.5% 基準なら不一致画像でも success になるはず
		if result["status"] != "success" {
			t.Errorf("Expected success with min_match=0.5, got status=%v", result["status"])
		}
		// 指定した min_match が実効値としてそのまま応答に echo されることの検証
		if got := result["min_match"]; got != float64(0.5) {
			t.Errorf("Expected min_match=0.5, got %v", got)
		}
	})

	// Issue #980: min_match < 1.0 は status を変えず warnings で知らせる。
	// A (左白/右黒) vs D (上白/下黒) は一致率 50% 前後の不一致ペアで、
	// 他の warnings (一様・アスペクト比・ignore_region) は付かない。
	t.Run("Perceptual_MinMatchBelow1_Warns", func(t *testing.T) {
		cases := []struct {
			minMatch    float64
			wantStatus  string
			wantWarning string // 空なら warnings が付かないこと
		}{
			{0.0, "success", "min_match is 0.00% (< 1.0%); nearly every perceptual comparison passes regardless of the images"},
			{1.0, "success", ""}, // 境界: 1.0 では警告なし (一致率 >= 1.0 で合格)
			{98.0, "mismatch", ""},
		}
		for _, tc := range cases {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "perceptual",
						"image_path_a": pathA,
						"image_path_b": pathD,
						"min_match":    tc.minMatch,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("min_match=%v: unexpected error: %v", tc.minMatch, res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != tc.wantStatus {
				t.Errorf("min_match=%v: status=%v, want %v", tc.minMatch, result["status"], tc.wantStatus)
			}
			warnings, hasWarnings := result["warnings"]
			if tc.wantWarning == "" {
				if hasWarnings {
					t.Errorf("min_match=%v: warnings=%v, want none", tc.minMatch, warnings)
				}
				continue
			}
			warnList, ok := warnings.([]interface{})
			if !ok || len(warnList) != 1 || warnList[0] != tc.wantWarning {
				t.Errorf("min_match=%v: warnings=%v, want [%q]", tc.minMatch, warnings, tc.wantWarning)
			}
		}
	})

	t.Run("Perceptual_MinMatch_OutOfRange", func(t *testing.T) {
		for _, val := range []float64{-1.0, 101.0} {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "perceptual",
						"image_path_a": pathA,
						"image_path_b": pathC,
						"min_match":    val,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Errorf("Expected error for perceptual min_match=%.1f, got content=%v", val, res.Content[0].(mcp.TextContent).Text)
			}
		}
	})

	t.Run("Perceptual_MinMatch_PrefersOverThreshold", func(t *testing.T) {
		// min_match と threshold の同時指定は相互排他エラーにする
		// (threshold=0.1 は min_match 単独時に strict スケール混同として拒否される値)
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathD,
					"min_match":    98.0,
					"threshold":    0.1,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Errorf("Expected error when both min_match and threshold are specified, got content=%v", res.Content[0].(mcp.TextContent).Text)
		}
	})

	// perceptual 応答の min_match echo のテスト (Issue #129)
	// perceptual は常に閾値で合否判定するため、実効 min_match (threshold エイリアス
	// 解決後を含む) を常に応答へ含め、どの閾値で判定されたかを検証可能にする。
	t.Run("Perceptual_MinMatch_Echo", func(t *testing.T) {
		// 未指定時はデフォルトの 98.0 が応答される
		reqDefault := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathC,
				},
			},
		}
		resDefault, err := compareDesignHandler(context.Background(), reqDefault)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultDefault map[string]interface{}
		json.Unmarshal([]byte(resDefault.Content[0].(mcp.TextContent).Text), &resultDefault)
		if v, ok := resultDefault["min_match"].(float64); !ok || v != 98.0 {
			t.Errorf("Expected default min_match=98.0 in response, got %v", resultDefault["min_match"])
		}

		// 明示指定時は指定値が応答される
		reqExplicit := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathC,
					"min_match":    50.0,
				},
			},
		}
		resExplicit, err := compareDesignHandler(context.Background(), reqExplicit)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultExplicit map[string]interface{}
		json.Unmarshal([]byte(resExplicit.Content[0].(mcp.TextContent).Text), &resultExplicit)
		if v, ok := resultExplicit["min_match"].(float64); !ok || v != 50.0 {
			t.Errorf("Expected min_match=50.0 in response, got %v", resultExplicit["min_match"])
		}

		// threshold エイリアス使用時は解決後の値が応答される
		reqAlias := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathC,
					"threshold":    99.0,
				},
			},
		}
		resAlias, err := compareDesignHandler(context.Background(), reqAlias)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultAlias map[string]interface{}
		json.Unmarshal([]byte(resAlias.Content[0].(mcp.TextContent).Text), &resultAlias)
		if v, ok := resultAlias["min_match"].(float64); !ok || v != 99.0 {
			t.Errorf("Expected resolved min_match=99.0 in response for threshold alias, got %v", resultAlias["min_match"])
		}
	})

	// =================================================================
	// base64 入力のテスト (perceptual / strict モード)
	// =================================================================
	t.Run("Perceptual_Base64_Input", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":           "perceptual",
					"image_a_base64": encodePNGBase64(t, imgA),
					"image_b_base64": encodePNGBase64(t, imgC),
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" || result["match_rate"] != "100.00%" {
			t.Errorf("Expected perceptual base64 success, got status=%v, rate=%v", result["status"], result["match_rate"])
		}
	})

	// 改行・スペース入り base64 はパス入力と同じ比較結果になる (Issue #207)
	t.Run("Perceptual_Base64_Whitespace_Matches_Path", func(t *testing.T) {
		reqPath := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathC,
				},
			},
		}
		resPath, err := compareDesignHandler(context.Background(), reqPath)
		if err != nil {
			t.Fatalf("path handler failed: %v", err)
		}
		var resultPath map[string]interface{}
		if err := json.Unmarshal([]byte(resPath.Content[0].(mcp.TextContent).Text), &resultPath); err != nil {
			t.Fatalf("path result json: %v", err)
		}

		reqWrapped := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":           "perceptual",
					"image_a_base64": wrapBase64MIME(encodePNGBase64(t, imgA)),
					"image_b_base64": wrapBase64MIME(encodePNGBase64(t, imgC)),
				},
			},
		}
		resWrapped, err := compareDesignHandler(context.Background(), reqWrapped)
		if err != nil {
			t.Fatalf("wrapped base64 handler failed: %v", err)
		}
		var resultWrapped map[string]interface{}
		if err := json.Unmarshal([]byte(resWrapped.Content[0].(mcp.TextContent).Text), &resultWrapped); err != nil {
			t.Fatalf("wrapped result json: %v", err)
		}
		if resultWrapped["status"] != resultPath["status"] || resultWrapped["match_rate"] != resultPath["match_rate"] {
			t.Errorf("wrapped base64 status=%v rate=%v, want path status=%v rate=%v",
				resultWrapped["status"], resultWrapped["match_rate"], resultPath["status"], resultPath["match_rate"])
		}
	})

	t.Run("Strict_Base64_Input", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":           "strict",
					"image_a_base64": encodePNGBase64(t, imgA),
					"image_b_base64": encodePNGBase64(t, imgC),
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "mismatch" {
			t.Errorf("Expected strict base64 mismatch, got status=%v", result["status"])
		}
	})

	// パディング省略の実 PNG base64 でも strict 比較が成功する (Issue #293)
	t.Run("Strict_Base64_Unpadded_Success", func(t *testing.T) {
		padded := encodePNGBase64(t, imgA)
		unpadded := strings.TrimRight(padded, "=")
		if unpadded == padded {
			t.Fatal("PNG base64 unexpectedly needs no padding")
		}
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":           "strict",
					"image_a_base64": unpadded,
					"image_b_base64": unpadded,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("expected success with unpadded PNG base64, got error: %v", res.Content[0].(mcp.TextContent).Text)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" {
			t.Errorf("Expected strict unpadded base64 success, got status=%v", result["status"])
		}
	})

	// 本ツールの diff_image が返す data URI 形式 ("data:image/png;base64,...") を
	// そのまま再入力できることを検証する (Issue #127: ラウンドトリップ)
	t.Run("Perceptual_Base64_DataURI_Input", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":           "perceptual",
					"image_a_base64": "data:image/png;base64," + encodePNGBase64(t, imgA),
					"image_b_base64": "data:image/png;base64," + encodePNGBase64(t, imgC),
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" || result["match_rate"] != "100.00%" {
			t.Errorf("Expected perceptual data URI base64 success, got status=%v, rate=%v, content=%v",
				result["status"], result["match_rate"], res.Content[0].(mcp.TextContent).Text)
		}
	})

	// プレーン base64 と data URI 形式を混在させて入力できることを検証する (Issue #150)
	t.Run("Strict_Base64_DataURI_Input", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":           "strict",
					"image_a_base64": encodePNGBase64(t, imgA),
					"image_b_base64": "data:image/png;base64," + encodePNGBase64(t, imgC),
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "mismatch" {
			t.Errorf("Expected strict data URI base64 mismatch, got status=%v", result["status"])
		}
	})

	t.Run("Perceptual_Base64_Path_Exclusive", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":           "perceptual",
					"image_path_a":   pathA,
					"image_a_base64": encodePNGBase64(t, imgA),
					"image_b_base64": encodePNGBase64(t, imgC),
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Errorf("Expected error when both path and base64 are specified, got content=%v", res.Content[0].(mcp.TextContent).Text)
		}
	})

	// =================================================================
	// 3. strict モード (厳密ピクセル比較) のテスト
	// =================================================================
	// =================================================================
	// 4. 範囲バリデーションのテスト
	// =================================================================
	t.Run("LayoutTree_Threshold_OutOfRange", func(t *testing.T) {
		figmaLayout := `[{"id":"1","name":"a","x":0,"y":0,"w":100,"h":100}]`
		webLayout := `[{"selector":".a","x":0,"y":0,"w":100,"h":100}]`

		for _, val := range []float64{-0.1, 1.5, 100.0} {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "layout_tree",
						"figma_layout": figmaLayout,
						"web_layout":   webLayout,
						"threshold":    val,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Errorf("Expected error for layout_tree threshold=%.1f, got content=%v", val, res.Content[0].(mcp.TextContent).Text)
			}
		}
	})

	t.Run("LayoutTree_PassRate_OutOfRange", func(t *testing.T) {
		figmaLayout := `[{"id":"1","name":"a","x":0,"y":0,"w":100,"h":100}]`
		webLayout := `[{"selector":".a","x":0,"y":0,"w":100,"h":100}]`

		for _, val := range []float64{-1.0, 101.0, 200.0} {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "layout_tree",
						"figma_layout": figmaLayout,
						"web_layout":   webLayout,
						"pass_rate":    val,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Errorf("Expected error for layout_tree pass_rate=%.1f, got content=%v", val, res.Content[0].(mcp.TextContent).Text)
			}
		}
	})

	t.Run("Perceptual_Threshold_Above100", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathC,
					"threshold":    150.0,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Errorf("Expected error for perceptual threshold=150.0, got content=%v", res.Content[0].(mcp.TextContent).Text)
		}
	})

	t.Run("Strict_Threshold_OutOfRange", func(t *testing.T) {
		for _, val := range []float64{-0.1, 1.5, 50.0} {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "strict",
						"image_path_a": pathA,
						"image_path_b": pathC,
						"threshold":    val,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Errorf("Expected error for strict threshold=%.1f, got content=%v", val, res.Content[0].(mcp.TextContent).Text)
			}
		}
	})

	t.Run("Strict_EffectiveThreshold_Echo", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "strict",
					"image_path_a": pathA,
					"image_path_b": pathC,
					"threshold":    0.25,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if v, ok := result["effective_threshold"].(float64); !ok || v != 0.25 {
			t.Errorf("Expected effective_threshold=0.25 in response, got %v", result["effective_threshold"])
		}
	})

	t.Run("StrictMode_MismatchColor", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "strict",
					"image_path_a": pathA,
					"image_path_b": pathC, // 色の差があるため不一致
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "mismatch" {
			t.Errorf("Expected strict mode mismatch, got status=%v", result["status"])
		}
		if diffImage, ok := result["diff_image"].(string); !ok || diffImage == "" {
			t.Errorf("Expected non-empty diff_image, got %v", result["diff_image"])
		}
		// details は全モードで文字列配列に統一されている (strict も配列で返す)
		details, ok := result["details"].([]interface{})
		if !ok {
			t.Fatalf("Expected details array in strict result, got %v", result["details"])
		}
		if len(details) != 1 {
			t.Errorf("Expected 1 detail entry in strict result, got %d: %v", len(details), details)
		}
		// 数値一致率が差分ピクセル数と整合することの検証
		totalPixels, _ := result["total_pixels"].(float64)
		diffPixels, _ := result["diff_pixels"].(float64)
		expectedRate := (totalPixels - diffPixels) / totalPixels * 100.0
		if v, ok := result["match_rate_value"].(float64); !ok || v != expectedRate {
			t.Errorf("Expected match_rate_value=%v (consistent with diff/total pixels), got %v", expectedRate, result["match_rate_value"])
		}
		// 色差許容は常に判定に使うため、未指定時もデフォルト 0.1 を echo する
		if v, ok := result["effective_threshold"].(float64); !ok || v != 0.1 {
			t.Errorf("Expected default effective_threshold=0.1 in response, got %v", result["effective_threshold"])
		}
		// 実効パラメータ max_diff_pixels も未指定時の既定値 0 が応答に含まれることの検証
		if got := result["max_diff_pixels"]; got != float64(0) {
			t.Errorf("Expected max_diff_pixels=0 (default), got %v", got)
		}
		// include_aa も未指定時の既定 false を常に echo する (Issue #438)
		if got := result["include_aa"]; got != false {
			t.Errorf("Expected include_aa=false (default), got %v", got)
		}
		if result["image_size"] != "200x200" {
			t.Errorf("Expected image_size=200x200, got %v", result["image_size"])
		}
	})

	// generate_diff=false で差分画像 (base64) は返さず、diff_regions は返す (Issue #499)
	t.Run("StrictMode_GenerateDiff_False", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "strict",
					"image_path_a":  pathA,
					"image_path_b":  pathC,
					"generate_diff": false,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "mismatch" {
			t.Errorf("Expected strict mode mismatch, got status=%v", result["status"])
		}
		if diffImage, ok := result["diff_image"].(string); !ok || diffImage != "" {
			t.Errorf("Expected empty diff_image with generate_diff=false, got %v", result["diff_image"])
		}
		raw, ok := result["diff_regions"].([]interface{})
		if !ok || len(raw) == 0 {
			t.Errorf("Expected diff_regions with generate_diff=false, got %v", result["diff_regions"])
		}
	})

	// Issue #187: pathE (左上 100x100 黒) vs pathF (全面白) の bounding box
	t.Run("StrictMode_DiffRegions", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "strict",
					"image_path_a": pathE,
					"image_path_b": pathF,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		raw, ok := result["diff_regions"].([]interface{})
		if !ok || len(raw) != 1 {
			t.Fatalf("Expected 1 diff_region for pathE vs pathF, got %v", result["diff_regions"])
		}
		region, ok := raw[0].(map[string]interface{})
		if !ok {
			t.Fatalf("Expected diff_regions[0] object, got %T", raw[0])
		}
		if region["x"] != float64(0) || region["y"] != float64(0) || region["w"] != float64(100) || region["h"] != float64(100) {
			t.Errorf("Expected top-left 100x100 region, got %v", region)
		}
		if region["diff_pixels"] != float64(10000) {
			t.Errorf("Expected diff_pixels=10000, got %v", region["diff_pixels"])
		}

		reqOff := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "strict",
					"image_path_a":  pathE,
					"image_path_b":  pathF,
					"generate_diff": false,
				},
			},
		}
		resOff, err := compareDesignHandler(context.Background(), reqOff)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultOff map[string]interface{}
		json.Unmarshal([]byte(resOff.Content[0].(mcp.TextContent).Text), &resultOff)
		if diffImage, ok := resultOff["diff_image"].(string); !ok || diffImage != "" {
			t.Errorf("Expected empty diff_image with generate_diff=false, got %v", resultOff["diff_image"])
		}
		rawOff, ok := resultOff["diff_regions"].([]interface{})
		if !ok || len(rawOff) != 1 {
			t.Fatalf("Expected 1 diff_region with generate_diff=false, got %v", resultOff["diff_regions"])
		}
		regionOff, ok := rawOff[0].(map[string]interface{})
		if !ok {
			t.Fatalf("Expected diff_regions[0] object, got %T", rawOff[0])
		}
		if regionOff["x"] != float64(0) || regionOff["y"] != float64(0) || regionOff["w"] != float64(100) || regionOff["h"] != float64(100) {
			t.Errorf("Expected top-left 100x100 region with generate_diff=false, got %v", regionOff)
		}
		if regionOff["diff_pixels"] != float64(10000) {
			t.Errorf("Expected diff_pixels=10000 with generate_diff=false, got %v", regionOff["diff_pixels"])
		}
		// 切り詰めなしでも総数を diff_region_count として返す (Issue #918)。
		if got := result["diff_region_count"]; got != float64(1) {
			t.Errorf("diff_region_count=%v, want 1", got)
		}
		if _, ok := result["diff_regions_total"]; ok {
			t.Errorf("diff_regions_total should no longer be returned, got %v", result["diff_regions_total"])
		}
	})

	// Issue #918: 11 連結成分の差分は diff_regions を 10 件に切り詰め、
	// 切り詰め前総数を diff_region_count で通知する (warnings には載せない)。
	t.Run("StrictMode_DiffRegionCount_WhenTruncated", func(t *testing.T) {
		white := color.RGBA{255, 255, 255, 255}
		black := color.RGBA{0, 0, 0, 255}
		imgWhite := generateSolidImage(40, 4, white)
		imgDots := image.NewRGBA(image.Rect(0, 0, 40, 4))
		draw.Draw(imgDots, imgDots.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)
		for i := 0; i < 11; i++ {
			imgDots.SetRGBA(i*2, 0, black)
		}
		pathWhite := saveTempImage(t, tmpDir, "diff-regions-total-white.png", imgWhite)
		pathDots := saveTempImage(t, tmpDir, "diff-regions-total-dots.png", imgDots)

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "strict",
					"image_path_a":  pathWhite,
					"image_path_b":  pathDots,
					"generate_diff": false,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		raw, ok := result["diff_regions"].([]interface{})
		if !ok || len(raw) != 10 {
			t.Fatalf("Expected 10 diff_regions after cap, got %v", result["diff_regions"])
		}
		if got := result["diff_region_count"]; got != float64(11) {
			t.Errorf("diff_region_count=%v, want 11 (len(diff_regions) < count indicates truncation)", got)
		}
		if _, ok := result["diff_regions_total"]; ok {
			t.Errorf("diff_regions_total should no longer be returned, got %v", result["diff_regions_total"])
		}
		// 切り捨ては warnings に載せない (Issue #918): warnings は空で省略される。
		if _, ok := result["warnings"]; ok {
			t.Errorf("warnings should be omitted for capped diff_regions, got %v", result["warnings"])
		}
	})

	// diff_on_mismatch=true: 同一画像の success では空、色差 mismatch では生成する
	t.Run("StrictMode_DiffOnMismatch", func(t *testing.T) {
		reqMatch := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":             "strict",
					"image_path_a":     pathA,
					"image_path_b":     pathA,
					"diff_on_mismatch": true,
				},
			},
		}
		resMatch, err := compareDesignHandler(context.Background(), reqMatch)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultMatch map[string]interface{}
		json.Unmarshal([]byte(resMatch.Content[0].(mcp.TextContent).Text), &resultMatch)
		if resultMatch["status"] != "success" {
			t.Fatalf("Expected strict success for identical images, got status=%v", resultMatch["status"])
		}
		if diffImage, ok := resultMatch["diff_image"].(string); !ok || diffImage != "" {
			t.Errorf("Expected empty diff_image on success with diff_on_mismatch=true, got %v", resultMatch["diff_image"])
		}

		reqMismatch := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":             "strict",
					"image_path_a":     pathA,
					"image_path_b":     pathC,
					"diff_on_mismatch": true,
				},
			},
		}
		resMismatch, err := compareDesignHandler(context.Background(), reqMismatch)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultMismatch map[string]interface{}
		json.Unmarshal([]byte(resMismatch.Content[0].(mcp.TextContent).Text), &resultMismatch)
		if resultMismatch["status"] != "mismatch" {
			t.Errorf("Expected strict mismatch, got status=%v", resultMismatch["status"])
		}
		if diffImage, ok := resultMismatch["diff_image"].(string); !ok || diffImage == "" {
			t.Errorf("Expected non-empty diff_image on mismatch with diff_on_mismatch=true, got %v", resultMismatch["diff_image"])
		}

		reqBoth := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":             "strict",
					"image_path_a":     pathA,
					"image_path_b":     pathC,
					"generate_diff":    false,
					"diff_on_mismatch": true,
				},
			},
		}
		resBoth, err := compareDesignHandler(context.Background(), reqBoth)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultBoth map[string]interface{}
		json.Unmarshal([]byte(resBoth.Content[0].(mcp.TextContent).Text), &resultBoth)
		if resultBoth["status"] != "mismatch" {
			t.Errorf("Expected strict mismatch, got status=%v", resultBoth["status"])
		}
		if diffImage, ok := resultBoth["diff_image"].(string); !ok || diffImage != "" {
			t.Errorf("Expected empty diff_image with generate_diff=false even on mismatch, got %v", resultBoth["diff_image"])
		}
	})

	// diff_image_content=true: 差分 PNG を MCP image コンテンツでも返す (Issue #219)
	t.Run("Strict_DiffImageContent", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":               "strict",
					"image_path_a":       pathA,
					"image_path_b":       pathC,
					"diff_image_content": true,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("Expected success, got error %v", res.Content[0].(mcp.TextContent).Text)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "mismatch" {
			t.Fatalf("Expected strict mismatch, got status=%v", result["status"])
		}
		assertDiffImageContent(t, res, result)
	})

	// max_diff_pixels: 差分ピクセル数が許容値以下なら success と判定する
	t.Run("StrictMode_MaxDiffPixels", func(t *testing.T) {
		baseArgs := map[string]any{
			"mode":         "strict",
			"image_path_a": pathA,
			"image_path_b": pathC, // 色の差があるため不一致
		}

		// まずデフォルト (max_diff_pixels=0) で差分ピクセル数を取得する
		req := mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: baseArgs}}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "mismatch" {
			t.Errorf("Expected mismatch with default max_diff_pixels=0, got status=%v", result["status"])
		}
		diffPixels := int(result["diff_pixels"].(float64))
		if diffPixels <= 0 {
			t.Fatalf("Expected positive diff_pixels, got %d", diffPixels)
		}

		// diff_pixels ちょうどを許容すると success (diffPixels > maxDiffPixels のときだけ mismatch)
		argsOK := map[string]any{
			"mode": "strict", "image_path_a": pathA, "image_path_b": pathC,
			"max_diff_pixels": float64(diffPixels),
		}
		resOK, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: argsOK}})
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultOK map[string]interface{}
		json.Unmarshal([]byte(resOK.Content[0].(mcp.TextContent).Text), &resultOK)
		if resultOK["status"] != "success" {
			t.Errorf("Expected success with max_diff_pixels=%d, got status=%v", diffPixels, resultOK["status"])
		}
		// 指定した max_diff_pixels が実効値としてそのまま応答に echo されることの検証
		if got := resultOK["max_diff_pixels"]; got != float64(diffPixels) {
			t.Errorf("Expected max_diff_pixels=%d, got %v", diffPixels, got)
		}

		// 許容数を 1 でも下回ると mismatch のまま
		argsNG := map[string]any{
			"mode": "strict", "image_path_a": pathA, "image_path_b": pathC,
			"max_diff_pixels": float64(diffPixels - 1),
		}
		resNG, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: argsNG}})
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultNG map[string]interface{}
		json.Unmarshal([]byte(resNG.Content[0].(mcp.TextContent).Text), &resultNG)
		if resultNG["status"] != "mismatch" {
			t.Errorf("Expected mismatch with max_diff_pixels=%d, got status=%v", diffPixels-1, resultNG["status"])
		}
		if got := resultNG["max_diff_pixels"]; got != float64(diffPixels-1) {
			t.Errorf("Expected max_diff_pixels=%d, got %v", diffPixels-1, got)
		}
	})

	t.Run("StrictMode_MaxDiffPixels_Negative", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":            "strict",
					"image_path_a":    pathA,
					"image_path_b":    pathC,
					"max_diff_pixels": -1.0,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Errorf("Expected error for negative max_diff_pixels, got content=%v", res.Content[0].(mcp.TextContent).Text)
		}
	})

	// min_match: 一致率(%)で合否判定する (strict モード)。
	// max_diff_pixels は total_pixels が分からないと逆算できないため、
	// 「一致率○%以上で合格」を割合で直接指定できるようにする。
	t.Run("StrictMode_MinMatch", func(t *testing.T) {
		baseArgs := map[string]any{
			"mode":         "strict",
			"image_path_a": pathE, // 左上100x100の黒矩形 (pathF との比較で一致率75%)
			"image_path_b": pathF,
		}

		// まず素の状態 (max_diff_pixels=0) で一致率と差分ピクセル数を取得する
		req := mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: baseArgs}}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "mismatch" {
			t.Errorf("Expected mismatch with default max_diff_pixels=0, got status=%v", result["status"])
		}
		matchRate, ok := result["match_rate_value"].(float64)
		if !ok {
			t.Fatalf("Expected numeric match_rate_value, got %v", result["match_rate_value"])
		}
		if matchRate <= 0.0 || matchRate >= 100.0 {
			t.Fatalf("Expected partial match rate between 0 and 100, got %v", matchRate)
		}
		diffPixels := int(result["diff_pixels"].(float64))
		// min_match 未指定時は判定に使っていないため、応答に echo されない
		if _, ok := result["min_match"]; ok {
			t.Errorf("Expected no min_match echo when unspecified, got %v", result["min_match"])
		}

		// min_match が一致率未満なら success (max_diff_pixels も併せて緩める)
		argsOK := map[string]any{
			"mode": "strict", "image_path_a": pathE, "image_path_b": pathF,
			"max_diff_pixels": float64(diffPixels),
			"min_match":       matchRate - 1.0,
		}
		resOK, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: argsOK}})
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultOK map[string]interface{}
		json.Unmarshal([]byte(resOK.Content[0].(mcp.TextContent).Text), &resultOK)
		if resultOK["status"] != "success" {
			t.Errorf("Expected success with min_match=%.2f, got status=%v", matchRate-1.0, resultOK["status"])
		}
		// 指定時は実効値が応答に echo される
		if v, ok := resultOK["min_match"].(float64); !ok || v != matchRate-1.0 {
			t.Errorf("Expected min_match echo=%.2f, got %v", matchRate-1.0, resultOK["min_match"])
		}

		// min_match が一致率ちょうどなら success (matchRate < min_match のときだけ mismatch)
		argsEqual := map[string]any{
			"mode": "strict", "image_path_a": pathE, "image_path_b": pathF,
			"max_diff_pixels": float64(diffPixels),
			"min_match":       matchRate,
		}
		resEqual, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: argsEqual}})
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultEqual map[string]interface{}
		json.Unmarshal([]byte(resEqual.Content[0].(mcp.TextContent).Text), &resultEqual)
		if resultEqual["status"] != "success" {
			t.Errorf("Expected success with min_match equal to match rate (%.2f), got status=%v", matchRate, resultEqual["status"])
		}

		// min_match が一致率を超えていれば max_diff_pixels を満たしていても mismatch
		argsNG := map[string]any{
			"mode": "strict", "image_path_a": pathE, "image_path_b": pathF,
			"max_diff_pixels": float64(diffPixels),
			"min_match":       matchRate + 1.0,
		}
		resNG, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: argsNG}})
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultNG map[string]interface{}
		json.Unmarshal([]byte(resNG.Content[0].(mcp.TextContent).Text), &resultNG)
		if resultNG["status"] != "mismatch" {
			t.Errorf("Expected mismatch with min_match=%.2f, got status=%v", matchRate+1.0, resultNG["status"])
		}
		if v, ok := resultNG["min_match"].(float64); !ok || v != matchRate+1.0 {
			t.Errorf("Expected min_match echo=%.2f, got %v", matchRate+1.0, resultNG["min_match"])
		}

		// min_match を満たしていても max_diff_pixels (デフォルト 0) を超過すれば mismatch
		argsOnly := map[string]any{
			"mode": "strict", "image_path_a": pathE, "image_path_b": pathF,
			"min_match": matchRate - 1.0,
		}
		resOnly, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: argsOnly}})
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultOnly map[string]interface{}
		json.Unmarshal([]byte(resOnly.Content[0].(mcp.TextContent).Text), &resultOnly)
		if resultOnly["status"] != "mismatch" {
			t.Errorf("Expected mismatch when max_diff_pixels is exceeded even if min_match is met, got status=%v", resultOnly["status"])
		}
	})

	t.Run("StrictMode_MinMatch_DisplayRounding", func(t *testing.T) {
		// 200x100=20,000px・差分 401px → 一致率 97.995% → 表示 98.00%、生値は 98 未満
		imgWhite := generateSolidImage(200, 100, color.White)
		imgDiff := generateSolidImage(200, 100, color.White)
		rgba, ok := imgDiff.(*image.RGBA)
		if !ok {
			t.Fatalf("expected *image.RGBA from generateSolidImage")
		}
		for i := 0; i < 401; i++ {
			rgba.Set(i%200, i/200, color.Black)
		}
		pathWhite := saveTempImage(t, tmpDir, "strict-round-white.png", imgWhite)
		pathDiff := saveTempImage(t, tmpDir, "strict-round-diff.png", imgDiff)

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":            "strict",
					"image_path_a":    pathWhite,
					"image_path_b":    pathDiff,
					"min_match":       98.0,
					"max_diff_pixels": 401.0,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["diff_pixels"] != float64(401) || result["total_pixels"] != float64(20000) {
			t.Fatalf("Expected 401/20000 diff pixels, got diff=%v total=%v", result["diff_pixels"], result["total_pixels"])
		}
		wantRaw := (20000.0 - 401.0) / 20000.0 * 100.0
		if got := result["match_rate_value"]; got != wantRaw {
			t.Errorf("Expected raw match_rate_value=%v, got %v", wantRaw, got)
		}
		if result["match_rate"] != "98.00%" {
			t.Errorf("Expected displayed match_rate=98.00%%, got %v", result["match_rate"])
		}
		if result["status"] != "success" {
			t.Errorf("Expected success when displayed match_rate equals min_match=98, got status=%v value=%v", result["status"], result["match_rate_value"])
		}
		if got := result["judged_match_rate"]; got != 98.0 {
			t.Errorf("Expected judged_match_rate=98 (rounded value used for the verdict), got %v", got)
		}
	})

	// min_match のみ指定し一致率は合格だが max_diff_pixels 既定 0 で mismatch のとき、
	// details に罠のヒントを載せる (Issue #289)。判定結果自体は変えない。
	t.Run("StrictMode_MinMatch_DefaultMaxDiffPixels_DetailsHint", func(t *testing.T) {
		const wantHint = "Match-rate condition passed, but max_diff_pixels defaults to 0 and only allows 0 differing pixels. Explicitly set max_diff_pixels to tolerate a small number of differences."

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "strict",
					"image_path_a": pathE,
					"image_path_b": pathF,
					"min_match":    50.0,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "mismatch" {
			t.Fatalf("Expected mismatch, got status=%v", result["status"])
		}
		matchRate, ok := result["match_rate_value"].(float64)
		if !ok || matchRate < 50.0 {
			t.Fatalf("Expected match_rate_value >= 50, got %v", result["match_rate_value"])
		}
		details, ok := result["details"].([]interface{})
		if !ok || len(details) < 2 {
			t.Fatalf("Expected details with hint line, got %v", result["details"])
		}
		if details[len(details)-1] != wantHint {
			t.Errorf("Expected details hint %q, got %v", wantHint, details[len(details)-1])
		}

		// max_diff_pixels を明示して success になるケースではヒントを付けない
		reqOK := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":            "strict",
					"image_path_a":    pathE,
					"image_path_b":    pathF,
					"min_match":       50.0,
					"max_diff_pixels": 100000.0,
				},
			},
		}
		resOK, err := compareDesignHandler(context.Background(), reqOK)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultOK map[string]interface{}
		json.Unmarshal([]byte(resOK.Content[0].(mcp.TextContent).Text), &resultOK)
		if resultOK["status"] != "success" {
			t.Fatalf("Expected success when max_diff_pixels is set, got status=%v", resultOK["status"])
		}
		detailsOK, _ := resultOK["details"].([]interface{})
		for _, d := range detailsOK {
			if d == wantHint {
				t.Errorf("Expected no details hint on success, got %v", detailsOK)
			}
		}

		// min_match 自体が不合格ならヒントは付けない (max_diff_pixels の罠ではない)
		reqRateFail := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "strict",
					"image_path_a": pathE,
					"image_path_b": pathF,
					"min_match":    100.0,
				},
			},
		}
		resRateFail, err := compareDesignHandler(context.Background(), reqRateFail)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultRateFail map[string]interface{}
		json.Unmarshal([]byte(resRateFail.Content[0].(mcp.TextContent).Text), &resultRateFail)
		if resultRateFail["status"] != "mismatch" {
			t.Fatalf("Expected mismatch when min_match is unmet, got status=%v", resultRateFail["status"])
		}
		rateVal, _ := resultRateFail["match_rate_value"].(float64)
		if comparator.RoundMatchRateDisplay(rateVal) >= 100.0 {
			t.Fatalf("precondition failed: expected match rate < 100, got %v", rateVal)
		}
		detailsRateFail, _ := resultRateFail["details"].([]interface{})
		for _, d := range detailsRateFail {
			if d == wantHint {
				t.Errorf("Expected no details hint when min_match itself fails, got %v", detailsRateFail)
			}
		}
	})

	// min_match のみ指定し max_diff_pixels を省略すると既定 0 が判定を支配する。
	// mismatch かつ一致率が min_match 以上のときだけ warnings を付ける (Issue #206 / #476)。
	// 差分 0 で合格した呼び出しには付けない。
	t.Run("StrictMode_MinMatch_DefaultMaxDiffPixels_Warning", func(t *testing.T) {
		const wantWarning = "max_diff_pixels defaults to 0; any differing pixel causes mismatch regardless of min_match (set max_diff_pixels to allow some differences)"

		reqWarn := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "strict",
					"image_path_a": pathE,
					"image_path_b": pathF,
					"min_match":    50.0,
				},
			},
		}
		resWarn, err := compareDesignHandler(context.Background(), reqWarn)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultWarn map[string]interface{}
		json.Unmarshal([]byte(resWarn.Content[0].(mcp.TextContent).Text), &resultWarn)
		if resultWarn["status"] != "mismatch" {
			t.Errorf("Expected mismatch to be unchanged, got status=%v", resultWarn["status"])
		}
		gotWarnings, ok := resultWarn["warnings"].([]interface{})
		if !ok || len(gotWarnings) != 1 || gotWarnings[0] != wantWarning {
			t.Errorf("Expected warnings=[%q], got %v", wantWarning, resultWarn["warnings"])
		}

		// 同一画像に min_match だけ指定して合格したときは warnings を付けない
		reqPass := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "strict",
					"image_path_a": pathA,
					"image_path_b": pathA,
					"min_match":    50.0,
				},
			},
		}
		resPass, err := compareDesignHandler(context.Background(), reqPass)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultPass map[string]interface{}
		json.Unmarshal([]byte(resPass.Content[0].(mcp.TextContent).Text), &resultPass)
		if resultPass["status"] != "success" {
			t.Fatalf("Expected success for identical images with min_match only, got status=%v", resultPass["status"])
		}
		if resultPass["diff_pixels"] != float64(0) {
			t.Fatalf("Expected diff_pixels=0 for identical images, got %v", resultPass["diff_pixels"])
		}
		if _, ok := resultPass["warnings"]; ok {
			t.Errorf("Expected no warnings on success with min_match only, got %v", resultPass["warnings"])
		}

		reqBoth := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":            "strict",
					"image_path_a":    pathE,
					"image_path_b":    pathF,
					"min_match":       50.0,
					"max_diff_pixels": 100000.0,
				},
			},
		}
		resBoth, err := compareDesignHandler(context.Background(), reqBoth)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultBoth map[string]interface{}
		json.Unmarshal([]byte(resBoth.Content[0].(mcp.TextContent).Text), &resultBoth)
		if _, ok := resultBoth["warnings"]; ok {
			t.Errorf("Expected no warnings when max_diff_pixels is set, got %v", resultBoth["warnings"])
		}

		reqNone := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "strict",
					"image_path_a": pathE,
					"image_path_b": pathF,
				},
			},
		}
		resNone, err := compareDesignHandler(context.Background(), reqNone)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultNone map[string]interface{}
		json.Unmarshal([]byte(resNone.Content[0].(mcp.TextContent).Text), &resultNone)
		if _, ok := resultNone["warnings"]; ok {
			t.Errorf("Expected no warnings when min_match is omitted, got %v", resultNone["warnings"])
		}
	})

	// min_match の範囲バリデーション: 0.0–100.0 外の値はエラーになる
	t.Run("StrictMode_MinMatch_OutOfRange", func(t *testing.T) {
		for _, val := range []float64{-1.0, 101.0} {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "strict",
						"image_path_a": pathE,
						"image_path_b": pathF,
						"min_match":    val,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Errorf("Expected error for strict min_match=%.1f, got content=%v", val, res.Content[0].(mcp.TextContent).Text)
			}
		}
	})

	// include_aa: デフォルト/false は AA 境界を差分カウントから除外し、
	// true のときだけ pixelmatch.IncludeAntiAlias で差分が増える (Issue #239)。
	t.Run("StrictMode_IncludeAA", func(t *testing.T) {
		const w, h = 12, 12
		black := color.RGBA{0, 0, 0, 255}
		white := color.RGBA{255, 255, 255, 255}
		grayDark := color.RGBA{64, 64, 64, 255}
		grayLight := color.RGBA{192, 192, 192, 255}

		imgA := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(imgA, imgA.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)
		draw.Draw(imgA, image.Rect(0, 0, 5, h), &image.Uniform{black}, image.Point{}, draw.Src)
		draw.Draw(imgA, image.Rect(5, 0, 6, h), &image.Uniform{grayDark}, image.Point{}, draw.Src)

		imgB := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(imgB, imgB.Bounds(), &image.Uniform{white}, image.Point{}, draw.Src)
		draw.Draw(imgB, image.Rect(0, 0, 5, h), &image.Uniform{black}, image.Point{}, draw.Src)
		draw.Draw(imgB, image.Rect(5, 0, 6, h), &image.Uniform{grayLight}, image.Point{}, draw.Src)

		pathAA := saveTempImage(t, tmpDir, "imageAA_a.png", imgA)
		pathAB := saveTempImage(t, tmpDir, "imageAA_b.png", imgB)

		call := func(args map[string]any) map[string]interface{} {
			t.Helper()
			req := mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: args}}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected error: %v", res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			return result
		}

		base := map[string]any{
			"mode":          "strict",
			"image_path_a":  pathAA,
			"image_path_b":  pathAB,
			"generate_diff": false,
		}
		omitted := call(base)
		withFalse := call(map[string]any{
			"mode": "strict", "image_path_a": pathAA, "image_path_b": pathAB,
			"generate_diff": false, "include_aa": false,
		})
		withTrue := call(map[string]any{
			"mode": "strict", "image_path_a": pathAA, "image_path_b": pathAB,
			"generate_diff": false, "include_aa": true,
		})

		omittedDiff := omitted["diff_pixels"].(float64)
		falseDiff := withFalse["diff_pixels"].(float64)
		trueDiff := withTrue["diff_pixels"].(float64)
		if omittedDiff != falseDiff {
			t.Errorf("unspecified include_aa should match include_aa=false: omitted=%v false=%v", omittedDiff, falseDiff)
		}
		if trueDiff <= omittedDiff {
			t.Errorf("include_aa=true should increase diff_pixels (omitted=%v, true=%v)", omittedDiff, trueDiff)
		}
		// 実効 include_aa を応答へ echo する (Issue #438)
		if got := omitted["include_aa"]; got != false {
			t.Errorf("Expected include_aa=false when omitted, got %v", got)
		}
		if got := withFalse["include_aa"]; got != false {
			t.Errorf("Expected include_aa=false when explicitly false, got %v", got)
		}
		if got := withTrue["include_aa"]; got != true {
			t.Errorf("Expected include_aa=true when explicitly true, got %v", got)
		}
	})

	// サイズの異なる画像ペアは白埋めで吸収せず、エラーとして明示的に報告する
	// (白埋め領域が一致として数えられ一致率が水増しされるのを防ぐ)。
	// エラーメッセージには対処ヒント (同一ビューポート・DPR で撮り直す /
	// perceptual モードへの代替) が含まれることも検証する (Issue #143)
	t.Run("StrictMode_SizeMismatch_Error", func(t *testing.T) {
		imgSmall := generateSolidImage(100, 100, color.White)
		pathSmall := saveTempImage(t, tmpDir, "imageSmall.png", imgSmall)

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "strict",
					"image_path_a": pathA,     // 200x200
					"image_path_b": pathSmall, // 100x100
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Errorf("Expected error for strict mode with different image sizes, got content=%v", res.Content[0].(mcp.TextContent).Text)
		}
		msg := res.Content[0].(mcp.TextContent).Text
		if !strings.Contains(msg, "size mismatch") {
			t.Errorf("Expected size mismatch error message, got %v", msg)
		}
		// 対処ヒント: 同一ビューポートサイズ・DPR での撮り直しと、
		// サイズ違い画像に対する perceptual モードへの案内が含まれること (Issue #143)
		if !strings.Contains(msg, "same viewport size and device pixel ratio") {
			t.Errorf("Expected same viewport/DPR hint in size mismatch message, got %v", msg)
		}
		if !strings.Contains(msg, "perceptual mode") {
			t.Errorf("Expected perceptual mode hint in size mismatch message, got %v", msg)
		}
		// 意図的なサイズ違い (DPR 差など) への誘導には、perceptual モードが両画像を
		// 16x16 に縮小してマクロレイアウトを比較する旨の説明が含まれること (Issue #155)
		if !strings.Contains(msg, "downscaling both to 16x16") {
			t.Errorf("Expected 16x16 downscaling explanation in size mismatch message, got %v", msg)
		}
	})

	// =================================================================
	// 5. match_rate_value (数値フィールド) のテスト
	// =================================================================
	// 各モードの応答に、表示用 match_rate (文字列) に加えて 0〜100 の実数
	// match_rate_value が含まれ、pass_rate 等の閾値と直接大小比較できることを確認する。
	t.Run("MatchRateValue_Numeric", func(t *testing.T) {
		// layout_tree: nav の位置がズレている (一致率 66.67%)
		figmaLayout := `[
			{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"id": "2", "name": "logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "1"},
			{"id": "3", "name": "nav", "x": 600, "y": 10, "w": 380, "h": 80, "parent": "1"}
		]`
		webLayoutNavShifted := `[
			{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
			{"selector": ".logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "#header"},
			{"selector": ".nav", "x": 200, "y": 10, "w": 380, "h": 80, "parent": "#header"}
		]`

		// pass_rate=50 なら一致率 (66.67%) 以上なので success
		reqTreePass := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutNavShifted,
					"threshold":    0.15,
					"pass_rate":    50.0,
				},
			},
		}
		resTreePass, err := compareDesignHandler(context.Background(), reqTreePass)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultTreePass map[string]interface{}
		json.Unmarshal([]byte(resTreePass.Content[0].(mcp.TextContent).Text), &resultTreePass)
		if resultTreePass["status"] != "success" {
			t.Errorf("Expected layout_tree success with pass_rate=50, got status=%v", resultTreePass["status"])
		}
		treePassValue, ok := resultTreePass["match_rate_value"].(float64)
		if !ok {
			t.Fatalf("Expected numeric match_rate_value for layout_tree, got %T: %v", resultTreePass["match_rate_value"], resultTreePass["match_rate_value"])
		}
		if treePassValue < 0.0 || treePassValue > 100.0 {
			t.Errorf("Expected match_rate_value within 0.0-100.0, got %v", treePassValue)
		}
		// pass_rate (50.0) と直接大小比較でき、status と整合する
		if treePassValue < 50.0 {
			t.Errorf("Expected match_rate_value >= pass_rate=50.0 on success, got %v", treePassValue)
		}
		if _, ok := resultTreePass["match_rate"].(string); !ok {
			t.Errorf("Expected display match_rate to remain a string, got %T", resultTreePass["match_rate"])
		}

		// pass_rate=70 なら一致率 (66.67%) 未満なので mismatch
		reqTreeFail := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayoutNavShifted,
					"threshold":    0.15,
					"pass_rate":    70.0,
				},
			},
		}
		resTreeFail, err := compareDesignHandler(context.Background(), reqTreeFail)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultTreeFail map[string]interface{}
		json.Unmarshal([]byte(resTreeFail.Content[0].(mcp.TextContent).Text), &resultTreeFail)
		if resultTreeFail["status"] != "mismatch" {
			t.Errorf("Expected layout_tree mismatch with pass_rate=70, got status=%v", resultTreeFail["status"])
		}
		treeFailValue, ok := resultTreeFail["match_rate_value"].(float64)
		if !ok {
			t.Fatalf("Expected numeric match_rate_value for layout_tree, got %T: %v", resultTreeFail["match_rate_value"], resultTreeFail["match_rate_value"])
		}
		// pass_rate (70.0) と直接大小比較でき、status と整合する
		if treeFailValue >= 70.0 {
			t.Errorf("Expected match_rate_value < pass_rate=70.0 on mismatch, got %v", treeFailValue)
		}

		// perceptual: 微小な輝度差なら default min_match (98.0) 以上で success
		reqPerceptualPass := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathC,
				},
			},
		}
		resPerceptualPass, err := compareDesignHandler(context.Background(), reqPerceptualPass)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultPerceptualPass map[string]interface{}
		json.Unmarshal([]byte(resPerceptualPass.Content[0].(mcp.TextContent).Text), &resultPerceptualPass)
		if resultPerceptualPass["status"] != "success" {
			t.Errorf("Expected perceptual success with default min_match, got status=%v", resultPerceptualPass["status"])
		}
		perceptualPassValue, ok := resultPerceptualPass["match_rate_value"].(float64)
		if !ok {
			t.Fatalf("Expected numeric match_rate_value for perceptual, got %T: %v", resultPerceptualPass["match_rate_value"], resultPerceptualPass["match_rate_value"])
		}
		// min_match (デフォルト 98.0) と直接大小比較でき、status と整合する
		if perceptualPassValue < 98.0 {
			t.Errorf("Expected match_rate_value >= 98.0 (default min_match) on success, got %v", perceptualPassValue)
		}
		if _, ok := resultPerceptualPass["match_rate"].(string); !ok {
			t.Errorf("Expected display match_rate to remain a string, got %T", resultPerceptualPass["match_rate"])
		}

		// perceptual: 配置が異なる (左右 vs 上下) ため mismatch
		reqPerceptualFail := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathD, // 配置が異なる (左右 vs 上下)
				},
			},
		}
		resPerceptualFail, err := compareDesignHandler(context.Background(), reqPerceptualFail)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultPerceptualFail map[string]interface{}
		json.Unmarshal([]byte(resPerceptualFail.Content[0].(mcp.TextContent).Text), &resultPerceptualFail)
		if resultPerceptualFail["status"] != "mismatch" {
			t.Errorf("Expected perceptual mismatch, got status=%v", resultPerceptualFail["status"])
		}
		perceptualFailValue, ok := resultPerceptualFail["match_rate_value"].(float64)
		if !ok {
			t.Fatalf("Expected numeric match_rate_value for perceptual, got %T: %v", resultPerceptualFail["match_rate_value"], resultPerceptualFail["match_rate_value"])
		}
		// min_match (デフォルト 98.0) と直接大小比較でき、status と整合する
		if perceptualFailValue >= 98.0 {
			t.Errorf("Expected match_rate_value < 98.0 (default min_match) on mismatch, got %v", perceptualFailValue)
		}
		if _, ok := resultPerceptualFail["match_rate"].(string); !ok {
			t.Errorf("Expected display match_rate to remain a string, got %T", resultPerceptualFail["match_rate"])
		}

		// strict: 全画素に色差があるため diff_pixels > 0、一致率は 100% 未満
		reqStrict := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "strict",
					"image_path_a": pathA,
					"image_path_b": pathC, // 色の差があるため不一致
				},
			},
		}
		resStrict, err := compareDesignHandler(context.Background(), reqStrict)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultStrict map[string]interface{}
		json.Unmarshal([]byte(resStrict.Content[0].(mcp.TextContent).Text), &resultStrict)
		if resultStrict["status"] != "mismatch" {
			t.Errorf("Expected strict mismatch, got status=%v", resultStrict["status"])
		}
		strictValue, ok := resultStrict["match_rate_value"].(float64)
		if !ok {
			t.Fatalf("Expected numeric match_rate_value for strict, got %T: %v", resultStrict["match_rate_value"], resultStrict["match_rate_value"])
		}
		totalPixels, ok := resultStrict["total_pixels"].(float64)
		if !ok {
			t.Fatalf("Expected numeric total_pixels, got %T", resultStrict["total_pixels"])
		}
		diffPixels, ok := resultStrict["diff_pixels"].(float64)
		if !ok {
			t.Fatalf("Expected numeric diff_pixels, got %T", resultStrict["diff_pixels"])
		}
		if diffPixels <= 0 {
			t.Fatalf("Expected positive diff_pixels, got %v", diffPixels)
		}
		// total_pixels / diff_pixels から算出される実数値と一致すること (文字列をパースしていない)
		expectedStrict := (totalPixels - diffPixels) / totalPixels * 100.0
		if strictValue != expectedStrict {
			t.Errorf("Expected match_rate_value=%v from total/diff pixels, got %v", expectedStrict, strictValue)
		}
		if strictValue >= 100.0 {
			t.Errorf("Expected match_rate_value < 100.0 when diff_pixels > 0, got %v", strictValue)
		}
		if _, ok := resultStrict["match_rate"].(string); !ok {
			t.Errorf("Expected display match_rate to remain a string, got %T", resultStrict["match_rate"])
		}
		if resultStrict["image_size"] != "200x200" {
			t.Errorf("Expected image_size=200x200, got %v", resultStrict["image_size"])
		}
	})

	// ignore_region: 既知の差分領域をマスクして比較する
	t.Run("Strict_IgnoreRegion", func(t *testing.T) {
		// 指定なし: 左上100x100=10000pxの差分で mismatch
		reqNoRegion := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "strict",
					"image_path_a": pathE,
					"image_path_b": pathF,
				},
			},
		}
		resNoRegion, err := compareDesignHandler(context.Background(), reqNoRegion)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultNoRegion map[string]interface{}
		json.Unmarshal([]byte(resNoRegion.Content[0].(mcp.TextContent).Text), &resultNoRegion)
		if resultNoRegion["status"] != "mismatch" {
			t.Errorf("Expected mismatch without ignore_region, got status=%v", resultNoRegion["status"])
		}
		if got := resultNoRegion["diff_pixels"]; got == float64(0) {
			t.Errorf("Expected positive diff_pixels without ignore_region, got %v", got)
		}
		if got := resultNoRegion["ignored_regions"]; got != float64(0) {
			t.Errorf("Expected ignored_regions=0 when ignore_region is omitted, got %v", got)
		}

		// 指定あり: 差分領域をマスクすると diff_pixels=0 で success
		reqRegion := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "strict",
					"image_path_a":  pathE,
					"image_path_b":  pathF,
					"ignore_region": "0,0,100,100",
				},
			},
		}
		resRegion, err := compareDesignHandler(context.Background(), reqRegion)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultRegion map[string]interface{}
		json.Unmarshal([]byte(resRegion.Content[0].(mcp.TextContent).Text), &resultRegion)
		if resultRegion["status"] != "success" || resultRegion["match_rate"] != "100.00%" {
			t.Errorf("Expected success and 100%% match with ignore_region, got status=%v, rate=%v", resultRegion["status"], resultRegion["match_rate"])
		}
		if got := resultRegion["diff_pixels"]; got != float64(0) {
			t.Errorf("Expected diff_pixels=0 with ignore_region, got %v", got)
		}
		if got := resultRegion["ignored_regions"]; got != float64(1) {
			t.Errorf("Expected ignored_regions=1 with one ignore_region, got %v", got)
		}
		// 範囲内の ignore_region では警告フィールド (out_of_bounds_regions) は出ない
		if _, ok := resultRegion["out_of_bounds_regions"]; ok {
			t.Errorf("Expected no out_of_bounds_regions for in-bounds ignore_region, got %v", resultRegion["out_of_bounds_regions"])
		}
		if _, ok := resultRegion["partially_out_of_bounds_regions"]; ok {
			t.Errorf("Expected no partially_out_of_bounds_regions for in-bounds ignore_region, got %v", resultRegion["partially_out_of_bounds_regions"])
		}

		// 画像範囲外の ignore_region は何もマスクされず差分が残るため、座標ミスが
		// 分かるよう out_of_bounds_regions として応答で警告される (Issue #128)
		reqOutOfBounds := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "strict",
					"image_path_a":  pathE,
					"image_path_b":  pathF,
					"ignore_region": "500,500,100,100",
				},
			},
		}
		resOutOfBounds, err := compareDesignHandler(context.Background(), reqOutOfBounds)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultOutOfBounds map[string]interface{}
		json.Unmarshal([]byte(resOutOfBounds.Content[0].(mcp.TextContent).Text), &resultOutOfBounds)
		if resultOutOfBounds["status"] != "mismatch" {
			t.Errorf("Expected mismatch with out-of-bounds ignore_region (nothing masked), got status=%v", resultOutOfBounds["status"])
		}
		if got := resultOutOfBounds["diff_pixels"]; got == float64(0) {
			t.Errorf("Expected positive diff_pixels with out-of-bounds ignore_region (nothing masked), got %v", got)
		}
		gotRegions, ok := resultOutOfBounds["out_of_bounds_regions"].([]interface{})
		if !ok || len(gotRegions) != 1 || gotRegions[0] != "500,500,100,100" {
			t.Errorf("Expected out_of_bounds_regions=[500,500,100,100], got %v", resultOutOfBounds["out_of_bounds_regions"])
		}
		if got := resultOutOfBounds["ignored_regions"]; got != float64(1) {
			t.Errorf("Expected ignored_regions=1 for out-of-bounds region, got %v", got)
		}

		// 一部だけ画像外へはみ出す ignore_region はクリップされて意図より狭くマスク
		// されるため、partially_out_of_bounds_regions として応答で通知される (Issue #1059)
		reqPartial := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "strict",
					"image_path_a":  pathE,
					"image_path_b":  pathF,
					"ignore_region": "150,150,100,100",
				},
			},
		}
		resPartial, err := compareDesignHandler(context.Background(), reqPartial)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultPartial map[string]interface{}
		json.Unmarshal([]byte(resPartial.Content[0].(mcp.TextContent).Text), &resultPartial)
		gotPartial, ok := resultPartial["partially_out_of_bounds_regions"].([]interface{})
		if !ok || len(gotPartial) != 1 || gotPartial[0] != "150,150,100,100" {
			t.Errorf("Expected partially_out_of_bounds_regions=[150,150,100,100], got %v", resultPartial["partially_out_of_bounds_regions"])
		}
		if _, ok := resultPartial["out_of_bounds_regions"]; ok {
			t.Errorf("Expected no out_of_bounds_regions for partially clipped ignore_region, got %v", resultPartial["out_of_bounds_regions"])
		}
	})

	// 不正な ignore_region 指定はエラーになる
	t.Run("IgnoreRegion_InvalidFormat", func(t *testing.T) {
		for _, region := range []string{
			"10,20,100",
			"a,b,c,d",
			"-1,0,10,10",
			"0,0,0,10",
			"10,20,100,50;bad",
			// x+w が int64 を超えると全面マスクの誤 pass になるため拒否する (Issue #203)
			"4611686018427387904,0,4611686018427387904,10",
			"2147483648,0,1,1",
		} {
			for _, mode := range []string{"perceptual", "strict"} {
				req := mcp.CallToolRequest{
					Params: mcp.CallToolParams{
						Arguments: map[string]any{
							"mode":          mode,
							"image_path_a":  pathE,
							"image_path_b":  pathF,
							"ignore_region": region,
						},
					},
				}
				res, err := compareDesignHandler(context.Background(), req)
				if err != nil {
					t.Fatalf("handler failed: %v", err)
				}
				if !res.IsError {
					t.Errorf("Expected error for ignore_region=%q in %s mode, got content=%v", region, mode, res.Content[0].(mcp.TextContent).Text)
				}
			}
		}
	})

	// 0次元画像は NaN や空応答にならず明示的なエラーになる
	t.Run("ZeroSizeImage_Error", func(t *testing.T) {
		var buf bytes.Buffer
		if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 0, 0))); err != nil {
			t.Skipf("cannot encode a 0x0 PNG on this Go version: %v", err)
		}
		pathZero := filepath.Join(tmpDir, "imageZero.png")
		if err := os.WriteFile(pathZero, buf.Bytes(), 0o644); err != nil {
			t.Fatalf("failed to write zero-size image: %v", err)
		}
		for _, mode := range []string{"perceptual", "strict"} {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         mode,
						"image_path_a": pathZero,
						"image_path_b": pathZero,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Errorf("Expected error for zero-size image in %s mode, got content=%v", mode, res.Content[0].(mcp.TextContent).Text)
			}
		}
	})

	// =================================================================
	// 6. モード非対応パラメータの検証テスト (Issue #116)
	// =================================================================
	// 各モードで効果を持たないパラメータ (従来は無警告で無視されていた) を
	// 指定した場合に明示的なエラーになることを表駆動で検証する。
	t.Run("ModeUnsupportedParams_Error", func(t *testing.T) {
		figmaLayout := `[{"id":"1","name":"a","x":0,"y":0,"w":100,"h":100}]`
		webLayout := `[{"selector":".a","x":0,"y":0,"w":100,"h":100}]`

		// 各モードで比較を実行できる最小限の有効引数
		validArgs := func(mode string) map[string]any {
			args := map[string]any{"mode": mode}
			switch mode {
			case "layout_tree":
				args["figma_layout"] = figmaLayout
				args["web_layout"] = webLayout
			case "layout_integrity":
				args["web_layout"] = `[{"selector":"#page","x":0,"y":0,"w":100,"h":50}]`
			default: // perceptual / strict
				args["image_path_a"] = pathA
				args["image_path_b"] = pathC
			}
			return args
		}

		// mode × param の組合せ。wantErr=true はモード非対応のため IsError、
		// false は対応パラメータなので比較が実行されてエラーにならない。
		// hint は min_match ↔ pass_rate と ignore_nodes → ignore_region の
		// 混同に付与する (Issue #171 / #323)。
		cases := []struct {
			mode    string
			param   string
			value   any
			wantErr bool
			hint    string
		}{
			// layout_tree: 画像入力・画像系モード専用パラメータは非対応
			{"layout_tree", "image_path_a", pathA, true, ""},
			{"layout_tree", "image_path_b", pathC, true, ""},
			{"layout_tree", "image_a_base64", "not-base64", true, ""},
			{"layout_tree", "image_b_base64", "not-base64", true, ""},
			{"layout_tree", "max_diff_pixels", 10.0, true, ""},
			{"layout_tree", "include_aa", true, true, ""},
			{"layout_tree", "generate_diff", false, true, ""},
			{"layout_tree", "diff_on_mismatch", true, true, ""},
			{"layout_tree", "diff_image_content", true, true, ""},
			{"layout_tree", "min_match", 90.0, true, " (use 'pass_rate' instead)"},
			// layout_tree: 対応パラメータはエラーにならない
			{"layout_tree", "ignore_nodes", "a", false, ""},
			{"layout_tree", "ignore_region", "0,0,10,10", false, ""},
			{"layout_tree", "count_extra_web", true, false, ""},
			{"layout_tree", "max_details", 2.0, false, ""},
			{"layout_tree", "max_diff_cells", 2.0, true, ""},
			{"layout_tree", "pass_rate", 90.0, false, ""},
			{"layout_tree", "threshold", 0.15, false, ""},
			// perceptual: レイアウト入力・layout_tree 専用パラメータは非対応
			{"perceptual", "figma_layout", figmaLayout, true, ""},
			{"perceptual", "figma_layout_path", "/tmp/nonexistent.json", true, ""},
			{"perceptual", "web_layout", webLayout, true, ""},
			{"perceptual", "web_layout_path", "/tmp/nonexistent.json", true, ""},
			{"perceptual", "ignore_nodes", "nav", true, " (use 'ignore_region' instead)"},
			{"perceptual", "count_extra_web", true, true, ""},
			{"perceptual", "max_details", 2.0, true, ""},
			{"perceptual", "pass_rate", 90.0, true, " (use 'min_match' instead)"},
			{"perceptual", "max_diff_pixels", 10.0, true, ""},
			{"perceptual", "include_aa", true, true, ""},
			// perceptual: 対応パラメータはエラーにならない
			{"perceptual", "min_match", 98.0, false, ""},
			{"perceptual", "threshold", 98.0, false, ""},
			{"perceptual", "ignore_region", "0,0,10,10", false, ""},
			{"perceptual", "generate_diff", false, false, ""},
			{"perceptual", "diff_on_mismatch", true, false, ""},
			{"perceptual", "diff_image_content", true, false, ""},
			{"perceptual", "max_diff_cells", 2.0, false, ""},
			// strict: レイアウト入力・layout_tree 専用パラメータは非対応
			{"strict", "figma_layout", figmaLayout, true, ""},
			{"strict", "figma_layout_path", "/tmp/nonexistent.json", true, ""},
			{"strict", "web_layout", webLayout, true, ""},
			{"strict", "web_layout_path", "/tmp/nonexistent.json", true, ""},
			{"strict", "ignore_nodes", "nav", true, " (use 'ignore_region' instead)"},
			{"strict", "count_extra_web", true, true, ""},
			{"strict", "max_details", 2.0, true, ""},
			{"strict", "max_diff_cells", 2.0, true, ""},
			{"strict", "pass_rate", 90.0, true, " (use 'min_match' instead)"},
			// strict: 対応パラメータはエラーにならない
			{"strict", "max_diff_pixels", 100000.0, false, ""},
			{"strict", "include_aa", true, false, ""},
			{"strict", "min_match", 10.0, false, ""},
			{"strict", "threshold", 0.1, false, ""},
			{"strict", "ignore_region", "0,0,10,10", false, ""},
			{"strict", "generate_diff", false, false, ""},
			{"strict", "diff_on_mismatch", true, false, ""},
			{"strict", "diff_image_content", true, false, ""},
			// layout_integrity: Figma/画像/閾値系は非対応。viewport と web 除外は対応。
			// min_match / pass_rate の代替はいずれも layout_integrity 非対応なので
			// "(use '…' instead)" は付けない (Issue #523)。
			{"layout_integrity", "figma_layout", figmaLayout, true, ""},
			{"layout_integrity", "image_path_a", pathA, true, ""},
			{"layout_integrity", "min_match", 90.0, true, ""},
			{"layout_integrity", "pass_rate", 90.0, true, ""},
			{"layout_integrity", "threshold", 0.15, true, ""},
			{"layout_integrity", "max_diff_pixels", 10.0, true, ""},
			{"layout_integrity", "include_aa", true, true, ""},
			{"layout_integrity", "generate_diff", false, true, ""},
			{"layout_integrity", "diff_image_content", true, true, ""},
			{"layout_integrity", "count_extra_web", true, true, ""},
			{"layout_integrity", "check_overlap", true, false, ""},
			{"layout_tree", "check_overlap", true, true, ""},
			{"layout_integrity", "max_details", 2.0, false, ""},
			{"layout_integrity", "max_diff_cells", 2.0, true, ""},
			{"layout_integrity", "ignore_nodes", "#page", false, ""},
			{"layout_integrity", "ignore_region", "0,0,10,10", false, ""},
			{"layout_integrity", "viewport_width", 768.0, false, ""},
			{"layout_integrity", "viewport_height", 1024.0, false, ""},
			{"layout_integrity", "viewport_preset", "ipad_landscape", false, ""},
			{"layout_tree", "viewport_width", 768.0, true, ""},
			{"perceptual", "viewport_width", 768.0, true, ""},
			{"strict", "viewport_width", 768.0, true, ""},
		}

		for _, c := range cases {
			t.Run(fmt.Sprintf("%s_with_%s", c.mode, c.param), func(t *testing.T) {
				args := validArgs(c.mode)
				args[c.param] = c.value
				req := mcp.CallToolRequest{
					Params: mcp.CallToolParams{Arguments: args},
				}
				res, err := compareDesignHandler(context.Background(), req)
				if err != nil {
					t.Fatalf("handler failed: %v", err)
				}
				if c.wantErr {
					if !res.IsError {
						t.Fatalf("Expected error for unsupported parameter %q in mode %q, got content=%v", c.param, c.mode, res.Content[0].(mcp.TextContent).Text)
					}
					got := res.Content[0].(mcp.TextContent).Text
					wantMsg := fmt.Sprintf("parameter '%s' is not supported in mode '%s'%s", c.param, c.mode, c.hint)
					if !strings.Contains(got, wantMsg) {
						t.Errorf("Expected error message containing %q, got %q", wantMsg, got)
					}
					if c.hint == "" && strings.Contains(got, "instead") {
						t.Errorf("Expected no alternative hint for parameter %q in mode %q, got %q", c.param, c.mode, got)
					}
					// layout_integrity は一致率合格ラインを使わないため、min_match /
					// pass_rate 誤指定時は issue_count 判定である旨を案内する (Issue #523)。
					if c.mode == "layout_integrity" && (c.param == "min_match" || c.param == "pass_rate") {
						wantExplain := "layout_integrity judges by issue_count rather than match_rate, so a pass-threshold parameter is not needed"
						if !strings.Contains(got, wantExplain) {
							t.Errorf("Expected layout_integrity pass-threshold explanation %q, got %q", wantExplain, got)
						}
					}
				} else if res.IsError {
					t.Fatalf("Expected no error for supported parameter %q in mode %q, got content=%v", c.param, c.mode, res.Content[0].(mcp.TextContent).Text)
				}
			})
		}
	})

	// 省略可能パラメータが JSON null の場合は「未指定」として扱い、
	// モード非対応パラメータとしても型エラーとしても拒否しない (Issue #1699)。
	t.Run("NullParamsTreatedAsUnspecified", func(t *testing.T) {
		perceptualReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":           "perceptual",
					"image_path_a":   nil,
					"image_a_base64": encodePNGBase64(t, imgA),
					"image_path_b":   pathC,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), perceptualReq)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("Expected no error for null parameters in perceptual mode, got content=%v", res.Content[0].(mcp.TextContent).Text)
		}
		var perceptualResult map[string]interface{}
		if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &perceptualResult); err != nil {
			t.Fatalf("failed to unmarshal perceptual response: %v", err)
		}
		if perceptualResult["status"] == nil {
			t.Errorf("Expected status in perceptual response, got %v", perceptualResult)
		}

		layoutReq := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": `[{"id":"1","name":"a","x":0,"y":0,"w":100,"h":100}]`,
					"web_layout":   `[{"selector":".a","x":0,"y":0,"w":100,"h":100}]`,
					"min_match":    nil,
					"image_path_a": nil,
				},
			},
		}
		res, err = compareDesignHandler(context.Background(), layoutReq)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("Expected no error for null parameters in layout_tree mode, got content=%v", res.Content[0].(mcp.TextContent).Text)
		}
		var layoutResult map[string]interface{}
		if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &layoutResult); err != nil {
			t.Fatalf("failed to unmarshal layout_tree response: %v", err)
		}
		if layoutResult["status"] == nil {
			t.Errorf("Expected status in layout_tree response, got %v", layoutResult)
		}
	})

	// タイポ等の未知キーはサイレント無視せず IsError にする (Issue #194)。
	t.Run("UnknownParam_Error", func(t *testing.T) {
		figmaLayout := `[{"id":"1","name":"a","x":0,"y":0,"w":100,"h":100}]`
		webLayout := `[{"selector":".a","x":0,"y":0,"w":100,"h":100}]`
		cases := []struct {
			mode  string
			param string
			value any
		}{
			{"layout_tree", "passRate", 100.0},
			{"perceptual", "minmatch", 90.0},
			{"strict", "ignor_nodes", "nav"},
		}
		for _, c := range cases {
			t.Run(fmt.Sprintf("%s_with_%s", c.mode, c.param), func(t *testing.T) {
				args := map[string]any{"mode": c.mode}
				switch c.mode {
				case "layout_tree":
					args["figma_layout"] = figmaLayout
					args["web_layout"] = webLayout
				default:
					args["image_path_a"] = pathA
					args["image_path_b"] = pathC
				}
				args[c.param] = c.value
				req := mcp.CallToolRequest{
					Params: mcp.CallToolParams{Arguments: args},
				}
				res, err := compareDesignHandler(context.Background(), req)
				if err != nil {
					t.Fatalf("handler failed: %v", err)
				}
				if !res.IsError {
					t.Fatalf("Expected error for unknown parameter %q, got content=%v", c.param, res.Content[0].(mcp.TextContent).Text)
				}
				got := res.Content[0].(mcp.TextContent).Text
				want := fmt.Sprintf("parameter '%s' is not recognized; valid parameters are: %s", c.param, recognizedParamNames())
				if !strings.Contains(got, want) {
					t.Errorf("Expected error containing %q, got %q", want, got)
				}
				// 一覧は recognizedParamNames() から組み立てるため、必須の mode が
				// 抜けていても一致する。mode が実際に列挙されることを直接確認する。
				const prefix = "valid parameters are: "
				list := ""
				if idx := strings.Index(got, prefix); idx >= 0 {
					list = got[idx+len(prefix):]
				}
				foundMode := false
				for _, name := range strings.Split(list, ", ") {
					if name == "mode" {
						foundMode = true
					}
				}
				if !foundMode {
					t.Errorf("Expected valid parameters list to include \"mode\", got %q", list)
				}
			})
		}
	})

	// 複数の非対応パラメータを同時指定した場合も、アルファベット順で
	// 決定論的なエラーメッセージを返す (map の反復順に依存しない)。
	t.Run("MultipleUnsupportedParams_Deterministic", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathC,
					"pass_rate":    90.0,
					"ignore_nodes": "nav", // "ignore_nodes" < "pass_rate" (辞書順)
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Fatalf("Expected error for multiple unsupported params, got content=%v", res.Content[0].(mcp.TextContent).Text)
		}
		if got := res.Content[0].(mcp.TextContent).Text; !strings.Contains(got, "parameter 'ignore_nodes' is not supported in mode 'perceptual'") {
			t.Errorf("Expected deterministic error for 'ignore_nodes' (alphabetically first), got %q", got)
		}
	})

	// 非対応パラメータのエラーには、そのキーが有効なモードを固定順で列挙する
	// (未知モード時と同様、README を見ずに1回のリトライで自己修復できる)
	t.Run("UnsupportedParam_ListsSupportedModes", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "perceptual",
					"image_path_a": pathA,
					"image_path_b": pathC,
					"pass_rate":    90.0,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Fatalf("Expected error for unsupported pass_rate in perceptual, got content=%v", res.Content[0].(mcp.TextContent).Text)
		}
		got := res.Content[0].(mcp.TextContent).Text
		if !strings.Contains(got, "supported in: layout_tree") {
			t.Errorf("Expected error to list supported modes for pass_rate, got %q", got)
		}
	})

	// 未知のモードはパラメータ検証より優先して "Unknown comparison mode" になる
	t.Run("UnknownMode_ParamsNotValidated", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "bogus",
					"ignore_nodes": "nav",
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Fatalf("Expected error for unknown mode, got content=%v", res.Content[0].(mcp.TextContent).Text)
		}
		if got := res.Content[0].(mcp.TextContent).Text; !strings.Contains(got, "Unknown comparison mode") {
			t.Errorf("Expected unknown mode error, got %q", got)
		}
	})

	// 未知モードのエラーには有効モード名が列挙されている (タイポ時にREADME等を
	// 見ずに1回のリトライで自己修復できる)
	t.Run("UnknownMode_ListsValidModes", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode": "typo",
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Fatalf("Expected error for unknown mode, got content=%v", res.Content[0].(mcp.TextContent).Text)
		}
		got := res.Content[0].(mcp.TextContent).Text
		for _, valid := range []string{"layout_tree", "perceptual", "strict", "layout_integrity"} {
			if !strings.Contains(got, valid) {
				t.Errorf("Expected unknown mode error to list valid mode %q, got %q", valid, got)
			}
		}
	})

	// mode 未指定時は RequireString の実エラーを潰さず伝える (Issue #249)
	t.Run("MissingMode_IncludesUnderlyingError", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Fatalf("Expected error for missing mode, got content=%v", res.Content[0].(mcp.TextContent).Text)
		}
		got := res.Content[0].(mcp.TextContent).Text
		if !strings.Contains(got, "invalid mode parameter") {
			t.Errorf("Expected missing mode error to prefix invalid mode parameter, got %q", got)
		}
		if !strings.Contains(got, "required") && !strings.Contains(got, "not found") {
			t.Errorf("Expected missing mode error to include RequireString required/not found detail, got %q", got)
		}
	})

	// mode が非文字列のときは required と誤認させず、型違いの実エラーを返す (Issue #249)
	t.Run("NonStringMode_IncludesNotAString", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode": 123,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Fatalf("Expected error for non-string mode, got content=%v", res.Content[0].(mcp.TextContent).Text)
		}
		got := res.Content[0].(mcp.TextContent).Text
		if strings.Contains(got, "mode parameter is required") {
			t.Errorf("non-string mode must not be reported as required, got %q", got)
		}
		if !strings.Contains(got, "invalid mode parameter") {
			t.Errorf("Expected non-string mode error to prefix invalid mode parameter, got %q", got)
		}
		if !strings.Contains(got, "not a string") {
			t.Errorf("Expected non-string mode error to include not a string, got %q", got)
		}
	})

	// 画像デコード失敗時は対応フォーマットを列挙し、WebP/AVIF 等からの
	// 再書き出しを1回のリトライで選べるようにする (Issue #179)
	t.Run("ImageDecodeError_ListsSupportedFormats", func(t *testing.T) {
		txtPath := filepath.Join(tmpDir, "not-an-image.txt")
		if err := os.WriteFile(txtPath, []byte("this is not an image"), 0o644); err != nil {
			t.Fatalf("failed to write text fixture: %v", err)
		}
		// strict と perceptual の両モードで共有される対応フォーマットヒント (Issue #122)。
		const formatsHint = "(supported: PNG, JPEG, GIF, WebP; SVG and animated WebP are not supported)"

		t.Run("perceptual_txt", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "perceptual",
						"image_path_a": txtPath,
						"image_path_b": pathA,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Fatalf("Expected decode error for text image A, got content=%v", res.Content[0].(mcp.TextContent).Text)
			}
			got := res.Content[0].(mcp.TextContent).Text
			if !strings.Contains(got, "failed to decode image A") {
				t.Errorf("Expected image A decode error, got %q", got)
			}
			if !strings.Contains(got, formatsHint) {
				t.Errorf("Expected supported-formats hint, got %q", got)
			}
		})

		t.Run("strict_txt", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "strict",
						"image_path_a": txtPath,
						"image_path_b": pathA,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Fatalf("Expected decode error for text design image, got content=%v", res.Content[0].(mcp.TextContent).Text)
			}
			got := res.Content[0].(mcp.TextContent).Text
			if !strings.Contains(got, "failed to decode image A") {
				t.Errorf("Expected image A decode error, got %q", got)
			}
			if !strings.Contains(got, formatsHint) {
				t.Errorf("Expected supported-formats hint, got %q", got)
			}
		})

		// 0 バイトは形式非対応ではなく空データの明示エラーを返し、ヒントは付けない (Issue #1006)。
		t.Run("perceptual_empty_bytes_omits_formats_hint", func(t *testing.T) {
			emptyPath := filepath.Join(tmpDir, "empty.bin")
			if err := os.WriteFile(emptyPath, nil, 0o644); err != nil {
				t.Fatalf("failed to write empty fixture: %v", err)
			}
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "perceptual",
						"image_path_a": pathA,
						"image_path_b": emptyPath,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Fatalf("Expected error for empty image B, got content=%v", res.Content[0].(mcp.TextContent).Text)
			}
			got := res.Content[0].(mcp.TextContent).Text
			if !strings.Contains(got, "image_path_b is empty (0 bytes)") {
				t.Errorf("Expected image B empty-data error, got %q", got)
			}
			if strings.Contains(got, formatsHint) {
				t.Errorf("Expected no supported-formats hint for empty image, got %q", got)
			}
		})
	})
}

// threshold: 0 の超過ペアでは mismatched_pairs に tolerance: 0 が残り、
// 候補枯渇ペアでは tolerance が省略されること（Issue #508）。
func TestLayoutTree_MismatchPairsToleranceZero(t *testing.T) {
	t.Run("exceeds_tolerance_includes_tolerance_zero", func(t *testing.T) {
		figmaLayout := `[{"id":"1","name":"nav","x":0,"y":0,"w":100,"h":100}]`
		webLayout := `[{"selector":".nav","x":50,"y":0,"w":100,"h":100}]`
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayout,
					"threshold":    0.0,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result); err != nil {
			t.Fatalf("unmarshal failed: %v", err)
		}
		if result["status"] != "mismatch" {
			t.Fatalf("Expected mismatch, got status=%v", result["status"])
		}
		pairs, ok := result["mismatched_pairs"].([]interface{})
		if !ok || len(pairs) != 1 {
			t.Fatalf("Expected 1 mismatched_pairs entry, got %v", result["mismatched_pairs"])
		}
		mp, ok := pairs[0].(map[string]interface{})
		if !ok {
			t.Fatalf("Expected mismatched_pairs[0] object, got %v", pairs[0])
		}
		if mp["reason"] != "exceeds_tolerance" {
			t.Errorf("Expected reason=exceeds_tolerance, got %v", mp["reason"])
		}
		tol, ok := mp["tolerance"]
		if !ok {
			t.Fatalf("Expected tolerance key present when threshold=0, got keys %v", mp)
		}
		if tol != float64(0) {
			t.Errorf("Expected tolerance=0, got %v (%T)", tol, tol)
		}
	})

	t.Run("no_unused_web_elements_omits_tolerance", func(t *testing.T) {
		// Figma 2 ノード / Web 1 ノード → 2 つ目は候補枯渇。
		figmaLayout := `[
			{"id":"1","name":"parent","x":0,"y":0,"w":200,"h":200},
			{"id":"2","name":"childB","x":10,"y":10,"w":50,"h":50,"parent":"1"}
		]`
		webLayout := `[{"selector":".parent","x":0,"y":0,"w":200,"h":200}]`
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figmaLayout,
					"web_layout":   webLayout,
					"threshold":    0.0,
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var result map[string]interface{}
		if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result); err != nil {
			t.Fatalf("unmarshal failed: %v", err)
		}
		pairs, ok := result["mismatched_pairs"].([]interface{})
		if !ok || len(pairs) == 0 {
			t.Fatalf("Expected mismatched_pairs with no_unused_web_elements, got %v", result["mismatched_pairs"])
		}
		var foundExhausted bool
		for _, p := range pairs {
			mp, ok := p.(map[string]interface{})
			if !ok {
				continue
			}
			if mp["reason"] != "no_unused_web_elements" {
				continue
			}
			foundExhausted = true
			if _, ok := mp["tolerance"]; ok {
				t.Errorf("Expected tolerance omitted for no_unused_web_elements, got %v", mp["tolerance"])
			}
		}
		if !foundExhausted {
			t.Errorf("Expected a no_unused_web_elements pair, got %v", pairs)
		}
	})
}

// resolveImageInput が data URI 形式 ("data:<mime>;base64,<payload>") の
// base64 入力を受け付けること、および従来のプレーン base64 が引き続き
// 動作することを検証する (Issue #127)。
func TestParseIgnoreRegions_OverflowRejected(t *testing.T) {
	const overflow = "4611686018427387904,0,4611686018427387904,10"
	_, err := parseIgnoreRegions(overflow, false)
	if err == nil {
		t.Fatalf("expected error for overflowing ignore_region %q", overflow)
	}
	if !strings.Contains(err.Error(), "must be <=") {
		t.Errorf("expected max-value error, got %v", err)
	}

	_, err = parseIgnoreRegions("2147483647,0,1,1", false)
	if err != nil {
		t.Errorf("MaxInt32 should be accepted, got %v", err)
	}
}

func TestParseIgnoreRegions_FractionalValues(t *testing.T) {
	got, err := parseIgnoreRegions("327.5,30,100.5,40", false)
	if err != nil {
		t.Fatalf("expected fractional ignore_region to parse, got %v", err)
	}
	if len(got) != 1 || got[0].X != 328 || got[0].Y != 30 || got[0].W != 101 || got[0].H != 40 {
		t.Errorf("expected rounded region {328,30,101,40}, got %+v", got)
	}

	_, err = parseIgnoreRegions("a,b,c,d", false)
	if err == nil {
		t.Fatal("expected invalid ignore_region string to fail")
	}
	if !strings.Contains(err.Error(), "must be numbers") {
		t.Errorf("expected numbers error, got %v", err)
	}

	// Issue #1547: 正の小数が丸めで 0 になった場合は丸め後の下限エラー文言にする。
	for _, allowNegativeXY := range []bool{false, true} {
		_, err = parseIgnoreRegions("10,10,0.4,0.4", allowNegativeXY)
		if err == nil {
			t.Fatalf("expected region rounded down to 0 to fail (allowNegativeXY=%v)", allowNegativeXY)
		}
		if !strings.Contains(err.Error(), "at least 1 after rounding to whole pixels") {
			t.Errorf("expected rounding error, got %v (allowNegativeXY=%v)", err, allowNegativeXY)
		}
		if !strings.Contains(err.Error(), `got "10,10,0.4,0.4"`) {
			t.Errorf("expected original value in error, got %v (allowNegativeXY=%v)", err, allowNegativeXY)
		}
	}
	// 明示的な 0 や負値は既存の文言のまま。
	_, err = parseIgnoreRegions("10,10,0,5", false)
	if err == nil || !strings.Contains(err.Error(), "requires x,y >= 0 and w,h > 0") {
		t.Errorf("expected existing error for explicit 0, got %v", err)
	}
	_, err = parseIgnoreRegions("10,10,-1,5", true)
	if err == nil || !strings.Contains(err.Error(), "requires w,h > 0") {
		t.Errorf("expected existing error for negative w, got %v", err)
	}
}

// Issue #717: layout 系は負の x/y を許可し、画像系は拒否する。w,h > 0 は常に必須。
func TestParseIgnoreRegions_NegativeXY(t *testing.T) {
	got, err := parseIgnoreRegions("-50,0,100,100", true)
	if err != nil {
		t.Fatalf("layout allowNegativeXY should accept negative x: %v", err)
	}
	if len(got) != 1 || got[0] != (comparator.Region{X: -50, Y: 0, W: 100, H: 100}) {
		t.Fatalf("got %+v", got)
	}

	got, err = parseIgnoreRegions("0,-20,10,10", true)
	if err != nil {
		t.Fatalf("layout allowNegativeXY should accept negative y: %v", err)
	}
	if len(got) != 1 || got[0] != (comparator.Region{X: 0, Y: -20, W: 10, H: 10}) {
		t.Fatalf("got %+v", got)
	}

	_, err = parseIgnoreRegions("-50,0,100,100", false)
	if err == nil {
		t.Fatal("image modes must reject negative x")
	}
	if !strings.Contains(err.Error(), "requires x,y >= 0 and w,h > 0") {
		t.Errorf("unexpected error: %v", err)
	}

	_, err = parseIgnoreRegions("-50,0,0,100", true)
	if err == nil {
		t.Fatal("w <= 0 must still be rejected when negatives are allowed")
	}
	if !strings.Contains(err.Error(), "requires w,h > 0") {
		t.Errorf("unexpected error: %v", err)
	}

	_, err = parseIgnoreRegions("-50,0,100,0", true)
	if err == nil {
		t.Fatal("h <= 0 must still be rejected when negatives are allowed")
	}
	if !strings.Contains(err.Error(), "requires w,h > 0") {
		t.Errorf("unexpected error: %v", err)
	}
}

// Issue #717: layout_integrity / layout_tree は負座標 ignore_region で左はみ出し等を除外でき、
// perceptual / strict は従来どおり入力エラーにする。
// parseIgnoreRegionArg は型エラーを接頭辞なしで、パースエラーだけ
// "<modeLabel> mode input error:" で返す（従来のモード別文面を保つ）。
func TestParseIgnoreRegionArg(t *testing.T) {
	newReq := func(v any) mcp.CallToolRequest {
		args := map[string]any{}
		if v != nil {
			args["ignore_region"] = v
		}
		return mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: args}}
	}

	got, err := parseIgnoreRegionArg(newReq("10,20,100,50"), "Strict", false)
	if err != nil {
		t.Fatalf("valid region: %v", err)
	}
	if len(got) != 1 || got[0] != (comparator.Region{X: 10, Y: 20, W: 100, H: 50}) {
		t.Fatalf("got %+v", got)
	}

	got, err = parseIgnoreRegionArg(newReq(nil), "Strict", false)
	if err != nil || got != nil {
		t.Fatalf("absent region: got=%+v err=%v", got, err)
	}

	if _, err := parseIgnoreRegionArg(newReq(float64(42)), "Strict", false); err == nil ||
		err.Error() != "argument 'ignore_region' must be a string or a JSON array of strings" {
		t.Fatalf("type error must be unwrapped, got %v", err)
	}

	if _, err := parseIgnoreRegionArg(newReq("a,b,c,d"), "Strict", false); err == nil ||
		!strings.HasPrefix(err.Error(), "Strict mode input error: ignore_region values must be numbers") {
		t.Fatalf("parse error must carry mode prefix, got %v", err)
	}

	if _, err := parseIgnoreRegionArg(newReq("-50,0,100,100"), "Layout tree", true); err != nil {
		t.Fatalf("allowNegativeXY=true should accept negative x: %v", err)
	}
	if _, err := parseIgnoreRegionArg(newReq("-50,0,100,100"), "Perceptual", false); err == nil ||
		!strings.HasPrefix(err.Error(), "Perceptual mode input error: ignore_region requires x,y >= 0 and w,h > 0") {
		t.Fatalf("allowNegativeXY=false must reject with mode prefix, got %v", err)
	}
}

func TestIgnoreRegion_NegativeXYByMode(t *testing.T) {
	tmpDir := t.TempDir()
	pathE := saveTempImage(t, tmpDir, "imageE.png", generateSolidImage(200, 200, color.White))
	pathF := saveTempImage(t, tmpDir, "imageF.png", generateSolidImage(200, 200, color.White))

	t.Run("layout_integrity_excludes_left_overflow", func(t *testing.T) {
		// #neg center = (-30, 25); region [-50,50)×[0,100) がそれを含む。
		web := `[{"selector":"#ok","x":0,"y":0,"w":100,"h":50},{"selector":"#neg","x":-80,"y":0,"w":100,"h":50}]`

		reqNoIgnore := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":       "layout_integrity",
					"web_layout": web,
				},
			},
		}
		resNo, err := compareDesignHandler(context.Background(), reqNoIgnore)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if resNo.IsError {
			t.Fatalf("unexpected error: %s", resNo.Content[0].(mcp.TextContent).Text)
		}
		var resultNo map[string]interface{}
		json.Unmarshal([]byte(resNo.Content[0].(mcp.TextContent).Text), &resultNo)
		if resultNo["status"] != "mismatch" {
			t.Fatalf("expected mismatch without ignore, got %#v", resultNo)
		}

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "layout_integrity",
					"web_layout":    web,
					"ignore_region": "-50,0,100,100",
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("layout_integrity must accept negative ignore_region, got %s", res.Content[0].(mcp.TextContent).Text)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" {
			t.Fatalf("expected success after ignoring left overflow, got %#v", result)
		}
		if result["ignored_count"] != float64(1) {
			t.Errorf("ignored_count=%v want 1", result["ignored_count"])
		}
	})

	t.Run("layout_tree_accepts_negative_region", func(t *testing.T) {
		// 両側 off の中心 (-30,50) と (-150,50) を [-250,50)×[0,100) で除外。
		figma := `[{"id":"1","name":"ok","x":0,"y":0,"w":100,"h":100},{"id":"2","name":"off","x":-80,"y":0,"w":100,"h":100}]`
		web := `[{"selector":"#ok","x":0,"y":0,"w":100,"h":100},{"selector":".off","x":-200,"y":0,"w":100,"h":100}]`

		reqNo := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":         "layout_tree",
					"figma_layout": figma,
					"web_layout":   web,
					"threshold":    0.15,
				},
			},
		}
		resNo, err := compareDesignHandler(context.Background(), reqNo)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		var resultNo map[string]interface{}
		json.Unmarshal([]byte(resNo.Content[0].(mcp.TextContent).Text), &resultNo)
		if resultNo["status"] != "mismatch" {
			t.Fatalf("expected mismatch without ignore, got %#v", resultNo)
		}

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Arguments: map[string]any{
					"mode":          "layout_tree",
					"figma_layout":  figma,
					"web_layout":    web,
					"threshold":     0.15,
					"ignore_region": "-250,0,300,100",
				},
			},
		}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("layout_tree must accept negative ignore_region, got %s", res.Content[0].(mcp.TextContent).Text)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" {
			t.Fatalf("expected success after ignoring negative-x nodes, got %#v", result)
		}
		if result["ignored_count"] != float64(2) {
			t.Errorf("ignored_count=%v want 2", result["ignored_count"])
		}
	})

	for _, mode := range []string{"perceptual", "strict"} {
		mode := mode
		t.Run(mode+"_rejects_negative_region", func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":          mode,
						"image_path_a":  pathE,
						"image_path_b":  pathF,
						"ignore_region": "-50,0,100,100",
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Fatalf("%s must reject negative ignore_region, got %v", mode, res.Content[0].(mcp.TextContent).Text)
			}
			got := res.Content[0].(mcp.TextContent).Text
			if !strings.Contains(got, "requires x,y >= 0 and w,h > 0") {
				t.Errorf("%s unexpected error text: %s", mode, got)
			}
		})
	}
}

func TestIgnoreRegion_FractionalValuesInModes(t *testing.T) {
	tmpDir := t.TempDir()
	imgE := image.NewRGBA(image.Rect(0, 0, 200, 200))
	draw.Draw(imgE, imgE.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	draw.Draw(imgE, image.Rect(0, 0, 100, 100), &image.Uniform{color.Black}, image.Point{}, draw.Src)
	pathE := saveTempImage(t, tmpDir, "imageE.png", imgE)
	pathF := saveTempImage(t, tmpDir, "imageF.png", generateSolidImage(200, 200, color.White))

	figmaLayout := `[{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},{"id":"2","name":"banner","x":400,"y":400,"w":200,"h":80}]`
	webLayout := `[{"selector":"#header","x":0,"y":0,"w":1000,"h":100},{"selector":".banner","x":650,"y":420,"w":200,"h":80}]`

	successCases := []struct {
		mode string
		args map[string]any
	}{
		{
			mode: "layout_tree",
			args: map[string]any{
				"mode": "layout_tree", "figma_layout": figmaLayout, "web_layout": webLayout,
				"threshold": 0.15, "ignore_region": "399.6,399.6,500.4,100.4",
			},
		},
		{
			mode: "perceptual",
			args: map[string]any{
				"mode": "perceptual", "image_path_a": pathE, "image_path_b": pathF,
				"ignore_region": "0.4,0.4,99.6,99.6",
			},
		},
		{
			mode: "strict",
			args: map[string]any{
				"mode": "strict", "image_path_a": pathE, "image_path_b": pathF,
				"ignore_region": "0.4,0.4,99.6,99.6",
			},
		},
	}
	for _, c := range successCases {
		req := mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: c.args}}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: handler failed: %v", c.mode, err)
		}
		if res.IsError {
			t.Fatalf("%s: expected success with fractional ignore_region, got %v", c.mode, res.Content[0].(mcp.TextContent).Text)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" {
			t.Errorf("%s: expected status=success, got %v", c.mode, result["status"])
		}
	}

	invalidArgs := []map[string]any{
		{"mode": "layout_tree", "figma_layout": figmaLayout, "web_layout": webLayout, "ignore_region": "a,b,c,d"},
		{"mode": "perceptual", "image_path_a": pathE, "image_path_b": pathF, "ignore_region": "a,b,c,d"},
		{"mode": "strict", "image_path_a": pathE, "image_path_b": pathF, "ignore_region": "a,b,c,d"},
	}
	for _, args := range invalidArgs {
		mode := args["mode"].(string)
		req := mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: args}}
		res, err := compareDesignHandler(context.Background(), req)
		if err != nil {
			t.Fatalf("%s invalid: handler failed: %v", mode, err)
		}
		if !res.IsError {
			t.Errorf("%s: expected error for invalid ignore_region, got %v", mode, res.Content[0].(mcp.TextContent).Text)
		}
	}
}

func TestResolveImageInputBase64DataURI(t *testing.T) {
	payload := []byte("PNGDATA")
	plain := base64.StdEncoding.EncodeToString(payload)
	dataURI := "data:image/png;base64," + plain

	// プレーン base64 は従来通りデコードされる
	got, err := resolveImageInput("", plain, "image_path_a", "image_a_base64")
	if err != nil {
		t.Fatalf("plain base64 should decode: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("plain base64 decoded to %q, want %q", got, payload)
	}

	// MIME 折り返し (改行・スペース) 入りの base64 も同じバイト列になる (Issue #207)
	wrapped := plain[:len(plain)/2] + "\n " + plain[len(plain)/2:]
	got, err = resolveImageInput("", wrapped, "image_path_a", "image_a_base64")
	if err != nil {
		t.Fatalf("whitespace-wrapped base64 should decode: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("whitespace-wrapped base64 decoded to %q, want %q", got, payload)
	}

	// パディング省略でも同じバイト列になる (Issue #293)
	unpadded := strings.TrimRight(plain, "=")
	if unpadded == plain {
		t.Fatal("test payload unexpectedly needs no padding")
	}
	got, err = resolveImageInput("", unpadded, "image_path_a", "image_a_base64")
	if err != nil {
		t.Fatalf("unpadded base64 should decode: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("unpadded base64 decoded to %q, want %q", got, payload)
	}

	// スペース・タブ混じりでも成功する (Issue #293)
	spaced := plain[:4] + " \t" + plain[4:]
	got, err = resolveImageInput("", spaced, "image_path_a", "image_a_base64")
	if err != nil {
		t.Fatalf("space/tab-mixed base64 should decode: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("space/tab-mixed base64 decoded to %q, want %q", got, payload)
	}

	// data URI はプレフィックスが除去されて同じバイト列になる
	got, err = resolveImageInput("", dataURI, "image_path_a", "image_a_base64")
	if err != nil {
		t.Fatalf("data URI base64 should decode: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("data URI decoded to %q, want %q", got, payload)
	}

	// 先頭に改行・空白が付いた data URI もデコードできる (Issue #940)
	for _, leading := range []string{"\n", " ", " \t\r\n"} {
		got, err = resolveImageInput("", leading+dataURI, "image_path_a", "image_a_base64")
		if err != nil {
			t.Fatalf("data URI with leading whitespace %q should decode: %v", leading, err)
		}
		if !bytes.Equal(got, payload) {
			t.Errorf("data URI with leading whitespace %q decoded to %q, want %q", leading, got, payload)
		}
	}
	// 先頭空白付きでも ";base64," マーカーを欠く data URI は明示エラーになる (Issue #940)
	if _, err := resolveImageInput("", "\ndata:image/png", "image_path_a", "image_a_base64"); err == nil {
		t.Error("expected error for leading-whitespace data URI without ';base64,' marker, got nil")
	} else if !strings.Contains(err.Error(), "expected 'data:<mime>;base64,<payload>'") {
		t.Errorf("expected unsupported data URI format hint in error, got %v", err)
	}

	// "data:" プレフィックスがあるが ";base64," マーカーを欠く入力は
	// 期待形式を示す明示エラーになる (Issue #315)
	if _, err := resolveImageInput("", "data:image/png", "image_path_a", "image_a_base64"); err == nil {
		t.Error("expected error for data URI without ';base64,' marker, got nil")
	} else if !strings.Contains(err.Error(), "expected 'data:<mime>;base64,<payload>'") {
		t.Errorf("expected unsupported data URI format hint in error, got %v", err)
	}

	// 不正な base64 は従来通りエラーになる
	if _, err := resolveImageInput("", "not-base64", "image_path_a", "image_a_base64"); err == nil {
		t.Error("expected error for invalid base64, got nil")
	} else if !strings.Contains(err.Error(), "standard base64 required") {
		t.Errorf("expected standard-base64 hint in error, got %v", err)
	}

	// URL-safe 文字 (- / _) は拒否する (Issue #293)
	urlSafe := strings.NewReplacer("+", "-", "/", "_").Replace(plain)
	if urlSafe == plain {
		urlSafe = "A-_B" + plain[4:]
	}
	if _, err := resolveImageInput("", urlSafe, "image_path_a", "image_a_base64"); err == nil {
		t.Error("expected error for URL-safe base64, got nil")
	}
}

// TestResolveImageInput_HeaderDimensions は path / base64 両入力で、巨大寸法を
// IHDR に書いた最小 PNG がデコード前に拒否され、通常サイズの PNG/GIF/JPEG は
// 通ることを検証する (Issue #287)。
func TestResolveImageInput_HeaderDimensions(t *testing.T) {
	tmpDir := t.TempDir()
	// エラー文面には入力元のパラメータ名が入り、path / base64 のどちらで
	// 超過したかを区別できる。
	wantBombPath := "image_path_a is 40000x40000; maximum supported dimension is 8192, resize the images before comparison"
	wantBombBase64 := "image_a_base64 is 40000x40000; maximum supported dimension is 8192, resize the images before comparison"

	t.Run("rejects_bomb_png_path", func(t *testing.T) {
		bombPath := filepath.Join(tmpDir, "bomb.png")
		if err := os.WriteFile(bombPath, pngWithDeclaredSize(40000, 40000), 0o644); err != nil {
			t.Fatalf("write bomb png: %v", err)
		}
		_, err := resolveImageInput(bombPath, "", "image_path_a", "image_a_base64")
		if err == nil {
			t.Fatal("expected resolveImageInput to reject bomb PNG path")
		}
		if got := err.Error(); got != wantBombPath {
			t.Errorf("error: got %q want %q", got, wantBombPath)
		}
	})

	t.Run("rejects_bomb_png_base64", func(t *testing.T) {
		b64 := base64.StdEncoding.EncodeToString(pngWithDeclaredSize(40000, 40000))
		_, err := resolveImageInput("", b64, "image_path_a", "image_a_base64")
		if err == nil {
			t.Fatal("expected resolveImageInput to reject bomb PNG base64")
		}
		if got := err.Error(); got != wantBombBase64 {
			t.Errorf("error: got %q want %q", got, wantBombBase64)
		}
	})

	t.Run("allows_normal_png_gif_jpeg", func(t *testing.T) {
		pngPath := saveTempImage(t, tmpDir, "ok.png", generateSolidImage(16, 16, color.White))
		if _, err := resolveImageInput(pngPath, "", "image_path_a", "image_a_base64"); err != nil {
			t.Fatalf("normal PNG path: %v", err)
		}

		var gifBuf bytes.Buffer
		gifImg := image.NewPaletted(image.Rect(0, 0, 8, 8), color.Palette{color.White, color.Black})
		if err := gif.Encode(&gifBuf, gifImg, nil); err != nil {
			t.Fatalf("encode GIF: %v", err)
		}
		gifPath := filepath.Join(tmpDir, "ok.gif")
		if err := os.WriteFile(gifPath, gifBuf.Bytes(), 0o644); err != nil {
			t.Fatalf("write gif: %v", err)
		}
		if _, err := resolveImageInput(gifPath, "", "image_path_a", "image_a_base64"); err != nil {
			t.Fatalf("normal GIF path: %v", err)
		}

		var jpegBuf bytes.Buffer
		if err := jpeg.Encode(&jpegBuf, generateSolidImage(12, 12, color.White), &jpeg.Options{Quality: 90}); err != nil {
			t.Fatalf("encode JPEG: %v", err)
		}
		jpegPath := filepath.Join(tmpDir, "ok.jpg")
		if err := os.WriteFile(jpegPath, jpegBuf.Bytes(), 0o644); err != nil {
			t.Fatalf("write jpeg: %v", err)
		}
		if _, err := resolveImageInput(jpegPath, "", "image_path_a", "image_a_base64"); err != nil {
			t.Fatalf("normal JPEG path: %v", err)
		}
	})
}

// TestResolveImageInput_EmptyData は 0 バイトの画像入力 (path / base64) が
// 形式非対応のヒントではなく空データの明示エラーを返すことを検証する (Issue #1006)。
func TestResolveImageInput_EmptyData(t *testing.T) {
	tmpDir := t.TempDir()
	emptyPath := filepath.Join(tmpDir, "empty.png")
	if err := os.WriteFile(emptyPath, nil, 0o644); err != nil {
		t.Fatalf("write empty png: %v", err)
	}
	validPath := saveTempImage(t, tmpDir, "valid.png", generateSolidImage(10, 10, color.White))

	for _, tc := range []struct {
		name        string
		pathValue   string
		base64Value string
		want        string
	}{
		{"empty_file", emptyPath, "", "image_path_a is empty (0 bytes); the image may have failed to download or save"},
		{"empty_data_uri_payload", "", "data:image/png;base64,", "image_a_base64 is empty (0 bytes); the image may have failed to download or save"},
		{"whitespace_only_base64", "", " \t\n", "image_a_base64 is empty (0 bytes); the image may have failed to download or save"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := resolveImageInput(tc.pathValue, tc.base64Value, "image_path_a", "image_a_base64")
			if err == nil {
				t.Fatal("expected resolveImageInput to reject empty image data")
			}
			if got := err.Error(); got != tc.want {
				t.Errorf("error: got %q want %q", got, tc.want)
			}
			if strings.Contains(err.Error(), comparator.UnsupportedImageFormatHint) {
				t.Errorf("error must not contain unsupported-format hint, got %q", err.Error())
			}
		})
	}

	// ハンドラ経由でも空データの文面が返り、形式ヒントが付かないことを検証する。
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"handler_empty_file", map[string]any{"mode": "perceptual", "image_path_a": emptyPath, "image_path_b": validPath}, "image_path_a is empty (0 bytes)"},
		{"handler_empty_base64", map[string]any{"mode": "perceptual", "image_a_base64": "data:image/png;base64,", "image_path_b": validPath}, "image_a_base64 is empty (0 bytes)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: tc.args}}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Fatalf("expected error for empty image, got %v", res.Content[0].(mcp.TextContent).Text)
			}
			got := res.Content[0].(mcp.TextContent).Text
			if !strings.Contains(got, tc.want) {
				t.Errorf("expected error to contain %q, got %q", tc.want, got)
			}
			if strings.Contains(got, comparator.UnsupportedImageFormatHint) {
				t.Errorf("expected no unsupported-format hint for empty image, got %q", got)
			}
		})
	}
}

// TestResolveImageInput_FileSizeLimit は MaxInputFileBytes を超えるパス入力が
// os.ReadFile 前に拒否されることを、スパースな巨大ファイルで検証する (Issue #489)。
// base64 はデコード前に MaxImageBase64Bytes (MaxInputFileBytes の 4/3) で弾く (Issue #740)。
func TestResolveImageInput_FileSizeLimit(t *testing.T) {
	tmpDir := t.TempDir()
	bigPath := filepath.Join(tmpDir, "big.png")
	const overLimit = comparator.MaxInputFileBytes + (88 << 20) // 600 MiB 相当のスパース
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatalf("create sparse file: %v", err)
	}
	if err := f.Truncate(overLimit); err != nil {
		f.Close()
		t.Fatalf("truncate sparse file: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close sparse file: %v", err)
	}
	info, err := os.Stat(bigPath)
	if err != nil {
		t.Fatalf("stat sparse file: %v", err)
	}
	if info.Size() != overLimit {
		t.Fatalf("sparse file size: got %d want %d", info.Size(), overLimit)
	}

	want := fmt.Sprintf("image_path_a is too large (%d bytes; limit %d bytes)", overLimit, comparator.MaxInputFileBytes)
	_, err = resolveImageInput(bigPath, "", "image_path_a", "image_a_base64")
	if err == nil {
		t.Fatal("expected resolveImageInput to reject oversized path before read")
	}
	if got := err.Error(); got != want {
		t.Errorf("error: got %q want %q", got, want)
	}

	_, err = resolveLayoutInput("", bigPath, "figma_layout", "figma_layout_path")
	if err == nil {
		t.Fatal("expected resolveLayoutInput to reject oversized path before read")
	}
	// レイアウト path は画像の MaxInputFileBytes より先に maxLayoutJSONBytes で弾く (Issue #621)。
	wantLayout := fmt.Sprintf("figma_layout_path is %d bytes; maximum is %d bytes", overLimit, maxLayoutJSONBytes)
	if got := err.Error(); got != wantLayout {
		t.Errorf("layout error: got %q want %q", got, wantLayout)
	}

	t.Run("rejects_oversized_base64_before_decode", func(t *testing.T) {
		// 本番既定は MaxImageBase64Bytes。ここをずらすとデコード前ガードが無効になる。
		if maxImageBase64PayloadBytes != int64(comparator.MaxImageBase64Bytes) {
			t.Fatalf("default maxImageBase64PayloadBytes = %d, want %d", maxImageBase64PayloadBytes, comparator.MaxImageBase64Bytes)
		}
		// 本番上限 (~683 MiB) の実アロケーションを避け、配線とエラー文面だけを検証する。
		const testLimit int64 = 64
		old := maxImageBase64PayloadBytes
		maxImageBase64PayloadBytes = testLimit
		t.Cleanup(func() { maxImageBase64PayloadBytes = old })

		over := strings.Repeat("A", int(testLimit)+1)
		wantB64 := fmt.Sprintf("image_a_base64 is too large (%d bytes; limit %d bytes)", len(over), testLimit)
		_, err := resolveImageInput("", over, "image_path_a", "image_a_base64")
		if err == nil {
			t.Fatal("expected resolveImageInput to reject oversized base64 before decode")
		}
		if got := err.Error(); got != wantB64 {
			t.Errorf("error: got %q want %q", got, wantB64)
		}

		// data URI + 空白除去後の長さで判定する（プレフィックスは上限に含めない）。
		prefixed := "data:image/png;base64," + over
		_, err = resolveImageInput("", prefixed, "image_path_a", "image_a_base64")
		if err == nil {
			t.Fatal("expected data URI oversized payload to be rejected")
		}
		if got := err.Error(); got != wantB64 {
			t.Errorf("data URI error: got %q want %q", got, wantB64)
		}

		// 上限ちょうどはサイズ検査を通過する（デコード成否は問わない）。
		atLimit := strings.Repeat("A", int(testLimit))
		_, err = resolveImageInput("", atLimit, "image_path_a", "image_a_base64")
		if err != nil && strings.Contains(err.Error(), "too large") {
			t.Errorf("at-limit payload must not hit size limit, got %q", err.Error())
		}

		// 折り返し空白を含む巨大 data URI も同じ文面で拒否し、上限ちょうどは通す (Issue #1066)。
		wrapped := "\n data:image/png;base64,\n" + over[:10] + "\r\n" + over[10:]
		_, err = resolveImageInput("", wrapped, "image_path_a", "image_a_base64")
		if err == nil || err.Error() != wantB64 {
			t.Errorf("wrapped data URI error: got %v want %q", err, wantB64)
		}
		wrappedAtLimit := "\n data:image/png;base64,\n" + atLimit[:10] + "\r\n" + atLimit[10:]
		_, err = resolveImageInput("", wrappedAtLimit, "image_path_a", "image_a_base64")
		if err != nil && strings.Contains(err.Error(), "too large") {
			t.Errorf("wrapped at-limit payload must not hit size limit, got %q", err.Error())
		}
	})
}

// TestBase64PayloadLenLowerBound はコピー前の見積もりが、resolveImageInput が空白と
// data URI プレフィックスを除いた後のペイロード長を超えず、プレフィックスが連続していれば
// 一致し、アロケーションしないことを検証する (Issue #1066)。
func TestBase64PayloadLenLowerBound(t *testing.T) {
	stripped := func(s string) string {
		p := strings.Join(strings.Fields(s), "")
		if strings.HasPrefix(p, "data:") {
			if i := strings.Index(p, ";base64,"); i >= 0 {
				p = p[i+len(";base64,"):]
			}
		}
		return p
	}
	pieces := []string{"d", "data:", "da", "ta:", "image/png", ";base64,", ";base", "64,", "A", "QUJD", "=",
		" ", "\n", "\r\n", "\t", "\v", "\f", "\u0085", "\u00a0", "\u3000", "\xff", "\xc2", "あ"}
	rng := rand.New(rand.NewPCG(1066, 1))
	for iter := 0; iter < 20000; iter++ {
		var b strings.Builder
		for k := rng.IntN(12); k > 0; k-- {
			b.WriteString(pieces[rng.IntN(len(pieces))])
		}
		s := b.String()
		if got, want := nonSpaceLen(s), int64(len(strings.Join(strings.Fields(s), ""))); got != want {
			t.Fatalf("nonSpaceLen(%q) = %d, want %d", s, got, want)
		}
		if got, want := hasNonSpacePrefix(s, "data:"), strings.HasPrefix(strings.Join(strings.Fields(s), ""), "data:"); got != want {
			t.Fatalf("hasNonSpacePrefix(%q) = %v, want %v", s, got, want)
		}
		payload := stripped(s)
		got := base64PayloadLenLowerBound(s)
		if got > int64(len(payload)) {
			t.Fatalf("base64PayloadLenLowerBound(%q) = %d exceeds payload length %d", s, got, len(payload))
		}
		if !strings.HasPrefix(strings.Join(strings.Fields(s), ""), "data:") && got != int64(len(payload)) {
			t.Fatalf("bare input %q: got %d want %d", s, got, len(payload))
		}
	}

	src := " data:image/png;base64,\r\n" + strings.Repeat("QUJD\n", 1000)
	if got, want := base64PayloadLenLowerBound(src), int64(len(stripped(src))); got != want {
		t.Errorf("contiguous prefix: got %d want %d", got, want)
	}
	if allocs := testing.AllocsPerRun(10, func() { base64PayloadLenLowerBound(src) }); allocs != 0 {
		t.Errorf("base64PayloadLenLowerBound allocated %v times, want 0", allocs)
	}
}

// TestResolveLayoutInput_SizeLimit は layout JSON のインライン文字列長と
// パスファイルサイズが maxLayoutJSONBytes を超えると読み込み前に拒否されることを検証する (Issue #621)。
func TestResolveLayoutInput_SizeLimit(t *testing.T) {
	t.Run("oversized_inline", func(t *testing.T) {
		over := strings.Repeat("x", maxLayoutJSONBytes+1)
		want := fmt.Sprintf("web_layout is %d bytes; maximum is %d bytes", len(over), maxLayoutJSONBytes)
		_, err := resolveLayoutInput(over, "", "web_layout", "web_layout_path")
		if err == nil {
			t.Fatal("expected resolveLayoutInput to reject oversized inline JSON")
		}
		if got := err.Error(); got != want {
			t.Errorf("error: got %q want %q", got, want)
		}
	})

	t.Run("exact_limit_inline_ok", func(t *testing.T) {
		exact := strings.Repeat("y", maxLayoutJSONBytes)
		got, err := resolveLayoutInput(exact, "", "figma_layout", "figma_layout_path")
		if err != nil {
			t.Fatalf("exact limit should be accepted: %v", err)
		}
		if got != exact {
			t.Fatalf("returned length: got %d want %d", len(got), len(exact))
		}
	})

	t.Run("oversized_sparse_file", func(t *testing.T) {
		tmpDir := t.TempDir()
		bigPath := filepath.Join(tmpDir, "big_layout.json")
		const overLimit = int64(maxLayoutJSONBytes) + 1
		f, err := os.Create(bigPath)
		if err != nil {
			t.Fatalf("create sparse file: %v", err)
		}
		if err := f.Truncate(overLimit); err != nil {
			f.Close()
			t.Fatalf("truncate sparse file: %v", err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close sparse file: %v", err)
		}
		info, err := os.Stat(bigPath)
		if err != nil {
			t.Fatalf("stat sparse file: %v", err)
		}
		if info.Size() != overLimit {
			t.Fatalf("sparse file size: got %d want %d", info.Size(), overLimit)
		}

		want := fmt.Sprintf("web_layout_path is %d bytes; maximum is %d bytes", overLimit, maxLayoutJSONBytes)
		_, err = resolveLayoutInput("", bigPath, "web_layout", "web_layout_path")
		if err == nil {
			t.Fatal("expected resolveLayoutInput to reject oversized path before read")
		}
		if got := err.Error(); got != want {
			t.Errorf("error: got %q want %q", got, want)
		}
	})
}

// endlessReader は終端を返さないリーダー (読み込みが頭打ちになることの検証用)。
type endlessReader struct{ read int }

func (r *endlessReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'z'
	}
	r.read += len(p)
	return len(p), nil
}

// TestReadInputBytes_Limit は limit バイトで読み込みが頭打ちになり、
// 超過時は修復可能な明示エラーになることを検証する (Issue #894)。
func TestReadInputBytes_Limit(t *testing.T) {
	t.Run("exact_limit_ok", func(t *testing.T) {
		data, err := readInputBytes(bytes.NewReader([]byte("12345678")), "image_path_a", 8)
		if err != nil {
			t.Fatalf("exact limit should be accepted: %v", err)
		}
		if string(data) != "12345678" {
			t.Errorf("data: got %q want %q", string(data), "12345678")
		}
	})

	t.Run("over_limit_errors", func(t *testing.T) {
		want := fmt.Sprintf("failed to read image_path_a: file is larger than %d bytes (limit for path inputs)", 8)
		_, err := readInputBytes(bytes.NewReader([]byte("123456789")), "image_path_a", 8)
		if err == nil {
			t.Fatal("expected over-limit input to be rejected")
		}
		if got := err.Error(); got != want {
			t.Errorf("error: got %q want %q", got, want)
		}
	})

	t.Run("endless_reader_terminates", func(t *testing.T) {
		want := fmt.Sprintf("failed to read image_path_a: file is larger than %d bytes (limit for path inputs)", 16)
		r := &endlessReader{}
		_, err := readInputBytes(r, "image_path_a", 16)
		if err == nil {
			t.Fatal("expected endless reader to be rejected")
		}
		if got := err.Error(); got != want {
			t.Errorf("error: got %q want %q", got, want)
		}
		// limit+1 バイトまでしか消費しない（読み込みが頭打ちになる）ことを固定する。
		if r.read != 17 {
			t.Errorf("bytes consumed: got %d want 17", r.read)
		}
	})

	t.Run("empty_input_ok", func(t *testing.T) {
		data, err := readInputBytes(bytes.NewReader(nil), "image_path_a", 8)
		if err != nil {
			t.Fatalf("empty input should be accepted: %v", err)
		}
		if len(data) != 0 {
			t.Errorf("data length: got %d want 0", len(data))
		}
	})
}

// TestReadLocalFile_LimitArgument は readLocalFile の limit 引数が
// stat 時の早期拒否と読み込み上限の両方に配線されていることを検証する (Issue #894)。
func TestReadLocalFile_LimitArgument(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.bin")
	if err := os.WriteFile(path, []byte("12345678"), 0o644); err != nil {
		t.Fatalf("write temp file: %v", err)
	}

	t.Run("over_stat_limit_rejected", func(t *testing.T) {
		want := "image_path_a is too large (8 bytes; limit 4 bytes)"
		_, err := readLocalFile(path, "image_path_a", 4)
		if err == nil {
			t.Fatal("expected oversized file to be rejected before read")
		}
		if got := err.Error(); got != want {
			t.Errorf("error: got %q want %q", got, want)
		}
	})

	t.Run("exact_limit_ok", func(t *testing.T) {
		data, err := readLocalFile(path, "image_path_a", 8)
		if err != nil {
			t.Fatalf("exact limit should be accepted: %v", err)
		}
		if string(data) != "12345678" {
			t.Errorf("data: got %q want %q", string(data), "12345678")
		}
	})

	t.Run("just_over_limit_rejected", func(t *testing.T) {
		want := "image_path_a is too large (8 bytes; limit 7 bytes)"
		_, err := readLocalFile(path, "image_path_a", 7)
		if err == nil {
			t.Fatal("expected file one byte over the limit to be rejected")
		}
		if got := err.Error(); got != want {
			t.Errorf("error: got %q want %q", got, want)
		}
	})

	t.Run("directory_rejected", func(t *testing.T) {
		_, err := readLocalFile(t.TempDir(), "web_layout_path", 1024)
		if err == nil {
			t.Fatal("expected directory to be rejected as a non-regular file")
		}
		if !strings.Contains(err.Error(), "web_layout_path must be a regular file") {
			t.Errorf("error should name the parameter and the regular-file requirement, got %q", err.Error())
		}
	})

	t.Run("missing_path_errors", func(t *testing.T) {
		_, err := readLocalFile(filepath.Join(t.TempDir(), "missing"), "image_path_a", 1024)
		if err == nil {
			t.Fatal("expected missing file to be rejected")
		}
	})
}

// TestResolveImageInput_RejectsNonRegularPaths は FIFO やデバイスのように終端が
// 無いパスを読み込み前に拒否し、resolveImageInput / resolveLayoutInput が
// ハングしないことを検証する (Issue #450)。
func TestResolveImageInput_RejectsNonRegularPaths(t *testing.T) {
	t.Run("device_path", func(t *testing.T) {
		_, err := resolveImageInput("/dev/null", "", "image_path_a", "image_a_base64")
		if err == nil {
			t.Fatal("expected /dev/null to be rejected as a non-regular file")
		}
		if !strings.Contains(err.Error(), "image_path_a must be a regular file") {
			t.Errorf("error should name the parameter and the regular-file requirement, got %q", err.Error())
		}
	})

	t.Run("fifo_path", func(t *testing.T) {
		fifoPath := filepath.Join(t.TempDir(), "pipe")
		if err := syscall.Mkfifo(fifoPath, 0o644); err != nil {
			t.Fatalf("mkfifo: %v", err)
		}
		_, err := resolveLayoutInput("", fifoPath, "web_layout", "web_layout_path")
		if err == nil {
			t.Fatal("expected FIFO to be rejected as a non-regular file")
		}
		if !strings.Contains(err.Error(), "web_layout_path must be a regular file") {
			t.Errorf("error should name the parameter and the regular-file requirement, got %q", err.Error())
		}
	})

	t.Run("directory_path", func(t *testing.T) {
		_, err := resolveImageInput(t.TempDir(), "", "image_path_a", "image_a_base64")
		if err == nil {
			t.Fatal("expected directory to be rejected as a non-regular file")
		}
		if !strings.Contains(err.Error(), "image_path_a must be a regular file") {
			t.Errorf("error should name the parameter and the regular-file requirement, got %q", err.Error())
		}
	})
}

func reqWithArgs(args map[string]any) mcp.CallToolRequest {
	return mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: args}}
}

func TestTypedArgHelpers(t *testing.T) {
	t.Run("missing key uses default", func(t *testing.T) {
		req := reqWithArgs(map[string]any{})
		if v, err := floatArg(req, "threshold", 0.15); err != nil || v != 0.15 {
			t.Errorf("floatArg missing: got %v, %v", v, err)
		}
		if v, err := intArg(req, "max_diff_pixels", 0); err != nil || v != 0 {
			t.Errorf("intArg missing: got %v, %v", v, err)
		}
		if v, err := boolArg(req, "generate_diff", true); err != nil || v != true {
			t.Errorf("boolArg missing: got %v, %v", v, err)
		}
		if v, err := stringArg(req, "viewport_preset", ""); err != nil || v != "" {
			t.Errorf("stringArg missing: got %v, %v", v, err)
		}
		if v, err := stringListArg(req, "ignore_nodes", ","); err != nil || v != nil {
			t.Errorf("stringListArg missing: got %v, %v", v, err)
		}
		if v, err := ignoreRegionArg(req); err != nil || v != "" {
			t.Errorf("ignoreRegionArg missing: got %v, %v", v, err)
		}
	})

	t.Run("null is treated as unspecified", func(t *testing.T) {
		req := reqWithArgs(map[string]any{
			"threshold":       nil,
			"max_details":     nil,
			"generate_diff":   nil,
			"viewport_preset": nil,
			"ignore_nodes":    nil,
			"ignore_region":   nil,
			"web_layout":      nil,
		})
		if v, err := floatArg(req, "threshold", 0.15); err != nil || v != 0.15 {
			t.Errorf("floatArg null: got %v, %v", v, err)
		}
		if v, err := intArg(req, "max_details", 20); err != nil || v != 20 {
			t.Errorf("intArg null: got %v, %v", v, err)
		}
		if v, err := boolArg(req, "generate_diff", true); err != nil || v != true {
			t.Errorf("boolArg null: got %v, %v", v, err)
		}
		if v, err := stringArg(req, "viewport_preset", "def"); err != nil || v != "def" {
			t.Errorf("stringArg null: got %v, %v", v, err)
		}
		if v, err := stringListArg(req, "ignore_nodes", ","); err != nil || v != nil {
			t.Errorf("stringListArg null: got %v, %v", v, err)
		}
		if v, err := ignoreRegionArg(req); err != nil || v != "" {
			t.Errorf("ignoreRegionArg null: got %v, %v", v, err)
		}
		if v, err := inlineLayoutJSON(req.GetArguments(), "web_layout"); err != nil || v != "" {
			t.Errorf("inlineLayoutJSON null: got %v, %v", v, err)
		}
		if _, err := intArg(reqWithArgs(map[string]any{"max_details": true}), "max_details", 20); err == nil {
			t.Error("intArg bool should still error")
		}
	})

	t.Run("numeric strings are accepted", func(t *testing.T) {
		req := reqWithArgs(map[string]any{
			"threshold":       " 98 ",
			"max_diff_pixels": "10",
			"generate_diff":   "true",
		})
		if v, err := floatArg(req, "threshold", 0); err != nil || v != 98 {
			t.Errorf("floatArg string: got %v, %v", v, err)
		}
		if v, err := intArg(req, "max_diff_pixels", 0); err != nil || v != 10 {
			t.Errorf("intArg string: got %v, %v", v, err)
		}
		if v, err := boolArg(req, "generate_diff", false); err != nil || v != true {
			t.Errorf("boolArg string: got %v, %v", v, err)
		}
	})

	// Issue #1494: 数値は 0/1 のみ真偽値として受け付け、0.5 や 2 はエラーにする。
	// JSON の数値は float64 になるため、float64 の 0/1 と 0.5 / 2.0 も別途検証する。
	t.Run("boolArg accepts only 0/1 numbers", func(t *testing.T) {
		for _, tc := range []struct {
			val  any
			want bool
		}{
			{0, false},
			{1, true},
			{float64(0), false},
			{float64(1), true},
		} {
			req := reqWithArgs(map[string]any{"generate_diff": tc.val})
			got, err := boolArg(req, "generate_diff", true)
			if err != nil {
				t.Errorf("boolArg(%#v): unexpected error %v", tc.val, err)
			} else if got != tc.want {
				t.Errorf("boolArg(%#v): got %v, want %v", tc.val, got, tc.want)
			}
		}
		for _, val := range []any{0.5, 2, float64(2)} {
			req := reqWithArgs(map[string]any{"generate_diff": val})
			if _, err := boolArg(req, "generate_diff", true); err == nil {
				t.Errorf("expected error for generate_diff=%#v", val)
			} else if !strings.Contains(err.Error(), "argument 'generate_diff' must be a boolean") {
				t.Errorf("unexpected error for generate_diff=%#v: %v", val, err)
			}
		}
	})

	t.Run("stringArg accepts string and rejects non-string", func(t *testing.T) {
		reqOK := reqWithArgs(map[string]any{"viewport_preset": "ipad_landscape"})
		if v, err := stringArg(reqOK, "viewport_preset", ""); err != nil || v != "ipad_landscape" {
			t.Errorf("stringArg string: got %v, %v", v, err)
		}
		for _, val := range []any{123, []any{"ipad_landscape"}, true} {
			req := reqWithArgs(map[string]any{"viewport_preset": val})
			if _, err := stringArg(req, "viewport_preset", ""); err == nil {
				t.Errorf("expected error for viewport_preset=%#v", val)
			} else if !strings.Contains(err.Error(), "argument 'viewport_preset' must be a string") {
				t.Errorf("unexpected error for viewport_preset=%#v: %v", val, err)
			}
		}
	})

	t.Run("stringListArg accepts string and string array", func(t *testing.T) {
		reqStr := reqWithArgs(map[string]any{"ignore_nodes": "nav, .ad"})
		got, err := stringListArg(reqStr, "ignore_nodes", ",")
		if err != nil {
			t.Fatalf("string: %v", err)
		}
		if len(got) != 2 || got[0] != "nav" || got[1] != ".ad" {
			t.Errorf("string: got %v", got)
		}
		reqArr := reqWithArgs(map[string]any{"ignore_nodes": []any{"nav", ".ad"}})
		gotArr, err := stringListArg(reqArr, "ignore_nodes", ",")
		if err != nil {
			t.Fatalf("array: %v", err)
		}
		if len(gotArr) != 2 || gotArr[0] != "nav" || gotArr[1] != ".ad" {
			t.Errorf("array: got %v", gotArr)
		}
		reqTyped := reqWithArgs(map[string]any{"ignore_nodes": []string{"nav", ".ad"}})
		gotTyped, err := stringListArg(reqTyped, "ignore_nodes", ",")
		if err != nil {
			t.Fatalf("[]string: %v", err)
		}
		if len(gotTyped) != 2 || gotTyped[0] != "nav" || gotTyped[1] != ".ad" {
			t.Errorf("[]string: got %v", gotTyped)
		}
	})

	// Issue #959: 配列要素はカンマを含んでも再分割せず1件として扱う。
	// 文字列形式の分割挙動は変えない。
	t.Run("stringListArg array elements are not re-split on comma", func(t *testing.T) {
		for _, val := range []any{[]any{"Button, primary"}, []string{"Button, primary"}} {
			req := reqWithArgs(map[string]any{"ignore_nodes": val})
			got, err := stringListArg(req, "ignore_nodes", ",")
			if err != nil {
				t.Fatalf("array %#v: %v", val, err)
			}
			if len(got) != 1 || got[0] != "Button, primary" {
				t.Errorf("array %#v: got %v, want [Button, primary]", val, got)
			}
		}
		reqTrim := reqWithArgs(map[string]any{"ignore_nodes": []any{"  Button, primary  ", "  ", ""}})
		gotTrim, err := stringListArg(reqTrim, "ignore_nodes", ",")
		if err != nil {
			t.Fatalf("array trim: %v", err)
		}
		if len(gotTrim) != 1 || gotTrim[0] != "Button, primary" {
			t.Errorf("array trim: got %v, want [Button, primary]", gotTrim)
		}
		reqStr := reqWithArgs(map[string]any{"ignore_nodes": "Button, primary"})
		gotStr, err := stringListArg(reqStr, "ignore_nodes", ",")
		if err != nil {
			t.Fatalf("string: %v", err)
		}
		if len(gotStr) != 2 || gotStr[0] != "Button" || gotStr[1] != "primary" {
			t.Errorf("string form still splits: got %v", gotStr)
		}
	})

	t.Run("stringListArg rejects non-string / non-string-array", func(t *testing.T) {
		for _, val := range []any{123, true, map[string]any{"a": 1}, []any{"nav", 1}} {
			req := reqWithArgs(map[string]any{"ignore_nodes": val})
			if _, err := stringListArg(req, "ignore_nodes", ","); err == nil {
				t.Errorf("expected error for ignore_nodes=%#v", val)
			} else if !strings.Contains(err.Error(), "argument 'ignore_nodes' must be a string or a JSON array of strings") {
				t.Errorf("unexpected error for ignore_nodes=%#v: %v", val, err)
			}
		}
	})

	t.Run("ignoreRegionArg accepts string and string array", func(t *testing.T) {
		reqStr := reqWithArgs(map[string]any{"ignore_region": "0,0,10,10;20,20,5,5"})
		got, err := ignoreRegionArg(reqStr)
		if err != nil || got != "0,0,10,10;20,20,5,5" {
			t.Errorf("string: got %q, %v", got, err)
		}
		reqArr := reqWithArgs(map[string]any{"ignore_region": []any{"0,0,10,10", "20,20,5,5"}})
		gotArr, err := ignoreRegionArg(reqArr)
		if err != nil || gotArr != "0,0,10,10;20,20,5,5" {
			t.Errorf("array: got %q, %v", gotArr, err)
		}
	})

	t.Run("ignoreRegionArg rejects non-string / non-string-array", func(t *testing.T) {
		for _, val := range []any{123, true, []any{"0,0,10,10", 1}} {
			req := reqWithArgs(map[string]any{"ignore_region": val})
			if _, err := ignoreRegionArg(req); err == nil {
				t.Errorf("expected error for ignore_region=%#v", val)
			} else if !strings.Contains(err.Error(), "argument 'ignore_region' must be a string or a JSON array of strings") {
				t.Errorf("unexpected error for ignore_region=%#v: %v", val, err)
			}
		}
	})

	t.Run("unconvertible values error", func(t *testing.T) {
		cases := []struct {
			key string
			val any
		}{
			{"threshold", ""},
			{"threshold", "abc"},
			{"max_diff_pixels", "abc"},
			{"max_diff_pixels", -0.5},
			{"max_diff_pixels", 2.9},
			{"generate_diff", "abc"},
			{"count_extra_web", ""},
			{"check_overlap", "abc"},
		}
		for _, tc := range cases {
			req := reqWithArgs(map[string]any{tc.key: tc.val})
			var err error
			switch tc.key {
			case "threshold":
				_, err = floatArg(req, tc.key, 0)
			case "max_diff_pixels":
				_, err = intArg(req, tc.key, 0)
			default:
				_, err = boolArg(req, tc.key, false)
			}
			if err == nil {
				t.Errorf("expected error for %s=%#v", tc.key, tc.val)
			}
		}
	})

	// Issue #638: float64 の小数は切り捨てず integer エラーにする。整数値の float64 と数字文字列は現状維持。
	t.Run("intArg rejects non-integer floats", func(t *testing.T) {
		for _, val := range []any{-0.5, 2.9, 1.1, -2.7, 2.5, 1e30, -1e30, 1e300} {
			req := reqWithArgs(map[string]any{"max_diff_pixels": val})
			_, err := intArg(req, "max_diff_pixels", 0)
			if err == nil {
				t.Errorf("expected error for max_diff_pixels=%#v", val)
				continue
			}
			if !strings.Contains(err.Error(), "argument 'max_diff_pixels' must be an integer") {
				t.Errorf("max_diff_pixels=%#v: got %q", val, err.Error())
			}
		}
		// Issue #931: max_details も同じく小数を切り捨てず integer エラーにする。
		for _, val := range []any{2.5, 1e300} {
			req := reqWithArgs(map[string]any{"max_details": val})
			_, err := intArg(req, "max_details", 0)
			if err == nil {
				t.Errorf("expected error for max_details=%#v", val)
				continue
			}
			if !strings.Contains(err.Error(), "argument 'max_details' must be an integer") {
				t.Errorf("max_details=%#v: got %q", val, err.Error())
			}
		}
		// エラーメッセージに受け取った値が含まれること (Issue #898)。
		for _, val := range []any{2.5, 1e30} {
			req := reqWithArgs(map[string]any{"max_diff_pixels": val})
			_, err := intArg(req, "max_diff_pixels", 0)
			if err == nil {
				t.Errorf("expected error for max_diff_pixels=%#v", val)
				continue
			}
			if want := fmt.Sprintf("(got %v)", val); !strings.Contains(err.Error(), want) {
				t.Errorf("max_diff_pixels=%#v: got %q; want it to contain %q", val, err.Error(), want)
			}
		}
		for _, tc := range []struct {
			val  any
			want int
		}{
			{float64(10), 10},
			{float64(2), 2},
			{float64(0), 0},
			{float64(-3), -3},
			{"3", 3},
			{" 7 ", 7},
		} {
			req := reqWithArgs(map[string]any{"max_diff_pixels": tc.val})
			got, err := intArg(req, "max_diff_pixels", 0)
			if err != nil || got != tc.want {
				t.Errorf("intArg(%#v): got %v, %v; want %d, nil", tc.val, got, err, tc.want)
			}
		}
	})

	t.Run("non-finite numbers error as finite", func(t *testing.T) {
		cases := []struct {
			key string
			val any
		}{
			{"threshold", "NaN"},
			{"threshold", "Inf"},
			{"threshold", "+Inf"},
			{"threshold", "-Inf"},
			{"threshold", math.NaN()},
			{"threshold", math.Inf(1)},
			{"threshold", math.Inf(-1)},
			{"min_match", "NaN"},
			{"viewport_width", "Inf"},
			{"max_diff_pixels", "NaN"},
			{"max_diff_pixels", "Inf"},
			{"max_diff_pixels", math.NaN()},
			{"max_diff_pixels", math.Inf(1)},
			{"max_details", math.NaN()},
			{"max_details", math.Inf(1)},
			{"max_diff_cells", math.NaN()},
			{"max_diff_cells", math.Inf(1)},
		}
		for _, tc := range cases {
			req := reqWithArgs(map[string]any{tc.key: tc.val})
			var err error
			switch tc.key {
			case "threshold", "min_match", "viewport_width":
				_, err = floatArg(req, tc.key, 0)
			case "max_diff_pixels", "max_details", "max_diff_cells":
				_, err = intArg(req, tc.key, 0)
			}
			if err == nil {
				t.Errorf("expected error for %s=%v", tc.key, tc.val)
				continue
			}
			want := fmt.Sprintf("argument '%s' must be a finite number", tc.key)
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s=%v: got %q, want containing %q", tc.key, tc.val, err.Error(), want)
			}
		}
	})
}

// Issue #1768: ignore_nodes が指定されているのに有効エントリが 0 件のときは
// 黙って無視せず "<modeLabel> mode input error: ignore_nodes contained no valid entries"
// を返す。未指定・null は従来どおり成功する。
func TestIgnoreNodesEmptyEntries(t *testing.T) {
	figmaLayout := `[{"id":"1","name":"card","x":0,"y":0,"w":100,"h":50}]`
	webLayout := `[{"selector":"#card","x":0,"y":0,"w":100,"h":50}]`

	for _, tc := range []struct {
		mode      string
		modeLabel string
		baseArgs  map[string]any
	}{
		{"layout_tree", "Layout tree", map[string]any{"figma_layout": figmaLayout, "web_layout": webLayout}},
		{"layout_integrity", "Layout integrity", map[string]any{"web_layout": webLayout}},
	} {
		t.Run(tc.mode+"/empty entries are input error", func(t *testing.T) {
			for _, val := range []any{" ", ",", ""} {
				args := map[string]any{"mode": tc.mode, "ignore_nodes": val}
				for k, v := range tc.baseArgs {
					args[k] = v
				}
				res, err := compareDesignHandler(context.Background(), reqWithArgs(args))
				if err != nil {
					t.Fatalf("ignore_nodes=%q: handler failed: %v", val, err)
				}
				if !res.IsError {
					t.Fatalf("ignore_nodes=%q: expected IsError, got %v", val, res.Content[0].(mcp.TextContent).Text)
				}
				want := tc.modeLabel + " mode input error: ignore_nodes contained no valid entries"
				if got := res.Content[0].(mcp.TextContent).Text; got != want {
					t.Errorf("ignore_nodes=%q: got %q, want %q", val, got, want)
				}
			}
		})

		t.Run(tc.mode+"/unspecified still succeeds", func(t *testing.T) {
			for _, withNull := range []bool{false, true} {
				args := map[string]any{"mode": tc.mode}
				for k, v := range tc.baseArgs {
					args[k] = v
				}
				if withNull {
					args["ignore_nodes"] = nil
				}
				res, err := compareDesignHandler(context.Background(), reqWithArgs(args))
				if err != nil {
					t.Fatalf("withNull=%v: handler failed: %v", withNull, err)
				}
				if res.IsError {
					t.Fatalf("withNull=%v: expected success without ignore_nodes, got %v", withNull, res.Content[0].(mcp.TextContent).Text)
				}
			}
		})
	}
}

// TestIgnoreNodesArrayAndTypedErrors は Issue #420 / #487: ignore_nodes / ignore_region の
// JSON 配列受け付けと、非文字列・非文字列配列が明示エラーになることを検証する。
func TestIgnoreNodesArrayAndTypedErrors(t *testing.T) {
	figmaLayout := `[
		{"id": "1", "name": "header", "x": 0, "y": 0, "w": 1000, "h": 100},
		{"id": "2", "name": "logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "1"},
		{"id": "3", "name": "nav", "x": 600, "y": 10, "w": 380, "h": 80, "parent": "1"}
	]`
	webLayoutIncorrect := `[
		{"selector": "#header", "x": 0, "y": 0, "w": 1000, "h": 100},
		{"selector": ".logo", "x": 10, "y": 10, "w": 100, "h": 80, "parent": "#header"},
		{"selector": ".nav", "x": 200, "y": 10, "w": 380, "h": 80, "parent": "#header"}
	]`

	t.Run("ignore_nodes JSON array excludes like comma string", func(t *testing.T) {
		res, err := compareDesignHandler(context.Background(), reqWithArgs(map[string]any{
			"mode":         "layout_tree",
			"figma_layout": figmaLayout,
			"web_layout":   webLayoutIncorrect,
			"threshold":    0.15,
			"ignore_nodes": []any{"nav"},
		}))
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("Expected success with ignore_nodes array, got %v", res.Content[0].(mcp.TextContent).Text)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" || result["match_rate"] != "100.00%" {
			t.Errorf("Expected success and 100%% match after ignoring 'nav' via array, got status=%v, rate=%v", result["status"], result["match_rate"])
		}
		if got := result["ignored_count"]; got != float64(2) {
			t.Errorf("Expected ignored_count=2, got %v", got)
		}
		if _, ok := result["unmatched_ignores"]; ok {
			t.Errorf("Expected no unmatched_ignores, got %v", result["unmatched_ignores"])
		}
	})

	// Issue #959: カンマを含む Figma ノード名を配列で渡すと1件として除外される。
	t.Run("ignore_nodes array element containing comma excludes as one", func(t *testing.T) {
		figmaComma := `[{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},{"id":"2","name":"logo","x":10,"y":10,"w":100,"h":80,"parent":"1"},{"id":"3","name":"Button, primary","x":600,"y":10,"w":380,"h":80,"parent":"1"}]`
		res, err := compareDesignHandler(context.Background(), reqWithArgs(map[string]any{
			"mode":         "layout_tree",
			"figma_layout": figmaComma,
			"web_layout":   webLayoutIncorrect,
			"threshold":    0.15,
			"ignore_nodes": []any{"Button, primary"},
		}))
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("Expected success, got %v", res.Content[0].(mcp.TextContent).Text)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" || result["match_rate"] != "100.00%" {
			t.Errorf("Expected success and 100%% match after ignoring 'Button, primary', got status=%v, rate=%v", result["status"], result["match_rate"])
		}
		// "Button, primary" は Figma ノード名のみに一致する（対応する Web セレクタ .nav には一致しない）ため ignored_count は 1。
		if got := result["ignored_count"]; got != float64(1) {
			t.Errorf("Expected ignored_count=1, got %v", got)
		}
		if _, ok := result["unmatched_ignores"]; ok {
			t.Errorf("Expected no unmatched_ignores, got %v", result["unmatched_ignores"])
		}
	})

	t.Run("ignore_nodes string still works", func(t *testing.T) {
		res, err := compareDesignHandler(context.Background(), reqWithArgs(map[string]any{
			"mode":         "layout_tree",
			"figma_layout": figmaLayout,
			"web_layout":   webLayoutIncorrect,
			"ignore_nodes": "nav",
		}))
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("Expected success with ignore_nodes string, got %v", res.Content[0].(mcp.TextContent).Text)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" || result["ignored_count"] != float64(2) {
			t.Errorf("got status=%v ignored_count=%v", result["status"], result["ignored_count"])
		}
	})

	t.Run("ignore_nodes number is type error", func(t *testing.T) {
		res, err := compareDesignHandler(context.Background(), reqWithArgs(map[string]any{
			"mode":         "layout_tree",
			"figma_layout": figmaLayout,
			"web_layout":   webLayoutIncorrect,
			"ignore_nodes": 123,
		}))
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Fatal("expected IsError for numeric ignore_nodes")
		}
		got := res.Content[0].(mcp.TextContent).Text
		if !strings.Contains(got, "argument 'ignore_nodes' must be a string or a JSON array of strings") {
			t.Errorf("got %q", got)
		}
	})

	t.Run("ignore_region number is type error", func(t *testing.T) {
		res, err := compareDesignHandler(context.Background(), reqWithArgs(map[string]any{
			"mode":          "layout_tree",
			"figma_layout":  figmaLayout,
			"web_layout":    webLayoutIncorrect,
			"ignore_region": 123,
		}))
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Fatal("expected IsError for numeric ignore_region")
		}
		got := res.Content[0].(mcp.TextContent).Text
		if !strings.Contains(got, "argument 'ignore_region' must be a string or a JSON array of strings") {
			t.Errorf("got %q", got)
		}
	})

	t.Run("ignore_region string still works", func(t *testing.T) {
		// Web nav 中心 (390,50) と Figma nav 中心 (790,50) のみをピンポイント除外
		// (header 中心 500,50 / logo 中心 60,50 は含めない)。
		res, err := compareDesignHandler(context.Background(), reqWithArgs(map[string]any{
			"mode":          "layout_tree",
			"figma_layout":  figmaLayout,
			"web_layout":    webLayoutIncorrect,
			"ignore_region": "380,40,30,20;780,40,30,20",
		}))
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("Expected success with ignore_region string, got %v", res.Content[0].(mcp.TextContent).Text)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" {
			t.Errorf("Expected success after ignore_region, got status=%v rate=%v", result["status"], result["match_rate"])
		}
		if got := result["ignored_count"]; got != float64(2) {
			t.Errorf("Expected ignored_count=2 for nav region, got %v", got)
		}
	})

	t.Run("ignore_region JSON array excludes like semicolon string", func(t *testing.T) {
		res, err := compareDesignHandler(context.Background(), reqWithArgs(map[string]any{
			"mode":          "layout_tree",
			"figma_layout":  figmaLayout,
			"web_layout":    webLayoutIncorrect,
			"ignore_region": []any{"380,40,30,20", "780,40,30,20"},
		}))
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("Expected success with ignore_region array, got %v", res.Content[0].(mcp.TextContent).Text)
		}
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if result["status"] != "success" {
			t.Errorf("Expected success after ignore_region array, got status=%v rate=%v", result["status"], result["match_rate"])
		}
		if got := result["ignored_count"]; got != float64(2) {
			t.Errorf("Expected ignored_count=2 for nav region via array, got %v", got)
		}
	})

	t.Run("non-string image_path_a is type error not required", func(t *testing.T) {
		tmpDir := t.TempDir()
		img := generateSolidImage(8, 8, color.White)
		pathB := saveTempImage(t, tmpDir, "b.png", img)
		res, err := compareDesignHandler(context.Background(), reqWithArgs(map[string]any{
			"mode":         "perceptual",
			"image_path_a": 123,
			"image_path_b": pathB,
		}))
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Fatal("expected IsError for numeric image_path_a")
		}
		got := res.Content[0].(mcp.TextContent).Text
		if !strings.Contains(got, "argument 'image_path_a' must be a string") {
			t.Errorf("got %q", got)
		}
		if strings.Contains(got, "is required") {
			t.Errorf("must not look like a missing-required error, got %q", got)
		}
	})
}

func TestUnconvertibleNumericParams(t *testing.T) {
	figma := `[{"id":"1","name":"a","x":0,"y":0,"w":10,"h":10}]`
	web := `[{"selector":".a","x":0,"y":0,"w":10,"h":10}]`

	tmpDir := t.TempDir()
	img := generateSolidImage(8, 8, color.White)
	pathA := saveTempImage(t, tmpDir, "a.png", img)
	pathB := saveTempImage(t, tmpDir, "b.png", img)

	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{
			name: "threshold abc",
			args: map[string]any{"mode": "layout_tree", "figma_layout": figma, "web_layout": web, "threshold": "abc"},
			want: "argument 'threshold' must be a number",
		},
		{
			name: "pass_rate abc",
			args: map[string]any{"mode": "layout_tree", "figma_layout": figma, "web_layout": web, "pass_rate": "abc"},
			want: "argument 'pass_rate' must be a number",
		},
		{
			name: "min_match empty string",
			args: map[string]any{"mode": "strict", "image_path_a": pathA, "image_path_b": pathB, "min_match": ""},
			want: "argument 'min_match' must be a number",
		},
		{
			name: "max_diff_pixels abc",
			args: map[string]any{"mode": "strict", "image_path_a": pathA, "image_path_b": pathB, "max_diff_pixels": "abc"},
			want: "argument 'max_diff_pixels' must be an integer",
		},
		{
			// Issue #638: 負の小数を 0 に切り捨てて範囲検証をすり抜けない
			name: "max_diff_pixels -0.5",
			args: map[string]any{"mode": "strict", "image_path_a": pathA, "image_path_b": pathB, "max_diff_pixels": -0.5},
			want: "argument 'max_diff_pixels' must be an integer",
		},
		{
			// Issue #638: 正の小数も切り捨てず拒否する
			name: "max_diff_pixels 2.9",
			args: map[string]any{"mode": "strict", "image_path_a": pathA, "image_path_b": pathB, "max_diff_pixels": 2.9},
			want: "argument 'max_diff_pixels' must be an integer",
		},
		{
			// Issue #638: max_details の負の小数も同様に拒否する
			name: "max_details -0.5",
			args: map[string]any{"mode": "layout_tree", "figma_layout": figma, "web_layout": web, "max_details": -0.5},
			want: "argument 'max_details' must be an integer",
		},
		{
			name: "threshold NaN",
			args: map[string]any{"mode": "strict", "image_path_a": pathA, "image_path_b": pathB, "threshold": "NaN"},
			want: "argument 'threshold' must be a finite number",
		},
		{
			name: "threshold Inf",
			args: map[string]any{"mode": "strict", "image_path_a": pathA, "image_path_b": pathB, "threshold": "Inf"},
			want: "argument 'threshold' must be a finite number",
		},
		{
			name: "min_match NaN",
			args: map[string]any{"mode": "strict", "image_path_a": pathA, "image_path_b": pathB, "min_match": "NaN"},
			want: "argument 'min_match' must be a finite number",
		},
		{
			name: "max_diff_pixels Inf",
			args: map[string]any{"mode": "strict", "image_path_a": pathA, "image_path_b": pathB, "max_diff_pixels": "Inf"},
			want: "argument 'max_diff_pixels' must be a finite number",
		},
		{
			name: "pass_rate NaN",
			args: map[string]any{"mode": "layout_tree", "figma_layout": figma, "web_layout": web, "pass_rate": "NaN"},
			want: "argument 'pass_rate' must be a finite number",
		},
		{
			name: "viewport_width NaN",
			args: map[string]any{"mode": "layout_integrity", "web_layout": `[{"selector":"#page","x":0,"y":0,"w":768,"h":200}]`, "viewport_width": "NaN"},
			want: "argument 'viewport_width' must be a finite number",
		},
		{
			name: "count_extra_web abc",
			args: map[string]any{"mode": "layout_tree", "figma_layout": figma, "web_layout": web, "count_extra_web": "abc"},
			want: "argument 'count_extra_web' must be a boolean",
		},
		{
			name: "generate_diff abc",
			args: map[string]any{"mode": "perceptual", "image_path_a": pathA, "image_path_b": pathB, "generate_diff": "abc"},
			want: "argument 'generate_diff' must be a boolean",
		},
		{
			name: "diff_on_mismatch yes",
			args: map[string]any{"mode": "perceptual", "image_path_a": pathA, "image_path_b": pathB, "diff_on_mismatch": "yes"},
			want: "argument 'diff_on_mismatch' must be a boolean",
		},
		{
			// Issue #591: GetBool なら黙って false になり比較後に大きな diff が返る
			name: "diff_on_mismatch maybe",
			args: map[string]any{"mode": "perceptual", "image_path_a": pathA, "image_path_b": pathB, "diff_on_mismatch": "maybe"},
			want: "argument 'diff_on_mismatch' must be a boolean",
		},
		{
			// Issue #591: オブジェクトも変換不能として比較前に拒否する
			name: "diff_image_content object",
			args: map[string]any{"mode": "perceptual", "image_path_a": pathA, "image_path_b": pathB, "diff_image_content": map[string]any{}},
			want: "argument 'diff_image_content' must be a boolean",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := compareDesignHandler(context.Background(), reqWithArgs(tc.args))
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Fatalf("Expected IsError for %s, got content=%v", tc.name, res.Content[0].(mcp.TextContent).Text)
			}
			got := res.Content[0].(mcp.TextContent).Text
			if !strings.Contains(got, tc.want) {
				t.Errorf("Expected %q, got %q", tc.want, got)
			}
		})
	}

	t.Run("numeric string still accepted", func(t *testing.T) {
		res, err := compareDesignHandler(context.Background(), reqWithArgs(map[string]any{
			"mode":         "layout_tree",
			"figma_layout": figma,
			"web_layout":   web,
			"pass_rate":    "98",
			"threshold":    "0.15",
		}))
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("Expected success for numeric strings, got %v", res.Content[0].(mcp.TextContent).Text)
		}
	})

	// Issue #419 / #591: bool / ParseBool 可能な文字列は受け付け、success 時は diff_image を空にする
	for _, tc := range []struct {
		name string
		val  any
	}{
		{"diff_on_mismatch bool true", true},
		{"diff_on_mismatch string true", "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := compareDesignHandler(context.Background(), reqWithArgs(map[string]any{
				"mode":             "perceptual",
				"image_path_a":     pathA,
				"image_path_b":     pathB,
				"diff_on_mismatch": tc.val,
			}))
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("Expected success for %s, got %v", tc.name, res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]interface{}
			if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if result["status"] != "success" {
				t.Fatalf("Expected status=success, got %v", result["status"])
			}
			if diffImg, ok := result["diff_image"].(string); !ok || diffImg != "" {
				t.Errorf("Expected empty diff_image on success with diff_on_mismatch=%#v, got %v", tc.val, result["diff_image"])
			}
		})
	}

	// Issue #591: 不正な真偽値は画像読込より前に拒否する（比較を走らせない）
	t.Run("diff_on_mismatch maybe rejects before image load", func(t *testing.T) {
		res, err := compareDesignHandler(context.Background(), reqWithArgs(map[string]any{
			"mode":             "perceptual",
			"image_path_a":     "/nonexistent/a.png",
			"image_path_b":     "/nonexistent/b.png",
			"diff_on_mismatch": "maybe",
		}))
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		if !res.IsError {
			t.Fatal("Expected IsError for diff_on_mismatch=maybe")
		}
		got := res.Content[0].(mcp.TextContent).Text
		if !strings.Contains(got, "argument 'diff_on_mismatch' must be a boolean") {
			t.Errorf("Expected boolean error before image load, got %q", got)
		}
	})
}

// TestPerceptualDecodeErrorListsSupportedFormats verifies that perceptual-mode
// decode failures for unsupported image formats (e.g. SVG) include a hint
// about the supported formats (PNG, JPEG, GIF, WebP) in the error message, so callers
// can determine the corrective action (format conversion) without an extra
// round-trip (Issue #122).
func TestPerceptualDecodeErrorListsSupportedFormats(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "vrt-svg-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	svgPath := filepath.Join(tmpDir, "image.svg")
	if err := os.WriteFile(svgPath, []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" width="2" height="2"/>`), 0o644); err != nil {
		t.Fatalf("failed to write SVG file: %v", err)
	}
	pngPath := saveTempImage(t, tmpDir, "valid.png", generateSolidImage(10, 10, color.White))

	for _, c := range []struct {
		name         string
		pathA, pathB string
		wantMsg      string
	}{
		{"svg_as_image_A", svgPath, pngPath, "failed to decode image A"},
		{"svg_as_image_B", pngPath, svgPath, "failed to decode image B"},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "perceptual",
						"image_path_a": c.pathA,
						"image_path_b": c.pathB,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Fatalf("expected decode error, got content=%v", res.Content[0].(mcp.TextContent).Text)
			}
			got := res.Content[0].(mcp.TextContent).Text
			if !strings.Contains(got, c.wantMsg) {
				t.Errorf("expected error to contain %q, got %q", c.wantMsg, got)
			}
			if !strings.Contains(got, comparator.UnsupportedImageFormatHint) {
				t.Errorf("expected decode error to contain supported-format hint, got %q", got)
			}
		})
	}
}

// TestPerceptualDecodeError_CorruptImageOmitsFormatHint verifies that a
// corrupted/truncated PNG (image.ErrFormat ではない失敗、例: unexpected EOF)
// does NOT get the unsupported-format hint in perceptual mode. PNG/JPEG/GIF/WebP だが
// 破損・途中切れのファイルで「SVG and animated WebP are not supported」と読める文面が付くと、原因を
// 形式違いだと誤認するためである (Issue #122)。
func TestPerceptualDecodeError_CorruptImageOmitsFormatHint(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "vrt-corrupt-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// PNG シグネチャは有効だが途中で切れたファイル → image.Decode は
	// "unexpected EOF" を返し image.ErrFormat ではない。
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, generateSolidImage(4, 4, color.White)); err != nil {
		t.Fatalf("failed to encode PNG fixture: %v", err)
	}
	corruptPath := filepath.Join(tmpDir, "corrupt.png")
	if err := os.WriteFile(corruptPath, pngBuf.Bytes()[:20], 0o644); err != nil {
		t.Fatalf("failed to write corrupted PNG: %v", err)
	}
	pngPath := saveTempImage(t, tmpDir, "valid.png", generateSolidImage(10, 10, color.White))

	req := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Arguments: map[string]any{
				"mode":         "perceptual",
				"image_path_a": corruptPath,
				"image_path_b": pngPath,
			},
		},
	}
	res, err := compareDesignHandler(context.Background(), req)
	if err != nil {
		t.Fatalf("handler failed: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected decode error for corrupted PNG, got content=%v", res.Content[0].(mcp.TextContent).Text)
	}
	got := res.Content[0].(mcp.TextContent).Text
	if !strings.Contains(got, "failed to decode image A") {
		t.Errorf("expected decode error prefix, got %q", got)
	}
	if strings.Contains(got, comparator.UnsupportedImageFormatHint) {
		t.Errorf("expected no unsupported-format hint for a corrupted image, got %q", got)
	}
}

func testdataWebP(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join("testdata", name)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("missing WebP fixture %s: %v", path, err)
	}
	return path
}

func mustWebPChunk(t *testing.T, path, chunk string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !bytes.Contains(b, []byte(chunk)) {
		t.Fatalf("%s: expected %s chunk, got header %q", path, chunk, b[:min(len(b), 16)])
	}
}

// TestCompareDesign_WebP_VP8AndVP8L は静止画 WebP (lossy VP8 / lossless VP8L) を
// perceptual と strict に渡し、同一ファイル同士の比較がデコード成功することを確認する
// (Issue #232)。
func TestCompareDesign_WebP_VP8AndVP8L(t *testing.T) {
	vp8 := testdataWebP(t, "webp-vp8.webp")
	vp8l := testdataWebP(t, "webp-vp8l.webp")
	mustWebPChunk(t, vp8, "VP8 ")
	mustWebPChunk(t, vp8l, "VP8L")

	for _, tc := range []struct {
		name, path, mode string
	}{
		{"vp8_perceptual", vp8, "perceptual"},
		{"vp8_strict", vp8, "strict"},
		{"vp8l_perceptual", vp8l, "perceptual"},
		{"vp8l_strict", vp8l, "strict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         tc.mode,
						"image_path_a": tc.path,
						"image_path_b": tc.path,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("expected WebP decode success, got %s", res.Content[0].(mcp.TextContent).Text)
			}
			var result map[string]any
			if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result); err != nil {
				t.Fatalf("parse result: %v", err)
			}
			if result["status"] != "success" {
				t.Errorf("expected status=success for identical WebP, got %v", result["status"])
			}
		})
	}
}

// TestCompareDesignStructuredContent は成功時の CallToolResult に
// structuredContent が載り、フォールバックテキストの JSON と同値であることを検証する (Issue #228)。
func TestCompareDesignStructuredContent(t *testing.T) {
	figmaLayout := `[{"id":"1","name":"box","x":0,"y":0,"w":10,"h":10}]`
	webLayout := `[{"selector":"#box","x":0,"y":0,"w":10,"h":10}]`
	req := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Arguments: map[string]any{
				"mode":         "layout_tree",
				"figma_layout": figmaLayout,
				"web_layout":   webLayout,
			},
		},
	}
	res, err := compareDesignHandler(context.Background(), req)
	if err != nil {
		t.Fatalf("handler failed: %v", err)
	}
	if res.StructuredContent == nil {
		t.Fatal("expected StructuredContent on success result")
	}
	structured, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("failed to marshal StructuredContent: %v", err)
	}
	text := res.Content[0].(mcp.TextContent).Text
	var fromText, fromStructured map[string]interface{}
	if err := json.Unmarshal([]byte(text), &fromText); err != nil {
		t.Fatalf("failed to unmarshal text content: %v", err)
	}
	if err := json.Unmarshal(structured, &fromStructured); err != nil {
		t.Fatalf("failed to unmarshal StructuredContent: %v", err)
	}
	if fromStructured["status"] != fromText["status"] || fromStructured["mode"] != fromText["mode"] {
		t.Errorf("StructuredContent status/mode=%v/%v, text=%v/%v",
			fromStructured["status"], fromStructured["mode"], fromText["status"], fromText["mode"])
	}
}

// pngWithDeclaredSize は IHDR に width/height を宣言した最小 PNG（画素データなし）。
func pngWithDeclaredSize(width, height uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8
	ihdr[9] = 2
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

func encodePNGBytes(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("failed to encode PNG: %v", err)
	}
	return buf.Bytes()
}

// TestPerceptualPreDecodeSizeLimit verifies the perceptual handler rejects
// header-only PNGs whose IHDR exceeds the pre-decode limits (Issue #237 / #273).
func TestPerceptualPreDecodeSizeLimit(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "vrt-ihdr-limit-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	validPath := saveTempImage(t, tmpDir, "valid.png", generateSolidImage(10, 10, color.White))
	hugePath := filepath.Join(tmpDir, "huge.png")
	if err := os.WriteFile(hugePath, pngWithDeclaredSize(30001, 1), 0o644); err != nil {
		t.Fatalf("failed to write IHDR-only PNG: %v", err)
	}
	pixelsPath := filepath.Join(tmpDir, "pixels.png")
	if err := os.WriteFile(pixelsPath, pngWithDeclaredSize(8000, 7000), 0o644); err != nil {
		t.Fatalf("failed to write pixel-limit PNG: %v", err)
	}
	bombPath := filepath.Join(tmpDir, "bomb.png")
	if err := os.WriteFile(bombPath, pngWithRewrittenIHDR(t, encodePNGBytes(t, generateSolidImage(2, 2, color.White)), 40000, 40000), 0o644); err != nil {
		t.Fatalf("failed to write rewritten-IHDR PNG: %v", err)
	}

	for _, c := range []struct {
		name         string
		pathA, pathB string
		want         string
	}{
		// 8192 超の IHDR は resolveImageInput の CheckHeaderDimensions で弾く (Issue #287)。
		// エラー文面には入力パラメータ名 (image_path_a / image_path_b) が入り、A/B を区別できる。
		{"oversized_image_A", hugePath, validPath, "Perceptual mode input error: image_path_a is 30001x1; maximum supported dimension is 8192, resize the images before comparison"},
		{"oversized_image_B", validPath, hugePath, "Perceptual mode input error: image_path_b is 30001x1; maximum supported dimension is 8192, resize the images before comparison"},
		// 各辺は 8192 以内だが総画素超過は後段 ValidateImageSizeLimit (#237)。
		{"over_total_pixels_A", pixelsPath, validPath, "image A is 8000x7000 (56000000 pixels); maximum is 50000000 total pixels (per-side limit is 8192px), resize or crop the images before comparison"},
		{"bomb_ihdr_40000_A", bombPath, validPath, "Perceptual mode input error: image_path_a is 40000x40000; maximum supported dimension is 8192, resize the images before comparison"},
		{"bomb_ihdr_40000_B", validPath, bombPath, "Perceptual mode input error: image_path_b is 40000x40000; maximum supported dimension is 8192, resize the images before comparison"},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Arguments: map[string]any{
						"mode":         "perceptual",
						"image_path_a": c.pathA,
						"image_path_b": c.pathB,
					},
				},
			}
			res, err := compareDesignHandler(context.Background(), req)
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Fatalf("expected size-limit error, got content=%v", res.Content[0].(mcp.TextContent).Text)
			}
			got := res.Content[0].(mcp.TextContent).Text
			if got != c.want {
				t.Errorf("error message: got %q want %q", got, c.want)
			}
		})
	}
}

// TestCompareDesignToolAnnotations は compare_design が読み取り専用ヒントを
// 明示していることを確認する (Issue #326)。mcp-go のデフォルト
// (readOnly=false, destructive=true, idempotent=false, openWorld=true) のまま
// tools/list に流れると、クライアントが毎回承認を要求したり読み取り専用
// モードで除外したりするため。
func TestCompareDesignToolAnnotations(t *testing.T) {
	tool := newCompareDesignTool()
	if tool.Name != "compare_design" {
		t.Fatalf("tool name = %q, want compare_design", tool.Name)
	}
	ann := tool.Annotations
	if ann.Title != "Compare Figma design with web implementation" {
		t.Errorf("Annotations.Title = %q, want %q", ann.Title, "Compare Figma design with web implementation")
	}
	assertBoolPtr(t, "ReadOnlyHint", ann.ReadOnlyHint, true)
	assertBoolPtr(t, "DestructiveHint", ann.DestructiveHint, false)
	assertBoolPtr(t, "IdempotentHint", ann.IdempotentHint, true)
	assertBoolPtr(t, "OpenWorldHint", ann.OpenWorldHint, false)
}

func assertBoolPtr(t *testing.T, name string, got *bool, want bool) {
	t.Helper()
	if got == nil {
		t.Errorf("Annotations.%s is nil, want %v", name, want)
		return
	}
	if *got != want {
		t.Errorf("Annotations.%s = %v, want %v", name, *got, want)
	}
}

// TestModeParamSupportMatchesToolSchema は newCompareDesignTool の
// InputSchema.Properties（mode を除く）と modeParamSupport のキー集合が
// 一致することを確認する (Issue #685)。片方だけ更新すると、スキーマにだけ
// あるパラメータは全モードで "not recognized" になり、マップにだけある
// パラメータはクライアントから送れない。あわせて Required は mode のみ
// であることも確認する (Issue #935)。
func TestModeParamSupportMatchesToolSchema(t *testing.T) {
	tool := newCompareDesignTool()
	props := tool.InputSchema.Properties

	if len(tool.InputSchema.Required) != 1 || tool.InputSchema.Required[0] != "mode" {
		t.Errorf("InputSchema.Required = %v, want [mode] only", tool.InputSchema.Required)
	}

	for key := range props {
		if key == "mode" {
			continue
		}
		if _, ok := modeParamSupport[key]; !ok {
			t.Errorf("schema property %q is not in modeParamSupport", key)
		}
	}
	for key := range modeParamSupport {
		if _, ok := props[key]; !ok {
			t.Errorf("modeParamSupport key %q is not in tool schema Properties", key)
		}
	}
}

// TestCompareDesignToolSchemaAllowsArrays は Issue #1819: figma_layout /
// web_layout / ignore_nodes / ignore_region が string 単一型ではなく
// string または配列の anyOf として宣言されることを確認する。
func TestCompareDesignToolSchemaAllowsArrays(t *testing.T) {
	b, err := json.Marshal(newCompareDesignTool())
	if err != nil {
		t.Fatalf("marshal tool: %v", err)
	}
	var tool struct {
		InputSchema struct {
			Properties map[string]map[string]any `json:"properties"`
		} `json:"inputSchema"`
	}
	if err := json.Unmarshal(b, &tool); err != nil {
		t.Fatalf("unmarshal tool: %v", err)
	}

	cases := map[string]string{
		"figma_layout":  "object",
		"web_layout":    "object",
		"ignore_nodes":  "string",
		"ignore_region": "string",
	}
	for name, itemType := range cases {
		schema, ok := tool.InputSchema.Properties[name]
		if !ok {
			t.Errorf("InputSchema.Properties missing %q", name)
			continue
		}
		if got, exists := schema["type"]; exists {
			t.Errorf("InputSchema.Properties[%q][\"type\"] = %v, want no single type", name, got)
		}
		raw, ok := schema["anyOf"].([]any)
		if !ok {
			t.Errorf("InputSchema.Properties[%q][\"anyOf\"] has type %T, want array", name, schema["anyOf"])
			continue
		}
		var sawString, sawArray bool
		for _, branchRaw := range raw {
			branch, ok := branchRaw.(map[string]any)
			if !ok {
				t.Errorf("InputSchema.Properties[%q] anyOf branch has type %T, want object", name, branchRaw)
				continue
			}
			switch branch["type"] {
			case "string":
				sawString = true
			case "array":
				items, ok := branch["items"].(map[string]any)
				if !ok {
					t.Errorf("InputSchema.Properties[%q] array branch items has type %T, want object", name, branch["items"])
					continue
				}
				if got := items["type"]; got != itemType {
					t.Errorf("InputSchema.Properties[%q] array items type = %v, want %q", name, got, itemType)
				}
				sawArray = true
			}
		}
		if !sawString || !sawArray {
			t.Errorf("InputSchema.Properties[%q] anyOf = %v, want string and array branches", name, raw)
		}
	}
}

// TestPiExtensionSchemaMatchesToolSchema は Pi 拡張スキーマ
// (extensions/design-compare/index.ts) の parameters: Type.Object({...}) と
// newCompareDesignTool の InputSchema.Properties のキー集合が一致することを
// 確認する (Issue #1665)。Pi は TS スキーマで引数を検証するため、Go 側にだけ
// パラメータを追加すると Pi 経由では渡せなくなる。
func TestPiExtensionSchemaMatchesToolSchema(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("extensions", "design-compare", "index.ts"))
	if err != nil {
		t.Fatalf("read Pi extension schema: %v", err)
	}
	src := string(b)

	const start = "parameters: Type.Object({"
	startIdx := strings.Index(src, start)
	if startIdx < 0 {
		t.Fatalf("Pi extension schema: %q not found", start)
	}
	rest := src[startIdx+len(start):]
	endIdx := strings.Index(rest, "\n    }),")
	if endIdx < 0 {
		t.Fatal("Pi extension schema: closing \"    }),\" not found")
	}
	block := rest[:endIdx]

	keyRE := regexp.MustCompile(`(?m)^      ([a-z0-9_]+): Type\.`)
	piKeys := map[string]bool{}
	for _, m := range keyRE.FindAllStringSubmatch(block, -1) {
		piKeys[m[1]] = true
	}
	if len(piKeys) == 0 {
		t.Fatal("Pi extension schema: no parameter keys found")
	}

	props := newCompareDesignTool().InputSchema.Properties
	for key := range props {
		if !piKeys[key] {
			t.Errorf("tool schema property %q is not in Pi extension schema", key)
		}
	}
	for key := range piKeys {
		if _, ok := props[key]; !ok {
			t.Errorf("Pi extension schema key %q is not in tool schema Properties", key)
		}
	}
}

// TestIntegerParamsSchemaType は Issue #931: max_details / max_diff_pixels が
// integer 型で宣言され、小数を送れないスキーマであることを固定する。
func TestIntegerParamsSchemaType(t *testing.T) {
	props := newCompareDesignTool().InputSchema.Properties
	for _, param := range []string{"max_details", "max_diff_pixels", "max_diff_cells"} {
		raw, ok := props[param]
		if !ok {
			t.Errorf("InputSchema.Properties missing %q", param)
			continue
		}
		schema, ok := raw.(map[string]any)
		if !ok {
			t.Errorf("InputSchema.Properties[%q] has type %T, want map[string]any", param, raw)
			continue
		}
		if got := schema["type"]; got != "integer" {
			t.Errorf("InputSchema.Properties[%q][\"type\"] = %v, want \"integer\"", param, got)
		}
	}
}

// TestImageParamDescriptionsStateFormatsAndSizeLimit は 4 つの画像パラメータの
// 説明文に、対応フォーマット・各辺 8192px 上限・base64 の data URI 受け付けが
// 明記されていることを確認する (Issue #887)。説明文は tools/list でモデルに渡る
// 唯一の仕様書なので、どれか 1 つが欠けるとエージェントは未対応形式や上限超の
// 画像をそのまま渡してしまう。同じ文言は Pi 拡張スキーマ
// (extensions/design-compare/index.ts) にも重複しており、そちらは
// extensions/design-compare/mcp-client.test.ts で固定している。
func TestImageParamDescriptionsStateFormatsAndSizeLimit(t *testing.T) {
	const formats = "Supported formats: PNG / JPEG / GIF / WebP (still images; animated WebP is not supported)"
	const sizeLimit = "Each side must be at most 8192px; larger images are rejected without resizing"
	const dataURI = "data URI"

	cases := []struct {
		param    string
		wantsURI bool
	}{
		{param: "image_path_a"},
		{param: "image_path_b"},
		{param: "image_a_base64", wantsURI: true},
		{param: "image_b_base64", wantsURI: true},
	}

	props := newCompareDesignTool().InputSchema.Properties
	for _, tc := range cases {
		raw, ok := props[tc.param]
		if !ok {
			t.Errorf("InputSchema.Properties missing %q", tc.param)
			continue
		}
		// mcp-go v0.55.1 の ToolInputSchema.Properties は map[string]any で、
		// WithString は map[string]any{"type", "description"} を格納する。
		schema, ok := raw.(map[string]any)
		if !ok {
			t.Errorf("InputSchema.Properties[%q] has type %T, want map[string]any", tc.param, raw)
			continue
		}
		desc, ok := schema["description"].(string)
		if !ok {
			t.Errorf("InputSchema.Properties[%q][\"description\"] has type %T, want string", tc.param, schema["description"])
			continue
		}

		wants := []string{formats, sizeLimit}
		if tc.wantsURI {
			wants = append(wants, dataURI)
		}
		for _, want := range wants {
			if !strings.Contains(desc, want) {
				t.Errorf("%s description missing %q; got %q", tc.param, want, desc)
			}
		}
	}
}

// TestLayoutParamDescriptionsStateSizeLimit は 4 つのレイアウトパラメータの
// 説明文に maxLayoutJSONBytes の上限が明記されていることを確認する (Issue #1390)。
// 同じ文言は Pi 拡張スキーマにも重複しており、そちらは
// extensions/design-compare/mcp-client.test.ts で固定している。
func TestLayoutParamDescriptionsStateSizeLimit(t *testing.T) {
	want := fmt.Sprintf("The layout JSON must be at most %d MiB (%d bytes); larger input is rejected", maxLayoutJSONBytes>>20, maxLayoutJSONBytes)

	props := newCompareDesignTool().InputSchema.Properties
	for _, param := range []string{"figma_layout", "web_layout", "figma_layout_path", "web_layout_path"} {
		raw, ok := props[param]
		if !ok {
			t.Errorf("InputSchema.Properties missing %q", param)
			continue
		}
		schema, ok := raw.(map[string]any)
		if !ok {
			t.Errorf("InputSchema.Properties[%q] has type %T, want map[string]any", param, raw)
			continue
		}
		desc, ok := schema["description"].(string)
		if !ok {
			t.Errorf("InputSchema.Properties[%q][\"description\"] has type %T, want string", param, schema["description"])
			continue
		}
		if !strings.Contains(desc, want) {
			t.Errorf("%s description missing %q; got %q", param, want, desc)
		}
	}
}

// TestMCPInitializeIncludesModeInstructions は initialize 応答の instructions に
// モード使い分け指針が含まれることを確認する (Issue #243)。
func TestMCPInitializeIncludesModeInstructions(t *testing.T) {
	c, err := client.NewInProcessClient(newDesignCompareMCPServer())
	if err != nil {
		t.Fatalf("NewInProcessClient: %v", err)
	}
	if err := c.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	initRequest := mcp.InitializeRequest{}
	initRequest.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initRequest.Params.ClientInfo = mcp.Implementation{Name: "test-client", Version: "1.0.0"}
	result, err := c.Initialize(t.Context(), initRequest)
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	for _, want := range []string{
		"layout_tree",
		"perceptual",
		"strict",
		"identical pixel dimensions",
		"98%",
		"pass_rate",
		"min_match",
	} {
		if !strings.Contains(result.Instructions, want) {
			t.Errorf("initialize instructions missing %q; got %q", want, result.Instructions)
		}
	}
}

// TestResolveImagePair は perceptual / strict が共有する画像入力解決が
// 抽出前と同じ文面を返すことを確認する (Issue #892)。
func TestResolveImagePair(t *testing.T) {
	tmpDir := t.TempDir()
	pathA := saveTempImage(t, tmpDir, "a.png", generateSolidImage(8, 8, color.White))
	pathB := saveTempImage(t, tmpDir, "b.png", generateSolidImage(8, 8, color.Black))
	wantA, err := os.ReadFile(pathA)
	if err != nil {
		t.Fatalf("read A: %v", err)
	}
	wantB, err := os.ReadFile(pathB)
	if err != nil {
		t.Fatalf("read B: %v", err)
	}

	for _, label := range []string{"Perceptual", "Strict"} {
		t.Run(label, func(t *testing.T) {
			// 正常系: path 入力のバイト列をそのまま返す。
			a, b, err := resolveImagePair(reqWithArgs(map[string]any{
				"image_path_a": pathA,
				"image_path_b": pathB,
			}), label)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !bytes.Equal(a, wantA) {
				t.Errorf("A bytes mismatch")
			}
			if !bytes.Equal(b, wantB) {
				t.Errorf("B bytes mismatch")
			}

			// resolveImageInput の失敗は "<label> mode input error: " 接頭辞つき。
			cases := []struct {
				name string
				args map[string]any
				want string
			}{
				{"both_a", map[string]any{"image_path_a": pathA, "image_a_base64": "eA==", "image_path_b": pathB},
					label + " mode input error: only one of image_path_a and image_a_base64 can be specified"},
				{"both_b", map[string]any{"image_path_a": pathA, "image_path_b": pathB, "image_b_base64": "eA=="},
					label + " mode input error: only one of image_path_b and image_b_base64 can be specified"},
				{"missing_a", map[string]any{"image_path_b": pathB},
					label + " mode input error: either image_path_a or image_a_base64 is required (an empty string is treated as not specified)"},
				{"missing_b", map[string]any{"image_path_a": pathA},
					label + " mode input error: either image_path_b or image_b_base64 is required (an empty string is treated as not specified)"},
				// stringArg の型エラーは従来どおり接頭辞なし。
				{"non_string_a", map[string]any{"image_path_a": 123, "image_path_b": pathB},
					"argument 'image_path_a' must be a string"},
				{"non_string_b_base64", map[string]any{"image_path_a": pathA, "image_b_base64": 123},
					"argument 'image_b_base64' must be a string"},
			}
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					_, _, err := resolveImagePair(reqWithArgs(c.args), label)
					if err == nil {
						t.Fatalf("expected error, got nil")
					}
					if err.Error() != c.want {
						t.Errorf("error: got %q want %q", err.Error(), c.want)
					}
				})
			}
		})
	}
}

// TestEmptyStringInputErrorsDistinguished は、未指定と明示的な空文字を区別する
// (Issue #981)。解決関数単体では両方が "" のため必須エラーへ空文字の扱いを明記し、
// ハンドラ経路ではキーが存在するのに空文字の入力名を主語にしたエラーへ分岐する。
func TestEmptyStringInputErrorsDistinguished(t *testing.T) {
	if _, err := resolveImageInput("", "", "image_path_a", "image_a_base64"); err == nil ||
		err.Error() != "either image_path_a or image_a_base64 is required (an empty string is treated as not specified)" {
		t.Errorf("resolveImageInput empty: got %v", err)
	}
	if _, err := resolveLayoutInput("", "", "figma_layout", "figma_layout_path"); err == nil ||
		err.Error() != "either figma_layout or figma_layout_path is required (an empty string is treated as not specified)" {
		t.Errorf("resolveLayoutInput empty: got %v", err)
	}

	tmpDir := t.TempDir()
	pathA := saveTempImage(t, tmpDir, "a.png", generateSolidImage(8, 8, color.White))
	pathB := saveTempImage(t, tmpDir, "b.png", generateSolidImage(8, 8, color.Black))

	pairCases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"empty_base64_a", map[string]any{"image_a_base64": "", "image_path_b": pathB},
			"Perceptual mode input error: argument 'image_a_base64' is empty; capture the screenshot again or use image_path_a"},
		{"empty_both_a_path_first", map[string]any{"image_path_a": "", "image_a_base64": "", "image_path_b": pathB},
			"Perceptual mode input error: argument 'image_path_a' is empty; provide a valid file path or use image_a_base64"},
		{"empty_path_b", map[string]any{"image_path_a": pathA, "image_path_b": ""},
			"Perceptual mode input error: argument 'image_path_b' is empty; provide a valid file path or use image_b_base64"},
	}
	for _, c := range pairCases {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := resolveImagePair(reqWithArgs(c.args), "Perceptual")
			if err == nil || err.Error() != c.want {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}

	// 片方が空文字でも他方が有効なら従来どおり解決する。
	a, _, err := resolveImagePair(reqWithArgs(map[string]any{
		"image_path_a": pathA, "image_a_base64": "", "image_path_b": pathB,
	}), "Perceptual")
	if err != nil {
		t.Fatalf("valid path with empty base64: %v", err)
	}
	if wantA, _ := os.ReadFile(pathA); !bytes.Equal(a, wantA) {
		t.Error("A bytes mismatch")
	}

	web := `[{"selector":".a","x":0,"y":0,"w":10,"h":10}]`
	// レイアウトでも、片方が空文字で他方が有効なら通常どおり解決する。
	figmaPath := filepath.Join(tmpDir, "figma.json")
	if err := os.WriteFile(figmaPath, []byte(`[{"id":"1","name":"a","x":0,"y":0,"w":10,"h":10}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := compareDesignHandler(context.Background(), reqWithArgs(map[string]any{
		"mode": "layout_tree", "figma_layout": "", "figma_layout_path": figmaPath, "web_layout": web,
	}))
	if err != nil {
		t.Fatalf("handler failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("valid path with empty inline layout: got %q", res.Content[0].(mcp.TextContent).Text)
	}

	handlerCases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"handler_empty_figma_layout", map[string]any{"mode": "layout_tree", "figma_layout": "", "web_layout": web},
			"Layout tree mode input error: argument 'figma_layout' is empty; provide a non-empty JSON array string or use figma_layout_path"},
		{"handler_empty_web_path", map[string]any{"mode": "layout_integrity", "web_layout_path": ""},
			"Layout integrity mode input error: argument 'web_layout_path' is empty; provide a valid file path or use web_layout"},
		{"handler_empty_image_b_base64", map[string]any{"mode": "perceptual", "image_path_a": pathA, "image_b_base64": ""},
			"Perceptual mode input error: argument 'image_b_base64' is empty; capture the screenshot again or use image_path_b"},
	}
	for _, c := range handlerCases {
		t.Run(c.name, func(t *testing.T) {
			res, err := compareDesignHandler(context.Background(), reqWithArgs(c.args))
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			if !res.IsError {
				t.Fatal("expected IsError")
			}
			if got := res.Content[0].(mcp.TextContent).Text; got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// TestLayoutTreeAbsoluteTolerancePxHandler は absolute_tolerance_px の配線を固定する:
// 親なしペアの 2.0px 差は px 許容差で一致し、実効値が応答へ echo される。
// 未指定時は threshold の値が px として使われ（既定 threshold=0.15 では従来の
// 0.15px）、負値はエラー、layout_tree 以外ではモード非対応エラーになる。
func TestLayoutTreeAbsoluteTolerancePxHandler(t *testing.T) {
	figmaLayout := `[{"id":"1","name":"cta","x":10,"y":0,"w":100,"h":50}]`
	webLayout := `[{"selector":"cta","x":12,"y":0,"w":100,"h":50}]`

	call := func(args map[string]any) *mcp.CallToolResult {
		t.Helper()
		res, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Arguments: args},
		})
		if err != nil {
			t.Fatalf("handler failed: %v", err)
		}
		return res
	}
	decode := func(res *mcp.CallToolResult) map[string]any {
		t.Helper()
		var result map[string]any
		if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result); err != nil {
			t.Fatalf("result is not JSON: %v (%q)", err, res.Content[0].(mcp.TextContent).Text)
		}
		return result
	}
	base := func() map[string]any {
		return map[string]any{"mode": "layout_tree", "figma_layout": figmaLayout, "web_layout": webLayout}
	}

	t.Run("explicit_px_tolerance_matches_and_echoes", func(t *testing.T) {
		args := base()
		args["absolute_tolerance_px"] = 2.5
		result := decode(call(args))
		if result["status"] != "success" {
			t.Errorf("2.0px diff with absolute_tolerance_px=2.5 should succeed, got %v", result["status"])
		}
		if got := result["absolute_tolerance_px"]; got != 2.5 {
			t.Errorf("echoed absolute_tolerance_px=%v, want 2.5", got)
		}
		if got := result["effective_threshold"]; got != 0.15 {
			t.Errorf("effective_threshold=%v, want default 0.15", got)
		}
	})

	t.Run("omitted_falls_back_to_threshold_as_px", func(t *testing.T) {
		result := decode(call(base()))
		if result["status"] != "mismatch" {
			t.Errorf("2.0px diff without absolute_tolerance_px should mismatch, got %v", result["status"])
		}
		if got := result["absolute_tolerance_px"]; got != 0.15 {
			t.Errorf("echoed absolute_tolerance_px=%v, want 0.15 (default threshold as px)", got)
		}

		args := base()
		args["threshold"] = 0.05
		result = decode(call(args))
		if got := result["absolute_tolerance_px"]; got != 0.05 {
			t.Errorf("echoed absolute_tolerance_px=%v, want 0.05 (explicit threshold as px)", got)
		}
	})

	t.Run("negative_rejected", func(t *testing.T) {
		args := base()
		args["absolute_tolerance_px"] = -1.0
		res := call(args)
		if !res.IsError {
			t.Fatalf("negative absolute_tolerance_px should be an error, got %q", res.Content[0].(mcp.TextContent).Text)
		}
		if got := res.Content[0].(mcp.TextContent).Text; !strings.Contains(got, "absolute_tolerance_px for layout_tree mode must be >= 0") {
			t.Errorf("error should state the >= 0 constraint, got %q", got)
		}
	})

	t.Run("unsupported_in_other_mode", func(t *testing.T) {
		res := call(map[string]any{"mode": "strict", "absolute_tolerance_px": 2.5})
		if !res.IsError {
			t.Fatalf("absolute_tolerance_px in strict mode should be an error, got %q", res.Content[0].(mcp.TextContent).Text)
		}
		if got := res.Content[0].(mcp.TextContent).Text; !strings.Contains(got, "parameter 'absolute_tolerance_px' is not supported in mode 'strict'") {
			t.Errorf("error should name the unsupported mode, got %q", got)
		}
	})
}

func TestLayoutIntegrity_UncheckedReason(t *testing.T) {
	cases := []struct {
		name       string
		args       map[string]any
		wantStatus string
		wantReason string
	}{
		{"zero geometry only", map[string]any{"web_layout": `[{"selector":"#a","x":0,"y":0,"w":0,"h":0}]`}, "mismatch", "no_non_zero_geometry"},
		{"empty web_layout", map[string]any{"web_layout": `[]`}, "mismatch", "empty_web_layout"},
		{"all ignored", map[string]any{"web_layout": `[{"selector":"#a","x":0,"y":0,"w":10,"h":10}]`, "ignore_nodes": "#a"}, "skipped", "all_nodes_ignored"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.args["mode"] = "layout_integrity"
			res, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: tc.args}})
			if err != nil {
				t.Fatalf("handler failed: %v", err)
			}
			var result map[string]interface{}
			json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
			if result["status"] != tc.wantStatus {
				t.Errorf("status=%v want %s", result["status"], tc.wantStatus)
			}
			if result["issue_count"] != float64(0) {
				t.Errorf("issue_count=%v want 0", result["issue_count"])
			}
			if result["unchecked_reason"] != tc.wantReason {
				t.Errorf("unchecked_reason=%v want %s", result["unchecked_reason"], tc.wantReason)
			}
		})
	}

	t.Run("success has no reason", func(t *testing.T) {
		res, _ := compareDesignHandler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: map[string]any{
			"mode": "layout_integrity", "web_layout": `[{"selector":"#a","x":0,"y":0,"w":10,"h":10}]`,
		}}})
		var result map[string]interface{}
		json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result)
		if _, ok := result["unchecked_reason"]; ok || result["status"] != "success" {
			t.Errorf("unexpected: %v", result)
		}
	})
}

func TestCompareDesignHandlerEmptyMode(t *testing.T) {
	req := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Arguments: map[string]any{"mode": ""},
		},
	}
	res, err := compareDesignHandler(context.Background(), req)
	if err != nil {
		t.Fatalf("handler failed: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error for empty mode")
	}
	got := res.Content[0].(mcp.TextContent).Text
	if !strings.Contains(got, "mode is empty") || !strings.Contains(got, "layout_integrity") {
		t.Errorf("expected empty mode guidance listing valid modes, got %q", got)
	}
	if strings.Contains(got, "Unknown") {
		t.Errorf("empty mode must not be reported as Unknown, got %q", got)
	}
}

// Issue #1615: 一致率がちょうど x.xx5 になるケースで、表示 match_rate と
// 合否判定・details の丸めが食い違わないことを確認する。
func TestStrictMatchRateDisplayMatchesJudgement(t *testing.T) {
	dir := t.TempDir()

	imgA := generateSolidImage(40, 40, color.White)
	imgB := generateSolidImage(40, 40, color.Black)
	// 左上 5x10 = 50px だけ一致させ、一致率を 50/1600 = 3.125% にする。
	draw.Draw(imgB.(*image.RGBA), image.Rect(0, 0, 5, 10), &image.Uniform{color.White}, image.Point{}, draw.Src)

	pathA := saveTempImage(t, dir, "a.png", imgA)
	pathB := saveTempImage(t, dir, "b.png", imgB)

	req := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Arguments: map[string]any{
				"mode":            "strict",
				"image_path_a":    pathA,
				"image_path_b":    pathB,
				"min_match":       3.13,
				"max_diff_pixels": 2000,
			},
		},
	}
	res, err := compareDesignHandler(context.Background(), req)
	if err != nil {
		t.Fatalf("handler failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %v", res.Content[0].(mcp.TextContent).Text)
	}

	var result map[string]interface{}
	if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &result); err != nil {
		t.Fatalf("failed to parse response: %v", err)
	}
	if result["status"] != "success" {
		t.Errorf("expected status=success, got %v", result["status"])
	}
	if result["match_rate"] != "3.13%" {
		t.Errorf("expected match_rate=3.13%%, got %v", result["match_rate"])
	}
	rawDetails, _ := json.Marshal(result["details"])
	details := string(rawDetails)
	if strings.Contains(details, "3.12%") {
		t.Errorf("details must not contain 3.12%%, got %s", details)
	}
	if !strings.Contains(details, "3.13%") {
		t.Errorf("details must contain 3.13%%, got %s", details)
	}
}
