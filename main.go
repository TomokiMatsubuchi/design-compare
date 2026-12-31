package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"log"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"design-compare/comparator"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func main() {
	// 引数付き起動は MCP ハンドシェイクなしのワンショット比較。
	// 引数なしは従来どおり stdio MCP サーバー（既存クライアント互換）。
	if useCLI(os.Args) {
		os.Exit(runCLI(os.Args[1:]))
	}

	s := newDesignCompareMCPServer()

	// stdio経由でMCPサーバーを起動
	log.Println("design-compare MCP server starting...")
	if err := server.ServeStdio(s); err != nil {
		log.Fatalf("Server error: %v", err)
	}
}

// version は MCP serverInfo と CLI --version の共通の版番号。
// release.yml がリリース時に package.json と同じ値へ書き換える。
const version = "1.0.24"

// mcpInstructions は initialize 応答の instructions に載せ、ツール説明だけを
// 読むクライアントが strict でサイズ不一致エラーを起こしにくいようにする。
const mcpInstructions = `layout_tree compares DOM/coordinate structure (Figma vs Web).
perceptual is a coarse layout image comparison that still works when image sizes differ.
strict is a pixel comparison that requires identical pixel dimensions; do not use it when sizes differ (use perceptual).
layout_integrity checks Web DOM overflow at a CSS viewport without Figma (default iPad portrait 768x1024).
The default pass line is 98% (pass_rate for layout_tree, min_match for perceptual).`

// newDesignCompareMCPServer は compare_design ツール付きの MCP サーバーを作る。
func newDesignCompareMCPServer() *server.MCPServer {
	s := server.NewMCPServer("design-compare", version,
		server.WithInstructions(mcpInstructions),
	)

	s.AddTool(newCompareDesignTool(), compareDesignHandler)
	return s
}

// stringOrArraySchema は string と配列 (items の type は itemType) の
// どちらも受け付けるプロパティを宣言する PropertyOption を返す。
func stringOrArraySchema(itemType string) mcp.PropertyOption {
	return func(schema map[string]any) {
		schema["anyOf"] = []map[string]any{
			{"type": "string"},
			{"type": "array", "items": map[string]any{"type": itemType}},
		}
	}
}

// newCompareDesignTool は compare_design のツール定義を返す。
// ローカル入力を読んで比較結果 JSON を返す読み取り専用ツールのため、
// mcp-go のデフォルト（destructive=true 等）ではなく read-only 系ヒントを明示する。
//
// パラメータ説明は Pi 拡張スキーマ (extensions/design-compare/index.ts) にも
// 重複している。Pi 経由の呼び出しではモデルは Go 側の mcp.Description を読めない
// ため、ヒントを追加・変更したら両方を揃えること。
func newCompareDesignTool() mcp.Tool {
	// compare_design ツール定義 (4つの決定論的検証モードをサポート。LLM等の非決定性AIは不使用)
	return mcp.NewTool("compare_design",
		mcp.WithDescription("Compare designs against implementations using four deterministic modes: 'layout_tree' (structural data), 'perceptual' (macro-layout image match), 'strict' (exact pixel match), or 'layout_integrity' (web layout breakage at a CSS viewport without Figma; default iPad portrait 768x1024, landscape via viewport_preset=ipad_landscape)."),
		mcp.WithTitleAnnotation("Compare Figma design with web implementation"),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("mode",
			mcp.Required(),
			mcp.Enum("layout_tree", "perceptual", "strict", "layout_integrity"),
			mcp.Description("Comparison mode: 'layout_tree' (DOM/Figma hierarchy comparison), 'perceptual' (aHash image template check; works when image sizes differ), 'strict' (pixelmatch VRT; both images must have identical pixel dimensions), or 'layout_integrity' (detect horizontal viewport overflow and parent overflow from Web bounding boxes only; default iPad portrait 768x1024 CSS px)"),
		),
		mcp.WithString("image_path_a",
			mcp.Description("Path to reference image A (required for 'perceptual' and 'strict' modes unless image_a_base64 is given; mutually exclusive with image_a_base64). Supported formats: PNG / JPEG / GIF / WebP (still images; animated WebP is not supported). Note: files are read from the server's local filesystem with the server process's privileges, so only pass paths from trusted callers. Each side must be at most 8192px; larger images are rejected without resizing"),
		),
		mcp.WithString("image_path_b",
			mcp.Description("Path to target image B (required for 'perceptual' and 'strict' modes unless image_b_base64 is given; mutually exclusive with image_b_base64). Supported formats: PNG / JPEG / GIF / WebP (still images; animated WebP is not supported). Note: files are read from the server's local filesystem with the server process's privileges, so only pass paths from trusted callers. Each side must be at most 8192px; larger images are rejected without resizing"),
		),
		mcp.WithString("image_a_base64",
			mcp.Description("Base64-encoded reference image A (for 'perceptual' and 'strict' modes; mutually exclusive with image_path_a). Supported formats: PNG / JPEG / GIF / WebP (still images; animated WebP is not supported). Also accepts a data URI form ('data:<mime>;base64,...'), as returned by screenshot tools or this tool's diff_image; the prefix is stripped before decoding. ASCII whitespace (newlines, spaces, tabs) in the base64 payload is ignored so MIME-wrapped copies decode. Standard base64 alphabet only; padding ('=') may be omitted. Each side must be at most 8192px; larger images are rejected without resizing"),
		),
		mcp.WithString("image_b_base64",
			mcp.Description("Base64-encoded target image B (for 'perceptual' and 'strict' modes; mutually exclusive with image_path_b). Supported formats: PNG / JPEG / GIF / WebP (still images; animated WebP is not supported). Also accepts a data URI form ('data:<mime>;base64,...'), as returned by screenshot tools or this tool's diff_image; the prefix is stripped before decoding. ASCII whitespace (newlines, spaces, tabs) in the base64 payload is ignored so MIME-wrapped copies decode. Standard base64 alphabet only; padding ('=') may be omitted. Each side must be at most 8192px; larger images are rejected without resizing"),
		),
		mcp.WithAny("figma_layout",
			stringOrArraySchema("object"),
			mcp.Description("JSON string representing Figma node list metadata (required for 'layout_tree' mode unless figma_layout_path is given; mutually exclusive with figma_layout_path). In layout_tree, a native JSON array is also accepted and marshaled to the same string form. A single JSON object is not accepted; wrap the nodes in [...]. The layout JSON must be at most 32 MiB (33554432 bytes); larger input is rejected. e.g. [{\"id\":\"1\",\"name\":\"card\",\"x\":0,\"y\":0,\"w\":400,\"h\":300},{\"id\":\"2\",\"name\":\"button\",\"x\":100,\"y\":100,\"w\":200,\"h\":50,\"parent\":\"1\"}]"),
		),
		mcp.WithAny("web_layout",
			stringOrArraySchema("object"),
			mcp.Description("JSON string representing Web DOM node list layout (required for 'layout_tree' and 'layout_integrity' modes unless web_layout_path is given; mutually exclusive with web_layout_path). In layout_tree and layout_integrity, a native JSON array is also accepted and marshaled to the same string form. A single JSON object is not accepted; wrap the nodes in [...]. The layout JSON must be at most 32 MiB (33554432 bytes); larger input is rejected. e.g. [{\"selector\":\"#card\",\"x\":0,\"y\":0,\"w\":400,\"h\":300},{\"selector\":\"#card button.primary\",\"x\":100,\"y\":100,\"w\":200,\"h\":50,\"parent\":\"#card\"}]"),
		),
		mcp.WithString("figma_layout_path",
			mcp.Description("Path to a JSON file containing the Figma node list metadata (alternative to figma_layout for 'layout_tree' mode; mutually exclusive with figma_layout). The file content is a JSON array like [{\"id\":\"1\",\"name\":\"card\",\"x\":0,\"y\":0,\"w\":400,\"h\":300},{\"id\":\"2\",\"name\":\"button\",\"x\":100,\"y\":100,\"w\":200,\"h\":50,\"parent\":\"1\"}]. Note: files are read from the server's local filesystem with the server process's privileges, so only pass paths from trusted callers. The layout JSON must be at most 32 MiB (33554432 bytes); larger input is rejected"),
		),
		mcp.WithString("web_layout_path",
			mcp.Description("Path to a JSON file containing the Web DOM node list layout (alternative to web_layout for 'layout_tree' and 'layout_integrity' modes; mutually exclusive with web_layout). The file content is a JSON array like [{\"selector\":\"#card\",\"x\":0,\"y\":0,\"w\":400,\"h\":300},{\"selector\":\"#card button.primary\",\"x\":100,\"y\":100,\"w\":200,\"h\":50,\"parent\":\"#card\"}]. Note: files are read from the server's local filesystem with the server process's privileges, so only pass paths from trusted callers. The layout JSON must be at most 32 MiB (33554432 bytes); larger input is rejected"),
		),
		mcp.WithString("viewport_preset",
			mcp.Description("Named CSS viewport for 'layout_integrity' only: 'ipad_portrait' (768x1024, default) or 'ipad_landscape' (1024x768); passing it in another mode is rejected as an unsupported parameter. Optional viewport_width / viewport_height override the preset size (must be greater than 0)"),
			mcp.Enum("ipad_portrait", "ipad_landscape"),
		),
		mcp.WithNumber("viewport_width",
			mcp.Description("CSS pixel viewport width for 'layout_integrity' only (default 768, iPad portrait); passing it in another mode is rejected as an unsupported parameter. Must be greater than 0. Combined with viewport_preset, an explicit value overrides the preset width"),
		),
		mcp.WithNumber("viewport_height",
			mcp.Description("CSS pixel viewport height for 'layout_integrity' only (default 1024, iPad portrait); passing it in another mode is rejected as an unsupported parameter. Must be greater than 0. Combined with viewport_preset, an explicit value overrides the preset height"),
		),
		mcp.WithAny("ignore_nodes",
			stringOrArraySchema("string"),
			mcp.Description("Comma-separated list of Figma Node IDs, Figma Node Names, or Web Selectors to ignore (for 'layout_tree' and 'layout_integrity' modes). A JSON array of strings (e.g. [\"#ad-banner\",\".cookie\"]) is also accepted and joined the same way; non-string, non-array values are rejected. In 'layout_integrity' only Web selectors apply. An entry ending with '*' matches by prefix (e.g. '.ad-*' matches '.ad-banner', 'Icon/*' matches 'Icon/Home'), so naming-convention groups can be excluded without enumerating every element; a prefix entry that matches no node is reported in 'unmatched_ignores'. Exact entries starting with '.' or '#' distinguish selector kinds ('#card' matches only '#card', not 'card' or '.card'); entries without a marker (e.g. 'card' or a Figma node name) also match nodes named '.card' or '#card'. Entries ending with '*' are also matched with the leading '.' or '#' removed, so '.ad-*' also matches '#ad-top' and 'ad-top' ('.*' and '#*' keep the marker); check 'ignored_nodes' / 'ignored_count' for over-exclusion, which 'unmatched_ignores' does not report."),
		),
		mcp.WithAny("ignore_region",
			stringOrArraySchema("string"),
			mcp.Description("Semicolon-separated rectangular regions to ignore, each region formatted as 'x,y,w,h' in pixels (e.g. '10,20,100,50;200,300,80,60'). A JSON array of region strings (e.g. [\"10,20,100,50\",\"200,300,80,60\"]) is also accepted; non-string, non-array values are rejected. In 'perceptual' and 'strict' modes, x,y must be >= 0 and w,h > 0; both images are masked with white in these regions before comparison; the number of parsed regions is always reported as 'ignored_regions' (empty segments are skipped). Regions that do not intersect the image at all mask nothing and are reported in the 'out_of_bounds_regions' response field so coordinate mistakes are noticeable. Regions that intersect the image but extend beyond it are clipped (masking less than intended) and reported in 'partially_out_of_bounds_regions'. When the two images differ in size in 'perceptual' mode, the same x,y,w,h is applied in absolute pixels of each image (a note is added to 'details', and 'warnings' notes that the same region may mask different areas). In 'layout_tree' and 'layout_integrity' modes, negative x/y are allowed (viewport overflow left of origin, Figma canvas offset) while w,h must still be > 0; nodes whose bounding-box center lies inside a region are excluded (from both sides in layout_tree; Web nodes in layout_integrity) and counted in 'ignored_count'; regions that contain no node center exclude nothing and are reported in 'unmatched_ignore_regions'. In layout_tree the same region coordinates are applied to both Figma and Web (align coordinates when the Figma canvas is offset). Useful to exclude dynamic content (dates, ads, banners) that always differs."),
		),
		mcp.WithBoolean("count_extra_web",
			mcp.Description("For 'layout_tree' mode: when true, Web nodes that did not match any Figma node (extra implementation elements) are counted in the match rate denominator, lowering the match rate. Default false (extra elements are always reported in the 'extra_web_count' / 'extra_web_nodes' response fields and in 'details', regardless of this flag)."),
		),
		mcp.WithBoolean("check_overlap",
			mcp.Description("For 'layout_integrity' mode: when true, also report 'sibling_overlap' issues for every pair of checked nodes whose bounding boxes intersect by more than 1px in both width and height, excluding ancestor/descendant pairs resolved via 'parent'. The detail names the overlapped selector and the intersection size in px. Default false (existing results are unchanged; keep false when intentional overlaps such as dropdowns exist or exclude them with ignore_nodes). The effective value is echoed as 'check_overlap'."),
		),
		mcp.WithInteger("max_details",
			mcp.Min(0),
			mcp.Description("For 'layout_tree' and 'layout_integrity' modes: maximum number of detail lines to return (default 0 = unlimited). When greater than 0, the leading lines (summary first) are kept up to this count and a final omit line is appended ('... and N more details omitted'); the number of dropped detail lines is returned as details_omitted. In 'layout_tree', mismatched_pairs / mismatched_nodes / extra_web_nodes / matched_pairs are also truncated to the same cap with mismatched_pairs_omitted / mismatched_nodes_omitted / extra_web_nodes_omitted / matched_pairs_omitted reporting how many were dropped (ignored_nodes is not truncated so it stays aligned with ignored_count). Useful to keep large layout comparisons from flooding the MCP client context. In 'layout_integrity', 'details' and 'issues' are truncated to the same cap with details_omitted and issues_omitted reporting how many were dropped; 'issue_count' stays the full count so pass/fail and total size remain visible."),
		),
		mcp.WithInteger("max_diff_cells",
			mcp.Min(0),
			mcp.Description("For 'perceptual' mode only: maximum number of diff_cells entries to return (default 0 = unlimited). When greater than 0, the leading cells (row-major order) are kept up to this count and diff_cells_omitted reports how many were dropped. diff_blocks, total_blocks and diff_region are not affected and still describe all differing cells."),
		),
		mcp.WithInteger("max_matched_details",
			mcp.Min(0),
			mcp.Description("For 'layout_tree' mode only: maximum number of 'Matched:' lines in 'details' (default 20 when omitted). When the matched-pair count exceeds the cap, the leading lines are kept and a final '... and N more matched pairs omitted' line is appended; 'matched_nodes' always reports the full count (the 'matched_pairs' array is capped only by max_details). Explicit 0 = unlimited. Passing it in another mode is rejected as an unsupported parameter."),
		),
		mcp.WithNumber("threshold",
			mcp.Description("Sensitivity threshold. For 'strict' mode, color diff tolerance (0.0 to 1.0, default 0.1). For 'layout_tree', BoundingBox tolerance (0.0 to 1.0, default 0.15). For backward compatibility, 'perceptual' mode also accepts this as a minimum match percentage (1.0 to 100.0, default 98.0) when 'min_match' is omitted; specifying both in perceptual mode is an error. Prefer 'min_match' to avoid confusion with the 0.0–1.0 tolerance scale."),
		),
		mcp.WithNumber("min_match",
			mcp.Min(0),
			mcp.Max(100),
			mcp.Description("Minimum match percentage (0.0 to 100.0) required to pass. For 'perceptual' mode: default 98.0; use this instead of 'threshold' (mutually exclusive with 'threshold' in perceptual mode), since 'threshold' uses a 0.0–1.0 scale in other modes. For 'strict' mode: optional with no default; when omitted, strict mode judges only by 'max_diff_pixels', and when specified the match rate must be at least this value (combinable with 'max_diff_pixels'; exceeding either causes mismatch)."),
		),
		mcp.WithNumber("pass_rate",
			mcp.Min(0),
			mcp.Max(100),
			mcp.Description("Minimum match percentage (0.0 to 100.0) required to pass in 'layout_tree' mode. Default 98.0."),
		),
		mcp.WithNumber("absolute_tolerance_px",
			mcp.Min(0),
			mcp.Description("For 'layout_tree' mode only: tolerance in pixels (>= 0) applied to pairs compared in absolute pixel space (no usable parent, or a parent with zero width/height), where 'threshold' would otherwise apply as raw px. Pairs compared as parent ratios still use 'threshold' (0.0 to 1.0). When omitted, the effective 'threshold' value is used as px, so with the default threshold (0.15) absolute pairs keep the previous 0.15px behavior. Passing it in another mode is rejected as an unsupported parameter. The effective value is echoed as 'absolute_tolerance_px' in the response."),
		),
		mcp.WithInteger("max_diff_pixels",
			mcp.Min(0),
			mcp.Description("Maximum number of differing pixels allowed to still report success in 'strict' mode. Default 0 (any pixel difference causes mismatch). Useful to tolerate a few pixels of anti-aliasing or environment differences."),
		),
		mcp.WithBoolean("include_aa",
			mcp.Description("For 'strict' mode: when true, count anti-aliased boundary pixels as diffs (pixelmatch IncludeAntiAlias). Default false keeps the current behavior of excluding AA edge pixels from the diff count. Use true to detect text-rendering and other AA-boundary differences that the default would hide."),
		),
		mcp.WithBoolean("generate_diff",
			mcp.Description("Whether to generate a diff image (default true). When false, no diff image is produced and 'diff_image' is empty for 'perceptual' and 'strict' modes. In 'strict' mode, 'diff_regions' is still returned from an in-memory diff mask without PNG/base64 encoding. Useful to avoid large base64 payloads in responses while keeping machine-readable mismatch locations."),
		),
		mcp.WithBoolean("diff_on_mismatch",
			mcp.Description("For 'perceptual' and 'strict' modes: when true, omit the diff image from the response if the comparison status is 'success' (default false). Combined with generate_diff (default true), this still generates a diff internally but replaces 'diff_image' with an empty string on success so matching calls do not return a large base64 payload. On mismatch the diff image is returned as usual. Ignored when generate_diff is false (diff_image is already empty)."),
		),
		mcp.WithBoolean("diff_image_content",
			mcp.Description("For 'perceptual' and 'strict' modes: when true, also return the generated diff image as an MCP image content block (MIME type image/png) after the JSON text result (default false). Existing clients that only read content[0] keep working. The extra block is added only when generate_diff produced a non-empty 'diff_image' (so generate_diff=false, or diff_on_mismatch=true on success, still return JSON alone)."),
		),
	)
}

// readLocalFile は path のローカルファイルを読む。os.Stat でサイズを確認し、
// limit を超える場合は読み込まずエラーにする (Issue #489)。
// 寸法検査より前にメモリを食い尽くす巨大ファイルやスパースファイルを防ぐ。
// FD やデバイスなど通常ファイル以外は終端が無く読み込みが終わらないため拒否する
// (Issue #450)。os.Stat を os.Open より先に行うのは、FIFO を os.Open すると
// writer が現れるまでブロックして呼び出しがハングするため。
// 読み込み自体は readInputBytes が limit バイトで頭打ちにする (Issue #894)。
func readLocalFile(path, param string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", param, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file (got mode %s)", param, info.Mode())
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%s is too large (%d bytes; limit %d bytes)", param, info.Size(), limit)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", param, err)
	}
	defer f.Close()
	return readInputBytes(f, param, limit)
}

// readInputBytes は r を limit バイトまでしか読み込まない。os.Stat 後にファイルが
// 伸長しても、または終端の無い入力でも、読み込みが無制限に膨らまないよう
// limit+1 バイトまで読み、超過を検出したら修復可能な明示エラーにする (Issue #894)。
func readInputBytes(r io.Reader, param string, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", param, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("failed to read %s: file is larger than %d bytes (limit for path inputs)", param, limit)
	}
	return data, nil
}

// explicitEmptyInputError は、キーが存在するのに空文字で渡された入力を
// 「未指定」の必須エラーと区別するためのエラー。スクショ取得に失敗して
// image_a_base64: "" を渡すような呼び出し側が、同じ呼び出しを繰り返さずに
// 再取得や代替入力へ進めるようにする (Issue #981)。specs は優先順に並べ、
// 複数が該当するときも決定論的に 1 件だけ返す。値が非文字列の場合は対象外
// (型エラーは stringArg / inlineLayoutJSON が先に返す)。
func explicitEmptyInputError(args map[string]any, specs []struct{ param, hint string }) error {
	for _, spec := range specs {
		if s, ok := args[spec.param].(string); ok && s == "" {
			return fmt.Errorf("argument '%s' is empty; %s", spec.param, spec.hint)
		}
	}
	return nil
}

// emptyImageInputError は画像入力 (path / base64) の明示的な空文字を検出する。
func emptyImageInputError(args map[string]any, pathParam, base64Param string) error {
	return explicitEmptyInputError(args, []struct{ param, hint string }{
		{pathParam, fmt.Sprintf("provide a valid file path or use %s", base64Param)},
		{base64Param, fmt.Sprintf("capture the screenshot again or use %s", pathParam)},
	})
}

// emptyLayoutInputError はレイアウト入力 (inline / path) の明示的な空文字を検出する。
func emptyLayoutInputError(args map[string]any, inlineParam, pathParam string) error {
	return explicitEmptyInputError(args, []struct{ param, hint string }{
		{inlineParam, fmt.Sprintf("provide a non-empty JSON array string or use %s", pathParam)},
		{pathParam, fmt.Sprintf("provide a valid file path or use %s", inlineParam)},
	})
}

// maxImageBase64PayloadBytes は base64 画像ペイロードのデコード前バイト上限。
// 既定は comparator.MaxImageBase64Bytes (MaxInputFileBytes の 4/3)。
// テストで小さく上書きし、~683 MiB の実アロケーションを避けて配線を検証する (Issue #740)。
var maxImageBase64PayloadBytes = int64(comparator.MaxImageBase64Bytes)

// nonSpaceLen は len(strings.Join(strings.Fields(s), "")) をコピーせずに数える。
func nonSpaceLen(s string) int64 {
	var n int64
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		if !unicode.IsSpace(r) {
			n += int64(w)
		}
		i += w
	}
	return n
}

// hasNonSpacePrefix は strings.HasPrefix(strings.Join(strings.Fields(s), ""), prefix) を
// コピーせずに判定する。prefix は ASCII で空白を含まないこと。
func hasNonSpacePrefix(s, prefix string) bool {
	j := 0
	for i := 0; i < len(s) && j < len(prefix); {
		r, w := utf8.DecodeRuneInString(s[i:])
		i += w
		if unicode.IsSpace(r) {
			continue
		}
		if w != 1 || s[i-1] != prefix[j] {
			return false
		}
		j++
	}
	return j == len(prefix)
}

// base64PayloadLenLowerBound は resolveImageInput が空白と data URI プレフィックスを
// 除いた後のペイロード長を、コピーせずに見積もる (Issue #1066)。
// プレフィックス ";base64," が空白で分断されている場合は位置を特定できないため 0 を返し、
// 空白除去後の厳密な検査に任せる。返り値が実際のペイロード長を超えることはない。
func base64PayloadLenLowerBound(s string) int64 {
	if !hasNonSpacePrefix(s, "data:") {
		return nonSpaceLen(s)
	}
	i := strings.Index(s, ";base64,")
	if i < 0 {
		return 0
	}
	return nonSpaceLen(s[i+len(";base64,"):])
}

// resolveImageInput returns the raw bytes of a comparison image from either a
// local file path or a base64-encoded string (exactly one must be provided).
// For base64 input, a data URI prefix ("data:<mime>;base64,...") such as the one
// returned by screenshot tools (e.g. chrome-devtools-mcp) or by this tool's own
// diff_image responses is stripped before decoding; a bare base64 string is
// accepted unchanged. ASCII whitespace in the payload (newlines, spaces, tabs)
// is removed so MIME-style wrapped copies still decode. After stripping, decode
// uses StdEncoding first and falls back to RawStdEncoding so padding may be
// omitted (LLM / screenshot-tool output). URL-safe alphabet is not accepted.
// path / base64 のどちらでも、返却前に PNG/GIF ヘッダ寸法を検査する
// (CheckHeaderDimensions)。巨大 IHDR 宣言の PNG が image.Decode 到達前に弾かれる。
// エラーには入力パラメータ名を label として渡し、A/B どちらの入力かを文面に残す。
// パス入力は readLocalFile で通常ファイルかつ MaxInputFileBytes 以内に制限し、読み込みも limit で頭打ちにする。
// base64 入力はデコード前に maxImageBase64PayloadBytes で文字列長を制限する (Issue #740)。
func resolveImageInput(pathValue, base64Value, pathParam, base64Param string) ([]byte, error) {
	switch {
	case pathValue != "" && base64Value != "":
		return nil, fmt.Errorf("only one of %s and %s can be specified", pathParam, base64Param)
	case base64Value != "":
		// 空白除去のコピーより前に、コピーせずに数えたペイロード長で巨大入力を拒否する (Issue #1066)。
		if n := base64PayloadLenLowerBound(base64Value); n > maxImageBase64PayloadBytes {
			return nil, fmt.Errorf("%s is too large (%d bytes; limit %d bytes)", base64Param, n, maxImageBase64PayloadBytes)
		}
		// data URI 形式 ("data:<mime>;base64,<payload>") の場合はプレフィックスを除去する。
		// スクリーンショットツール (e.g. chrome-devtools-mcp) や本ツールの diff_image が
		// この形式で返すため、そのまま再入力 (ラウンドトリップ) できる。
		// ログ等からコピーした MIME 折り返し (改行・スペース・タブ) を除去してから
		// data URI 判定とデコードを行う。先頭の空白を除かないと data: 判定に失敗する (Issue #940)。
		payload := strings.Join(strings.Fields(base64Value), "")
		if strings.HasPrefix(payload, "data:") {
			i := strings.Index(payload, ";base64,")
			if i < 0 {
				return nil, fmt.Errorf("%s has an unsupported data URI format; expected 'data:<mime>;base64,<payload>'", base64Param)
			}
			payload = payload[i+len(";base64,"):]
		}
		if int64(len(payload)) > maxImageBase64PayloadBytes {
			return nil, fmt.Errorf("%s is too large (%d bytes; limit %d bytes)", base64Param, len(payload), maxImageBase64PayloadBytes)
		}
		data, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			// LLM や一部スクショツールはパディング (=) を省略することがある。
			if d2, err2 := base64.RawStdEncoding.DecodeString(payload); err2 == nil {
				data, err = d2, nil
			}
		}
		if err != nil {
			return nil, fmt.Errorf("failed to decode %s: %w (standard base64 required; padding may be omitted)", base64Param, err)
		}
		// 0 バイトは形式非対応ではなく取得・保存失敗として早期に返す (Issue #1006)。
		if len(data) == 0 {
			return nil, fmt.Errorf("%s is empty (0 bytes); the image may have failed to download or save", base64Param)
		}
		if err := comparator.CheckHeaderDimensions(data, base64Param); err != nil {
			return nil, err
		}
		return data, nil
	case pathValue != "":
		data, err := readLocalFile(pathValue, pathParam, comparator.MaxInputFileBytes)
		if err != nil {
			return nil, err
		}
		// 0 バイトは形式非対応ではなく取得・保存失敗として早期に返す (Issue #1006)。
		if len(data) == 0 {
			return nil, fmt.Errorf("%s is empty (0 bytes); the image may have failed to download or save", pathParam)
		}
		if err := comparator.CheckHeaderDimensions(data, pathParam); err != nil {
			return nil, err
		}
		return data, nil
	default:
		return nil, fmt.Errorf("either %s or %s is required (an empty string is treated as not specified)", pathParam, base64Param)
	}
}

// resolveImagePair は perceptual / strict が共有する画像入力の解決。
// image_path_a / image_a_base64 → A、image_path_b / image_b_base64 → B を
// それぞれ resolveImageInput で解決する。画像入力の仕様を 1 か所で保つため、
// 両モードの重複していた 29 行をこの関数へ集約した (Issue #892)。
// 返す error は呼び出し側がそのまま応答本文にする文面:
// resolveImageInput の失敗は "<label> mode input error: <err>"、
// stringArg の型エラーは従来どおり接頭辞なしの文面を保つ。
// label は "Perceptual" / "Strict" のようなモード名。
func resolveImagePair(request mcp.CallToolRequest, label string) (a, b []byte, err error) {
	imagePathA, err := stringArg(request, "image_path_a", "")
	if err != nil {
		return nil, nil, err
	}
	imageABase64, err := stringArg(request, "image_a_base64", "")
	if err != nil {
		return nil, nil, err
	}
	// キーはあるが空文字の場合は「未指定」と区別して入力名を主語に返す (Issue #981)。
	// 片方が空文字で他方が有効なら通常どおり解決するため、両方空のときだけ分岐する。
	if imagePathA == "" && imageABase64 == "" {
		if emptyErr := emptyImageInputError(request.GetArguments(), "image_path_a", "image_a_base64"); emptyErr != nil {
			return nil, nil, fmt.Errorf("%s mode input error: %v", label, emptyErr)
		}
	}
	a, err = resolveImageInput(imagePathA, imageABase64, "image_path_a", "image_a_base64")
	if err != nil {
		return nil, nil, fmt.Errorf("%s mode input error: %v", label, err)
	}
	imagePathB, err := stringArg(request, "image_path_b", "")
	if err != nil {
		return nil, nil, err
	}
	imageBBase64, err := stringArg(request, "image_b_base64", "")
	if err != nil {
		return nil, nil, err
	}
	if imagePathB == "" && imageBBase64 == "" {
		if emptyErr := emptyImageInputError(request.GetArguments(), "image_path_b", "image_b_base64"); emptyErr != nil {
			return nil, nil, fmt.Errorf("%s mode input error: %v", label, emptyErr)
		}
	}
	b, err = resolveImageInput(imagePathB, imageBBase64, "image_path_b", "image_b_base64")
	if err != nil {
		return nil, nil, fmt.Errorf("%s mode input error: %v", label, err)
	}
	return a, b, nil
}

// inlineLayoutJSON は layout_tree / layout_integrity のインライン layout 引数を文字列にする。
// MCP クライアントが JSON 配列を文字列化せず渡した場合は Marshal して
// 従来の文字列入力と同じ経路へ載せる。未指定・null は空文字。
// 単一オブジェクト（ネイティブ map / オブジェクト JSON 文字列）は配列しか
// 受け付けないため明示エラーにする（{"nodes":[...]} のような API レスポンス全体と
// 単一ノードの曖昧さを避け、下流の []json.RawMessage Unmarshal で Go 内部型名が
// 漏れるのを防ぐ）。文字列・配列以外（数値・真偽等）も明示エラー。
func inlineLayoutJSON(args map[string]any, key string) (string, error) {
	if args == nil {
		return "", nil
	}
	val, ok := args[key]
	if !ok || val == nil {
		return "", nil
	}
	switch v := val.(type) {
	case string:
		if comparator.IsJSONObjectPayload(v) {
			return "", comparator.JSONArrayRequiredError(key)
		}
		return v, nil
	case []any:
		b, err := json.Marshal(v)
		if err != nil {
			return "", fmt.Errorf("%s must be a JSON-encoded string or a JSON array", key)
		}
		return string(b), nil
	case map[string]any:
		return "", comparator.JSONArrayRequiredError(key)
	default:
		return "", fmt.Errorf("%s must be a JSON-encoded string or a JSON array", key)
	}
}

// maxLayoutJSONBytes は layout JSON（インライン文字列・パスファイル）のバイト上限 (32 MiB)。
// 画像 path の MaxInputFileBytes (512 MiB) より厳しく、巨大な中間 JSON を
// Unmarshal 前に弾いて stdio サーバーの OOM を防ぐ (Issue #621)。
const maxLayoutJSONBytes = 32 << 20

// resolveLayoutInput returns the layout JSON from either an inline JSON string or
// a local file path (exactly one must be provided, mirroring resolveImageInput).
// インラインは文字列バイト長、パスは os.Stat のサイズを maxLayoutJSONBytes で検査する。
// パスは続けて readLocalFile で通常ファイル判定も行い、読み込みは limit で頭打ちにする。
func resolveLayoutInput(inlineValue, pathValue, inlineParam, pathParam string) (string, error) {
	switch {
	case inlineValue != "" && pathValue != "":
		return "", fmt.Errorf("only one of %s and %s can be specified", inlineParam, pathParam)
	case inlineValue != "":
		if len(inlineValue) > maxLayoutJSONBytes {
			return "", fmt.Errorf("%s is %d bytes; maximum is %d bytes", inlineParam, len(inlineValue), maxLayoutJSONBytes)
		}
		return inlineValue, nil
	case pathValue != "":
		info, err := os.Stat(pathValue)
		if err != nil {
			return "", fmt.Errorf("failed to read %s: %w", pathParam, err)
		}
		if info.Size() > maxLayoutJSONBytes {
			return "", fmt.Errorf("%s is %d bytes; maximum is %d bytes", pathParam, info.Size(), maxLayoutJSONBytes)
		}
		data, err := readLocalFile(pathValue, pathParam, maxLayoutJSONBytes)
		if err != nil {
			return "", err
		}
		// 後段の parse はインライン引数名しか知らないため、path 名で返せるここで拒否する。
		if comparator.IsJSONObjectPayload(string(data)) {
			return "", comparator.JSONArrayRequiredError(pathParam)
		}
		return string(data), nil
	default:
		return "", fmt.Errorf("either %s or %s is required (an empty string is treated as not specified)", inlineParam, pathParam)
	}
}

// parseIgnoreRegions parses a semicolon-separated list of rectangular regions,
// each formatted as "x,y,w,h" (pixel coordinates from the image origin), e.g.
// "10,20,100,50;200,300,80,60". Returns nil for an empty input.
// allowNegativeXY permits negative x/y (layout_tree / layout_integrity); image
// modes pass false because regionRect treats negative origins as out of bounds.
func parseIgnoreRegions(s string, allowNegativeXY bool) ([]comparator.Region, error) {
	if s == "" {
		return nil, nil
	}
	var regions []comparator.Region
	for _, part := range strings.Split(s, ";") {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		fields := strings.Split(trimmed, ",")
		if len(fields) != 4 {
			return nil, fmt.Errorf("ignore_region must be semicolon-separated regions of 'x,y,w,h' (got %q)", trimmed)
		}
		vals := make([]int, 4)
		raw := make([]float64, 4)
		for i, f := range fields {
			fv, err := strconv.ParseFloat(strings.TrimSpace(f), 64)
			if err != nil || math.IsNaN(fv) || math.IsInf(fv, 0) {
				return nil, fmt.Errorf("ignore_region values must be numbers (got %q in %q)", strings.TrimSpace(f), trimmed)
			}
			rounded := math.Round(fv)
			if rounded > math.MaxInt32 {
				return nil, fmt.Errorf("ignore_region values must be <= %d (got %q)", int32(math.MaxInt32), trimmed)
			}
			if rounded < math.MinInt32 {
				return nil, fmt.Errorf("ignore_region values must be >= %d (got %q)", int32(math.MinInt32), trimmed)
			}
			vals[i] = int(rounded)
			raw[i] = fv
		}
		x, y, w, h := vals[0], vals[1], vals[2], vals[3]
		// 正の小数が丸めで 0 になった場合は、値そのものは正なので
		// w,h > 0 の違反文面ではなく丸め後の下限を伝える (Issue #1547)。
		roundedToZero := (w == 0 && raw[2] > 0) || (h == 0 && raw[3] > 0)
		if !allowNegativeXY && (x < 0 || y < 0) {
			return nil, fmt.Errorf("ignore_region requires x,y >= 0 and w,h > 0 (got %q)", trimmed)
		}
		if w <= 0 || h <= 0 {
			if roundedToZero {
				return nil, fmt.Errorf("ignore_region w,h must be at least 1 after rounding to whole pixels (got %q)", trimmed)
			}
			if allowNegativeXY {
				return nil, fmt.Errorf("ignore_region requires w,h > 0 (got %q)", trimmed)
			}
			return nil, fmt.Errorf("ignore_region requires x,y >= 0 and w,h > 0 (got %q)", trimmed)
		}
		regions = append(regions, comparator.Region{X: x, Y: y, W: w, H: h})
	}
	if len(regions) == 0 {
		return nil, fmt.Errorf("ignore_region contained no valid regions")
	}
	return regions, nil
}

// modeParamSupport は compare_design の各パラメータが効果を持つモードの一覧
// (mode 自身は対象外)。モードで効果を持たないパラメータを警告なく無視すると
// 呼び出し側が「除外・合格ラインが効いているつもり」のまま判定結果を受け取り
// 誤った確信を得るため、validateModeParams でこの許可マップと照合する。
var modeParamSupport = map[string]map[string]bool{
	// 画像入力 (perceptual / strict)
	"image_path_a":   {"perceptual": true, "strict": true},
	"image_path_b":   {"perceptual": true, "strict": true},
	"image_a_base64": {"perceptual": true, "strict": true},
	"image_b_base64": {"perceptual": true, "strict": true},
	// レイアウト入力 (layout_tree / layout_integrity)。figma_* は layout_tree 専用
	"figma_layout":      {"layout_tree": true},
	"figma_layout_path": {"layout_tree": true},
	"web_layout":        {"layout_tree": true, "layout_integrity": true},
	"web_layout_path":   {"layout_tree": true, "layout_integrity": true},
	// 比較条件 (モード固有)
	// threshold は Figma 比較モード向け (layout_integrity は崩れ有無の検査で閾値なし)
	"threshold":             {"layout_tree": true, "perceptual": true, "strict": true},
	"min_match":             {"perceptual": true, "strict": true},
	"pass_rate":             {"layout_tree": true},
	"absolute_tolerance_px": {"layout_tree": true},
	"max_diff_pixels":       {"strict": true},
	"include_aa":            {"strict": true},
	"ignore_nodes":          {"layout_tree": true, "layout_integrity": true},
	"ignore_region":         {"layout_tree": true, "perceptual": true, "strict": true, "layout_integrity": true},
	"count_extra_web":       {"layout_tree": true},
	"check_overlap":         {"layout_integrity": true},
	"max_details":           {"layout_tree": true, "layout_integrity": true},
	"max_diff_cells":        {"perceptual": true},
	"max_matched_details":   {"layout_tree": true},
	"generate_diff":         {"perceptual": true, "strict": true},
	"diff_on_mismatch":      {"perceptual": true, "strict": true},
	"diff_image_content":    {"perceptual": true, "strict": true},
	"viewport_preset":       {"layout_integrity": true},
	"viewport_width":        {"layout_integrity": true},
	"viewport_height":       {"layout_integrity": true},
}

// modeParamAlternatives は、モード非対応パラメータのうち最頻出の混同ペアだけを
// 代替ヒントとして載せる。min_match (perceptual/strict) と pass_rate
// (layout_tree) はいずれも一致率%の合格ラインで、名前だけが違うため
// layout_tree への min_match / 画像モードへの pass_rate が自然に起きる。
// ignore_nodes は layout_tree / layout_integrity 専用で、画像モードでは
// ignore_region を使う（SKILL.md ガードレールと同じ自己修復ヒント）。
// 案内は validateModeParams で代替先が呼び出し中モードでも有効なときだけ付く
// (layout_integrity ではどちらも非対応のため案内しない)。
// 未知モードが有効モードを列挙するのと同様、1 リトライで自己修復できるようにする。
var modeParamAlternatives = map[string]string{
	"min_match":    "pass_rate",
	"pass_rate":    "min_match",
	"ignore_nodes": "ignore_region",
}

// recognizedParamNames は modeParamSupport のキーと必須パラメータ mode を
// ソートして結合する。mode は modeParamSupport に含めない (非対応モード検証の
// 対象外) が、有効パラメータの一覧には載せる (Issue #1731)。
// 未知パラメータのエラーに載せ、タイポ時に有効名へ自己修復できるようにする。
func recognizedParamNames() string {
	names := make([]string, 0, len(modeParamSupport)+1)
	names = append(names, "mode")
	for k := range modeParamSupport {
		names = append(names, k)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// validateModeParams は、指定された引数の中に当該モードで効果を持たない
// (指定しても警告なく無視されるだけの) パラメータがないかを modeParamSupport
// と照合して検証する。非対応キーは無視せず "parameter 'X' is not supported in
// mode 'Y'" を返し、除外・合格ラインが効いていない判定結果を静かに受け取るのを
// 防ぐ。既知の代替があり、かつ呼び出し中のモードでも有効なときだけ
// "(use 'Z' instead)" を追記する (無効な代替を案内するとリトライが再び失敗する)。
// layout_integrity への min_match / pass_rate は代替が無いため、issue_count
// 判定である旨を追記して合格基準パラメータが不要だと示す。続けて
// modeParamSupport から有効モードを固定順で "(supported in: ...)" に列挙する。
// mode 自身は検証対象外 (未知のモードは handler の switch で
// "Unknown comparison mode" としてエラーになる)。modeParamSupport に無い
// 未知キー (タイポ) は "parameter 'X' is not recognized" とし、サイレント無視しない。
// 値が JSON null のキーは「未指定」として検証対象外にする (Issue #1699)。
func validateModeParams(args map[string]any, mode string) error {
	switch mode {
	case "layout_tree", "perceptual", "strict", "layout_integrity":
		// 既知のモードのみ検証する
	default:
		return nil
	}
	// map の反復順は不定のためキーをソートし、複数指定時のエラーも決定論的にする
	keys := make([]string, 0, len(args))
	for key := range args {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if key == "mode" || args[key] == nil {
			// JSON null は「未指定」と同じ扱い。MCP クライアントが省略可能
			// パラメータをキー欠落ではなく null で送る場合がある (Issue #1699)。
			continue
		}
		supported, isToolParam := modeParamSupport[key]
		if !isToolParam {
			return fmt.Errorf("parameter '%s' is not recognized; valid parameters are: %s", key, recognizedParamNames())
		}
		if supported[mode] {
			continue
		}
		var validModes []string
		for _, m := range []string{"layout_tree", "perceptual", "strict", "layout_integrity"} {
			if supported[m] {
				validModes = append(validModes, m)
			}
		}
		msg := fmt.Sprintf("parameter '%s' is not supported in mode '%s'", key, mode)
		if alt, ok := modeParamAlternatives[key]; ok {
			if altSupport, ok2 := modeParamSupport[alt]; ok2 && altSupport[mode] {
				msg += fmt.Sprintf(" (use '%s' instead)", alt)
			}
		}
		if mode == "layout_integrity" && (key == "min_match" || key == "pass_rate") {
			msg += "; layout_integrity judges by issue_count rather than match_rate, so a pass-threshold parameter is not needed"
		}
		msg += fmt.Sprintf(" (supported in: %s)", strings.Join(validModes, ", "))
		return fmt.Errorf("%s", msg)
	}
	return nil
}

// floatArg は数値引数を読む。キー未指定または null なら def を返す。キーがあるのに
// 数値へ変換できない値 ("" / "abc" 等) は mcp-go の GetFloat のように
// デフォルトへ落とさずエラーにする。文字列の "98" 等は従来通り受け付ける。
// NaN / Inf は parseIgnoreRegions と同様に拒否し、後段の JSON マーシャル失敗を防ぐ。
func floatArg(request mcp.CallToolRequest, key string, def float64) (float64, error) {
	args := request.GetArguments()
	val, ok := args[key]
	if !ok || val == nil {
		return def, nil
	}
	var f float64
	switch v := val.(type) {
	case float64:
		f = v
	case int:
		f = float64(v)
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0, fmt.Errorf("argument '%s' must be a number", key)
		}
		f = parsed
	default:
		return 0, fmt.Errorf("argument '%s' must be a number", key)
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("argument '%s' must be a finite number", key)
	}
	return f, nil
}

// intLimit は int の表現可能範囲の排他的上限 2^(IntSize-1)。
// float64 で正確に表現できるため境界比較に使える (float64(math.MaxInt) は
// 64bit で 2^63 に丸まり 1 ずれる)。
const intLimit = float64(uint(1) << (strconv.IntSize - 1))

// intArg は整数引数を読む。キー未指定または null なら def、変換不能ならエラー。
// float64 の NaN / Inf も floatArg と同様に拒否し、int の範囲外の float64 も拒否する。
func intArg(request mcp.CallToolRequest, key string, def int) (int, error) {
	args := request.GetArguments()
	val, ok := args[key]
	if !ok || val == nil {
		return def, nil
	}
	switch v := val.(type) {
	case int:
		return v, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("argument '%s' must be a finite number", key)
		}
		// JSON 数値は float64 になるため整数値（例: 10.0）は受け付けるが、
		// 小数は切り捨てず明示エラーにする（負の小数が 0 に落ちて範囲検証をすり抜けるのを防ぐ）。
		// int の表現可能範囲外も、float64→int 変換が実装依存になるため明示エラーにする。
		if v != math.Trunc(v) || v < -intLimit || v >= intLimit {
			return 0, fmt.Errorf("argument '%s' must be an integer (got %v)", key, v)
		}
		return int(v), nil
	case string:
		s := strings.TrimSpace(v)
		if f, err := strconv.ParseFloat(s, 64); err == nil && (math.IsNaN(f) || math.IsInf(f, 0)) {
			return 0, fmt.Errorf("argument '%s' must be a finite number", key)
		}
		if i, err := strconv.Atoi(s); err == nil {
			return i, nil
		}
	}
	return 0, fmt.Errorf("argument '%s' must be an integer", key)
}

// boolArg は真偽引数を読む。キー未指定または null なら def、変換不能ならエラー。
// 文字列の "true"/"false" と数値の 0/1 は受け付ける。GetBool は int/float64 を
// 「非ゼロなら true」と扱うが、boolArg では 0/1 以外の数値 (0.5 や 2) は
// 真偽値への変換を黙って行わず、他の変換不能値と同じ boolean エラーにする。
func boolArg(request mcp.CallToolRequest, key string, def bool) (bool, error) {
	args := request.GetArguments()
	val, ok := args[key]
	if !ok || val == nil {
		return def, nil
	}
	switch v := val.(type) {
	case bool:
		return v, nil
	case string:
		if b, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
			return b, nil
		}
	case int:
		if v == 0 || v == 1 {
			return v == 1, nil
		}
	case float64:
		if v == 0 || v == 1 {
			return v == 1, nil
		}
	}
	return false, fmt.Errorf("argument '%s' must be a boolean", key)
}

// stringArg は文字列引数を読む。キー未指定または null なら def を返す。キーがあるのに
// 文字列でない値は mcp-go の GetString のように空文字へ落とさずエラーにする
// (指定済みなのに "… is required" と読める誤解を防ぐ。Issue #420)。
func stringArg(request mcp.CallToolRequest, key string, def string) (string, error) {
	args := request.GetArguments()
	val, ok := args[key]
	if !ok || val == nil {
		return def, nil
	}
	s, ok := val.(string)
	if !ok {
		return "", fmt.Errorf("argument '%s' must be a string", key)
	}
	return s, nil
}

// splitSeparated は sep 区切り文字列をトリム済みリストにする（空要素は落とす）。
func splitSeparated(s, sep string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, sep) {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// stringListPartsArg は文字列または文字列配列の引数を要素リストにする。
// 第2戻り値は配列形式かどうか。キー未指定・null は (nil, false, nil)。
// 数値・真偽・オブジェクト・非文字列要素の配列は明示エラー
// (GetString のように黙って空へ落とさない。Issue #420 / #487)。
func stringListPartsArg(request mcp.CallToolRequest, key string) ([]string, bool, error) {
	args := request.GetArguments()
	val, ok := args[key]
	if !ok || val == nil {
		return nil, false, nil
	}
	switch v := val.(type) {
	case string:
		return []string{v}, false, nil
	case []string:
		return v, true, nil
	case []any:
		parts := make([]string, 0, len(v))
		for _, elem := range v {
			s, ok := elem.(string)
			if !ok {
				return nil, false, fmt.Errorf("argument '%s' must be a string or a JSON array of strings", key)
			}
			parts = append(parts, s)
		}
		return parts, true, nil
	default:
		return nil, false, fmt.Errorf("argument '%s' must be a string or a JSON array of strings", key)
	}
}

// joinedStringListArg は区切り文字列、または文字列配列を sep 結合した正規化文字列にする。
// キー未指定は ""。文字列はそのまま（要素1件の結合）、[]any / []string は sep で結合する。
func joinedStringListArg(request mcp.CallToolRequest, key, sep string) (string, error) {
	parts, _, err := stringListPartsArg(request, key)
	if err != nil {
		return "", err
	}
	return strings.Join(parts, sep), nil
}

// stringListArg は区切り文字列または文字列配列の引数を []string にする。
// floatArg / intArg / boolArg と同じ位置づけ。キー未指定は nil。
// 文字列形式だけ sep で分割する。配列要素はカンマ等を含む名前・セレクタも
// あり得るため結合して分割し直さず、各要素を TrimSpace して空要素を落とす (Issue #959)。
func stringListArg(request mcp.CallToolRequest, key, sep string) ([]string, error) {
	parts, isArray, err := stringListPartsArg(request, key)
	if err != nil {
		return nil, err
	}
	if parts == nil {
		return nil, nil
	}
	if isArray {
		return trimmedNonEmpty(parts), nil
	}
	return splitSeparated(parts[0], sep), nil
}

// trimmedNonEmpty は各要素を TrimSpace し、空要素を落とす。
func trimmedNonEmpty(parts []string) []string {
	var out []string
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// ignoreNodesArg は ignore_nodes を読む（カンマ区切りまたは文字列配列）。
func ignoreNodesArg(request mcp.CallToolRequest) ([]string, error) {
	return stringListArg(request, "ignore_nodes", ",")
}

// parseIgnoreNodesArg は各モード共通の ignore_nodes 読み取りとエラー整形を行う。
// ignoreNodesArg の型エラーは従来どおり接頭辞なしで返し、キーが指定されている
// のに有効エントリが 0 件のときだけ "<modeLabel> mode input error: <err>" とする
// (Issue #1768: 除外が効いていない判定結果を黙って返さない)。
func parseIgnoreNodesArg(request mcp.CallToolRequest, modeLabel string) ([]string, error) {
	ignoreList, err := ignoreNodesArg(request)
	if err != nil {
		return nil, err
	}
	val, present := request.GetArguments()["ignore_nodes"]
	if present && val != nil && len(ignoreList) == 0 {
		return nil, fmt.Errorf("%s mode input error: ignore_nodes contained no valid entries", modeLabel)
	}
	return ignoreList, nil
}

// ignoreRegionArg は ignore_region を parseIgnoreRegions 向け文字列にする。
// セミコロン区切り文字列、または各要素が 'x,y,w,h' の文字列配列を受け付ける。
// 文字列はそのまま返し、";;" 等の空セグメントだけの不正入力は後段で拒否する。
func ignoreRegionArg(request mcp.CallToolRequest) (string, error) {
	return joinedStringListArg(request, "ignore_region", ";")
}

// parseIgnoreRegionArg は各モード共通の ignore_region 読み取りとエラー整形を行う。
// ignoreRegionArg の型エラーは従来どおり接頭辞なしで返し、
// parseIgnoreRegions のエラーだけ "<modeLabel> mode input error: <err>" とする。
func parseIgnoreRegionArg(request mcp.CallToolRequest, modeLabel string, allowNegativeXY bool) ([]comparator.Region, error) {
	ignoreRegionStr, err := ignoreRegionArg(request)
	if err != nil {
		return nil, err
	}
	regions, err := parseIgnoreRegions(ignoreRegionStr, allowNegativeXY)
	if err != nil {
		return nil, fmt.Errorf("%s mode input error: %v", modeLabel, err)
	}
	return regions, nil
}

// Handler: compare_design
func compareDesignHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	mode, err := request.RequireString("mode")
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("invalid mode parameter: %v", err)), nil
	}
	if mode == "" {
		return mcp.NewToolResultError("mode is empty (valid modes: layout_tree, perceptual, strict, layout_integrity); see --help"), nil
	}

	// モード非対応パラメータの検証: 当該モードで効果を持たないパラメータ
	// (例: perceptual への ignore_nodes、layout_tree への min_match) は
	// サイレントに無視せず、明示的にエラーとして返す。
	if err := validateModeParams(request.GetArguments(), mode); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	// GetBool は変換不能値を黙って false にするので、他の真偽引数と同様 boolArg で読む。
	// 比較完了後だと不正値でも重い比較をやり切ってしまうため、モード分岐前に検証する (Issue #591)。
	diffOnMismatch, err := boolArg(request, "diff_on_mismatch", false)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	diffImageContent, err := boolArg(request, "diff_image_content", false)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	var responseMap map[string]interface{}

	switch mode {
	case "layout_tree":
		// =================================================================
		// 1. 構造的VRT（Layout Tree 比較）
		// =================================================================
		// layout JSON はインライン（文字列またはネイティブ配列）
		// またはファイルパスのどちらか一方で指定できる（単一オブジェクトは不可）
		args := request.GetArguments()
		figmaInline, err := inlineLayoutJSON(args, "figma_layout")
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("Layout tree mode input error: %v", err)), nil
		}
		figmaLayoutPath, err := stringArg(request, "figma_layout_path", "")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if figmaInline == "" && figmaLayoutPath == "" {
			if emptyErr := emptyLayoutInputError(args, "figma_layout", "figma_layout_path"); emptyErr != nil {
				return mcp.NewToolResultError(fmt.Sprintf("Layout tree mode input error: %v", emptyErr)), nil
			}
		}
		figmaLayout, err := resolveLayoutInput(
			figmaInline, figmaLayoutPath,
			"figma_layout", "figma_layout_path")
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("Layout tree mode input error: %v", err)), nil
		}
		webInline, err := inlineLayoutJSON(args, "web_layout")
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("Layout tree mode input error: %v", err)), nil
		}
		webLayoutPath, err := stringArg(request, "web_layout_path", "")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if webInline == "" && webLayoutPath == "" {
			if emptyErr := emptyLayoutInputError(args, "web_layout", "web_layout_path"); emptyErr != nil {
				return mcp.NewToolResultError(fmt.Sprintf("Layout tree mode input error: %v", emptyErr)), nil
			}
		}
		webLayout, err := resolveLayoutInput(
			webInline, webLayoutPath,
			"web_layout", "web_layout_path")
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("Layout tree mode input error: %v", err)), nil
		}

		tolerance, err := floatArg(request, "threshold", 0.15) // デフォルト許容差 15%
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		passRate, err := floatArg(request, "pass_rate", 98.0) // デフォルト合格ライン 98%
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		// 絶対座標ペア向け px 許容差。未指定時は threshold の値を px として使い、
		// 既定 threshold=0.15 のときは従来どおり 0.15px になる（後方互換）。
		absoluteTolerancePx, err := floatArg(request, "absolute_tolerance_px", tolerance)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}

		// 範囲バリデーション: threshold は 0.0–1.0、pass_rate は 0.0–100.0
		if args := request.GetArguments(); args != nil {
			if _, ok := args["threshold"]; ok && (tolerance < 0.0 || tolerance > 1.0) {
				return mcp.NewToolResultError("threshold for layout_tree mode must be between 0.0 and 1.0 (BoundingBox tolerance)."), nil
			}
			if _, ok := args["pass_rate"]; ok && (passRate < 0.0 || passRate > 100.0) {
				return mcp.NewToolResultError("pass_rate for layout_tree mode must be between 0.0 and 100.0."), nil
			}
			if _, ok := args["absolute_tolerance_px"]; ok && absoluteTolerancePx < 0.0 {
				return mcp.NewToolResultError("absolute_tolerance_px for layout_tree mode must be >= 0."), nil
			}
		}

		ignoreList, err := parseIgnoreNodesArg(request, "Layout tree")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		countExtraWeb, err := boolArg(request, "count_extra_web", false)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		maxDetails, err := intArg(request, "max_details", 0)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if maxDetails < 0 {
			return mcp.NewToolResultError("max_details must be >= 0 (0 = unlimited)."), nil
		}
		// 一致ペア行の上限: 未指定時は既定 20、明示 0 は無制限（区別するため presence で解決）。
		maxMatchedDetails := comparator.DefaultMaxMatchedDetails
		if _, present := request.GetArguments()["max_matched_details"]; present {
			v, err := intArg(request, "max_matched_details", 0)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if v < 0 {
				return mcp.NewToolResultError("max_matched_details must be >= 0 (0 = unlimited)."), nil
			}
			maxMatchedDetails = v
		}

		// 除外領域 (ignore_region) をパースする (形式は画像モードと共通)。
		// layout_tree では BoundingBox の中心点が領域内にあるノードを両側から除外する。
		// 負の x/y はビューポート左外・Figma キャンバス原点ずれの除外に必要。
		ignoreRegions, err := parseIgnoreRegionArg(request, "Layout tree", true)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}

		treeResult, err := comparator.CompareLayoutTrees(figmaLayout, webLayout, tolerance, absoluteTolerancePx, passRate, ignoreList, countExtraWeb, ignoreRegions, maxMatchedDetails)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("Layout tree mode input error: %v", err)), nil
		}
		var detailsOmitted int
		treeResult.Details, detailsOmitted = comparator.LimitLayoutTreeDetails(treeResult.Details, maxDetails)
		// mismatched_pairs / mismatched_nodes / extra_web_nodes / matched_pairs も同じ max_details に切り詰める。
		// ignored_nodes は ignored_count と件数が一致する契約のため対象外 (Issue #570)。
		pairsOmitted, nodesOmitted, extraOmitted, matchedOmitted := comparator.LimitLayoutTreeStructured(treeResult, maxDetails)

		// 実効パラメータと除外件数を応答に含め、どの閾値で判定されたかを検証可能にする
		responseMap = map[string]interface{}{
			"status":                treeResult.Status,
			"mode":                  "layout_tree",
			"match_rate":            fmt.Sprintf("%.2f%%", comparator.RoundMatchRateDisplay(treeResult.MatchRate)),
			"match_rate_value":      treeResult.MatchRate,
			"judged_match_rate":     comparator.RoundMatchRateDisplay(treeResult.MatchRate),
			"matched_nodes":         treeResult.MatchedNodes,
			"total_nodes":           treeResult.TotalNodes,
			"details":               treeResult.Details,
			"effective_threshold":   tolerance,
			"absolute_tolerance_px": absoluteTolerancePx,
			"pass_rate":             passRate,
			"count_extra_web":       countExtraWeb,
			"ignored_count":         treeResult.IgnoredCount,
			"extra_web_count":       treeResult.ExtraWebCount,
			"absolute_mode_pairs":   treeResult.AbsoluteModePairs,
		}
		// ignore_nodes / ignore_region で実際に除外したノード（過剰一致の検証用）。
		// unmatched_ignores / extra_web_nodes と同様、非空時のみ返す。
		if len(treeResult.IgnoredNodes) > 0 {
			responseMap["ignored_nodes"] = treeResult.IgnoredNodes
		}
		// ignore_nodes 指定時に一致しなかったエントリ（スペルミス等）のフィードバックを返す
		if len(treeResult.UnmatchedIgnores) > 0 {
			responseMap["unmatched_ignores"] = treeResult.UnmatchedIgnores
		}
		// ignore_region のうち両側どのノード中心とも重ならない領域（座標ミス等）。
		// unmatched_ignores / 画像モードの out_of_bounds_regions と同様、非空時のみ返す。
		if len(treeResult.UnmatchedIgnoreRegions) > 0 {
			responseMap["unmatched_ignore_regions"] = treeResult.UnmatchedIgnoreRegions
		}
		// 絶対座標（生 px）で比較した Figma ノード名（absolute_mode_pairs の内訳）。非空時のみ返す。
		if len(treeResult.AbsoluteModeNodes) > 0 {
			responseMap["absolute_mode_nodes"] = treeResult.AbsoluteModeNodes
		}
		// どの Figma ノードにもマッチしなかった余分な Web ノード（実装側の過剰要素）を
		// 文字列パースなしで扱えるよう、セレクタを構造化フィールドでも返す（0件時は省略）。
		// extra_web_count は実件数のまま。切り詰め時は extra_web_nodes_omitted を付ける。
		if len(treeResult.ExtraWebNodes) > 0 {
			responseMap["extra_web_nodes"] = treeResult.ExtraWebNodes
		}
		if detailsOmitted > 0 {
			responseMap["details_omitted"] = detailsOmitted
		}
		if extraOmitted > 0 {
			responseMap["extra_web_nodes_omitted"] = extraOmitted
		}
		// tolerance 超過の不一致ペアを、details と同じ数値で構造化して返す（0件時は省略）。
		if len(treeResult.MismatchedNodes) > 0 {
			responseMap["mismatched_nodes"] = treeResult.MismatchedNodes
		}
		if nodesOmitted > 0 {
			responseMap["mismatched_nodes_omitted"] = nodesOmitted
		}
		// 不一致 2 分岐（tolerance 超過 / Web 候補枯渇）を reason 付きで返す（0件時は省略）。
		if len(treeResult.MismatchedPairs) > 0 {
			responseMap["mismatched_pairs"] = treeResult.MismatchedPairs
		}
		if pairsOmitted > 0 {
			responseMap["mismatched_pairs_omitted"] = pairsOmitted
		}
		// 一致ペアを構造化して返す（0件時は省略）。details の Matched 行と同じ対応。
		if len(treeResult.MatchedPairs) > 0 {
			responseMap["matched_pairs"] = treeResult.MatchedPairs
		}
		if matchedOmitted > 0 {
			responseMap["matched_pairs_omitted"] = matchedOmitted
		}
		// width/height などキー名の揺れで幾何が全て 0 になると一致率 100% になるため、
		// unmatched_ignores と同様に誤用検出のフィードバックを載せる（status は非破壊）。
		if treeResult.ZeroGeometryWarning != "" {
			responseMap["zero_geometry_warning"] = treeResult.ZeroGeometryWarning
		}
		if treeResult.ZeroGeometryNodes > 0 {
			responseMap["zero_geometry_nodes"] = treeResult.ZeroGeometryNodes
		}
		// 絶対座標ペアの不一致が一律の平行移動なら、Figma キャンバス原点と Web 原点の
		// ズレが疑われる（status は変えず、zero_geometry_warning と同じ非破壊警告）。
		if treeResult.CanvasOffsetWarning != "" {
			responseMap["canvas_offset_warning"] = treeResult.CanvasOffsetWarning
		}
		// parent が空でないのに id / selector に解決できない参照（タイポ等）。
		// 比較は従来どおり親なし＝絶対座標へフォールバックし、status は非破壊。
		if len(treeResult.UnresolvedParentRefs) > 0 {
			responseMap["unresolved_parent_refs"] = treeResult.UnresolvedParentRefs
		}
		// 同一 Figma id / Web selector が複数あるとき（親インデックスは先勝ち）。
		// 解決挙動・status / match_rate は変えず、誤用検出のみ載せる。
		if len(treeResult.DuplicateIdentifiers) > 0 {
			responseMap["duplicate_node_identifiers"] = treeResult.DuplicateIdentifiers
		}
		// 2 回以上現れた Web selector（接頭辞なし）。親解決は先勝ちのままで、
		// 重複自体を web_selector と突き合わせやすい形でも返す。非空時のみ。
		if len(treeResult.DuplicateWebSelectors) > 0 {
			responseMap["duplicate_web_selectors"] = treeResult.DuplicateWebSelectors
		}
		// 接頭辞なしの重複キー一覧（Issue #1041）。status / match_rate は変えず、非空時のみ。
		if len(treeResult.DuplicateIDs) > 0 {
			responseMap["duplicate_ids"] = treeResult.DuplicateIDs
		}
		if len(treeResult.DuplicateSelectors) > 0 {
			responseMap["duplicate_selectors"] = treeResult.DuplicateSelectors
		}

	case "perceptual":
		// =================================================================
		// 2. 知覚的画像比較（aHashによる大まかなテンプレート検証）
		// =================================================================
		imgABytes, imgBBytes, err := resolveImagePair(request, "Perceptual")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}

		// min_match を正規パラメータとし、threshold は後方互換エイリアスとして扱う。
		// threshold は layout_tree / strict では 0.0–1.0 の許容差だが、perceptual では
		// 一致率% (1.0–100.0) と意味が異なる。専用パラメータ min_match を使うことで
		// モード間の意味の不一致による誤用を防ぐ。同時指定すると threshold が黙って
		// 無視されるため、image_path / image_*_base64 と同様に相互排他エラーにする。
		args := request.GetArguments()
		_, hasMinMatch := args["min_match"]
		_, hasThreshold := args["threshold"]
		if hasMinMatch && hasThreshold {
			return mcp.NewToolResultError("only one of min_match and threshold can be specified"), nil
		}

		var minMatchRate float64
		if hasMinMatch {
			minMatchRate, err = floatArg(request, "min_match", 98.0)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if minMatchRate < 0.0 || minMatchRate > 100.0 {
				return mcp.NewToolResultError("min_match for perceptual mode must be between 0.0 and 100.0 (match percentage)."), nil
			}
		} else {
			// 後方互換: threshold を min_match のエイリアスとして受け付ける。
			// 1.0 未満は strict モードの 0.0–1.0 スケールとの混同を防ぐため拒否し、
			// 100 を超える値は到達不可能なため誤用として拒否する。
			minMatchRate, err = floatArg(request, "threshold", 98.0)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if hasThreshold && (minMatchRate < 1.0 || minMatchRate > 100.0) {
				return mcp.NewToolResultError(
					"threshold for perceptual mode must be 1.0–100.0 (match percentage). " +
						"A value below 1.0 is likely mistaken for the strict mode scale (0.0–1.0), " +
						"which would make nearly every comparison pass silently. " +
						"Prefer using the 'min_match' parameter for perceptual mode."), nil
			}
		}

		// 除外領域 (ignore_region) をパースする（画像マスクのため負座標は拒否）
		ignoreRegions, err := parseIgnoreRegionArg(request, "Perceptual", false)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}

		if err := comparator.ValidateImageSizeLimit(imgABytes, "image A"); err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		imgA, _, err := image.Decode(bytes.NewReader(imgABytes))
		if err != nil {
			return mcp.NewToolResultError(comparator.DecodeImageErrorMessage("image A", err)), nil
		}

		if err := comparator.ValidateImageSizeLimit(imgBBytes, "image B"); err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		imgB, _, err := image.Decode(bytes.NewReader(imgBBytes))
		if err != nil {
			return mcp.NewToolResultError(comparator.DecodeImageErrorMessage("image B", err)), nil
		}

		boundsA := imgA.Bounds()
		boundsB := imgB.Bounds()

		generateDiff, err := boolArg(request, "generate_diff", true)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		maxDiffCells, err := intArg(request, "max_diff_cells", 0)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if maxDiffCells < 0 {
			return mcp.NewToolResultError("max_diff_cells must be >= 0 (0 = unlimited)."), nil
		}

		matchRate, diffBlocks, diffImage, outOfBounds, warnings, diffCells, diffRegion, partiallyOutOfBounds, err := comparator.CalculateLayoutSimilarityWithDiff(imgA, imgB, generateDiff, ignoreRegions)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("Perceptual comparison failed: %v", err)), nil
		}
		// diff_cells のみ max_diff_cells 件に切り詰める（diff_blocks / diff_region は全セルのまま）。
		diffCells, diffCellsOmitted := comparator.LimitDiffCells(diffCells, maxDiffCells)
		status := "success"
		if comparator.RoundMatchRateDisplay(matchRate) < minMatchRate {
			status = "mismatch"
		}

		// 差分画像は base64 data URI で返す（strict モードの diff_image と同じ形式）。
		// 一時ファイルを書き出さないため /tmp への蓄積が発生しない。
		// 実効 min_match も常に応答に含め、どの閾値で合否判定されたかを検証可能にする
		// (layout_tree の effective_threshold / strict の min_match echo と同様。
		// perceptual は常に閾値で判定するため、threshold エイリアス解決後の値を含む)。
		// aHash の不一致セル数 (diff_blocks) と総数 (total_blocks) を strict の
		// diff_pixels / total_pixels と同様に数量として応答へ含める。aHash は
		// 256 段階の離散値のため、一致率だけよりも差分セル数の方が min_match の
		// 調整や差分の解釈が容易になる (Issue #141)。
		details := []string{fmt.Sprintf("Template visual similarity. Minimum required: %.2f%%. %d of %d blocks differ.", minMatchRate, diffBlocks, comparator.AHashBlocks)}
		if diffRegion != "" {
			details = append(details, fmt.Sprintf("Differing blocks cluster near (%s) on image A.", diffRegion))
		}
		// サイズが異なる画像では同じ x,y,w,h が各画像の絶対ピクセルとして
		// マスクされるため、割合的に別領域になることを呼び出し側へ伝える。
		// ignore_region 未指定時はマスクが発生しないので note / warning も出さない
		// (Issue #244 / #305)。
		sizeMismatch := boundsA.Dx() != boundsB.Dx() || boundsA.Dy() != boundsB.Dy()
		if len(ignoreRegions) > 0 && sizeMismatch {
			details = append(details, fmt.Sprintf("note: image A is %dx%d, image B is %dx%d; ignore_region is applied in absolute pixels of each image", boundsA.Dx(), boundsA.Dy(), boundsB.Dx(), boundsB.Dy()))
			warnings = append(warnings, fmt.Sprintf("ignore_region is applied to each image's own pixel coordinates; image sizes differ (A %dx%d, B %dx%d), so the same region may mask different areas", boundsA.Dx(), boundsA.Dy(), boundsB.Dx(), boundsB.Dy()))
		}
		// min_match < 1.0 (threshold alias rejects < 1.0) makes the pass/fail
		// nearly independent of the images (0 passes any pair). status /
		// match_rate are unchanged; warn only (Issue #980).
		if minMatchRate < 1.0 {
			warnings = append(warnings, fmt.Sprintf("min_match is %.2f%% (< 1.0%%); nearly every perceptual comparison passes regardless of the images", minMatchRate))
		}
		responseMap = map[string]interface{}{
			"status":            status,
			"mode":              "perceptual",
			"match_rate":        fmt.Sprintf("%.2f%%", comparator.RoundMatchRateDisplay(matchRate)),
			"match_rate_value":  matchRate,
			"judged_match_rate": comparator.RoundMatchRateDisplay(matchRate),
			"min_match":         minMatchRate,
			"total_blocks":      comparator.AHashBlocks,
			"diff_blocks":       diffBlocks,
			"image_size_a":      fmt.Sprintf("%dx%d", boundsA.Dx(), boundsA.Dy()),
			"image_size_b":      fmt.Sprintf("%dx%d", boundsB.Dx(), boundsB.Dy()),
			"details":           details,
			"diff_image":        diffImage,
			"ignored_regions":   len(ignoreRegions),
		}
		// ignore_region のうち画像矩形と全く交差しない領域は何もマスクされず
		// 座標ミスの可能性が高いため、layout_tree の unmatched_ignores と同様に
		// 非空時のみ応答へ含めて呼び出し側に通知する。
		if len(outOfBounds) > 0 {
			responseMap["out_of_bounds_regions"] = outOfBounds
		}
		// 一部だけ画像外へはみ出す領域はクリップされ意図より狭くマスクされるため、
		// 座標ミスを検出できるよう非空時のみ別フィールドで通知する (Issue #1059)。
		if len(partiallyOutOfBounds) > 0 {
			responseMap["partially_out_of_bounds_regions"] = partiallyOutOfBounds
		}
		// aHash 不一致セルの 16x16 座標。generate_diff=false でも返す
		// (画像ペイロードなしで修正箇所を特定するため。Issue #186)。
		if len(diffCells) > 0 {
			responseMap["diff_cells"] = diffCells
		}
		if diffCellsOmitted > 0 {
			responseMap["diff_cells_omitted"] = diffCellsOmitted
		}
		// 不一致セルの bounding box（画像 A のピクセル座標 "x,y,w,h"）。
		// テキストだけのクライアントでも差分の場所を絞り込める (Issue #253)。
		if diffRegion != "" {
			responseMap["diff_region"] = diffRegion
		}
		// 一様画像 (ベタ塗り) は aHash が退化するため比較として情報を持たず、
		// 全面白 vs 全面黒でも一致率100% pass が誤った安心感を与える。status /
		// match_rate は変えず、非空時のみ warnings として応答に通知する。
		if len(warnings) > 0 {
			responseMap["warnings"] = warnings
		}

	case "strict":
		// =================================================================
		// 3. 厳密ピクセル比較（Pixelmatch VRT）
		// =================================================================
		imgABytes, imgBBytes, err := resolveImagePair(request, "Strict")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}

		threshold, err := floatArg(request, "threshold", 0.1)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		maxDiffPixels, err := intArg(request, "max_diff_pixels", 0)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}

		// min_match: 一致率(%)による合格ライン (0.0–100.0)。strict ではデフォルト値を
		// 持たず、未指定なら判定に使わない (max_diff_pixels のみで判定する従来挙動)。
		// total_pixels は比較してみないと分からないため、呼び出し側が max_diff_pixels を
		// 逆算できない課題を、perceptual の min_match / layout_tree の pass_rate と同じ
		// 割合ベースの閾値で解消する。
		args := request.GetArguments()
		_, hasMinMatch := args["min_match"]
		var minMatchRate float64
		if hasMinMatch {
			minMatchRate, err = floatArg(request, "min_match", 0.0)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if minMatchRate < 0.0 || minMatchRate > 100.0 {
				return mcp.NewToolResultError("min_match for strict mode must be between 0.0 and 100.0 (match percentage)."), nil
			}
		}

		// 範囲バリデーション: threshold は 0.0–1.0、max_diff_pixels は 0 以上
		if args != nil {
			if _, ok := args["threshold"]; ok && (threshold < 0.0 || threshold > 1.0) {
				return mcp.NewToolResultError("threshold for strict mode must be between 0.0 and 1.0 (color diff tolerance)."), nil
			}
			if _, ok := args["max_diff_pixels"]; ok && maxDiffPixels < 0 {
				return mcp.NewToolResultError("max_diff_pixels for strict mode must be 0 or greater (maximum allowed number of differing pixels)."), nil
			}
		}

		// 除外領域 (ignore_region) をパースする（画像マスクのため負座標は拒否）
		ignoreRegions, err := parseIgnoreRegionArg(request, "Strict", false)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}

		generateDiff, err := boolArg(request, "generate_diff", true)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		includeAA, err := boolArg(request, "include_aa", false)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}

		matchRate, totalPixels, diffPixels, diffImage, outOfBounds, imageSize, diffRegions, diffRegionCount, warnings, partiallyOutOfBounds, err := comparator.RunPixelMatch(imgABytes, imgBBytes, threshold, generateDiff, includeAA, ignoreRegions)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("Pixelmatch VRT failed: %v", err)), nil
		}

		// 合否判定: max_diff_pixels (差分ピクセル数) と min_match (一致率%) は併用可能。
		// どちらかでも超過すれば mismatch とする (min_match は指定時のみ有効)。
		status := "success"
		if diffPixels > maxDiffPixels {
			status = "mismatch"
		}
		if hasMinMatch && comparator.RoundMatchRateDisplay(matchRate) < minMatchRate {
			status = "mismatch"
		}

		details := fmt.Sprintf("Strict pixel comparison. %d of %d pixels differ (max allowed: %d).", diffPixels, totalPixels, maxDiffPixels)
		if hasMinMatch {
			details += fmt.Sprintf(" Match rate %.2f%% must be at least %.2f%%.", comparator.RoundMatchRateDisplay(matchRate), minMatchRate)
		}
		detailLines := []string{details}
		// min_match は満たしても max_diff_pixels 既定 0 で mismatch になる罠を
		// details にも明示する (Issue #289)。判定ロジックは変えず、エージェントが
		// 一致率合格なのに再撮影ループへ入るのを防ぐ。
		_, hasMaxDiffPixels := args["max_diff_pixels"]
		if hasMinMatch && !hasMaxDiffPixels && status == "mismatch" && comparator.RoundMatchRateDisplay(matchRate) >= minMatchRate {
			detailLines = append(detailLines, "Match-rate condition passed, but max_diff_pixels defaults to 0 and only allows 0 differing pixels. Explicitly set max_diff_pixels to tolerate a small number of differences.")
		}

		// 実効パラメータ (threshold / max_diff_pixels / include_aa) を応答に含め、
		// どの閾値・AA 扱いで判定されたかを検証可能にする
		// (layout_tree の effective_threshold / pass_rate と同じ方針)。
		responseMap = map[string]interface{}{
			"status":              status,
			"mode":                "strict",
			"match_rate":          fmt.Sprintf("%.2f%%", comparator.RoundMatchRateDisplay(matchRate)),
			"match_rate_value":    matchRate,
			"judged_match_rate":   comparator.RoundMatchRateDisplay(matchRate),
			"total_pixels":        totalPixels,
			"diff_pixels":         diffPixels,
			"image_size":          imageSize,
			"effective_threshold": threshold,
			"max_diff_pixels":     maxDiffPixels,
			"include_aa":          includeAA,
			"details":             detailLines,
			"diff_image":          diffImage,
			"ignored_regions":     len(ignoreRegions),
		}
		// 色差許容 (threshold) は常に判定に使うため、layout_tree の effective_threshold
		// と同様に既定値適用時も含めて応答へ echo する。min_match は指定時のみ判定に
		// 使うため、未指定なら含めない。
		if hasMinMatch {
			responseMap["min_match"] = minMatchRate
		}
		// min_match だけ指定して max_diff_pixels を省略すると既定 0 が判定を支配し、
		// 差分が 1px でも mismatch になる。details ヒントと同じ条件
		// (mismatch かつ一致率は min_match 以上) のときだけ warnings へ載せる
		// (Issue #206 / #476)。合格時 (diff 0 など) には付けない。
		// 両画像が単色ベタ塗りで diff_pixels=0 の空洞比較も同じフィールドへ載せる
		// (Issue #227)。非空時のみ含めるのは perceptual と同じ。
		var respWarnings []string
		if hasMinMatch && !hasMaxDiffPixels && status == "mismatch" && comparator.RoundMatchRateDisplay(matchRate) >= minMatchRate {
			respWarnings = append(respWarnings, "max_diff_pixels defaults to 0; any differing pixel causes mismatch regardless of min_match (set max_diff_pixels to allow some differences)")
		}
		respWarnings = append(respWarnings, warnings...)
		if len(respWarnings) > 0 {
			responseMap["warnings"] = respWarnings
		}
		// ignore_region のうち画像矩形と全く交差しない領域は何もマスクされず
		// 座標ミスの可能性が高いため、非空時のみ応答へ含めて通知する
		// (perceptual モードや layout_tree の unmatched_ignores と同様)。
		if len(outOfBounds) > 0 {
			responseMap["out_of_bounds_regions"] = outOfBounds
		}
		// 一部だけ画像外へはみ出す領域はクリップされ意図より狭くマスクされるため、
		// 座標ミスを検出できるよう非空時のみ別フィールドで通知する (Issue #1059)。
		if len(partiallyOutOfBounds) > 0 {
			responseMap["partially_out_of_bounds_regions"] = partiallyOutOfBounds
		}
		// 赤ピクセルの bounding box。generate_diff=false でも in-memory マスクから返す
		// (Issue #187 / #499)。差分ピクセル数の多い順に最大 10 件。
		// 切り詰め前の総数は diff_region_count として diff_regions と一緒に返す
		// (Issue #918)。len(diff_regions) < diff_region_count なら打ち切り。
		// warnings には載せない (SKILL.md が「空でない間は検証未完了」と扱うため)。
		if len(diffRegions) > 0 {
			responseMap["diff_regions"] = diffRegions
			responseMap["diff_region_count"] = diffRegionCount
		}

	case "layout_integrity":
		// =================================================================
		// 4. Webレイアウト崩れ検証（Figma不要のビューポート整合性チェック）
		// =================================================================
		// Web 側レイアウト JSON のノード座標だけで、指定 CSS ビューポートでの
		// 横はみ出し (viewport_overflow_x) と親要素からの逸脱 (parent_overflow) を
		// 検出する。縦向き 768x1024 と横向き 1024x768 は幅が違うため、viewport_preset
		// で切り替えて両方検査する。figma_layout / figma_layout_path は受け付けない
		// (modeParamSupport で layout_tree 専用のまま)。

		// layout_tree と同じ経路で、web_layout にネイティブ JSON 配列が
		// 渡されても Marshal して文字列入力と同じ扱いにする。request.GetString だと
		// 非文字列は空文字に落ち、web_layout を指定済みなのに "either web_layout or
		// web_layout_path is required" という誤解を招くエラーになるため
		// (文字列・配列以外の型は inlineLayoutJSON が専用エラーを返す)。
		args := request.GetArguments()
		webInline, err := inlineLayoutJSON(args, "web_layout")
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("Layout integrity mode input error: %v", err)), nil
		}
		webLayoutPath, err := stringArg(request, "web_layout_path", "")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if webInline == "" && webLayoutPath == "" {
			if emptyErr := emptyLayoutInputError(args, "web_layout", "web_layout_path"); emptyErr != nil {
				return mcp.NewToolResultError(fmt.Sprintf("Layout integrity mode input error: %v", emptyErr)), nil
			}
		}
		webLayout, err := resolveLayoutInput(
			webInline, webLayoutPath,
			"web_layout", "web_layout_path")
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("Layout integrity mode input error: %v", err)), nil
		}

		preset, err := stringArg(request, "viewport_preset", "")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		presetW, presetH, err := comparator.ViewportSizeForPreset(preset)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		viewportW, viewportH := presetW, presetH
		if _, ok := args["viewport_width"]; ok {
			// 変換不能な値はサイレントに 0 へ落とさずエラーにする (floatArg, Issue #188)
			viewportW, err = floatArg(request, "viewport_width", viewportW)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			// NaN / Inf は floatArg で拒否済み。ここでは非正値のみを弾く。
			if viewportW <= 0 {
				return mcp.NewToolResultError("viewport_width must be greater than 0"), nil
			}
		}
		if _, ok := args["viewport_height"]; ok {
			viewportH, err = floatArg(request, "viewport_height", viewportH)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			// NaN / Inf は floatArg で拒否済み。ここでは非正値のみを弾く。
			if viewportH <= 0 {
				return mcp.NewToolResultError("viewport_height must be greater than 0"), nil
			}
		}

		ignoreList, err := parseIgnoreNodesArg(request, "Layout integrity")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		// 負の x/y は viewport_overflow_x（左はみ出し）要素の除外に必要。
		ignoreRegions, err := parseIgnoreRegionArg(request, "Layout integrity", true)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}

		maxDetails, err := intArg(request, "max_details", 0)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if maxDetails < 0 {
			return mcp.NewToolResultError("max_details must be >= 0 (0 = unlimited)."), nil
		}

		checkOverlap, err := boolArg(request, "check_overlap", false)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}

		integrityResult, err := comparator.CheckLayoutIntegrity(webLayout, viewportW, viewportH, ignoreList, ignoreRegions, checkOverlap)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("Layout integrity mode input error: %v", err)), nil
		}
		// details / issues を同じ max_details で切り詰める（issue_count は総数のまま）。
		// details は layout_tree と同じ LimitLayoutTreeDetails（Issue #629）。
		// issues も打ち切り、省略数は issues_omitted で返す (Issue #679 / #698)。
		// 要約行・ゼロ幾何の説明行など issue detail より前の行は max_details に関係なく残す。
		prefixLen := len(integrityResult.Details) - len(integrityResult.Issues)
		// LimitLayoutTreeDetails は先頭行を上限外で残すため、prefix 末尾の 1 行を
		// 渡して issue の detail だけを maxDetails 件に数える。
		limitedDetails := append([]string(nil), integrityResult.Details[:prefixLen-1]...)
		limitedIssueDetails, detailsOmitted := comparator.LimitLayoutTreeDetails(integrityResult.Details[prefixLen-1:], maxDetails)
		limitedDetails = append(limitedDetails, limitedIssueDetails...)
		integrityResult.Details = limitedDetails
		var issuesOmitted int
		integrityResult.Issues, issuesOmitted = comparator.LimitLayoutIntegrityIssues(integrityResult.Issues, maxDetails)

		responseMap = map[string]interface{}{
			"status":          integrityResult.Status,
			"mode":            "layout_integrity",
			"viewport_width":  integrityResult.ViewportWidth,
			"viewport_height": integrityResult.ViewportHeight,
			"checked_nodes":   integrityResult.CheckedNodes,
			// ignore 適用前の解析総数。0 件でも常時返し、checked_nodes が全件か
			// 比較できるようにする（Issue #1020）。
			"parsed_nodes": integrityResult.ParsedNodes,
			// ゼロ幾何で未検査になった件数。0 件でも常時返す（Issue #954）。
			"skipped_zero_geometry_nodes": integrityResult.SkippedZeroGeometryNodes,
			"parent_checked_nodes":        integrityResult.ParentCheckedNodes,
			"issue_count":                 integrityResult.IssueCount,
			"details":                     integrityResult.Details,
			"ignored_count":               integrityResult.IgnoredCount,
			"check_overlap":               checkOverlap,
		}
		// viewport_preset は実効ビューポートがプリセットと完全一致するときだけ
		// エコーする (Issue #923)。viewport_width / viewport_height の上書きで
		// 実効サイズがプリセットから変わった場合に名前を残すと、実際には検査して
		// いない向きで検査済みと読めるため、含めない。未指定時は既定名を解決し、
		// 前後空白は ViewportSizeForPreset と同じく除いて正規名で返す。
		// 一致しない場合に viewport_preset_overridden: true を付け、プリセット名を
		// 省いた理由 (上書き) を応答だけでも判別できるようにする (Issue #1029)。
		resolvedPreset := strings.TrimSpace(preset)
		if resolvedPreset == "" {
			resolvedPreset = comparator.ViewportPresetIPadPortrait
		}
		if integrityResult.ViewportWidth == presetW && integrityResult.ViewportHeight == presetH {
			responseMap["viewport_preset"] = resolvedPreset
		} else {
			responseMap["viewport_preset_overridden"] = true
		}
		// ignore_nodes / ignore_region で実際に除外したノード（過剰一致の検証用）。
		// layout_tree と同様、非空時のみ返す。
		if len(integrityResult.IgnoredNodes) > 0 {
			responseMap["ignored_nodes"] = integrityResult.IgnoredNodes
		}
		if integrityResult.IssueCount > 0 {
			responseMap["issues"] = integrityResult.Issues
		}
		if detailsOmitted > 0 {
			responseMap["details_omitted"] = detailsOmitted
		}
		if issuesOmitted > 0 {
			responseMap["issues_omitted"] = issuesOmitted
		}
		if len(integrityResult.UnmatchedIgnores) > 0 {
			responseMap["unmatched_ignores"] = integrityResult.UnmatchedIgnores
		}
		// ignore_region のうちどのノード中心とも重ならない領域（座標ミス等）。
		// layout_tree と同様、非空時のみ返す (Issue #208)。
		if len(integrityResult.UnmatchedIgnoreRegions) > 0 {
			responseMap["unmatched_ignore_regions"] = integrityResult.UnmatchedIgnoreRegions
		}
		// parent が空でないのに元リスト上のどの selector にも解決できない参照。
		// layout_tree と同様、非空時のみ返し status は変えない (Issue #460)。
		if len(integrityResult.UnresolvedParentRefs) > 0 {
			responseMap["unresolved_parent_refs"] = integrityResult.UnresolvedParentRefs
		}
		// 重複した Web selector（Web: '…' 形式）。layout_tree と同じフィールドで、
		// status / issue_count は変えない。非空時のみ返す (Issue #1424)。
		if len(integrityResult.DuplicateIdentifiers) > 0 {
			responseMap["duplicate_node_identifiers"] = integrityResult.DuplicateIdentifiers
		}
		// 2 回以上現れた Web selector（親参照は先勝ち）。layout_tree と同フィールドで、
		// status / issue_count は変えない。非空時のみ返す。
		if len(integrityResult.DuplicateWebSelectors) > 0 {
			responseMap["duplicate_web_selectors"] = integrityResult.DuplicateWebSelectors
		}
		// 接頭辞なしの重複 selector 一覧（Issue #1041）。layout_tree と同名で、非空時のみ。
		if len(integrityResult.DuplicateSelectors) > 0 {
			responseMap["duplicate_selectors"] = integrityResult.DuplicateSelectors
		}
		// 親の w/h が 0 以下のため parent_overflow をスキップした件数。
		// status は変えず可視化のみ (Issue #435)。
		if integrityResult.ParentOverflowSkippedZeroGeom > 0 {
			responseMap["parent_overflow_skipped_zero_geom"] = integrityResult.ParentOverflowSkippedZeroGeom
		}
		// 親 selector が重複していて parent_overflow をスキップした子の件数。非空時のみ返す。
		if integrityResult.ParentOverflowSkippedAmbiguousParent > 0 {
			responseMap["parent_overflow_skipped_ambiguous_parent"] = integrityResult.ParentOverflowSkippedAmbiguousParent
		}
		// 親の w/h が 0 以下で parent_overflow をスキップした子ごとの selector。
		// status は変えず、非空時のみ返す (Issue #1014)。
		if len(integrityResult.SkippedParentRefs) > 0 {
			responseMap["skipped_parent_refs"] = integrityResult.SkippedParentRefs
		}
		// w/h<=0 のため checkable から外した件数。一部だけ零サイズでも success と
		// 「全要素検査済み」を誤認させない（Issue #555）。1 以上のときのみ返す。
		if integrityResult.SkippedZeroGeometry > 0 {
			responseMap["skipped_zero_geometry"] = integrityResult.SkippedZeroGeometry
		}
		// 過半数ノードが明示的な w/h=0 のときの誤用検出（layout_tree と同方針。Issue #498）。
		// status / issue_count は非破壊。非空時のみ返す。
		if integrityResult.ZeroGeometryWarning != "" {
			responseMap["zero_geometry_warning"] = integrityResult.ZeroGeometryWarning
		}
		// 検査未実施（mismatch / skipped）で issue_count=0 のとき、合格と誤認させない理由。
		// status / issue_count は変えない。非空時のみ返す。
		if integrityResult.UncheckedReason != "" {
			responseMap["unchecked_reason"] = integrityResult.UncheckedReason
		}

	default:
		// 有効モードを列挙し、タイポ時にREADME等を見ずに1回のリトライで自己修復できるようにする
		return mcp.NewToolResultError(fmt.Sprintf("Unknown comparison mode: %s (valid modes: layout_tree, perceptual, strict, layout_integrity)", mode)), nil
	}

	// 成功時は差分画像が不要な呼び出し向け: 合否確定後に diff_image だけ空にする。
	// comparator は変更せず、generate_diff の既存挙動 (未指定時は生成) を保つ。
	// diff_on_mismatch / diff_image_content は冒頭で boolArg 済み。
	if diffOnMismatch {
		if status, _ := responseMap["status"].(string); status == "success" {
			if _, ok := responseMap["diff_image"]; ok {
				responseMap["diff_image"] = ""
			}
		}
	}

	// perceptual / strict: diff_image が空の理由を応答だけで判別できるよう、
	// generate_diff / diff_on_mismatch の実効値を返し、空のときは details に理由を足す。
	if mode == "perceptual" || mode == "strict" {
		// generate_diff は各モード分岐で boolArg 検証済み (ここでのエラーは起こらない)。
		generateDiff, _ := boolArg(request, "generate_diff", true)
		responseMap["generate_diff"] = generateDiff
		responseMap["diff_on_mismatch"] = diffOnMismatch
		if diffImage, _ := responseMap["diff_image"].(string); diffImage == "" {
			reason := ""
			if !generateDiff {
				reason = "diff image not generated (generate_diff=false)"
			} else if status, _ := responseMap["status"].(string); diffOnMismatch && status == "success" {
				reason = "diff image omitted (diff_on_mismatch=true, status=success)"
			}
			if reason != "" {
				if lines, ok := responseMap["details"].([]string); ok {
					responseMap["details"] = append(lines, reason)
				}
			}
		}
	}

	responseJSON, err := json.MarshalIndent(responseMap, "", "  ")
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to marshal comparison result: %v", err)), nil
	}
	jsonText := string(responseJSON)

	// MCP クライアントが差分 PNG をネイティブ描画できるよう、オプトイン時だけ
	// JSON テキストの後に image コンテンツを付ける。content[0] は従来どおり JSON。
	if diffImageContent {
		if diffImage, _ := responseMap["diff_image"].(string); diffImage != "" {
			if payload, ok := pngPayloadFromDiffImage(diffImage); ok {
				return &mcp.CallToolResult{
					Content: []mcp.Content{
						mcp.NewTextContent(jsonText),
						mcp.NewImageContent(payload, "image/png"),
					},
					StructuredContent: responseMap,
				}, nil
			}
		}
	}
	return mcp.NewToolResultStructured(responseMap, string(responseJSON)), nil
}

// pngPayloadFromDiffImage は JSON の diff_image (PNG data URI) から
// MCP ImageContent 用の素の base64 を取り出す。空や非 PNG なら ok=false。
func pngPayloadFromDiffImage(diffImage string) (string, bool) {
	const prefix = "data:image/png;base64,"
	if !strings.HasPrefix(diffImage, prefix) {
		return "", false
	}
	payload := diffImage[len(prefix):]
	if payload == "" {
		return "", false
	}
	return payload, true
}
