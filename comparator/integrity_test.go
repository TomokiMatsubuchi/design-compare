package comparator

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestViewportSizeForPreset(t *testing.T) {
	w, h, err := ViewportSizeForPreset("")
	if err != nil {
		t.Fatalf("empty preset: %v", err)
	}
	if w != 768 || h != 1024 {
		t.Errorf("empty preset: got %.0fx%.0f, want 768x1024", w, h)
	}

	w, h, err = ViewportSizeForPreset(ViewportPresetIPadPortrait)
	if err != nil {
		t.Fatalf("portrait: %v", err)
	}
	if w != DefaultIPadViewportWidth || h != DefaultIPadViewportHeight {
		t.Errorf("portrait: got %.0fx%.0f", w, h)
	}

	w, h, err = ViewportSizeForPreset(ViewportPresetIPadLandscape)
	if err != nil {
		t.Fatalf("landscape: %v", err)
	}
	if w != DefaultIPadLandscapeViewportWidth || h != DefaultIPadLandscapeViewportHeight {
		t.Errorf("landscape: got %.0fx%.0f, want 1024x768", w, h)
	}
	if w != 1024 || h != 768 {
		t.Errorf("landscape constants: got %.0fx%.0f", w, h)
	}

	_, _, err = ViewportSizeForPreset("iphone")
	if err == nil {
		t.Fatal("expected unknown preset error")
	}
	if !strings.Contains(err.Error(), "unknown viewport_preset") {
		t.Errorf("error should mention unknown viewport_preset, got %v", err)
	}
	if !strings.Contains(err.Error(), ViewportPresetIPadPortrait) || !strings.Contains(err.Error(), ViewportPresetIPadLandscape) {
		t.Errorf("error should list valid presets, got %v", err)
	}
}

func TestDefaultIPadConstants(t *testing.T) {
	if DefaultIPadViewportWidth != 768 || DefaultIPadViewportHeight != 1024 {
		t.Errorf("portrait constants = %dx%d", DefaultIPadViewportWidth, DefaultIPadViewportHeight)
	}
	if DefaultIPadLandscapeViewportWidth != 1024 || DefaultIPadLandscapeViewportHeight != 768 {
		t.Errorf("landscape constants = %dx%d", DefaultIPadLandscapeViewportWidth, DefaultIPadLandscapeViewportHeight)
	}
}

func TestCheckLayoutIntegrity(t *testing.T) {
	t.Run("portrait_in_bounds_success", func(t *testing.T) {
		web := `[{"selector":"#page","x":0,"y":0,"w":768,"h":200}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.IssueCount != 0 || res.CheckedNodes != 1 {
			t.Fatalf("got status=%s issues=%d checked=%d details=%v", res.Status, res.IssueCount, res.CheckedNodes, res.Details)
		}
		if res.ParentCheckedNodes != 0 {
			t.Errorf("parent_checked_nodes=%d, want 0 (no parent refs)", res.ParentCheckedNodes)
		}
		// Issue #1020: ignore 前の解析総数も常時返る。
		if res.ParsedNodes != 1 {
			t.Errorf("parsed_nodes=%d, want 1", res.ParsedNodes)
		}
		if raw0, _ := json.Marshal(res); !strings.Contains(string(raw0), `"parsed_nodes":1`) {
			t.Errorf("parsed_nodes should always be present, got %s", raw0)
		}
		// Issue #954: ゼロ幾何除外が無くても件数フィールドは常時返る。
		if res.SkippedZeroGeometryNodes != 0 {
			t.Errorf("skipped_zero_geometry_nodes=%d, want 0", res.SkippedZeroGeometryNodes)
		}
		if raw0, _ := json.Marshal(res); !strings.Contains(string(raw0), `"skipped_zero_geometry_nodes":0`) {
			t.Errorf("skipped_zero_geometry_nodes should always be present, got %s", raw0)
		}
		// Issue #960: 旧フィールド skipped_zero_geometry は 0 のとき省略する。
		if raw0, _ := json.Marshal(res); strings.Contains(string(raw0), `"skipped_zero_geometry":`) {
			t.Errorf("skipped_zero_geometry should be omitted when 0, got %s", raw0)
		}
		if len(res.Details) == 0 || !strings.Contains(res.Details[0], "parent_overflow was not applied") {
			t.Errorf("expected parent_overflow skip note in the summary line, got %v", res.Details)
		}
		raw, _ := json.Marshal(res)
		if strings.Contains(string(raw), `"issues"`) {
			t.Errorf("issues should be omitempty when empty, got %s", raw)
		}
		if strings.Contains(string(raw), `"unresolved_parent_refs"`) {
			t.Errorf("unresolved_parent_refs should be omitempty when empty, got %s", raw)
		}
		// Issue #1014: ゼロ幾何親でのスキップが無いとき skipped_parent_refs は省略する。
		if len(res.SkippedParentRefs) != 0 || strings.Contains(string(raw), `"skipped_parent_refs"`) {
			t.Errorf("skipped_parent_refs should be omitted when empty, got %v / %s", res.SkippedParentRefs, raw)
		}
	})

	t.Run("wide_900_mismatch_portrait_ok_landscape", func(t *testing.T) {
		web := `[{"selector":"#wide","x":0,"y":0,"w":900,"h":100}]`
		portrait, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if portrait.Status != "mismatch" || portrait.IssueCount < 1 || portrait.Issues[0].Type != "viewport_overflow_x" {
			t.Fatalf("portrait: %#v", portrait)
		}
		if portrait.Issues[0].Edge != "right" || portrait.Issues[0].OverflowPx != 132 {
			t.Errorf("portrait edge/overflow: edge=%q overflow_px=%g, want right/132", portrait.Issues[0].Edge, portrait.Issues[0].OverflowPx)
		}
		// Issue #848: 子の右辺 900 が viewport 幅 768 を超えている。
		if portrait.Issues[0].ChildEdge != 900 || portrait.Issues[0].LimitEdge != 768 {
			t.Errorf("portrait child_edge/limit_edge: child_edge=%g limit_edge=%g, want 900/768", portrait.Issues[0].ChildEdge, portrait.Issues[0].LimitEdge)
		}
		if portrait.Issues[0].ParentSelector != "" {
			t.Errorf("viewport_overflow_x must omit parent_selector, got %q", portrait.Issues[0].ParentSelector)
		}
		wantNode := LayoutIssueNode{X: 0, Y: 0, W: 900, H: 100}
		if portrait.Issues[0].Node != wantNode {
			t.Errorf("portrait node=%#v, want %#v", portrait.Issues[0].Node, wantNode)
		}

		landscape, err := CheckLayoutIntegrity(web, 1024, 768, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if landscape.Status != "success" || landscape.IssueCount != 0 {
			t.Fatalf("landscape should succeed for 900px width, got %#v", landscape)
		}
	})

	// Issue #603: right=812 / viewport_width=768 → overflow_px=44, edge=right, node 付き。
	t.Run("right_812_overflow_px_44", func(t *testing.T) {
		web := `[{"selector":".card","x":0,"y":10,"w":812,"h":120}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "mismatch" || res.IssueCount != 1 || res.Issues[0].Type != "viewport_overflow_x" {
			t.Fatalf("got %#v", res)
		}
		if res.Issues[0].Edge != "right" || res.Issues[0].OverflowPx != 44 {
			t.Errorf("edge/overflow: edge=%q overflow_px=%g, want right/44", res.Issues[0].Edge, res.Issues[0].OverflowPx)
		}
		if res.Issues[0].ChildEdge != 812 || res.Issues[0].LimitEdge != 768 {
			t.Errorf("child_edge/limit_edge: child_edge=%g limit_edge=%g, want 812/768", res.Issues[0].ChildEdge, res.Issues[0].LimitEdge)
		}
		// 数値フィールドは常に応答 JSON へ載る（omitempty なし）。
		raw, _ := json.Marshal(res)
		if !strings.Contains(string(raw), `"child_edge":812`) || !strings.Contains(string(raw), `"limit_edge":768`) {
			t.Errorf("response JSON should carry child_edge=812 / limit_edge=768, got %s", raw)
		}
		wantNode := LayoutIssueNode{X: 0, Y: 10, W: 812, H: 120}
		if res.Issues[0].Node != wantNode {
			t.Errorf("node=%#v, want %#v", res.Issues[0].Node, wantNode)
		}
		if res.Issues[0].ParentSelector != "" {
			t.Errorf("viewport_overflow_x must omit parent_selector, got %q", res.Issues[0].ParentSelector)
		}
		if !strings.Contains(res.Issues[0].Detail, "right=812.00") || !strings.Contains(res.Issues[0].Detail, "viewport_width=768") {
			t.Errorf("detail should keep right=812.00 / viewport_width=768 wording, got %q", res.Issues[0].Detail)
		}
	})

	t.Run("fractional_viewport_echoed_in_details", func(t *testing.T) {
		web := `[{"selector":".card","x":0,"y":0,"w":770,"h":100}]`
		res, err := CheckLayoutIntegrity(web, 768.5, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.Details[0], "viewport 768.5x1024 CSS px") {
			t.Errorf("details[0]=%q, want viewport 768.5x1024", res.Details[0])
		}
		if res.IssueCount != 1 || !strings.Contains(res.Issues[0].Detail, "viewport_width=768.5") {
			t.Errorf("issue detail should carry viewport_width=768.5, got %#v", res.Issues)
		}
		small, err := CheckLayoutIntegrity(web, 0.5, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(small.Details[0], "viewport 0.5x1024 CSS px") {
			t.Errorf("details[0]=%q, want viewport 0.5x1024", small.Details[0])
		}
	})

	t.Run("wide_1100_mismatch_landscape", func(t *testing.T) {
		web := `[{"selector":"#wide","x":0,"y":0,"w":1100,"h":100}]`
		res, err := CheckLayoutIntegrity(web, 1024, 768, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "mismatch" || res.IssueCount < 1 || res.Issues[0].Type != "viewport_overflow_x" {
			t.Fatalf("got %#v", res)
		}
		if res.Issues[0].Edge != "right" || res.Issues[0].OverflowPx != 76 {
			t.Errorf("edge/overflow: edge=%q overflow_px=%g, want right/76", res.Issues[0].Edge, res.Issues[0].OverflowPx)
		}
	})

	t.Run("negative_x_overflow", func(t *testing.T) {
		web := `[{"selector":"#neg","x":-10,"y":0,"w":100,"h":50}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "mismatch" || res.Issues[0].Type != "viewport_overflow_x" {
			t.Fatalf("got %#v", res)
		}
		if res.Issues[0].Edge != "left" || res.Issues[0].OverflowPx != 10 {
			t.Errorf("edge/overflow: edge=%q overflow_px=%g, want left/10", res.Issues[0].Edge, res.Issues[0].OverflowPx)
		}
		// 左は viewport の左端 0 が上限。子の辺は負の座標のまま返す。
		if res.Issues[0].ChildEdge != -10 || res.Issues[0].LimitEdge != 0 {
			t.Errorf("child_edge/limit_edge: child_edge=%g limit_edge=%g, want -10/0", res.Issues[0].ChildEdge, res.Issues[0].LimitEdge)
		}
	})

	t.Run("tall_page_vertical_scroll_ok", func(t *testing.T) {
		web := `[{"selector":"#tall","x":0,"y":0,"w":768,"h":2000}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" {
			t.Fatalf("vertical overflow of viewport should not fail, got %#v", res)
		}
	})

	t.Run("parent_overflow", func(t *testing.T) {
		web := `[{"selector":"#card","x":0,"y":0,"w":400,"h":200},{"selector":"#child","x":0,"y":0,"w":500,"h":50,"parent":"#card"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "mismatch" {
			t.Fatalf("status=%s", res.Status)
		}
		if res.ParentCheckedNodes != 1 {
			t.Errorf("parent_checked_nodes=%d, want 1", res.ParentCheckedNodes)
		}
		if len(res.UnresolvedParentRefs) != 0 {
			t.Errorf("unresolved_parent_refs=%v", res.UnresolvedParentRefs)
		}
		if res.IssueCount != 1 {
			t.Errorf("issue_count=%d, want 1 (single-edge overflow)", res.IssueCount)
		}
		found := false
		for _, issue := range res.Issues {
			if issue.Type == "parent_overflow" && issue.Selector == "#child" {
				found = true
				if issue.Edge != "right" || issue.OverflowPx != 100 {
					t.Errorf("parent_overflow edge/overflow: edge=%q overflow_px=%g, want right/100", issue.Edge, issue.OverflowPx)
				}
				// Issue #848: 子の右辺 500 が親の右辺 400 を超えている。
				if issue.ChildEdge != 500 || issue.LimitEdge != 400 {
					t.Errorf("parent_overflow child_edge/limit_edge: child_edge=%g limit_edge=%g, want 500/400", issue.ChildEdge, issue.LimitEdge)
				}
				if issue.ParentSelector != "#card" {
					t.Errorf("parent_selector=%q, want #card", issue.ParentSelector)
				}
				wantNode := LayoutIssueNode{X: 0, Y: 0, W: 500, H: 50}
				if issue.Node != wantNode {
					t.Errorf("parent_overflow node=%#v, want %#v", issue.Node, wantNode)
				}
			}
			if issue.Type == "viewport_overflow_x" {
				t.Errorf("unexpected viewport overflow: %#v", issue)
			}
		}
		if !found {
			t.Fatalf("missing parent_overflow: %#v", res.Issues)
		}
	})

	// Issue #641: 左右同時はみ出しは辺ごとに 2 件返す（最初の辺だけに潰さない）。
	t.Run("parent_overflow_both_horizontal_edges", func(t *testing.T) {
		// 親より幅広の子が左右両方ではみ出す。ビューポート内に収め、parent_overflow だけを数える。
		// 親 x=100,w=200 / 子 x=50,w=300 → left 50px・right 50px。
		web := `[{"selector":"#card","x":100,"y":0,"w":200,"h":200},{"selector":"#child","x":50,"y":0,"w":300,"h":50,"parent":"#card"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "mismatch" {
			t.Fatalf("status=%s", res.Status)
		}
		if res.ParentCheckedNodes != 1 {
			t.Errorf("parent_checked_nodes=%d, want 1", res.ParentCheckedNodes)
		}
		if res.IssueCount != 2 {
			t.Fatalf("issue_count=%d, want 2; issues=%#v", res.IssueCount, res.Issues)
		}
		var parentIssues []LayoutIssue
		for _, issue := range res.Issues {
			if issue.Type == "viewport_overflow_x" {
				t.Errorf("unexpected viewport overflow: %#v", issue)
			}
			if issue.Type == "parent_overflow" && issue.Selector == "#child" {
				parentIssues = append(parentIssues, issue)
			}
		}
		if len(parentIssues) != 2 {
			t.Fatalf("parent_overflow count=%d, want 2 (left+right); issues=%#v", len(parentIssues), res.Issues)
		}
		byEdge := map[string]LayoutIssue{}
		for _, issue := range parentIssues {
			byEdge[issue.Edge] = issue
		}
		left, okLeft := byEdge["left"]
		right, okRight := byEdge["right"]
		if !okLeft || !okRight {
			t.Fatalf("edges=%v, want left and right", byEdge)
		}
		if left.OverflowPx != 50 {
			t.Errorf("left overflow_px=%g, want 50", left.OverflowPx)
		}
		if right.OverflowPx != 50 { // (50+300) - (100+200) = 50
			t.Errorf("right overflow_px=%g, want 50", right.OverflowPx)
		}
		// limit_edge は親の該当辺（左 100 / 右 300）。
		if left.ChildEdge != 50 || left.LimitEdge != 100 {
			t.Errorf("left child_edge/limit_edge=%g/%g, want 50/100", left.ChildEdge, left.LimitEdge)
		}
		if right.ChildEdge != 350 || right.LimitEdge != 300 {
			t.Errorf("right child_edge/limit_edge=%g/%g, want 350/300", right.ChildEdge, right.LimitEdge)
		}
		if left.ParentSelector != "#card" || right.ParentSelector != "#card" {
			t.Errorf("parent_selector left=%q right=%q, want #card", left.ParentSelector, right.ParentSelector)
		}
		// 報告順は left → right → top → bottom。
		if parentIssues[0].Edge != "left" || parentIssues[1].Edge != "right" {
			t.Errorf("edge order=%q,%q, want left,right", parentIssues[0].Edge, parentIssues[1].Edge)
		}
	})

	// Issue #848: 上下の親はみ出しでも child_edge / limit_edge は OverflowPx の差と一致する。
	t.Run("parent_overflow_vertical_edges", func(t *testing.T) {
		// 親 y=0,h=100 / 子 y=-20,h=140 → 上 20px・下 20px。
		web := `[{"selector":"#card","x":0,"y":0,"w":400,"h":100},{"selector":"#child","x":10,"y":-20,"w":100,"h":140,"parent":"#card"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.IssueCount != 2 || len(res.Issues) != 2 {
			t.Fatalf("issue_count=%d, want 2; issues=%#v", res.IssueCount, res.Issues)
		}
		if res.Issues[0].Edge != "top" || res.Issues[1].Edge != "bottom" {
			t.Fatalf("edges=%q,%q, want top,bottom", res.Issues[0].Edge, res.Issues[1].Edge)
		}
		top, bottom := res.Issues[0], res.Issues[1]
		if top.ChildEdge != -20 || top.LimitEdge != 0 || top.OverflowPx != 20 {
			t.Errorf("top child_edge/limit_edge/overflow=%g/%g/%g, want -20/0/20", top.ChildEdge, top.LimitEdge, top.OverflowPx)
		}
		if bottom.ChildEdge != 120 || bottom.LimitEdge != 100 || bottom.OverflowPx != 20 {
			t.Errorf("bottom child_edge/limit_edge/overflow=%g/%g/%g, want 120/100/20", bottom.ChildEdge, bottom.LimitEdge, bottom.OverflowPx)
		}
	})

	t.Run("missing_parent_skips_parent_check", func(t *testing.T) {
		web := `[{"selector":"#orphan","x":0,"y":0,"w":100,"h":50,"parent":"#gone"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.IssueCount != 0 {
			t.Fatalf("got %#v", res)
		}
		if res.ParentCheckedNodes != 0 {
			t.Errorf("parent_checked_nodes=%d, want 0", res.ParentCheckedNodes)
		}
		if len(res.UnresolvedParentRefs) != 1 || res.UnresolvedParentRefs[0] != "Web: '#gone'" {
			t.Fatalf("unresolved_parent_refs=%v", res.UnresolvedParentRefs)
		}
		if res.ParentOverflowSkippedZeroGeom != 0 {
			t.Fatalf("expected no zero-geom skips, got %d", res.ParentOverflowSkippedZeroGeom)
		}
		// Issue #1014: 親欠落のスキップは skipped_parent_refs に入れない。
		if len(res.SkippedParentRefs) != 0 {
			t.Fatalf("missing parent must not appear in skipped_parent_refs, got %v", res.SkippedParentRefs)
		}
		if len(res.Details) == 0 || !strings.Contains(res.Details[0], "Skipped parent_overflow") || !strings.Contains(res.Details[0], "1 unresolved parent ref") {
			t.Fatalf("details should mention skipped parent_overflow, got %v", res.Details)
		}
		if !strings.Contains(res.Details[0], "parent_overflow was not applied") {
			t.Errorf("expected parent_overflow skip note in the summary line, got %v", res.Details)
		}
	})

	t.Run("self_referential_parent_reported", func(t *testing.T) {
		// parent が自分自身だと包含検査が常に無発火になるため、未解決と同じく報告する。
		web := `[{"selector":"#self","x":0,"y":0,"w":100,"h":50,"parent":"#self"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.IssueCount != 0 {
			t.Fatalf("got %#v", res)
		}
		if res.ParentCheckedNodes != 0 {
			t.Errorf("parent_checked_nodes=%d, want 0", res.ParentCheckedNodes)
		}
		if len(res.UnresolvedParentRefs) != 1 || res.UnresolvedParentRefs[0] != "Web: '#self'" {
			t.Fatalf("unresolved_parent_refs=%v, want [Web: '#self']", res.UnresolvedParentRefs)
		}
		if len(res.Details) == 0 || !strings.Contains(res.Details[0], "1 unresolved parent ref") {
			t.Fatalf("details should mention unresolved self-ref, got %v", res.Details)
		}
	})

	t.Run("no_parent_refs_reports_parent_checked_zero", func(t *testing.T) {
		// 親キーを持たないフラットな DOM。viewport 内で崩れが無くても parent_overflow は未適用。
		web := `[{"selector":"#a","x":0,"y":0,"w":768,"h":100},{"selector":"#b","x":10,"y":10,"w":100,"h":50}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.IssueCount != 0 || res.CheckedNodes != 2 {
			t.Fatalf("got %#v", res)
		}
		if res.ParentCheckedNodes != 0 {
			t.Errorf("parent_checked_nodes=%d, want 0", res.ParentCheckedNodes)
		}
		if len(res.UnresolvedParentRefs) != 0 {
			t.Errorf("unresolved_parent_refs=%v", res.UnresolvedParentRefs)
		}
		if len(res.Details) != 1 || !strings.Contains(res.Details[0], "parent_overflow was not applied (parent_checked_nodes=0).") {
			t.Errorf("expected the note on the summary line only, got %v", res.Details)
		}
	})

	t.Run("parent_typo_unresolved_ref", func(t *testing.T) {
		web := `[{"selector":"#card","x":0,"y":0,"w":400,"h":200},{"selector":"#child","x":0,"y":0,"w":500,"h":50,"parent":"#card-typo"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		// 親が解決できないため parent_overflow はスキップされ、viewport にも収まっていれば success。
		if res.Status != "success" {
			t.Fatalf("got %#v", res)
		}
		if res.ParentCheckedNodes != 0 {
			t.Errorf("parent_checked_nodes=%d, want 0", res.ParentCheckedNodes)
		}
		if len(res.UnresolvedParentRefs) != 1 || res.UnresolvedParentRefs[0] != "Web: '#card-typo'" {
			t.Errorf("unresolved_parent_refs=%v, want [Web: '#card-typo']", res.UnresolvedParentRefs)
		}
	})

	t.Run("zero_geometry_parent_skips_parent_check", func(t *testing.T) {
		// 親は入力にあるが w/h=0 のため parent_overflow 不可。status は success のまま件数で可視化。
		web := `[{"selector":"#card","x":0,"y":0,"w":0,"h":0},{"selector":"#child","x":0,"y":0,"w":100,"h":50,"parent":"#card"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.IssueCount != 0 || res.CheckedNodes != 1 {
			t.Fatalf("got %#v", res)
		}
		if res.ParentCheckedNodes != 0 {
			t.Errorf("parent_checked_nodes=%d, want 0", res.ParentCheckedNodes)
		}
		if len(res.UnresolvedParentRefs) != 0 {
			t.Fatalf("zero-geometry parent should not be unresolved_parent_refs, got %v", res.UnresolvedParentRefs)
		}
		if res.ParentOverflowSkippedZeroGeom != 1 {
			t.Fatalf("parent_overflow_skipped_zero_geom=%d", res.ParentOverflowSkippedZeroGeom)
		}
		// Issue #1014: Issue の例（#wrap は #child の親で w=h=0）と同じ形で、子の selector を返す。
		if len(res.SkippedParentRefs) != res.ParentOverflowSkippedZeroGeom || len(res.SkippedParentRefs) != 1 || res.SkippedParentRefs[0] != "#child" {
			t.Fatalf("skipped_parent_refs=%v, want [#child] matching the skip count", res.SkippedParentRefs)
		}
		if raw, _ := json.Marshal(res); !strings.Contains(string(raw), `"skipped_parent_refs":["#child"]`) {
			t.Errorf("response JSON should carry skipped_parent_refs=[#child], got %s", raw)
		}
		if len(res.Details) == 0 || !strings.Contains(res.Details[0], "(0 unresolved parent ref(s), 1 child node(s) with a zero-geometry parent).") {
			t.Fatalf("details should mention zero-geometry skip, got %v", res.Details)
		}
		if !strings.Contains(res.Details[0], "parent_checked_nodes=0") {
			t.Errorf("expected parent_overflow skip note in the summary line, got %v", res.Details)
		}
		if !strings.Contains(res.Details[0], "every parent has zero width/height") {
			t.Errorf("zero-geometry parent must not be reported as unresolved, got %v", res.Details)
		}
		if strings.Contains(res.Details[0], "no usable parent references were resolved") {
			t.Errorf("zero-geometry parent must not be reported as unresolved, got %v", res.Details)
		}
		wantSkip := "parent_overflow check skipped for 1 child whose parent has zero width/height: '#card'"
		foundSkip := false
		for _, d := range res.Details {
			if d == wantSkip {
				foundSkip = true
				break
			}
		}
		if !foundSkip {
			t.Errorf("expected details line %q, got %v", wantSkip, res.Details)
		}
	})

	t.Run("zero_height_parent_skip_detail_lists_selector", func(t *testing.T) {
		// Issue #696: h=0 の親と、親ボックスを超える子がいても parent_overflow は無言にせず
		// details に件数+代表セレクタを出し、status は従来どおり（viewport 内なら success）。
		web := `[{"selector":"#card","x":0,"y":0,"w":400,"h":0},{"selector":"#child-a","x":0,"y":0,"w":500,"h":50,"parent":"#card"},{"selector":"#child-b","x":10,"y":10,"w":450,"h":40,"parent":"#card"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.IssueCount != 0 {
			t.Fatalf("status/issues must stay non-failing for zero-geom parent skip, got %#v", res)
		}
		if res.ParentOverflowSkippedZeroGeom != 2 {
			t.Fatalf("parent_overflow_skipped_zero_geom=%d, want 2", res.ParentOverflowSkippedZeroGeom)
		}
		// Issue #1014: 子ごとに出現順で並び、件数と一致する。
		if !stringSlicesEqual(res.SkippedParentRefs, []string{"#child-a", "#child-b"}) {
			t.Fatalf("skipped_parent_refs=%v, want [#child-a #child-b]", res.SkippedParentRefs)
		}
		if res.ParentCheckedNodes != 0 {
			t.Errorf("parent_checked_nodes=%d, want 0", res.ParentCheckedNodes)
		}
		// 要約行の 3 番目は子の件数（親は #card の 1 個）であること。
		if !strings.Contains(res.Details[0], "(0 unresolved parent ref(s), 2 child node(s) with a zero-geometry parent).") {
			t.Fatalf("details summary should report 2 child nodes with a zero-geometry parent, got %v", res.Details)
		}
		wantSkip := "parent_overflow check skipped for 2 children whose parent has zero width/height: '#card'"
		foundSkip := false
		for _, d := range res.Details {
			if d == wantSkip {
				foundSkip = true
				break
			}
		}
		if !foundSkip {
			t.Errorf("expected details line %q, got %v", wantSkip, res.Details)
		}
	})

	// Issue #1014: 同一 selector の子が重なっても子ごとに 1 件残し、件数と一致させる。
	t.Run("skipped_parent_refs_per_child_including_duplicate_selector", func(t *testing.T) {
		web := `[{"selector":"#wrap","x":100,"y":100,"w":0,"h":0},{"selector":"#child","x":0,"y":0,"w":500,"h":50,"parent":"#wrap"},{"selector":"#child","x":0,"y":60,"w":400,"h":40,"parent":"#wrap"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.CheckedNodes != 2 || res.ParentOverflowSkippedZeroGeom != 2 {
			t.Fatalf("status/checked/skipped must stay success/2/2, got %#v", res)
		}
		if !stringSlicesEqual(res.SkippedParentRefs, []string{"#child", "#child"}) {
			t.Fatalf("skipped_parent_refs=%v, want [#child #child] (one per child)", res.SkippedParentRefs)
		}
	})

	t.Run("ignored_parent_with_zero_geometry_reports_skip", func(t *testing.T) {
		// 除外かつゼロ幾何の親: 親検査はスキップされ、ゼロ幾何スキップとして見える。
		web := `[{"selector":"#card","x":0,"y":0,"w":0,"h":0},{"selector":"#child","x":10,"y":10,"w":80,"h":40,"parent":"#card"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, []string{"#card"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.IgnoredCount != 1 {
			t.Fatalf("got %#v", res)
		}
		if res.ParentOverflowSkippedZeroGeom != 1 {
			t.Fatalf("parent_overflow_skipped_zero_geom=%d", res.ParentOverflowSkippedZeroGeom)
		}
		if len(res.UnresolvedParentRefs) != 0 {
			t.Fatalf("unexpected unresolved_parent_refs=%v", res.UnresolvedParentRefs)
		}
		if !stringSlicesEqual(res.SkippedParentRefs, []string{"#child"}) {
			t.Fatalf("skipped_parent_refs=%v, want [#child]", res.SkippedParentRefs)
		}
	})

	t.Run("ignore_nodes_excludes_overflow", func(t *testing.T) {
		web := `[{"selector":"#page","x":0,"y":0,"w":100,"h":50},{"selector":"#wide","x":0,"y":0,"w":900,"h":50}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, []string{"#wide"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.IgnoredCount != 1 {
			t.Fatalf("got %#v", res)
		}
		if len(res.IgnoredNodes) != 1 || res.IgnoredNodes[0] != "web:#wide" {
			t.Fatalf("IgnoredNodes=%v", res.IgnoredNodes)
		}
	})

	t.Run("ignored_parent_still_resolves_for_child_overflow", func(t *testing.T) {
		// 親を ignore しても、子の parent_overflow には親座標を使う（報告対象外≠親解決不能）。
		web := `[{"selector":"#card","x":0,"y":0,"w":400,"h":200},{"selector":"#child","x":0,"y":0,"w":500,"h":50,"parent":"#card"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, []string{"#card"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "mismatch" || res.IgnoredCount != 1 {
			t.Fatalf("got %#v", res)
		}
		if res.ParentCheckedNodes != 1 {
			t.Errorf("parent_checked_nodes=%d, want 1 (ignored parent still resolves)", res.ParentCheckedNodes)
		}
		found := false
		for _, issue := range res.Issues {
			if issue.Type == "parent_overflow" && issue.Selector == "#child" {
				found = true
			}
		}
		if !found {
			t.Fatalf("ignored parent must still resolve for child parent_overflow: %#v", res.Issues)
		}
		if len(res.UnresolvedParentRefs) != 0 || res.ParentOverflowSkippedZeroGeom != 0 {
			t.Fatalf("valid ignored parent must not count as skip: unresolved=%v zero=%d",
				res.UnresolvedParentRefs, res.ParentOverflowSkippedZeroGeom)
		}
	})

	t.Run("unresolved_parent_reported_status_unchanged", func(t *testing.T) {
		web := `[{"selector":"#child","x":0,"y":0,"w":100,"h":100,"parent":"#missing"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" {
			t.Fatalf("unresolved parent must not change status, got %#v", res)
		}
		if res.IssueCount != 0 {
			t.Fatalf("expected no layout issues, got %#v", res)
		}
		if res.ParentCheckedNodes != 0 {
			t.Errorf("parent_checked_nodes=%d, want 0", res.ParentCheckedNodes)
		}
		if len(res.UnresolvedParentRefs) != 1 || res.UnresolvedParentRefs[0] != "Web: '#missing'" {
			t.Fatalf("expected unresolved_parent_refs=[Web: '#missing'], got %v", res.UnresolvedParentRefs)
		}
	})

	t.Run("ignore_nodes_wildcard_and_unmatched", func(t *testing.T) {
		web := `[{"selector":".ad-banner","x":0,"y":0,"w":900,"h":50},{"selector":"#ok","x":0,"y":0,"w":100,"h":50}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, []string{".ad-*", "#missing"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" {
			t.Fatalf("got %#v", res)
		}
		if len(res.UnmatchedIgnores) != 1 || res.UnmatchedIgnores[0] != "#missing" {
			t.Fatalf("unmatched=%v", res.UnmatchedIgnores)
		}
	})

	// 同じ未一致エントリを重複して書いても unmatched_ignores は1件だけ返す (Issue #1745)。
	t.Run("ignore_nodes_duplicate_unmatched", func(t *testing.T) {
		web := `[{"selector":".a","x":0,"y":0,"w":10,"h":10}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, []string{".zz", ".zz"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.UnmatchedIgnores) != 1 || res.UnmatchedIgnores[0] != ".zz" {
			t.Fatalf("unmatched=%v, want [.zz]", res.UnmatchedIgnores)
		}
	})

	// '.*' / '#*' は clean 側が空になるため raw 側だけで判定し、全ノード除外にしない。
	// '*' 単独は全ノード除外のまま (Issue #1110)。
	t.Run("ignore_nodes_symbol_star_not_all", func(t *testing.T) {
		web := `[{"selector":"#a","x":0,"y":0,"w":100,"h":100},{"selector":".card","x":0,"y":0,"w":50,"h":50}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, []string{".*"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status == "skipped" || res.IgnoredCount != 1 || len(res.UnmatchedIgnores) != 0 {
			t.Fatalf("got %#v", res)
		}
		if want := []string{"web:.card"}; !stringSlicesEqual(res.IgnoredNodes, want) {
			t.Fatalf("IgnoredNodes=%v want %v", res.IgnoredNodes, want)
		}

		web2 := `[{"selector":"#a","x":0,"y":0,"w":100,"h":100},{"selector":"div.card","x":0,"y":0,"w":50,"h":50}]`
		hash, err := CheckLayoutIntegrity(web2, 768, 1024, []string{"#*"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if hash.Status == "skipped" {
			t.Fatalf("got %#v", hash)
		}
		if want := []string{"web:#a"}; !stringSlicesEqual(hash.IgnoredNodes, want) {
			t.Fatalf("IgnoredNodes=%v want %v", hash.IgnoredNodes, want)
		}

		noHash := `[{"selector":"div.card","x":0,"y":0,"w":100,"h":100},{"selector":".card","x":0,"y":0,"w":50,"h":50}]`
		unmatched, err := CheckLayoutIntegrity(noHash, 768, 1024, []string{"#*"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if unmatched.IgnoredCount != 0 || len(unmatched.UnmatchedIgnores) != 1 || unmatched.UnmatchedIgnores[0] != "#*" {
			t.Fatalf("got %#v", unmatched)
		}

		all, err := CheckLayoutIntegrity(web, 768, 1024, []string{"*"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if all.Status != "skipped" || all.IgnoredCount != 2 {
			t.Fatalf("got %#v", all)
		}
	})

	// '#card' は '.card' を除外しないため、はみ出す '.card' が検出される (Issue #1127)。
	t.Run("ignore_nodes_symbol_exact", func(t *testing.T) {
		web := `[{"selector":"#card","x":0,"y":0,"w":100,"h":100},{"selector":".card","x":200,"y":0,"w":600,"h":100}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, []string{"#card"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.IgnoredCount != 1 || res.Status != "mismatch" {
			t.Fatalf("got %#v", res)
		}

		bare, err := CheckLayoutIntegrity(web, 768, 1024, []string{"card"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if bare.IgnoredCount != 2 {
			t.Fatalf("got %#v", bare)
		}
	})

	// 末尾 '*' は先頭記号を落としても照合するため、'.ad-*' は '#ad-…' も除外し unmatched にも出ない (Issue #1393)。
	t.Run("ignore_nodes_prefix_ignores_marker", func(t *testing.T) {
		web := `[{"selector":"#ad-top","x":0,"y":0,"w":10,"h":10},{"selector":".ad-top","x":0,"y":0,"w":10,"h":10},{"selector":"ad-top","x":0,"y":0,"w":10,"h":10},{"selector":".content","x":0,"y":0,"w":10,"h":10}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, []string{".ad-*"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"web:#ad-top", "web:.ad-top", "web:ad-top"}; !stringSlicesEqual(res.IgnoredNodes, want) {
			t.Fatalf("IgnoredNodes=%v want %v", res.IgnoredNodes, want)
		}
		if res.IgnoredCount != 3 {
			t.Fatalf("IgnoredCount=%d want 3", res.IgnoredCount)
		}
		if len(res.UnmatchedIgnores) != 0 {
			t.Fatalf("UnmatchedIgnores=%v want empty", res.UnmatchedIgnores)
		}
	})

	t.Run("ignore_region_by_center", func(t *testing.T) {
		web := `[{"selector":"#page","x":0,"y":0,"w":100,"h":50},{"selector":"#wide","x":0,"y":0,"w":900,"h":50}]`
		// #wide center is (450, 25)
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, []Region{{X: 400, Y: 0, W: 100, H: 50}}, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.IgnoredCount != 1 {
			t.Fatalf("got %#v", res)
		}
		if len(res.IgnoredNodes) != 1 || res.IgnoredNodes[0] != "web:#wide" {
			t.Fatalf("IgnoredNodes=%v", res.IgnoredNodes)
		}
	})

	// IgnoredNodes は ignore_nodes / ignore_region で除外した web:<selector> の一覧。
	// 件数は IgnoredCount と一致し、プレフィックス除外の過剰一致検証に使う (Issue #488)。
	t.Run("ignored_nodes_prefix_and_skipped", func(t *testing.T) {
		web := `[
			{"selector":"body","x":0,"y":0,"w":768,"h":100},
			{"selector":"body > .ad","x":0,"y":100,"w":900,"h":50},
			{"selector":"#ok","x":0,"y":200,"w":100,"h":50}
		]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, []string{"body*"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.IgnoredCount != 2 {
			t.Fatalf("got %#v", res)
		}
		want := []string{"web:body", "web:body > .ad"}
		if !stringSlicesEqual(res.IgnoredNodes, want) {
			t.Fatalf("IgnoredNodes=%v want %v", res.IgnoredNodes, want)
		}

		allIgnored, err := CheckLayoutIntegrity(web, 768, 1024, []string{"body*", "#ok"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if allIgnored.Status != "skipped" || allIgnored.IgnoredCount != 3 {
			t.Fatalf("got %#v", allIgnored)
		}
		wantAll := []string{"web:body", "web:body > .ad", "web:#ok"}
		if !stringSlicesEqual(allIgnored.IgnoredNodes, wantAll) {
			t.Fatalf("IgnoredNodes=%v want %v", allIgnored.IgnoredNodes, wantAll)
		}

		none, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if none.IgnoredCount != 0 || len(none.IgnoredNodes) != 0 {
			t.Fatalf("expected empty IgnoredNodes, got %#v", none)
		}
	})

	t.Run("empty_array_mismatch", func(t *testing.T) {
		res, err := CheckLayoutIntegrity("[]", 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "mismatch" || res.CheckedNodes != 0 {
			t.Fatalf("got %#v", res)
		}
	})

	t.Run("all_ignored_skipped", func(t *testing.T) {
		web := `[{"selector":"#wide","x":0,"y":0,"w":900,"h":50}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, []string{"#wide"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "skipped" {
			t.Fatalf("got %#v", res)
		}
		if len(res.Details) != 1 || !strings.Contains(res.Details[0], "1 node ignored in total") {
			t.Fatalf("singular ignore phrasing expected, got %v", res.Details)
		}
		if strings.Contains(res.Details[0], "1 nodes ignored in total") {
			t.Errorf("must not use plural for 1 ignored node: %q", res.Details[0])
		}
	})

	t.Run("invalid_json", func(t *testing.T) {
		_, err := CheckLayoutIntegrity("{", 768, 1024, nil, nil, false)
		if err == nil || !strings.Contains(err.Error(), "failed to parse Web layout JSON") {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("viewport_zero_error", func(t *testing.T) {
		web := `[{"selector":"#a","x":0,"y":0,"w":10,"h":10}]`
		cases := [][2]float64{{0, 1024}, {768, 0}, {-1, 1024}, {768, -1}}
		for _, c := range cases {
			_, err := CheckLayoutIntegrity(web, c[0], c[1], nil, nil, false)
			if err == nil || !strings.Contains(err.Error(), "viewport_width and viewport_height must be greater than 0") {
				t.Errorf("w=%v h=%v err=%v", c[0], c[1], err)
			}
		}
	})

	t.Run("subpixel_slop", func(t *testing.T) {
		half := `[{"selector":"#a","x":0,"y":0,"w":768.5,"h":10}]`
		res, err := CheckLayoutIntegrity(half, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" {
			t.Fatalf("0.5px should not flag: %#v", res)
		}

		exact := `[{"selector":"#a","x":0,"y":0,"w":769,"h":10}]`
		res, err = CheckLayoutIntegrity(exact, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" {
			t.Fatalf("exactly 1.0px slop should not flag: %#v", res)
		}

		over := `[{"selector":"#a","x":0,"y":0,"w":769.5,"h":10}]`
		res, err = CheckLayoutIntegrity(over, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "mismatch" {
			t.Fatalf("1.5px should flag: %#v", res)
		}
	})

	t.Run("parent_subpixel_slop", func(t *testing.T) {
		half := `[{"selector":"#p","x":0,"y":0,"w":100,"h":50},{"selector":"#c","x":0,"y":0,"w":100.5,"h":10,"parent":"#p"}]`
		res, err := CheckLayoutIntegrity(half, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" {
			t.Fatalf("0.5px parent overflow should not flag: %#v", res)
		}
		over := `[{"selector":"#p","x":0,"y":0,"w":100,"h":50},{"selector":"#c","x":0,"y":0,"w":101.5,"h":10,"parent":"#p"}]`
		res, err = CheckLayoutIntegrity(over, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "mismatch" {
			t.Fatalf("1.5px parent overflow should flag: %#v", res)
		}
	})

	t.Run("zero_size_skipped_not_issue", func(t *testing.T) {
		// Issue #555: 0x0 と正常が混在しても success / checked_nodes=1 のまま、
		// 除外件数と details 注記で未検査分が分かる。
		web := `[{"selector":"#hidden","x":0,"y":0,"w":0,"h":0},{"selector":"#ok","x":0,"y":0,"w":100,"h":50}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.CheckedNodes != 1 || res.IssueCount != 0 {
			t.Fatalf("got %#v", res)
		}
		if res.SkippedZeroGeometry != 1 {
			t.Fatalf("skipped_zero_geometry=%d, want 1", res.SkippedZeroGeometry)
		}
		// Issue #1020: checked_nodes=1 でも解析総数 2 が分かり、全件検査と誤認しない。
		if res.ParsedNodes != 2 {
			t.Fatalf("parsed_nodes=%d, want 2", res.ParsedNodes)
		}
		// Issue #954: 新フィールドも同じ件数で、要約行の直後に未検査件数の行が来る。
		if res.SkippedZeroGeometryNodes != 1 {
			t.Fatalf("skipped_zero_geometry_nodes=%d, want 1", res.SkippedZeroGeometryNodes)
		}
		if raw, _ := json.Marshal(res); !strings.Contains(string(raw), `"skipped_zero_geometry_nodes":1`) {
			t.Errorf("response JSON should carry skipped_zero_geometry_nodes=1, got %s", raw)
		}
		// Issue #960: 1 件除外のとき旧フィールドも 1 を載せる。
		if raw, _ := json.Marshal(res); !strings.Contains(string(raw), `"skipped_zero_geometry":1`) {
			t.Errorf("response JSON should carry skipped_zero_geometry=1, got %s", raw)
		}
		wantLine := "1 nodes were not checked because their width/height is 0 (hidden elements or mis-keyed geometry)"
		if len(res.Details) < 2 || res.Details[1] != wantLine {
			t.Errorf("details[1] should be %q right after the summary, got %v", wantLine, res.Details)
		}
		found := false
		for _, d := range res.Details {
			if strings.Contains(d, "1 Web nodes were skipped because w/h is <= 0") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("details should note skipped zero-geometry nodes, got %v", res.Details)
		}
	})

	t.Run("parsed_nodes_counts_nodes_before_ignore", func(t *testing.T) {
		// Issue #1020: parsed_nodes は ignore 前の総数。除外ノードも含めるため、
		// checked_nodes + ignored_count + skipped_zero_geometry_nodes と一致する。
		web := `[{"selector":"#ok","x":0,"y":0,"w":100,"h":100},{"selector":"#collapsed","x":5000,"y":0,"w":0,"h":40},{"selector":"#ok2","x":0,"y":200,"w":50,"h":50},{"selector":"#ignored","x":0,"y":300,"w":50,"h":50}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, []string{"#ignored"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.CheckedNodes != 2 || res.IgnoredCount != 1 || res.SkippedZeroGeometryNodes != 1 {
			t.Fatalf("got %#v", res)
		}
		if res.ParsedNodes != 4 {
			t.Errorf("parsed_nodes=%d, want 4 (before ignore)", res.ParsedNodes)
		}
	})

	t.Run("negative_geometry_is_input_error", func(t *testing.T) {
		// 一部ノードだけ負の w/h でも、無言の除外ではなく入力エラーにする。
		web := `[{"selector":"#page","x":0,"y":0,"w":768,"h":200},{"selector":"#badge","x":0,"y":0,"w":-120,"h":24}]`
		_, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err == nil {
			t.Fatal("expected input error for negative width/height")
		}
		msg := err.Error()
		for _, want := range []string{"Web node", "#badge", "negative", "-120"} {
			if !strings.Contains(msg, want) {
				t.Errorf("error %q should contain %q", msg, want)
			}
		}
	})

	t.Run("non_finite_geometry_is_input_error", func(t *testing.T) {
		// Issue #1713: x+w が +Inf にオーバーフローする座標は、応答の
		// overflow_px がマーシャル不能になる前に修復可能な入力エラーとして拒否する。
		web := `[{"selector":"#a","x":1e308,"y":0,"w":1e308,"h":10}]`
		_, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err == nil {
			t.Fatal("expected input error for non-finite geometry")
		}
		msg := err.Error()
		for _, want := range []string{"Web node", "#a", "non-finite", "1e+308"} {
			if !strings.Contains(msg, want) {
				t.Errorf("error %q should contain %q", msg, want)
			}
		}
	})

	t.Run("all_zero_geometry_mismatch_message", func(t *testing.T) {
		// 必須キーは揃っているが幾何が全て 0（collapsed のみ）のときは、
		// 「データが空」とは区別したメッセージで幾何欠落を通知する。
		// キー名ミス（width/height 等）は parseWebLayoutNodes で入力エラーになる。
		web := `[{"selector":"#a","x":0,"y":0,"w":0,"h":0}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "mismatch" || res.CheckedNodes != 0 {
			t.Fatalf("got %#v", res)
		}
		if len(res.Details) != 1 || !strings.Contains(res.Details[0], "no Web nodes have non-zero geometry") {
			t.Fatalf("details=%v", res.Details)
		}
		if !strings.Contains(res.Details[0], `check the layout JSON keys are {"selector","x","y","w","h","parent"}`) {
			t.Errorf("details should mention the expected JSON keys, got %q", res.Details[0])
		}
		if strings.Contains(res.Details[0], "Web layout node data is empty") {
			t.Errorf("zero geometry should not be reported as empty data: %q", res.Details[0])
		}
		// 全件ゼロでも過半数警告フィールドは載せるが、既存 details は 1 行のまま。
		if res.ZeroGeometryWarning != zeroGeometryWarningMsgIntegrity {
			t.Errorf("ZeroGeometryWarning=%q, want %q", res.ZeroGeometryWarning, zeroGeometryWarningMsgIntegrity)
		}
		// Issue #954: 全件ゼロでも件数は返るが、details は既存の 1 行のまま（追記行は付けない）。
		if res.SkippedZeroGeometryNodes != 1 {
			t.Errorf("skipped_zero_geometry_nodes=%d, want 1", res.SkippedZeroGeometryNodes)
		}
		if len(res.Details) != 1 {
			t.Errorf("all-zero details should stay one line, got %v", res.Details)
		}
	})

	t.Run("majority_zero_geometry_warns_status_unchanged", func(t *testing.T) {
		// Issue #498: 有効 1 + w=h=0 が 2 のとき、checked_nodes=1 / success のまま
		// zero_geometry_warning と details で除外差を説明する（layout_tree と同方針）。
		web := `[
			{"selector":"#page","x":0,"y":0,"w":768,"h":200},
			{"selector":"#hidden-a","x":0,"y":0,"w":0,"h":0},
			{"selector":"#hidden-b","x":0,"y":0,"w":0,"h":0}
		]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.IssueCount != 0 || res.CheckedNodes != 1 {
			t.Fatalf("status/issue_count/checked_nodes must stay success/0/1, got %#v", res)
		}
		if res.SkippedZeroGeometry != 2 {
			t.Fatalf("skipped_zero_geometry=%d, want 2", res.SkippedZeroGeometry)
		}
		// Issue #954: 過半数ゼロでも要約直後の件数行と新フィールドを返す。
		if res.SkippedZeroGeometryNodes != 2 {
			t.Fatalf("skipped_zero_geometry_nodes=%d, want 2", res.SkippedZeroGeometryNodes)
		}
		wantLine := "2 nodes were not checked because their width/height is 0 (hidden elements or mis-keyed geometry)"
		if len(res.Details) < 2 || res.Details[1] != wantLine {
			t.Errorf("details[1] should be %q right after the summary, got %v", wantLine, res.Details)
		}
		if res.ZeroGeometryWarning != zeroGeometryWarningMsgIntegrity {
			t.Errorf("ZeroGeometryWarning=%q, want %q", res.ZeroGeometryWarning, zeroGeometryWarningMsgIntegrity)
		}
		found := false
		for _, d := range res.Details {
			if strings.Contains(d, "2 of 3 Web nodes have zero width/height") &&
				strings.Contains(d, "checked_nodes=1") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("details should explain checked_nodes vs input gap, got %v", res.Details)
		}
	})

	t.Run("minority_zero_geometry_no_warning", func(t *testing.T) {
		web := `[
			{"selector":"#a","x":0,"y":0,"w":100,"h":100},
			{"selector":"#b","x":0,"y":0,"w":100,"h":50},
			{"selector":"#collapsed","x":0,"y":0,"w":0,"h":0}
		]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.CheckedNodes != 2 {
			t.Fatalf("got %#v", res)
		}
		if res.ZeroGeometryWarning != "" {
			t.Errorf("expected no ZeroGeometryWarning for minority zeros, got %q", res.ZeroGeometryWarning)
		}
		if res.SkippedZeroGeometry != 1 {
			t.Fatalf("skipped_zero_geometry=%d, want 1", res.SkippedZeroGeometry)
		}
		found := false
		for _, d := range res.Details {
			if strings.Contains(d, "1 Web nodes were skipped because w/h is <= 0") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("details should note skipped zero-geometry nodes, got %v", res.Details)
		}
	})

	t.Run("partial_ignore_remaining_zero_geometry_is_mismatch", func(t *testing.T) {
		// ignore で一部だけ除外し、残りがすべて幾何 0 のとき「全件除外」の
		// skipped と誤報せず、ゼロ幾何の mismatch にする（Issue #475 / #671）。
		// 件数は ignore 適用前の入力件数（totalNodes）を出す。
		web := `[{"selector":"#wide","x":0,"y":0,"w":900,"h":50},{"selector":"#a","x":0,"y":0,"w":0,"h":0}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, []string{"#wide"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "mismatch" {
			t.Fatalf("expected mismatch for remaining zero-geometry node, got %#v", res)
		}
		if res.IgnoredCount != 1 || res.CheckedNodes != 0 {
			t.Fatalf("ignored_count=1 checked_nodes=0 expected, got %#v", res)
		}
		if len(res.Details) != 1 || !strings.Contains(res.Details[0], "no Web nodes have non-zero geometry") {
			t.Fatalf("details should report zero geometry, got %v", res.Details)
		}
		if !strings.Contains(res.Details[0], "2 nodes parsed") {
			t.Errorf("geometry message must use pre-ignore totalNodes, got %q", res.Details[0])
		}
		if strings.Contains(res.Details[0], "All Web nodes were excluded") {
			t.Errorf("must not report all-excluded when a zero-geometry node remains: %q", res.Details[0])
		}
		if !strings.Contains(res.Details[0], "1 node was ignored by ignore_nodes / ignore_region") {
			t.Errorf("details should note concurrent ignore count, got %q", res.Details[0])
		}
	})

	t.Run("summary_viewport_preset_note", func(t *testing.T) {
		web := `[{"selector":"#page","x":0,"y":0,"w":768,"h":200}]`

		port, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(port.Details) == 0 || !strings.Contains(port.Details[0], "viewport 768x1024 CSS px (iPad portrait 768x1024") {
			t.Fatalf("portrait summary=%v", port.Details)
		}

		land, err := CheckLayoutIntegrity(web, 1024, 768, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(land.Details[0], "viewport 1024x768 CSS px (iPad landscape 1024x768") {
			t.Fatalf("landscape summary=%v", land.Details)
		}

		// 明示 viewport_width / viewport_height でプリセットと異なるサイズを指定した
		// 場合は、実サイズと食い違う iPad プリセットの注記を出さない。
		custom, err := CheckLayoutIntegrity(web, 1024, 600, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(custom.Details[0], "viewport 1024x600 CSS px") {
			t.Fatalf("custom summary=%q", custom.Details[0])
		}
		if strings.Contains(custom.Details[0], "iPad") {
			t.Errorf("custom viewport summary should not mention iPad presets: %q", custom.Details[0])
		}
	})

	t.Run("unmatched_ignore_regions", func(t *testing.T) {
		web := `[{"selector":"#ad","x":0,"y":0,"w":900,"h":50},{"selector":"#ok","x":0,"y":0,"w":100,"h":50}]`
		// #ad center (450, 25) は 1 つ目の領域に含まれ、2 つ目（座標ミス相当）は
		// どのノード中心にも当たらないため UnmatchedIgnoreRegions に報告される。
		regions := []Region{{X: 400, Y: 0, W: 100, H: 50}, {X: 900, Y: 900, W: 10, H: 10}}
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, regions, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.IgnoredCount != 1 || res.Status != "success" {
			t.Fatalf("got %#v", res)
		}
		if len(res.UnmatchedIgnoreRegions) != 1 || res.UnmatchedIgnoreRegions[0] != "900,900,10,10" {
			t.Fatalf("unmatched_ignore_regions=%v", res.UnmatchedIgnoreRegions)
		}

		// 全領域がノード中心に当たる場合は何も報告しない。
		hit := []Region{{X: 0, Y: 0, W: 100, H: 50}}
		res2, err := CheckLayoutIntegrity(web, 768, 1024, nil, hit, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(res2.UnmatchedIgnoreRegions) != 0 {
			t.Fatalf("expected no unmatched_ignore_regions, got %v", res2.UnmatchedIgnoreRegions)
		}
	})

	t.Run("both_issue_types", func(t *testing.T) {
		web := `[{"selector":"#card","x":0,"y":0,"w":400,"h":50},{"selector":"#child","x":0,"y":0,"w":900,"h":50,"parent":"#card"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		types := map[string]bool{}
		for _, issue := range res.Issues {
			if issue.Selector == "#child" {
				types[issue.Type] = true
			}
		}
		if !types["viewport_overflow_x"] || !types["parent_overflow"] {
			t.Fatalf("expected both types, got %#v", res.Issues)
		}
	})
}

// TestLayoutIntegrity_DuplicateWebSelectors verifies that repeated Web
// selectors are listed in DuplicateWebSelectors without changing status /
// issue_count or first-wins parent resolution.
func TestLayoutIntegrity_DuplicateWebSelectors(t *testing.T) {
	t.Run("duplicate_selector_reported_status_unchanged", func(t *testing.T) {
		// カード一覧の典型形: 同じ .card が繰り返され、その子の parent は
		// 先勝ちで最初の .card に解決される。合否は従来と変えない。
		dupWeb := `[
			{"selector":".card","x":0,"y":0,"w":300,"h":100},
			{"selector":".card","x":0,"y":200,"w":300,"h":100}
		]`
		uniqueWeb := `[
			{"selector":".card","x":0,"y":0,"w":300,"h":100},
			{"selector":".card-2","x":0,"y":200,"w":300,"h":100}
		]`

		dup, err := CheckLayoutIntegrity(dupWeb, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		unique, err := CheckLayoutIntegrity(uniqueWeb, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(dup.DuplicateWebSelectors) != 1 || dup.DuplicateWebSelectors[0] != ".card" {
			t.Errorf("Expected duplicate_web_selectors=[.card], got %v", dup.DuplicateWebSelectors)
		}
		if len(unique.DuplicateWebSelectors) != 0 {
			t.Errorf("Expected no duplicate_web_selectors for unique selectors, got %v", unique.DuplicateWebSelectors)
		}
		// Issue #1041: duplicate_selectors は duplicate_web_selectors と同じ内容。
		if len(dup.DuplicateSelectors) != 1 || dup.DuplicateSelectors[0] != ".card" {
			t.Errorf("Expected duplicate_selectors=[.card], got %v", dup.DuplicateSelectors)
		}
		if len(unique.DuplicateSelectors) != 0 {
			t.Errorf("Expected no duplicate_selectors for unique selectors, got %v", unique.DuplicateSelectors)
		}
		// Issue #1424: duplicate_node_identifiers は layout_tree と同じ Web: '…' 形式。
		if len(dup.DuplicateIdentifiers) != 1 || dup.DuplicateIdentifiers[0] != "Web: '.card'" {
			t.Errorf("Expected duplicate_node_identifiers=[Web: '.card'], got %v", dup.DuplicateIdentifiers)
		}
		if len(unique.DuplicateIdentifiers) != 0 {
			t.Errorf("Expected no duplicate_node_identifiers for unique selectors, got %v", unique.DuplicateIdentifiers)
		}
		if dup.Status != unique.Status || dup.IssueCount != unique.IssueCount {
			t.Errorf("Expected status / issue_count unchanged (dup=%s/%d unique=%s/%d)",
				dup.Status, dup.IssueCount, unique.Status, unique.IssueCount)
		}
		// Issue #1079: 要約行に重複件数と先勝ち解決を注記し、重複が無ければ付けない。
		const note = "1 selector(s) appear more than once; parent resolution uses the first occurrence."
		if len(dup.Details) == 0 || !strings.HasSuffix(dup.Details[0], " "+note) {
			t.Errorf("Expected summary to end with %q, got %v", note, dup.Details)
		}
		if len(unique.Details) == 0 || strings.Contains(unique.Details[0], "appear more than once") {
			t.Errorf("Expected no duplicate note for unique selectors, got %v", unique.Details)
		}
	})

	t.Run("duplicate_parent_skips_parent_overflow", func(t *testing.T) {
		// 実際の親は 2 件目 (x=400) だが、先勝ち索引だと 1 件目 (w=300) で判定して誤検出していた。
		web := `[
			{"selector":".card","x":0,"y":0,"w":300,"h":200},
			{"selector":".card","x":400,"y":0,"w":300,"h":200},
			{"selector":".card .title","x":410,"y":10,"w":100,"h":30,"parent":".card"}
		]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.IssueCount != 0 {
			t.Fatalf("expected success without parent_overflow, got %s/%d %v", res.Status, res.IssueCount, res.Issues)
		}
		if res.ParentOverflowSkippedAmbiguousParent != 1 || res.ParentCheckedNodes != 0 {
			t.Errorf("skipped_ambiguous=%d parent_checked=%d, want 1/0", res.ParentOverflowSkippedAmbiguousParent, res.ParentCheckedNodes)
		}
		const note = "Skipped parent_overflow for 1 child node(s) whose parent selector appears more than once (ambiguous parent)."
		if len(res.Details) == 0 || !strings.Contains(res.Details[0], note) {
			t.Errorf("Expected summary to contain %q, got %v", note, res.Details)
		}
	})

	t.Run("duplicate_non_parent_selector_keeps_parent_overflow", func(t *testing.T) {
		// 重複しているのが親でなければ従来どおり検査する。
		web := `[
			{"selector":".row","x":0,"y":0,"w":100,"h":50},
			{"selector":".row","x":0,"y":60,"w":100,"h":50},
			{"selector":"#parent","x":0,"y":200,"w":100,"h":100},
			{"selector":"#child","x":50,"y":210,"w":100,"h":30,"parent":"#parent"}
		]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.ParentOverflowSkippedAmbiguousParent != 0 || res.ParentCheckedNodes != 1 || res.IssueCount != 1 {
			t.Errorf("skipped_ambiguous=%d parent_checked=%d issues=%d, want 0/1/1", res.ParentOverflowSkippedAmbiguousParent, res.ParentCheckedNodes, res.IssueCount)
		}
	})

	t.Run("duplicate_in_ignored_nodes_still_reported", func(t *testing.T) {
		// 親参照インデックスと同じく ignore 前の元リストで数える。
		web := `[
			{"selector":".ad","x":0,"y":0,"w":100,"h":50},
			{"selector":".ad","x":100,"y":0,"w":100,"h":50},
			{"selector":"#ok","x":0,"y":100,"w":100,"h":50}
		]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, []string{".ad"}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.IgnoredCount != 2 {
			t.Fatalf("got %#v", res)
		}
		if len(res.DuplicateWebSelectors) != 1 || res.DuplicateWebSelectors[0] != ".ad" {
			t.Errorf("Expected duplicate_web_selectors=[.ad] after ignore, got %v", res.DuplicateWebSelectors)
		}
		if len(res.DuplicateIdentifiers) != 1 || res.DuplicateIdentifiers[0] != "Web: '.ad'" {
			t.Errorf("Expected duplicate_node_identifiers=[Web: '.ad'] after ignore, got %v", res.DuplicateIdentifiers)
		}
	})
}

// TestLayoutIntegrity_UTF8BOMStripped verifies that a leading UTF-8 BOM (U+FEFF)
// on the Web layout JSON is stripped before Unmarshal, matching layout_tree.
func TestLayoutIntegrity_UTF8BOMStripped(t *testing.T) {
	webJSON := `[{"selector":"#page","x":0,"y":0,"w":768,"h":200}]`

	t.Run("without_bom", func(t *testing.T) {
		result, err := CheckLayoutIntegrity(webJSON, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatalf("CheckLayoutIntegrity failed: %v", err)
		}
		if result.Status != "success" || result.IssueCount != 0 {
			t.Errorf("Expected success with 0 issues, got status=%s issues=%d", result.Status, result.IssueCount)
		}
	})

	t.Run("with_bom", func(t *testing.T) {
		result, err := CheckLayoutIntegrity("\uFEFF"+webJSON, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatalf("CheckLayoutIntegrity failed with BOM-prefixed JSON: %v", err)
		}
		if result.Status != "success" || result.IssueCount != 0 {
			t.Errorf("Expected success with 0 issues, got status=%s issues=%d", result.Status, result.IssueCount)
		}
	})
}

// TestLayoutIntegrity_ShapeMismatchGuidesArrayFormat verifies that layout_integrity
// reports a wrong JSON shape with an array/object hint instead of a Go type name
// such as []comparator.WebNode (Issue #835).
func TestLayoutIntegrity_ShapeMismatchGuidesArrayFormat(t *testing.T) {
	cases := []struct {
		name       string
		webJSON    string
		wantSubstr []string
	}{
		{
			name:    "payload_not_array",
			webJSON: `123`,
			wantSubstr: []string{
				"web_layout must be a JSON array of node objects",
				"pass the nodes as an array, e.g. [{\"selector\"",
			},
		},
		{
			name:    "element_not_object",
			webJSON: `[{"selector":"#a","x":0,"y":0,"w":10,"h":10},true]`,
			wantSubstr: []string{
				"failed to parse Web layout JSON at element 1",
				"web_layout element at index 1 must be a JSON object",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CheckLayoutIntegrity(tc.webJSON, 768, 1024, nil, nil, false)
			if err == nil {
				t.Fatal("expected a shape error")
			}
			got := err.Error()
			for _, want := range tc.wantSubstr {
				if !strings.Contains(got, want) {
					t.Errorf("error %q should contain %q", got, want)
				}
			}
			for _, internal := range []string{"cannot unmarshal", "comparator.", "[]json.RawMessage", "[]comparator"} {
				if strings.Contains(got, internal) {
					t.Errorf("error %q should not expose %q", got, internal)
				}
			}
		})
	}
}

// TestLayoutIntegrity_RequiredKeys rejects missing or mistyped geometry keys
// instead of treating them as w/h=0 and silently skipping (false success).
func TestLayoutIntegrity_RequiredKeys(t *testing.T) {
	tests := []struct {
		name    string
		webJSON string
		wantSub string
	}{
		{
			name:    "width_height_keys_rejected",
			webJSON: `[{"selector":"body","x":0,"y":0,"w":768,"h":1024},{"selector":"#card","x":900,"y":10,"width":300,"height":100}]`,
			wantSub: "Web layout node at index 1 is missing required field 'w'",
		},
		{
			name:    "missing_h",
			webJSON: `[{"selector":"#card","x":0,"y":0,"w":100}]`,
			wantSub: "Web layout node at index 0 is missing required field 'h'",
		},
		{
			name:    "missing_selector_key",
			webJSON: `[{"x":0,"y":0,"w":100,"h":50}]`,
			wantSub: "Web layout node at index 0 is missing required field 'selector'",
		},
		{
			name:    "empty_selector",
			webJSON: `[{"selector":"","x":0,"y":0,"w":100,"h":50}]`,
			wantSub: "Web layout node at index 0 has empty required field 'selector'",
		},
		{
			name:    "null_element",
			webJSON: `[null,{"selector":"#ok","x":0,"y":0,"w":100,"h":50}]`,
			wantSub: "failed to parse Web layout JSON: element at index 0 is null",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CheckLayoutIntegrity(tc.webJSON, 768, 1024, nil, nil, false)
			if err == nil {
				t.Fatal("expected input error for invalid layout node fields")
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("error %q should contain %q", err.Error(), tc.wantSub)
			}
		})
	}

	t.Run("correct_keys_still_detect_overflow", func(t *testing.T) {
		web := `[{"selector":"body","x":0,"y":0,"w":768,"h":1024},{"selector":"#card","x":900,"y":10,"w":300,"h":100}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "mismatch" || res.CheckedNodes != 2 || res.IssueCount < 1 {
			t.Fatalf("expected mismatch with overflow, got %#v", res)
		}
	})
}

func TestLimitLayoutIntegrityIssues(t *testing.T) {
	issues := []LayoutIssue{
		{Type: "viewport_overflow_x", Selector: "#a", Edge: "right"},
		{Type: "viewport_overflow_x", Selector: "#b", Edge: "right"},
		{Type: "viewport_overflow_x", Selector: "#c", Edge: "right"},
		{Type: "parent_overflow", Selector: "#d", Edge: "left"},
	}

	t.Run("max_details_2_truncates", func(t *testing.T) {
		got, omitted := LimitLayoutIntegrityIssues(issues, 2)
		if len(got) != 2 {
			t.Fatalf("len=%d, want 2", len(got))
		}
		if omitted != 2 {
			t.Fatalf("omitted=%d, want 2", omitted)
		}
		if got[0].Selector != "#a" || got[1].Selector != "#b" {
			t.Errorf("expected first two kept, got %#v", got)
		}
	})

	t.Run("unspecified_or_zero_keeps_all", func(t *testing.T) {
		got, omitted := LimitLayoutIntegrityIssues(issues, 0)
		if len(got) != len(issues) {
			t.Fatalf("len=%d, want %d", len(got), len(issues))
		}
		if omitted != 0 {
			t.Fatalf("omitted=%d, want 0", omitted)
		}
		for i := range issues {
			if got[i].Selector != issues[i].Selector {
				t.Errorf("got[%d]=%q, want %q", i, got[i].Selector, issues[i].Selector)
			}
		}
	})

	t.Run("cap_at_or_above_len_keeps_all", func(t *testing.T) {
		got, omitted := LimitLayoutIntegrityIssues(issues, len(issues))
		if len(got) != len(issues) {
			t.Fatalf("len=%d, want %d", len(got), len(issues))
		}
		if omitted != 0 {
			t.Fatalf("omitted=%d, want 0", omitted)
		}
		got, omitted = LimitLayoutIntegrityIssues(issues, len(issues)+1)
		if len(got) != len(issues) {
			t.Fatalf("over-cap len=%d, want %d", len(got), len(issues))
		}
		if omitted != 0 {
			t.Fatalf("over-cap omitted=%d, want 0", omitted)
		}
	})

	t.Run("nil_or_empty_unchanged", func(t *testing.T) {
		got, omitted := LimitLayoutIntegrityIssues(nil, 2)
		if got != nil {
			t.Errorf("nil input: got %#v", got)
		}
		if omitted != 0 {
			t.Fatalf("nil omitted=%d, want 0", omitted)
		}
		empty := []LayoutIssue{}
		got, omitted = LimitLayoutIntegrityIssues(empty, 2)
		if len(got) != 0 {
			t.Errorf("empty input: got %#v", got)
		}
		if omitted != 0 {
			t.Fatalf("empty omitted=%d, want 0", omitted)
		}
	})
}

// TestLayoutIntegrity_ViewportOverflowBothSides は 1 ノードが左右同時にはみ出すとき両辺を報告することを固定する。
func TestLayoutIntegrity_ViewportOverflowBothSides(t *testing.T) {
	web := `[{"selector":".wide","x":-10,"y":0,"w":1000,"h":100}]`
	res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "mismatch" || res.IssueCount != 2 || len(res.Issues) != 2 {
		t.Fatalf("want 2 issues, got %#v", res)
	}
	if res.Issues[0].Edge != "left" || res.Issues[0].OverflowPx != 10 {
		t.Errorf("issue0: edge=%q overflow_px=%g, want left/10", res.Issues[0].Edge, res.Issues[0].OverflowPx)
	}
	if res.Issues[1].Edge != "right" || res.Issues[1].OverflowPx != 222 {
		t.Errorf("issue1: edge=%q overflow_px=%g, want right/222", res.Issues[1].Edge, res.Issues[1].OverflowPx)
	}
	for _, is := range res.Issues {
		if is.Type != "viewport_overflow_x" || is.Selector != ".wide" {
			t.Errorf("unexpected issue %#v", is)
		}
	}
}

// TestLayoutIntegrity_ParentOverflowBothSides は子が親の左右同時にはみ出すとき両辺を報告することを固定する。
func TestLayoutIntegrity_ParentOverflowBothSides(t *testing.T) {
	web := `[{"selector":".p","x":100,"y":0,"w":200,"h":100},{"selector":".c","x":50,"y":10,"w":400,"h":50,"parent":".p"}]`
	res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.IssueCount != 2 || len(res.Issues) != 2 {
		t.Fatalf("want 2 issues, got %#v", res)
	}
	if res.Issues[0].Edge != "left" || res.Issues[1].Edge != "right" {
		t.Errorf("edges: %q, %q, want left, right", res.Issues[0].Edge, res.Issues[1].Edge)
	}
	for _, is := range res.Issues {
		if is.Type != "parent_overflow" || is.Selector != ".c" {
			t.Errorf("unexpected issue %#v", is)
		}
	}
}

func TestCheckLayoutIntegrityOverlap(t *testing.T) {
	overlapping := `[{"selector":"#a","x":0,"y":0,"w":100,"h":100},{"selector":"#b","x":50,"y":50,"w":100,"h":100}]`

	t.Run("default_false_unchanged", func(t *testing.T) {
		res, err := CheckLayoutIntegrity(overlapping, 768, 1024, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "success" || res.IssueCount != 0 {
			t.Fatalf("got status=%s issues=%d", res.Status, res.IssueCount)
		}
	})

	t.Run("detects_overlap", func(t *testing.T) {
		res, err := CheckLayoutIntegrity(overlapping, 768, 1024, nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "mismatch" || res.IssueCount != 1 {
			t.Fatalf("got status=%s issues=%d", res.Status, res.IssueCount)
		}
		is := res.Issues[0]
		if is.Type != "sibling_overlap" || is.Selector != "#a" || is.OverflowPx != 50 {
			t.Errorf("unexpected issue: %+v", is)
		}
		if !strings.Contains(is.Detail, `"#b"`) || !strings.Contains(is.Detail, "w=50.00, h=50.00") {
			t.Errorf("detail=%q", is.Detail)
		}
	})

	t.Run("touching_and_slop_not_flagged", func(t *testing.T) {
		web := `[{"selector":"#a","x":0,"y":0,"w":100,"h":100},{"selector":"#b","x":100,"y":0,"w":100,"h":100},{"selector":"#c","x":0,"y":99.5,"w":100,"h":100}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if res.IssueCount != 0 {
			t.Fatalf("issues=%v", res.Issues)
		}
	})

	t.Run("ancestor_descendant_excluded", func(t *testing.T) {
		web := `[{"selector":"#root","x":0,"y":0,"w":300,"h":300},{"selector":"#mid","x":10,"y":10,"w":200,"h":200,"parent":"#root"},{"selector":"#leaf","x":20,"y":20,"w":50,"h":50,"parent":"#mid"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if res.IssueCount != 0 {
			t.Fatalf("issues=%v", res.Issues)
		}
	})

	t.Run("ignored_ancestor_still_links_chain", func(t *testing.T) {
		web := `[{"selector":"#root","x":0,"y":0,"w":300,"h":300},{"selector":"#mid","x":10,"y":10,"w":200,"h":200,"parent":"#root"},{"selector":"#leaf","x":20,"y":20,"w":50,"h":50,"parent":"#mid"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, []string{"#mid"}, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if res.IssueCount != 0 {
			t.Fatalf("issues=%v", res.Issues)
		}
	})

	t.Run("ignored_node_not_reported", func(t *testing.T) {
		res, err := CheckLayoutIntegrity(overlapping, 768, 1024, []string{"#b"}, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if res.IssueCount != 0 {
			t.Fatalf("issues=%v", res.Issues)
		}
	})

	t.Run("zero_geometry_skipped", func(t *testing.T) {
		web := `[{"selector":"#a","x":0,"y":0,"w":100,"h":100},{"selector":"#z","x":10,"y":10,"w":0,"h":50}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if res.IssueCount != 0 {
			t.Fatalf("issues=%v", res.Issues)
		}
	})

	t.Run("parent_cycle_terminates", func(t *testing.T) {
		web := `[{"selector":"#a","x":0,"y":0,"w":100,"h":100,"parent":"#b"},{"selector":"#b","x":50,"y":50,"w":100,"h":100,"parent":"#a"}]`
		res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, is := range res.Issues {
			if is.Type == "sibling_overlap" {
				t.Fatalf("mutual ancestors must not be reported as overlap: %+v", is)
			}
		}
	})
}

func TestCheckLayoutIntegritySummaryStatesSlop(t *testing.T) {
	web := `[{"selector":"#frame","x":0,"y":0,"w":768,"h":600},{"selector":"#a","x":566.5,"y":0,"w":202,"h":10,"parent":"#frame"}]`
	res, err := CheckLayoutIntegrity(web, 768, 1024, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "success" || res.IssueCount != 0 {
		t.Fatalf("0.5px overflow must stay success, got %#v", res)
	}
	want := "Found 0 layout issue(s). Edges within 1.0 CSS px of a boundary are treated as sub-pixel rounding and are not reported."
	if len(res.Details) == 0 || !strings.Contains(res.Details[0], want) {
		t.Errorf("details[0] missing slop note: %v", res.Details)
	}
	if len(res.Details) == 0 || !strings.HasPrefix(res.Details[0], "Checked 2 node(s) at viewport ") {
		t.Errorf("details[0] missing node count: %v", res.Details)
	}
}

// Issue #1304: ignore_region covering only nodes already excluded by
// ignore_nodes is not reported as unmatched; a region hitting nothing still is.
func TestCheckLayoutIntegrity_IgnoreRegionCoveringOnlyIgnoredNodes(t *testing.T) {
	web := `[{"selector":"#ad","x":0,"y":0,"w":50,"h":50},{"selector":"#ok","x":0,"y":500,"w":100,"h":50}]`
	regions := []Region{{X: 0, Y: 0, W: 100, H: 100}, {X: 10, Y: 800, W: 50, H: 50}}
	res, err := CheckLayoutIntegrity(web, 768, 1024, []string{"#ad"}, regions, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.IgnoredCount != 1 {
		t.Fatalf("IgnoredCount=%d, want 1", res.IgnoredCount)
	}
	if len(res.UnmatchedIgnoreRegions) != 1 || res.UnmatchedIgnoreRegions[0] != "10,800,50,50" {
		t.Fatalf("UnmatchedIgnoreRegions=%v", res.UnmatchedIgnoreRegions)
	}
}
