package comparator

import (
	"fmt"
	"strconv"
	"strings"
)

// iPad ビューポートの既定サイズ（CSS px）。
//
// なぜ Figma 比較とは別にこのチェックが必要か（Issue #271）:
// CompareLayoutTrees は「Figma と同じキャンバス幅で撮影した Web レイアウト」を
// 前提としたピクセルパーフェクト比較であり、デスクトップ幅で一致していても、
// タブレット幅でのみ発生する横はみ出しや親要素からの逸脱は検出できない。
// 縦向き (768x1024) と横向き (1024x768) は幅が違うため、片方だけ合格しても
// もう片方で崩れることがある。このチェックは Figma データを一切必要とせず、
// Web 側のノード座標とビューポートサイズだけでレイアウト崩れを判定できる。
const (
	ViewportPresetIPadPortrait  = "ipad_portrait"
	ViewportPresetIPadLandscape = "ipad_landscape"

	DefaultIPadViewportWidth  = 768 // iPad ポートレートの CSS px（クラシック / Chrome iPad Mini）
	DefaultIPadViewportHeight = 1024

	DefaultIPadLandscapeViewportWidth  = 1024
	DefaultIPadLandscapeViewportHeight = 768
)

// layoutSlopPx は getBoundingClientRect 由来のサブピクセル丸めを許容する。
// 0.5px 程度のはみ出しは描画ノイズであり、1.0px を超えたものだけを崩れとみなす。
const layoutSlopPx = 1.0

// LayoutIssueNode は崩れを起こした Web ノードの Bounding Box（CSS px）。
// detail 文面をパースせず座標を読めるようにする（Issue #603）。
type LayoutIssueNode struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// LayoutIssue は検出した 1 件の崩れ。Type は viewport_overflow_x / parent_overflow / sibling_overlap。
// sibling_overlap の OverflowPx は交差矩形の幅と高さの小さい方、Edge は空、
// ChildEdge / LimitEdge は 0（辺に紐づかないため）。
// Edge / OverflowPx は修正量を文字列パースなしで読めるよう数値で返す（Issue #578）。
// Node は対象ノードの x/y/w/h（Issue #603）。ParentSelector は parent_overflow のときのみ。
// ChildEdge / LimitEdge は「どの辺が」「何を超えたか」を座標で返す（Issue #848）。
// 常に OverflowPx == |ChildEdge - LimitEdge| が成り立つ。
type LayoutIssue struct {
	Type           string          `json:"type"`
	Selector       string          `json:"selector"`
	Detail         string          `json:"detail"`
	Edge           string          `json:"edge"`                      // left | right | top | bottom
	OverflowPx     float64         `json:"overflow_px"`               // はみ出し量（正の px）
	ChildEdge      float64         `json:"child_edge"`                // はみ出した子（対象ノード）の辺の座標
	LimitEdge      float64         `json:"limit_edge"`                // 超えた上限: viewport の該当辺（left/top は 0）または親の該当辺
	Node           LayoutIssueNode `json:"node"`                      // 対象ノードの Bounding Box
	ParentSelector string          `json:"parent_selector,omitempty"` // parent_overflow のみ
}

type LayoutIntegrityResult struct {
	Status         string  `json:"status"` // success | mismatch | skipped
	ViewportWidth  float64 `json:"viewport_width"`
	ViewportHeight float64 `json:"viewport_height"`
	CheckedNodes   int     `json:"checked_nodes"`
	// ParsedNodes は ignore 適用前の Web ノード総数（常時返す。Issue #1020）。
	// checked_nodes と比べることで、除外・ゼロ幾何で検査しなかった分を含め
	// 入力が全件検査されたかを応答だけで判定できる。
	ParsedNodes int `json:"parsed_nodes"`
	// ParentCheckedNodes は parent を解決できて包含検査を適用したノード数。
	// layout_tree の absolute_mode_pairs と同種の診断。常時返し、0 なら
	// parent_overflow が一度も走っていない（無言スキップの誤認防止。Issue #440）。
	ParentCheckedNodes int           `json:"parent_checked_nodes"`
	IssueCount         int           `json:"issue_count"`
	Issues             []LayoutIssue `json:"issues,omitempty"`
	Details            []string      `json:"details"`
	IgnoredCount       int           `json:"ignored_count"`
	// IgnoredNodes は ignore_nodes / ignore_region で除外したノードの識別子
	//（web:<selector>）。件数は IgnoredCount と一致する。プレフィックス除外の
	// 過剰一致検証用（layout_tree と同方針）。
	IgnoredNodes           []string `json:"ignored_nodes,omitempty"`
	UnmatchedIgnores       []string `json:"unmatched_ignores,omitempty"`
	UnmatchedIgnoreRegions []string `json:"unmatched_ignore_regions,omitempty"`
	// UnresolvedParentRefs は parent が空でないのに有効な親として使えない参照
	// （入力欠落・自己参照）。合否は変えず、layout_tree と同形式（Web: '…'）で通知する。
	UnresolvedParentRefs []string `json:"unresolved_parent_refs,omitempty"`
	// DuplicateIdentifiers は DuplicateWebSelectors と同じ対象を layout_tree と同形式
	// （Web: '…'）で返す。status / issue_count は変えない。
	DuplicateIdentifiers []string `json:"duplicate_node_identifiers,omitempty"`
	// DuplicateWebSelectors は ignore 前の Web ノードで 2 回以上現れた selector。
	// 親参照インデックスは layout_tree と同じく先勝ちのため、2 件目以降は親として
	// 解決されない。合否（status / issue_count）は変えず、誤入力の気づきだけを与える。
	DuplicateWebSelectors []string `json:"duplicate_web_selectors,omitempty"`
	// DuplicateSelectors は DuplicateWebSelectors と同じ接頭辞なし selector 一覧
	// （duplicate_selectors。layout_tree と同名）。status / issue_count は変えない。
	DuplicateSelectors []string `json:"duplicate_selectors,omitempty"`
	// ParentOverflowSkippedZeroGeom は親ノードは入力にあるが w/h が 0 以下のため
	// parent_overflow をスキップした checkable 子の件数（status は変えない）。
	ParentOverflowSkippedZeroGeom int `json:"parent_overflow_skipped_zero_geom,omitempty"`
	// ParentOverflowSkippedAmbiguousParent は parent の selector が入力内で重複しており、
	// どの要素が親か決められないため parent_overflow をスキップした checkable 子の件数。
	// 先勝ちの誤った親で判定して偽陽性を出さないための扱いで、status は検査した結果に従う。
	ParentOverflowSkippedAmbiguousParent int `json:"parent_overflow_skipped_ambiguous_parent,omitempty"`
	// SkippedParentRefs は ParentOverflowSkippedZeroGeom と同じ子ごとに 1 件、
	// parent_overflow をスキップした子の selector を出現順で返す（非空時のみ）。
	// 件数だけでなく「どの子が未検査か」を応答だけから特定できるようにする（Issue #1014）。
	SkippedParentRefs []string `json:"skipped_parent_refs,omitempty"`
	// SkippedZeroGeometry は w/h が 0 以下のため checkable から外したノード数。
	// 一部だけ零サイズのときも件数を返し、success を「全要素検査済み」と誤認させない（Issue #555）。
	SkippedZeroGeometry int `json:"skipped_zero_geometry,omitempty"`
	// SkippedZeroGeometryNodes は SkippedZeroGeometry と同じ件数だが omitempty なしで常時返す。
	// 0 件でもフィールドが存在することで「除外なし」と「未報告」を区別できる（Issue #954）。
	SkippedZeroGeometryNodes int `json:"skipped_zero_geometry_nodes"`
	// ZeroGeometryWarning は ignore 後の Web ノードのうち過半数が明示的な w=0 または h=0 のとき
	// 付ける誤用検出（status / issue_count は変えない。layout_tree の同名フィールドと同方針。Issue #498）。
	ZeroGeometryWarning string `json:"zero_geometry_warning,omitempty"`
	// UncheckedReason は検査対象が 1 件も無く issue_count=0 でも合格ではないときの機械可読な理由
	// （empty_web_layout / no_non_zero_geometry / all_nodes_ignored）。status / issue_count は変えない。
	UncheckedReason string `json:"unchecked_reason,omitempty"`
}

// layout_integrity は Web のみなので、警告文のキー列は selector 付き。
const zeroGeometryWarningMsgIntegrity = `Most nodes have zero width/height; check the layout JSON keys are {"selector","x","y","w","h","parent"}`

// ViewportSizeForPreset は既知プリセットの CSS px サイズを返す。
// 空文字は ipad_portrait (768x1024) として扱う。未知プリセットは
// "unknown viewport_preset" を含み ipad_portrait / ipad_landscape を列挙する。
func ViewportSizeForPreset(preset string) (w, h float64, err error) {
	switch strings.TrimSpace(preset) {
	case "", ViewportPresetIPadPortrait:
		return DefaultIPadViewportWidth, DefaultIPadViewportHeight, nil
	case ViewportPresetIPadLandscape:
		return DefaultIPadLandscapeViewportWidth, DefaultIPadLandscapeViewportHeight, nil
	default:
		return 0, 0, fmt.Errorf("unknown viewport_preset: %s (valid presets: %s, %s)",
			preset, ViewportPresetIPadPortrait, ViewportPresetIPadLandscape)
	}
}

// CheckLayoutIntegrity は Web DOM の Bounding Box だけを見て、指定 CSS ビューポート
// での横はみ出しと親ボックスからの逸脱を検出する（Figma 不要）。checkOverlap が true の
// ときだけ、checkable ノードのうち祖先・子孫でないペアの矩形交差も sibling_overlap として
// 検出する（既定 false では結果は不変）。
func CheckLayoutIntegrity(webJSON string, viewportW, viewportH float64, ignoreList []string, ignoreRegions []Region, checkOverlap bool) (*LayoutIntegrityResult, error) {
	// layout_tree と同様、PowerShell 等が付ける UTF-8 BOM をパース前に除去する。
	webJSON = strings.TrimPrefix(webJSON, "\uFEFF")

	// layout_tree と同じ必須キー検証を通し、width/height などキー名ミスを
	// w/h=0 の collapsed 扱い（無言の未検査 → success）に落とさない。
	// 単一 JSON オブジェクトは parseWebLayoutNodes が配列必須のエラーで弾く。
	wNodes, err := parseWebLayoutNodes(webJSON)
	if err != nil {
		return nil, err
	}
	if viewportW <= 0 || viewportH <= 0 {
		return nil, fmt.Errorf("viewport_width and viewport_height must be greater than 0")
	}
	// BoundingBox の幅・高さは負になり得ない。負値は座標とサイズの取り違え等の
	// 入力ミスであり、checkable から無言で外すと未検証のまま success になる。
	// w/h=0 は collapsed ノードとして検査対象外にし、負値のみ拒否する（layout_tree と同方針）。
	for _, wn := range wNodes {
		if wn.W < 0 || wn.H < 0 {
			return nil, fmt.Errorf("Web node %q has negative width/height (w=%g, h=%g)", wn.Selector, wn.W, wn.H)
		}
		if hasNonFiniteGeometry(wn.X, wn.Y, wn.W, wn.H) {
			return nil, fmt.Errorf("Web node %q has non-finite geometry (x=%g, y=%g, w=%g, h=%g)", wn.Selector, wn.X, wn.Y, wn.W, wn.H)
		}
	}

	// 親参照用インデックスは ignore フィルタ前の元リストから構築する。
	// 除外は報告対象から外すだけにし、子の parent_overflow 検査に必要な親座標は残す。
	// フィルタ後リストから作ると、除外された親を持つ子が親解決に失敗し
	// parent_overflow を無言でスキップする（layout_tree の親インデックスと同方針）。
	allWebNodes := wNodes
	// フィルタ後に空でも、元から空だった場合と全件除外・幾何欠落を取り違えないよう
	// ignore 適用前の件数を残す（layout_tree の origWebCount と同方針。Issue #671）。
	totalNodes := len(wNodes)

	// ignore_region のヒット数は ignore_nodes 適用前の入力ノードで数える
	// （除外済みノードだけを覆う領域を unmatched_ignore_regions に誤報告しない）。
	regionHits := make([]int, len(ignoreRegions))
	for _, wn := range wNodes {
		boundingBoxCenterInRegions(wn.X, wn.Y, wn.W, wn.H, ignoreRegions, regionHits)
	}

	var ignoredCount int
	var ignoredNodes []string
	var unmatchedIgnores []string
	if len(ignoreList) > 0 {
		matcher := newIgnoreMatcher(ignoreList)

		nodeValues := make(map[string]bool)
		for _, wn := range wNodes {
			nodeValues[wn.Selector] = true
			nodeValues[cleanNodeName(wn.Selector)] = true
		}

		var filtered []WebNode
		for _, wn := range wNodes {
			if matcher.matches(wn.Selector) {
				ignoredCount++
				ignoredNodes = append(ignoredNodes, ignoredWebID(wn))
				continue
			}
			filtered = append(filtered, wn)
		}
		wNodes = filtered

		unmatchedIgnores = matcher.unmatched(nodeValues)
	}

	// ignore_region のうちどのノード中心とも重ならない領域 (座標ミス等)。
	var unmatchedIgnoreRegions []string
	if len(ignoreRegions) > 0 {
		// 領域ごとのヒット数を数え、どのノード中心とも重ならない領域は座標ミス等の
		// 可能性が高いため UnmatchedIgnoreRegions に報告する (layout_tree の
		// unmatched_ignore_regions と同種。Issue #208)。
		var filtered []WebNode
		for _, wn := range wNodes {
			if boundingBoxCenterInRegions(wn.X, wn.Y, wn.W, wn.H, ignoreRegions, nil) {
				ignoredCount++
				ignoredNodes = append(ignoredNodes, ignoredWebID(wn))
				continue
			}
			filtered = append(filtered, wn)
		}
		wNodes = filtered
		for i, r := range ignoreRegions {
			if regionHits[i] == 0 {
				unmatchedIgnoreRegions = append(unmatchedIgnoreRegions, fmt.Sprintf("%d,%d,%d,%d", r.X, r.Y, r.W, r.H))
			}
		}
	}

	var checkable []WebNode
	var skippedZeroGeometry int
	for _, wn := range wNodes {
		if wn.W <= 0 || wn.H <= 0 {
			skippedZeroGeometry++
			continue
		}
		checkable = append(checkable, wn)
	}

	// 解決不能な parent の検出用索引は ignore 前の元リスト全体から作る
	// （w/h=0 も含む）。bySelector（検査用）は幾何付きノードだけなので流用しない。
	// 走査対象は除外後の wNodes とし、除外済み親を誤って unresolved にしない
	// （layout_tree の collectUnresolvedParentRefs と同方針）。
	unresolvedParentRefs := collectUnresolvedParentRefs(nil, wNodes, nil, indexWebNodesBySelector(allWebNodes))
	duplicateIdentifiers := collectDuplicateIdentifiers(nil, allWebNodes)
	duplicateWebSelectors := collectDuplicateWebSelectors(allWebNodes)

	// ignore 後の候補に対し、layout_tree と同じ過半数ゼロ幾何の警告を付ける。
	// 全件ゼロの既存 mismatch でも status / details は変えず、フィールドだけ載せる。
	zeroGeometryWarning := ""
	if majorityZeroWebGeometry(wNodes) {
		zeroGeometryWarning = zeroGeometryWarningMsgIntegrity
	}

	result := &LayoutIntegrityResult{
		ViewportWidth:            viewportW,
		ViewportHeight:           viewportH,
		IgnoredCount:             ignoredCount,
		IgnoredNodes:             ignoredNodes,
		UnmatchedIgnores:         unmatchedIgnores,
		UnmatchedIgnoreRegions:   unmatchedIgnoreRegions,
		UnresolvedParentRefs:     unresolvedParentRefs,
		DuplicateIdentifiers:     duplicateIdentifiers,
		DuplicateWebSelectors:    duplicateWebSelectors,
		DuplicateSelectors:       duplicateWebSelectors,
		ParsedNodes:              totalNodes,
		SkippedZeroGeometry:      skippedZeroGeometry,
		SkippedZeroGeometryNodes: skippedZeroGeometry,
		ZeroGeometryWarning:      zeroGeometryWarning,
	}

	if len(checkable) == 0 {
		// layout_tree の origFigmaCount / origWebCount 判定と同じ順:
		// 1) 入力が元から空 2) 元は非空で ignore により全件除外 3) 残りが全て幾何 0。
		if totalNodes == 0 {
			result.Status = "mismatch"
			result.UncheckedReason = "empty_web_layout"
			result.Details = []string{"Web layout node data is empty"}
			return result, nil
		}
		// 元の入力が非空かつ、幾何有効ノードが ignore で全て消えた場合のみ skipped。
		// 除外と幾何欠落の混在はここに落とさず、下の mismatch で幾何欠落を主因とする（Issue #671）。
		if len(wNodes) == 0 && ignoredCount > 0 {
			result.Status = "skipped"
			result.UncheckedReason = "all_nodes_ignored"
			result.Details = []string{fmt.Sprintf("All Web nodes were excluded by ignore_nodes / ignore_region (%s); no comparison pairs left", ignoredNodesInTotalPhrase(ignoredCount))}
			return result, nil
		}
		// 残りノードの幾何が全て 0（一部 ignore されていても「全件除外」と誤報しない）。
		result.Status = "mismatch"
		result.UncheckedReason = "no_non_zero_geometry"
		detail := fmt.Sprintf("no Web nodes have non-zero geometry (%d nodes parsed); check the layout JSON keys are {\"selector\",\"x\",\"y\",\"w\",\"h\",\"parent\"}", totalNodes)
		if ignoredCount > 0 {
			detail += fmt.Sprintf(" (and %s by ignore_nodes / ignore_region)", ignoredNodesWerePhrase(ignoredCount))
		}
		result.Details = []string{detail}
		return result, nil
	}

	// 親解決用: 非ゼロ幾何のノードのみ（parent_overflow に使える座標）。
	bySelector := make(map[string]*WebNode, len(allWebNodes))
	// 入力全体の selector 有無（ゼロ幾何含む）。欠落 vs ゼロ幾何スキップの区別用。
	presentSelectors := make(map[string]bool, len(allWebNodes))
	for i := range allWebNodes {
		presentSelectors[allWebNodes[i].Selector] = true
		if allWebNodes[i].W <= 0 || allWebNodes[i].H <= 0 {
			continue
		}
		if _, ok := bySelector[allWebNodes[i].Selector]; !ok {
			bySelector[allWebNodes[i].Selector] = &allWebNodes[i]
		}
	}

	var issues []LayoutIssue
	var parentChecked, skippedUnresolved, skippedZeroGeom, skippedAmbiguous int
	duplicateSet := make(map[string]bool, len(duplicateWebSelectors))
	for _, sel := range duplicateWebSelectors {
		duplicateSet[sel] = true
	}
	var skippedParentRefs []string
	// ゼロ幾何親で parent_overflow をスキップした親セレクタ（出現順・重複なし）。
	// details の代表表示用（件数は skippedZeroGeom。Issue #696）。
	var zeroGeomParentSelectors []string
	seenZeroGeomParent := make(map[string]bool)
	for _, wn := range checkable {
		issues = append(issues, viewportOverflowX(wn, viewportW)...)
		if wn.Parent == "" {
			continue
		}
		// 自己参照は親解決できても検査が常に無発火になるため、未解決と同じくスキップ
		// （unresolved_parent_refs へは collectUnresolvedParentRefs が載せる）。
		if wn.Parent == wn.Selector {
			skippedUnresolved++
			continue
		}
		// 親 selector が重複していると先勝ちの索引では実際の親を特定できない。
		if duplicateSet[wn.Parent] {
			skippedAmbiguous++
			continue
		}
		if bySelector[wn.Parent] != nil {
			parentChecked++
			issues = append(issues, parentOverflow(wn, bySelector)...)
			continue
		}
		// 親が bySelector に無い: 入力欠落は unresolved_parent_refs、ゼロ幾何は件数+代表セレクタ。
		if presentSelectors[wn.Parent] {
			skippedZeroGeom++
			skippedParentRefs = append(skippedParentRefs, wn.Selector)
			if !seenZeroGeomParent[wn.Parent] {
				seenZeroGeomParent[wn.Parent] = true
				zeroGeomParentSelectors = append(zeroGeomParentSelectors, wn.Parent)
			}
			continue
		}
		skippedUnresolved++
	}

	if checkOverlap {
		issues = append(issues, siblingOverlaps(checkable, allWebNodes)...)
	}

	result.CheckedNodes = len(checkable)
	result.ParentCheckedNodes = parentChecked
	result.IssueCount = len(issues)
	result.Issues = issues
	result.ParentOverflowSkippedZeroGeom = skippedZeroGeom
	result.ParentOverflowSkippedAmbiguousParent = skippedAmbiguous
	result.SkippedParentRefs = skippedParentRefs
	summary := fmt.Sprintf("Checked %d node(s) at viewport %sx%s CSS px%s. Found %d layout issue(s). Edges within %.1f CSS px of a boundary are treated as sub-pixel rounding and are not reported.",
		len(checkable), formatViewportPx(viewportW), formatViewportPx(viewportH), viewportPresetNote(viewportW, viewportH), len(issues), layoutSlopPx)
	if skippedUnresolved > 0 || skippedZeroGeom > 0 {
		summary += fmt.Sprintf(" Skipped parent_overflow for %d child node(s) (%d unresolved parent ref(s), %d child node(s) with a zero-geometry parent).",
			skippedUnresolved+skippedZeroGeom, len(unresolvedParentRefs), skippedZeroGeom)
	}
	if skippedAmbiguous > 0 {
		summary += fmt.Sprintf(" Skipped parent_overflow for %d child node(s) whose parent selector appears more than once (ambiguous parent).", skippedAmbiguous)
	}
	// parent_checked_nodes=0 は親はみ出し検査が一度も走っていない合図。
	// status は変えず要約行に注記し、success を「親検査込みの合格」と誤認させない (Issue #440)。
	// 独立した detail 行にすると max_details の切り詰めで issue の detail を押し出すため、
	// 上の Skipped ... と同じく要約行へ連結する。
	if parentChecked == 0 {
		switch {
		case skippedUnresolved > 0:
			summary += " parent_overflow was not applied because no usable parent references were resolved (parent_checked_nodes=0)."
		case skippedZeroGeom > 0:
			summary += " parent_overflow was not applied because every parent has zero width/height (parent_checked_nodes=0)."
		default:
			summary += " parent_overflow was not applied (parent_checked_nodes=0)."
		}
	}
	summary += duplicateWebSelectorsSummaryNote(duplicateWebSelectors)
	details := []string{summary}
	// ゼロ幾何で未検査になった件数を要約行の直後に残す（status / checked_nodes は変えない。Issue #954）。
	// 全件ゼロ・全件除外の早期returnではこの行は付けず、既存の details[0] を変えない。
	if skippedZeroGeometry > 0 {
		details = append(details, fmt.Sprintf(
			"%d nodes were not checked because their width/height is 0 (hidden elements or mis-keyed geometry)",
			skippedZeroGeometry))
	}
	// 過半数ゼロ幾何で検査対象が減ったときは、checked_nodes と入力差を details に残す
	// （status / issue_count は非破壊。Issue #498）。
	if zeroGeometryWarning != "" {
		zeroExcluded := len(wNodes) - len(checkable)
		details = append(details, fmt.Sprintf(
			"%d of %d Web nodes have zero width/height and were excluded from checks (checked_nodes=%d); check the layout JSON keys are {\"selector\",\"x\",\"y\",\"w\",\"h\",\"parent\"}",
			zeroExcluded, len(wNodes), len(checkable)))
	} else if skippedZeroGeometry > 0 {
		// 少数でも零サイズ除外は無言にしない（過半数警告が無いときだけ。Issue #555）。
		details = append(details, fmt.Sprintf(
			"%d Web nodes were skipped because w/h is <= 0 (hidden elements or a key-name mismatch)",
			skippedZeroGeometry))
	}
	// 親が入力にあるが w/h=0 のため parent_overflow をスキップしたとき、件数と代表セレクタを
	// 独立行で知らせる（status は非破壊。要約行の件数に加えどの親かを特定できるようにする。Issue #696）。
	if skippedZeroGeom > 0 {
		quoted := make([]string, len(zeroGeomParentSelectors))
		for i, sel := range zeroGeomParentSelectors {
			quoted[i] = fmt.Sprintf("'%s'", sel)
		}
		childWord := "children"
		if skippedZeroGeom == 1 {
			childWord = "child"
		}
		details = append(details, fmt.Sprintf(
			"parent_overflow check skipped for %d %s whose parent has zero width/height: %s",
			skippedZeroGeom, childWord, strings.Join(quoted, ", ")))
	}
	for _, issue := range issues {
		details = append(details, issue.Detail)
	}
	result.Details = details
	if len(issues) == 0 {
		result.Status = "success"
	} else {
		result.Status = "mismatch"
	}
	return result, nil
}

// viewportPresetNote は、実効ビューポートが iPad プリセットと一致するときだけ
// プリセット名の補足を返す。viewport_width / viewport_height でプリセットと異なる
// サイズを指定した場合には、実際の検査サイズと食い違う「iPad 768x1024」等の注記を
// 出さない (応答の viewport_width / viewport_height が実効値なので補足は一致させる)。
func viewportPresetNote(viewportW, viewportH float64) string {
	if viewportW == DefaultIPadViewportWidth && viewportH == DefaultIPadViewportHeight {
		return " (iPad portrait 768x1024; use viewport_preset=ipad_landscape to check landscape 1024x768)"
	}
	if viewportW == DefaultIPadLandscapeViewportWidth && viewportH == DefaultIPadLandscapeViewportHeight {
		return " (iPad landscape 1024x768; use viewport_preset=ipad_portrait to check portrait 768x1024)"
	}
	return ""
}

func layoutIssueNode(wn WebNode) LayoutIssueNode {
	return LayoutIssueNode{X: wn.X, Y: wn.Y, W: wn.W, H: wn.H}
}

// formatViewportPx は応答の viewport_width / viewport_height (JSON) と同じ精度で出力する。
func formatViewportPx(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// viewportOverflowX は左右の辺を独立に判定し、はみ出した辺すべてを返す。
func viewportOverflowX(wn WebNode, viewportW float64) []LayoutIssue {
	left := wn.X
	right := wn.X + wn.W
	var out []LayoutIssue
	if left < -layoutSlopPx {
		detail := fmt.Sprintf("selector %q overflows the left edge of the viewport (x=%.2f, viewport_width=%s)", wn.Selector, left, formatViewportPx(viewportW))
		out = append(out, LayoutIssue{
			Type: "viewport_overflow_x", Selector: wn.Selector, Detail: detail,
			Edge: "left", OverflowPx: -left, ChildEdge: left, LimitEdge: 0, Node: layoutIssueNode(wn),
		})
	}
	if right > viewportW+layoutSlopPx {
		detail := fmt.Sprintf("selector %q overflows the right edge of the viewport (right=%.2f, viewport_width=%s)", wn.Selector, right, formatViewportPx(viewportW))
		out = append(out, LayoutIssue{
			Type: "viewport_overflow_x", Selector: wn.Selector, Detail: detail,
			Edge: "right", OverflowPx: right - viewportW, ChildEdge: right, LimitEdge: viewportW, Node: layoutIssueNode(wn),
		})
	}
	return out
}

// parentOverflow は子が親からのはみ出しを辺ごとに検出し、該当した辺すべてを返す
// （左右同時など複数辺ではみ出す場合も 1 件に潰さない。Issue #641）。
func parentOverflow(wn WebNode, bySelector map[string]*WebNode) []LayoutIssue {
	if wn.Parent == "" {
		return nil
	}
	parent := bySelector[wn.Parent]
	if parent == nil {
		return nil
	}
	pLeft, pTop := parent.X, parent.Y
	pRight, pBottom := parent.X+parent.W, parent.Y+parent.H
	cLeft, cTop := wn.X, wn.Y
	cRight, cBottom := wn.X+wn.W, wn.Y+wn.H

	type edgeHit struct {
		side                  string
		childEdge, parentEdge float64
		overflowPx            float64
	}
	var hits []edgeHit
	if cLeft < pLeft-layoutSlopPx {
		hits = append(hits, edgeHit{"left", cLeft, pLeft, pLeft - cLeft})
	}
	if cRight > pRight+layoutSlopPx {
		hits = append(hits, edgeHit{"right", cRight, pRight, cRight - pRight})
	}
	if cTop < pTop-layoutSlopPx {
		hits = append(hits, edgeHit{"top", cTop, pTop, pTop - cTop})
	}
	if cBottom > pBottom+layoutSlopPx {
		hits = append(hits, edgeHit{"bottom", cBottom, pBottom, cBottom - pBottom})
	}
	if len(hits) == 0 {
		return nil
	}
	out := make([]LayoutIssue, 0, len(hits))
	for _, h := range hits {
		detail := fmt.Sprintf("selector %q overflows its parent %q on the %s (child=%.2f, parent=%.2f)",
			wn.Selector, parent.Selector, h.side, h.childEdge, h.parentEdge)
		out = append(out, LayoutIssue{
			Type: "parent_overflow", Selector: wn.Selector, Detail: detail,
			Edge: h.side, OverflowPx: h.overflowPx, ChildEdge: h.childEdge, LimitEdge: h.parentEdge,
			Node: layoutIssueNode(wn), ParentSelector: parent.Selector,
		})
	}
	return out
}

// siblingOverlaps は checkable の全ペアのうち、祖先・子孫の関係にないものの矩形交差を
// 幅・高さともに layoutSlopPx 超のとき sibling_overlap として返す。祖先判定は ignore 前の
// 元リストの parent 参照（先勝ち）をたどる。
func siblingOverlaps(checkable, all []WebNode) []LayoutIssue {
	parentOf := make(map[string]string, len(all))
	for _, wn := range all {
		if _, ok := parentOf[wn.Selector]; !ok {
			parentOf[wn.Selector] = wn.Parent
		}
	}
	isAncestor := func(anc, sel string) bool {
		visited := map[string]bool{sel: true}
		for cur := parentOf[sel]; cur != "" && !visited[cur]; cur = parentOf[cur] {
			if cur == anc {
				return true
			}
			visited[cur] = true
		}
		return false
	}

	var out []LayoutIssue
	for i, a := range checkable {
		for _, b := range checkable[i+1:] {
			iw := min(a.X+a.W, b.X+b.W) - max(a.X, b.X)
			ih := min(a.Y+a.H, b.Y+b.H) - max(a.Y, b.Y)
			if iw <= layoutSlopPx || ih <= layoutSlopPx {
				continue
			}
			if isAncestor(a.Selector, b.Selector) || isAncestor(b.Selector, a.Selector) {
				continue
			}
			detail := fmt.Sprintf("selector %q overlaps %q (intersection w=%.2f, h=%.2f)", a.Selector, b.Selector, iw, ih)
			out = append(out, LayoutIssue{
				Type: "sibling_overlap", Selector: a.Selector, Detail: detail,
				OverflowPx: min(iw, ih), Node: layoutIssueNode(a),
			})
		}
	}
	return out
}

// LimitLayoutIntegrityIssues は layout_integrity の issues を maxDetails 件に切り詰める。
// maxDetails <= 0 のときは無制限（現行どおり全件）。issue_count は触らない
// （呼び出し側が総数を残し、表示が一部だと分かるようにする。Issue #679）。
// 省略件数は omitted（0 のときは応答に issues_omitted を載せる必要なし。Issue #698）。
func LimitLayoutIntegrityIssues(issues []LayoutIssue, maxDetails int) (limited []LayoutIssue, omitted int) {
	keep, omitted := limitMaxKeep(len(issues), maxDetails)
	if omitted == 0 {
		return issues, 0
	}
	return issues[:keep], omitted
}
