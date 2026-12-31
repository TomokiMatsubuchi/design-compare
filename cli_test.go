package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"image/color"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUseCLI(t *testing.T) {
	if useCLI([]string{"design-compare"}) {
		t.Fatal("no extra args must keep stdio MCP mode")
	}
	if !useCLI([]string{"design-compare", "--mode", "strict"}) {
		t.Fatal("extra args must select CLI mode")
	}
}

func TestParseCLIArgsMapsFlags(t *testing.T) {
	var stderr bytes.Buffer
	got, opts, err := parseCLIArgs([]string{
		"--mode", "strict",
		"--image-a", "a.png",
		"--image-b", "b.png",
		"--image-a-base64", "aaa",
		"--image-b-base64", "bbb",
		"--threshold", "0.2",
		"--min-match", "99",
		"--max-diff-pixels", "3",
		"--include-aa",
		"--ignore-region", "0,0,1,1",
		"--generate-diff=true",
		"--diff-image-out", "out.png",
		"--fail-on-warnings",
		"--diff-image-content",
	}, io.Discard, &stderr)
	if err != nil {
		t.Fatalf("parseCLIArgs: %v", err)
	}
	if opts.DiffImageOut != "out.png" {
		t.Errorf("DiffImageOut=%q", opts.DiffImageOut)
	}
	if _, ok := got["diff_image_out"]; ok {
		t.Errorf("diff-image-out must not enter toolArgs: %v", got)
	}
	if !opts.FailOnWarnings {
		t.Errorf("FailOnWarnings should be true when --fail-on-warnings is given: %+v", opts)
	}
	if _, ok := got["fail_on_warnings"]; ok {
		t.Errorf("fail-on-warnings must not enter toolArgs: %v", got)
	}
	if got["mode"] != "strict" {
		t.Errorf("mode=%v", got["mode"])
	}
	if got["image_path_a"] != "a.png" || got["image_path_b"] != "b.png" {
		t.Errorf("image paths: %v", got)
	}
	if got["image_a_base64"] != "aaa" || got["image_b_base64"] != "bbb" {
		t.Errorf("image base64: %v", got)
	}
	if got["threshold"] != 0.2 {
		t.Errorf("threshold=%v", got["threshold"])
	}
	if got["min_match"] != 99.0 {
		t.Errorf("min_match=%v", got["min_match"])
	}
	if got["max_diff_pixels"] != 3 {
		t.Errorf("max_diff_pixels=%v", got["max_diff_pixels"])
	}
	if got["include_aa"] != true {
		t.Errorf("include_aa=%v", got["include_aa"])
	}
	if got["ignore_region"] != "0,0,1,1" {
		t.Errorf("ignore_region=%v", got["ignore_region"])
	}
	if got["generate_diff"] != true {
		t.Errorf("generate_diff=%v", got["generate_diff"])
	}
	if got["diff_image_content"] != true {
		t.Errorf("diff_image_content=%v", got["diff_image_content"])
	}

	figmaInline := `[{"id":"1","name":"card","x":0,"y":0,"w":400,"h":300}]`
	webInline := `[{"selector":"#card","x":0,"y":0,"w":400,"h":300}]`
	gotLayout, _, err := parseCLIArgs([]string{
		"--mode", "layout_tree",
		"--figma-layout", figmaInline,
		"--web-layout", webInline,
		"--figma-layout-file", "figma.json",
		"--web-layout-file", "web.json",
	}, io.Discard, &stderr)
	if err != nil {
		t.Fatalf("parseCLIArgs layout: %v", err)
	}
	if gotLayout["figma_layout"] != figmaInline {
		t.Errorf("figma_layout=%v", gotLayout["figma_layout"])
	}
	if gotLayout["web_layout"] != webInline {
		t.Errorf("web_layout=%v", gotLayout["web_layout"])
	}
	if gotLayout["figma_layout_path"] != "figma.json" {
		t.Errorf("figma_layout_path=%v", gotLayout["figma_layout_path"])
	}
	if gotLayout["web_layout_path"] != "web.json" {
		t.Errorf("web_layout_path=%v", gotLayout["web_layout_path"])
	}
}

func TestParseCLIArgsRejectsUnexpectedArgs(t *testing.T) {
	var stderr bytes.Buffer
	_, _, err := parseCLIArgs([]string{
		"--mode", "strict",
		"--image-a", "a.png",
		"--image-b", "b.png",
		"--generate-diff", "false",
		"--max-diff-pixels", "100",
	}, io.Discard, &stderr)
	if err == nil {
		t.Fatal("expected error for space-separated boolean value")
	}
	msg := err.Error()
	if !strings.Contains(msg, "unexpected non-flag argument(s): false") {
		t.Errorf("error should mention unexpected false, got %q", msg)
	}
	if !strings.Contains(msg, "--flag=value") {
		t.Errorf("error should hint --flag=value form, got %q", msg)
	}

	_, _, err = parseCLIArgs([]string{
		"--mode", "strict",
		"--image-a", "a.png",
		"--image-b", "b.png",
		"--include-aa", "false",
		"--min-match", "99",
	}, io.Discard, &stderr)
	if err == nil {
		t.Fatal("expected error for space-separated --include-aa value")
	}
	msg = err.Error()
	if !strings.Contains(msg, "unexpected non-flag argument(s): false") {
		t.Errorf("error should mention unexpected false, got %q", msg)
	}
	// Go flag は最初の非フラグで打ち切るため、後続の --min-match も残存引数に含まれる。
	if !strings.Contains(msg, "--min-match") {
		t.Errorf("error should list flags dropped after space-separated boolean, got %q", msg)
	}

	got, _, err := parseCLIArgs([]string{
		"--mode", "strict",
		"--image-a", "a.png",
		"--image-b", "b.png",
		"--generate-diff=false",
		"--max-diff-pixels", "100",
	}, io.Discard, &stderr)
	if err != nil {
		t.Fatalf("equals form must succeed: %v", err)
	}
	if got["generate_diff"] != false {
		t.Errorf("generate_diff=%v", got["generate_diff"])
	}
	if got["max_diff_pixels"] != 100 {
		t.Errorf("max_diff_pixels=%v", got["max_diff_pixels"])
	}
}

func TestParseCLIArgsOmitsUnsetFlags(t *testing.T) {
	var stderr bytes.Buffer
	got, opts, err := parseCLIArgs([]string{"--mode", "perceptual", "--image-a", "a.png", "--image-b", "b.png"}, io.Discard, &stderr)
	if err != nil {
		t.Fatalf("parseCLIArgs: %v", err)
	}
	if opts.DiffImageOut != "" {
		t.Errorf("unset DiffImageOut should be empty, got %q", opts.DiffImageOut)
	}
	if opts.FailOnWarnings {
		t.Errorf("unset FailOnWarnings should be false, got %+v", opts)
	}
	for _, key := range []string{
		"threshold", "min_match", "pass_rate", "max_diff_pixels", "include_aa",
		"ignore_region", "generate_diff", "image_a_base64", "image_b_base64",
		"figma_layout", "web_layout",
		"figma_layout_path", "web_layout_path",
		"viewport_preset", "viewport_width", "viewport_height", "ignore_nodes",
		"count_extra_web", "check_overlap", "max_details", "max_diff_cells", "diff_on_mismatch", "diff_image_content",
	} {
		if _, ok := got[key]; ok {
			t.Errorf("unset flag %s should not be in args: %v", key, got)
		}
	}
}

// TestParseCLIArgsMapsEveryToolFlag は mcpParamToCLIFlag に載る全パラメータが
// fs.Visit の switch 経由で toolArgs に入ることを、両方向のキー集合一致で検証する。
// フラグ定義と mapping を追加して Visit の case を忘れると欠落側で、case の
// キー名を打ち間違えると余剰側で落ちる。全フラグに同じ値 "1" を渡しても、
// parseCLIArgs は値の妥当性を見ないので型ごとの代表値は不要。
func TestParseCLIArgsMapsEveryToolFlag(t *testing.T) {
	if _, ok := mcpParamToCLIFlag["mode"]; ok {
		t.Fatalf("mode is the CLI entry flag, not a tool flag in the mapping: %v", mcpParamToCLIFlag)
	}
	args := []string{"--mode=1"}
	for _, flag := range mcpParamToCLIFlag {
		args = append(args, flag+"=1")
	}
	var stderr bytes.Buffer
	got, _, err := parseCLIArgs(args, io.Discard, &stderr)
	if err != nil {
		t.Fatalf("parseCLIArgs(%v): %v", args, err)
	}
	for param := range mcpParamToCLIFlag {
		if _, ok := got[param]; !ok {
			t.Errorf("param %s is missing from toolArgs; add a case for %s in the fs.Visit switch: %v", param, mcpParamToCLIFlag[param], got)
		}
	}
	want := len(mcpParamToCLIFlag) + 1 // + mode
	if len(got) != want {
		t.Errorf("toolArgs has %d keys, want %d (+mode): %v", len(got), want, got)
	}
	for key := range got {
		if key == "mode" {
			continue
		}
		if _, ok := mcpParamToCLIFlag[key]; !ok {
			t.Errorf("toolArgs key %s is not in mcpParamToCLIFlag: %v", key, got)
		}
	}
}

// TestCLIExposesEveryToolParam は compare_design が受け付けるパラメータ
// (modeParamSupport のキー) と CLI フラグ (mcpParamToCLIFlag) の集合が一致することを
// 検証する。ツール側にだけパラメータを足すと CLI 利用者だけがその値を渡せなくなる
// (image_a_base64 / image_b_base64 が該当した, Issue #837)。CLI に出さないと
// 決めたパラメータだけを cliUnsupportedToolParams に理由付きで明示する。
func TestCLIExposesEveryToolParam(t *testing.T) {
	// CLI 非対応のままにするツールパラメータ。現在は空 (diff_image_content も
	// #827 で --diff-image-content を持つ)。
	cliUnsupportedToolParams := map[string]bool{}
	for param := range modeParamSupport {
		flagName, hasFlag := mcpParamToCLIFlag[param]
		if cliUnsupportedToolParams[param] {
			if hasFlag {
				t.Errorf("%s is listed in cliUnsupportedToolParams but has %s in mcpParamToCLIFlag", param, flagName)
			}
			continue
		}
		if !hasFlag {
			t.Errorf("tool param %s has no CLI flag; add one in parseCLIArgs or list it in cliUnsupportedToolParams", param)
		}
	}
	for param, flagName := range mcpParamToCLIFlag {
		if _, ok := modeParamSupport[param]; !ok {
			t.Errorf("mcpParamToCLIFlag maps %s to %s but compare_design has no such param", param, flagName)
		}
	}
}

func TestParseCLIArgsMapsMaxDiffCells(t *testing.T) {
	var stderr bytes.Buffer
	got, _, err := parseCLIArgs([]string{
		"--mode", "perceptual", "--image-a", "a.png", "--image-b", "b.png",
		"--max-diff-cells", "32",
	}, io.Discard, &stderr)
	if err != nil {
		t.Fatalf("parseCLIArgs: %v", err)
	}
	if got["max_diff_cells"] != 32 {
		t.Errorf("max_diff_cells=%v, want 32", got["max_diff_cells"])
	}
}

func TestParseCLIArgsMapsViewportAndLayoutFlags(t *testing.T) {
	var stderr bytes.Buffer
	got, _, err := parseCLIArgs([]string{
		"--mode", "layout_integrity",
		"--web-layout-file", "web.json",
		"--viewport-preset", "ipad_landscape",
		"--viewport-width", "1024",
		"--viewport-height", "768",
		"--ignore-nodes", ".ad-*,nav",
		"--count-extra-web",
		"--check-overlap",
		"--max-details", "5",
		"--diff-on-mismatch",
	}, io.Discard, &stderr)
	if err != nil {
		t.Fatalf("parseCLIArgs: %v", err)
	}
	if got["mode"] != "layout_integrity" {
		t.Errorf("mode=%v", got["mode"])
	}
	if got["web_layout_path"] != "web.json" {
		t.Errorf("web_layout_path=%v", got["web_layout_path"])
	}
	if got["viewport_preset"] != "ipad_landscape" {
		t.Errorf("viewport_preset=%v", got["viewport_preset"])
	}
	if got["viewport_width"] != 1024.0 {
		t.Errorf("viewport_width=%v", got["viewport_width"])
	}
	if got["viewport_height"] != 768.0 {
		t.Errorf("viewport_height=%v", got["viewport_height"])
	}
	if got["ignore_nodes"] != ".ad-*,nav" {
		t.Errorf("ignore_nodes=%v", got["ignore_nodes"])
	}
	if got["count_extra_web"] != true {
		t.Errorf("count_extra_web=%v", got["count_extra_web"])
	}
	if got["check_overlap"] != true {
		t.Errorf("check_overlap=%v", got["check_overlap"])
	}
	if got["max_details"] != 5 {
		t.Errorf("max_details=%v", got["max_details"])
	}
	if got["diff_on_mismatch"] != true {
		t.Errorf("diff_on_mismatch=%v", got["diff_on_mismatch"])
	}
}

// TestParseCLIArgsIgnoreNodesJSONArray は --ignore-nodes が JSON 文字列配列でも
// 受け付けられ、[]string として toolArgs に載ることを固定する (Issue #829)。
// 有効な JSON の非文字列要素・null 要素は黙って文字列扱いにせずエラーにする。
// JSON として不正な値は CSS 属性セレクタとして文字列のまま扱う (Issue #1796)。
func TestParseCLIArgsIgnoreNodesJSONArray(t *testing.T) {
	t.Run("json_array_becomes_string_slice", func(t *testing.T) {
		var stderr bytes.Buffer
		got, _, err := parseCLIArgs([]string{"--mode", "layout_tree", "--ignore-nodes", ` ["#ad", ".cookie"] `}, io.Discard, &stderr)
		if err != nil {
			t.Fatalf("parseCLIArgs: %v", err)
		}
		list, ok := got["ignore_nodes"].([]string)
		if !ok {
			t.Fatalf("ignore_nodes=%v, want []string", got["ignore_nodes"])
		}
		want := []string{"#ad", ".cookie"}
		if len(list) != len(want) || list[0] != want[0] || list[1] != want[1] {
			t.Errorf("ignore_nodes=%v, want %v", list, want)
		}
	})

	t.Run("comma_string_stays_string", func(t *testing.T) {
		var stderr bytes.Buffer
		got, _, err := parseCLIArgs([]string{"--mode", "layout_tree", "--ignore-nodes", ".ad-*,nav"}, io.Discard, &stderr)
		if err != nil {
			t.Fatalf("parseCLIArgs: %v", err)
		}
		if got["ignore_nodes"] != ".ad-*,nav" {
			t.Errorf("ignore_nodes=%v, want the comma-separated string", got["ignore_nodes"])
		}
	})

	t.Run("css_attribute_selector_stays_string", func(t *testing.T) {
		var stderr bytes.Buffer
		got, _, err := parseCLIArgs([]string{"--mode", "layout_tree", "--ignore-nodes", "[data-testid=ad]"}, io.Discard, &stderr)
		if err != nil {
			t.Fatalf("parseCLIArgs: %v", err)
		}
		if got["ignore_nodes"] != "[data-testid=ad]" {
			t.Errorf("ignore_nodes=%v, want the CSS attribute selector string", got["ignore_nodes"])
		}
	})

	t.Run("broken_json_stays_string", func(t *testing.T) {
		var stderr bytes.Buffer
		got, _, err := parseCLIArgs([]string{"--mode", "layout_tree", "--ignore-nodes", `["#ad"`}, io.Discard, &stderr)
		if err != nil {
			t.Fatalf("parseCLIArgs: %v", err)
		}
		if got["ignore_nodes"] != `["#ad"` {
			t.Errorf("ignore_nodes=%v, want the raw string", got["ignore_nodes"])
		}
	})

	for name, value := range map[string]string{
		"non_string_item": `["#ad",1]`,
		"null_item":       `["#ad",null]`,
	} {
		t.Run(name+"_is_rejected", func(t *testing.T) {
			var stderr bytes.Buffer
			if _, _, err := parseCLIArgs([]string{"--mode", "layout_tree", "--ignore-nodes", value}, io.Discard, &stderr); err == nil {
				t.Fatalf("parseCLIArgs(%q) must fail", value)
			} else if !strings.Contains(err.Error(), "--ignore-nodes") {
				t.Errorf("error should name the flag, got %q", err)
			} else if !strings.Contains(err.Error(), "comma-separated") {
				t.Errorf("error should suggest the comma-separated form, got %q", err)
			}
		})
	}
}

// TestParseCLIArgsIgnoreRegionJSONArray は --ignore-region が JSON 文字列配列でも
// 受け付けられ、[]string として toolArgs に載ることを固定する (Issue #1409)。
// '[' で始まる値は JSON 配列として読む前提なので、壊れた JSON・非文字列要素・
// null 要素は黙って文字列扱いにせず、セミコロン区切り形式を案内するエラーにする。
func TestParseCLIArgsIgnoreRegionJSONArray(t *testing.T) {
	t.Run("json_array_becomes_string_slice", func(t *testing.T) {
		var stderr bytes.Buffer
		got, _, err := parseCLIArgs([]string{"--mode", "layout_tree", "--ignore-region", ` ["0,0,4,8", "10,0,4,8"] `}, io.Discard, &stderr)
		if err != nil {
			t.Fatalf("parseCLIArgs: %v", err)
		}
		list, ok := got["ignore_region"].([]string)
		if !ok {
			t.Fatalf("ignore_region=%v, want []string", got["ignore_region"])
		}
		want := []string{"0,0,4,8", "10,0,4,8"}
		if len(list) != len(want) || list[0] != want[0] || list[1] != want[1] {
			t.Errorf("ignore_region=%v, want %v", list, want)
		}
	})

	t.Run("semicolon_string_stays_string", func(t *testing.T) {
		var stderr bytes.Buffer
		got, _, err := parseCLIArgs([]string{"--mode", "layout_tree", "--ignore-region", "0,0,4,8;10,0,4,8"}, io.Discard, &stderr)
		if err != nil {
			t.Fatalf("parseCLIArgs: %v", err)
		}
		if got["ignore_region"] != "0,0,4,8;10,0,4,8" {
			t.Errorf("ignore_region=%v, want the semicolon-separated string", got["ignore_region"])
		}
	})

	for name, value := range map[string]string{
		"broken_json":     `["0,0,4,8"`,
		"non_string_item": `[0,0,4,8]`,
		"null_item":       `["0,0,4,8",null]`,
	} {
		t.Run(name+"_is_rejected", func(t *testing.T) {
			var stderr bytes.Buffer
			if _, _, err := parseCLIArgs([]string{"--mode", "layout_tree", "--ignore-region", value}, io.Discard, &stderr); err == nil {
				t.Fatalf("parseCLIArgs(%q) must fail", value)
			} else if !strings.Contains(err.Error(), "--ignore-region") {
				t.Errorf("error should name the flag, got %q", err)
			} else if !strings.Contains(err.Error(), "semicolon-separated") {
				t.Errorf("error should suggest the semicolon-separated form, got %q", err)
			}
		})
	}
}

// TestRunCLIIgnoreNodesJSONArray は --ignore-nodes の JSON 配列が layout_tree の
// 比較まで届き、指定したノードが ignored_nodes として除外されることを固定する
// (Issue #829)。
func TestRunCLIIgnoreNodesJSONArray(t *testing.T) {
	figma := `[{"id":"1","name":"a","x":0,"y":0,"w":10,"h":10},{"id":"2","name":"ad","x":100,"y":0,"w":10,"h":10}]`
	web := `[{"selector":".a","x":0,"y":0,"w":10,"h":10},{"selector":".ad","x":50,"y":0,"w":10,"h":10}]`

	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{
		"--mode", "layout_tree",
		"--figma-layout", figma,
		"--web-layout", web,
		"--ignore-nodes", `["ad", ".ad"]`,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitSuccess {
		t.Fatalf("exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	var result map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.String())
	}
	if result["status"] != "success" {
		t.Errorf("status=%v, want success", result["status"])
	}
	ignored, _ := result["ignored_nodes"].([]any)
	if len(ignored) != 2 || ignored[0] != "figma:2" || ignored[1] != "web:.ad" {
		t.Errorf("ignored_nodes=%v, want [figma:2 web:.ad]", result["ignored_nodes"])
	}
}

// TestRunCLIIgnoreRegionJSONArray は --ignore-region の JSON 配列が layout_tree の
// 比較まで届き、指定した領域内のノードが ignored_nodes として除外されることを固定する
// (Issue #1409)。
func TestRunCLIIgnoreRegionJSONArray(t *testing.T) {
	figma := `[{"id":"1","name":"a","x":0,"y":0,"w":10,"h":10},{"id":"2","name":"ad","x":100,"y":0,"w":10,"h":10}]`
	web := `[{"selector":".a","x":0,"y":0,"w":10,"h":10},{"selector":".ad","x":50,"y":0,"w":10,"h":10}]`

	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{
		"--mode", "layout_tree",
		"--figma-layout", figma,
		"--web-layout", web,
		"--ignore-region", `["100,0,10,10","50,0,10,10"]`,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitSuccess {
		t.Fatalf("exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	var result map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.String())
	}
	if result["status"] != "success" {
		t.Errorf("status=%v, want success", result["status"])
	}
	ignored, _ := result["ignored_nodes"].([]any)
	if len(ignored) != 2 || ignored[0] != "figma:2" || ignored[1] != "web:.ad" {
		t.Errorf("ignored_nodes=%v, want [figma:2 web:.ad]", result["ignored_nodes"])
	}
}

// TestRunCLIIgnoreNodesJSONArrayIssue1409 は Issue #1409 の最小再現。マーカーなしの
// ignore エントリ "card" が Figma ノード名 "card" と Web セレクタ "#card" の両方に
// 一致して両側1ノードずつが除外され、ignored_count=2・unmatched_ignores 省略になる。
// 全ノード除外で status は "skipped" となり exit success ではないため、ここでは
// exit code を assert しない。
func TestRunCLIIgnoreNodesJSONArrayIssue1409(t *testing.T) {
	figma := `[{"id":"a","name":"card","x":0,"y":0,"w":400,"h":300}]`
	web := `[{"selector":"#card","x":0,"y":0,"w":400,"h":300}]`

	var stdout, stderr bytes.Buffer
	runCLIWithIO([]string{
		"--mode", "layout_tree",
		"--figma-layout", figma,
		"--web-layout", web,
		"--ignore-nodes", `["card"]`,
	}, strings.NewReader(""), &stdout, &stderr)

	var result map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("stdout is not JSON: %v\nstderr=%s\n%s", err, stderr.String(), stdout.String())
	}
	if _, ok := result["unmatched_ignores"]; ok {
		t.Errorf("unmatched_ignores should be absent, got %v", result["unmatched_ignores"])
	}
	if ignoredCount, _ := result["ignored_count"].(float64); ignoredCount != 2 {
		t.Errorf("ignored_count=%v, want 2", result["ignored_count"])
	}
}

func TestParseCLIArgsHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	_, _, err := parseCLIArgs([]string{"-h"}, &stdout, &stderr)
	if err != flag.ErrHelp {
		t.Fatalf("expected flag.ErrHelp, got %v", err)
	}
	help := stdout.String()
	if !strings.Contains(help, "Usage:") {
		t.Errorf("help output missing Usage on stdout: %q", help)
	}
	if !strings.Contains(help, "Positional arguments are not accepted") {
		t.Errorf("help output missing positional-args hint: %q", help)
	}
	if !strings.Contains(help, "Exit codes: 0 = success, 2 = mismatch, 1 = error") {
		t.Errorf("help output missing exit codes line: %q", help)
	}
	for _, want := range []string{
		"0.0-1.0 for layout_tree (default 0.15)",
		"alias of --min-match for perceptual (default 98.0)",
		"see README.md §4",
		"default 98.0 for perceptual, none for strict",
		"pass_rate; default 98.0",
		"default 0 = any differing pixel is a mismatch",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("help output missing %q: %q", want, help)
		}
	}
	if strings.Contains(help, "compare_design") {
		t.Errorf("help must not point CLI users at MCP tool compare_design: %q", help)
	}
	if n := strings.Count(help, "(default true)"); n != 1 || strings.Contains(help, "(default true) (default true)") {
		t.Errorf("(default true) should appear once per flag help, got %q", help)
	}
	if !strings.Contains(help, "diff-image-out") {
		t.Errorf("help should list --diff-image-out, got %q", help)
	}
	if !strings.Contains(help, "design-compare --version") {
		t.Errorf("help output missing --version usage line: %q", help)
	}
	if stderr.Len() != 0 {
		t.Errorf("explicit help must not write Usage to stderr, got %q", stderr.String())
	}
}

func TestParseCLIArgsVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	_, _, err := parseCLIArgs([]string{"--version"}, &stdout, &stderr)
	if err != errShowVersion {
		t.Fatalf("expected errShowVersion, got %v", err)
	}
	want := "design-compare " + version + "\n"
	if stdout.String() != want {
		t.Errorf("stdout=%q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Errorf("--version must leave stderr empty, got %q", stderr.String())
	}
}

func TestParseCLIArgsRequiresMode(t *testing.T) {
	var stderr bytes.Buffer
	_, _, err := parseCLIArgs([]string{"--image-a", "a.png", "--image-b", "b.png"}, io.Discard, &stderr)
	if err == nil {
		t.Fatal("expected error when --mode is omitted")
	}
	msg := err.Error()
	if !strings.Contains(msg, "--mode is required") {
		t.Errorf("error should say --mode is required, got %q", msg)
	}
	for _, mode := range []string{"layout_tree", "perceptual", "strict", "layout_integrity"} {
		if !strings.Contains(msg, mode) {
			t.Errorf("error should list valid mode %q, got %q", mode, msg)
		}
	}
	if !strings.Contains(msg, "--help") {
		t.Errorf("error should point to --help, got %q", msg)
	}
	usage := stderr.String()
	if !strings.Contains(usage, "Usage:") {
		t.Errorf("missing --mode should print Usage to stderr, got %q", usage)
	}
}

func TestParseCLIArgsRejectsDiffImageOutWithGenerateDiffFalse(t *testing.T) {
	var stderr bytes.Buffer
	_, _, err := parseCLIArgs([]string{
		"--mode", "strict",
		"--image-a", "a.png",
		"--image-b", "b.png",
		"--generate-diff=false",
		"--diff-image-out", "out.png",
	}, io.Discard, &stderr)
	if err == nil {
		t.Fatal("expected error for --diff-image-out with --generate-diff=false")
	}
	msg := err.Error()
	if !strings.Contains(msg, "--diff-image-out requires a diff image, but --generate-diff=false disables it") {
		t.Errorf("error should explain the conflict, got %q", msg)
	}
	if !strings.Contains(msg, "--diff-on-mismatch") {
		t.Errorf("error should suggest --diff-on-mismatch, got %q", msg)
	}

	// diff_on_mismatch=true は success 時に diff_image が空になるだけなので許容する。
	if _, _, err := parseCLIArgs([]string{
		"--mode", "strict",
		"--image-a", "a.png",
		"--image-b", "b.png",
		"--diff-on-mismatch",
		"--diff-image-out", "out.png",
	}, io.Discard, &stderr); err != nil {
		t.Fatalf("--diff-on-mismatch with --diff-image-out must succeed: %v", err)
	}
}

func TestParseCLIArgsRejectsPositionalArgs(t *testing.T) {
	var stderr bytes.Buffer
	_, _, err := parseCLIArgs([]string{
		"a.png", "b.png",
		"--mode", "strict",
		"--image-a", "a.png",
		"--image-b", "b.png",
	}, io.Discard, &stderr)
	if err == nil {
		t.Fatal("expected error for leading positional arguments")
	}
	msg := err.Error()
	if !strings.Contains(msg, "unexpected non-flag argument(s):") {
		t.Errorf("error missing unexpected-args prefix: %q", msg)
	}
	if !strings.Contains(msg, "a.png") || !strings.Contains(msg, "b.png") {
		t.Errorf("error should list leftover args: %q", msg)
	}
	// Go flag stops at the first non-flag, so --mode and later stay in Args().
	if !strings.Contains(msg, "--mode") {
		t.Errorf("error should list unparsed flags after positionals: %q", msg)
	}
}

func TestRunCLIStrictMatchAndMismatch(t *testing.T) {
	tmp := t.TempDir()
	pathA := saveTempImage(t, tmp, "a.png", generateSolidImage(8, 8, color.White))
	pathB := saveTempImage(t, tmp, "b.png", generateSolidImage(8, 8, color.White))
	pathC := saveTempImage(t, tmp, "c.png", generateSolidImage(8, 8, color.Black))

	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{
		"--mode", "strict",
		"--image-a", pathA,
		"--image-b", pathB,
		"--generate-diff=false",
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitSuccess {
		t.Fatalf("match exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	var result map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.String())
	}
	if result["status"] != "success" || result["mode"] != "strict" {
		t.Errorf("unexpected result: %v", result)
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLIWithIO([]string{
		"--mode", "strict",
		"--image-a", pathA,
		"--image-b", pathC,
		"--generate-diff=false",
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitMismatch {
		t.Fatalf("mismatch exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("mismatch stdout is not JSON: %v\n%s", err, stdout.String())
	}
	if result["status"] != "mismatch" {
		t.Errorf("status=%v", result["status"])
	}
}

// TestRunCLIDiffImageContent は --diff-image-content が CLI で受け付けられ
// (未定義フラグの exit 1 にならない)、stdout が従来どおり応答 JSON テキストのみ
// であることを固定する。CLI には image コンテンツブロックを置く場所がないため、
// フラグ無しの出力と完全に一致する (差分 PNG は diff_image フィールドで得る)。
func TestRunCLIDiffImageContent(t *testing.T) {
	tmp := t.TempDir()
	pathA := saveTempImage(t, tmp, "a.png", generateSolidImage(8, 8, color.White))
	pathB := saveTempImage(t, tmp, "b.png", generateSolidImage(8, 8, color.Black))

	run := func(extra ...string) (int, string) {
		args := []string{"--mode", "strict", "--image-a", pathA, "--image-b", pathB}
		var stdout, stderr bytes.Buffer
		code := runCLIWithIO(append(args, extra...), strings.NewReader(""), &stdout, &stderr)
		return code, stdout.String()
	}
	codePlain, plain := run()
	codeContent, withContent := run("--diff-image-content")
	if codeContent != codePlain {
		t.Fatalf("exit=%d with --diff-image-content, want %d", codeContent, codePlain)
	}
	if withContent != plain {
		t.Errorf("--diff-image-content must not change stdout:\nwith=%q\nwithout=%q", withContent, plain)
	}

	// stdout は単一の JSON 文書で、diff_image は従来どおり data URI のまま。
	dec := json.NewDecoder(strings.NewReader(withContent))
	var result map[string]any
	if err := dec.Decode(&result); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, withContent)
	}
	if dec.More() {
		t.Errorf("stdout must hold a single JSON document: %q", withContent)
	}
	if got, _ := result["diff_image"].(string); !strings.HasPrefix(got, "data:image/png;base64,") {
		t.Errorf("diff_image=%q, want PNG data URI", got)
	}
}

func TestRunCLILayoutTree(t *testing.T) {
	tmp := t.TempDir()
	figma := `[{"id":"1","name":"a","x":0,"y":0,"w":10,"h":10}]`
	web := `[{"selector":".a","x":0,"y":0,"w":10,"h":10}]`
	figmaPath := filepath.Join(tmp, "figma.json")
	webPath := filepath.Join(tmp, "web.json")
	if err := os.WriteFile(figmaPath, []byte(figma), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(webPath, []byte(web), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{
		"--mode", "layout_tree",
		"--figma-layout-file", figmaPath,
		"--web-layout-file", webPath,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitSuccess {
		t.Fatalf("exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	var result map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.String())
	}
	if result["status"] != "success" || result["mode"] != "layout_tree" {
		t.Errorf("unexpected result: %v", result)
	}
}

// TestRunCLILayoutTreeInline は一時ファイルなしで --figma-layout / --web-layout の
// インライン JSON が layout_tree 比較に通り、exit 0 になることを固定する (Issue #704)。
func TestRunCLILayoutTreeInline(t *testing.T) {
	figma := `[{"id":"1","name":"a","x":0,"y":0,"w":10,"h":10}]`
	web := `[{"selector":".a","x":0,"y":0,"w":10,"h":10}]`

	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{
		"--mode", "layout_tree",
		"--figma-layout", figma,
		"--web-layout", web,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitSuccess {
		t.Fatalf("inline layout exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	var result map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.String())
	}
	if result["status"] != "success" || result["mode"] != "layout_tree" {
		t.Errorf("unexpected result: %v", result)
	}
}

// TestRunCLILayoutInlineAndFileConflict は --figma-layout と --figma-layout-file の
// 併用が resolveLayoutInput の排他エラーで exit 1 になることを固定する (Issue #704)。
func TestRunCLILayoutInlineAndFileConflict(t *testing.T) {
	tmp := t.TempDir()
	figma := `[{"id":"1","name":"a","x":0,"y":0,"w":10,"h":10}]`
	web := `[{"selector":".a","x":0,"y":0,"w":10,"h":10}]`
	figmaPath := filepath.Join(tmp, "figma.json")
	if err := os.WriteFile(figmaPath, []byte(figma), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{
		"--mode", "layout_tree",
		"--figma-layout", figma,
		"--figma-layout-file", figmaPath,
		"--web-layout", web,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitError {
		t.Fatalf("expected exit 1 for inline+file, got %d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout must stay empty on error, got %s", stdout.String())
	}
	errOut := stderr.String()
	if !strings.Contains(errOut, "only one of --figma-layout and --figma-layout-file can be specified") {
		t.Errorf("expected mutual-exclusion error, got %q", errOut)
	}
}

func TestRunCLILayoutFileObjectNamesFileFlag(t *testing.T) {
	tmp := t.TempDir()
	wrapped := filepath.Join(tmp, "wrapped.json")
	if err := os.WriteFile(wrapped, []byte(`{"nodes":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	web := `[{"selector":".a","x":0,"y":0,"w":10,"h":10}]`

	cases := []struct {
		flag string
		args []string
	}{
		{"--figma-layout-file", []string{"--mode", "layout_tree", "--figma-layout-file", wrapped, "--web-layout", web}},
		{"--web-layout-file", []string{"--mode", "layout_integrity", "--web-layout-file", wrapped}},
	}
	for _, c := range cases {
		var stdout, stderr bytes.Buffer
		code := runCLIWithIO(c.args, strings.NewReader(""), &stdout, &stderr)
		if code != exitError {
			t.Fatalf("%s: expected exit 1, got %d stderr=%s", c.flag, code, stderr.String())
		}
		errOut := stderr.String()
		if !strings.Contains(errOut, c.flag+" must be a JSON array of node objects") {
			t.Errorf("%s: expected error naming the file flag, got %q", c.flag, errOut)
		}
		if strings.Contains(errOut, "hint:") {
			t.Errorf("%s: error already names the flag, got extra hint %q", c.flag, errOut)
		}
	}
}

// TestRunCLILayoutInlineFlagRejectsFilePath は --figma-layout / --web-layout に
// 既存ファイルのパスを渡すと、ファイル用フラグを案内して exit 1 になることを固定する。
// 存在しないパスとディレクトリは従来どおり JSON パースエラーになる (Issue #1441)。
func TestRunCLILayoutInlineFlagRejectsFilePath(t *testing.T) {
	figma := `[{"id":"1","name":"a","x":0,"y":0,"w":10,"h":10}]`
	web := `[{"selector":".a","x":0,"y":0,"w":10,"h":10}]`
	tmp := t.TempDir()
	path := filepath.Join(tmp, "web.json")
	if err := os.WriteFile(path, []byte(web), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(tmp, "missing.json")
	const figmaMsg = "--figma-layout looks like a file path; use --figma-layout-file (figma_layout_path)"
	const webMsg = "--web-layout looks like a file path; use --web-layout-file (web_layout_path)"

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"figma_file", []string{"--mode", "layout_tree", "--figma-layout", path, "--web-layout-file", path}, figmaMsg},
		{"web_file", []string{"--mode", "layout_tree", "--figma-layout", figma, "--web-layout", path}, webMsg},
		{"web_file_layout_integrity", []string{"--mode", "layout_integrity", "--web-layout", path}, webMsg},
		{"figma_missing", []string{"--mode", "layout_tree", "--figma-layout", missing, "--web-layout", web}, "invalid character"},
		{"web_missing", []string{"--mode", "layout_tree", "--figma-layout", figma, "--web-layout", missing}, "invalid character"},
		{"figma_directory", []string{"--mode", "layout_tree", "--figma-layout", tmp, "--web-layout", web}, "invalid character"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runCLIWithIO(c.args, strings.NewReader(""), &stdout, &stderr)
			if code != exitError {
				t.Fatalf("exit=%d, want %d (stderr=%s stdout=%s)", code, exitError, stderr.String(), stdout.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout must stay empty on error, got %s", stdout.String())
			}
			errOut := stderr.String()
			if !strings.Contains(errOut, c.want) {
				t.Errorf("stderr should contain %q, got %q", c.want, errOut)
			}
			if c.want == "invalid character" && strings.Contains(errOut, "looks like a file path") {
				t.Errorf("only existing files should get the file flag guidance, got %q", errOut)
			}
		})
	}
}

// TestRunCLILayoutInlineDashIgnoresFileNamedDash は、カレントに "-" という名前の
// ファイルがあっても --web-layout - が stdin から読まれることを固定する (Issue #1441)。
func TestRunCLILayoutInlineDashIgnoresFileNamedDash(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("-", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	web := `[{"selector":".a","x":0,"y":0,"w":10,"h":10}]`

	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{"--mode", "layout_integrity", "--web-layout", "-"}, strings.NewReader(web), &stdout, &stderr)
	if code != exitSuccess {
		t.Fatalf("exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
}

func TestRunCLIErrorExit(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{"--mode", "strict"}, strings.NewReader(""), &stdout, &stderr)
	if code != exitError {
		t.Fatalf("expected exit 1, got %d stderr=%s", code, stderr.String())
	}
	// stdout を JSON としてパースする呼び出し側を壊さないよう、エラー時は
	// stdout を空のままエラー本文を stderr へ出す。
	if stdout.Len() != 0 {
		t.Errorf("stdout must stay empty on error, got %s", stdout.String())
	}
	errOut := stderr.String()
	if !strings.Contains(errOut, "strict mode requires --image-a and --image-b (or --image-a-base64 / --image-b-base64)") {
		t.Errorf("expected CLI flag required error on stderr, got %q", errOut)
	}
	if strings.Contains(errOut, "image_path_a") || strings.Contains(errOut, "image_a_base64") {
		t.Errorf("CLI required-input error must not use MCP parameter names, got %q", errOut)
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLIWithIO([]string{"--mode", "layout_integrity"}, strings.NewReader(""), &stdout, &stderr)
	if code != exitError {
		t.Fatalf("layout_integrity without web layout: expected exit 1, got %d stderr=%s", code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout must stay empty on error, got %s", stdout.String())
	}
	errOut = stderr.String()
	if !strings.Contains(errOut, "layout_integrity mode requires --web-layout-file (or --web-layout)") {
		t.Errorf("expected layout_integrity CLI flag error, got %q", errOut)
	}
	if strings.Contains(errOut, "web_layout_path") || strings.Contains(errOut, "either web_layout") {
		t.Errorf("CLI required-input error must not use MCP parameter names, got %q", errOut)
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLIWithIO([]string{"--image-a", "a.png", "--image-b", "b.png"}, strings.NewReader(""), &stdout, &stderr)
	if code != exitError {
		t.Fatalf("missing --mode: expected exit 1, got %d stderr=%s", code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout must stay empty when --mode is missing, got %s", stdout.String())
	}
	errOut = stderr.String()
	if !strings.Contains(errOut, "--mode is required") {
		t.Errorf("stderr should say --mode is required, got %q", errOut)
	}
	if !strings.Contains(errOut, "valid modes: layout_tree, perceptual, strict, layout_integrity") {
		t.Errorf("stderr should list valid modes, got %q", errOut)
	}
	if !strings.Contains(errOut, "Usage:") {
		t.Errorf("stderr should include Usage, got %q", errOut)
	}
	if strings.Contains(errOut, "invalid mode parameter") {
		t.Errorf("CLI must not surface MCP RequireString wording, got %q", errOut)
	}
}

func TestValidateCLIRequiredFlags(t *testing.T) {
	cases := []struct {
		name    string
		mode    string
		args    map[string]any
		wantErr string
	}{
		{
			name:    "strict missing both",
			mode:    "strict",
			args:    map[string]any{"mode": "strict"},
			wantErr: "strict mode requires --image-a and --image-b (or --image-a-base64 / --image-b-base64)",
		},
		{
			name: "perceptual accepts base64",
			mode: "perceptual",
			args: map[string]any{
				"mode":           "perceptual",
				"image_a_base64": "aaa",
				"image_b_base64": "bbb",
			},
		},
		{
			name:    "perceptual empty base64 a",
			mode:    "perceptual",
			args:    map[string]any{"mode": "perceptual", "image_a_base64": "", "image_path_b": "b.png"},
			wantErr: "perceptual mode requires --image-a and --image-b (or --image-a-base64 / --image-b-base64) (--image-a-base64 is empty; an empty string is treated as not specified)",
		},
		{
			name:    "layout_tree empty figma_layout",
			mode:    "layout_tree",
			args:    map[string]any{"mode": "layout_tree", "figma_layout": "", "web_layout": "[]"},
			wantErr: "layout_tree mode requires --figma-layout-file and --web-layout-file (or --figma-layout / --web-layout) (--figma-layout is empty; an empty string is treated as not specified)",
		},
		{
			name:    "layout_tree missing both",
			mode:    "layout_tree",
			args:    map[string]any{"mode": "layout_tree"},
			wantErr: "layout_tree mode requires --figma-layout-file and --web-layout-file (or --figma-layout / --web-layout)",
		},
		{
			name: "layout_tree accepts inline",
			mode: "layout_tree",
			args: map[string]any{
				"mode":         "layout_tree",
				"figma_layout": "[]",
				"web_layout":   "[]",
			},
		},
		{
			name:    "layout_integrity missing web",
			mode:    "layout_integrity",
			args:    map[string]any{"mode": "layout_integrity"},
			wantErr: "layout_integrity mode requires --web-layout-file (or --web-layout)",
		},
		{
			name: "unknown mode deferred",
			mode: "nope",
			args: map[string]any{"mode": "nope"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateCLIRequiredFlags(tc.mode, tc.args)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected error")
			}
			if err.Error() != tc.wantErr {
				t.Fatalf("got %q, want %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestRunCLIParamHints はツールエラー本文の MCP パラメータ名に対し、
// 対応する CLI フラグの hint 行が stderr に付くことを確認する (Issue #589)。
// 必須入力欠落は validateCLIRequiredFlags が先に止めるため、hint 対象は
// 必須入力を満たしたうえでの別エラー (未対応パラメータ等) に限る。
func TestRunCLIParamHints(t *testing.T) {
	tmp := t.TempDir()
	figma := `[{"id":"1","name":"a","x":0,"y":0,"w":10,"h":10}]`
	web := `[{"selector":".a","x":0,"y":0,"w":10,"h":10}]`
	figmaPath := filepath.Join(tmp, "figma.json")
	webPath := filepath.Join(tmp, "web.json")
	if err := os.WriteFile(figmaPath, []byte(figma), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(webPath, []byte(web), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{
		"--mode", "layout_tree",
		"--figma-layout-file", figmaPath,
		"--web-layout-file", webPath,
		"--min-match", "90",
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitError {
		t.Fatalf("layout_tree with --min-match: expected exit 1, got %d stderr=%s", code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout must stay empty on error, got %s", stdout.String())
	}
	errOut := stderr.String()
	if !strings.Contains(errOut, "parameter 'min_match' is not supported in mode 'layout_tree'") {
		t.Errorf("expected min_match unsupported error, got %q", errOut)
	}
	if !strings.Contains(errOut, "use 'pass_rate' instead") {
		t.Errorf("expected pass_rate alternative, got %q", errOut)
	}
	if !strings.Contains(errOut, "hint: CLI flag is --min-match") {
		t.Errorf("expected --min-match hint, got %q", errOut)
	}
	if !strings.Contains(errOut, "hint: CLI flag is --pass-rate") {
		t.Errorf("expected --pass-rate hint, got %q", errOut)
	}
}

// TestRunCLINonFiniteNumericFlags は --min-match NaN などの非有限の数値フラグが
// 比較まで届かず終了コード 1 になることを固定する (Issue #839)。NaN は範囲チェックの
// 比較演算をすべて false にするため、素通りすると全件合格の status: success に化ける。
// floatArg / intArg の有限値チェックが CLI の float64 経路でも効いていることを見る。
func TestRunCLINonFiniteNumericFlags(t *testing.T) {
	tmp := t.TempDir()
	pathA := saveTempImage(t, tmp, "a.png", generateSolidImage(8, 8, color.White))
	pathB := saveTempImage(t, tmp, "b.png", generateSolidImage(8, 8, color.White))
	figma := `[{"id":"1","name":"a","x":0,"y":0,"w":10,"h":10}]`
	web := `[{"selector":".a","x":0,"y":0,"w":10,"h":10}]`

	cases := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "perceptual min-match NaN",
			args: []string{"--mode", "perceptual", "--image-a", pathA, "--image-b", pathB, "--min-match", "NaN"},
			want: "argument 'min_match' must be a finite number",
		},
		{
			name: "layout_tree pass-rate NaN",
			args: []string{"--mode", "layout_tree", "--figma-layout", figma, "--web-layout", web, "--pass-rate", "NaN"},
			want: "argument 'pass_rate' must be a finite number",
		},
		{
			name: "layout_tree threshold Inf",
			args: []string{"--mode", "layout_tree", "--figma-layout", figma, "--web-layout", web, "--threshold", "Inf"},
			want: "argument 'threshold' must be a finite number",
		},
		{
			name: "layout_integrity viewport-width NaN",
			args: []string{"--mode", "layout_integrity", "--web-layout", web, "--viewport-width", "NaN"},
			want: "argument 'viewport_width' must be a finite number",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runCLIWithIO(tc.args, strings.NewReader(""), &stdout, &stderr)
			// exitMismatch でも exitSuccess でもなく、エラーとして止まること。
			if code != exitError {
				t.Fatalf("exit=%d, want %d (stderr=%s stdout=%s)", code, exitError, stderr.String(), stdout.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout must stay empty on error, got %s", stdout.String())
			}
			if errOut := stderr.String(); !strings.Contains(errOut, tc.want) {
				t.Errorf("stderr should contain %q, got %q", tc.want, errOut)
			}
		})
	}
}

func TestWriteCLIParamHints(t *testing.T) {
	var buf bytes.Buffer
	writeCLIParamHints(&buf, "no mcp params here")
	if buf.Len() != 0 {
		t.Errorf("no-op when no params, got %q", buf.String())
	}

	buf.Reset()
	writeCLIParamHints(&buf, "parameter 'min_match' is not supported (use 'pass_rate' instead)")
	got := buf.String()
	if !strings.Contains(got, "hint: CLI flag is --min-match\n") {
		t.Errorf("missing --min-match hint: %q", got)
	}
	if !strings.Contains(got, "hint: CLI flag is --pass-rate\n") {
		t.Errorf("missing --pass-rate hint: %q", got)
	}
	// 接頭辞関係のパラメータ名は識別子境界で区別する
	buf.Reset()
	writeCLIParamHints(&buf, "failed to read web_layout_path")
	if got := buf.String(); got != "hint: CLI flag is --web-layout-file\n" {
		t.Errorf("web_layout_path must hint only --web-layout-file, got %q", got)
	}
	buf.Reset()
	writeCLIParamHints(&buf, "only one of web_layout and web_layout_path can be specified")
	got = buf.String()
	if !strings.Contains(got, "hint: CLI flag is --web-layout\n") || !strings.Contains(got, "hint: CLI flag is --web-layout-file\n") {
		t.Errorf("both web_layout hints expected, got %q", got)
	}
	// mode は英語文に誤マッチさせない
	buf.Reset()
	writeCLIParamHints(&buf, "Strict mode input error: something")
	if buf.Len() != 0 {
		t.Errorf("must not hint on bare English 'mode', got %q", buf.String())
	}
	// ハイフン連結語の一部はパラメータ名として扱わない
	// (layout_integrity の "pass-threshold" が --threshold を誤案内していた)
	buf.Reset()
	writeCLIParamHints(&buf, "parameter 'pass_rate' is not supported in mode 'layout_integrity'; layout_integrity judges by issue_count rather than match_rate, so a pass-threshold parameter is not needed (supported in: layout_tree)")
	if got := buf.String(); got != "hint: CLI flag is --pass-rate\n" {
		t.Errorf("hyphenated 'pass-threshold' must not hint --threshold, got %q", got)
	}
	// 二重引用符付きのノード名やパスの一部はパラメータ名として扱わない (Issue #1639)
	buf.Reset()
	writeCLIParamHints(&buf, `Layout Tree comparison failed: Figma node "min_match" has negative width/height (w=-5, h=10)`)
	if buf.Len() != 0 {
		t.Errorf("double-quoted node name must not hint, got %q", buf.String())
	}
	buf.Reset()
	writeCLIParamHints(&buf, "failed to read image_path_a: open /tmp/threshold.png: no such file or directory")
	if got := buf.String(); got != "hint: CLI flag is --image-a\n" {
		t.Errorf("path containing threshold must not hint --threshold, got %q", got)
	}
}

func TestRunCLIHelpStdout(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{"--help"}, strings.NewReader(""), &stdout, &stderr)
	if code != exitSuccess {
		t.Fatalf("expected exit 0 for --help, got %d", code)
	}
	if !strings.Contains(stdout.String(), "Usage:") {
		t.Errorf("--help must print Usage to stdout, got %q", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("--help must leave stderr empty, got %q", stderr.String())
	}
}

// TestRunCLIVersion は --version が比較を実行せず版番号だけを stdout に出し、
// 終了コード 0・stderr 空であることを固定する (Issue #657)。
func TestRunCLIVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{"--version"}, strings.NewReader(""), &stdout, &stderr)
	if code != exitSuccess {
		t.Fatalf("expected exit 0 for --version, got %d stderr=%s", code, stderr.String())
	}
	want := "design-compare " + version + "\n"
	if stdout.String() != want {
		t.Errorf("stdout=%q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Errorf("--version must leave stderr empty, got %q", stderr.String())
	}
	// 比較経路に入ると必須入力欠落で exit 1 になるため、exit 0 は
	// compareDesignHandler 未到達の証拠になる。
}

// TestVersionMatchesPackageJSON は --version と MCP serverInfo が返す version 定数が
// package.json の版番号とずれていないことを固定する。release.yml はリリース時に
// 両方を同じ値へ更新するため、ここがずれると版番号の更新手順が壊れている。
func TestVersionMatchesPackageJSON(t *testing.T) {
	data, err := os.ReadFile("package.json")
	if err != nil {
		t.Fatalf("read package.json: %v", err)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		t.Fatalf("parse package.json: %v", err)
	}
	if version != pkg.Version {
		t.Errorf("version=%q, want package.json version %q", version, pkg.Version)
	}
}

// TestVersionMatchesManifests は package.json 以外の版番号を持つファイル
// (plugin.yaml / プラグイン・マーケットプレイス manifest) が package.json と
// 一致することを固定する。marketplace 最上位の version は形式の版なので対象外。
func TestVersionMatchesManifests(t *testing.T) {
	data, err := os.ReadFile("package.json")
	if err != nil {
		t.Fatalf("read package.json: %v", err)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		t.Fatalf("parse package.json: %v", err)
	}

	check := func(file, got string) {
		t.Helper()
		if got != pkg.Version {
			t.Errorf("%s version=%q, want package.json version %q", file, got, pkg.Version)
		}
	}

	yamlData, err := os.ReadFile("plugin.yaml")
	if err != nil {
		t.Fatalf("read plugin.yaml: %v", err)
	}
	yamlVersion := ""
	for _, line := range strings.Split(string(yamlData), "\n") {
		if strings.HasPrefix(line, "version:") {
			yamlVersion = strings.TrimSpace(strings.TrimPrefix(line, "version:"))
			break
		}
	}
	if yamlVersion == "" {
		t.Error("plugin.yaml has no version: line")
	}
	check("plugin.yaml", yamlVersion)

	var plugin struct {
		Version string `json:"version"`
	}
	data, err = os.ReadFile(".codex-plugin/plugin.json")
	if err != nil {
		t.Fatalf("read .codex-plugin/plugin.json: %v", err)
	}
	if err := json.Unmarshal(data, &plugin); err != nil {
		t.Fatalf("parse .codex-plugin/plugin.json: %v", err)
	}
	check(".codex-plugin/plugin.json", plugin.Version)

	for _, file := range []string{
		".claude-plugin/marketplace.json",
		".codex-plugin/marketplace.json",
		".agents/plugins/marketplace.json",
	} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		var marketplace struct {
			Plugins []struct {
				Version string `json:"version"`
			} `json:"plugins"`
		}
		if err := json.Unmarshal(data, &marketplace); err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		if len(marketplace.Plugins) == 0 {
			t.Errorf("%s has no plugins", file)
			continue
		}
		check(file, marketplace.Plugins[0].Version)
	}
}

func TestRunCLIUnknownFlagOnce(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{"--bogus"}, strings.NewReader(""), &stdout, &stderr)
	if code != exitError {
		t.Fatalf("expected exit 1, got %d stderr=%s", code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout must stay empty on parse error, got %s", stdout.String())
	}
	msg := "flag provided but not defined"
	if n := strings.Count(stderr.String(), msg); n != 1 {
		t.Errorf("stderr must mention %q exactly once, got %d in %q", msg, n, stderr.String())
	}
	if !strings.Contains(stderr.String(), "Usage:") {
		t.Errorf("unknown flag should print Usage to stderr, got %q", stderr.String())
	}
	first, _, _ := strings.Cut(stderr.String(), "\n")
	if !strings.HasPrefix(first, msg) {
		t.Errorf("first stderr line must be the error, got %q", first)
	}
}

// TestRunCLIParseAndValidationErrorsBeforeUsage は、パースエラーと検証エラーの
// 原因行が Usage より先に stderr の先頭へ出ることを固定する (Issue #1637)。
func TestRunCLIParseAndValidationErrorsBeforeUsage(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"unknown flag", []string{"--mode", "layout_tree", "--figma-layout-path", "f.json", "--web-layout-file", "w.json"}, "flag provided but not defined: -figma-layout-path"},
		{"invalid flag value", []string{"--mode", "strict", "--threshold", "abc"}, `invalid value "abc" for flag -threshold: parse error`},
		{"missing mode", nil, "--mode is required (valid modes: layout_tree, perceptual, strict, layout_integrity); see --help"},
		{"empty mode", []string{"--mode="}, "--mode is empty (valid modes: layout_tree, perceptual, strict, layout_integrity); see --help"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := runCLIWithIO(tc.args, strings.NewReader(""), &stdout, &stderr); code != exitError {
				t.Fatalf("exit=%d want %d stderr=%q", code, exitError, stderr.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout must stay empty, got %q", stdout.String())
			}
			first, _, _ := strings.Cut(stderr.String(), "\n")
			if first != tc.want {
				t.Errorf("first stderr line = %q, want %q", first, tc.want)
			}
			if n := strings.Count(stderr.String(), tc.want); n != 1 {
				t.Errorf("error line must appear once, got %d in %q", n, stderr.String())
			}
			if !strings.Contains(stderr.String(), "Usage:") {
				t.Errorf("Usage must follow the error, got %q", stderr.String())
			}
		})
	}
}

func TestExitCodeFromResultJSON(t *testing.T) {
	if got := exitCodeFromResultJSON(`{"status":"success"}`); got != exitSuccess {
		t.Errorf("success -> %d", got)
	}
	if got := exitCodeFromResultJSON(`{"status":"mismatch"}`); got != exitMismatch {
		t.Errorf("mismatch -> %d", got)
	}
	if got := exitCodeFromResultJSON(`{"status":"skipped"}`); got != exitMismatch {
		t.Errorf("skipped -> %d", got)
	}
	if got := exitCodeFromResultJSON(`not json`); got != exitError {
		t.Errorf("invalid json -> %d", got)
	}
}

// TestRunCLIFailOnWarnings は --fail-on-warnings 指定時のみ、warnings 非空の
// 合格応答を exit 2 にする (Issue #967)。JSON 本文と status は変えない。
func TestRunCLIFailOnWarnings(t *testing.T) {
	tmp := t.TempDir()
	pathWhite := saveTempImage(t, tmp, "white.png", generateSolidImage(200, 200, color.White))
	pathBlack := saveTempImage(t, tmp, "black.png", generateSolidImage(200, 200, color.Black))
	pathSplitA := saveTempImage(t, tmp, "split-a.png", generateSplitImage(200, 200, color.White, color.Black))
	pathSplitB := saveTempImage(t, tmp, "split-b.png", generateSplitImage(200, 200, color.White, color.Black))

	run := func(args []string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runCLIWithIO(args, strings.NewReader(""), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	statusOf := func(stdout string) string {
		var result map[string]any
		if err := json.Unmarshal([]byte(stdout), &result); err != nil {
			t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
		}
		status, _ := result["status"].(string)
		return status
	}
	baseArgs := []string{"--mode", "perceptual", "--image-a", pathWhite, "--image-b", pathBlack, "--generate-diff=false"}

	// 未指定: warnings 付きでも従来どおり exit 0 で、stderr の行も出ない。
	code, stdout, stderr := run(baseArgs)
	if code != exitSuccess {
		t.Fatalf("without --fail-on-warnings exit=%d stderr=%s stdout=%s", code, stderr, stdout)
	}
	if got := statusOf(stdout); got != "success" {
		t.Errorf("status=%q, want success (unchanged)", got)
	}
	if strings.Contains(stderr, "warnings present:") {
		t.Errorf("stderr must not contain the warnings line without the flag, got %q", stderr)
	}

	// 指定: 同じ JSON のまま exit 2、stderr に "warnings present: ..." が 1 行。
	code, stdout, stderr = run(append(append([]string{}, baseArgs...), "--fail-on-warnings"))
	if code != exitMismatch {
		t.Fatalf("with --fail-on-warnings exit=%d stderr=%s stdout=%s", code, stderr, stdout)
	}
	if got := statusOf(stdout); got != "success" {
		t.Errorf("status=%q, want success (unchanged by the flag)", got)
	}
	if n := strings.Count(stderr, "warnings present:"); n != 1 {
		t.Errorf("stderr should contain exactly one warnings line, got %d in %q", n, stderr)
	}
	if !strings.Contains(stderr, "warnings present: degenerate aHash: image A is uniform") {
		t.Errorf("stderr should name the warning, got %q", stderr)
	}
	if !strings.HasSuffix(strings.TrimSpace(stderr), "perceptual match may be unreliable") {
		t.Errorf("warnings line should list all warnings joined on one line, got %q", stderr)
	}

	// 指定しても warnings が無ければ exit 0 のまま。
	code, stdout, stderr = run([]string{
		"--mode", "perceptual", "--image-a", pathSplitA, "--image-b", pathSplitB,
		"--generate-diff=false", "--fail-on-warnings",
	})
	if code != exitSuccess {
		t.Fatalf("no warnings with --fail-on-warnings exit=%d stderr=%s stdout=%s", code, stderr, stdout)
	}
	if got := statusOf(stdout); got != "success" {
		t.Errorf("status=%q, want success", got)
	}
	if strings.Contains(stderr, "warnings present:") {
		t.Errorf("stderr must not contain the warnings line when warnings is empty, got %q", stderr)
	}
}

// TestRunCLIWarningsStderr は warnings 非空の合格応答で、終了コードを変えずに
// "warning: ..." を stderr へ 1 行ずつ出す (Issue #1603)。warnings が空なら出さない。
func TestRunCLIWarningsStderr(t *testing.T) {
	tmp := t.TempDir()
	pathWhite := saveTempImage(t, tmp, "white.png", generateSolidImage(64, 64, color.White))
	pathBlack := saveTempImage(t, tmp, "black.png", generateSolidImage(64, 64, color.Black))
	pathSplitA := saveTempImage(t, tmp, "split-a.png", generateSplitImage(64, 64, color.White, color.Black))
	pathSplitB := saveTempImage(t, tmp, "split-b.png", generateSplitImage(64, 64, color.White, color.Black))

	run := func(args []string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runCLIWithIO(args, strings.NewReader(""), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	// 単色画像: status は success・exit 0 のまま、stderr に warning 行が出る。
	code, stdout, stderr := run([]string{
		"--mode", "perceptual", "--image-a", pathWhite, "--image-b", pathBlack, "--generate-diff=false",
	})
	if code != exitSuccess {
		t.Fatalf("exit=%d stderr=%s stdout=%s", code, stderr, stdout)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
	}
	if got, _ := result["status"].(string); got != "success" {
		t.Errorf("status=%q, want success", got)
	}
	if !strings.Contains(stderr, "warning: degenerate aHash") {
		t.Errorf("stderr should contain the aHash warning line, got %q", stderr)
	}
	for _, line := range strings.Split(strings.TrimSpace(stderr), "\n") {
		if !strings.HasPrefix(line, "warning: ") {
			t.Errorf("stderr line should start with \"warning: \", got %q", line)
		}
	}

	// warnings が空なら stderr に warning 行を出さない。
	code, stdout, stderr = run([]string{
		"--mode", "perceptual", "--image-a", pathSplitA, "--image-b", pathSplitB, "--generate-diff=false",
	})
	if code != exitSuccess {
		t.Fatalf("exit=%d stderr=%s stdout=%s", code, stderr, stdout)
	}
	if strings.Contains(stderr, "warning: ") {
		t.Errorf("stderr must not contain warning lines when warnings is empty, got %q", stderr)
	}
}

func TestRunCLIDiffImageOutRefusesInputPath(t *testing.T) {
	tmp := t.TempDir()
	pathA := saveTempImage(t, tmp, "a.png", generateSolidImage(8, 8, color.White))
	pathB := saveTempImage(t, tmp, "b.png", generateSolidImage(8, 8, color.Black))
	originalA, err := os.ReadFile(pathA)
	if err != nil {
		t.Fatalf("read original a.png: %v", err)
	}
	originalB, err := os.ReadFile(pathB)
	if err != nil {
		t.Fatalf("read original b.png: %v", err)
	}

	for _, tc := range []struct {
		name     string
		out      string
		flag     string
		input    string
		original []byte
	}{
		{"image-a", pathA, "--image-a", pathA, originalA},
		{"image-b", pathB, "--image-b", pathB, originalB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout := new(bytes.Buffer)
			stderr := new(bytes.Buffer)
			code := runCLIWithIO([]string{
				"--mode", "strict",
				"--image-a", pathA,
				"--image-b", pathB,
				"--diff-image-out", tc.out,
			}, strings.NewReader(""), stdout, stderr)
			if code != exitError {
				t.Fatalf("exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
			}
			if !strings.Contains(stderr.String(), "--diff-image-out must not overwrite an input file ("+tc.flag+")") {
				t.Errorf("stderr should name conflicting flag %s, got %q", tc.flag, stderr.String())
			}
			var result map[string]any
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("stdout should keep result JSON: %v\n%s", err, stdout.String())
			}
			if result["status"] != "mismatch" {
				t.Errorf("status=%v", result["status"])
			}
			after, err := os.ReadFile(tc.input)
			if err != nil {
				t.Fatalf("read input after run: %v", err)
			}
			if !bytes.Equal(after, tc.original) {
				t.Errorf("%s was overwritten by diff PNG", tc.input)
			}
		})
	}
}

func TestRunCLIDiffImageOut(t *testing.T) {
	tmp := t.TempDir()
	pathA := saveTempImage(t, tmp, "a.png", generateSolidImage(8, 8, color.White))
	pathB := saveTempImage(t, tmp, "b.png", generateSolidImage(8, 8, color.Black))
	outPath := filepath.Join(tmp, "diff.png")

	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{
		"--mode", "strict",
		"--image-a", pathA,
		"--image-b", pathB,
		"--diff-image-out", outPath,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitMismatch {
		t.Fatalf("mismatch exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	var result map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.String())
	}
	if result["status"] != "mismatch" {
		t.Errorf("status=%v", result["status"])
	}
	if result["diff_image"] != "" {
		t.Errorf("stdout diff_image should be blanked, got %v", result["diff_image"])
	}
	details, _ := result["details"].([]any)
	wantLine := "diff image written to " + outPath + " (diff_image is empty)"
	found := 0
	for _, d := range details {
		if s, _ := d.(string); s == wantLine {
			found++
		}
	}
	if found != 1 {
		t.Errorf("details %v should contain %q exactly once", details, wantLine)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("expected diff PNG at %s: %v", outPath, err)
	}
	if len(data) < 8 || string(data[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("diff file missing PNG signature: %x", data[:min(8, len(data))])
	}

	// generate-diff=false との併用は書き出す差分が無いため exit 1 (Issue #1774)。
	stdout.Reset()
	stderr.Reset()
	skipPath := filepath.Join(tmp, "skip.png")
	code = runCLIWithIO([]string{
		"--mode", "strict",
		"--image-a", pathA,
		"--image-b", pathB,
		"--generate-diff=false",
		"--diff-image-out", skipPath,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitError {
		t.Fatalf("generate-diff=false exit=%d stderr=%s", code, stderr.String())
	}
	if _, err := os.Stat(skipPath); !os.IsNotExist(err) {
		t.Fatalf("conflicting flags must not create %s (err=%v)", skipPath, err)
	}
	if !strings.Contains(stderr.String(), "--diff-image-out requires a diff image, but --generate-diff=false disables it") {
		t.Errorf("stderr should explain the conflict, got %q", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout must be empty on conflicting flags, got %q", stdout.String())
	}

	// layout_tree は diff_image を生成しないため、指定時は exit 1 (Issue #1621)。
	stdout.Reset()
	stderr.Reset()
	unsupportedPath := filepath.Join(tmp, "unsupported.png")
	code = runCLIWithIO([]string{
		"--mode", "layout_tree",
		"--figma-layout", `[{"id":"1","name":"a","x":0,"y":0,"w":10,"h":10}]`,
		"--web-layout", `[{"selector":".a","x":0,"y":0,"w":10,"h":10}]`,
		"--diff-image-out", unsupportedPath,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitError {
		t.Fatalf("layout_tree diff-image-out exit=%d stderr=%s", code, stderr.String())
	}
	errOut := stderr.String()
	if !strings.Contains(errOut, "--diff-image-out") || !strings.Contains(errOut, "layout_tree") {
		t.Errorf("stderr should name flag and mode, got %q", errOut)
	}
	if _, err := os.Stat(unsupportedPath); !os.IsNotExist(err) {
		t.Fatalf("layout_tree must not create %s (err=%v)", unsupportedPath, err)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout must be empty on unsupported mode, got %q", stdout.String())
	}

	// Write failure (directory as path) → exit 1 without result JSON on stdout.
	stdout.Reset()
	stderr.Reset()
	code = runCLIWithIO([]string{
		"--mode", "strict",
		"--image-a", pathA,
		"--image-b", pathB,
		"--diff-image-out", tmp,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitError {
		t.Fatalf("write failure exit=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "--diff-image-out") {
		t.Errorf("stderr should mention --diff-image-out, got %q", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout must be empty on write failure, got %q", stdout.String())
	}
}

// TestRunCLIDiffOut は --diff-out が --diff-image-out の別名として PNG を
// 0600 で書き出し、stdout の diff_image を空にすることを固定する (Issue #966)。
func TestRunCLIDiffOut(t *testing.T) {
	tmp := t.TempDir()
	pathA := saveTempImage(t, tmp, "a.png", generateSolidImage(8, 8, color.White))
	pathB := saveTempImage(t, tmp, "b.png", generateSolidImage(8, 8, color.Black))
	outPath := filepath.Join(tmp, "diff.png")
	// 既存ファイル (0644) を上書きしても 0600 になることも固定するため先に作る。
	if err := os.WriteFile(outPath, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{
		"--mode", "strict", "--image-a", pathA, "--image-b", pathB, "--diff-out", outPath,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitMismatch {
		t.Fatalf("mismatch exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	dec := json.NewDecoder(bytes.NewReader(stdout.Bytes()))
	var result map[string]any
	if err := dec.Decode(&result); err != nil {
		t.Fatalf("stdout is not a single JSON: %v\n%s", err, stdout.String())
	}
	if dec.More() {
		t.Errorf("stdout must hold a single JSON document: %q", stdout.String())
	}
	if result["diff_image"] != "" {
		t.Errorf("stdout diff_image should be blanked, got %v", result["diff_image"])
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("expected diff PNG at %s: %v", outPath, err)
	}
	if len(data) < 8 || string(data[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("diff file missing PNG signature: %x", data[:min(8, len(data))])
	}
	if info, err := os.Stat(outPath); err == nil && info.Mode().Perm() != 0o600 {
		t.Errorf("diff file perm=%o, want 0600", info.Mode().Perm())
	}

	// --diff-out でも --generate-diff=false との併用は exit 1 (Issue #1774)。
	stdout.Reset()
	stderr.Reset()
	skipPath := filepath.Join(tmp, "skip.png")
	code = runCLIWithIO([]string{
		"--mode", "strict", "--image-a", pathA, "--image-b", pathB, "--generate-diff=false", "--diff-out", skipPath,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitError {
		t.Fatalf("generate-diff=false exit=%d stderr=%s", code, stderr.String())
	}
	if _, err := os.Stat(skipPath); !os.IsNotExist(err) {
		t.Fatalf("conflicting flags must not create %s (err=%v)", skipPath, err)
	}
	if !strings.Contains(stderr.String(), "--diff-image-out requires a diff image, but --generate-diff=false disables it") {
		t.Errorf("stderr should explain the conflict, got %q", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout must be empty on conflicting flags, got %q", stdout.String())
	}

	// 両フラグに異なるパスを渡すと exit 1 で stdout は空。
	stdout.Reset()
	stderr.Reset()
	code = runCLIWithIO([]string{
		"--mode", "strict", "--image-a", pathA, "--image-b", pathB, "--diff-out", outPath, "--diff-image-out", filepath.Join(tmp, "other.png"),
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitError {
		t.Fatalf("conflicting paths exit=%d, want %d (stderr=%s)", code, exitError, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout must stay empty on conflict, got %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "--diff-out and --diff-image-out") {
		t.Errorf("stderr should name both flags, got %q", stderr.String())
	}

	// 両フラグに同じパスなら受け付け、toolArgs には載らない。
	got, opts, err := parseCLIArgs([]string{
		"--mode", "strict", "--diff-out", outPath, "--diff-image-out", outPath,
	}, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("parseCLIArgs same path: %v", err)
	}
	if opts.DiffImageOut != outPath {
		t.Errorf("DiffImageOut=%q, want %q", opts.DiffImageOut, outPath)
	}
	for _, key := range []string{"diff_out", "diff_image_out"} {
		if _, ok := got[key]; ok {
			t.Errorf("%s must not enter toolArgs: %v", key, got)
		}
	}
}

// failingReader は Read のたびにエラーを返す stdin 代替。
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

// TestRunCLIBase64FromStdin は --image-a-base64 / --image-b-base64 の値 "-"
// が stdin の base64 へ置き換わり、両方 "-" のときはエラーになることを固定する
// (Issue #932: 大きな base64 をシェル引数で渡すと execve の引数長上限に当たる)。
func TestRunCLIBase64FromStdin(t *testing.T) {
	tmp := t.TempDir()
	pathA := saveTempImage(t, tmp, "a.png", generateSolidImage(8, 8, color.White))
	pathB := saveTempImage(t, tmp, "b.png", generateSolidImage(8, 8, color.White))
	payload := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(data)
	}

	runOK := func(name string, args []string, stdin io.Reader) {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runCLIWithIO(args, stdin, &stdout, &stderr)
			if code != exitSuccess {
				t.Fatalf("exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
			}
			var result map[string]any
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.String())
			}
			if result["status"] != "success" {
				t.Errorf("status=%v, want success", result["status"])
			}
		})
	}
	runOK("image_a_from_stdin", []string{
		"--mode", "strict", "--image-a-base64", "-", "--image-b", pathB, "--generate-diff=false",
	}, strings.NewReader(payload(pathA)))
	runOK("image_b_from_stdin", []string{
		"--mode", "strict", "--image-a", pathA, "--image-b-base64", "-", "--generate-diff=false",
	}, strings.NewReader(payload(pathB)))

	t.Run("both_from_stdin_is_rejected", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLIWithIO([]string{
			"--mode", "strict", "--image-a-base64", "-", "--image-b-base64", "-",
		}, strings.NewReader(payload(pathA)), &stdout, &stderr)
		if code != exitError {
			t.Fatalf("exit=%d, want %d (stderr=%s stdout=%s)", code, exitError, stderr.String(), stdout.String())
		}
		if stdout.Len() != 0 {
			t.Errorf("stdout must stay empty on error, got %s", stdout.String())
		}
		want := "only one flag can read from stdin (got --image-a-base64, --image-b-base64)"
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr should contain %q, got %q", want, stderr.String())
		}
	})

	t.Run("stdin_read_error_names_flag", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLIWithIO([]string{
			"--mode", "strict", "--image-a-base64", "-", "--image-b", pathB,
		}, failingReader{}, &stdout, &stderr)
		if code != exitError {
			t.Fatalf("exit=%d, want %d (stderr=%s stdout=%s)", code, exitError, stderr.String(), stdout.String())
		}
		if stdout.Len() != 0 {
			t.Errorf("stdout must stay empty on error, got %s", stdout.String())
		}
		for _, want := range []string{"--image-a-base64", "boom"} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("stderr should contain %q, got %q", want, stderr.String())
			}
		}
	})
}

// TestResolveStdinFlagsBase64Limit は stdin base64 の読み込みが
// maxImageBase64PayloadBytes で頭打ちになり、終端の無い入力でも
// 明確なエラーになることを検証する (Issue #958)。
func TestResolveStdinFlagsBase64Limit(t *testing.T) {
	const testLimit int64 = 16
	old := maxImageBase64PayloadBytes
	maxImageBase64PayloadBytes = testLimit
	t.Cleanup(func() { maxImageBase64PayloadBytes = old })

	argsFor := func() map[string]any { return map[string]any{"image_a_base64": "-"} }

	t.Run("exact_limit_ok", func(t *testing.T) {
		got := argsFor()
		if err := resolveStdinFlags(got, strings.NewReader(strings.Repeat("A", int(testLimit)))); err != nil {
			t.Fatalf("exact limit should be accepted: %v", err)
		}
		if got["image_a_base64"] != strings.Repeat("A", int(testLimit)) {
			t.Errorf("stdin value not stored verbatim: %q", got["image_a_base64"])
		}
	})

	t.Run("over_limit_errors", func(t *testing.T) {
		want := "read --image-a-base64 from stdin: input is larger than 16 bytes (limit for base64 inputs; resize or crop the images before comparison)"
		err := resolveStdinFlags(argsFor(), strings.NewReader(strings.Repeat("A", int(testLimit)+1)))
		if err == nil {
			t.Fatal("expected over-limit stdin to be rejected")
		}
		if got := err.Error(); got != want {
			t.Errorf("error: got %q want %q", got, want)
		}
	})

	t.Run("endless_reader_terminates", func(t *testing.T) {
		r := &endlessReader{}
		err := resolveStdinFlags(argsFor(), r)
		if err == nil {
			t.Fatal("expected endless stdin to be rejected")
		}
		if !strings.Contains(err.Error(), "--image-a-base64") || !strings.Contains(err.Error(), "larger than 16 bytes") {
			t.Errorf("error should name the flag and limit, got %q", err.Error())
		}
		if r.read != int(testLimit)+1 {
			t.Errorf("bytes consumed: got %d want %d", r.read, testLimit+1)
		}
	})
}

// TestParseCLIArgsBase64FileFlags は --image-a-base64-file / --image-b-base64-file が
// ファイル内容を image_a_base64 / image_b_base64 へ詰めることを固定する
// (Issue #972: 大きな base64 をシェル引数で渡すと execve の引数長上限に当たるため、
// インライン版とファイル版は同時指定をエラーにする)。
func TestParseCLIArgsBase64FileFlags(t *testing.T) {
	tmp := t.TempDir()
	writeFile := func(name, content string) string {
		path := filepath.Join(tmp, name)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	pathA := writeFile("a.b64", "aaa\n")
	pathB := writeFile("b.b64", "bbb")

	var stderr bytes.Buffer
	got, _, err := parseCLIArgs([]string{
		"--mode", "strict",
		"--image-a-base64-file", pathA,
		"--image-b-base64-file", pathB,
	}, io.Discard, &stderr)
	if err != nil {
		t.Fatalf("parseCLIArgs: %v", err)
	}
	if got["image_a_base64"] != "aaa\n" || got["image_b_base64"] != "bbb" {
		t.Errorf("file contents must map verbatim to base64 args: %v", got)
	}

	conflicts := []struct {
		args []string
		want string
	}{
		{
			[]string{"--mode", "strict", "--image-a-base64", "aaa", "--image-a-base64-file", pathA},
			"only one of --image-a-base64 and --image-a-base64-file can be specified",
		},
		{
			[]string{"--mode", "strict", "--image-b-base64", "bbb", "--image-b-base64-file", pathB},
			"only one of --image-b-base64 and --image-b-base64-file can be specified",
		},
	}
	for _, tc := range conflicts {
		stderr.Reset()
		if _, _, err := parseCLIArgs(tc.args, io.Discard, &stderr); err == nil {
			t.Fatalf("parseCLIArgs(%v) must fail", tc.args)
		} else if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("error should contain %q, got %q", tc.want, err.Error())
		}
	}

	stderr.Reset()
	_, _, err = parseCLIArgs([]string{
		"--mode", "strict", "--image-a-base64-file", filepath.Join(tmp, "missing.b64"),
	}, io.Discard, &stderr)
	if err == nil {
		t.Fatal("missing base64 file must fail")
	} else if !strings.Contains(err.Error(), "read --image-a-base64-file:") {
		t.Errorf("error should name the flag, got %q", err.Error())
	}

	// 上限超過は stdin 版と同様に明示エラーにする (生バイト数で判定する)。
	const testLimit int64 = 4
	old := maxImageBase64PayloadBytes
	maxImageBase64PayloadBytes = testLimit
	t.Cleanup(func() { maxImageBase64PayloadBytes = old })
	bigPath := writeFile("big.b64", strings.Repeat("A", int(testLimit)+1))
	stderr.Reset()
	_, _, err = parseCLIArgs([]string{
		"--mode", "strict", "--image-a-base64-file", bigPath,
	}, io.Discard, &stderr)
	if err == nil {
		t.Fatal("over-limit base64 file must fail")
	}
	want := "read --image-a-base64-file: input is larger than 4 bytes (limit for base64 inputs; resize or crop the images before comparison)"
	if err.Error() != want {
		t.Errorf("error: got %q want %q", err.Error(), want)
	}
}

// TestRunCLIBase64FileFlags は --image-a-base64-file / --image-b-base64-file で
// strict 比較が成功し、インライン版との同時指定が exit 1 になることを固定する
// (Issue #972)。改行付きの base64 ファイルでも、空白除去する resolveImageInput
// 経路で比較できることも併せて見る。
func TestRunCLIBase64FileFlags(t *testing.T) {
	tmp := t.TempDir()
	pathA := saveTempImage(t, tmp, "a.png", generateSolidImage(8, 8, color.White))
	pathB := saveTempImage(t, tmp, "b.png", generateSolidImage(8, 8, color.White))
	payload := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(data) + "\n"
	}
	fileA := filepath.Join(tmp, "a.b64")
	fileB := filepath.Join(tmp, "b.b64")
	if err := os.WriteFile(fileA, []byte(payload(pathA)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte(payload(pathB)), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{
		"--mode", "strict",
		"--image-a-base64-file", fileA,
		"--image-b-base64-file", fileB,
		"--generate-diff=false",
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitSuccess {
		t.Fatalf("exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	var result map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.String())
	}
	if result["status"] != "success" {
		t.Errorf("status=%v, want success", result["status"])
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLIWithIO([]string{
		"--mode", "strict",
		"--image-a-base64", payload(pathA),
		"--image-a-base64-file", fileA,
		"--image-b", pathB,
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitError {
		t.Fatalf("exit=%d, want %d (stderr=%s stdout=%s)", code, exitError, stderr.String(), stdout.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout must stay empty on error, got %s", stdout.String())
	}
	want := "only one of --image-a-base64 and --image-a-base64-file can be specified"
	if !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr should contain %q, got %q", want, stderr.String())
	}
}

// TestRunCLIStdinFileAndImageFlags は --web-layout-file / --figma-layout-file と
// --image-a / --image-b の値 "-" が stdin から読まれ、比較まで届くことを固定する
// (Issue #1049)。stdin は1本のため、"-" フラグが2つある場合と、対になる入力が
// 同時指定されている場合は stdin を読まずに exit 1 になることも併せて見る。
func TestRunCLIStdinFileAndImageFlags(t *testing.T) {
	tmp := t.TempDir()
	pathA := saveTempImage(t, tmp, "a.png", generateSolidImage(8, 8, color.White))
	pathB := saveTempImage(t, tmp, "b.png", generateSolidImage(8, 8, color.White))
	figma := `[{"id":"1","name":"a","x":0,"y":0,"w":10,"h":10}]`
	web := `[{"selector":".a","x":0,"y":0,"w":10,"h":10}]`
	pngBytes := func(path string) []byte {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	runOK := func(name string, args []string, stdin io.Reader) {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runCLIWithIO(args, stdin, &stdout, &stderr)
			if code != exitSuccess {
				t.Fatalf("exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
			}
			var result map[string]any
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.String())
			}
			if result["status"] != "success" {
				t.Errorf("status=%v, want success", result["status"])
			}
		})
	}
	runOK("web_layout_file_from_stdin", []string{
		"--mode", "layout_integrity", "--web-layout-file", "-",
	}, strings.NewReader(web))
	runOK("figma_layout_file_from_stdin", []string{
		"--mode", "layout_tree", "--figma-layout-file", "-", "--web-layout", web,
	}, strings.NewReader(figma))
	runOK("web_layout_file_from_stdin_layout_tree", []string{
		"--mode", "layout_tree", "--figma-layout", figma, "--web-layout-file", "-",
	}, strings.NewReader(web))
	runOK("web_layout_inline_dash_from_stdin", []string{
		"--mode", "layout_integrity", "--web-layout", "-",
	}, strings.NewReader(web))
	runOK("image_a_raw_bytes_from_stdin", []string{
		"--mode", "strict", "--image-a", "-", "--image-b", pathB, "--generate-diff=false",
	}, bytes.NewReader(pngBytes(pathA)))
	runOK("image_b_raw_bytes_from_stdin", []string{
		"--mode", "strict", "--image-a", pathA, "--image-b", "-", "--generate-diff=false",
	}, bytes.NewReader(pngBytes(pathB)))

	runErr := func(name string, args []string, stdin io.Reader, want string) {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runCLIWithIO(args, stdin, &stdout, &stderr)
			if code != exitError {
				t.Fatalf("exit=%d, want %d (stderr=%s stdout=%s)", code, exitError, stderr.String(), stdout.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout must stay empty on error, got %s", stdout.String())
			}
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("stderr should contain %q, got %q", want, stderr.String())
			}
		})
	}
	runErr("two_stdin_layout_files_rejected", []string{
		"--mode", "layout_tree", "--figma-layout-file", "-", "--web-layout-file", "-",
	}, strings.NewReader(web), "only one flag can read from stdin (got --figma-layout-file, --web-layout-file)")
	runErr("image_and_layout_stdin_rejected", []string{
		"--mode", "strict", "--image-a", "-", "--image-b-base64", "-",
	}, bytes.NewReader(pngBytes(pathA)), "only one flag can read from stdin (got --image-b-base64, --image-a)")
	runErr("web_layout_inline_conflicts_with_stdin_file", []string{
		"--mode", "layout_integrity", "--web-layout-file", "-", "--web-layout", web,
	}, strings.NewReader(web), "only one of --web-layout-file and --web-layout can be specified")
	runErr("image_base64_conflicts_with_stdin_image", []string{
		"--mode", "strict", "--image-a", "-", "--image-a-base64", "aaa", "--image-b", pathB,
	}, bytes.NewReader(pngBytes(pathA)), "only one of --image-a and --image-a-base64 can be specified")
	runErr("stdin_read_error_names_flag", []string{
		"--mode", "layout_integrity", "--web-layout-file", "-",
	}, failingReader{}, "read --web-layout-file from stdin: boom")
}

// TestResolveStdinFlagsLimits は stdin 画像 (生バイト) と layout JSON の読み込みが
// それぞれ maxStdinImageBytes / maxStdinLayoutBytes で頭打ちになり、上限ちょうどは
// 受け付け、上限超過と終端の無い入力は明示エラーになることを検証する (Issue #1049)。
func TestResolveStdinFlagsLimits(t *testing.T) {
	t.Run("layout_exact_limit_ok_and_path_removed", func(t *testing.T) {
		old := maxStdinLayoutBytes
		maxStdinLayoutBytes = 4
		t.Cleanup(func() { maxStdinLayoutBytes = old })
		got := map[string]any{"web_layout_path": "-"}
		if err := resolveStdinFlags(got, strings.NewReader("abcd")); err != nil {
			t.Fatalf("exact limit should be accepted: %v", err)
		}
		if got["web_layout"] != "abcd" {
			t.Errorf("stdin JSON not stored verbatim: %q", got["web_layout"])
		}
		if _, ok := got["web_layout_path"]; ok {
			t.Errorf("web_layout_path must be removed after stdin resolution: %v", got)
		}
	})

	t.Run("layout_over_limit_errors", func(t *testing.T) {
		old := maxStdinLayoutBytes
		maxStdinLayoutBytes = 4
		t.Cleanup(func() { maxStdinLayoutBytes = old })
		err := resolveStdinFlags(map[string]any{"web_layout_path": "-"}, strings.NewReader("abcde"))
		want := "read --web-layout-file from stdin: input is larger than 4 bytes (limit for layout JSON inputs)"
		if err == nil {
			t.Fatal("expected over-limit stdin to be rejected")
		}
		if err.Error() != want {
			t.Errorf("error: got %q want %q", err.Error(), want)
		}
	})

	t.Run("layout_endless_reader_terminates", func(t *testing.T) {
		old := maxStdinLayoutBytes
		maxStdinLayoutBytes = 4
		t.Cleanup(func() { maxStdinLayoutBytes = old })
		r := &endlessReader{}
		err := resolveStdinFlags(map[string]any{"figma_layout_path": "-"}, r)
		if err == nil {
			t.Fatal("expected endless stdin to be rejected")
		}
		if !strings.Contains(err.Error(), "--figma-layout-file") || !strings.Contains(err.Error(), "larger than 4 bytes") {
			t.Errorf("error should name the flag and limit, got %q", err.Error())
		}
		if r.read != 5 {
			t.Errorf("bytes consumed: got %d want %d", r.read, 5)
		}
	})

	t.Run("image_exact_limit_ok_base64_encoded", func(t *testing.T) {
		old := maxStdinImageBytes
		maxStdinImageBytes = 3
		t.Cleanup(func() { maxStdinImageBytes = old })
		got := map[string]any{"image_path_a": "-"}
		if err := resolveStdinFlags(got, strings.NewReader("abc")); err != nil {
			t.Fatalf("exact limit should be accepted: %v", err)
		}
		if got["image_a_base64"] != "YWJj" {
			t.Errorf("stdin bytes should be base64-encoded: %q", got["image_a_base64"])
		}
		if _, ok := got["image_path_a"]; ok {
			t.Errorf("image_path_a must be removed after stdin resolution: %v", got)
		}
	})

	t.Run("image_over_limit_errors", func(t *testing.T) {
		old := maxStdinImageBytes
		maxStdinImageBytes = 3
		t.Cleanup(func() { maxStdinImageBytes = old })
		err := resolveStdinFlags(map[string]any{"image_path_b": "-"}, strings.NewReader("abcd"))
		want := "read --image-b from stdin: input is larger than 3 bytes (limit for image inputs; resize or crop the images before comparison)"
		if err == nil {
			t.Fatal("expected over-limit stdin to be rejected")
		}
		if err.Error() != want {
			t.Errorf("error: got %q want %q", err.Error(), want)
		}
	})
}

// TestRunCLIErrorBodyUsesCLIFlagNames はハンドラのエラー本文に出る MCP の入力
// パラメータ名が、stderr では CLI フラグ名へ置換されることを固定する。
func TestRunCLIErrorBodyUsesCLIFlagNames(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{
		"--mode", "strict",
		"--image-a", "testdata/webp-vp8.webp",
		"--image-b", "/nope.png",
	}, strings.NewReader(""), &stdout, &stderr)
	if code != exitError {
		t.Fatalf("expected exit 1, got %d stderr=%s", code, stderr.String())
	}
	errOut := stderr.String()
	if !strings.Contains(errOut, "failed to read --image-b:") {
		t.Errorf("expected --image-b in error body, got %q", errOut)
	}
	if strings.Contains(errOut, "image_path_b") {
		t.Errorf("MCP param name must not remain, got %q", errOut)
	}
}

func TestMCPPathParamReplacer(t *testing.T) {
	for in, want := range map[string]string{
		"figma_layout_path and figma_layout": "--figma-layout-file and --figma-layout",
		"web_layout_path and web_layout":     "--web-layout-file and --web-layout",
		"image_path_a or image_a_base64":     "--image-a or --image-a-base64",
		"image_path_b or image_b_base64":     "--image-b or --image-b-base64",
	} {
		if got := mcpPathParamReplacer.Replace(in); got != want {
			t.Errorf("Replace(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestParseCLIArgsRejectsEmptyMode(t *testing.T) {
	for _, args := range [][]string{{"--mode="}, {"--mode", ""}} {
		var stderr bytes.Buffer
		_, _, err := parseCLIArgs(args, io.Discard, &stderr)
		if err == nil {
			t.Fatalf("%q: expected error for empty --mode", args)
		}
		msg := err.Error()
		if !strings.Contains(msg, "--mode is empty") {
			t.Errorf("%q: error should say --mode is empty, got %q", args, msg)
		}
		if strings.Contains(msg, "Unknown") {
			t.Errorf("%q: error must not say Unknown, got %q", args, msg)
		}
		if !strings.Contains(stderr.String(), "Usage:") {
			t.Errorf("%q: stderr should contain Usage, got %q", args, stderr.String())
		}
	}
}

// TestParseCLIArgsRejectsRepeatedIgnoreFlags は --ignore-nodes / --ignore-region の
// 重複指定が最後の値で黙って上書きされず、フラグ名付きの明示エラーになることを固定する。
func TestParseCLIArgsRejectsRepeatedIgnoreFlags(t *testing.T) {
	for _, name := range []string{"--ignore-nodes", "--ignore-region"} {
		var stderr bytes.Buffer
		_, _, err := parseCLIArgs([]string{"--mode", "layout_tree", name, "a", name, "b"}, io.Discard, &stderr)
		if err == nil {
			t.Fatalf("%s repeated must fail", name)
		}
		if !strings.Contains(err.Error(), name[2:]) || !strings.Contains(err.Error(), "more than once") {
			t.Errorf("error should name the flag and the cause, got %q", err)
		}
	}
}

func TestParseCLIArgsRejectsEmptyStringFlag(t *testing.T) {
	for _, flagName := range []string{
		"--image-a", "--image-b", "--image-a-base64", "--image-b-base64",
		"--figma-layout", "--web-layout", "--figma-layout-file", "--web-layout-file",
		"--ignore-region", "--ignore-nodes", "--viewport-preset",
	} {
		var stderr bytes.Buffer
		_, _, err := parseCLIArgs([]string{"--mode", "strict", flagName, ""}, io.Discard, &stderr)
		if err == nil {
			t.Fatalf("%s: expected error for empty value", flagName)
		}
		if !strings.Contains(err.Error(), flagName) || !strings.Contains(err.Error(), "empty") {
			t.Errorf("%s: error should name the flag and mention empty, got %q", flagName, err.Error())
		}
	}
}

func TestRunCLIUnknownSnakeCaseFlagHint(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLIWithIO([]string{"--mode", "layout_integrity", "--web_layout", "[]"}, strings.NewReader(""), &stdout, &stderr)
	if code != exitError {
		t.Fatalf("expected exit 1, got %d", code)
	}
	want := "unknown flag --web_layout; the CLI flag is --web-layout (MCP parameter name is web_layout)"
	first, _, _ := strings.Cut(stderr.String(), "\n")
	if first != want {
		t.Errorf("first stderr line = %q, want %q", first, want)
	}
	if !strings.Contains(stderr.String(), "Usage:") {
		t.Errorf("Usage should follow the hint, got %q", stderr.String())
	}

	// ハイフン版に対応しない名前は従来のエラーのまま。
	stderr.Reset()
	runCLIWithIO([]string{"--no_such_flag"}, strings.NewReader(""), &stdout, &stderr)
	first, _, _ = strings.Cut(stderr.String(), "\n")
	if first != "flag provided but not defined: -no_such_flag" {
		t.Errorf("unrelated flag keeps original error, got %q", first)
	}
}

func TestRunCLIParseErrorParamHints(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"mcp name as flag", []string{"--mode", "strict", "--image_path_a", "a.png", "--image_b", "b.png"}, "hint: CLI flag is --image-a\n"},
		{"mcp name as positional", []string{"--mode", "strict", "min_match=90"}, "hint: CLI flag is --min-match\n"},
		{"unknown flag", []string{"--mode", "strict", "--bogus"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := runCLIWithIO(tc.args, strings.NewReader(""), &stdout, &stderr); code != exitError {
				t.Fatalf("exit=%d want %d", code, exitError)
			}
			got := stderr.String()
			if tc.want == "" {
				if strings.Contains(got, "hint:") {
					t.Errorf("unexpected hint: %q", got)
				}
				return
			}
			if !strings.Contains(got, tc.want) {
				t.Errorf("stderr missing %q: %q", tc.want, got)
			}
		})
	}
}
