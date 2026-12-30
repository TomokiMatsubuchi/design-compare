package comparator

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
)

type FigmaNode struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	W      float64 `json:"w"`
	H      float64 `json:"h"`
	Parent string  `json:"parent,omitempty"`
}

type WebNode struct {
	Selector string  `json:"selector"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	W        float64 `json:"w"`
	H        float64 `json:"h"`
	Parent   string  `json:"parent,omitempty"`
}

// MismatchedNode は tolerance 超過で不一致になった Figma/Web ペアの
// 機械可読な幾何差分。details の "geometric diff … (dx: …)" と同じ数値を
// 文字列パースなしで扱うためのフィールド。
// Space は比較空間: "relative"（親ボックス比）または "absolute"（生 px）。
// dx/dy/dw/dh の単位はこの値に従う。
type MismatchedNode struct {
	FigmaID     string  `json:"figma_id"`
	FigmaName   string  `json:"figma_name"`
	WebSelector string  `json:"web_selector"`
	Diff        float64 `json:"diff"`
	DX          float64 `json:"dx"`
	DY          float64 `json:"dy"`
	DW          float64 `json:"dw"`
	DH          float64 `json:"dh"`
	Space       string  `json:"space"` // "relative" | "absolute"
}

// MismatchPair は layout_tree の不一致 2 分岐（tolerance 超過 / Web 候補枯渇）を
// 機械可読に返す。details の free-text と同じ対象を文字列パースなしで特定できる。
// Reason は "exceeds_tolerance" または "no_unused_web_elements"。
// Space は exceeds_tolerance 時のみ: "relative"（親ボックス比）または "absolute"（生 px）。
type MismatchPair struct {
	FigmaID       string   `json:"figma_id"`
	FigmaName     string   `json:"figma_name"`
	WebSelector   string   `json:"web_selector,omitempty"` // 候補枯渇時は空
	GeometricDiff float64  `json:"geometric_diff,omitempty"`
	Tolerance     *float64 `json:"tolerance,omitempty"` // 超過時のみ設定（0 も省略しない）
	Reason        string   `json:"reason"`
	Space         string   `json:"space,omitempty"` // "relative" | "absolute"（超過時のみ）
}

// MatchedPair は layout_tree で tolerance 以内に一致した Figma/Web ペアを
// 機械可読に返す。details の "Matched: '<figma>' ↔ '<selector>'" と同じ対応を
// 文字列パースなしで扱うためのフィールド。
type MatchedPair struct {
	FigmaName   string `json:"figma_name"`
	WebSelector string `json:"web_selector"`
}

type LayoutTreeResult struct {
	MatchRate              float64          `json:"match_rate"`
	Status                 string           `json:"status"`
	Details                []string         `json:"details"`
	MatchedNodes           int              `json:"matched_nodes"`
	TotalNodes             int              `json:"total_nodes"`
	IgnoredCount           int              `json:"ignored_count"`
	IgnoredNodes           []string         `json:"ignored_nodes,omitempty"`
	UnmatchedIgnores       []string         `json:"unmatched_ignores,omitempty"`
	UnmatchedIgnoreRegions []string         `json:"unmatched_ignore_regions,omitempty"`
	ExtraWebCount          int              `json:"extra_web_count"`
	ExtraWebNodes          []string         `json:"extra_web_nodes,omitempty"`
	MismatchedNodes        []MismatchedNode `json:"mismatched_nodes,omitempty"`
	MismatchedPairs        []MismatchPair   `json:"mismatched_pairs,omitempty"`
	MatchedPairs           []MatchedPair    `json:"matched_pairs,omitempty"`
	ZeroGeometryWarning    string           `json:"zero_geometry_warning,omitempty"`
	ZeroGeometryNodes      int              `json:"zero_geometry_nodes,omitempty"`
	CanvasOffsetWarning    string           `json:"canvas_offset_warning,omitempty"`
	UnresolvedParentRefs   []string         `json:"unresolved_parent_refs,omitempty"`
	DuplicateIdentifiers   []string         `json:"duplicate_node_identifiers,omitempty"`
	DuplicateWebSelectors  []string         `json:"duplicate_web_selectors,omitempty"`
	// DuplicateIDs は DuplicateIdentifiers の Figma 側を接頭辞なしで返す
	// （duplicate_ids）。DuplicateSelectors は DuplicateWebSelectors と同じ
	// 接頭辞なし selector 一覧（duplicate_selectors）。いずれも合否・親解決は変えない。
	DuplicateIDs       []string `json:"duplicate_ids,omitempty"`
	DuplicateSelectors []string `json:"duplicate_selectors,omitempty"`
	AbsoluteModePairs  int      `json:"absolute_mode_pairs"`
	// AbsoluteModeNodes は絶対座標（生 px）空間で比較した Figma ノード名。
	// 件数は AbsoluteModePairs と一致する。
	AbsoluteModeNodes []string `json:"absolute_mode_nodes,omitempty"`
}

const zeroGeometryWarningMsgFigma = `Most Figma nodes have zero width/height; check the layout JSON keys are {"id","name","x","y","w","h","parent"}`

// zeroGeometryWarningMsgWeb は Web 側が過半数ゼロ幾何のときに返す。キー名は
// Figma (id/name) と異なるため、修正対象を取り違えないよう別文言にする。
const zeroGeometryWarningMsgWeb = `Most Web nodes have zero width/height; check the layout JSON keys are {"selector","x","y","w","h","parent"}`

// CompareLayoutTrees performs structural layout comparison on element hierarchies.
// countExtraWeb が true の場合、どの Figma ノードにもマッチしなかった Web ノード
// （実装側の余分な要素）を一致率の分母 (totalCompared) に加算する。余分な Web ノードの
// セレクタは countExtraWeb の指定に関わらず ExtraWebCount / ExtraWebNodes にも
// 構造化して返す（details の free-text と同じ情報を文字列パースなしで扱えるようにする）。
// ignoreList の末尾が '*' のエントリはプレフィックス一致として扱われ、命名規則に従う
// グループ（例: '.ad-*'、'Icon/*'）を全要素列挙なしで除外できる。プレフィックスに
// 一致するノードが1つも無い場合のみ UnmatchedIgnores に入る。
// ignoreRegions は画像モードの ignore_region 相当の領域除外で、BoundingBox の
// 中心点が領域内にあるノードを両側から除外する（除外数は IgnoredCount に加算し、
// 識別子は IgnoredNodes に figma:<id> / web:<selector> として入れる）。
// どのノード中心とも重ならない領域は UnmatchedIgnoreRegions に "x,y,w,h" で入る
// （ignore_nodes の unmatched_ignores / 画像モードの out_of_bounds_regions と同種）。
// セレクタ名が不明な動的要素（日付・広告バナー等）を領域だけで除外できる。
// 同一 selector が入力内で 2 回以上現れても親解決は先勝ちのまま（status / match_rate は
// 変えない）だが、DuplicateWebSelectors に接頭辞なしの selector を初出順で返す。
// DuplicateIdentifiers（Figma: '…' / Web: '…' 形式）と対象は同じで、mismatched_pairs の
// web_selector と文字列加工なしに突き合わせられる形がこちら。
// DuplicateIDs / DuplicateSelectors はそれぞれ接頭辞なしの Figma id / Web selector
// 一覧（duplicate_ids / duplicate_selectors）で、対象・順序は上記と一致する。
// absoluteTolerancePx は、親が無い（または親の幅・高さが 0 の）ために生 px 空間で
// 比較されたペアにだけ適用する L2 距離の許容差（単位 px）。相対比率で比較された
// ペアには従来どおり tolerance（0.0–1.0 の比率）を使う。範囲検証は呼び出し元
// (main.go) で行われるため、ここでは負値の補完は行わない。
//
// RoundMatchRateDisplay は表示 match_rate (%.2f) と同じ小数第2位に丸める。
// 合否判定を表示桁と一致させるために使う。match_rate_value には適用しない。
func RoundMatchRateDisplay(rate float64) float64 {
	return math.Round(rate*100) / 100
}

// hasNonFiniteGeometry は座標・サイズ、または x+w / y+h の和が NaN/Inf の
// とき true を返す。和まで見るのは、有限な 1e308 同士の加算でもオーバーフローで
// +Inf になり、応答の overflow_px がマーシャル不能になるため。
func hasNonFiniteGeometry(x, y, w, h float64) bool {
	for _, v := range [...]float64{x, y, w, h, x + w, y + h} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return true
		}
	}
	return false
}

// DefaultMaxMatchedDetails は details の一致ペア行 ("Matched: '…'") の既定上限。
// 件数は matched_nodes / matched_pairs に構造化して残るため、行を省略しても
// 一致数は失われない。呼び出し元が上限を指定しない場合はこの値を使う。
const DefaultMaxMatchedDetails = 20

// maxLayoutNodes は layout_tree 比較で受理する Figma / Web 各側のノード数上限。
// マッチングが総当たり O(n²) のため、ノード数が増えると応答時間が二乗で伸びる。
const maxLayoutNodes = 20000

// CompareLayoutTrees は構造比較を行う。省略可能な第 9 引数
// maxMatchedDetails を渡すと details の一致ペア行の上限を上書きする
// (0 以下は無制限)。省略時は DefaultMaxMatchedDetails。matched_pairs /
// matched_nodes は上限の影響を受けず全件返す。
func CompareLayoutTrees(figmaJSON, webJSON string, tolerance float64, absoluteTolerancePx float64, passRate float64, ignoreList []string, countExtraWeb bool, ignoreRegions []Region, maxMatchedDetails ...int) (*LayoutTreeResult, error) {
	maxMatched := DefaultMaxMatchedDetails
	if len(maxMatchedDetails) > 0 {
		maxMatched = maxMatchedDetails[0]
	}
	// tolerance / passRate の範囲検証は呼び出し元 (main.go) で行われるため、
	// ここでは負値のデフォルト補完は不要。

	// 一部エディタ・ツール (PowerShell 等) は UTF-8 BOM 付きで JSON を書き出す。
	// encoding/json は BOM を拒否するため、パース前に先頭の U+FEFF を除去する。
	figmaJSON = strings.TrimPrefix(figmaJSON, "\uFEFF")
	webJSON = strings.TrimPrefix(webJSON, "\uFEFF")

	// 配列全体ではなく要素ごとに Unmarshal し、型不一致の原因要素を特定する。
	// 配列構造の崩れ（syntax error）は従来どおり配列全体のエラーにする。
	// 配列内の JSON null はゼロ値ノードにしない。値スライスだと null が
	// id/selector 空・w/h=0 のノードになり、Figma 側は total_nodes に加算され、
	// Web 側は extra 扱いで分母に乗らず誤った 100% になる。
	fNodes, err := parseFigmaLayoutNodes(figmaJSON)
	if err != nil {
		return nil, err
	}
	wNodes, err := parseWebLayoutNodes(webJSON)
	if err != nil {
		return nil, err
	}

	// 総当たりマッチング O(n²) のため、比較に入る前にノード数を制限する。
	if len(fNodes) > maxLayoutNodes {
		return nil, fmt.Errorf("figma_layout has %d nodes; maximum is %d, split the capture or reduce the node list", len(fNodes), maxLayoutNodes)
	}
	if len(wNodes) > maxLayoutNodes {
		return nil, fmt.Errorf("web_layout has %d nodes; maximum is %d, split the capture or reduce the node list", len(wNodes), maxLayoutNodes)
	}

	// BoundingBox の幅・高さは負になり得ない。負値は座標とサイズの取り違え等の
	// 入力ミスであり、相対比率が負のままマッチングに混ぜると偽不一致・偽一致になる。
	// w/h=0 は collapsed ノードとして許容し、負値のみ拒否する。
	for _, fn := range fNodes {
		if fn.W < 0 || fn.H < 0 {
			return nil, fmt.Errorf("Figma node %q has negative width/height (w=%g, h=%g)", fn.Name, fn.W, fn.H)
		}
		if hasNonFiniteGeometry(fn.X, fn.Y, fn.W, fn.H) {
			return nil, fmt.Errorf("Figma node %q has non-finite geometry (x=%g, y=%g, w=%g, h=%g)", fn.Name, fn.X, fn.Y, fn.W, fn.H)
		}
	}
	for _, wn := range wNodes {
		if wn.W < 0 || wn.H < 0 {
			return nil, fmt.Errorf("Web node %q has negative width/height (w=%g, h=%g)", wn.Selector, wn.W, wn.H)
		}
		if hasNonFiniteGeometry(wn.X, wn.Y, wn.W, wn.H) {
			return nil, fmt.Errorf("Web node %q has non-finite geometry (x=%g, y=%g, w=%g, h=%g)", wn.Selector, wn.X, wn.Y, wn.W, wn.H)
		}
	}

	// 親参照用インデックスは ignore フィルタ前の元リストから一度だけ構築する。
	// 除外はマッチング対象から外すだけにし、親の座標解決は元ジオメトリを使う。
	// フィルタ後リストから作ると、除外された親を持つ子が親解決に失敗し
	// 絶対座標モードへ静かに落ちる（片側だけ除外すると非対称になる）。
	// 同一キー（Figma ID / Web セレクタ）が重複する場合は先勝ちとし、線形走査で
	// 「最初に見つかったノード」を返していた従来挙動を維持する。
	figmaByID := indexFigmaNodesByID(fNodes)
	webBySelector := indexWebNodesBySelector(wNodes)
	// 親インデックス元のリストで重複を検出し、先勝ちで黙って解釈しないよう通知する。
	// 合否・座標解決は変えず、unresolved_parent_refs と同種の誤用検出。
	duplicateIdentifiers := collectDuplicateIdentifiers(fNodes, wNodes)
	duplicateWebSelectors := collectDuplicateWebSelectors(wNodes)
	duplicateIDs := collectDuplicateFigmaIDs(fNodes)

	// フィルタ後に片側が空でも、元から空だった側と全件除外を取り違えないよう
	// ignore_nodes / ignore_region 適用前の件数を残す。
	origFigmaCount := len(fNodes)
	origWebCount := len(wNodes)

	// ignoreList に基づいてノードを除外し、適用結果（除外数・無効なエントリ）を集計する。
	// 末尾が '*' のエントリはプレフィックス一致（例: '.ad-*' は '.ad-banner' に一致）として
	// 扱い、命名規則に従うグループ（広告・計測タグ等）を列挙なしで除外できる。
	// 途中の '*' や '?' はワイルドカードではなく通常の完全一致扱いとする。
	// ignore_region のヒット数は ignore_nodes 適用前の入力ノードで数える。
	// 除外後の残りだけで数えると、ignore_nodes で除外済みのノードだけを覆う領域が
	// unmatched_ignore_regions に誤報告される。
	regionHits := make([]int, len(ignoreRegions))
	if len(ignoreRegions) > 0 {
		for _, fn := range fNodes {
			boundingBoxCenterInRegions(fn.X, fn.Y, fn.W, fn.H, ignoreRegions, regionHits)
		}
		for _, wn := range wNodes {
			boundingBoxCenterInRegions(wn.X, wn.Y, wn.W, wn.H, ignoreRegions, regionHits)
		}
	}

	var ignoredCount int
	var ignoredNodes []string
	var unmatchedIgnores []string
	if len(ignoreList) > 0 {
		matcher := newIgnoreMatcher(ignoreList)

		// ノード側の識別値（raw + clean）を集め、ignore エントリが実際に
		// どれかのノードに一致したかの判定に使う
		nodeValues := make(map[string]bool)
		for _, fn := range fNodes {
			nodeValues[fn.ID] = true
			nodeValues[fn.Name] = true
			nodeValues[cleanNodeName(fn.ID)] = true
			nodeValues[cleanNodeName(fn.Name)] = true
		}
		for _, wn := range wNodes {
			nodeValues[wn.Selector] = true
			nodeValues[cleanNodeName(wn.Selector)] = true
		}

		var filteredFNodes []FigmaNode
		for _, fn := range fNodes {
			if matcher.matches(fn.ID) || matcher.matches(fn.Name) {
				ignoredCount++
				ignoredNodes = append(ignoredNodes, ignoredFigmaID(fn))
				continue
			}
			filteredFNodes = append(filteredFNodes, fn)
		}
		fNodes = filteredFNodes

		var filteredWNodes []WebNode
		for _, wn := range wNodes {
			if matcher.matches(wn.Selector) {
				ignoredCount++
				ignoredNodes = append(ignoredNodes, ignoredWebID(wn))
				continue
			}
			filteredWNodes = append(filteredWNodes, wn)
		}
		wNodes = filteredWNodes

		unmatchedIgnores = matcher.unmatched(nodeValues)
	}

	// ignore_region による領域除外: BoundingBox の中心点が領域内にあるノードを
	// 両側から除外し、ignore_nodes と同じく IgnoredCount に加算する。セレクタ名が
	// 分からない動的要素（日付・広告バナー等）を領域だけで除外できるようにする。
	// 領域ごとに両側のヒット数を数え、1件も一致しなかった領域は座標ミス等の
	// 可能性が高いため UnmatchedIgnoreRegions に報告する。全件除外された場合は
	// 下の skipped 判定にそのまま乗る。
	var unmatchedIgnoreRegions []string
	if len(ignoreRegions) > 0 {
		var filteredFNodes []FigmaNode
		for _, fn := range fNodes {
			if boundingBoxCenterInRegions(fn.X, fn.Y, fn.W, fn.H, ignoreRegions, nil) {
				ignoredCount++
				ignoredNodes = append(ignoredNodes, ignoredFigmaID(fn))
				continue
			}
			filteredFNodes = append(filteredFNodes, fn)
		}
		fNodes = filteredFNodes

		var filteredWNodes []WebNode
		for _, wn := range wNodes {
			if boundingBoxCenterInRegions(wn.X, wn.Y, wn.W, wn.H, ignoreRegions, nil) {
				ignoredCount++
				ignoredNodes = append(ignoredNodes, ignoredWebID(wn))
				continue
			}
			filteredWNodes = append(filteredWNodes, wn)
		}
		wNodes = filteredWNodes

		for i, r := range ignoreRegions {
			if regionHits[i] == 0 {
				unmatchedIgnoreRegions = append(unmatchedIgnoreRegions, fmt.Sprintf("%d,%d,%d,%d", r.X, r.Y, r.W, r.H))
			}
		}
	}

	// width/height など必須キー欠落は parse 時点で入力エラーになる。
	// 必須キーは揃っているが過半数が明示的な w/h=0 なら、差分 0・一致率 100% に
	// なり得るため、非破壊の警告を応答へ載せる（status は変えない）。
	// 判定は ignore_nodes / ignore_region で除外した後の残存ノードで行う。
	// 除外したゼロ幾何ノードで警告が残ると、正しく合格した比較が無効扱いになる。
	// 全件除外された場合は残存ノードが無いため警告は出ない（skipped の details が理由を示す）。
	zeroGeometryWarning := zeroGeometryWarningIfMajority(fNodes, wNodes)
	zeroGeometryNodes := countZeroGeometryNodes(fNodes, wNodes)
	zeroGeometryDetail := ""
	if zeroGeometryNodes > 0 {
		zeroGeometryDetail = fmt.Sprintf("%d node(s) have zero width/height (w/h <= 0); hidden or collapsed elements capture as zero geometry and are counted as mismatches; use ignore_nodes to exclude them", zeroGeometryNodes)
	}

	unresolvedParentRefs := collectUnresolvedParentRefs(fNodes, wNodes, figmaByID, webBySelector)

	if len(fNodes) == 0 || len(wNodes) == 0 {
		origEmptyFigma := origFigmaCount == 0
		origEmptyWeb := origWebCount == 0
		// 元から空の側がある場合は入力不足が主因。除外件数があっても
		// 「全件除外」と誤報せず、空側を明示する mismatch にする。
		if origEmptyFigma || origEmptyWeb {
			var emptyDetail string
			switch {
			case origEmptyFigma && origEmptyWeb:
				emptyDetail = "Both Figma and Web layout node data are empty"
			case origEmptyFigma:
				emptyDetail = "Figma layout node data is empty"
				if ignoredCount > 0 {
					emptyDetail += fmt.Sprintf(" (and %s by ignore_nodes / ignore_region on the Web side)", ignoredNodesWerePhrase(ignoredCount))
				}
			default:
				emptyDetail = "Web layout node data is empty"
				if ignoredCount > 0 {
					emptyDetail += fmt.Sprintf(" (and %s by ignore_nodes / ignore_region on the Figma side)", ignoredNodesWerePhrase(ignoredCount))
				}
			}
			emptyDetails := []string{emptyDetail}
			if zeroGeometryDetail != "" {
				emptyDetails = append(emptyDetails, zeroGeometryDetail)
			}
			return &LayoutTreeResult{
				MatchRate:              0,
				Status:                 "mismatch",
				Details:                emptyDetails,
				IgnoredCount:           ignoredCount,
				IgnoredNodes:           ignoredNodes,
				UnmatchedIgnores:       unmatchedIgnores,
				UnmatchedIgnoreRegions: unmatchedIgnoreRegions,
				ZeroGeometryWarning:    zeroGeometryWarning,
				ZeroGeometryNodes:      zeroGeometryNodes,
				UnresolvedParentRefs:   unresolvedParentRefs,
				DuplicateIdentifiers:   duplicateIdentifiers,
				DuplicateWebSelectors:  duplicateWebSelectors,
				DuplicateIDs:           duplicateIDs,
				DuplicateSelectors:     duplicateWebSelectors,
			}, nil
		}
		// 両側とも元から非空で、ignore により比較対象が無くなった場合のみ
		// 実装不一致と区別して skipped にする。ノードを減らすのは ignore_nodes /
		// ignore_region だけで、どちらも除外のたびに ignoredCount を加算するため、
		// 元から両側が非空で比較対象が無くなった場合は必ず ignoredCount > 0 になる。
		if ignoredCount > 0 {
			side := "Figma and Web"
			switch {
			case len(fNodes) == 0 && len(wNodes) != 0:
				side = "Figma"
			case len(fNodes) != 0 && len(wNodes) == 0:
				side = "Web"
			}
			skippedDetails := []string{fmt.Sprintf("All %s nodes were excluded by ignore_nodes / ignore_region (%s); no comparison pairs left", side, ignoredNodesInTotalPhrase(ignoredCount))}
			if zeroGeometryDetail != "" {
				skippedDetails = append(skippedDetails, zeroGeometryDetail)
			}
			return &LayoutTreeResult{
				MatchRate:              0,
				Status:                 "skipped",
				Details:                skippedDetails,
				IgnoredCount:           ignoredCount,
				IgnoredNodes:           ignoredNodes,
				UnmatchedIgnores:       unmatchedIgnores,
				UnmatchedIgnoreRegions: unmatchedIgnoreRegions,
				ZeroGeometryWarning:    zeroGeometryWarning,
				ZeroGeometryNodes:      zeroGeometryNodes,
				UnresolvedParentRefs:   unresolvedParentRefs,
				DuplicateIdentifiers:   duplicateIdentifiers,
				DuplicateWebSelectors:  duplicateWebSelectors,
				DuplicateIDs:           duplicateIDs,
				DuplicateSelectors:     duplicateWebSelectors,
			}, nil
		}
	}

	// 2. マッチング処理
	var matchedCount int
	var totalCompared int
	var absoluteModePairs int
	var absoluteModeNodes []string
	var matchedPairDetails []string
	var matchedPairs []MatchedPair
	var mismatchDetails []string
	var extraWebDetails []string
	var mismatchedNodes []MismatchedNode
	var mismatchedPairs []MismatchPair
	var absoluteDiffs []absolutePairDiff

	// 使用済みWebノードを追跡し、1対1対応を保証する（重複マッチによる一致率水増しを防ぐ）
	usedWeb := make(map[int]bool)
	// tolerance 超過で報告した相手 Web ノード。一致時の usedWeb とは別に持ち、
	// 不一致相手を extra に二重計上しない（Issue #642）。
	mismatchPartnerWeb := make(map[int]bool)

	// Figma 配列順に依存しない大域貪欲マッチング（Issue #1115）。
	// 全 (Figma, Web) ペアの幾何差分を先に計算し、(diff 昇順, fi 昇順, wi 昇順) で
	// 並べて先頭から走査する。fi も wi も未割当のペアだけを確定するため、
	// 割当結果は Figma 配列の並び順に依存しない。tolerance 超過のペアも確定し、
	// no_unused_web_elements は Web 総数が Figma より少ない場合のみ残る。
	type matchCandidate struct {
		fi, wi                     int
		diff                       float64
		dx, dy, dw, dh             float64
		cmpXF, cmpYF, cmpWF, cmpHF float64
		cmpXW, cmpYW, cmpWW, cmpHW float64
		abs                        bool
	}
	var candidates []matchCandidate
	for fi, fn := range fNodes {
		// 親要素に対する相対サイズと相対座標を計算
		parentF := getFigmaParent(fn, figmaByID)
		relX_f, relY_f, relW_f, relH_f, figmaAbs := getFigmaRelativeCoords(fn, parentF)
		for wi, wn := range wNodes {
			parentW := getWebParent(wn, webBySelector)
			relX_w, relY_w, relW_w, relH_w, webAbs := getWebRelativeCoords(wn, parentW)

			// 座標空間の対称性を保証する:
			// getFigmaRelativeCoords / getWebRelativeCoords は、親が無い（またはサイズ0の）
			// ノードについては相対比率の代わりに絶対座標を返す。ペアの片側だけが絶対座標
			// モードの場合、絶対px値と比率(0〜1)を直接減算する非対称な比較となり常に不一致に
			// なるため、どちらか一方が絶対モードなら両側を絶対座標空間にそろえてから差分を取る。
			cmpX_f, cmpY_f, cmpW_f, cmpH_f := relX_f, relY_f, relW_f, relH_f
			cmpX_w, cmpY_w, cmpW_w, cmpH_w := relX_w, relY_w, relW_w, relH_w
			if figmaAbs != webAbs {
				cmpX_f, cmpY_f, cmpW_f, cmpH_f = fn.X, fn.Y, fn.W, fn.H
				cmpX_w, cmpY_w, cmpW_w, cmpH_w = wn.X, wn.Y, wn.W, wn.H
			}

			// 相対的な位置・サイズの差を計算 (L2距離)
			diffX := cmpX_f - cmpX_w
			diffY := cmpY_f - cmpY_w
			diffW := cmpW_f - cmpW_w
			diffH := cmpH_f - cmpH_w
			diff := math.Sqrt(diffX*diffX + diffY*diffY + diffW*diffW + diffH*diffH)

			candidates = append(candidates, matchCandidate{
				fi: fi, wi: wi, diff: diff,
				dx: diffX, dy: diffY, dw: diffW, dh: diffH,
				cmpXF: cmpX_f, cmpYF: cmpY_f, cmpWF: cmpW_f, cmpHF: cmpH_f,
				cmpXW: cmpX_w, cmpYW: cmpY_w, cmpWW: cmpW_w, cmpHW: cmpH_w,
				// 片側でも絶対座標なら実効比較は生ピクセル空間（tolerance は px に対して適用）。
				abs: figmaAbs || webAbs,
			})
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].diff != candidates[j].diff {
			return candidates[i].diff < candidates[j].diff
		}
		if candidates[i].fi != candidates[j].fi {
			return candidates[i].fi < candidates[j].fi
		}
		return candidates[i].wi < candidates[j].wi
	})
	assignedIdx := make([]int, len(fNodes))
	for i := range assignedIdx {
		assignedIdx[i] = -1
	}
	assignedWeb := make([]bool, len(wNodes))
	for k := range candidates {
		c := candidates[k]
		if assignedIdx[c.fi] >= 0 || assignedWeb[c.wi] {
			continue
		}
		assignedIdx[c.fi] = k
		assignedWeb[c.wi] = true
	}

	// 各Figmaノードと、大域貪欲で確定した対応 Web 要素を比較する。
	// ループは Figma 配列順のままだが、割当は candidates 側で決まっているため
	// 結果は配列順に依存しない。
	for fi, fn := range fNodes {
		totalCompared++

		var bestMatchSelector string
		var bestMatchIdx int = -1
		var minDiff float64 = math.MaxFloat64
		var bestDiffX, bestDiffY, bestDiffW, bestDiffH float64
		var bestCmpXF, bestCmpYF, bestCmpWF, bestCmpHF float64
		var bestCmpXW, bestCmpYW, bestCmpWW, bestCmpHW float64
		var bestAbs bool

		if k := assignedIdx[fi]; k >= 0 {
			c := candidates[k]
			minDiff = c.diff
			bestDiffX, bestDiffY, bestDiffW, bestDiffH = c.dx, c.dy, c.dw, c.dh
			bestCmpXF, bestCmpYF, bestCmpWF, bestCmpHF = c.cmpXF, c.cmpYF, c.cmpWF, c.cmpHF
			bestCmpXW, bestCmpYW, bestCmpWW, bestCmpHW = c.cmpXW, c.cmpYW, c.cmpWW, c.cmpHW
			bestMatchSelector = wNodes[c.wi].Selector
			bestMatchIdx = c.wi
			bestAbs = c.abs
		}

		if bestMatchIdx >= 0 && bestAbs {
			absoluteModePairs++
			absoluteModeNodes = append(absoluteModeNodes, fn.Name)
		}

		// 絶対座標（生 px）で比較したペアには px 許容差を、比率で比較したペアには
		// tolerance を適用する。候補が無い場合 bestAbs は false のままとなり、
		// minDiff は math.MaxFloat64 のため通常は一致しない。
		pairTolerance := tolerance
		if bestAbs {
			pairTolerance = absoluteTolerancePx
		}
		if bestMatchIdx >= 0 && bestAbs {
			absoluteDiffs = append(absoluteDiffs, absolutePairDiff{
				dx: bestDiffX, dy: bestDiffY, dw: bestDiffW, dh: bestDiffH,
				mismatched: minDiff > pairTolerance,
			})
		}
		// 許容誤差以内なら「テンプレートとして同じ位置・サイズで配置されている」と判定
		if bestMatchIdx >= 0 && minDiff <= pairTolerance {
			matchedCount++
			// マッチしたWebノードを使用済みとしてマーク
			if bestMatchIdx >= 0 {
				usedWeb[bestMatchIdx] = true
			}
			// 一致したペア（Figmaノード名 ↔ Webセレクタ）を details に出力する。
			// 同じ対応を matched_pairs でも返し、文字列パースなしで扱えるようにする。
			matchedPairDetails = append(matchedPairDetails, fmt.Sprintf("Matched: '%s' ↔ '%s'", fn.Name, bestMatchSelector))
			matchedPairs = append(matchedPairs, MatchedPair{
				FigmaName:   fn.Name,
				WebSelector: bestMatchSelector,
			})
		} else if bestMatchIdx == -1 {
			// 比較候補（未使用のWebノード）が残っていないケース（Web側のノードがFigma側より少ない等）。
			// このとき bestMatchSelector / minDiff は初期値（空文字・math.MaxFloat64）のまま意味を
			// なさないため、幾何差分ではなく「候補が枯渇した」ことを明示するメッセージを出す。
			mismatchDetails = append(mismatchDetails, fmt.Sprintf("Figma Node '%s' did not match any Web element: no unused Web element is left to compare (Web side has fewer elements than the Figma side)", fn.Name))
			mismatchedPairs = append(mismatchedPairs, MismatchPair{
				FigmaID:   fn.ID,
				FigmaName: fn.Name,
				Reason:    "no_unused_web_elements",
			})
		} else {
			// 判定は相対座標・相対サイズの幾何差分（L2距離）のみで行われるため、データモデルに
			// 存在しない「type config」等の文言は出さず、許容差（tolerance）を超過した旨を示す。
			// 不一致の相手側は実装側の余分要素ではない（Issue #642）。usedWeb には載せない。
			mismatchPartnerWeb[bestMatchIdx] = true
			bestWeb := wNodes[bestMatchIdx]
			space := "relative"
			if bestAbs {
				space = "absolute"
			}
			// 比較空間を詳細に明記する。絶対座標で比較したペアは px の bbox を、
			// 比率で比較したペアは実際に比較した親比の値を出す（絶対 px を並べると
			// 同値なのに dx が非ゼロに見え、親サイズ差が原因だと読めない）。
			// dx/dy/dw/dh の単位も空間に合わせて ratio / px を付ける。
			var mismatchDetail string
			if bestAbs {
				mismatchDetail = fmt.Sprintf("Figma Node '%s' did not match closest Web element '%s': geometric diff %.2f exceeds tolerance %.2f (absolute: figma (px): x=%g y=%g w=%g h=%g / web (px): x=%g y=%g w=%g h=%g; dx: %.2f (px), dy: %.2f (px), dw: %.2f (px), dh: %.2f (px))", fn.Name, bestMatchSelector, minDiff, pairTolerance, fn.X, fn.Y, fn.W, fn.H, bestWeb.X, bestWeb.Y, bestWeb.W, bestWeb.H, bestDiffX, bestDiffY, bestDiffW, bestDiffH)
			} else {
				mismatchDetail = fmt.Sprintf("Figma Node '%s' did not match closest Web element '%s': geometric diff %.2f exceeds tolerance %.2f (relative: compared as parent ratios (figma: x=%.3f y=%.3f w=%.3f h=%.3f / web: x=%.3f y=%.3f w=%.3f h=%.3f); dx: %.2f (ratio), dy: %.2f (ratio), dw: %.2f (ratio), dh: %.2f (ratio))", fn.Name, bestMatchSelector, minDiff, tolerance, bestCmpXF, bestCmpYF, bestCmpWF, bestCmpHF, bestCmpXW, bestCmpYW, bestCmpWW, bestCmpHW, bestDiffX, bestDiffY, bestDiffW, bestDiffH)
			}
			mismatchDetails = append(mismatchDetails, mismatchDetail)
			mismatchedNodes = append(mismatchedNodes, MismatchedNode{
				FigmaID:     fn.ID,
				FigmaName:   fn.Name,
				WebSelector: bestMatchSelector,
				Diff:        minDiff,
				DX:          bestDiffX,
				DY:          bestDiffY,
				DW:          bestDiffW,
				DH:          bestDiffH,
				Space:       space,
			})
			tol := pairTolerance
			mismatchedPairs = append(mismatchedPairs, MismatchPair{
				FigmaID:       fn.ID,
				FigmaName:     fn.Name,
				WebSelector:   bestMatchSelector,
				GeometricDiff: minDiff,
				Tolerance:     &tol,
				Reason:        "exceeds_tolerance",
				Space:         space,
			})
		}
	}

	// 1対1マッチング後に使用されなかったWebノード（実装側の余分な要素）を報告する。
	// details の free-text に加え、クライアントが文字列パースなしで対象を特定できる
	// ようセレクタを構造化フィールド (ExtraWebCount / ExtraWebNodes) 用にも収集する。
	// tolerance 超過の不一致相手はここに含めない（不一致として既に計上済み）。
	var extraWebSelectors []string
	for wi, wn := range wNodes {
		if !usedWeb[wi] && !mismatchPartnerWeb[wi] {
			extraWebDetails = append(extraWebDetails, fmt.Sprintf("Web Node '%s' did not match any Figma node (extra element in implementation)", wn.Selector))
			extraWebSelectors = append(extraWebSelectors, wn.Selector)
		}
	}

	// countExtraWeb=true の場合、未マッチのWebノード（実装側の余分な要素）を一致率の
	// 分母 (totalCompared) に加算し、余分な要素が一致率に反映されるようにする。
	if countExtraWeb {
		for wi := range wNodes {
			if !usedWeb[wi] && !mismatchPartnerWeb[wi] {
				totalCompared++
			}
		}
	}

	matchRate := (float64(matchedCount) / float64(totalCompared)) * 100.0
	status := "success"
	// 合否は表示 match_rate (%.2f) と同じ桁に丸めた値で判定する (Issue #233)
	if RoundMatchRateDisplay(matchRate) < passRate { // 合格ライン（パラメータ化）
		status = "mismatch"
	}

	// 構造化ディテール作成（合格ラインも併記し、details だけで合否理由が読めるようにする）
	summaryDetail := fmt.Sprintf("Matched %d out of %d layout nodes (required pass rate: %.2f%%).", matchedCount, totalCompared, passRate)
	summaryDetail += duplicateWebSelectorsSummaryNote(duplicateWebSelectors)

	details := []string{summaryDetail}
	if zeroGeometryDetail != "" {
		details = append(details, zeroGeometryDetail)
	}
	canvasOffsetWarning := canvasOffsetWarningMsg(absoluteDiffs)
	if canvasOffsetWarning != "" {
		details = append(details, canvasOffsetWarning)
	}
	// 不一致と余分なWebノードを一致ペアより先に置く。ノード数が多いページで
	// "Matched: …" の羅列の後ろに失敗行が埋もれないようにする。
	// absolute 座標の注記も一致ペアより前に置くが、不一致・余分なWebノードより
	// 後ろに置くことで、max_details の切り詰め時に注記が失敗行より優先されないようにする。
	details = append(details, mismatchDetails...)
	details = append(details, extraWebDetails...)
	if absoluteModePairs > 0 {
		details = append(details, fmt.Sprintf("%d pair(s) were compared in absolute pixel space (no usable parent); tolerance applies to pixel units there; set absolute_tolerance_px to tune it", absoluteModePairs))
	}
	details = append(details, LimitMatchedPairDetails(matchedPairDetails, maxMatched)...)

	return &LayoutTreeResult{
		MatchRate:              matchRate,
		Status:                 status,
		Details:                details,
		MatchedNodes:           matchedCount,
		TotalNodes:             totalCompared,
		IgnoredCount:           ignoredCount,
		IgnoredNodes:           ignoredNodes,
		UnmatchedIgnores:       unmatchedIgnores,
		UnmatchedIgnoreRegions: unmatchedIgnoreRegions,
		ExtraWebCount:          len(extraWebSelectors),
		ExtraWebNodes:          extraWebSelectors,
		MismatchedNodes:        mismatchedNodes,
		MismatchedPairs:        mismatchedPairs,
		MatchedPairs:           matchedPairs,
		ZeroGeometryWarning:    zeroGeometryWarning,
		ZeroGeometryNodes:      zeroGeometryNodes,
		CanvasOffsetWarning:    canvasOffsetWarning,
		UnresolvedParentRefs:   unresolvedParentRefs,
		DuplicateIdentifiers:   duplicateIdentifiers,
		DuplicateWebSelectors:  duplicateWebSelectors,
		DuplicateIDs:           duplicateIDs,
		DuplicateSelectors:     duplicateWebSelectors,
		AbsoluteModePairs:      absoluteModePairs,
		AbsoluteModeNodes:      absoluteModeNodes,
	}, nil
}

// limitMaxKeep は maxDetails 件までの残件数と省略件数を返す。
// maxDetails <= 0 は無制限（全件残し・省略 0）。details と構造化配列で共通。
func limitMaxKeep(n, maxDetails int) (keep, omitted int) {
	if maxDetails <= 0 || n <= maxDetails {
		return n, 0
	}
	return maxDetails, n - maxDetails
}

// LimitMatchedPairDetails は一致ペア行を maxMatched 件に切り詰める。
// maxMatched <= 0 は無制限。件数を超える場合は先頭 maxMatched 件を残し、
// 末尾に省略行を付ける。matched_pairs / matched_nodes は対象外（全件）。
func LimitMatchedPairDetails(lines []string, maxMatched int) []string {
	keep, omitted := limitMaxKeep(len(lines), maxMatched)
	if omitted == 0 {
		return lines
	}
	limited := make([]string, 0, keep+1)
	limited = append(limited, lines[:keep]...)
	limited = append(limited, fmt.Sprintf("... and %d more matched pairs omitted (max_matched_details=%d)", omitted, maxMatched))
	return limited
}

// LimitLayoutTreeDetails は layout_tree / layout_integrity の details を切り詰める。
// maxDetails <= 0 のときは無制限（全件）。先頭の要約行は上限に数えず常に残し、
// 続く行を先頭 maxDetails 件だけ残して、超過分があれば末尾に省略行を付ける。
// 省略件数は omitted で返す（0 のときは応答に details_omitted を載せる必要なし）。
func LimitLayoutTreeDetails(details []string, maxDetails int) (limited []string, omitted int) {
	if len(details) == 0 {
		return details, 0
	}
	keep, omitted := limitMaxKeep(len(details)-1, maxDetails)
	if omitted == 0 {
		return details, 0
	}
	limited = make([]string, 0, 1+keep+1)
	limited = append(limited, details[:1+keep]...)
	limited = append(limited, fmt.Sprintf("... and %d more details omitted (max_details=%d)", omitted, maxDetails))
	return limited, omitted
}

// LimitLayoutTreeStructured は layout_tree の構造化配列を maxDetails 件に切り詰める。
// mismatched_pairs / mismatched_nodes / extra_web_nodes / matched_pairs が対象。ignored_nodes は
// ignored_count と件数が一致する契約のため対象外。maxDetails <= 0 は無変更。
// 省略件数は pairsOmitted / nodesOmitted / extraOmitted / matchedOmitted（0 のときは応答に載せる必要なし）。
// mismatched_pairs は no_unused_web_elements も含むため、nodesOmitted は pairsOmitted と一致しない。
func LimitLayoutTreeStructured(result *LayoutTreeResult, maxDetails int) (pairsOmitted, nodesOmitted, extraOmitted, matchedOmitted int) {
	if result == nil || maxDetails <= 0 {
		return 0, 0, 0, 0
	}
	if keep, omitted := limitMaxKeep(len(result.MismatchedPairs), maxDetails); omitted > 0 {
		result.MismatchedPairs = result.MismatchedPairs[:keep]
		pairsOmitted = omitted
	}
	if keep, omitted := limitMaxKeep(len(result.MismatchedNodes), maxDetails); omitted > 0 {
		result.MismatchedNodes = result.MismatchedNodes[:keep]
		nodesOmitted = omitted
	}
	if keep, omitted := limitMaxKeep(len(result.ExtraWebNodes), maxDetails); omitted > 0 {
		result.ExtraWebNodes = result.ExtraWebNodes[:keep]
		extraOmitted = omitted
	}
	if keep, omitted := limitMaxKeep(len(result.MatchedPairs), maxDetails); omitted > 0 {
		result.MatchedPairs = result.MatchedPairs[:keep]
		matchedOmitted = omitted
	}
	return pairsOmitted, nodesOmitted, extraOmitted, matchedOmitted
}

// layout_tree 入力で必須のキー。明示的な 0 は許容し、キー欠落のみ拒否する
// （id/name/selector の空文字は別途検証する）。
var requiredFigmaLayoutKeys = []string{"id", "name", "x", "y", "w", "h"}
var requiredWebLayoutKeys = []string{"selector", "x", "y", "w", "h"}

func parseFigmaLayoutNodes(figmaJSON string) ([]FigmaNode, error) {
	// 単一オブジェクトは []json.RawMessage への Unmarshal で Go 内部型名を含む
	// エラーになるため、入力ミスとして読める明示エラーに置き換える。
	if IsJSONObjectPayload(figmaJSON) {
		return nil, JSONArrayRequiredError("figma_layout")
	}
	if IsJSONNullPayload(figmaJSON) {
		return nil, JSONNullRequiredError("figma_layout")
	}
	var raws []json.RawMessage
	if err := json.Unmarshal([]byte(figmaJSON), &raws); err != nil {
		return nil, fmt.Errorf("failed to parse Figma layout JSON: %w", rewriteLayoutShapeError("figma_layout", -1, err))
	}
	nodes := make([]FigmaNode, len(raws))
	for i, raw := range raws {
		if isJSONNull(raw) {
			return nil, fmt.Errorf("failed to parse Figma layout JSON: element at index %d is null", i)
		}
		if err := json.Unmarshal(raw, &nodes[i]); err != nil {
			return nil, fmt.Errorf("failed to parse Figma layout JSON at element %d: %w", i, rewriteLayoutShapeError("figma_layout", i, err))
		}
		if err := validateRequiredLayoutKeys(raw, "Figma", i, requiredFigmaLayoutKeys); err != nil {
			return nil, err
		}
		if err := validateNumericLayoutKeys(raw, "Figma", i); err != nil {
			return nil, err
		}
		if nodes[i].ID == "" {
			return nil, fmt.Errorf("Figma layout node at index %d has empty required field 'id'", i)
		}
		if nodes[i].Name == "" {
			return nil, fmt.Errorf("Figma layout node at index %d has empty required field 'name'", i)
		}
	}
	return nodes, nil
}

func parseWebLayoutNodes(webJSON string) ([]WebNode, error) {
	// 単一オブジェクトは []json.RawMessage への Unmarshal で Go 内部型名を含む
	// エラーになるため、入力ミスとして読める明示エラーに置き換える。
	if IsJSONObjectPayload(webJSON) {
		return nil, JSONArrayRequiredError("web_layout")
	}
	if IsJSONNullPayload(webJSON) {
		return nil, JSONNullRequiredError("web_layout")
	}
	var raws []json.RawMessage
	if err := json.Unmarshal([]byte(webJSON), &raws); err != nil {
		return nil, fmt.Errorf("failed to parse Web layout JSON: %w", rewriteLayoutShapeError("web_layout", -1, err))
	}
	nodes := make([]WebNode, len(raws))
	for i, raw := range raws {
		if isJSONNull(raw) {
			return nil, fmt.Errorf("failed to parse Web layout JSON: element at index %d is null", i)
		}
		if err := json.Unmarshal(raw, &nodes[i]); err != nil {
			return nil, fmt.Errorf("failed to parse Web layout JSON at element %d: %w", i, rewriteLayoutShapeError("web_layout", i, err))
		}
		if err := validateRequiredLayoutKeys(raw, "Web", i, requiredWebLayoutKeys); err != nil {
			return nil, err
		}
		if err := validateNumericLayoutKeys(raw, "Web", i); err != nil {
			return nil, err
		}
		if nodes[i].Selector == "" {
			return nil, fmt.Errorf("Web layout node at index %d has empty required field 'selector'", i)
		}
	}
	return nodes, nil
}

// layoutRequiredKeyAliases は必須キー -> 代替キー の対応表。
// DOM 抽出で頻出する取り違えだけを案内するため、未知のキーは推測しない。
var layoutRequiredKeyAliases = map[string]string{
	"w":        "width",
	"h":        "height",
	"selector": "id",
}

// validateRequiredLayoutKeys はノード object に必須キーが存在するかを確認する。
// 値の妥当性（空文字・負のサイズ等）は呼び出し元で別途検証する。
// 必須キーが無いとき代替キーが存在すれば、既存文面を変えずにリネームのヒントを追記する。
func validateRequiredLayoutKeys(raw json.RawMessage, side string, index int, keys []string) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		// 型 Unmarshal 済みの要素向け。object 以外はここには来ない想定。
		return fmt.Errorf("%s layout node at index %d is not a JSON object: %w", side, index, err)
	}
	for _, key := range keys {
		if _, ok := obj[key]; !ok {
			if alias, ok := layoutRequiredKeyAliases[key]; ok {
				if _, found := obj[alias]; found {
					return fmt.Errorf("%s layout node at index %d is missing required field '%s' (found '%s'; rename it to '%s')", side, index, key, alias, key)
				}
			}
			return fmt.Errorf("%s layout node at index %d is missing required field '%s'", side, index, key)
		}
	}
	return nil
}

// numericLayoutKeys は JSON number 必須の座標キー。json.Unmarshal は null を
// エラーにせず 0 のままにするため、キー存在確認の後に null を別途拒否する。
// 文字列・真偽値・配列は Unmarshal 側（rewriteLayoutShapeError）で弾かれる。
var numericLayoutKeys = []string{"x", "y", "w", "h"}

func validateNumericLayoutKeys(raw json.RawMessage, side string, index int) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("%s layout node at index %d is not a JSON object: %w", side, index, err)
	}
	for _, key := range numericLayoutKeys {
		if isJSONNull(obj[key]) {
			return fmt.Errorf("%s layout node at index %d has non-numeric value for '%s' (got null); geometry keys must be JSON numbers", side, index, key)
		}
	}
	return nil
}

func isJSONNull(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// JSONArrayRequiredError は layout JSON に単一オブジェクトを渡されたときの
// 利用者向けエラーを返す。配列で渡し直せることが伝わるよう文面を 1 か所に集約する。
func JSONArrayRequiredError(key string) error {
	return fmt.Errorf("%s must be a JSON array of node objects (a JSON object is not supported); pass the nodes as an array, e.g. %s",
		key, "["+layoutNodeExampleJSON(key)+"]")
}

// JSONNullRequiredError は layout JSON がトップレベル null のときの
// 利用者向けエラーを返す。json.Unmarshal は null を nil スライスとして受ける
// ため、そのままでは空データ（[]）と同じ扱いになるのを防ぐ。
func JSONNullRequiredError(key string) error {
	return fmt.Errorf("%s must be a JSON array of node objects (got null); pass the nodes as an array, e.g. %s",
		key, "["+layoutNodeExampleJSON(key)+"]")
}

// rewriteLayoutShapeError は layout JSON のデコードで出た型不一致
// (*json.UnmarshalTypeError) のメッセージを利用者向け文面に置き換える。
// err が型不一致でなければそのまま返すので、構文エラー等は現行どおりになる。
//
// 「配列全体」「配列要素そのもの」の型不一致は配列・object 形式を案内し、
// 要素内フィールドの型不一致（typeErr.Field が非空、例: w に文字列）は、
// 問題のフィールドと実際の JSON 型・期待する JSON 型を伝える。
// index < 0 は配列全体、0 以上はその要素 index を指す。
//
// Go 内部型名（[]json.RawMessage / comparator.FigmaNode 等）は MCP クライアントの
// エージェントが読み取っても自己修復に使えないため出さない（Issue #835、#1009）。
// typeErr.Field はノード構造体の JSON キー名、typeErr.Value は encoding/json が
// 付ける型の説明（数値オーバーフロー時は元の数値リテラルを含む）で、Go 型名は入らない。
func rewriteLayoutShapeError(key string, index int, err error) error {
	var typeErr *json.UnmarshalTypeError
	if !errors.As(err, &typeErr) {
		return err
	}
	if typeErr.Field != "" {
		return layoutFieldTypeError(key, typeErr)
	}
	if index >= 0 {
		return fmt.Errorf("%s element at index %d must be a JSON object (a JSON %s is not supported); pass node objects such as %s",
			key, index, typeErr.Value, layoutNodeExampleJSON(key))
	}
	return fmt.Errorf("%s must be a JSON array of node objects (a JSON %s is not supported); pass the nodes as an array, e.g. %s",
		key, typeErr.Value, "["+layoutNodeExampleJSON(key)+"]")
}

// layoutFieldTypeError はノード要素内フィールドの型不一致を利用者向けに文面化する。
// 期待する JSON 型はノード構造体のフィールド型（float64 / string のみ）から決める。
// 要素 index は呼び出し元の "at element %d" 文脈が付ける。
func layoutFieldTypeError(key string, typeErr *json.UnmarshalTypeError) error {
	expected := ""
	if typeErr.Type != nil {
		switch typeErr.Type.Kind() {
		case reflect.Float64:
			expected = "number"
		case reflect.String:
			expected = "string"
		}
	}
	if expected == "" {
		return fmt.Errorf("%s field '%s' has the wrong JSON type (got %s); pass '%s' with its expected JSON type",
			key, typeErr.Field, typeErr.Value, typeErr.Field)
	}
	return fmt.Errorf("%s field '%s' has the wrong JSON type (got %s); pass '%s' as a JSON %s",
		key, typeErr.Field, typeErr.Value, typeErr.Field, expected)
}

// layoutNodeExampleJSON は key ごとの最小ノード object 例を返す。エラー文面に
// 1 例だけ添えて、配列形式の作り直し方を伝える。呼び出し元は figma_layout /
// web_layout とその _path だけなので、figma 側以外は web_layout の例を返す。
func layoutNodeExampleJSON(key string) string {
	if key == "figma_layout" || key == "figma_layout_path" {
		return `{"id":"1","name":"header","x":0,"y":0,"w":100,"h":50}`
	}
	return `{"selector":"#header","x":0,"y":0,"w":100,"h":50}`
}

// IsJSONObjectPayload は UTF-8 BOM 除去後の JSON がオブジェクトとして
// パースできるかを見る。layout JSON はノードオブジェクトの配列が必須で、
// 単一オブジェクトは拒否する。構文エラーの '{' などは false のままにし、
// 既存の parse エラー経路へ委ねる。
func IsJSONObjectPayload(s string) bool {
	s = strings.TrimPrefix(s, "\uFEFF")
	s = strings.TrimSpace(s)
	if len(s) == 0 || s[0] != '{' {
		return false
	}
	var obj map[string]json.RawMessage
	return json.Unmarshal([]byte(s), &obj) == nil
}

// IsJSONNullPayload は UTF-8 BOM 除去・空白除去後の入力がトップレベル JSON
// null かどうかを見る。null は []json.RawMessage への Unmarshal で nil スライス
// になるため、配列必須の入力エラーとして扱う。
func IsJSONNullPayload(s string) bool {
	s = strings.TrimPrefix(s, "\uFEFF")
	return bytes.Equal(bytes.TrimSpace([]byte(s)), []byte("null"))
}

// absolutePairDiff は絶対座標空間で比較されたペアの幾何差分（生 px）。
// canvasOffsetWarningMsg がキャンバス原点ズレの判定に使う。
type absolutePairDiff struct {
	dx, dy, dw, dh float64
	mismatched     bool
}

// canvasOffsetEpsilonPx は「同じ平行移動」「サイズ変化なし」とみなす微小許容差（px）。
const canvasOffsetEpsilonPx = 1.0

// canvasOffsetWarningMsg は絶対座標ペアが少なくとも 1 件不一致で、全ペアの
// dw/dh が 1px 以内かつ dx/dy が最初の不一致ペアと 1px 以内にそろうときに、
// キャンバス原点ズレの可能性を案内する警告文を返す。status は変えない。
func canvasOffsetWarningMsg(diffs []absolutePairDiff) string {
	if len(diffs) == 0 {
		return ""
	}
	var ref *absolutePairDiff
	for i := range diffs {
		d := &diffs[i]
		if math.Abs(d.dw) > canvasOffsetEpsilonPx || math.Abs(d.dh) > canvasOffsetEpsilonPx {
			return ""
		}
		if d.mismatched && ref == nil {
			ref = d
		}
	}
	if ref == nil {
		return ""
	}
	if math.Abs(ref.dx) <= canvasOffsetEpsilonPx && math.Abs(ref.dy) <= canvasOffsetEpsilonPx {
		return ""
	}
	for _, d := range diffs {
		if math.Abs(d.dx-ref.dx) > canvasOffsetEpsilonPx || math.Abs(d.dy-ref.dy) > canvasOffsetEpsilonPx {
			return ""
		}
	}
	return fmt.Sprintf("All absolute-coordinate pairs differ by a uniform translation (dx: %g px, dy: %g px) with dw/dh within 1 px; the Figma canvas origin and the Web origin may be offset -- subtract the Figma frame origin from the Figma coordinates to align them", ref.dx, ref.dy)
}

// countZeroGeometryNodes は Figma / Web 両側のノードのうち、幅または高さが
// 0 以下（非表示・collapsed 要素で 0 になる）の件数を数える。
func countZeroGeometryNodes(fNodes []FigmaNode, wNodes []WebNode) int {
	var count int
	for _, n := range fNodes {
		if n.W <= 0 || n.H <= 0 {
			count++
		}
	}
	for _, n := range wNodes {
		if n.W <= 0 || n.H <= 0 {
			count++
		}
	}
	return count
}

// zeroGeometryWarningIfMajority は Figma / Web のいずれかで、幅または高さが 0 の
// ノードが過半数（半数超）なら、退化した側のキー名を案内する警告文を返す。
// 両側とも過半数なら両方の文を連結する。空配列は分母が無いので対象外。
func zeroGeometryWarningIfMajority(fNodes []FigmaNode, wNodes []WebNode) string {
	var parts []string
	if majorityZeroFigmaGeometry(fNodes) {
		parts = append(parts, zeroGeometryWarningMsgFigma)
	}
	if majorityZeroWebGeometry(wNodes) {
		parts = append(parts, zeroGeometryWarningMsgWeb)
	}
	return strings.Join(parts, " ")
}

func majorityZeroFigmaGeometry(nodes []FigmaNode) bool {
	if len(nodes) == 0 {
		return false
	}
	var zeros int
	for _, n := range nodes {
		if n.W == 0 || n.H == 0 {
			zeros++
		}
	}
	return zeros*2 > len(nodes)
}

func majorityZeroWebGeometry(nodes []WebNode) bool {
	if len(nodes) == 0 {
		return false
	}
	var zeros int
	for _, n := range nodes {
		if n.W == 0 || n.H == 0 {
			zeros++
		}
	}
	return zeros*2 > len(nodes)
}

// boundingBoxCenterInRegions はノードの BoundingBox 中心点が除外領域のいずれかに
// 含まれるかを判定する。領域は画像ピクセルの矩形と同じ半開区間
// [X, X+W) × [Y, Y+H) として中心点を判定する。hits が非 nil なら、中心点が入った
// 領域ごとにカウントを加算する（1ノードが複数領域に入ればそれぞれ加算）。
func boundingBoxCenterInRegions(x, y, w, h float64, regions []Region, hits []int) bool {
	cx, cy := x+w/2, y+h/2
	matched := false
	for i, r := range regions {
		rx, ry := float64(r.X), float64(r.Y)
		if cx >= rx && cx < rx+float64(r.W) && cy >= ry && cy < ry+float64(r.H) {
			if hits != nil && i < len(hits) {
				hits[i]++
			}
			matched = true
		}
	}
	return matched
}

// indexFigmaNodesByID は親参照用インデックス（ID → ノード）を先勝ちで構築する。
func indexFigmaNodesByID(nodes []FigmaNode) map[string]*FigmaNode {
	byID := make(map[string]*FigmaNode, len(nodes))
	for i := range nodes {
		if _, ok := byID[nodes[i].ID]; !ok {
			byID[nodes[i].ID] = &nodes[i]
		}
	}
	return byID
}

// indexWebNodesBySelector は親参照用インデックス（セレクタ → ノード）を先勝ちで構築する。
func indexWebNodesBySelector(nodes []WebNode) map[string]*WebNode {
	bySelector := make(map[string]*WebNode, len(nodes))
	for i := range nodes {
		if _, ok := bySelector[nodes[i].Selector]; !ok {
			bySelector[nodes[i].Selector] = &nodes[i]
		}
	}
	return bySelector
}

// getFigmaParent は親参照用インデックス（ID → ノード）から親ノードを O(1) で引く。
// インデックスは先勝ちで構築されるため、ID 重複時も従来の線形走査と同じく
// 「最初に見つかったノード」が返る。見つからない場合、空 parent、自己参照は nil。
func getFigmaParent(node FigmaNode, byID map[string]*FigmaNode) *FigmaNode {
	if node.Parent == "" || node.Parent == node.ID {
		// 自己参照は不正入力。自分を親として相対化すると常に (0,0,1,1) になり
		// 幾何が違っても diff=0 で誤一致するため、親なし（絶対座標フォールバック）にする。
		return nil
	}
	return byID[node.Parent]
}

// getWebParent は親参照用インデックス（セレクタ → ノード）から親ノードを O(1) で引く。
// インデックスは先勝ちで構築されるため、セレクタ重複時も従来の線形走査と同じく
// 「最初に見つかったノード」が返る。見つからない場合、空 parent、自己参照は nil。
func getWebParent(node WebNode, bySelector map[string]*WebNode) *WebNode {
	if node.Parent == "" || node.Parent == node.Selector {
		// 自己参照は不正入力。自分を親として相対化すると常に (0,0,1,1) になり
		// 幾何が違っても diff=0 で誤一致するため、親なし（絶対座標フォールバック）にする。
		return nil
	}
	return bySelector[node.Parent]
}

// collectDuplicateIdentifiers は Figma id / Web selector が入力内で 2 回以上
// 出現する識別子を列挙する。親参照インデックスは先勝ちのため、2 件目以降は
// 親として解決されず相対座標がずれることがある。合否や解決挙動は変えず、
// unresolved_parent_refs と同種の誤入力通知に使う。同一ラベルは先勝ちで 1 回だけ出す。
func collectDuplicateIdentifiers(fNodes []FigmaNode, wNodes []WebNode) []string {
	var refs []string
	for _, id := range collectDuplicateFigmaIDs(fNodes) {
		refs = append(refs, fmt.Sprintf("Figma: '%s'", id))
	}
	for _, selector := range collectDuplicateWebSelectors(wNodes) {
		refs = append(refs, fmt.Sprintf("Web: '%s'", selector))
	}
	return refs
}

// collectDuplicateFigmaIDs は 2 回以上現れた Figma id を接頭辞なしで
// 初出順に返す（重複は 1 回だけ）。collectDuplicateWebSelectors と対になる。
func collectDuplicateFigmaIDs(nodes []FigmaNode) []string {
	ids := make([]string, 0, len(nodes))
	for _, fn := range nodes {
		ids = append(ids, fn.ID)
	}
	return duplicateValues(ids)
}

// collectDuplicateWebSelectors は 2 回以上現れた Web selector を接頭辞なしで
// 初出順に返す（重複は 1 回だけ）。親参照インデックスは先勝ちのまま、
// 重複の存在だけを知らせるために使う。
func collectDuplicateWebSelectors(nodes []WebNode) []string {
	selectors := make([]string, 0, len(nodes))
	for _, wn := range nodes {
		selectors = append(selectors, wn.Selector)
	}
	return duplicateValues(selectors)
}

// duplicateWebSelectorsSummaryNote は details 要約行に連結する重複 selector の注記。
// 重複が無ければ空文字（要約行は従来どおり）。layout_tree / layout_integrity 共通。
func duplicateWebSelectorsSummaryNote(dups []string) string {
	if len(dups) == 0 {
		return ""
	}
	return fmt.Sprintf(" %d selector(s) appear more than once; parent resolution uses the first occurrence.", len(dups))
}

// duplicateValues は入力のうち 2 回以上現れた値を初出順に 1 回ずつ返す。
func duplicateValues(values []string) []string {
	seen := make(map[string]bool, len(values))
	reported := make(map[string]bool, len(values))
	var dups []string
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			continue
		}
		if reported[v] {
			continue
		}
		reported[v] = true
		dups = append(dups, v)
	}
	return dups
}

// collectUnresolvedParentRefs は parent が空でないのに有効な親として使えない
// 参照を列挙する（タイポ・余分な空白・自己参照など）。合否や座標空間は変えず、
// unmatched_ignores と同種の誤入力通知に使う。同一ラベルは先勝ちで重複しない。
// 自己参照はインデックス上は自分自身に当たるが、相対化すると常に一致扱い／
// parent_overflow が常に無発火になるため、解決不能と同じく報告する。
func collectUnresolvedParentRefs(fNodes []FigmaNode, wNodes []WebNode, figmaByID map[string]*FigmaNode, webBySelector map[string]*WebNode) []string {
	var refs []string
	seen := make(map[string]bool)
	appendRef := func(label string) {
		if seen[label] {
			return
		}
		seen[label] = true
		refs = append(refs, label)
	}
	for _, fn := range fNodes {
		if fn.Parent == "" {
			continue
		}
		// 自己参照は getFigmaParent と同様に無効（相対化すると常に (0,0,1,1)）。
		if fn.Parent == fn.ID || figmaByID[fn.Parent] == nil {
			appendRef(fmt.Sprintf("Figma: '%s'", fn.Parent))
		}
	}
	for _, wn := range wNodes {
		if wn.Parent == "" {
			continue
		}
		// 自己参照は getWebParent と同様に無効（parent_overflow も常に無発火）。
		if wn.Parent == wn.Selector || webBySelector[wn.Parent] == nil {
			appendRef(fmt.Sprintf("Web: '%s'", wn.Parent))
		}
	}
	return refs
}

// relativeCoords はノード (nx, ny, nw, nh) の親 (px, py, pw, ph) に対する
// 相対比率 (0〜1) を返す。親が無い場合（hasParent=false）、または親の幅・高さが 0 の
// 場合は相対比率を定義できないため、代わりに絶対座標を返し、absolute=true で
// 呼び出し元に通知する（呼び出し元は比較ペアの両側で座標空間をそろえる責務を負う）。
//
// Figma / Web の両側がこの 1 か所を共有する。規則を片側だけ変えると座標空間の
// 対称性が壊れて偽不一致・偽一致の原因になるため（Issue #843）。
func relativeCoords(nx, ny, nw, nh, px, py, pw, ph float64, hasParent bool) (x, y, w, h float64, absolute bool) {
	if !hasParent {
		// 親が無い場合は絶対値をそのまま返す (absolute=true)
		return nx, ny, nw, nh, true
	}
	if pw == 0 || ph == 0 {
		// サイズ0の親に対する相対比率は定義できない（0除算相当）。
		// 従来は (0,0,0,0) を返すため両側が常に一致扱いになり一致率が水増しされていた。
		// 絶対座標にフォールバックして誤一致を防ぐ。
		return nx, ny, nw, nh, true
	}
	// 親に対する相対比率（比率を統一することで、レスポンシブなサイズ違いを吸収）
	return (nx - px) / pw, (ny - py) / ph, nw / pw, nh / ph, false
}

// getFigmaRelativeCoords は Figma ノードの親要素に対する相対比率を返す。
// 規則は relativeCoords に集約している。
func getFigmaRelativeCoords(n FigmaNode, parent *FigmaNode) (x, y, w, h float64, absolute bool) {
	if parent == nil {
		return relativeCoords(n.X, n.Y, n.W, n.H, 0, 0, 0, 0, false)
	}
	return relativeCoords(n.X, n.Y, n.W, n.H, parent.X, parent.Y, parent.W, parent.H, true)
}

// getWebRelativeCoords は Web ノードの親要素に対する相対比率を返す。
// 規則は relativeCoords に集約している。
func getWebRelativeCoords(n WebNode, parent *WebNode) (x, y, w, h float64, absolute bool) {
	if parent == nil {
		return relativeCoords(n.X, n.Y, n.W, n.H, 0, 0, 0, 0, false)
	}
	return relativeCoords(n.X, n.Y, n.W, n.H, parent.X, parent.Y, parent.W, parent.H, true)
}

func ignoredNodesWerePhrase(n int) string {
	if n == 1 {
		return "1 node was ignored"
	}
	return fmt.Sprintf("%d nodes were ignored", n)
}

func ignoredNodesInTotalPhrase(n int) string {
	if n == 1 {
		return "1 node ignored in total"
	}
	return fmt.Sprintf("%d nodes ignored in total", n)
}

// ignoredFigmaID / ignoredWebID は除外ノードの機械可読識別子。
// Figma は Node ID、Web はセレクタを使い、過剰一致の検証に使う。
func ignoredFigmaID(fn FigmaNode) string {
	return "figma:" + fn.ID
}

func ignoredWebID(wn WebNode) string {
	return "web:" + wn.Selector
}

func cleanNodeName(s string) string {
	if len(s) > 0 && (s[0] == '.' || s[0] == '#') {
		return s[1:]
	}
	return s
}

// ignoreMatcher は ignore_nodes の完全一致・末尾 '*' プレフィックス一致を
// 1か所で組み立てる。layout_tree / layout_integrity が同じ規則を共有する。
type ignoreMatcher struct {
	exact    map[string]bool
	prefixes []string
	list     []string
}

// newIgnoreMatcher は ignoreList から判定器を組み立てる。
// 末尾 '*' はプレフィックス一致（raw + 空でない clean）、それ以外は完全一致（raw のみ）。
// '.' / '#' 付きエントリは接頭辞を落とした形を登録しないため、'#card' は '.card' / 'card' に一致しない (Issue #1127)。
// マーカーなしエントリは matches がノード値の clean 形も引くため、ノード側の '.x' / '#x' にも一致する。
// '.*' / '#*' は clean 側が空になるため raw 側だけで判定する（'*' 単独は raw が空で全ノード一致のまま）。
func newIgnoreMatcher(ignoreList []string) *ignoreMatcher {
	m := &ignoreMatcher{
		exact: make(map[string]bool),
		list:  ignoreList,
	}
	for _, item := range ignoreList {
		if strings.HasSuffix(item, "*") {
			prefix := strings.TrimSuffix(item, "*")
			m.prefixes = append(m.prefixes, prefix)
			if cp := cleanNodeName(prefix); cp != "" {
				m.prefixes = append(m.prefixes, cp)
			}
			continue
		}
		m.exact[item] = true
	}
	return m
}

// matches はノード識別値の raw と cleanNodeName 適用後の値の両方に対して
// ignore 判定を行う。
func (m *ignoreMatcher) matches(value string) bool {
	return isIgnored(value, m.exact, m.prefixes) || isIgnored(cleanNodeName(value), m.exact, m.prefixes)
}

// unmatched はどのノードにも一致しなかった ignore エントリを指定順で返す。
// nodeValues はノード値の raw と clean を含み、完全一致エントリは raw のまま引く。
// 末尾 '*' のプレフィックスエントリは、プレフィックスに一致するノードが
// 1つも無い場合のみ報告する。同じ文字列の重複エントリは初出順に1回だけ返す。
func (m *ignoreMatcher) unmatched(nodeValues map[string]bool) []string {
	var out []string
	seen := make(map[string]bool, len(m.list))
	for _, item := range m.list {
		if seen[item] {
			continue
		}
		seen[item] = true
		if strings.HasSuffix(item, "*") {
			if !anyNodeValueHasPrefix(nodeValues, strings.TrimSuffix(item, "*")) {
				out = append(out, item)
			}
			continue
		}
		if !nodeValues[item] {
			out = append(out, item)
		}
	}
	return out
}

// isIgnored はノード識別値 v が ignore エントリ（完全一致: m、末尾 '*' の
// プレフィックス一致: prefixes）に一致するかを判定する。
func isIgnored(v string, m map[string]bool, prefixes []string) bool {
	if m[v] {
		return true
	}
	for _, p := range prefixes {
		if strings.HasPrefix(v, p) {
			return true
		}
	}
	return false
}

// anyNodeValueHasPrefix はノード識別値の集合の中に、prefix（またはその
// cleanNodeName 適用後の値。空でない場合のみ）をプレフィックスとして持つ値が1つでも存在するかを
// 判定する。末尾 '*' の ignore エントリがどのノードにも一致しなかったかの
// 判定（unmatched_ignores）に使う。
func anyNodeValueHasPrefix(nodeValues map[string]bool, prefix string) bool {
	cleanPrefix := cleanNodeName(prefix)
	for v := range nodeValues {
		if strings.HasPrefix(v, prefix) || (cleanPrefix != "" && strings.HasPrefix(v, cleanPrefix)) {
			return true
		}
	}
	return false
}
