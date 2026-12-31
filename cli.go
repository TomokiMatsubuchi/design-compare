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

	"design-compare/comparator"

	"github.com/mark3labs/mcp-go/mcp"
)

// errShowVersion は --version 指定時に parseCLIArgs が返す。
// runCLIWithIO は比較をせず終了コード 0 で返す。
var errShowVersion = errors.New("show version")

// errParseReported は、フラグ解析・検証エラーの本文と Usage を parseCLIArgs が stderr へ
// 書き済みであることを示す。runCLIWithIO は errors.Is で判定して本文の再出力を省く。
var errParseReported = errors.New("parse error already reported")

// reportedParseError は元のエラーメッセージを保ったまま errParseReported と一致する。
type reportedParseError struct{ error }

func (e reportedParseError) Unwrap() error { return e.error }

func (reportedParseError) Is(target error) bool { return target == errParseReported }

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
	"check_overlap":         "--check-overlap",
	"max_details":           "--max-details",
	"max_diff_cells":        "--max-diff-cells",
	"max_matched_details":   "--max-matched-details",
	"diff_on_mismatch":      "--diff-on-mismatch",
	"diff_image_content":    "--diff-image-content",
}

// mcpPathParamReplacer は入力系 MCP パラメータ名を CLI フラグ名へ置換する。
// figma_layout が figma_layout_path の一部に誤一致しないよう、長い名前を先に並べる。
var mcpPathParamReplacer = strings.NewReplacer(
	"figma_layout_path", "--figma-layout-file",
	"web_layout_path", "--web-layout-file",
	"image_path_a", "--image-a",
	"image_path_b", "--image-b",
	"image_a_base64", "--image-a-base64",
	"image_b_base64", "--image-b-base64",
	"figma_layout", "--figma-layout",
	"web_layout", "--web-layout",
)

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
		// flag 解析・検証エラーは本文→Usage の順で parseCLIArgs が書き済み。
		// それ以外のエラー本文はここが唯一の stderr 出力点になる。
		if !errors.Is(err, errParseReported) {
			fmt.Fprintln(stderr, err)
		}
		writeCLIParamHints(stderr, err.Error())
		return exitError
	}
	// 値が "-" のフラグ (--image-a / --image-b / --image-a-base64 /
	// --image-b-base64 / --*-layout-file / --*-layout) は標準入力から読む
	// (大きな base64 や巨大な layout JSON をシェル引数で渡すと execve の
	// 引数長上限に当たるため)。
	if err := resolveStdinFlags(toolArgs, stdin); err != nil {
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
	// layout_tree / layout_integrity は diff_image を生成しないため、
	// 書き出し指定は「差分が空」と誤認させず明示エラーにする (Issue #1621)。
	if opts.DiffImageOut != "" && mode != "perceptual" && mode != "strict" {
		fmt.Fprintf(stderr, "--diff-image-out is only supported in perceptual and strict modes (mode %s does not produce diff_image)\n", mode)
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
		text = mcpPathParamReplacer.Replace(text)
		fmt.Fprintln(stderr, text)
		writeCLIParamHints(stderr, text)
		return exitError
	}
	outText := text
	if opts.DiffImageOut != "" {
		if conflictFlag := diffImageOutInputConflict(opts.DiffImageOut, toolArgs); conflictFlag != "" {
			// 入力ファイルを差分 PNG で上書きしないよう、書き出しだけを中止する。
			// 比較結果の JSON は stdout へ残す。
			fmt.Fprintln(stdout, text)
			writeCLIWarnings(stderr, text)
			fmt.Fprintf(stderr, "--diff-image-out must not overwrite an input file (%s): %s\n", conflictFlag, opts.DiffImageOut)
			return exitError
		}
		// 書き出しに失敗したら比較結果の JSON は出さず exit 1（既存のエラー経路と同じ）。
		var err error
		outText, err = writeCLIDiffImage(opts.DiffImageOut, text, stderr)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return exitError
		}
	}
	fmt.Fprintln(stdout, outText)
	writeCLIWarnings(stderr, text)
	code := exitCodeFromResultJSON(text)
	if opts.FailOnWarnings {
		if warnings := resultWarnings(text); len(warnings) > 0 {
			fmt.Fprintf(stderr, "warnings present: %s\n", strings.Join(warnings, "; "))
			return exitMismatch
		}
	}
	return code
}

// stdin 画像 (生バイト) と layout JSON の読み込み上限。既定はそれぞれ画像
// path 入力 (comparator.MaxInputFileBytes) と layout path 入力
// (maxLayoutJSONBytes) の上限に合わせ、テストで小さく上書きできるよう var にする。
var (
	maxStdinImageBytes  = int64(comparator.MaxInputFileBytes)
	maxStdinLayoutBytes = int64(maxLayoutJSONBytes)
)

// readStdinLimited は stdin を limit バイトまで読み、超過を明示エラーにする。
// 終端の無い stdin でも無制限に確保しないため limit+1 バイトで頭打ちにする。
func readStdinLimited(stdin io.Reader, flag string, limit int64, limitNote string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(stdin, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s from stdin: %w", flag, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("read %s from stdin: input is larger than %d bytes (%s)", flag, limit, limitNote)
	}
	return data, nil
}

// resolveStdinFlags は値が "-" のフラグを stdin 全文で置き換える (Issue #1049)。
// stdin は1本しかないため "-" フラグは同時に1つまでとし、読み取る前にエラーにする。
//   - --image-a-base64 / --image-b-base64: stdin の base64 テキストをそのまま載せる
//     (上限 maxImageBase64PayloadBytes, Issue #958)。
//   - --image-a / --image-b: stdin の生画像バイト列を base64 化して
//     image_a_base64 / image_b_base64 へ載せ、path キーは消す
//     (上限 maxStdinImageBytes、画像 path 入力と同じ)。
//   - --figma-layout-file / --web-layout-file: stdin の JSON を
//     figma_layout / web_layout へ載せ、path キーは消す
//     (上限 maxStdinLayoutBytes、layout path 入力と同じ)。
//   - --figma-layout / --web-layout: stdin の JSON をそのまま載せる。
//
// 対になる入力 (例: --image-a と --image-a-base64) が既に指定されているときは
// stdin で黙って上書きせず、読み取り前に排他エラーを返す。
// MCP サーバー側 (readLocalFile) は stdin が JSON-RPC のため変更しない。
func resolveStdinFlags(toolArgs map[string]any, stdin io.Reader) error {
	const (
		kindBase64Text   = "base64-text"
		kindImage        = "image"
		kindLayout       = "layout"
		kindLayoutInline = "layout-inline"
	)
	type consumer struct {
		key           string // 値が "-" のキー
		flag          string
		kind          string
		targetKey     string // 結果を載せるキー (image/layout-file のときは key と異なる)
		counterpart   string // 同時に指定できない対のキー (無ければ空)
		counterpartFl string
	}
	consumers := []consumer{
		{"image_a_base64", "--image-a-base64", kindBase64Text, "image_a_base64", "", ""},
		{"image_b_base64", "--image-b-base64", kindBase64Text, "image_b_base64", "", ""},
		{"image_path_a", "--image-a", kindImage, "image_a_base64", "image_a_base64", "--image-a-base64"},
		{"image_path_b", "--image-b", kindImage, "image_b_base64", "image_b_base64", "--image-b-base64"},
		{"figma_layout_path", "--figma-layout-file", kindLayout, "figma_layout", "figma_layout", "--figma-layout"},
		{"web_layout_path", "--web-layout-file", kindLayout, "web_layout", "web_layout", "--web-layout"},
		{"figma_layout", "--figma-layout", kindLayoutInline, "figma_layout", "figma_layout_path", "--figma-layout-file"},
		{"web_layout", "--web-layout", kindLayoutInline, "web_layout", "web_layout_path", "--web-layout-file"},
	}
	var selected *consumer
	var selectedFlags []string
	for i := range consumers {
		c := &consumers[i]
		if toolArgs[c.key] != "-" {
			continue
		}
		selectedFlags = append(selectedFlags, c.flag)
		selected = c
	}
	if len(selectedFlags) > 1 {
		return fmt.Errorf("only one flag can read from stdin (got %s)", strings.Join(selectedFlags, ", "))
	}
	if selected == nil {
		return nil
	}
	if selected.counterpart != "" && cliStringArgPresent(toolArgs, selected.counterpart) {
		return fmt.Errorf("only one of %s and %s can be specified", selected.flag, selected.counterpartFl)
	}
	var (
		data []byte
		err  error
	)
	switch selected.kind {
	case kindBase64Text:
		data, err = readStdinLimited(stdin, selected.flag, maxImageBase64PayloadBytes, "limit for base64 inputs; resize or crop the images before comparison")
	case kindImage:
		data, err = readStdinLimited(stdin, selected.flag, maxStdinImageBytes, "limit for image inputs; resize or crop the images before comparison")
	default:
		data, err = readStdinLimited(stdin, selected.flag, maxStdinLayoutBytes, "limit for layout JSON inputs")
	}
	if err != nil {
		return err
	}
	if selected.kind == kindImage {
		toolArgs[selected.targetKey] = base64.StdEncoding.EncodeToString(data)
	} else {
		toolArgs[selected.targetKey] = string(data)
	}
	if selected.targetKey != selected.key {
		delete(toolArgs, selected.key)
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

// diffImageOutInputConflict reports the input flag whose file is the same as outPath.
// os.Stat follows symlinks and os.SameFile detects hard links and relative-path aliases.
func diffImageOutInputConflict(outPath string, toolArgs map[string]any) string {
	outInfo, err := os.Stat(outPath)
	if err != nil {
		return ""
	}
	inputs := []struct {
		key  string
		flag string
	}{
		{"image_path_a", "--image-a"},
		{"image_path_b", "--image-b"},
		{"figma_layout_path", "--figma-layout-file"},
		{"web_layout_path", "--web-layout-file"},
	}
	for _, input := range inputs {
		path, ok := toolArgs[input.key].(string)
		if !ok || path == "" {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if os.SameFile(outInfo, info) {
			return input.flag
		}
	}
	return ""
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
	// diff_image を空にする理由が JSON だけで読めるよう、details が配列のときだけ
	// 書き出し先を1行追記する (Issue #1728)。
	if raw, ok := m["details"]; ok {
		var lines []string
		if err := json.Unmarshal(raw, &lines); err == nil {
			lines = append(lines, fmt.Sprintf("diff image written to %s (diff_image is empty)", path))
			if encoded, err := json.Marshal(lines); err == nil {
				m["details"] = encoded
			}
		}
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

// cliHintToken はエラー本文のトークンを MCP パラメータ名と比較できる形へ正規化する。
// 単一引用符 (parameter 'x')、末尾の区切り (: , ; ))、Go flag エラーの先頭ハイフン
// (-x) を落とし、位置引数の "param=value" は左辺だけを見る。二重引用符付きの
// ノード名 ("x") や拡張子付きのパス (x.png) はそのまま残るため一致しない。
func cliHintToken(tok string) string {
	tok = strings.TrimRight(tok, ":,;)")
	tok = strings.Trim(tok, "'")
	tok = strings.TrimLeft(tok, "-")
	if i := strings.IndexByte(tok, '='); i >= 0 {
		tok = tok[:i]
	}
	return tok
}

// writeCLIParamHints はエラー本文に MCP パラメータ名のトークンが含まれるときだけ、
// 対応する CLI フラグを hint 行として追記する。CI のワンショット検証で
// MCP 名のままリトライして無駄打ちしないための案内。
func writeCLIParamHints(w io.Writer, msg string) {
	seen := make(map[string]bool)
	for _, field := range strings.Fields(msg) {
		if param := cliHintToken(field); mcpParamToCLIFlag[param] != "" {
			seen[param] = true
		}
	}
	if len(seen) == 0 {
		return
	}
	params := make([]string, 0, len(seen))
	for param := range seen {
		params = append(params, param)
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
	fmt.Fprintf(w, "Positional arguments are not accepted; specify images with --image-a / --image-b.\n")
	fmt.Fprintf(w, "Exit codes: 0 = success, 2 = mismatch, 1 = error\n\n")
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
	// 検証エラーは原因行を先に stderr へ書き、そのあと Usage を書く。
	// runCLIWithIO が本文を再出力しないよう reportedParseError で包む。
	reportUsageError := func(err error) error {
		fmt.Fprintln(stderr, err)
		fs.Usage()
		return reportedParseError{err}
	}

	// ここで定義するフラグは、下の fs.Visit の switch に必ず対応する case を
	// 持たせる（case が無いフラグは指定しても黙ってツール引数に渡らない）。
	// ツール引数にしない CLI 専用フラグは case を空にしてその旨を書く。
	// --version だけは switch より前に処理して return する。
	// toolArgs のキー集合は mcpParamToCLIFlag と一致させる
	// （TestParseCLIArgsMapsEveryToolFlag が両者のずれを検出する）。
	showVersion := fs.Bool("version", false, "Print version and exit")
	mode := fs.String("mode", "", "Comparison mode: layout_tree, perceptual, strict, or layout_integrity")
	imageA := fs.String("image-a", "", "Path to reference image A (maps to image_path_a; \"-\" reads raw image bytes from stdin and maps to image_a_base64)")
	imageB := fs.String("image-b", "", "Path to target image B (maps to image_path_b; \"-\" reads raw image bytes from stdin and maps to image_b_base64)")
	imageABase64 := fs.String("image-a-base64", "", "Base64 reference image A (maps to image_a_base64; mutually exclusive with --image-a and --image-a-base64-file; \"-\" reads base64 from stdin)")
	imageBBase64 := fs.String("image-b-base64", "", "Base64 target image B (maps to image_b_base64; mutually exclusive with --image-b and --image-b-base64-file; \"-\" reads base64 from stdin)")
	// CLI-only: ファイル内容を image_a_base64 / image_b_base64 へ詰める (Issue #972)。
	// 大きな base64 をシェル引数で渡すと execve の引数長上限に当たるため、ファイル版を用意する。
	imageABase64File := fs.String("image-a-base64-file", "", "Path to a file containing base64 reference image A (maps to image_a_base64; mutually exclusive with --image-a-base64)")
	imageBBase64File := fs.String("image-b-base64-file", "", "Path to a file containing base64 target image B (maps to image_b_base64; mutually exclusive with --image-b-base64)")
	figmaLayout := fs.String("figma-layout", "", "Inline Figma layout JSON (maps to figma_layout; mutually exclusive with --figma-layout-file; \"-\" reads JSON from stdin)")
	webLayout := fs.String("web-layout", "", "Inline Web layout JSON (maps to web_layout; mutually exclusive with --web-layout-file; \"-\" reads JSON from stdin)")
	figmaFile := fs.String("figma-layout-file", "", "Path to Figma layout JSON (maps to figma_layout_path; \"-\" reads JSON from stdin and maps to figma_layout)")
	webFile := fs.String("web-layout-file", "", "Path to Web layout JSON (maps to web_layout_path; \"-\" reads JSON from stdin and maps to web_layout)")
	threshold := fs.Float64("threshold", 0, "Sensitivity threshold: 0.0-1.0 for layout_tree (default 0.15) and strict (default 0.1); alias of --min-match for perceptual (default 98.0) (maps to threshold; see README.md §4)")
	minMatch := fs.Float64("min-match", 0, "Minimum match percentage for perceptual/strict (maps to min_match; default 98.0 for perceptual, none for strict)")
	passRate := fs.Float64("pass-rate", 0, "Minimum match percentage for layout_tree (maps to pass_rate; default 98.0)")
	absoluteTolerancePx := fs.Float64("absolute-tolerance-px", 0, "Pixel tolerance for absolute-coordinate pairs in layout_tree (maps to absolute_tolerance_px; >= 0)")
	maxDiff := fs.Int("max-diff-pixels", 0, "Maximum differing pixels for strict (maps to max_diff_pixels; default 0 = any differing pixel is a mismatch)")
	includeAA := fs.Bool("include-aa", false, "Count anti-aliased pixels as diffs in strict mode (maps to include_aa)")
	var ignoreRegion onceString
	fs.Var(&ignoreRegion, "ignore-region", "Semicolon-separated x,y,w,h regions to ignore, or a JSON array of \"x,y,w,h\" strings (maps to ignore_region; specify once, join multiple regions with ';')")
	generateDiff := fs.Bool("generate-diff", true, "Whether to generate a diff image")
	viewportPreset := fs.String("viewport-preset", "", "Viewport preset for layout_integrity: ipad_portrait or ipad_landscape (maps to viewport_preset)")
	viewportWidth := fs.Float64("viewport-width", 0, "CSS viewport width for layout_integrity (maps to viewport_width)")
	viewportHeight := fs.Float64("viewport-height", 0, "CSS viewport height for layout_integrity (maps to viewport_height)")
	var ignoreNodes onceString
	fs.Var(&ignoreNodes, "ignore-nodes", "Comma-separated node ids/names/selectors to exclude, or a JSON array of strings (maps to ignore_nodes; specify once, join multiple values with ',')")
	countExtraWeb := fs.Bool("count-extra-web", false, "Count unmatched Web nodes in layout_tree match rate (maps to count_extra_web)")
	checkOverlap := fs.Bool("check-overlap", false, "Report sibling_overlap issues in layout_integrity (maps to check_overlap)")
	maxDetails := fs.Int("max-details", 0, "Max details lines for layout_tree and layout_integrity; 0 = unlimited (maps to max_details)")
	maxDiffCells := fs.Int("max-diff-cells", 0, "Max diff_cells entries for perceptual; 0 = unlimited (maps to max_diff_cells)")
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
		// 最初に読む行が原因になるよう、エラー本文を Usage より先に書く。
		if name, ok := strings.CutPrefix(err.Error(), "flag provided but not defined: -"); ok && strings.Contains(name, "_") {
			if hyphen := strings.ReplaceAll(name, "_", "-"); fs.Lookup(hyphen) != nil {
				err = fmt.Errorf("unknown flag --%s; the CLI flag is --%s (MCP parameter name is %s)", name, hyphen, name)
			}
		}
		fmt.Fprintln(stderr, err)
		writeUsage(fs, stderr)
		return nil, cliOptions{}, reportedParseError{err}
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
	var ignoreListErr error
	var emptyFlagErr error
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "image-a", "image-b", "image-a-base64", "image-b-base64",
			"figma-layout", "web-layout", "figma-layout-file", "web-layout-file",
			"ignore-region", "ignore-nodes", "viewport-preset":
			// 未設定のシェル変数展開などで空文字が渡ると、後段で「入力が必須」と
			// 読めるエラーになるため、ここで値が空だと明示する。
			if f.Value.String() == "" {
				if emptyFlagErr == nil {
					emptyFlagErr = fmt.Errorf("--%s requires a non-empty value (got an empty string; check the shell variable is set)", f.Name)
				}
				return
			}
		}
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
			val, err := ignoreListValue("--ignore-region", "semicolon-separated", ignoreRegion.val, false)
			if err != nil {
				if ignoreListErr == nil {
					ignoreListErr = err
				}
				return
			}
			toolArgs["ignore_region"] = val
		case "generate-diff":
			toolArgs["generate_diff"] = *generateDiff
		case "viewport-preset":
			toolArgs["viewport_preset"] = *viewportPreset
		case "viewport-width":
			toolArgs["viewport_width"] = *viewportWidth
		case "viewport-height":
			toolArgs["viewport_height"] = *viewportHeight
		case "ignore-nodes":
			val, err := ignoreListValue("--ignore-nodes", "comma-separated", ignoreNodes.val, true)
			if err != nil {
				if ignoreListErr == nil {
					ignoreListErr = err
				}
				return
			}
			toolArgs["ignore_nodes"] = val
		case "count-extra-web":
			toolArgs["count_extra_web"] = *countExtraWeb
		case "check-overlap":
			toolArgs["check_overlap"] = *checkOverlap
		case "max-details":
			toolArgs["max_details"] = *maxDetails
		case "max-diff-cells":
			toolArgs["max_diff_cells"] = *maxDiffCells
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
	if emptyFlagErr != nil {
		return nil, cliOptions{}, reportUsageError(emptyFlagErr)
	}
	if ignoreListErr != nil {
		return nil, cliOptions{}, reportUsageError(ignoreListErr)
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
			return nil, cliOptions{}, reportUsageError(fmt.Errorf("only one of %s and %s can be specified", tc.inlineFlag, tc.fileFlag))
		}
		if *tc.filePath != "" {
			content, err := readBase64FileFlag(*tc.filePath, tc.fileFlag)
			if err != nil {
				return nil, cliOptions{}, reportUsageError(err)
			}
			toolArgs[tc.key] = content
		}
	}
	if *diffImageOut != "" && *diffOut != "" && *diffImageOut != *diffOut {
		return nil, cliOptions{}, reportUsageError(fmt.Errorf("--diff-out and --diff-image-out must specify the same path (got %q and %q)", *diffOut, *diffImageOut))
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
		return nil, opts, reportUsageError(fmt.Errorf("--mode is required (valid modes: layout_tree, perceptual, strict, layout_integrity); see --help"))
	}
	if m, _ := toolArgs["mode"].(string); m == "" {
		return nil, opts, reportUsageError(fmt.Errorf("--mode is empty (valid modes: layout_tree, perceptual, strict, layout_integrity); see --help"))
	}
	// --generate-diff=false は diff_image を生成しないため、--diff-image-out と
	// 併用すると書き出すものが無いまま成功終了してしまう。矛盾を指定時に弾く
	// (diff_on_mismatch=true で success になり diff_image が空になるのは既存どおり)。
	if gd, ok := toolArgs["generate_diff"].(bool); ok && !gd && opts.DiffImageOut != "" {
		return nil, opts, reportUsageError(fmt.Errorf("--diff-image-out requires a diff image, but --generate-diff=false disables it; drop --generate-diff=false (or use --diff-on-mismatch to skip the diff only when the comparison succeeds)"))
	}
	// インライン JSON 用フラグへのファイルパス誤指定は、後段だと原因の分からない
	// JSON パースエラーになるため、ここで正しいフラグを案内する (Issue #1441)。
	// "-" は resolveStdinFlags が stdin として扱うので対象外。
	for _, tc := range []struct{ inlineFlag, value, fileFlag, pathKey string }{
		{"--figma-layout", *figmaLayout, "--figma-layout-file", "figma_layout_path"},
		{"--web-layout", *webLayout, "--web-layout-file", "web_layout_path"},
	} {
		trimmed := strings.TrimSpace(tc.value)
		if tc.value == "-" || strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{") {
			continue
		}
		if info, err := os.Stat(tc.value); err == nil && !info.IsDir() {
			return nil, cliOptions{}, fmt.Errorf("%s looks like a file path; use %s (%s)", tc.inlineFlag, tc.fileFlag, tc.pathKey)
		}
	}
	return toolArgs, opts, nil
}

// onceString は 2 回以上指定されると最後の値で前の値を黙って捨てる
// fs.String の代わりに、重複指定を明示エラーにする flag.Value。
type onceString struct {
	val string
	set bool
}

func (o *onceString) String() string {
	if o == nil {
		return ""
	}
	return o.val
}

func (o *onceString) Set(s string) error {
	if o.set {
		return errors.New("specified more than once; pass it once and join multiple values with the separator")
	}
	o.val, o.set = s, true
	return nil
}

// ignoreListValue は --ignore-nodes / --ignore-region の値をツール引数向けに解釈する。
// 区切り文字列はそのまま返し、'[' で始まる値は有効な JSON なら JSON 文字列配列として
// []string にする（compare_design の ignore_nodes / ignore_region と同じ入力互換, Issue #829, #1409）。
// allowCSSSelector が true のとき（--ignore-nodes）、JSON として不正な値は CSS の属性セレクタ
// （例: [data-testid=ad]）としてそのまま返す (Issue #1796)。有効な JSON だが非文字列要素・
// null 要素の場合は黙って文字列扱いにせず、区切り文字形式を案内するエラーにする。
func ignoreListValue(flagName, sepHint, raw string, allowCSSSelector bool) (any, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "[") {
		return raw, nil
	}
	if allowCSSSelector && !json.Valid([]byte(trimmed)) {
		return raw, nil
	}
	var ptrs []*string
	if err := json.Unmarshal([]byte(trimmed), &ptrs); err != nil {
		return nil, fmt.Errorf("%s: value starting with '[' must be a JSON array of strings (or pass a %s string): %v", flagName, sepHint, err)
	}
	list := make([]string, 0, len(ptrs))
	for _, p := range ptrs {
		if p == nil {
			return nil, fmt.Errorf("%s: value starting with '[' must be a JSON array of strings (or pass a %s string): null element", flagName, sepHint)
		}
		list = append(list, *p)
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

// writeCLIWarnings は応答 JSON の warnings (文字列配列) を "warning: ..." として
// stderr へ 1 行ずつ書く。終了コードは変えない (空洞な合格にログ上で気づくため)。
func writeCLIWarnings(w io.Writer, resultJSON string) {
	for _, warning := range resultWarnings(resultJSON) {
		fmt.Fprintf(w, "warning: %s\n", warning)
	}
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
