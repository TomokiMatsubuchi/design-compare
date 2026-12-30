package comparator

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// TestLayoutTree_MixedModeSymmetricCompare verifies that when one side of a
// comparison pair falls back to absolute coordinates (because the node has no
// parent or the parent has zero size) while the other side uses relative
// ratios (0–1), the comparison is symmetric: both sides are converted to
// absolute coordinate space before computing the diff. This prevents the
// asymmetry where absolute px values were directly subtracted from relative
// ratios, always producing a mismatch.
//
// Sub-tests:
//  1. figma_only_absolute_match       – Figma absolute, Web relative, same
//     absolute position → match (symmetric conversion).
//  2. figma_only_absolute_mismatch    – Same setup but different absolute
//     positions → mismatch (no false positive).
//  3. web_only_absolute_match         – Reverse: Web node absolute, Figma node
//     relative, same absolute position → match (symmetry from the other
//     direction). Both sides include a matching parent so the overall match
//     rate is 100%.
//  4. zero_size_parent_no_inflation   – Both sides have 0-size parents. The
//     child nodes are at different positions and must NOT match. Previously,
//     0-size parents caused (0,0,0,0) to be returned for both sides, resulting
//     in diff=0 and a false match (inflated match rate). Now, absolute
//     coordinates are used, so different child positions → mismatch. The 0×0
//     parents themselves correctly match (both at origin), but the children
//     must not be inflated.
func TestLayoutTree_MixedModeSymmetricCompare(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	// Sub-test 1: Figma absolute (no parent), Web relative (has parent),
	// same absolute coordinates → should match.
	t.Run("figma_only_absolute_match", func(t *testing.T) {
		figmaJSON := `[{"id":"1","name":"A","x":100,"y":100,"w":200,"h":200}]`
		webJSON := `[
			{"selector":"P","x":0,"y":0,"w":400,"h":400},
			{"selector":"A","x":100,"y":100,"w":200,"h":200,"parent":"P"}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.MatchedNodes != 1 {
			t.Errorf("Expected 1 matched node, got %d (matchRate=%.1f%%)", result.MatchedNodes, result.MatchRate)
		}
		if result.Status != "success" {
			t.Errorf("Expected status 'success', got '%s' (matchRate=%.1f%%)", result.Status, result.MatchRate)
		}
		if result.AbsoluteModePairs != 1 {
			t.Errorf("Expected absolute_mode_pairs=1 (Figma side has no parent), got %d", result.AbsoluteModePairs)
		}
	})

	// Sub-test 2: Figma absolute (no parent), Web relative (has parent),
	// different absolute coordinates → should NOT match (no false positive).
	t.Run("figma_only_absolute_mismatch", func(t *testing.T) {
		figmaJSON := `[{"id":"1","name":"A","x":100,"y":100,"w":200,"h":200}]`
		webJSON := `[
			{"selector":"P","x":0,"y":0,"w":400,"h":400},
			{"selector":"A","x":150,"y":150,"w":200,"h":200,"parent":"P"}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.MatchedNodes != 0 {
			t.Errorf("Expected 0 matched nodes (different absolute positions should not match), got %d", result.MatchedNodes)
		}
		if result.AbsoluteModePairs != 1 {
			t.Errorf("Expected absolute_mode_pairs=1 even when the abs pair mismatches, got %d", result.AbsoluteModePairs)
		}
	})

	// Sub-test 3: Reverse direction – Web node A has no parent (absolute mode),
	// Figma node A has a parent (relative mode), same absolute coordinates.
	// Both sides also include a parent P at the same position so the parent
	// also matches, giving an overall 100% match rate.
	t.Run("web_only_absolute_match", func(t *testing.T) {
		figmaJSON := `[
			{"id":"P","name":"P","x":0,"y":0,"w":400,"h":400},
			{"id":"1","name":"A","x":100,"y":100,"w":200,"h":200,"parent":"P"}
		]`
		webJSON := `[
			{"selector":"P","x":0,"y":0,"w":400,"h":400},
			{"selector":"A","x":100,"y":100,"w":200,"h":200}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.MatchedNodes != 2 {
			t.Errorf("Expected 2 matched nodes (both parent and child match symmetrically), got %d (matchRate=%.1f%%)", result.MatchedNodes, result.MatchRate)
		}
		if result.Status != "success" {
			t.Errorf("Expected status 'success', got '%s' (matchRate=%.1f%%)", result.Status, result.MatchRate)
		}
		if result.AbsoluteModePairs != 2 {
			t.Errorf("Expected absolute_mode_pairs=2 (root parents + Web child without parent), got %d", result.AbsoluteModePairs)
		}
	})

	// Sub-test 4: Both sides have 0-size parents but different child positions.
	// Previously, 0-size parents caused (0,0,0,0) to be returned for both
	// sides, resulting in diff=0 and a false match (inflated match rate).
	// Now, absolute coordinates are used, so children at different positions
	// do not match. The 0×0 parents themselves correctly match (both at
	// origin), but the children must not be inflated into a match.
	t.Run("zero_size_parent_no_inflation", func(t *testing.T) {
		figmaJSON := `[
			{"id":"P","name":"P","x":0,"y":0,"w":0,"h":0},
			{"id":"1","name":"A","x":100,"y":100,"w":50,"h":50,"parent":"P"}
		]`
		webJSON := `[
			{"selector":"P","x":0,"y":0,"w":0,"h":0},
			{"selector":"A","x":200,"y":200,"w":50,"h":50,"parent":"P"}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		// The parents (both at 0,0,0,0) match correctly, but the children at
		// different positions must NOT match. If the old (0,0,0,0) inflation
		// were still present, all 2 nodes would match → 100%. We verify the
		// child mismatch by checking that the match rate is below 100%.
		if result.MatchRate >= 100.0 {
			t.Errorf("Expected match rate < 100%% (child nodes at different positions should not be inflated to match), got %.1f%% (matched=%d/%d)", result.MatchRate, result.MatchedNodes, result.TotalNodes)
		}
		if result.AbsoluteModePairs != 2 {
			t.Errorf("Expected absolute_mode_pairs=2 (0-size parent + child fallback), got %d", result.AbsoluteModePairs)
		}
	})
}

// TestLayoutTree_AbsoluteModePairs verifies that pairs compared in absolute
// pixel space (no usable parent, unresolved parent, or zero-size parent) are
// counted in AbsoluteModePairs and noted in details. Relative-ratio pairs
// (usable parent on both sides) are not counted.
func TestLayoutTree_AbsoluteModePairs(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0
	wantNote := func(n int) string {
		return fmt.Sprintf("%d pair(s) were compared in absolute pixel space (no usable parent); tolerance applies to pixel units there; set absolute_tolerance_px to tune it", n)
	}

	t.Run("parentless_roots", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"root","x":0,"y":0,"w":1000,"h":1000},
			{"id":"2","name":"hero","x":10,"y":10,"w":100,"h":100}
		]`
		webJSON := `[
			{"selector":"#root","x":0,"y":0,"w":1010,"h":1000},
			{"selector":".hero","x":10,"y":10,"w":100,"h":100}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.AbsoluteModePairs != 2 {
			t.Errorf("Expected absolute_mode_pairs=2 for parentless nodes, got %d", result.AbsoluteModePairs)
		}
		if want := []string{"root", "hero"}; !stringSlicesEqual(result.AbsoluteModeNodes, want) {
			t.Errorf("Expected absolute_mode_nodes=%v, got %v", want, result.AbsoluteModeNodes)
		}
		if result.TotalNodes != 2 {
			t.Errorf("Expected 2 compared pairs, got total=%d", result.TotalNodes)
		}
		var found bool
		for _, d := range result.Details {
			if d == wantNote(2) {
				found = true
			}
		}
		if !found {
			t.Errorf("Expected absolute-mode detail line, got details: %v", result.Details)
		}
	})

	t.Run("relative_children_not_counted", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"root","x":0,"y":0,"w":1000,"h":1000},
			{"id":"2","name":"hero","x":10,"y":10,"w":100,"h":100,"parent":"1"}
		]`
		webJSON := `[
			{"selector":"#root","x":0,"y":0,"w":1000,"h":1000},
			{"selector":".hero","x":10,"y":10,"w":100,"h":100,"parent":"#root"}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.AbsoluteModePairs != 1 {
			t.Errorf("Expected absolute_mode_pairs=1 (root only), got %d", result.AbsoluteModePairs)
		}
		if want := []string{"root"}; !stringSlicesEqual(result.AbsoluteModeNodes, want) {
			t.Errorf("Expected absolute_mode_nodes=%v (hero is relative), got %v", want, result.AbsoluteModeNodes)
		}
		var found bool
		for _, d := range result.Details {
			if d == wantNote(1) {
				found = true
			}
		}
		if !found {
			t.Errorf("Expected absolute-mode detail for the root pair, got details: %v", result.Details)
		}
	})

	// Issue #1040: the absolute-mode note must come after mismatch details so
	// that truncating details with max_details keeps the failure reason.
	t.Run("note_after_mismatch_so_max_details_keeps_failure", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
			{"id":"2","name":"logo","x":10,"y":10,"w":100,"h":80},
			{"id":"3","name":"nav","x":600,"y":10,"w":380,"h":80}
		]`
		webJSON := `[
			{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
			{"selector":".logo","x":10,"y":10,"w":100,"h":80},
			{"selector":".nav","x":700,"y":10,"w":380,"h":80}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.AbsoluteModePairs != 3 {
			t.Errorf("Expected absolute_mode_pairs=3, got %d", result.AbsoluteModePairs)
		}
		if want := []string{"header", "logo", "nav"}; !stringSlicesEqual(result.AbsoluteModeNodes, want) {
			t.Errorf("Expected absolute_mode_nodes=%v (mismatched pair included), got %v", want, result.AbsoluteModeNodes)
		}
		if len(result.Details) != 5 {
			t.Fatalf("Expected summary + mismatch + note + 2 matched details, got %v", result.Details)
		}
		if !strings.Contains(result.Details[1], "Figma Node 'nav' did not match closest Web element") {
			t.Errorf("Expected mismatch detail at index 1, got %v", result.Details)
		}
		if result.Details[2] != wantNote(3) {
			t.Errorf("Expected absolute-mode note after the mismatch detail, got %v", result.Details)
		}

		limited, omitted := LimitLayoutTreeDetails(result.Details, 2)
		if omitted != 2 {
			t.Errorf("Expected 2 omitted details, got %d", omitted)
		}
		if len(limited) != 4 {
			t.Fatalf("Expected summary + 2 kept details + omit line, got %v", limited)
		}
		if limited[1] != result.Details[1] {
			t.Errorf("Expected max_details=2 to keep the mismatch detail, got %v", limited)
		}
		if want := "... and 2 more details omitted (max_details=2)"; limited[3] != want {
			t.Errorf("Expected omit line %q, got %v", want, limited)
		}
	})
}

// TestLayoutTree_MismatchMessages verifies the mismatch detail messages
// produced by the layout tree comparison:
//  1. no_candidates_left – when every Web node has already been used by a
//     previous Figma node (Web side has fewer elements), the detail must
//     explicitly state that no unused Web element is left to compare, instead
//     of printing a meaningless empty selector with a MaxFloat64 diff.
//  2. tolerance_exceeded  – when a Figma node is shifted beyond tolerance,
//     the detail must state that the geometric diff exceeds the tolerance,
//     without the old misleading "(type config mismatch or position shifted)"
//     wording (there is no "type config" in the data model).
func TestLayoutTree_MismatchMessages(t *testing.T) {
	t.Run("no_candidates_left", func(t *testing.T) {
		// Figma has 3 nodes but Web has only 2 (#container and .childA), so the
		// third Figma node (childB) has no unused Web node left to compare.
		figmaJSON := `[
			{"id":"1","name":"container","x":0,"y":0,"w":500,"h":500},
			{"id":"2","name":"childA","x":10,"y":10,"w":480,"h":480,"parent":"1"},
			{"id":"3","name":"childB","x":10,"y":10,"w":480,"h":480,"parent":"1"}
		]`
		webJSON := `[
			{"selector":"#container","x":0,"y":0,"w":500,"h":500},
			{"selector":".childA","x":10,"y":10,"w":480,"h":480,"parent":"#container"}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, 0.15, 0.15, 98.0, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.MatchedNodes != 2 {
			t.Errorf("Expected 2 matched nodes, got %d", result.MatchedNodes)
		}
		var found bool
		for _, d := range result.Details {
			if strings.Contains(d, "no unused Web element is left to compare") && strings.Contains(d, "childB") {
				found = true
			}
			if strings.Contains(d, "did not match closest Web element ''") {
				t.Errorf("Details must not contain an empty closest-element message, got: %s", d)
			}
		}
		if !found {
			t.Errorf("Expected a detail stating no unused Web element is left for 'childB', got details: %v", result.Details)
		}
		// 候補枯渇は幾何差分ではないので mismatched_nodes には載せない。
		if len(result.MismatchedNodes) != 0 {
			t.Errorf("Expected no mismatched_nodes when no unused Web element is left, got %#v", result.MismatchedNodes)
		}
		// 候補枯渇は mismatched_pairs に reason=no_unused_web_elements で載る。
		if len(result.MismatchedPairs) != 1 {
			t.Fatalf("Expected 1 mismatched_pairs entry, got %#v", result.MismatchedPairs)
		}
		mp := result.MismatchedPairs[0]
		if mp.FigmaID != "3" || mp.FigmaName != "childB" || mp.Reason != "no_unused_web_elements" || mp.WebSelector != "" || mp.GeometricDiff != 0 || mp.Tolerance != nil {
			t.Errorf("Expected figma_id=3 figma_name=childB reason=no_unused_web_elements empty selector/diff/nil tolerance, got %#v", mp)
		}
	})

	t.Run("tolerance_exceeded", func(t *testing.T) {
		// The Web node is shifted 50px from the Figma node, far beyond the
		// tolerance of 0.15, so the detail must state that the geometric diff
		// exceeds the tolerance.
		figmaJSON := `[{"id":"1","name":"hero","x":0,"y":0,"w":100,"h":100}]`
		webJSON := `[{"selector":".hero","x":50,"y":0,"w":100,"h":100}]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, 0.15, 0.15, 98.0, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.MatchedNodes != 0 {
			t.Errorf("Expected 0 matched nodes, got %d", result.MatchedNodes)
		}
		var found bool
		for _, d := range result.Details {
			if strings.Contains(d, "geometric diff 50.00 exceeds tolerance 0.15") && strings.Contains(d, ".hero") {
				found = true
			}
			if strings.Contains(d, "type config mismatch") {
				t.Errorf("Details must not contain the old misleading 'type config mismatch' wording, got: %s", d)
			}
		}
		if !found {
			t.Errorf("Expected a detail stating the geometric diff exceeds tolerance, got details: %v", result.Details)
		}
		bboxLine := "figma (px): x=0 y=0 w=100 h=100 / web (px): x=50 y=0 w=100 h=100"
		var foundBBox bool
		for _, d := range result.Details {
			if strings.Contains(d, bboxLine) {
				foundBBox = true
				break
			}
		}
		if !foundBBox {
			t.Errorf("Expected a detail containing absolute bboxes %q, got details: %v", bboxLine, result.Details)
		}
		if len(result.MismatchedNodes) != 1 {
			t.Fatalf("Expected 1 mismatched_nodes entry, got %#v", result.MismatchedNodes)
		}
		mn := result.MismatchedNodes[0]
		if mn.FigmaID != "1" || mn.FigmaName != "hero" || mn.WebSelector != ".hero" {
			t.Errorf("Expected figma_id=1 figma_name=hero web_selector=.hero, got figma_id=%q figma_name=%q web_selector=%q", mn.FigmaID, mn.FigmaName, mn.WebSelector)
		}
		if b, err := json.Marshal(mn); err != nil || !strings.Contains(string(b), `"figma_id":"1"`) {
			t.Errorf("Expected mismatched_nodes JSON to contain figma_id=1, got %s err=%v", b, err)
		}
		// details は %.2f で同じ値を出す。Figma(0,0,100,100) vs Web(50,0,100,100) → dx=-50。
		// 親なしなので絶対座標空間（space=absolute、dx/dw は px）。
		wantDX, wantDY, wantDW, wantDH, wantDiff := -50.0, 0.0, 0.0, 0.0, 50.0
		if mn.DX != wantDX || mn.DY != wantDY || mn.DW != wantDW || mn.DH != wantDH || mn.Diff != wantDiff {
			t.Errorf("Expected dx=%g dy=%g dw=%g dh=%g diff=%g, got dx=%g dy=%g dw=%g dh=%g diff=%g",
				wantDX, wantDY, wantDW, wantDH, wantDiff, mn.DX, mn.DY, mn.DW, mn.DH, mn.Diff)
		}
		if mn.Space != "absolute" {
			t.Errorf("Expected space=absolute for parentless pair, got %q", mn.Space)
		}
		detailLine := fmt.Sprintf("geometric diff %.2f exceeds tolerance %.2f (absolute: figma (px): x=%g y=%g w=%g h=%g / web (px): x=%g y=%g w=%g h=%g; dx: %.2f (px), dy: %.2f (px), dw: %.2f (px), dh: %.2f (px))",
			mn.Diff, 0.15, 0.0, 0.0, 100.0, 100.0, 50.0, 0.0, 100.0, 100.0, mn.DX, mn.DY, mn.DW, mn.DH)
		var detailsMatch bool
		for _, d := range result.Details {
			if strings.Contains(d, detailLine) {
				detailsMatch = true
				break
			}
		}
		if !detailsMatch {
			t.Errorf("Expected details to contain %q (same numbers as mismatched_nodes), got %v", detailLine, result.Details)
		}
		if len(result.MismatchedPairs) != 1 {
			t.Fatalf("Expected 1 mismatched_pairs entry, got %#v", result.MismatchedPairs)
		}
		mp := result.MismatchedPairs[0]
		if mp.FigmaID != "1" || mp.FigmaName != "hero" || mp.WebSelector != ".hero" || mp.Reason != "exceeds_tolerance" {
			t.Errorf("Expected figma_id=1 figma_name=hero web_selector=.hero reason=exceeds_tolerance, got %#v", mp)
		}
		if b, err := json.Marshal(mp); err != nil || !strings.Contains(string(b), `"figma_id":"1"`) {
			t.Errorf("Expected mismatched_pairs JSON to contain figma_id=1, got %s err=%v", b, err)
		}
		if mp.Space != "absolute" {
			t.Errorf("Expected mismatched_pairs space=absolute, got %q", mp.Space)
		}
		if mp.GeometricDiff != wantDiff || mp.Tolerance == nil || *mp.Tolerance != 0.15 {
			gotTol := any(nil)
			if mp.Tolerance != nil {
				gotTol = *mp.Tolerance
			}
			t.Errorf("Expected geometric_diff=%g tolerance=0.15, got geometric_diff=%g tolerance=%v", wantDiff, mp.GeometricDiff, gotTol)
		}
	})

	t.Run("tolerance_exceeded_relative_parent_ratios", func(t *testing.T) {
		// 親サイズだけが異なる相対比較ペア。絶対座標は同一 (x=100,w=50) でも
		// 親比率は Figma x=0.500,w=0.250 vs Web x=0.250,w=0.125 と異なり不一致になる。
		// 詳細は絶対 px ではなく比較に使った比率と "parent ratios" を出すこと。
		figmaJSON := `[
			{"id":"1","name":"parent","x":0,"y":0,"w":200,"h":200},
			{"id":"2","name":"child","x":100,"y":0,"w":50,"h":50,"parent":"1"}
		]`
		webJSON := `[
			{"selector":"#parent","x":0,"y":0,"w":400,"h":200},
			{"selector":".child","x":100,"y":0,"w":50,"h":50,"parent":"#parent"}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, 0.15, 0.15, 98.0, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		var childDetail string
		for _, d := range result.Details {
			if strings.Contains(d, "Figma Node 'child'") {
				childDetail = d
				break
			}
		}
		if childDetail == "" {
			t.Fatalf("Expected a mismatch detail for 'child', got details: %v", result.Details)
		}
		wantSegment := "compared as parent ratios (figma: x=0.500 y=0.000 w=0.250 h=0.250 / web: x=0.250 y=0.000 w=0.125 h=0.250)"
		if !strings.Contains(childDetail, wantSegment) {
			t.Errorf("Expected child detail to contain %q, got: %s", wantSegment, childDetail)
		}
		if strings.Contains(childDetail, "figma (px)") {
			t.Errorf("Relative-pair detail must not present absolute px bboxes, got: %s", childDetail)
		}
		if !strings.Contains(childDetail, "dx: 0.25 (ratio)") {
			t.Errorf("Expected child detail to state dx in ratio units, got: %s", childDetail)
		}
	})
}

// TestLayoutTree_MatchedPairs verifies that tolerance 以内の一致ペアが
// MatchedPairs（figma_name / web_selector）に構造化され、0 件時は空のままになる。
func TestLayoutTree_MatchedPairs(t *testing.T) {
	t.Run("all_match", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
			{"id":"2","name":"logo","x":10,"y":10,"w":100,"h":80,"parent":"1"},
			{"id":"3","name":"nav","x":600,"y":10,"w":380,"h":80,"parent":"1"}
		]`
		webJSON := `[
			{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
			{"selector":".logo","x":10,"y":10,"w":100,"h":80,"parent":"#header"},
			{"selector":".nav","x":600,"y":10,"w":380,"h":80,"parent":"#header"}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, 0.15, 0.15, 98.0, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.MatchedNodes != 3 {
			t.Fatalf("Expected 3 matched nodes, got %d", result.MatchedNodes)
		}
		want := []MatchedPair{
			{FigmaName: "header", WebSelector: "#header"},
			{FigmaName: "logo", WebSelector: ".logo"},
			{FigmaName: "nav", WebSelector: ".nav"},
		}
		if len(result.MatchedPairs) != len(want) {
			t.Fatalf("Expected %d matched_pairs, got %#v", len(want), result.MatchedPairs)
		}
		for i, mp := range result.MatchedPairs {
			if mp != want[i] {
				t.Errorf("matched_pairs[%d]=%#v, want %#v", i, mp, want[i])
			}
		}
		// details の Matched 行も従来どおり残る。
		for _, pair := range want {
			needle := fmt.Sprintf("Matched: '%s' ↔ '%s'", pair.FigmaName, pair.WebSelector)
			found := false
			for _, d := range result.Details {
				if strings.Contains(d, needle) {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("Expected details to contain %q, got %v", needle, result.Details)
			}
		}
	})

	t.Run("no_matches_empty", func(t *testing.T) {
		figmaJSON := `[{"id":"1","name":"A","x":0,"y":0,"w":100,"h":100}]`
		webJSON := `[{"selector":".B","x":500,"y":500,"w":100,"h":100}]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, 0.15, 0.15, 98.0, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.MatchedNodes != 0 {
			t.Fatalf("Expected 0 matched nodes, got %d", result.MatchedNodes)
		}
		if len(result.MatchedPairs) != 0 {
			t.Errorf("Expected empty matched_pairs when none match, got %#v", result.MatchedPairs)
		}
	})
}

// TestLayoutTree_MismatchPartnerNotCountedAsExtra verifies that a Web node
// chosen as the closest match for a Figma node that exceeds tolerance is
// marked used: it must not appear as an extra_web element, and with
// count_extra_web=true the denominator stays Figma-side only (1/2 = 50%).
func TestLayoutTree_MismatchPartnerNotCountedAsExtra(t *testing.T) {
	// Figma 2 / Web 2: header matches; card is closest to #card but exceeds
	// default-ish tolerance so the pair is a mismatch, not an extra Web node.
	figmaJSON := `[
		{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
		{"id":"2","name":"card","x":0,"y":200,"w":100,"h":100}
	]`
	webJSON := `[
		{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
		{"selector":"#card","x":50,"y":200,"w":100,"h":100}
	]`
	const tolerance = 0.05
	const passRate = 98.0

	result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, true, nil)
	if err != nil {
		t.Fatalf("CompareLayoutTrees failed: %v", err)
	}
	if result.MatchedNodes != 1 {
		t.Errorf("MatchedNodes=%d, want 1", result.MatchedNodes)
	}
	if result.TotalNodes != 2 {
		t.Errorf("TotalNodes=%d, want 2 (mismatch partner must not inflate denominator)", result.TotalNodes)
	}
	if result.ExtraWebCount != 0 {
		t.Errorf("ExtraWebCount=%d, want 0", result.ExtraWebCount)
	}
	if len(result.ExtraWebNodes) != 0 {
		t.Errorf("ExtraWebNodes=%v, want empty", result.ExtraWebNodes)
	}
	if got := fmt.Sprintf("%.2f", result.MatchRate); got != "50.00" {
		t.Errorf("MatchRate=%.2f, want 50.00", result.MatchRate)
	}
	if len(result.MismatchedPairs) != 1 {
		t.Fatalf("MismatchedPairs=%d, want 1", len(result.MismatchedPairs))
	}
	if result.MismatchedPairs[0].WebSelector != "#card" {
		t.Errorf("mismatch partner=%q, want #card", result.MismatchedPairs[0].WebSelector)
	}
	for _, d := range result.Details {
		if strings.Contains(d, "extra element") {
			t.Errorf("details must not report mismatch partner as extra: %q", d)
		}
	}
}

// TestLayoutTree_GreedyAssignmentIndependentOfFigmaOrder verifies Issue #1115:
// layout_tree matching is a global greedy assignment sorted by diff (then
// Figma index, then Web index), so the result does not depend on the Figma
// array order. With tolerance 0.2, Web x (ratio diff 0 for B, 0.1 for A) and
// y (0.15 for A, 0.25 for B) must both end up used: P,A,B and P,B,A both reach
// 3/3 (100%), and all six permutations yield the same MatchedNodes.
func TestLayoutTree_GreedyAssignmentIndependentOfFigmaOrder(t *testing.T) {
	const tolerance = 0.2
	const passRate = 98.0

	webJSON := `[
		{"selector":"p","x":0,"y":0,"w":100,"h":100},
		{"selector":"x","x":0,"y":0,"w":10,"h":10,"parent":"p"},
		{"selector":"y","x":25,"y":0,"w":10,"h":10,"parent":"p"}
	]`
	figmaNodes := map[string]string{
		"P": `{"id":"P","name":"P","x":0,"y":0,"w":100,"h":100}`,
		"A": `{"id":"A","name":"A","x":10,"y":0,"w":10,"h":10,"parent":"P"}`,
		"B": `{"id":"B","name":"B","x":0,"y":0,"w":10,"h":10,"parent":"P"}`,
	}
	figmaJSONFor := func(order ...string) string {
		parts := make([]string, len(order))
		for i, name := range order {
			parts[i] = figmaNodes[name]
		}
		return "[" + strings.Join(parts, ",") + "]"
	}

	for _, order := range [][]string{{"P", "A", "B"}, {"P", "B", "A"}} {
		t.Run(strings.Join(order, "_"), func(t *testing.T) {
			result, err := CompareLayoutTrees(figmaJSONFor(order...), webJSON, tolerance, tolerance, passRate, nil, false, nil)
			if err != nil {
				t.Fatalf("CompareLayoutTrees failed: %v", err)
			}
			if result.MatchedNodes != 3 || result.TotalNodes != 3 {
				t.Errorf("Expected 3/3 matched nodes for order %v, got matched=%d total=%d (details=%v)", order, result.MatchedNodes, result.TotalNodes, result.Details)
			}
			if result.MatchRate != 100.0 {
				t.Errorf("Expected match_rate 100 for order %v, got %.2f", order, result.MatchRate)
			}
			if result.Status != "success" {
				t.Errorf("Expected status 'success' for order %v, got '%s'", order, result.Status)
			}
		})
	}

	perms := [][]string{
		{"P", "A", "B"},
		{"P", "B", "A"},
		{"A", "P", "B"},
		{"A", "B", "P"},
		{"B", "P", "A"},
		{"B", "A", "P"},
	}
	for _, order := range perms {
		result, err := CompareLayoutTrees(figmaJSONFor(order...), webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed for order %v: %v", order, err)
		}
		if result.MatchedNodes != 3 {
			t.Errorf("Expected MatchedNodes=3 for order %v, got %d (details=%v)", order, result.MatchedNodes, result.Details)
		}
	}
}

// TestLayoutTree_DetailsOrderPutsFailuresFirst verifies that after the
// summary line, mismatch and extra-Web rows come before matched pairs so
// failures are not buried behind hundreds of "Matched: …" lines.
func TestLayoutTree_DetailsOrderPutsFailuresFirst(t *testing.T) {
	figmaJSON := `[
		{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
		{"id":"2","name":"logo","x":10,"y":10,"w":100,"h":80,"parent":"1"},
		{"id":"3","name":"nav","x":600,"y":10,"w":380,"h":80,"parent":"1"},
		{"id":"4","name":"hero","x":0,"y":200,"w":100,"h":100}
	]`
	webJSON := `[
		{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
		{"selector":".logo","x":10,"y":10,"w":100,"h":80,"parent":"#header"},
		{"selector":".nav","x":600,"y":10,"w":380,"h":80,"parent":"#header"},
		{"selector":".hero","x":50,"y":200,"w":100,"h":100},
		{"selector":".banner","x":0,"y":400,"w":200,"h":50}
	]`

	result, err := CompareLayoutTrees(figmaJSON, webJSON, 0.15, 0.15, 98.0, nil, false, nil)
	if err != nil {
		t.Fatalf("CompareLayoutTrees failed: %v", err)
	}
	if len(result.Details) < 2 {
		t.Fatalf("Expected summary plus detail rows, got %v", result.Details)
	}
	if !strings.Contains(result.Details[0], "Matched 3 out of 4 layout nodes (required pass rate: 98.00%)") {
		t.Errorf("Expected summary with pass rate first, got %q", result.Details[0])
	}

	firstMatchIdx := -1
	var sawMismatch, sawExtra bool
	for i, d := range result.Details {
		if i == 0 {
			continue
		}
		if strings.HasPrefix(d, "Matched:") {
			firstMatchIdx = i
			break
		}
		if strings.Contains(d, "did not match") && strings.Contains(d, "hero") {
			sawMismatch = true
		}
		if strings.Contains(d, "extra element") {
			sawExtra = true
		}
	}
	if firstMatchIdx < 0 {
		t.Fatalf("Expected matched-pair rows after failures, got %v", result.Details)
	}
	if !sawMismatch {
		t.Errorf("Expected a hero mismatch row before matched pairs, got %v", result.Details)
	}
	if !sawExtra {
		t.Errorf("Expected extra Web rows before matched pairs, got %v", result.Details)
	}
	if firstMatchIdx < 2 {
		t.Errorf("Expected at least one failure row immediately after summary, first Matched at %d: %v", firstMatchIdx, result.Details)
	}
	for i := firstMatchIdx; i < len(result.Details); i++ {
		d := result.Details[i]
		if !strings.HasPrefix(d, "Matched:") {
			t.Errorf("Expected only matched pairs after first Matched row, details[%d]=%q", i, d)
		}
	}
}

// TestLayoutTree_IgnoreRegion verifies that nodes whose bounding-box center
// lies inside an ignore_region are excluded from both sides (counted in
// IgnoredCount), that a region overlapping a node but not containing its
// center does not exclude it (center-point semantics), and that excluding
// all nodes results in the existing "skipped" status.
func TestLayoutTree_IgnoreRegion(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	figmaJSON := `[
		{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
		{"id":"2","name":"banner","x":400,"y":400,"w":200,"h":80}
	]`
	webJSON := `[
		{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
		{"selector":".banner","x":650,"y":420,"w":200,"h":80}
	]`

	// Region [400,900)x[400,500) contains the banner centers on both sides
	// (500,440) and (750,460) but not the header center (500,50): the banners
	// are excluded from both sides and only the header pair is compared.
	regions := []Region{{X: 400, Y: 400, W: 500, H: 100}}
	result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, regions)
	if err != nil {
		t.Fatalf("CompareLayoutTrees failed: %v", err)
	}
	if result.IgnoredCount != 2 {
		t.Errorf("Expected IgnoredCount=2 (banner on both sides), got %d", result.IgnoredCount)
	}
	if result.MatchedNodes != 1 {
		t.Errorf("Expected 1 matched node (header pair), got %d", result.MatchedNodes)
	}
	if result.TotalNodes != 1 {
		t.Errorf("Expected TotalNodes=1 (only the header pair compared), got %d", result.TotalNodes)
	}
	if result.Status != "success" {
		t.Errorf("Expected status 'success', got '%s' (matchRate=%.1f%%)", result.Status, result.MatchRate)
	}
	if len(result.UnmatchedIgnoreRegions) != 0 {
		t.Errorf("Expected no unmatched_ignore_regions when the region hits node centers, got %v", result.UnmatchedIgnoreRegions)
	}

	// Region [600,700)x[400,500) overlaps the Web banner bbox but contains
	// neither center point: nothing is excluded (center-point semantics) and
	// the shifted banner pair keeps the comparison in mismatch.
	overlap := []Region{{X: 600, Y: 400, W: 100, H: 100}}
	resultOverlap, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, overlap)
	if err != nil {
		t.Fatalf("CompareLayoutTrees failed: %v", err)
	}
	if resultOverlap.IgnoredCount != 0 {
		t.Errorf("Expected IgnoredCount=0 for a region containing no node center, got %d", resultOverlap.IgnoredCount)
	}
	if resultOverlap.Status != "mismatch" {
		t.Errorf("Expected status 'mismatch' when nothing is ignored, got '%s'", resultOverlap.Status)
	}
	if len(resultOverlap.UnmatchedIgnoreRegions) != 1 || resultOverlap.UnmatchedIgnoreRegions[0] != "600,400,100,100" {
		t.Errorf("Expected unmatched_ignore_regions=[600,400,100,100], got %v", resultOverlap.UnmatchedIgnoreRegions)
	}

	// A region containing every node center excludes all nodes on both sides
	// and rides the existing "skipped" judgement (like ignore_nodes).
	all := []Region{{X: 0, Y: 0, W: 2000, H: 2000}}
	resultAll, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, all)
	if err != nil {
		t.Fatalf("CompareLayoutTrees failed: %v", err)
	}
	if resultAll.Status != "skipped" {
		t.Errorf("Expected status 'skipped' when all nodes are excluded by region, got '%s'", resultAll.Status)
	}
	if resultAll.IgnoredCount != 4 {
		t.Errorf("Expected IgnoredCount=4 (all nodes on both sides), got %d", resultAll.IgnoredCount)
	}
	if len(resultAll.Details) == 0 || !strings.Contains(resultAll.Details[0], "ignore_region") {
		t.Errorf("Expected skipped detail to mention ignore_region, got %v", resultAll.Details)
	}
	if len(resultAll.UnmatchedIgnoreRegions) != 0 {
		t.Errorf("Expected no unmatched_ignore_regions when the region hits every node, got %v", resultAll.UnmatchedIgnoreRegions)
	}
}

// TestLayoutTree_UnmatchedIgnoreRegions verifies that ignore_region rectangles
// whose half-open bounds contain no BoundingBox center on either side are
// reported as "x,y,w,h" strings (same format as out_of_bounds_regions), only
// when at least one such region exists.
func TestLayoutTree_UnmatchedIgnoreRegions(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	figmaJSON := `[
		{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
		{"id":"2","name":"banner","x":400,"y":400,"w":200,"h":80}
	]`
	webJSON := `[
		{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
		{"selector":".banner","x":650,"y":420,"w":200,"h":80}
	]`

	// Typo-like coordinates far from every node center: nothing is excluded
	// and the region is reported so the caller can see the ignore did not apply.
	miss := []Region{{X: 10, Y: 800, W: 50, H: 50}}
	result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, miss)
	if err != nil {
		t.Fatalf("CompareLayoutTrees failed: %v", err)
	}
	if result.IgnoredCount != 0 {
		t.Errorf("Expected IgnoredCount=0 for a region hitting no node center, got %d", result.IgnoredCount)
	}
	if len(result.UnmatchedIgnoreRegions) != 1 || result.UnmatchedIgnoreRegions[0] != "10,800,50,50" {
		t.Errorf("Expected unmatched_ignore_regions=[10,800,50,50], got %v", result.UnmatchedIgnoreRegions)
	}

	// Mixed list: a region that hits both banner centers stays off the list;
	// only the miss is reported.
	mixed := []Region{
		{X: 400, Y: 400, W: 500, H: 100},
		{X: 10, Y: 800, W: 50, H: 50},
	}
	resultMixed, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, mixed)
	if err != nil {
		t.Fatalf("CompareLayoutTrees failed: %v", err)
	}
	if resultMixed.IgnoredCount != 2 {
		t.Errorf("Expected IgnoredCount=2 from the matching region, got %d", resultMixed.IgnoredCount)
	}
	if len(resultMixed.UnmatchedIgnoreRegions) != 1 || resultMixed.UnmatchedIgnoreRegions[0] != "10,800,50,50" {
		t.Errorf("Expected unmatched_ignore_regions=[10,800,50,50] (miss only), got %v", resultMixed.UnmatchedIgnoreRegions)
	}

	// A covering region excludes every node (skipped) while a miss is still
	// reported — unmatched_ignore_regions is independent of the skipped path.
	coverAndMiss := []Region{
		{X: 0, Y: 0, W: 2000, H: 2000},
		{X: 10, Y: 800, W: 50, H: 50},
	}
	resultSkipped, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, coverAndMiss)
	if err != nil {
		t.Fatalf("CompareLayoutTrees failed: %v", err)
	}
	if resultSkipped.Status != "skipped" {
		t.Errorf("Expected status 'skipped' when a covering region excludes all nodes, got '%s'", resultSkipped.Status)
	}
	if len(resultSkipped.UnmatchedIgnoreRegions) != 1 || resultSkipped.UnmatchedIgnoreRegions[0] != "10,800,50,50" {
		t.Errorf("Expected unmatched_ignore_regions=[10,800,50,50] on skipped, got %v", resultSkipped.UnmatchedIgnoreRegions)
	}
}

// TestLayoutTree_IgnoreNodesWildcard verifies that ignore_nodes entries ending
// with '*' are treated as prefix matches while all other entries keep the
// exact-match semantics:
//
//  1. prefix_excludes_group          – 'ad-*' excludes every ad node on both
//     sides (Figma IDs / names and Web selectors, via both the raw prefix and
//     its cleanNodeName-applied form), leaving only the header pair compared.
//  2. dotted_prefix_matches_clean_values – '.ad-ba*' matches Figma names like
//     'ad-banner-1' through the cleaned prefix 'ad-ba' (the same raw/clean
//     duality as exact matching).
//  3. unmatched_prefix_reported     – a prefix that matches no node value
//     excludes nothing and is reported in unmatched_ignores.
//  4. mid_string_star_is_literal    – an entry whose '*' is not trailing keeps
//     exact-match semantics and is reported in unmatched_ignores when no node
//     is literally named that way.
func TestLayoutTree_IgnoreNodesWildcard(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	figmaJSON := `[
		{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
		{"id":"ad-1","name":"ad-banner-1","x":400,"y":400,"w":200,"h":80},
		{"id":"ad-2","name":"ad-banner-2","x":400,"y":500,"w":200,"h":80}
	]`
	webJSON := `[
		{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
		{"selector":".ad-banner-1","x":400,"y":400,"w":200,"h":80},
		{"selector":".ad-banner-2","x":400,"y":500,"w":200,"h":80}
	]`

	t.Run("prefix_excludes_group", func(t *testing.T) {
		// 'ad-*' matches the Figma IDs ('ad-1', 'ad-2') and names
		// ('ad-banner-*') directly, and the Web selectors ('.ad-banner-*')
		// through their cleaned values: all four ad nodes are excluded and
		// only the header pair remains to compare.
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{"ad-*"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 4 {
			t.Errorf("Expected IgnoredCount=4 (ad nodes on both sides), got %d", result.IgnoredCount)
		}
		if result.MatchedNodes != 1 || result.TotalNodes != 1 {
			t.Errorf("Expected only the header pair left (matched=1, total=1), got matched=%d, total=%d", result.MatchedNodes, result.TotalNodes)
		}
		if result.Status != "success" {
			t.Errorf("Expected status 'success' after prefix exclusion, got '%s'", result.Status)
		}
		if len(result.UnmatchedIgnores) != 0 {
			t.Errorf("Expected no unmatched_ignores for matching prefix 'ad-*', got %v", result.UnmatchedIgnores)
		}
	})

	t.Run("dotted_prefix_matches_clean_values", func(t *testing.T) {
		// '.ad-ba*' has no node value starting with the raw prefix '.ad-ba',
		// but its cleaned form 'ad-ba' matches the Figma names 'ad-banner-*'
		// and the cleaned Web selectors (raw/clean duality, same as exact
		// matching).
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{".ad-ba*"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 4 {
			t.Errorf("Expected IgnoredCount=4 (ad nodes on both sides via cleaned prefix), got %d", result.IgnoredCount)
		}
		if len(result.UnmatchedIgnores) != 0 {
			t.Errorf("Expected no unmatched_ignores for '.ad-ba*', got %v", result.UnmatchedIgnores)
		}
	})

	t.Run("unmatched_prefix_reported", func(t *testing.T) {
		// A prefix matching no node value excludes nothing and is reported in
		// unmatched_ignores so that typos stay noticeable.
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{"zz-*"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 0 {
			t.Errorf("Expected IgnoredCount=0 for prefix matching nothing, got %d", result.IgnoredCount)
		}
		if len(result.UnmatchedIgnores) != 1 || result.UnmatchedIgnores[0] != "zz-*" {
			t.Errorf("Expected unmatched_ignores=[zz-*], got %v", result.UnmatchedIgnores)
		}
	})

	t.Run("mid_string_star_is_literal", func(t *testing.T) {
		// '*' that is not trailing keeps exact-match semantics: 'ad-*-1' is
		// not a wildcard, matches no node, excludes nothing and is reported in
		// unmatched_ignores.
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{"ad-*-1"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 0 {
			t.Errorf("Expected IgnoredCount=0 for non-trailing '*' entry, got %d", result.IgnoredCount)
		}
		if len(result.UnmatchedIgnores) != 1 || result.UnmatchedIgnores[0] != "ad-*-1" {
			t.Errorf("Expected unmatched_ignores=[ad-*-1], got %v", result.UnmatchedIgnores)
		}
	})

	t.Run("dot_star_does_not_match_all", func(t *testing.T) {
		// '.*' cleans to an empty prefix; only the raw prefix '.' applies, so
		// just the two '.ad-banner-*' Web selectors are excluded (Issue #1110).
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{".*"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 2 {
			t.Errorf("Expected IgnoredCount=2 (web .ad-banner-* only), got %d", result.IgnoredCount)
		}
		want := []string{"web:.ad-banner-1", "web:.ad-banner-2"}
		if !stringSlicesEqual(result.IgnoredNodes, want) {
			t.Errorf("Expected IgnoredNodes=%v, got %v", want, result.IgnoredNodes)
		}
		if result.Status == "skipped" {
			t.Errorf("Expected status other than 'skipped' for '.*', got '%s'", result.Status)
		}
		if len(result.UnmatchedIgnores) != 0 {
			t.Errorf("Expected no unmatched_ignores for '.*', got %v", result.UnmatchedIgnores)
		}
	})

	t.Run("hash_star_does_not_match_all", func(t *testing.T) {
		// '#*' only matches the raw prefix '#': the Web '#header' alone.
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{"#*"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 1 {
			t.Errorf("Expected IgnoredCount=1 (web #header only), got %d", result.IgnoredCount)
		}
		if result.Status == "skipped" {
			t.Errorf("Expected status other than 'skipped' for '#*', got '%s'", result.Status)
		}
		if len(result.UnmatchedIgnores) != 0 {
			t.Errorf("Expected no unmatched_ignores for '#*', got %v", result.UnmatchedIgnores)
		}
	})

	t.Run("symbol_star_without_match_reported", func(t *testing.T) {
		// With no value starting with '#', '#*' excludes nothing and is
		// reported in unmatched_ignores instead of always counting as matched.
		webNoHash := `[
			{"selector":"header","x":0,"y":0,"w":1000,"h":100},
			{"selector":".ad-banner-1","x":400,"y":400,"w":200,"h":80},
			{"selector":".ad-banner-2","x":400,"y":500,"w":200,"h":80}
		]`
		result, err := CompareLayoutTrees(figmaJSON, webNoHash, tolerance, tolerance, passRate, []string{"#*"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 0 {
			t.Errorf("Expected IgnoredCount=0 for '#*' without '#' nodes, got %d", result.IgnoredCount)
		}
		if len(result.UnmatchedIgnores) != 1 || result.UnmatchedIgnores[0] != "#*" {
			t.Errorf("Expected unmatched_ignores=[#*], got %v", result.UnmatchedIgnores)
		}
	})

	t.Run("bare_star_matches_all", func(t *testing.T) {
		// '*' alone keeps its match-all meaning.
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{"*"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 6 {
			t.Errorf("Expected IgnoredCount=6 for '*', got %d", result.IgnoredCount)
		}
		if result.Status != "skipped" {
			t.Errorf("Expected status 'skipped' for '*', got '%s'", result.Status)
		}
	})
}

// TestLayoutTree_IgnoreNodesSymbolExact verifies that exact ignore_nodes
// entries with a '.' / '#' marker match only that raw selector (Issue #1127):
//
//  1. hash_does_not_match_class   – '#card' excludes '#card' but not '.card'.
//  2. class_does_not_match_hash   – '.card' excludes '.card' but not '#card'.
//  3. bare_matches_both           – 'card' still matches both through the
//     cleaned node values.
//  4. marker_mismatch_unmatched   – '#missing' is reported in unmatched_ignores
//     when only '.missing' exists.
func TestLayoutTree_IgnoreNodesSymbolExact(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	figmaJSON := `[{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100}]`
	webJSON := `[
		{"selector":"#card","x":0,"y":0,"w":100,"h":100},
		{"selector":".card","x":200,"y":0,"w":600,"h":100}
	]`

	t.Run("hash_does_not_match_class", func(t *testing.T) {
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{"#card"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 1 {
			t.Errorf("Expected IgnoredCount=1 (web #card only), got %d", result.IgnoredCount)
		}
		for _, n := range result.IgnoredNodes {
			if n == "web:.card" {
				t.Errorf("Expected web:.card not to be ignored by '#card', got IgnoredNodes=%v", result.IgnoredNodes)
			}
		}
		if len(result.UnmatchedIgnores) != 0 {
			t.Errorf("Expected no unmatched_ignores for '#card', got %v", result.UnmatchedIgnores)
		}
	})

	t.Run("class_does_not_match_hash", func(t *testing.T) {
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{".card"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if want := []string{"web:.card"}; !stringSlicesEqual(result.IgnoredNodes, want) {
			t.Errorf("Expected IgnoredNodes=%v, got %v", want, result.IgnoredNodes)
		}
	})

	t.Run("bare_matches_both", func(t *testing.T) {
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{"card"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 2 {
			t.Errorf("Expected IgnoredCount=2 (web #card and .card), got %d", result.IgnoredCount)
		}
	})

	t.Run("marker_mismatch_unmatched", func(t *testing.T) {
		webMissing := `[{"selector":".missing","x":0,"y":0,"w":100,"h":100}]`
		result, err := CompareLayoutTrees(figmaJSON, webMissing, tolerance, tolerance, passRate, []string{"#missing"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if len(result.UnmatchedIgnores) != 1 || result.UnmatchedIgnores[0] != "#missing" {
			t.Errorf("Expected unmatched_ignores=[#missing], got %v", result.UnmatchedIgnores)
		}
	})
}

// TestLayoutTree_IgnoreNodesDuplicateUnmatched verifies that a duplicated
// unmatched ignore_nodes entry is reported only once in unmatched_ignores,
// while IgnoredCount / IgnoredNodes keep their existing behaviour (Issue #1745).
func TestLayoutTree_IgnoreNodesDuplicateUnmatched(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	figmaJSON := `[{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100}]`
	webJSON := `[
		{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
		{"selector":".ad-banner","x":400,"y":400,"w":200,"h":80}
	]`

	t.Run("duplicate_unmatched_reported_once", func(t *testing.T) {
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{".zz", ".zz"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if len(result.UnmatchedIgnores) != 1 || result.UnmatchedIgnores[0] != ".zz" {
			t.Errorf("Expected unmatched_ignores=[.zz], got %v", result.UnmatchedIgnores)
		}
	})

	t.Run("duplicate_matched_not_unmatched", func(t *testing.T) {
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{"ad-*", "ad-*", ".ad-banner"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if len(result.UnmatchedIgnores) != 0 {
			t.Errorf("Expected no unmatched_ignores, got %v", result.UnmatchedIgnores)
		}
		if result.IgnoredCount != 1 {
			t.Errorf("Expected IgnoredCount=1, got %d", result.IgnoredCount)
		}
	})
}

// TestLayoutTree_IgnoredParentKeepsRelativeCoords verifies that excluding a
// parent via ignore_nodes still lets children use that parent's geometry for
// relative comparison. Absolute px would mismatch because the Web tree is
// scaled 2x; relative ratios stay (0.25, 0.25, 0.25, 0.25) on both sides.
//
//  1. one_side_parent_ignored  – only the Figma parent id is ignored. The
//     Web parent remains in the match set as an extra node, but the child
//     pair must still match relatively (not fall into mixed absolute mode).
//  2. both_sides_parent_ignored – both parents are ignored; only children
//     remain and must match relatively. Ignored parents must not appear in
//     UnresolvedParentRefs.
func TestLayoutTree_IgnoredParentKeepsRelativeCoords(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	figmaJSON := `[
		{"id":"P","name":"dyn-container","x":0,"y":0,"w":400,"h":400},
		{"id":"1","name":"card","x":100,"y":100,"w":100,"h":100,"parent":"P"}
	]`
	webJSON := `[
		{"selector":".dyn-container","x":0,"y":0,"w":800,"h":800},
		{"selector":".card","x":200,"y":200,"w":200,"h":200,"parent":".dyn-container"}
	]`

	t.Run("one_side_parent_ignored", func(t *testing.T) {
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{"P"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 1 {
			t.Errorf("Expected IgnoredCount=1 (Figma parent only), got %d", result.IgnoredCount)
		}
		if result.MatchedNodes != 1 {
			t.Errorf("Expected child pair to match relatively, got MatchedNodes=%d (rate=%.1f%% details=%v)", result.MatchedNodes, result.MatchRate, result.Details)
		}
		if result.Status != "success" {
			t.Errorf("Expected status 'success', got '%s' (rate=%.1f%% details=%v)", result.Status, result.MatchRate, result.Details)
		}
		if len(result.UnresolvedParentRefs) != 0 {
			t.Errorf("Expected ignored parent not to be reported as unresolved, got %v", result.UnresolvedParentRefs)
		}
	})

	t.Run("both_sides_parent_ignored", func(t *testing.T) {
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{"dyn-container"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 2 {
			t.Errorf("Expected IgnoredCount=2 (both parents), got %d", result.IgnoredCount)
		}
		if result.MatchedNodes != 1 || result.TotalNodes != 1 {
			t.Errorf("Expected only the child pair (matched=1, total=1), got matched=%d, total=%d (details=%v)", result.MatchedNodes, result.TotalNodes, result.Details)
		}
		if result.Status != "success" {
			t.Errorf("Expected status 'success', got '%s' (rate=%.1f%% details=%v)", result.Status, result.MatchRate, result.Details)
		}
		if len(result.UnresolvedParentRefs) != 0 {
			t.Errorf("Expected ignored parents not to be reported as unresolved, got %v", result.UnresolvedParentRefs)
		}
	})
}

// TestLayoutTree_CanvasOffsetWarning verifies that absolute-coordinate pairs
// differing by one uniform translation with no size change produce a
// non-destructive CanvasOffsetWarning (also appended to details), while
// varying offsets, size changes, or all-matching pairs produce none.
func TestLayoutTree_CanvasOffsetWarning(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	t.Run("uniform_offset_warns", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"a","x":100,"y":50,"w":100,"h":100},
			{"id":"2","name":"b","x":500,"y":400,"w":100,"h":100}
		]`
		webJSON := `[
			{"selector":"#a","x":0,"y":0,"w":100,"h":100},
			{"selector":"#b","x":400,"y":350,"w":100,"h":100}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.Status != "mismatch" {
			t.Errorf("Expected status 'mismatch', got '%s'", result.Status)
		}
		if !strings.Contains(result.CanvasOffsetWarning, "dx: 100 px, dy: 50 px") {
			t.Errorf("Expected CanvasOffsetWarning with uniform offset (100, 50), got %q", result.CanvasOffsetWarning)
		}
		var inDetails bool
		for _, d := range result.Details {
			if d == result.CanvasOffsetWarning && d != "" {
				inDetails = true
			}
		}
		if !inDetails {
			t.Errorf("Expected warning also in details, got %v", result.Details)
		}
	})

	t.Run("issue_example_single_root_offset", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"frame","x":100,"y":50,"w":400,"h":300},
			{"id":"2","name":"child","x":150,"y":100,"w":100,"h":50,"parent":"1"}
		]`
		webJSON := `[
			{"selector":".frame","x":0,"y":0,"w":400,"h":300},
			{"selector":".child","x":50,"y":50,"w":100,"h":50,"parent":".frame"}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.MatchRate != 50.0 || result.Status != "mismatch" {
			t.Errorf("Expected 50%% mismatch, got %.2f%% %s", result.MatchRate, result.Status)
		}
		if !strings.Contains(result.CanvasOffsetWarning, "dx: 100 px, dy: 50 px") {
			t.Errorf("Expected CanvasOffsetWarning with offset (100, 50), got %q", result.CanvasOffsetWarning)
		}
	})

	t.Run("varying_offsets_no_warning", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"a","x":100,"y":50,"w":100,"h":100},
			{"id":"2","name":"b","x":500,"y":400,"w":100,"h":100}
		]`
		webJSON := `[
			{"selector":"#a","x":0,"y":0,"w":100,"h":100},
			{"selector":"#b","x":480,"y":400,"w":100,"h":100}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.CanvasOffsetWarning != "" {
			t.Errorf("Expected no CanvasOffsetWarning for varying dx, got %q", result.CanvasOffsetWarning)
		}
	})

	t.Run("size_change_no_warning", func(t *testing.T) {
		figmaJSON := `[{"id":"1","name":"a","x":100,"y":50,"w":400,"h":300}]`
		webJSON := `[{"selector":"#a","x":0,"y":0,"w":410,"h":300}]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.CanvasOffsetWarning != "" {
			t.Errorf("Expected no CanvasOffsetWarning when dw != 0, got %q", result.CanvasOffsetWarning)
		}
	})

	t.Run("all_matching_no_warning", func(t *testing.T) {
		figmaJSON := `[{"id":"1","name":"a","x":0,"y":0,"w":100,"h":100}]`
		webJSON := `[{"selector":"#a","x":0,"y":0,"w":100,"h":100}]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.CanvasOffsetWarning != "" {
			t.Errorf("Expected no CanvasOffsetWarning when all pairs match, got %q", result.CanvasOffsetWarning)
		}
	})
}

// TestLayoutTree_ZeroGeometryWarning verifies that when a majority of nodes
// have explicit w=0 and h=0, CompareLayoutTrees still returns the same status
// as before (non-destructive) but sets ZeroGeometryWarning. Missing w/h keys
// are rejected as input errors (see TestLayoutTree_RequiredFieldsValidation);
// a minority of genuine 0×0 nodes must not trigger the warning.
func TestLayoutTree_ZeroGeometryWarning(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0
	wantFigmaWarning := `Most Figma nodes have zero width/height; check the layout JSON keys are {"id","name","x","y","w","h","parent"}`
	wantWebWarning := `Most Web nodes have zero width/height; check the layout JSON keys are {"selector","x","y","w","h","parent"}`
	wantBothWarning := wantFigmaWarning + " " + wantWebWarning

	t.Run("majority_explicit_zero_warn_status_unchanged", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"header","x":0,"y":0,"w":0,"h":0},
			{"id":"2","name":"logo","x":10,"y":10,"w":0,"h":0,"parent":"1"}
		]`
		webJSON := `[
			{"selector":"#header","x":0,"y":0,"w":0,"h":0},
			{"selector":".logo","x":10,"y":10,"w":0,"h":0,"parent":"#header"}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.Status != "success" {
			t.Errorf("Expected status 'success' (non-destructive), got '%s'", result.Status)
		}
		if result.MatchRate != 100.0 {
			t.Errorf("Expected match_rate 100%% (all-zero geometry still matches), got %.1f%%", result.MatchRate)
		}
		if result.ZeroGeometryWarning != wantBothWarning {
			t.Errorf("Expected ZeroGeometryWarning=%q, got %q", wantBothWarning, result.ZeroGeometryWarning)
		}
	})

	t.Run("web_only_zero_warns_web_keys", func(t *testing.T) {
		// Figma は正常、Web だけ width/height と書いてしまったケース。
		// 案内するキー名は Web 側（selector）であること。
		figmaJSON := `[
			{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
			{"id":"2","name":"logo","x":10,"y":10,"w":100,"h":80,"parent":"1"}
		]`
		webJSON := `[
			{"selector":"#header","x":0,"y":0,"w":0,"h":0},
			{"selector":".logo","x":10,"y":10,"w":0,"h":0,"parent":"#header"}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		wantWeb := wantWebWarning
		if result.ZeroGeometryWarning != wantWeb {
			t.Errorf("Expected ZeroGeometryWarning=%q, got %q", wantWeb, result.ZeroGeometryWarning)
		}
	})

	t.Run("figma_only_zero_warns_figma_keys", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"header","x":0,"y":0,"w":0,"h":0},
			{"id":"2","name":"logo","x":10,"y":10,"w":0,"h":0,"parent":"1"}
		]`
		webJSON := `[
			{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
			{"selector":".logo","x":10,"y":10,"w":100,"h":80,"parent":"#header"}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.ZeroGeometryWarning != wantFigmaWarning {
			t.Errorf("Expected ZeroGeometryWarning=%q, got %q", wantFigmaWarning, result.ZeroGeometryWarning)
		}
	})

	t.Run("both_sides_zero_warns_both_keys", func(t *testing.T) {
		// 両側とも過半数ゼロなら Figma と Web 両方のキー名を案内する。
		figmaJSON := `[{"id":"1","name":"header","x":0,"y":0,"w":0,"h":0}]`
		webJSON := `[{"selector":"#header","x":0,"y":0,"w":0,"h":0}]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.ZeroGeometryWarning != wantBothWarning {
			t.Errorf("Expected ZeroGeometryWarning=%q, got %q", wantBothWarning, result.ZeroGeometryWarning)
		}
	})

	t.Run("valid_w_h_keys_no_warning", func(t *testing.T) {
		figmaJSON := `[{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100}]`
		webJSON := `[{"selector":"#header","x":0,"y":0,"w":1000,"h":100}]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.Status != "success" {
			t.Errorf("Expected status 'success', got '%s'", result.Status)
		}
		if result.ZeroGeometryWarning != "" {
			t.Errorf("Expected no ZeroGeometryWarning for valid w/h keys, got %q", result.ZeroGeometryWarning)
		}
	})

	t.Run("minority_zero_size_no_warning", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"a","x":0,"y":0,"w":100,"h":100},
			{"id":"2","name":"b","x":0,"y":0,"w":0,"h":0}
		]`
		webJSON := `[
			{"selector":"a","x":0,"y":0,"w":100,"h":100},
			{"selector":"b","x":0,"y":0,"w":0,"h":0}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.ZeroGeometryWarning != "" {
			t.Errorf("Expected no warning when zeros are not a majority, got %q", result.ZeroGeometryWarning)
		}
	})

	t.Run("majority_only_height_zero_warns_status_unchanged", func(t *testing.T) {
		// w だけ非 0（h=0）のノードが過半数でも警告する。両側とも同じジオメトリなら
		// h の次元は差分 0 で success / 100% のままだが、検証できていない次元がある
		// ことを zero_geometry_warning で通知する（status / match_rate は変えない）。
		figmaJSON := `[{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":0}]`
		webJSON := `[{"selector":"#header","x":0,"y":0,"w":1000,"h":0}]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.Status != "success" {
			t.Errorf("Expected status 'success' (non-destructive), got '%s'", result.Status)
		}
		if result.MatchRate != 100.0 {
			t.Errorf("Expected match_rate 100%% (identical one-zero geometry still matches), got %.1f%%", result.MatchRate)
		}
		if result.ZeroGeometryWarning != wantBothWarning {
			t.Errorf("Expected ZeroGeometryWarning=%q for h-only-zero majority, got %q", wantBothWarning, result.ZeroGeometryWarning)
		}
	})

	t.Run("majority_only_width_zero_warns_status_unchanged", func(t *testing.T) {
		// h だけ非 0（w=0）のノードが過半数のケース。上の h=0 ケースと対になる。
		figmaJSON := `[{"id":"1","name":"header","x":0,"y":0,"w":0,"h":100}]`
		webJSON := `[{"selector":"#header","x":0,"y":0,"w":0,"h":100}]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.Status != "success" {
			t.Errorf("Expected status 'success' (non-destructive), got '%s'", result.Status)
		}
		if result.MatchRate != 100.0 {
			t.Errorf("Expected match_rate 100%% (identical one-zero geometry still matches), got %.1f%%", result.MatchRate)
		}
		if result.ZeroGeometryWarning != wantBothWarning {
			t.Errorf("Expected ZeroGeometryWarning=%q for w-only-zero majority, got %q", wantBothWarning, result.ZeroGeometryWarning)
		}
	})

	t.Run("ignored_zero_geometry_no_warning", func(t *testing.T) {
		// w/h=0 が過半数だが、そのノードを ignore_nodes で除外し残りが一致する場合は警告しない。
		figmaJSON := `[
			{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
			{"id":"2","name":"hidden-1","x":10,"y":10,"w":0,"h":0},
			{"id":"3","name":"hidden-2","x":20,"y":20,"w":0,"h":0}
		]`
		webJSON := `[
			{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
			{"selector":".hidden-1","x":10,"y":10,"w":0,"h":0},
			{"selector":".hidden-2","x":20,"y":20,"w":0,"h":0}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{"hidden-1", "hidden-2"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.Status != "success" {
			t.Errorf("Expected status 'success' after ignoring zero-geometry nodes, got '%s'", result.Status)
		}
		if result.MatchRate != 100.0 {
			t.Errorf("Expected match_rate 100%% for remaining node, got %.1f%%", result.MatchRate)
		}
		if result.IgnoredCount != 4 {
			t.Errorf("Expected IgnoredCount=4 (hidden nodes on both sides), got %d", result.IgnoredCount)
		}
		if result.ZeroGeometryWarning != "" {
			t.Errorf("Expected no ZeroGeometryWarning after ignoring zero-geometry majority, got %q", result.ZeroGeometryWarning)
		}
	})

	t.Run("region_ignored_zero_geometry_no_warning", func(t *testing.T) {
		// ignore_region でゼロ幾何ノードを除外した場合も警告しない。
		figmaJSON := `[
			{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
			{"id":"2","name":"hidden-1","x":10,"y":10,"w":0,"h":0},
			{"id":"3","name":"hidden-2","x":20,"y":20,"w":0,"h":0}
		]`
		webJSON := `[
			{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
			{"selector":".hidden-1","x":10,"y":10,"w":0,"h":0},
			{"selector":".hidden-2","x":20,"y":20,"w":0,"h":0}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, []Region{{X: 0, Y: 0, W: 100, H: 100}})
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 4 {
			t.Errorf("Expected IgnoredCount=4 (hidden nodes on both sides), got %d", result.IgnoredCount)
		}
		if result.ZeroGeometryWarning != "" {
			t.Errorf("Expected no ZeroGeometryWarning after region-excluding zero-geometry majority, got %q", result.ZeroGeometryWarning)
		}
	})

	t.Run("all_zero_geometry_ignored_no_warning_skipped", func(t *testing.T) {
		// 全件を ignore_nodes で除外した場合は skipped となり、警告は出ない。
		figmaJSON := `[{"id":"1","name":"hidden","x":0,"y":0,"w":0,"h":0}]`
		webJSON := `[{"selector":".hidden","x":0,"y":0,"w":0,"h":0}]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{"hidden"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.Status != "skipped" {
			t.Errorf("Expected status 'skipped' when all nodes are ignored, got '%s'", result.Status)
		}
		if result.ZeroGeometryWarning != "" {
			t.Errorf("Expected no ZeroGeometryWarning when all zero-geometry nodes are ignored, got %q", result.ZeroGeometryWarning)
		}
	})
}

func TestLayoutTree_ZeroGeometryNodes(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	t.Run("counts_zero_geometry_and_notes_details_without_changing_status", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"Card","x":0,"y":0,"w":400,"h":300},
			{"id":"2","name":"Button","x":100,"y":100,"w":200,"h":50,"parent":"1"}
		]`
		webJSON := `[
			{"selector":"#card","x":0,"y":0,"w":400,"h":300},
			{"selector":"#card .btn","x":0,"y":0,"w":0,"h":0,"parent":"#card"}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.ZeroGeometryNodes != 1 {
			t.Errorf("Expected ZeroGeometryNodes=1, got %d", result.ZeroGeometryNodes)
		}
		if result.Status != "mismatch" {
			t.Errorf("Expected status 'mismatch', got '%s'", result.Status)
		}
		if result.MatchRate != 50.0 {
			t.Errorf("Expected match_rate 50.0%% (unchanged), got %.1f%%", result.MatchRate)
		}
		found := false
		for _, d := range result.Details {
			if strings.Contains(d, "1 node(s) have zero width/height") && strings.Contains(d, "ignore_nodes") {
				found = true
			}
		}
		if !found {
			t.Errorf("Expected zero geometry note in details, got %v", result.Details)
		}
	})

	t.Run("ignored_zero_geometry_nodes_not_counted", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
			{"id":"2","name":"hidden","x":10,"y":10,"w":0,"h":0}
		]`
		webJSON := `[
			{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
			{"selector":".hidden","x":10,"y":10,"w":0,"h":0}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{"hidden"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.ZeroGeometryNodes != 0 {
			t.Errorf("Expected ZeroGeometryNodes=0 after ignoring zero-geometry nodes, got %d", result.ZeroGeometryNodes)
		}
		for _, d := range result.Details {
			if strings.Contains(d, "zero width/height") {
				t.Errorf("Expected no zero geometry note when all zero-geometry nodes are ignored, got %q", d)
			}
		}
	})

	t.Run("no_zero_geometry_has_no_note", func(t *testing.T) {
		figmaJSON := `[{"id":"1","name":"Card","x":0,"y":0,"w":400,"h":300}]`
		webJSON := `[{"selector":"#card","x":0,"y":0,"w":400,"h":300}]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.ZeroGeometryNodes != 0 {
			t.Errorf("Expected ZeroGeometryNodes=0, got %d", result.ZeroGeometryNodes)
		}
		for _, d := range result.Details {
			if strings.Contains(d, "zero width/height") {
				t.Errorf("Expected no zero geometry note, got %q", d)
			}
		}
	})
}

// TestLayoutTree_RequiredFieldsValidation verifies that layout_tree input
// rejects missing required keys and empty identifiers as input errors, while
// allowing an explicit geometric 0.
func TestLayoutTree_RequiredFieldsValidation(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	validFigma := `[{"id":"1","name":"Card","x":0,"y":0,"w":100,"h":50}]`
	validWeb := `[{"selector":"#card","x":0,"y":0,"w":100,"h":50}]`

	tests := []struct {
		name      string
		figmaJSON string
		webJSON   string
		wantSub   []string
		notSub    []string
	}{
		{
			name:      "figma_missing_w",
			figmaJSON: `[{"id":"1","name":"Card","x":0,"y":0,"h":50},{"id":"2","name":"Title","x":0,"y":0,"w":100,"h":20}]`,
			webJSON:   validWeb,
			wantSub:   []string{"Figma layout node at index 0 is missing required field 'w'"},
			notSub:    []string{"rename it to"},
		},
		{
			name:      "figma_missing_coords",
			figmaJSON: `[{"id":"1","name":"Card"}]`,
			webJSON:   validWeb,
			wantSub:   []string{"Figma layout node at index 0 is missing required field 'x'"},
		},
		{
			name:      "web_missing_h",
			figmaJSON: validFigma,
			webJSON:   `[{"selector":"#card","x":0,"y":0,"w":100},{"selector":"#title","x":0,"y":0,"w":80,"h":20}]`,
			wantSub:   []string{"Web layout node at index 0 is missing required field 'h'"},
		},
		{
			name:      "width_height_keys_rejected",
			figmaJSON: `[{"id":"1","name":"header","x":0,"y":0,"width":1000,"height":100}]`,
			webJSON:   validWeb,
			wantSub:   []string{"Figma layout node at index 0 is missing required field 'w' (found 'width'; rename it to 'w')"},
		},
		{
			name:      "web_width_height_keys_hint",
			figmaJSON: validFigma,
			webJSON:   `[{"selector":"#card","x":0,"y":0,"width":100,"height":50}]`,
			wantSub:   []string{"Web layout node at index 0 is missing required field 'w' (found 'width'; rename it to 'w')"},
		},
		{
			name:      "web_height_key_hint",
			figmaJSON: validFigma,
			webJSON:   `[{"selector":"#card","x":0,"y":0,"w":100,"height":50}]`,
			wantSub:   []string{"Web layout node at index 0 is missing required field 'h' (found 'height'; rename it to 'h')"},
		},
		{
			name:      "web_id_instead_of_selector_hint",
			figmaJSON: validFigma,
			webJSON:   `[{"id":"#card","x":0,"y":0,"w":100,"h":50}]`,
			wantSub:   []string{"Web layout node at index 0 is missing required field 'selector' (found 'id'; rename it to 'selector')"},
		},
		{
			name:      "figma_null_x",
			figmaJSON: `[{"id":"1","name":"a","x":null,"y":0,"w":10,"h":10}]`,
			webJSON:   validWeb,
			wantSub:   []string{"Figma layout node at index 0 has non-numeric value for 'x' (got null); geometry keys must be JSON numbers"},
		},
		{
			name:      "web_null_w",
			figmaJSON: validFigma,
			webJSON:   `[{"selector":".a","x":0,"y":0,"w":null,"h":null}]`,
			wantSub:   []string{"Web layout node at index 0 has non-numeric value for 'w' (got null); geometry keys must be JSON numbers"},
		},
		{
			name:      "web_string_w",
			figmaJSON: validFigma,
			webJSON:   `[{"selector":".a","x":0,"y":0,"w":"10","h":10}]`,
			wantSub:   []string{"web_layout field 'w' has the wrong JSON type (got string)"},
			notSub:    []string{"cannot unmarshal"},
		},
		{
			name:      "figma_empty_id",
			figmaJSON: `[{"id":"","name":"Card","x":0,"y":0,"w":100,"h":50}]`,
			webJSON:   validWeb,
			wantSub:   []string{"Figma layout node at index 0 has empty required field 'id'"},
		},
		{
			name:      "figma_empty_name",
			figmaJSON: `[{"id":"1","name":"","x":0,"y":0,"w":100,"h":50}]`,
			webJSON:   validWeb,
			wantSub:   []string{"Figma layout node at index 0 has empty required field 'name'"},
		},
		{
			name:      "web_empty_selector",
			figmaJSON: validFigma,
			webJSON:   `[{"selector":"","x":0,"y":0,"w":100,"h":50}]`,
			wantSub:   []string{"Web layout node at index 0 has empty required field 'selector'"},
		},
		{
			name:      "figma_missing_id_key",
			figmaJSON: `[{"name":"Card","x":0,"y":0,"w":100,"h":50}]`,
			webJSON:   validWeb,
			wantSub:   []string{"Figma layout node at index 0 is missing required field 'id'"},
		},
		{
			name:      "web_missing_selector_key",
			figmaJSON: validFigma,
			webJSON:   `[{"x":0,"y":0,"w":100,"h":50}]`,
			wantSub:   []string{"Web layout node at index 0 is missing required field 'selector'"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CompareLayoutTrees(tc.figmaJSON, tc.webJSON, tolerance, tolerance, passRate, nil, false, nil)
			if err == nil {
				t.Fatal("expected input error for invalid layout node fields")
			}
			got := err.Error()
			for _, sub := range tc.wantSub {
				if !strings.Contains(got, sub) {
					t.Errorf("error %q should contain %q", got, sub)
				}
			}
			for _, sub := range tc.notSub {
				if strings.Contains(got, sub) {
					t.Errorf("error %q should not contain %q", got, sub)
				}
			}
		})
	}

	t.Run("explicit_zero_geometry_allowed", func(t *testing.T) {
		figmaJSON := `[{"id":"1","name":"Collapsed","x":0,"y":0,"w":0,"h":0}]`
		webJSON := `[{"selector":".collapsed","x":0,"y":0,"w":0,"h":0}]`
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("explicit 0 geometry must remain valid: %v", err)
		}
		if result.Status != "success" {
			t.Errorf("expected success for matching collapsed nodes, got %s", result.Status)
		}
	})
}

// TestLayoutTree_DuplicateIdentifiers verifies that repeated Figma id /
// Web selector values are listed in DuplicateIdentifiers without changing
// first-wins parent resolution or match_rate / status.
func TestLayoutTree_DuplicateIdentifiers(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	t.Run("duplicate_figma_id_reported_match_rate_unchanged", func(t *testing.T) {
		// 先勝ち: parent "1" は最初の header（1000x100）を使う。
		// 2 件目の同 id は親として使われないが、比較対象としては残る。
		figmaDup := `[
			{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
			{"id":"1","name":"header-dup","x":500,"y":500,"w":10,"h":10},
			{"id":"2","name":"logo","x":10,"y":10,"w":100,"h":80,"parent":"1"}
		]`
		webJSON := `[
			{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
			{"selector":".logo","x":10,"y":10,"w":100,"h":80,"parent":"#header"},
			{"selector":".orphan","x":500,"y":500,"w":10,"h":10}
		]`
		// 対照: 重複 id をユニークな id に置き換えただけ（幾何・順序は同じ）。
		figmaUnique := `[
			{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
			{"id":"1b","name":"header-dup","x":500,"y":500,"w":10,"h":10},
			{"id":"2","name":"logo","x":10,"y":10,"w":100,"h":80,"parent":"1"}
		]`

		dup, err := CompareLayoutTrees(figmaDup, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees (dup) failed: %v", err)
		}
		unique, err := CompareLayoutTrees(figmaUnique, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees (unique) failed: %v", err)
		}
		if len(dup.DuplicateIdentifiers) != 1 || dup.DuplicateIdentifiers[0] != "Figma: '1'" {
			t.Errorf("Expected duplicate_node_identifiers=[Figma: '1'], got %v", dup.DuplicateIdentifiers)
		}
		if len(unique.DuplicateIdentifiers) != 0 {
			t.Errorf("Expected no duplicate_node_identifiers for unique ids, got %v", unique.DuplicateIdentifiers)
		}
		// Issue #1041: 接頭辞なし Figma id 一覧 duplicate_ids。
		if len(dup.DuplicateIDs) != 1 || dup.DuplicateIDs[0] != "1" {
			t.Errorf("Expected duplicate_ids=[1], got %v", dup.DuplicateIDs)
		}
		if len(unique.DuplicateIDs) != 0 || len(dup.DuplicateSelectors) != 0 {
			t.Errorf("Expected empty duplicate_ids/duplicate_selectors (unique=%v dupSelectors=%v)", unique.DuplicateIDs, dup.DuplicateSelectors)
		}
		if dup.MatchRate != unique.MatchRate {
			t.Errorf("Expected match_rate unchanged by duplicate warning (dup=%.2f unique=%.2f)", dup.MatchRate, unique.MatchRate)
		}
		if dup.Status != unique.Status {
			t.Errorf("Expected status unchanged (dup=%s unique=%s)", dup.Status, unique.Status)
		}
	})

	t.Run("duplicate_web_selector_reported_match_rate_unchanged", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
			{"id":"2","name":"logo","x":10,"y":10,"w":100,"h":80,"parent":"1"},
			{"id":"3","name":"orphan","x":500,"y":500,"w":10,"h":10}
		]`
		webDup := `[
			{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
			{"selector":"#header","x":500,"y":500,"w":10,"h":10},
			{"selector":".logo","x":10,"y":10,"w":100,"h":80,"parent":"#header"}
		]`
		webUnique := `[
			{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
			{"selector":"#header-dup","x":500,"y":500,"w":10,"h":10},
			{"selector":".logo","x":10,"y":10,"w":100,"h":80,"parent":"#header"}
		]`

		dup, err := CompareLayoutTrees(figmaJSON, webDup, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees (dup) failed: %v", err)
		}
		unique, err := CompareLayoutTrees(figmaJSON, webUnique, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees (unique) failed: %v", err)
		}
		if len(dup.DuplicateIdentifiers) != 1 || dup.DuplicateIdentifiers[0] != "Web: '#header'" {
			t.Errorf("Expected duplicate_node_identifiers=[Web: '#header'], got %v", dup.DuplicateIdentifiers)
		}
		if len(unique.DuplicateIdentifiers) != 0 {
			t.Errorf("Expected no duplicate_node_identifiers for unique selectors, got %v", unique.DuplicateIdentifiers)
		}
		if len(dup.DuplicateWebSelectors) != 1 || dup.DuplicateWebSelectors[0] != "#header" {
			t.Errorf("Expected duplicate_web_selectors=[#header], got %v", dup.DuplicateWebSelectors)
		}
		if len(unique.DuplicateWebSelectors) != 0 {
			t.Errorf("Expected no duplicate_web_selectors for unique selectors, got %v", unique.DuplicateWebSelectors)
		}
		// Issue #1041: duplicate_selectors は duplicate_web_selectors と同じ内容。
		if len(dup.DuplicateSelectors) != 1 || dup.DuplicateSelectors[0] != "#header" {
			t.Errorf("Expected duplicate_selectors=[#header], got %v", dup.DuplicateSelectors)
		}
		if len(unique.DuplicateSelectors) != 0 || len(dup.DuplicateIDs) != 0 {
			t.Errorf("Expected empty duplicate_selectors/duplicate_ids (unique=%v dupIDs=%v)", unique.DuplicateSelectors, dup.DuplicateIDs)
		}
		// Issue #1079: 要約行に重複件数と先勝ち解決を注記し、重複が無ければ付けない。
		const note = "1 selector(s) appear more than once; parent resolution uses the first occurrence."
		if len(dup.Details) == 0 || !strings.HasSuffix(dup.Details[0], " "+note) {
			t.Errorf("Expected summary to end with %q, got %v", note, dup.Details)
		}
		if len(unique.Details) == 0 || strings.Contains(unique.Details[0], "appear more than once") {
			t.Errorf("Expected no duplicate note for unique selectors, got %v", unique.Details)
		}
		if dup.MatchRate != unique.MatchRate {
			t.Errorf("Expected match_rate unchanged by duplicate warning (dup=%.2f unique=%.2f)", dup.MatchRate, unique.MatchRate)
		}
		if dup.Status != unique.Status {
			t.Errorf("Expected status unchanged (dup=%s unique=%s)", dup.Status, unique.Status)
		}
	})

	t.Run("both_sides_and_triplicate_deduped", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"a","x":0,"y":0,"w":50,"h":50},
			{"id":"1","name":"b","x":0,"y":0,"w":50,"h":50},
			{"id":"1","name":"c","x":0,"y":0,"w":50,"h":50}
		]`
		webJSON := `[
			{"selector":".x","x":0,"y":0,"w":50,"h":50},
			{"selector":".x","x":0,"y":0,"w":50,"h":50}
		]`
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if len(result.DuplicateIdentifiers) != 2 ||
			result.DuplicateIdentifiers[0] != "Figma: '1'" ||
			result.DuplicateIdentifiers[1] != "Web: '.x'" {
			t.Errorf("Expected [Figma: '1' Web: '.x'], got %v", result.DuplicateIdentifiers)
		}
		// 接頭辞なしの Web selector だけを 1 回ずつ返す（重複しても 1 件）。
		if len(result.DuplicateWebSelectors) != 1 || result.DuplicateWebSelectors[0] != ".x" {
			t.Errorf("Expected duplicate_web_selectors=[.x], got %v", result.DuplicateWebSelectors)
		}
		if len(result.DuplicateIDs) != 1 || result.DuplicateIDs[0] != "1" ||
			len(result.DuplicateSelectors) != 1 || result.DuplicateSelectors[0] != ".x" {
			t.Errorf("Expected duplicate_ids=[1] duplicate_selectors=[.x], got ids=%v selectors=%v", result.DuplicateIDs, result.DuplicateSelectors)
		}
	})

	t.Run("duplicate_web_selectors_first_appearance_order", func(t *testing.T) {
		// 初出順（.card -> .row）で列挙し、再出現では重複させない。
		figmaJSON := `[{"id":"1","name":"a","x":0,"y":0,"w":50,"h":50}]`
		webJSON := `[
			{"selector":".card","x":0,"y":0,"w":50,"h":50},
			{"selector":".row","x":0,"y":0,"w":50,"h":50},
			{"selector":".card","x":0,"y":0,"w":50,"h":50},
			{"selector":".row","x":0,"y":0,"w":50,"h":50}
		]`
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if len(result.DuplicateWebSelectors) != 2 ||
			result.DuplicateWebSelectors[0] != ".card" ||
			result.DuplicateWebSelectors[1] != ".row" {
			t.Errorf("Expected duplicate_web_selectors=[.card .row], got %v", result.DuplicateWebSelectors)
		}
		if !strings.Contains(result.Details[0], " 2 selector(s) appear more than once; parent resolution uses the first occurrence.") {
			t.Errorf("Expected summary to count 2 duplicate selectors, got %q", result.Details[0])
		}
	})

	t.Run("duplicate_in_ignored_nodes_still_reported", func(t *testing.T) {
		// 親参照インデックスと同じく ignore 前の元リストで数えるため、
		// 除外された selector の重複も報告する（曖昧な親解決は残るため）。
		figmaJSON := `[{"id":"1","name":"a","x":0,"y":0,"w":50,"h":50}]`
		webJSON := `[
			{"selector":".ad","x":0,"y":0,"w":50,"h":50},
			{"selector":".ad","x":10,"y":10,"w":50,"h":50}
		]`
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{".ad"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if len(result.DuplicateWebSelectors) != 1 || result.DuplicateWebSelectors[0] != ".ad" {
			t.Errorf("Expected duplicate_web_selectors=[.ad] after ignore, got %v", result.DuplicateWebSelectors)
		}
	})
}

// TestLayoutTree_UnresolvedParentRefs verifies that a non-empty parent that
// matches no id / selector is reported in UnresolvedParentRefs without
// changing match status (still falls back to absolute coordinates).
func TestLayoutTree_UnresolvedParentRefs(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	t.Run("missing_parent_id_reported_status_unchanged", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
			{"id":"2","name":"logo","x":10,"y":10,"w":100,"h":80,"parent":"999"}
		]`
		webJSON := `[
			{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
			{"selector":".logo","x":10,"y":10,"w":100,"h":80,"parent":".foo"}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.Status != "success" {
			t.Errorf("Expected status 'success' (non-destructive fallback), got '%s' rate=%.1f%%", result.Status, result.MatchRate)
		}
		if result.MatchRate != 100.0 {
			t.Errorf("Expected match rate 100%% with absolute-coordinate fallback, got %.1f%%", result.MatchRate)
		}
		if len(result.UnresolvedParentRefs) != 2 || result.UnresolvedParentRefs[0] != "Figma: '999'" || result.UnresolvedParentRefs[1] != "Web: '.foo'" {
			t.Errorf("Expected unresolved_parent_refs=[Figma: '999' Web: '.foo'], got %v", result.UnresolvedParentRefs)
		}
	})

	t.Run("resolved_parent_not_reported", func(t *testing.T) {
		figmaJSON := `[
			{"id":"1","name":"header","x":0,"y":0,"w":1000,"h":100},
			{"id":"2","name":"logo","x":10,"y":10,"w":100,"h":80,"parent":"1"}
		]`
		webJSON := `[
			{"selector":"#header","x":0,"y":0,"w":1000,"h":100},
			{"selector":".logo","x":10,"y":10,"w":100,"h":80,"parent":"#header"}
		]`

		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if len(result.UnresolvedParentRefs) != 0 {
			t.Errorf("Expected no unresolved_parent_refs for valid parents, got %v", result.UnresolvedParentRefs)
		}
	})
}

// TestLayoutTree_SelfReferentialParentNoFalseMatch verifies that a node whose
// parent is its own id / selector is treated as having no parent. Self-parent
// would otherwise yield relative coords (0,0,1,1) on both sides, so nodes at
// completely different positions/sizes would match with diff=0.
func TestLayoutTree_SelfReferentialParentNoFalseMatch(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	figmaJSON := `[{"id":"1","name":"A","x":0,"y":0,"w":100,"h":100,"parent":"1"}]`
	webJSON := `[{"selector":"A","x":900,"y":900,"w":400,"h":400,"parent":"A"}]`

	result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
	if err != nil {
		t.Fatalf("CompareLayoutTrees failed: %v", err)
	}
	if result.MatchedNodes != 0 {
		t.Errorf("Expected 0 matched nodes (self-parent must not inflate to (0,0,1,1)), got %d (matchRate=%.1f%%)", result.MatchedNodes, result.MatchRate)
	}
	if result.MatchRate >= 100.0 {
		t.Errorf("Expected match rate < 100%% for geometrically different self-referential nodes, got %.1f%%", result.MatchRate)
	}
	if result.Status == "success" {
		t.Errorf("Expected status not 'success' (false match), got '%s' (matchRate=%.1f%%)", result.Status, result.MatchRate)
	}
	// 自己参照は相対化不能のため unresolved_parent_refs にも載せる（誤用検出）。
	if len(result.UnresolvedParentRefs) != 2 ||
		result.UnresolvedParentRefs[0] != "Figma: '1'" ||
		result.UnresolvedParentRefs[1] != "Web: 'A'" {
		t.Errorf("Expected unresolved_parent_refs=[Figma: '1' Web: 'A'], got %v", result.UnresolvedParentRefs)
	}
}

// TestLayoutTree_NegativeWidthHeightIsError verifies that a node with negative
// w or h is rejected as an input error after parse. Zero size remains valid
// (collapsed nodes). The error must name the Figma node or Web selector.
func TestLayoutTree_NegativeWidthHeightIsError(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	validFigma := `[{"id":"1","name":"A","x":0,"y":0,"w":100,"h":100}]`
	validWeb := `[{"selector":".root","x":0,"y":0,"w":100,"h":100}]`

	tests := []struct {
		name      string
		figmaJSON string
		webJSON   string
		wantSub   []string
	}{
		{
			name:      "figma_negative_w",
			figmaJSON: `[{"id":"1","name":"Hero","x":0,"y":0,"w":-50,"h":100}]`,
			webJSON:   validWeb,
			wantSub:   []string{"Figma node", "Hero", "negative"},
		},
		{
			name:      "figma_negative_h",
			figmaJSON: `[{"id":"1","name":"Hero","x":0,"y":0,"w":100,"h":-1}]`,
			webJSON:   validWeb,
			wantSub:   []string{"Figma node", "Hero", "negative"},
		},
		{
			name:      "web_negative_w",
			figmaJSON: validFigma,
			webJSON:   `[{"selector":".banner","x":0,"y":0,"w":-50,"h":100}]`,
			wantSub:   []string{"Web node", ".banner", "negative"},
		},
		{
			name:      "web_negative_h",
			figmaJSON: validFigma,
			webJSON:   `[{"selector":".banner","x":0,"y":0,"w":100,"h":-8}]`,
			wantSub:   []string{"Web node", ".banner", "negative"},
		},
		{
			// Issue #1713: x+w が +Inf にオーバーフローする Web 座標は、
			// 距離計算が Inf になって「Web side has fewer elements」と誤診せず入力エラーにする。
			name:      "web_non_finite_overflow",
			figmaJSON: `[{"id":"1","name":"a","x":0,"y":0,"w":10,"h":10}]`,
			webJSON:   `[{"selector":"#a","x":1e308,"y":0,"w":1e308,"h":10}]`,
			wantSub:   []string{"Web node", "#a", "non-finite", "1e+308"},
		},
		{
			name:      "figma_non_finite_overflow",
			figmaJSON: `[{"id":"1","name":"a","x":1e308,"y":0,"w":1e308,"h":10}]`,
			webJSON:   validWeb,
			wantSub:   []string{"Figma node", "a", "non-finite", "1e+308"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CompareLayoutTrees(tc.figmaJSON, tc.webJSON, tolerance, tolerance, passRate, nil, false, nil)
			if err == nil {
				t.Fatal("expected input error for negative width/height")
			}
			got := err.Error()
			for _, sub := range tc.wantSub {
				if !strings.Contains(got, sub) {
					t.Errorf("error %q should contain %q", got, sub)
				}
			}
		})
	}

	t.Run("zero_size_allowed", func(t *testing.T) {
		figmaJSON := `[{"id":"1","name":"Collapsed","x":0,"y":0,"w":0,"h":0}]`
		webJSON := `[{"selector":".collapsed","x":0,"y":0,"w":0,"h":0}]`
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("zero w/h must remain valid: %v", err)
		}
		if result.Status != "success" {
			t.Errorf("expected success for matching collapsed nodes, got %s", result.Status)
		}
	})
}

// TestLayoutTree_NullArrayElementIsError verifies that a JSON null inside
// figma_layout / web_layout is rejected as a parse error instead of becoming
// a zero-value node (empty id/selector, w/h=0) that silently skews match rate.
func TestLayoutTree_NullArrayElementIsError(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	validFigma := `[{"id":"1","name":"A","x":0,"y":0,"w":100,"h":100}]`
	validWeb := `[{"selector":"A","x":0,"y":0,"w":100,"h":100}]`

	t.Run("figma_null", func(t *testing.T) {
		_, err := CompareLayoutTrees(`[{"id":"1","name":"A","x":0,"y":0,"w":100,"h":100},null]`, validWeb, tolerance, tolerance, passRate, nil, false, nil)
		if err == nil {
			t.Fatal("expected parse error for null Figma array element")
		}
		got := err.Error()
		if !strings.Contains(got, "failed to parse Figma layout JSON") {
			t.Errorf("error %q should mention Figma layout JSON", got)
		}
		if !strings.Contains(got, "element at index 1 is null") {
			t.Errorf("error %q should name the null index", got)
		}
	})

	t.Run("web_null", func(t *testing.T) {
		_, err := CompareLayoutTrees(validFigma, `[null,{"selector":"A","x":0,"y":0,"w":100,"h":100}]`, tolerance, tolerance, passRate, nil, false, nil)
		if err == nil {
			t.Fatal("expected parse error for null Web array element")
		}
		got := err.Error()
		if !strings.Contains(got, "failed to parse Web layout JSON") {
			t.Errorf("error %q should mention Web layout JSON", got)
		}
		if !strings.Contains(got, "element at index 0 is null") {
			t.Errorf("error %q should name the null index", got)
		}
	})
}

// TestLayoutTree_TypeMismatchIncludesElementIndex verifies that a type error
// on one node in a multi-element layout names the failing array index.
func TestLayoutTree_TypeMismatchIncludesElementIndex(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	validFigma := `[{"id":"1","name":"A","x":0,"y":0,"w":100,"h":100},{"id":"2","name":"B","x":0,"y":100,"w":50,"h":50}]`
	validWeb := `[{"selector":"A","x":0,"y":0,"w":100,"h":100},{"selector":"B","x":0,"y":100,"w":50,"h":50}]`

	t.Run("figma_w_string", func(t *testing.T) {
		_, err := CompareLayoutTrees(
			`[{"id":"1","name":"A","x":0,"y":0,"w":100,"h":100},{"id":"2","name":"B","x":0,"y":100,"w":"50","h":50}]`,
			validWeb, tolerance, tolerance, passRate, nil, false, nil)
		if err == nil {
			t.Fatal("expected parse error for Figma w type mismatch")
		}
		got := err.Error()
		if !strings.Contains(got, "failed to parse Figma layout JSON at element 1") {
			t.Errorf("error %q should include Figma element index 1", got)
		}
		for _, want := range []string{"figma_layout field 'w' has the wrong JSON type (got string)", "pass 'w' as a JSON number"} {
			if !strings.Contains(got, want) {
				t.Errorf("error %q should contain %q", got, want)
			}
		}
		for _, internal := range []string{"cannot unmarshal", "FigmaNode", "WebNode", "comparator.", "float64"} {
			if strings.Contains(got, internal) {
				t.Errorf("error %q should not expose %q", got, internal)
			}
		}
	})

	t.Run("web_w_string", func(t *testing.T) {
		_, err := CompareLayoutTrees(validFigma,
			`[{"selector":"A","x":0,"y":0,"w":100,"h":100},{"selector":"B","x":0,"y":100,"w":"50","h":50}]`,
			tolerance, tolerance, passRate, nil, false, nil)
		if err == nil {
			t.Fatal("expected parse error for Web w type mismatch")
		}
		got := err.Error()
		if !strings.Contains(got, "failed to parse Web layout JSON at element 1") {
			t.Errorf("error %q should include Web element index 1", got)
		}
		for _, want := range []string{"web_layout field 'w' has the wrong JSON type (got string)", "pass 'w' as a JSON number"} {
			if !strings.Contains(got, want) {
				t.Errorf("error %q should contain %q", got, want)
			}
		}
		for _, internal := range []string{"cannot unmarshal", "FigmaNode", "WebNode", "comparator.", "float64"} {
			if strings.Contains(got, internal) {
				t.Errorf("error %q should not expose %q", got, internal)
			}
		}
	})

	t.Run("web_selector_number", func(t *testing.T) {
		_, err := CompareLayoutTrees(validFigma,
			`[{"selector":123,"x":0,"y":0,"w":100,"h":100}]`,
			tolerance, tolerance, passRate, nil, false, nil)
		if err == nil {
			t.Fatal("expected parse error for Web selector type mismatch")
		}
		got := err.Error()
		for _, want := range []string{
			"failed to parse Web layout JSON at element 0",
			"web_layout field 'selector' has the wrong JSON type (got number)",
			"pass 'selector' as a JSON string",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("error %q should contain %q", got, want)
			}
		}
		for _, internal := range []string{"cannot unmarshal", "WebNode", "comparator."} {
			if strings.Contains(got, internal) {
				t.Errorf("error %q should not expose %q", got, internal)
			}
		}
	})

	t.Run("figma_x_bool", func(t *testing.T) {
		_, err := CompareLayoutTrees(
			`[{"id":"1","name":"A","x":true,"y":0,"w":100,"h":100}]`,
			validWeb, tolerance, tolerance, passRate, nil, false, nil)
		if err == nil {
			t.Fatal("expected parse error for Figma x type mismatch")
		}
		got := err.Error()
		for _, want := range []string{
			"failed to parse Figma layout JSON at element 0",
			"figma_layout field 'x' has the wrong JSON type (got bool)",
			"pass 'x' as a JSON number",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("error %q should contain %q", got, want)
			}
		}
		for _, internal := range []string{"cannot unmarshal", "FigmaNode", "comparator."} {
			if strings.Contains(got, internal) {
				t.Errorf("error %q should not expose %q", got, internal)
			}
		}
	})
}

// TestLayoutFieldTypeError_UnknownGoType は、ノード構造体に無い Go 型の
// UnmarshalTypeError でも Go 型名を出さず、フィールド名と実際の JSON 型だけを伝える。
func TestLayoutFieldTypeError_UnknownGoType(t *testing.T) {
	got := layoutFieldTypeError("web_layout", &json.UnmarshalTypeError{
		Value:  "bool",
		Type:   reflect.TypeOf(0),
		Struct: "WebNode",
		Field:  "w",
	}).Error()
	want := "web_layout field 'w' has the wrong JSON type (got bool); pass 'w' with its expected JSON type"
	if got != want {
		t.Errorf("layoutFieldTypeError = %q, want %q", got, want)
	}
	if strings.Contains(got, "WebNode") || strings.Contains(got, "int") {
		t.Errorf("error %q should not expose Go type names", got)
	}
}

// TestLayoutTree_ShapeMismatchGuidesArrayFormat verifies that a payload whose
// JSON shape is wrong (not an array, or an element that is not an object) is
// reported with an array/object hint and without a Go type name such as
// []json.RawMessage or comparator.FigmaNode, so an MCP client agent can retry
// by itself (Issue #835).
func TestLayoutTree_ShapeMismatchGuidesArrayFormat(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	validFigma := `[{"id":"1","name":"A","x":0,"y":0,"w":100,"h":100}]`
	validWeb := `[{"selector":"A","x":0,"y":0,"w":100,"h":100}]`

	cases := []struct {
		name       string
		figma      string
		web        string
		wantSubstr []string
	}{
		{
			name:  "figma_payload_not_array",
			figma: `123`,
			web:   validWeb,
			wantSubstr: []string{
				"figma_layout must be a JSON array of node objects",
				"pass the nodes as an array, e.g. [{\"id\"",
			},
		},
		{
			name:  "web_payload_not_array",
			figma: validFigma,
			web:   `"abc"`,
			wantSubstr: []string{
				"web_layout must be a JSON array of node objects",
				"pass the nodes as an array, e.g. [{\"selector\"",
			},
		},
		{
			name:  "figma_payload_null",
			figma: `null`,
			web:   validWeb,
			wantSubstr: []string{
				"figma_layout must be a JSON array of node objects (got null)",
				"pass the nodes as an array, e.g. [{\"id\"",
			},
		},
		{
			name:  "web_payload_null_with_bom_and_spaces",
			figma: validFigma,
			web:   "\uFEFF  null \n",
			wantSubstr: []string{
				"web_layout must be a JSON array of node objects (got null)",
				"pass the nodes as an array, e.g. [{\"selector\"",
			},
		},
		{
			name:  "figma_element_not_object",
			figma: `[{"id":"1","name":"A","x":0,"y":0,"w":100,"h":100},42]`,
			web:   validWeb,
			wantSubstr: []string{
				"failed to parse Figma layout JSON at element 1",
				"figma_layout element at index 1 must be a JSON object",
			},
		},
		{
			name:  "web_element_not_object",
			figma: validFigma,
			web:   `[1]`,
			wantSubstr: []string{
				"failed to parse Web layout JSON at element 0",
				"web_layout element at index 0 must be a JSON object",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CompareLayoutTrees(tc.figma, tc.web, tolerance, tolerance, passRate, nil, false, nil)
			if err == nil {
				t.Fatal("expected a shape error")
			}
			got := err.Error()
			for _, want := range tc.wantSubstr {
				if !strings.Contains(got, want) {
					t.Errorf("error %q should contain %q", got, want)
				}
			}
			for _, internal := range []string{"cannot unmarshal", "comparator.", "[]json.RawMessage"} {
				if strings.Contains(got, internal) {
					t.Errorf("error %q should not expose %q", got, internal)
				}
			}
		})
	}

	// 要素内フィールドの型誤りは形状エラーではなくキー値の誤りとして、
	// フィールド名と期待する JSON 型を示す（Go 内部型名は出さない）。
	t.Run("field_type_mismatch_guided", func(t *testing.T) {
		_, err := CompareLayoutTrees(
			`[{"id":"1","name":"A","x":0,"y":0,"w":"100","h":100}]`,
			validWeb, tolerance, tolerance, passRate, nil, false, nil)
		if err == nil {
			t.Fatal("expected a field type error")
		}
		got := err.Error()
		for _, want := range []string{
			"failed to parse Figma layout JSON at element 0",
			"figma_layout field 'w' has the wrong JSON type (got string)",
			"pass 'w' as a JSON number",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("error %q should contain %q", got, want)
			}
		}
		if strings.Contains(got, "must be a JSON array of node objects") {
			t.Errorf("field-level error %q must not be reported as a shape error", got)
		}
		for _, internal := range []string{"cannot unmarshal", "FigmaNode", "comparator.", "float64"} {
			if strings.Contains(got, internal) {
				t.Errorf("error %q should not expose %q", got, internal)
			}
		}
	})
}

// TestLayoutTree_UTF8BOMStripped verifies that a leading UTF-8 BOM (U+FEFF)
// on either JSON input is stripped before Unmarshal, so BOM-prefixed payloads
// parse the same as BOM-less ones. Editors and tools such as PowerShell often
// emit UTF-8 with BOM; without stripping, json.Unmarshal fails with
// `invalid character 'ï' looking for beginning of value`.
func TestLayoutTree_UTF8BOMStripped(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	figmaJSON := `[{"id":"1","name":"A","x":0,"y":0,"w":100,"h":100}]`
	webJSON := `[{"selector":"A","x":0,"y":0,"w":100,"h":100}]`

	t.Run("without_bom", func(t *testing.T) {
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.Status != "success" || result.MatchedNodes != 1 {
			t.Errorf("Expected success with 1 matched node, got status=%s matched=%d", result.Status, result.MatchedNodes)
		}
	})

	t.Run("with_bom", func(t *testing.T) {
		result, err := CompareLayoutTrees("\uFEFF"+figmaJSON, "\uFEFF"+webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed with BOM-prefixed JSON: %v", err)
		}
		if result.Status != "success" || result.MatchedNodes != 1 {
			t.Errorf("Expected success with 1 matched node, got status=%s matched=%d", result.Status, result.MatchedNodes)
		}
	})
}

func TestLimitLayoutTreeDetails(t *testing.T) {
	details := []string{
		"Matched 3 out of 3 layout nodes (required pass rate: 98.00%).",
		"Matched: 'header' ↔ '#header'",
		"Matched: 'logo' ↔ '.logo'",
		"Matched: 'nav' ↔ '.nav'",
	}

	t.Run("max_details_2_truncates_and_omits", func(t *testing.T) {
		got, omitted := LimitLayoutTreeDetails(details, 2)
		if omitted != 1 {
			t.Fatalf("expected 1 omitted detail, got %d", omitted)
		}
		if len(got) != 4 {
			t.Fatalf("expected summary + 2 kept + omit line, got %d: %v", len(got), got)
		}
		if got[0] != details[0] {
			t.Errorf("expected summary first, got %q", got[0])
		}
		if got[1] != details[1] {
			t.Errorf("expected first pair kept, got %q", got[1])
		}
		if got[2] != details[2] {
			t.Errorf("expected second pair kept, got %q", got[2])
		}
		wantOmit := "... and 1 more details omitted (max_details=2)"
		if got[3] != wantOmit {
			t.Errorf("expected omit line %q, got %q", wantOmit, got[3])
		}
	})

	t.Run("max_details_1_keeps_summary_and_one_detail", func(t *testing.T) {
		got, omitted := LimitLayoutTreeDetails(details, 1)
		if omitted != 2 {
			t.Errorf("expected 2 omitted details, got %d", omitted)
		}
		want := []string{details[0], details[1], "... and 2 more details omitted (max_details=1)"}
		if !stringSlicesEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("within_limit_keeps_all", func(t *testing.T) {
		got, omitted := LimitLayoutTreeDetails(details, 3)
		if omitted != 0 {
			t.Errorf("expected 0 omitted details, got %d", omitted)
		}
		if !stringSlicesEqual(got, details) {
			t.Errorf("got %v, want %v", got, details)
		}
	})

	t.Run("unspecified_or_zero_keeps_all", func(t *testing.T) {
		got, omitted := LimitLayoutTreeDetails(details, 0)
		if omitted != 0 {
			t.Errorf("expected 0 omitted details, got %d", omitted)
		}
		if len(got) != len(details) {
			t.Fatalf("expected all %d details, got %d: %v", len(details), len(got), got)
		}
		for i := range details {
			if got[i] != details[i] {
				t.Errorf("details[%d]=%q, want %q", i, got[i], details[i])
			}
		}
	})
}

func TestLimitMatchedPairDetails(t *testing.T) {
	lines := make([]string, 25)
	for i := range lines {
		lines[i] = fmt.Sprintf("Matched: 'n%d' ↔ '.n%d'", i, i)
	}
	t.Run("default_and_explicit_cap_truncate_with_omit_line", func(t *testing.T) {
		got := LimitMatchedPairDetails(lines, DefaultMaxMatchedDetails)
		if len(got) != DefaultMaxMatchedDetails+1 {
			t.Fatalf("expected %d kept + omit line, got %d: %v", DefaultMaxMatchedDetails, len(got), got)
		}
		for i := 0; i < DefaultMaxMatchedDetails; i++ {
			if got[i] != lines[i] {
				t.Errorf("line %d=%q, want %q", i, got[i], lines[i])
			}
		}
		want := "... and 5 more matched pairs omitted (max_matched_details=20)"
		if got[len(got)-1] != want {
			t.Errorf("omit line=%q, want %q", got[len(got)-1], want)
		}
	})
	t.Run("zero_is_unlimited_and_at_cap_unchanged", func(t *testing.T) {
		if got := LimitMatchedPairDetails(lines, 0); len(got) != len(lines) {
			t.Fatalf("max=0 should keep all %d, got %d", len(lines), len(got))
		}
		if got := LimitMatchedPairDetails(lines[:20], 20); len(got) != 20 {
			t.Fatalf("at cap should be unchanged, got %d", len(got))
		}
	})
}

func TestLayoutTree_MatchedPairDetailsCap(t *testing.T) {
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
	countMatched := func(details []string) (matched int, omit string) {
		for _, d := range details {
			if strings.HasPrefix(d, "Matched:") {
				matched++
			}
			if strings.Contains(d, "more matched pairs omitted") {
				omit = d
			}
		}
		return matched, omit
	}
	t.Run("default_caps_at_20_but_matched_counts_stay_full", func(t *testing.T) {
		result, err := CompareLayoutTrees(figmaB.String(), webB.String(), 0.15, 5, 98, nil, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		matched, omit := countMatched(result.Details)
		if matched != 20 || omit != "... and 5 more matched pairs omitted (max_matched_details=20)" {
			t.Errorf("matched=%d omit=%q details=%v", matched, omit, result.Details)
		}
		if result.MatchedNodes != 25 || len(result.MatchedPairs) != 25 {
			t.Errorf("MatchedNodes=%d MatchedPairs=%d, want 25/25", result.MatchedNodes, len(result.MatchedPairs))
		}
	})
	t.Run("explicit_zero_is_unlimited", func(t *testing.T) {
		result, err := CompareLayoutTrees(figmaB.String(), webB.String(), 0.15, 5, 98, nil, false, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		matched, omit := countMatched(result.Details)
		if matched != 25 || omit != "" {
			t.Errorf("matched=%d omit=%q", matched, omit)
		}
	})
}

func TestLimitLayoutTreeStructured(t *testing.T) {
	newResult := func() *LayoutTreeResult {
		return &LayoutTreeResult{
			MismatchedPairs: []MismatchPair{
				{FigmaName: "a", Reason: "exceeds_tolerance"},
				{FigmaName: "b", Reason: "exceeds_tolerance"},
				{FigmaName: "c", Reason: "no_unused_web_elements"},
				{FigmaName: "d", Reason: "exceeds_tolerance"},
			},
			MismatchedNodes: []MismatchedNode{
				{FigmaName: "a"},
				{FigmaName: "b"},
				{FigmaName: "d"},
			},
			ExtraWebNodes: []string{".x", ".y", ".z"},
			MatchedPairs: []MatchedPair{
				{FigmaName: "m1", WebSelector: ".m1"},
				{FigmaName: "m2", WebSelector: ".m2"},
				{FigmaName: "m3", WebSelector: ".m3"},
			},
			IgnoredNodes: []string{"figma:1", "web:#ad"},
			IgnoredCount: 2,
		}
	}

	t.Run("max_details_2_truncates_arrays_and_reports_omitted", func(t *testing.T) {
		result := newResult()
		pairsOmitted, nodesOmitted, extraOmitted, matchedOmitted := LimitLayoutTreeStructured(result, 2)
		if pairsOmitted != 2 {
			t.Errorf("pairsOmitted=%d, want 2", pairsOmitted)
		}
		if nodesOmitted != 1 {
			t.Errorf("nodesOmitted=%d, want 1 (differs from pairsOmitted)", nodesOmitted)
		}
		if extraOmitted != 1 {
			t.Errorf("extraOmitted=%d, want 1", extraOmitted)
		}
		if len(result.MismatchedPairs) != 2 {
			t.Fatalf("mismatched_pairs=%d, want 2", len(result.MismatchedPairs))
		}
		if result.MismatchedPairs[0].FigmaName != "a" || result.MismatchedPairs[1].FigmaName != "b" {
			t.Errorf("expected first two pairs kept, got %#v", result.MismatchedPairs)
		}
		if len(result.MismatchedNodes) != 2 {
			t.Fatalf("mismatched_nodes=%d, want 2", len(result.MismatchedNodes))
		}
		if len(result.ExtraWebNodes) != 2 {
			t.Fatalf("extra_web_nodes=%d, want 2", len(result.ExtraWebNodes))
		}
		if matchedOmitted != 1 {
			t.Errorf("matchedOmitted=%d, want 1", matchedOmitted)
		}
		if len(result.MatchedPairs) != 2 || result.MatchedPairs[1].FigmaName != "m2" {
			t.Fatalf("expected first two matched_pairs kept, got %#v", result.MatchedPairs)
		}
		// ignored_nodes は監査用のため切り詰めない
		if len(result.IgnoredNodes) != 2 || result.IgnoredCount != 2 {
			t.Errorf("ignored_nodes should stay intact, got %v count=%d", result.IgnoredNodes, result.IgnoredCount)
		}
	})

	t.Run("unspecified_or_zero_keeps_all", func(t *testing.T) {
		result := newResult()
		pairsOmitted, nodesOmitted, extraOmitted, matchedOmitted := LimitLayoutTreeStructured(result, 0)
		if pairsOmitted != 0 || nodesOmitted != 0 || extraOmitted != 0 || matchedOmitted != 0 {
			t.Errorf("omitted should be 0, got pairs=%d nodes=%d extra=%d matched=%d", pairsOmitted, nodesOmitted, extraOmitted, matchedOmitted)
		}
		if len(result.MismatchedPairs) != 4 || len(result.MismatchedNodes) != 3 || len(result.ExtraWebNodes) != 3 || len(result.MatchedPairs) != 3 {
			t.Fatalf("expected no truncation, got pairs=%d nodes=%d extra=%d",
				len(result.MismatchedPairs), len(result.MismatchedNodes), len(result.ExtraWebNodes))
		}
	})
}

// TestLayoutTree_IgnoredNodes verifies that ignore_nodes / ignore_region
// collect machine-readable identifiers (figma:<id>, web:<selector>) whose
// length matches IgnoredCount, including the skipped early-return path.
func TestLayoutTree_IgnoredNodes(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	figmaJSON := `[
		{"id":"1:23","name":"Button","x":0,"y":0,"w":100,"h":40},
		{"id":"2","name":"header","x":0,"y":100,"w":1000,"h":80}
	]`
	webJSON := `[
		{"selector":"#date-banner","x":0,"y":0,"w":100,"h":40},
		{"selector":"#header","x":0,"y":100,"w":1000,"h":80}
	]`

	t.Run("ignore_nodes_lists_excluded_ids", func(t *testing.T) {
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{"Button", "#date-banner"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 2 {
			t.Errorf("Expected IgnoredCount=2, got %d", result.IgnoredCount)
		}
		want := []string{"figma:1:23", "web:#date-banner"}
		if !stringSlicesEqual(result.IgnoredNodes, want) {
			t.Errorf("Expected IgnoredNodes=%v, got %v", want, result.IgnoredNodes)
		}
	})

	t.Run("ignore_region_lists_excluded_ids", func(t *testing.T) {
		regions := []Region{{X: 0, Y: 0, W: 120, H: 50}}
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, regions)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 2 {
			t.Errorf("Expected IgnoredCount=2, got %d", result.IgnoredCount)
		}
		want := []string{"figma:1:23", "web:#date-banner"}
		if !stringSlicesEqual(result.IgnoredNodes, want) {
			t.Errorf("Expected IgnoredNodes=%v, got %v", want, result.IgnoredNodes)
		}
	})

	t.Run("skipped_includes_ignored_nodes", func(t *testing.T) {
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, []string{"Button", "header", "#date-banner", "#header"}, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.Status != "skipped" {
			t.Errorf("Expected status skipped, got %s", result.Status)
		}
		if result.IgnoredCount != 4 {
			t.Errorf("Expected IgnoredCount=4, got %d", result.IgnoredCount)
		}
		want := []string{"figma:1:23", "figma:2", "web:#date-banner", "web:#header"}
		if !stringSlicesEqual(result.IgnoredNodes, want) {
			t.Errorf("Expected IgnoredNodes=%v, got %v", want, result.IgnoredNodes)
		}
	})

	t.Run("no_ignores_omits_list", func(t *testing.T) {
		result, err := CompareLayoutTrees(figmaJSON, webJSON, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.IgnoredCount != 0 {
			t.Errorf("Expected IgnoredCount=0, got %d", result.IgnoredCount)
		}
		if len(result.IgnoredNodes) != 0 {
			t.Errorf("Expected empty IgnoredNodes, got %v", result.IgnoredNodes)
		}
	})
}

func stringSlicesEqual(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestRoundMatchRateDisplay(t *testing.T) {
	// Issue #233 の例: 97.999846% は表示 98.00 と同じ桁に丸まる
	if got := RoundMatchRateDisplay(97.999846); got != 98.0 {
		t.Errorf("RoundMatchRateDisplay(97.999846)=%v, want 98", got)
	}
	if got := RoundMatchRateDisplay(98.046875); got != 98.05 {
		t.Errorf("RoundMatchRateDisplay(98.046875)=%v, want 98.05", got)
	}
	// Issue #1086 の例: 64x64 で 1px 差 (99.9755859375%) は 99.98 に丸まる
	if got := RoundMatchRateDisplay(99.9755859375); got != 99.98 {
		t.Errorf("RoundMatchRateDisplay(99.9755859375)=%v, want 99.98", got)
	}
}

// TestRelativeCoords pins the shared relative-coordinate rule that
// getFigmaRelativeCoords and getWebRelativeCoords delegate to (Issue #843):
// no parent → absolute coordinates, zero-size parent → absolute coordinates,
// otherwise relative ratios (0–1). It also pins that the Figma and Web wrappers
// return the same result for the same numbers, which is the coordinate-space
// symmetry the layout_tree comparison relies on.
func TestRelativeCoords(t *testing.T) {
	cases := []struct {
		name                           string
		nx, ny, nw, nh, px, py, pw, ph float64
		hasParent                      bool
		wantX, wantY, wantW, wantH     float64
		wantAbsolute                   bool
	}{
		{"no_parent", 10, 20, 30, 40, 0, 0, 0, 0, false, 10, 20, 30, 40, true},
		{"zero_width_parent", 10, 20, 30, 40, 5, 5, 0, 100, true, 10, 20, 30, 40, true},
		{"zero_height_parent", 10, 20, 30, 40, 5, 5, 100, 0, true, 10, 20, 30, 40, true},
		{"relative", 150, 250, 80, 160, 100, 200, 200, 400, true, 0.25, 0.125, 0.4, 0.4, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x, y, w, h, absolute := relativeCoords(c.nx, c.ny, c.nw, c.nh, c.px, c.py, c.pw, c.ph, c.hasParent)
			if x != c.wantX || y != c.wantY || w != c.wantW || h != c.wantH || absolute != c.wantAbsolute {
				t.Errorf("relativeCoords() = (%v,%v,%v,%v,%v), want (%v,%v,%v,%v,%v)",
					x, y, w, h, absolute, c.wantX, c.wantY, c.wantW, c.wantH, c.wantAbsolute)
			}
		})
	}
}

// TestRelativeCoords_FigmaWebSymmetric verifies that the Figma and Web wrappers
// produce identical results for identical numbers, so a rule change cannot land
// on one side only (Issue #843).
func TestRelativeCoords_FigmaWebSymmetric(t *testing.T) {
	fn := FigmaNode{X: 150, Y: 250, W: 80, H: 160, Parent: "p"}
	parentF := FigmaNode{ID: "p", X: 100, Y: 200, W: 200, H: 400}
	wn := WebNode{X: 150, Y: 250, W: 80, H: 160, Parent: "p"}
	parentW := WebNode{Selector: "p", X: 100, Y: 200, W: 200, H: 400}

	fx, fy, fw, fh, fAbs := getFigmaRelativeCoords(fn, &parentF)
	wx, wy, ww, wh, wAbs := getWebRelativeCoords(wn, &parentW)
	if fx != wx || fy != wy || fw != ww || fh != wh || fAbs != wAbs {
		t.Errorf("with parent: Figma=(%v,%v,%v,%v,%v) Web=(%v,%v,%v,%v,%v)",
			fx, fy, fw, fh, fAbs, wx, wy, ww, wh, wAbs)
	}

	fx, fy, fw, fh, fAbs = getFigmaRelativeCoords(fn, nil)
	wx, wy, ww, wh, wAbs = getWebRelativeCoords(wn, nil)
	if fx != wx || fy != wy || fw != ww || fh != wh || fAbs != wAbs {
		t.Errorf("without parent: Figma=(%v,%v,%v,%v,%v) Web=(%v,%v,%v,%v,%v)",
			fx, fy, fw, fh, fAbs, wx, wy, ww, wh, wAbs)
	}
}

// TestLayoutTree_AbsoluteTolerancePx verifies that pairs compared in absolute
// pixel space (no usable parent) are judged by absoluteTolerancePx in px,
// while pairs compared as parent ratios keep using tolerance. The parentless
// pair below differs by exactly 2.0px in x (diff = 2.0), which no threshold
// in 0.0-1.0 can accept, so it isolates the px branch.
func TestLayoutTree_AbsoluteTolerancePx(t *testing.T) {
	figmaJSON := `[{"id":"1","name":"cta","x":10,"y":0,"w":100,"h":50}]`
	webJSON := `[{"selector":"cta","x":12,"y":0,"w":100,"h":50}]`

	t.Run("within_px_tolerance_matches", func(t *testing.T) {
		result, err := CompareLayoutTrees(figmaJSON, webJSON, 0.15, 2.5, 98.0, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.MatchedNodes != 1 || result.Status != "success" {
			t.Errorf("2.0px diff with absoluteTolerancePx=2.5 should match, got matched=%d status=%s", result.MatchedNodes, result.Status)
		}
		if result.AbsoluteModePairs != 1 {
			t.Errorf("Expected absolute_mode_pairs=1, got %d", result.AbsoluteModePairs)
		}
		joined := strings.Join(result.Details, "\n")
		if !strings.Contains(joined, "set absolute_tolerance_px to tune it") {
			t.Errorf("details should hint at absolute_tolerance_px, got %q", joined)
		}
	})

	t.Run("exact_px_tolerance_matches", func(t *testing.T) {
		result, err := CompareLayoutTrees(figmaJSON, webJSON, 0.15, 2.0, 98.0, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.MatchedNodes != 1 {
			t.Errorf("diff equal to absoluteTolerancePx should match (<=), got matched=%d", result.MatchedNodes)
		}
	})

	t.Run("beyond_px_tolerance_reports_px_tolerance", func(t *testing.T) {
		// threshold=1.0 (the maximum ratio tolerance) must not rescue a 2.0px
		// absolute diff when absoluteTolerancePx=0.15, and the reported
		// tolerance must be the px value actually applied.
		result, err := CompareLayoutTrees(figmaJSON, webJSON, 1.0, 0.15, 98.0, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.MatchedNodes != 0 {
			t.Fatalf("2.0px diff with absoluteTolerancePx=0.15 should not match, got matched=%d", result.MatchedNodes)
		}
		if len(result.MismatchedPairs) != 1 || result.MismatchedPairs[0].Tolerance == nil || *result.MismatchedPairs[0].Tolerance != 0.15 {
			t.Errorf("mismatched_pairs tolerance should be the applied px tolerance 0.15, got %+v", result.MismatchedPairs)
		}
		if len(result.MismatchedPairs) == 1 && result.MismatchedPairs[0].Space != "absolute" {
			t.Errorf("mismatched_pairs space should be absolute, got %q", result.MismatchedPairs[0].Space)
		}
		joined := strings.Join(result.Details, "\n")
		if !strings.Contains(joined, "exceeds tolerance 0.15") {
			t.Errorf("mismatch detail should report the applied px tolerance, got %q", joined)
		}
	})

	t.Run("relative_pair_ignores_px_tolerance", func(t *testing.T) {
		// Child differs by 0.05 in parent ratio (20px / 400px parent). A huge
		// absoluteTolerancePx must not rescue a relative pair; only the root
		// parent pair (identical boxes) matches.
		figmaRel := `[
			{"id":"P","name":"P","x":0,"y":0,"w":400,"h":400},
			{"id":"1","name":"A","x":100,"y":0,"w":50,"h":50,"parent":"P"}
		]`
		webRel := `[
			{"selector":"P","x":0,"y":0,"w":400,"h":400},
			{"selector":"A","x":120,"y":0,"w":50,"h":50,"parent":"P"}
		]`
		result, err := CompareLayoutTrees(figmaRel, webRel, 0.01, 1000.0, 98.0, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed: %v", err)
		}
		if result.MatchedNodes != 1 {
			t.Errorf("relative child diff 0.05 > tolerance 0.01 should mismatch despite absoluteTolerancePx=1000, got matched=%d", result.MatchedNodes)
		}
	})
}

// TestLayoutTree_IgnoreRegionCoveringOnlyIgnoredNodes verifies Issue #1304:
// a region whose only covered node centers belong to nodes already excluded by
// ignore_nodes is not reported as unmatched.
func TestLayoutTree_IgnoreRegionCoveringOnlyIgnoredNodes(t *testing.T) {
	figmaJSON := `[
		{"id":"1","name":"header","x":0,"y":500,"w":1000,"h":100},
		{"id":"2","name":"ad","x":0,"y":0,"w":50,"h":50}
	]`
	webJSON := `[
		{"selector":"#header","x":0,"y":500,"w":1000,"h":100},
		{"selector":"#ad","x":0,"y":0,"w":50,"h":50}
	]`
	regions := []Region{{X: 0, Y: 0, W: 100, H: 100}, {X: 10, Y: 800, W: 50, H: 50}}

	result, err := CompareLayoutTrees(figmaJSON, webJSON, 0.15, 0.15, 98.0, []string{"ad", "#ad"}, false, regions)
	if err != nil {
		t.Fatalf("CompareLayoutTrees failed: %v", err)
	}
	if result.IgnoredCount != 2 {
		t.Errorf("Expected IgnoredCount=2, got %d", result.IgnoredCount)
	}
	if len(result.UnmatchedIgnoreRegions) != 1 || result.UnmatchedIgnoreRegions[0] != "10,800,50,50" {
		t.Errorf("Expected only the truly missing region to be unmatched, got %v", result.UnmatchedIgnoreRegions)
	}
}

// TestCompareLayoutTrees_NodeCountLimit verifies that CompareLayoutTrees rejects
// layouts with more than maxLayoutNodes nodes on either side before matching,
// while layouts at or below the limit still compare normally.
func TestCompareLayoutTrees_NodeCountLimit(t *testing.T) {
	const tolerance = 0.15
	const passRate = 98.0

	makeFigma := func(n int) string {
		nodes := make([]FigmaNode, n)
		for i := range nodes {
			nodes[i] = FigmaNode{ID: fmt.Sprintf("f%d", i), Name: fmt.Sprintf("F%d", i), X: 100, Y: 100, W: 10, H: 10}
		}
		b, err := json.Marshal(nodes)
		if err != nil {
			t.Fatalf("marshal figma nodes: %v", err)
		}
		return string(b)
	}
	makeWeb := func(n int) string {
		nodes := make([]WebNode, n)
		for i := range nodes {
			nodes[i] = WebNode{Selector: fmt.Sprintf(".w%d", i), X: 100, Y: 100, W: 10, H: 10}
		}
		b, err := json.Marshal(nodes)
		if err != nil {
			t.Fatalf("marshal web nodes: %v", err)
		}
		return string(b)
	}

	okFigma := `[{"id":"1","name":"A","x":100,"y":100,"w":10,"h":10}]`
	okWeb := `[{"selector":".a","x":100,"y":100,"w":10,"h":10}]`

	t.Run("figma_over_limit", func(t *testing.T) {
		_, err := CompareLayoutTrees(makeFigma(maxLayoutNodes+1), okWeb, tolerance, tolerance, passRate, nil, false, nil)
		if err == nil {
			t.Fatal("expected error for figma layout over node limit")
		}
		want := fmt.Sprintf("figma_layout has %d nodes; maximum is %d, split the capture or reduce the node list", maxLayoutNodes+1, maxLayoutNodes)
		if err.Error() != want {
			t.Errorf("unexpected error: got %q, want %q", err.Error(), want)
		}
	})

	t.Run("web_over_limit", func(t *testing.T) {
		_, err := CompareLayoutTrees(okFigma, makeWeb(maxLayoutNodes+1), tolerance, tolerance, passRate, nil, false, nil)
		if err == nil {
			t.Fatal("expected error for web layout over node limit")
		}
		want := fmt.Sprintf("web_layout has %d nodes; maximum is %d, split the capture or reduce the node list", maxLayoutNodes+1, maxLayoutNodes)
		if err.Error() != want {
			t.Errorf("unexpected error: got %q, want %q", err.Error(), want)
		}
	})

	t.Run("within_limit", func(t *testing.T) {
		result, err := CompareLayoutTrees(okFigma, okWeb, tolerance, tolerance, passRate, nil, false, nil)
		if err != nil {
			t.Fatalf("CompareLayoutTrees failed within limit: %v", err)
		}
		if result.MatchedNodes != 1 {
			t.Errorf("expected 1 matched node, got %d", result.MatchedNodes)
		}
	})
}
