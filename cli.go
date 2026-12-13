package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
)

// errShowVersion は --version 指定時に parseCLIArgs が返す。
// runCLIWithIO は比較をせず終了コード 0 で返す。
var errShowVersion = errors.New("show version")

// mcpParamToCLIFlag は compare_design の MCP パラメータ名と CLI フラグの対応表。
// ツールエラー本文が MCP 名のまま出るとき、stderr へ CLI 側の直し方を追記する。
// mode は英語エラー文 ("… mode …") に誤マッチしやすいため載せない。
var mcpParamToCLIFlag = map[string]string{
	"image_path_a":          "--image-a",
	"image_path_b":          "--image-b",
	"image_a_base64":        "--image-a-base64",
	"image_b_base64":        "--image-b-base64",
	"figma_layout":          "--figma-layout",
	"web_layout":            "--web-layout",
	"figma_layout_path":     "--figma-layout-file",
	"web_layout_path":       "--web-layout-file",
	"threshold":             "--threshold",
	"min_match":             "--min-match",
	"pass_rate":             "--pass-rate",
	"absolute_tolerance_px": "--absolute-tolerance-px",
	"max_diff_pixels":       "--max-diff-pixels",
	"include_aa":            "--include-aa",
	"ignore_region":         "--ignore-region",
	"generate_diff":         "--generate-diff",
	"viewport_preset":       "--viewport-preset",
	"viewport_width":        "--viewport-width",
	"viewport_height":       "--viewport-height",
	"ignore_nodes":          "--ignore-nodes",
	"count_extra_web":       "--count-extra-web",
	"max_details":           "--max-details",
	"max_matched_details":   "--max-matched-details",
	"diff_on_mismatch":      "--diff-on-mismatch",
	"diff_image_content":    "--diff-image-content",
}

const (
	exitSuccess  = 0
	exitError    = 1
	exitMismatch = 2
)

// cliOptions holds CLI-only flags that are not compare_design tool arguments.
type cliOptions struct {
	DiffImageOut   string
	FailOnWarnings bool
}

// useCLI reports whether process arguments select one-shot CLI instead of stdio MCP.
func useCLI(osArgs []string) bool {
	return len(osArgs) > 1
}

// runCLI は compare_design を1回実行し、MCP ツールと同じ応答本文を stdout へ出す。
// エラー時の本文は stdout の JSON ストリームを汚染しないよう stderr へ出す。
// 終了コード: success=0 / mismatch（および success 以外の比較結果）=2 / エラー=1。
func runCLI(args []string) int {
	return runCLIWithIO(args, os.Stdin, os.Stdout, os.Stderr)
}

func runCLIWithIO(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	toolArgs, opts, err := parseCLIArgs(args, stdout, stderr)
	if err != nil {
		if err == flag.ErrHelp || err == errShowVersion {
			// 明示ヘルプ／--version の出力は parseCLIArgs が stdout へ書き済み。
			return exitSuccess
		}
		// parseCLIArgs は flag の自動出力を Discard しているため、ここが
		// パース／検証エラー本文の唯一の stderr 出力点になる。
		fmt.Fprintln(stderr, err)
		return exitError
	}
	// --image-a-base64 / --image-b-base64 の "-" は標準入力から読む
	// (大きな base64 をシェル引数で渡すと execve の引数長上限に当たるため)。
	if err := resolveStdinBase64Flags(toolArgs, stdin); err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	// 必須入力欠落を handler 到達前に CLI フラグ名で案内する。
	// MCP パラメータ名のまま出すと CLI では直し方が分からないため。
	mode, _ := toolArgs["mode"].(string)
	if err := validateCLIRequiredFlags(mode, toolArgs); err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}

	res, err := compareDesignHandler(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Arguments: toolArgs},
	})
	if err != nil {
		msg := err.Error()
		fmt.Fprintln(stderr, msg)
		writeCLIParamHints(stderr, msg)
		return exitError
	}

	text := toolResultText(res)
	if res.IsError {
		// stdout を JSON としてパースする呼び出し側に非 JSON テキストが混入するのを
		// 防ぐため、エラー本文は stderr へ出す (終了コード 1 で検知できる)。
		fmt.Fprintln(stderr, text)
		writeCLIParamHints(stderr, text)
		return exitError
	}
	outText := text
	if opts.DiffImageOut != "" {
		// 書き出しに失敗したら比較結果の JSON は出さず exit 1（既存のエラー経路と同じ）。
		var err error
		outText, err = writeCLIDiffImage(opts.DiffImageOut, text, stderr)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return exitError
		}
	}
	fmt.Fprintln(stdout, outText)
	code := exitCodeFromResultJSON(text)
	if opts.FailOnWarnings {
		if warnings := resultWarnings(text); len(warnings) > 0 {
			fmt.Fprintf(stderr, "warnings present: %s\n", strings.Join(warnings, "; "))
			return exitMismatch
		}
	}
	return code
}

// resolveStdinBase64Flags は --image-a-base64 / --image-b-base64 の値が "-" の
// とき、その値を stdin 全文で置き換える。stdin は1本しかないため両方の "-" は
// 同時に扱えず、読み取る前にエラーにする。読み込みは base64 ペイロード上限
// (maxImageBase64PayloadBytes) で頭打ちにし、終端の無い stdin でも無制限に
// 確保しない (Issue #958)。上限は除去前の生バイト数に適用する。
func resolveStdinBase64Flags(toolArgs map[string]any, stdin io.Reader) error {
	if toolArgs["image_a_base64"] == "-" && toolArgs["image_b_base64"] == "-" {
		return errors.New("only one of --image-a-base64 and --image-b-base64 can read from stdin")
	}
	for _, tc := range []struct {
		key  string
		flag string
	}{
		{"image_a_base64", "--image-a-base64"},
		{"image_b_base64", "--image-b-base64"},
	} {
		if toolArgs[tc.key] != "-" {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(stdin, maxImageBase64PayloadBytes+1))
		if err != nil {
			return fmt.Errorf("read %s from stdin: %w", tc.flag, err)
		}
		if int64(len(data)) > maxImageBase64PayloadBytes {
			return fmt.Errorf("read %s from stdin: input is larger than %d bytes (limit for base64 inputs; resize or crop the images before comparison)", tc.flag, maxImageBase64PayloadBytes)
		}
		toolArgs[tc.key] = string(data)
	}
	return nil
}

// readBase64FileFlag は --image-a-base64-file / --image-b-base64-file の
// ファイル内容をそのまま返す。stdin 版と同様に base64 ペイロード上限
// (maxImageBase64PayloadBytes) で頭打ちにし、巨大ファイルでも無制限に確保しない。
// 上限は除去前の生バイト数に適用する (data URI プレフィックスや空白の除去は
// resolveImageInput が行う)。
func readBase64FileFlag(path, flagName string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", flagName, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxImageBase64PayloadBytes+1))
	if err != nil {
		return "", fmt.Errorf("read %s: %w", flagName, err)
	}
	if int64(len(data)) > maxImageBase64PayloadBytes {
		return "", fmt.Errorf("read %s: input is larger than %d bytes (limit for base64 inputs; resize or crop the images before comparison)", flagName, maxImageBase64PayloadBytes)
	}
	return string(data), nil
}

// writeCLIDiffImage decodes result JSON's diff_image data URI and writes a PNG to path.
// It returns the JSON to print on stdout: diff_image blanked after a successful write,
// otherwise resultJSON unchanged. Empty diff_image skips the write and notes that on
// stderr (not an error).
func writeCLIDiffImage(path, resultJSON string, stderr io.Writer) (string, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(resultJSON), &m); err != nil {
		return "", fmt.Errorf("parse result JSON for --diff-image-out: %w", err)
	}
	var diffImage string
	if raw, ok := m["diff_image"]; ok {
		if err := json.Unmarshal(raw, &diffImage); err != nil {
			return "", fmt.Errorf("--diff-image-out: diff_image is not a string: %w", err)
		}
	}
	if diffImage == "" {
		fmt.Fprintln(stderr, "diff_image is empty; skipping --diff-image-out")
		return resultJSON, nil
	}
	payload, ok := pngPayloadFromDiffImage(diffImage)
	if !ok {
		return "", fmt.Errorf("--diff-image-out: diff_image is not a PNG data URI")
	}
	data, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return "", fmt.Errorf("decode diff_image for --diff-image-out: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("write --diff-image-out: %w", err)
	}
	// WriteFile のパーミッションは新規作成時にしか効かないため、既存ファイルを
	// 上書きした場合も 0600 へ揃える。
	if err := os.Chmod(path, 0o600); err != nil {
		return "", fmt.Errorf("write --diff-image-out: %w", err)
	}
	m["diff_image"] = json.RawMessage(`""`)
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode result JSON for --diff-image-out: %w", err)
	}
	return string(out), nil
}

// cliStringArgPresent は parseCLIArgs が map に載せた非空文字列引数の有無を返す。
func cliStringArgPresent(args map[string]any, key string) bool {
	v, ok := args[key]
	if !ok {
		return false
	}
	s, ok := v.(string)
	return ok && s != ""
}

// cliEmptySuffix は、必須フラグが空文字で渡された場合に「未指定」と区別する注記を返す (Issue #981)。
func cliEmptySuffix(args map[string]any, keys ...string) string {
	for _, key := range keys {
		if s, ok := args[key].(string); ok && s == "" {
			return fmt.Sprintf(" (%s is empty; an empty string is treated as not specified)", mcpParamToCLIFlag[key])
		}
	}
	return ""
}

// validateCLIRequiredFlags はモードごとの必須入力を CLI フラグ名で案内する。
// MCP ツール側の "either image_path_a or …" 文面は変えず、CLI 経路だけを置き換える。
// 未知モードは handler の Unknown comparison mode 案内に委ねる。
func validateCLIRequiredFlags(mode string, args map[string]any) error {
	switch mode {
	case "perceptual", "strict":
		hasA := cliStringArgPresent(args, "image_path_a") || cliStringArgPresent(args, "image_a_base64")
		hasB := cliStringArgPresent(args, "image_path_b") || cliStringArgPresent(args, "image_b_base64")
		if !hasA || !hasB {
			suffix := ""
			if !hasA {
				suffix = cliEmptySuffix(args, "image_path_a", "image_a_base64")
			} else {
				suffix = cliEmptySuffix(args, "image_path_b", "image_b_base64")
			}
			return fmt.Errorf("%s mode requires --image-a and --image-b (or --image-a-base64 / --image-b-base64)%s", mode, suffix)
		}
	case "layout_tree":
		hasFigma := cliStringArgPresent(args, "figma_layout") || cliStringArgPresent(args, "figma_layout_path")
		hasWeb := cliStringArgPresent(args, "web_layout") || cliStringArgPresent(args, "web_layout_path")
		if !hasFigma || !hasWeb {
			suffix := ""
			if !hasFigma {
				suffix = cliEmptySuffix(args, "figma_layout", "figma_layout_path")
			} else {
				suffix = cliEmptySuffix(args, "web_layout", "web_layout_path")
			}
			return fmt.Errorf("layout_tree mode requires --figma-layout-file and --web-layout-file (or --figma-layout / --web-layout)%s", suffix)
		}
	case "layout_integrity":
		if !cliStringArgPresent(args, "web_layout") && !cliStringArgPresent(args, "web_layout_path") {
			return fmt.Errorf("layout_integrity mode requires --web-layout-file (or --web-layout)%s", cliEmptySuffix(args, "web_layout", "web_layout_path"))
		}
	}
	return nil
}

// writeCLIParamHints はエラー本文に MCP パラメータ名が含まれるときだけ、
// 対応する CLI フラグを hint 行として追記する。CI のワンショット検証で
// MCP 名のままリトライして無駄打ちしないための案内。
func writeCLIParamHints(w io.Writer, msg string) {
	var params []string
	for param := range mcpParamToCLIFlag {
		if strings.Contains(msg, param) {
			params = append(params, param)
		}
	}
	if len(params) == 0 {
		return
	}
	sort.Strings(params)
	for _, param := range params {
		fmt.Fprintf(w, "hint: CLI flag is %s\n", mcpParamToCLIFlag[param])
	}
}

// writeUsage は CLI の使い方を w へ書く。明示ヘルプは stdout、パース／検証エラーは stderr。
func writeUsage(fs *flag.FlagSet, w io.Writer) {
	fmt.Fprintf(w, "Usage: design-compare --mode <layout_tree|perceptual|strict|layout_integrity> [options]\n")
	fmt.Fprintf(w, "       design-compare --version  (print version and exit)\n")
	fmt.Fprintf(w, "       design-compare          (no args: start stdio MCP server)\n")
	fmt.Fprintf(w, "Positional arguments are not accepted; specify images with --image-a / --image-b.\n\n")
	prev := fs.Output()
	fs.SetOutput(w)
	fs.PrintDefaults()
	fs.SetOutput(prev)
}

func parseCLIArgs(args []string, stdout, stderr io.Writer) (map[string]any, cliOptions, error) {
	fs := flag.NewFlagSet("design-compare", flag.ContinueOnError)
	// flag は ContinueOnError でも解析失敗時にエラー行を Output へ書く。
	// runCLIWithIO でも同じ行を出すと二重になるため Discard し、エラー本文は
	// 呼び出し元に一本化する。fs.Usage は stderr 用（検証エラーなど）のままにする。
	fs.SetOutput(io.Discard)
	// fs.Usage は stderr 用のまま（--mode 未指定などの検証エラー向け）。
	usageStderr := func() { writeUsage(fs, stderr) }
	fs.Usage = usageStderr

	// ここで定義するフラグは、下の fs.Visit の switch に必ず対応する case を
	// 持たせる（case が無いフラグは指定しても黙ってツール引数に渡らない）。
	// ツール引数にしない CLI 専用フラグは case を空にしてその旨を書く。
	// --version だけは switch より前に処理して return する。
	// toolArgs のキー集合は mcpParamToCLIFlag と一致させる
	// （TestParseCLIArgsMapsEveryToolFlag が両者のずれを検出する）。
	showVersion := fs.Bool("version", false, "Print version and exit")
	mode := fs.String("mode", "", "Comparison mode: layout_tree, perceptual, strict, or layout_integrity")
	imageA := fs.String("image-a", "", "Path to reference image A (maps to image_path_a)")
	imageB := fs.String("image-b", "", "Path to target image B (maps to image_path_b)")
	imageABase64 := fs.String("image-a-base64", "", "Base64 reference image A (maps to image_a_base64; mutually exclusive with --image-a and --image-a-base64-file; \"-\" reads base64 from stdin)")
	imageBBase64 := fs.String("image-b-base64", "", "Base64 target image B (maps to image_b_base64; mutually exclusive with --image-b and --image-b-base64-file; \"-\" reads base64 from stdin)")
	// CLI-only: ファイル内容を image_a_base64 / image_b_base64 へ詰める (Issue #972)。
	// 大きな base64 をシェル引数で渡すと execve の引数長上限に当たるため、ファイル版を用意する。
	imageABase64File := fs.String("image-a-base64-file", "", "Path to a file containing base64 reference image A (maps to image_a_base64; mutually exclusive with --image-a-base64)")
	imageBBase64File := fs.String("image-b-base64-file", "", "Path to a file containing base64 target image B (maps to image_b_base64; mutually exclusive with --image-b-base64)")
	figmaLayout := fs.String("figma-layout", "", "Inline Figma layout JSON (maps to figma_layout; mutually exclusive with --figma-layout-file)")
	webLayout := fs.String("web-layout", "", "Inline Web layout JSON (maps to web_layout; mutually exclusive with --web-layout-file)")
	figmaFile := fs.String("figma-layout-file", "", "Path to Figma layout JSON (maps to figma_layout_path)")
	webFile := fs.String("web-layout-file", "", "Path to Web layout JSON (maps to web_layout_path)")
	threshold := fs.Float64("threshold", 0, "Sensitivity threshold (mode-dependent; see compare_design)")
	minMatch := fs.Float64("min-match", 0, "Minimum match percentage for perceptual/strict (maps to min_match)")
	passRate := fs.Float64("pass-rate", 0, "Minimum match percentage for layout_tree (maps to pass_rate)")
	absoluteTolerancePx := fs.Float64("absolute-tolerance-px", 0, "Pixel tolerance for absolute-coordinate pairs in layout_tree (maps to absolute_tolerance_px; >= 0)")
	maxDiff := fs.Int("max-diff-pixels", 0, "Maximum differing pixels for strict (maps to max_diff_pixels)")
	includeAA := fs.Bool("include-aa", false, "Count anti-aliased pixels as diffs in strict mode (maps to include_aa)")
	ignoreRegion := fs.String("ignore-region", "", "Semicolon-separated x,y,w,h regions to ignore")
	generateDiff := fs.Bool("generate-diff", true, "Whether to generate a diff image (default true)")
	viewportPreset := fs.String("viewport-preset", "", "Viewport preset for layout_integrity: ipad_portrait or ipad_landscape (maps to viewport_preset)")
	viewportWidth := fs.Float64("viewport-width", 0, "CSS viewport width for layout_integrity (maps to viewport_width)")
	viewportHeight := fs.Float64("viewport-height", 0, "CSS viewport height for layout_integrity (maps to viewport_height)")
	ignoreNodes := fs.String("ignore-nodes", "", "Comma-separated node ids/names/selectors to exclude, or a JSON array of strings (maps to ignore_nodes)")
	countExtraWeb := fs.Bool("count-extra-web", false, "Count unmatched Web nodes in layout_tree match rate (maps to count_extra_web)")
	maxDetails := fs.Int("max-details", 0, "Max details lines for layout_tree and layout_integrity; 0 = unlimited (maps to max_details)")
	maxMatchedDetails := fs.Int("max-matched-details", 0, "Max 'Matched:' lines in layout_tree details; omitted = default 20, explicit 0 = unlimited (maps to max_matched_details)")
	diffOnMismatch := fs.Bool("diff-on-mismatch", false, "Only generate diff image on mismatch in perceptual/strict (maps to diff_on_mismatch)")
	// MCP と同じ引数名を受け付けるための対称性フラグ。CLI の出力は JSON テキスト
	// のみなので image コンテンツブロックは付かない（差分 PNG は応答 JSON の
	// diff_image、または --diff-image-out で得る）。
	diffImageContent := fs.Bool("diff-image-content", false, "Accepted for MCP parity; CLI output stays JSON-only (maps to diff_image_content)")
	// CLI-only: must not enter toolArgs (validateModeParams would reject it).
	diffImageOut := fs.String("diff-image-out", "", "Write decoded diff_image PNG to this path (CLI-only)")
	// --diff-out は --diff-image-out の別名 (Issue #966)。
	diffOut := fs.String("diff-out", "", "Alias for --diff-image-out: write decoded diff_image PNG to this path (CLI-only)")
	failOnWarnings := fs.Bool("fail-on-warnings", false, "Exit 2 when the result JSON has non-empty warnings (CLI-only)")

	// Parse は -h/--help でも Usage を呼ぶ。明示ヘルプは stdout だけにしたいので
	// 自動 Usage を抑え、行き先を分岐する。
	fs.Usage = func() {}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			writeUsage(fs, stdout)
			return nil, cliOptions{}, err
		}
		writeUsage(fs, stderr)
		return nil, cliOptions{}, err
	}
	fs.Usage = usageStderr
	if fs.NArg() > 0 {
		return nil, cliOptions{}, fmt.Errorf("unexpected non-flag argument(s): %s (positional arguments are not accepted; specify images with --image-a / --image-b; boolean flags need the --flag=value form)", strings.Join(fs.Args(), " "))
	}
	if *showVersion {
		fmt.Fprintf(stdout, "design-compare %s\n", version)
		return nil, cliOptions{}, errShowVersion
	}

	toolArgs := make(map[string]any)
	// fs.Visit のコールバックはエラーを返せないので、値の解釈エラーは変数に預けて後段で返す。
	var ignoreNodesErr error
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "mode":
			toolArgs["mode"] = *mode
		case "image-a":
			toolArgs["image_path_a"] = *imageA
		case "image-b":
			toolArgs["image_path_b"] = *imageB
		case "image-a-base64":
			toolArgs["image_a_base64"] = *imageABase64
		case "image-b-base64":
			toolArgs["image_b_base64"] = *imageBBase64
		case "image-a-base64-file", "image-b-base64-file":
			// CLI 専用: Visit では toolArgs に載せず、後段でファイル内容を詰める。
		case "figma-layout":
			toolArgs["figma_layout"] = *figmaLayout
		case "web-layout":
			toolArgs["web_layout"] = *webLayout
		case "figma-layout-file":
			toolArgs["figma_layout_path"] = *figmaFile
		case "web-layout-file":
			toolArgs["web_layout_path"] = *webFile
		case "threshold":
			toolArgs["threshold"] = *threshold
		case "min-match":
			toolArgs["min_match"] = *minMatch
		case "pass-rate":
			toolArgs["pass_rate"] = *passRate
		case "absolute-tolerance-px":
			toolArgs["absolute_tolerance_px"] = *absoluteTolerancePx
		case "max-diff-pixels":
			toolArgs["max_diff_pixels"] = *maxDiff
		case "include-aa":
			toolArgs["include_aa"] = *includeAA
		case "ignore-region":
			toolArgs["ignore_region"] = *ignoreRegion
		case "generate-diff":
			toolArgs["generate_diff"] = *generateDiff
		case "viewport-preset":
			toolArgs["viewport_preset"] = *viewportPreset
		case "viewport-width":
			toolArgs["viewport_width"] = *viewportWidth
		case "viewport-height":
			toolArgs["viewport_height"] = *viewportHeight
		case "ignore-nodes":
			val, err := ignoreNodesValue(*ignoreNodes)
			if err != nil {
				ignoreNodesErr = err
				return
			}
			toolArgs["ignore_nodes"] = val
		case "count-extra-web":
			toolArgs["count_extra_web"] = *countExtraWeb
		case "max-details":
			toolArgs["max_details"] = *maxDetails
		case "max-matched-details":
			toolArgs["max_matched_details"] = *maxMatchedDetails
		case "diff-on-mismatch":
			toolArgs["diff_on_mismatch"] = *diffOnMismatch
		case "diff-image-content":
			toolArgs["diff_image_content"] = *diffImageContent
		case "diff-image-out", "diff-out":
			// CLI 専用: ツール引数には載せない (validateModeParams が弾く)。
		case "fail-on-warnings":
			// CLI 専用: ツール引数には載せない (validateModeParams が弾く)。
			// 終了コードへの反映は runCLIWithIO が opts 経由で行う。
		}
	})
	if ignoreNodesErr != nil {
		fs.Usage()
		return nil, cliOptions{}, ignoreNodesErr
	}
	for _, tc := range []struct {
		inlineFlag, fileFlag string
		inline, filePath     *string
		key                  string
	}{
		{"--image-a-base64", "--image-a-base64-file", imageABase64, imageABase64File, "image_a_base64"},
		{"--image-b-base64", "--image-b-base64-file", imageBBase64, imageBBase64File, "image_b_base64"},
	} {
		if *tc.inline != "" && *tc.filePath != "" {
			fs.Usage()
			return nil, cliOptions{}, fmt.Errorf("only one of %s and %s can be specified", tc.inlineFlag, tc.fileFlag)
		}
		if *tc.filePath != "" {
			content, err := readBase64FileFlag(*tc.filePath, tc.fileFlag)
			if err != nil {
				fs.Usage()
				return nil, cliOptions{}, err
			}
			toolArgs[tc.key] = content
		}
	}
	if *diffImageOut != "" && *diffOut != "" && *diffImageOut != *diffOut {
		fs.Usage()
		return nil, cliOptions{}, fmt.Errorf("--diff-out and --diff-image-out must specify the same path (got %q and %q)", *diffOut, *diffImageOut)
	}
	diffOutPath := *diffImageOut
	if *diffOut != "" {
		diffOutPath = *diffOut
	}
	opts := cliOptions{DiffImageOut: diffOutPath, FailOnWarnings: *failOnWarnings}
	// --mode は CLI の必須入口。未指定のまま handler へ渡すと MCP 向けの
	// RequireString 文言だけが出て直し方が分からないため、ここで Usage と
	// 有効値を案内する (未知モード時の案内方針と揃える)。
	if _, ok := toolArgs["mode"]; !ok {
		fs.Usage()
		return nil, opts, fmt.Errorf("--mode is required (valid modes: layout_tree, perceptual, strict, layout_integrity); see --help")
	}
	return toolArgs, opts, nil
}

// ignoreNodesValue は --ignore-nodes の値をツール引数向けに解釈する。
// カンマ区切り文字列はそのまま返し、'[' で始まる値は JSON 文字列配列として
// []string にする（compare_design の ignore_nodes と同じ入力互換, Issue #829）。
// '[' で始まる以上は JSON 配列として読めるべきなので、壊れた JSON や
// 非文字列要素は黙って文字列扱いにせず明示エラーにする。
func ignoreNodesValue(raw string) (any, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "[") {
		return raw, nil
	}
	var list []string
	if err := json.Unmarshal([]byte(trimmed), &list); err != nil {
		return nil, fmt.Errorf("--ignore-nodes: value starting with '[' must be a JSON array of strings: %v", err)
	}
	return list, nil
}

func toolResultText(res *mcp.CallToolResult) string {
	if res == nil || len(res.Content) == 0 {
		return ""
	}
	if tc, ok := res.Content[0].(mcp.TextContent); ok {
		return tc.Text
	}
	return fmt.Sprintf("%v", res.Content[0])
}

// resultWarnings は応答 JSON の warnings (文字列配列) を返す。
// JSON として読めない／warnings が文字列配列でないときは nil を返す
// (終了コードは exitCodeFromResultJSON の判定をそのまま使う)。
func resultWarnings(text string) []string {
	var m struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		return nil
	}
	return m.Warnings
}

func exitCodeFromResultJSON(text string) int {
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		return exitError
	}
	status, _ := m["status"].(string)
	if status == "success" {
		return exitSuccess
	}
	if status != "" {
		return exitMismatch
	}
	return exitError
}
