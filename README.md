# design-compare MCP Server

`design-compare` は、Figmaのデザインモックと実装されたWebページの表示内容を、画像処理および幾何データ比較のプログラムアルゴリズムによって検証するMCP（Model Context Protocol）サーバーです。

従来のピクセル単位の厳密な比較（Pixel Perfect）だけでなく、文字の内容やフォント描画の違いを無視した**「レイアウトや要素の配置テンプレート（骨組み）の再現性」**を検証するための各種モードを提供します。

---

## 1. 4つの検証モード (`mode`)

本ツールは、検証の目的に応じて以下の4つの比較アルゴリズム（モード）を提供します。LLM等の非決定性（結果がブレる）をもたらす生成AI処理は一切使用しません。

| モード名 (`mode`) | 検証アプローチ | 比較対象となるデータ | 主な用途 |
| :--- | :--- | :--- | :--- |
| **`layout_tree`**<br>(構造的比較) | **DOM構造 vs Figma構造** | FigmaとWebそれぞれの要素の幾何位置 (Bounding Box JSON) | 親要素に対する相対的なX, Y, Width, Height比率を算出し、要素の並び順や階層が合っているかをデータレベルで比較します。文字や色の違いを完全に無視して**「配置テンプレート（木）」**を検証します。 |
| **`perceptual`**<br>(知覚的画像VRT) | **空間の明暗配置パターン** | 画像パス / base64 で指定した Figma の画像 vs Web スクショ | 画像を粗く縮小（16x16）してグレースケール化し、Average Hash（aHash）の明暗パターンとして比較します。文字内容やフォント・色の違いを無視し、**「見た目の大まかなレイアウト配置」**が合っているかを判定します。 |
| **`strict`**<br>(厳密画素VRT) | **画素単位のビジュアル比較** | 画像パス / base64 で指定した Figma の画像 vs Web スクショ | pixelmatch アルゴリズム（Go 実装: github.com/orisano/pixelmatch）を用い、画素単位で色の違いを厳密に比較します（既定ではアンチエイリアスの境界は自動除外。`include_aa=true` で AA 境界も差分に含める）。色味や余白、線の太さなど、**微細なビジュアル差異の検知**に使用します。**両画像はピクセル寸法（縦横の画素数）が完全に一致している必要があります。** Retina 環境の DPR（device pixel ratio）差やフルページ撮影などでサイズが異なる場合は `image size mismatch` エラーになるため、同じビューポートサイズと DPR で両スクリーンショットを撮り直すか、サイズの異なる画像も比較できる `perceptual` モードを使用してください。 |
| **`layout_integrity`**<br>(レイアウト崩れ検査) | **Web DOMボックス vs CSSビューポート** | Web側の要素の幾何位置 (Bounding Box JSON) のみ（**Figma不要**） | Figmaのデスクトップ/モバイル フレームがピクセルパーフェクトでも、タブレット幅では崩れることがあります。Web DOMのBounding BoxとCSSビューポートだけを比較し、横方向のはみ出し（`viewport_overflow_x`）と親要素からの逸脱（`parent_overflow`）を検出します（`check_overlap=true` では兄弟要素の重なり `sibling_overlap` も検出）。既定は iPad **縦向き 768x1024** CSS px。**横向き 1024x768** は `viewport_preset=ipad_landscape`（または `viewport_width`/`viewport_height`）で検査します。縦スクロール（高さ超え）は失敗にしません。 |

### 差分画像 (`diff_image`) の見方 (`perceptual` モード)

`perceptual` モードのレスポンス `diff_image` は、aHash比較の結果を可視化した **256x256ピクセルのブロック図**（base64 data URI）です。画像全体が 16x16 = 256 個のセルに区切られ、各セル（aHashの1ビットに対応）は 16x16ピクセルの正方形ブロックとして描画されます。

- **赤いセル**: その位置の明暗パターン（画像全体の平均輝度に対して明るいか暗いか）が image A（Figma側）と image B（Web側）で不一致であることを示します。レイアウトの骨組みがズレている箇所の目安になります。
- **赤以外のセル**: 明暗パターンが一致したセルで、image A 側の同じ位置の平均輝度をグレースケールで表示しています。
- `generate_diff` を `false` に指定した場合は差分画像を生成せず、`diff_image` は空文字列で返されます。
- `diff_on_mismatch` を `true` に指定した場合、判定が `success` なら `diff_image` は空文字列、`mismatch` なら差分画像が返されます。
- `diff_image_content` を `true` に指定し、かつ `diff_image` が空でない場合、MCP 応答の `content[0]`（JSON テキスト）の後に `image/png` の image コンテンツが付きます。既定は `false` で、既存クライアントは `content[0]` だけを読めば足ります。
- 不一致セルがある場合、応答に機械可読な `diff_cells`（例: `[{"grid_x": 3, "grid_y": 4}]`）が付きます。座標は 16x16 グリッドの 0–15 で、行優先の決定論的順序です。セル `(x, y)` は画像の `[x/16, (x+1)/16) × [y/16, (y+1)/16)` に対応します（256x256 の `diff_image` では 16x16 ピクセルのブロック）。`generate_diff=false` でも返します。
- 不一致セルがある場合、応答に `diff_region`（画像 A のピクセル座標 `"x,y,w,h"`。`ignore_region` と同じ書式）も付きます。不一致セル全体の bounding box で、セル `bx` は画素 `[bx*W/16, (bx+1)*W/16)` に対応します。不一致が無いときは省略します。

### 差分画像 (`diff_image`) の見方 (`strict` モード)

`strict` モードのレスポンス `diff_image` は、pixelmatch が生成した差分画像（base64 data URI）です。pixelmatch の既定の配色で描画されます（マゼンタ等の色は使われません）。

- **赤いピクセル**: 両画像で色差が `threshold` を超えた差分ピクセル（差分カウント `diff_pixels` の対象）。
- **黄色いピクセル**: アンチエイリアス境界由来と判定され、差分カウントから自動除外されたピクセル（`include_aa=false` の既定時）。`include_aa=true` では AA 境界も差分として数え、黄色除外は行われません。
- **それ以外の領域**: 差分がなかった箇所で、image A（Figma側）の輝度をグレースケール化して白寄りに薄めた階調で表示されます。
- `generate_diff` を `false` に指定した場合は差分画像の PNG/base64 化を行わず、`diff_image` は空文字列で返されます。差分マスク自体はメモリ上で計算するため、`diff_regions` は `generate_diff=true` のときと同じく返ります（巨大な base64 を避けつつ位置情報だけ得る用途向け）。
- `diff_on_mismatch` を `true` に指定した場合、判定が `success` なら `diff_image` は空文字列、`mismatch` なら差分画像が返されます。
- `diff_image_content` を `true` に指定し、かつ `diff_image` が空でない場合、MCP 応答の `content[0]`（JSON テキスト）の後に `image/png` の image コンテンツが付きます。既定は `false` で、既存クライアントは `content[0]` だけを読めば足ります。
- 差分ピクセルがある場合、応答に機械可読な `diff_regions`（例: `[{"x": 0, "y": 0, "w": 100, "h": 100, "diff_pixels": 10000}]`）が付きます。pixelmatch 差分ラスタの赤いピクセルを 4 近傍連結成分に分割し、bounding box と差分ピクセル数を算出します。差分ピクセル数の多い順に最大 10 件で、座標は画像のピクセル座標です。黄色いアンチエイリアス除外ピクセルは含めません。`generate_diff=false` でも返します。切り詰め前の総数は `diff_region_count` として `diff_regions` と一緒に返します（`len(diff_regions) < diff_region_count` なら打ち切り）。`diff_regions` だけを読んで 10 件が全件だと誤認しないよう、必ず `diff_region_count` と比較してください。切り捨ては検証未完了を意味する `warnings` には載せません (Issue #918)。

### `layout_integrity` モードの検査内容とレスポンス

Figma 比較は「あるキャンバス幅での再現」しか見ないため、iPad 縦向き・横向きのような別幅での崩れは見逃します。`layout_integrity` は **Web の Bounding Box だけ**を見て、指定した CSS ビューポートではみ出していないかを判定します。

- **入力:** `web_layout` または `web_layout_path`（`layout_tree` と同じ WebNode JSON）。必須キー欠落・配列内の `null`・空 `selector` は `layout_tree` と同じ文言の入力エラーになり、先頭の UTF-8 BOM（U+FEFF）は除去して受理します。明示的な `w: 0` / `h: 0`（collapsed）は検査対象外のままです（除外件数は常に返す `skipped_zero_geometry_nodes` と `details` で分かります）。`figma_*`・画像・`threshold` / `min_match` / `pass_rate` / `max_diff_pixels` / `include_aa` / `generate_diff` / `diff_on_mismatch` / `diff_image_content` / `count_extra_web` は非対応です。`max_details` は `layout_tree` と同様に `details` と `issues` の出力上限に使えます（`issue_count` は実件数のまま。切り詰め時は `details_omitted` と `issues_omitted` も返す）。
- **既定ビューポート:** 768×1024 CSS px（`viewport_preset` 未指定 = `ipad_portrait`）。
- **横向き:** `viewport_preset=ipad_landscape`（1024×768）。任意サイズは `viewport_width` / `viewport_height`（0 より大きい値。指定時はプリセットを上書き）。
- **`viewport_overflow_x`:** `x < 0` または `x+w > viewport_width`（1px の丸めは許容）。ビューポート高さ超えはページスクロールとして扱い、失敗にしません。
- **`parent_overflow`:** 子ボックスが親ボックスからいずれかの辺で 1px 超えてはみ出す。複数の辺ではみ出す場合は辺ごとに 1 件返す。親が JSON に無い場合、自己参照（`parent` がそのノード自身）の場合、または親の `w`/`h` が 0 以下の場合はこの検査をスキップします（`status` は変えず、前二者は `unresolved_parent_refs`、後者は `parent_overflow_skipped_zero_geom`、`skipped_parent_refs`（スキップした子ごとの selector。件数と一致）と `details` 要約で可視化）。親キーが無い／解決できない／自己参照／親がゼロ幾何だけのときは `parent_checked_nodes=0` になり、`details` の要約行に未適用注記が付きます。`ignore_nodes` / `ignore_region` で除外した親でも、親に非ゼロ幾何があれば子の `parent_overflow` は引き続き検査します。
- **合否:** 崩れ 0 件 → `success` / 1 件以上 → `mismatch` / 検査対象がすべて除外 → `skipped`。`w`/`h` が 0 のノードのみ検査対象外で、Web ノードが 1 件もない、または検査対象がすべて `w`/`h` = 0 の場合も `mismatch` です。負の `w`/`h` と必須キー欠落（`width`/`height` など）は入力エラーで、この mismatch にはなりません。`match_rate` は返しません。`success` でも `parent_checked_nodes=0` のときは親はみ出しを検証していないため、DOM キャプチャに正しい `parent` を含めて再実行してください。一部ノードだけ `w`/`h` = 0 のときは残りだけで `success` になり得ますが、除外件数は `skipped_zero_geometry_nodes`（常時）と `details` の要約行直後の注記で分かります。
- **応答:** `status`, `mode`, `viewport_width`, `viewport_height`, `checked_nodes`, `parsed_nodes`, `skipped_zero_geometry_nodes`, `parent_checked_nodes`, `issue_count`, `details`, `ignored_count`。崩れがあるとき `issues`（`type` / `selector` / `detail` / `edge` / `overflow_px` / `child_edge` / `limit_edge` / `node`（`x` / `y` / `w` / `h`）。`parent_overflow` のときは `parent_selector` も）。`max_details` で切り詰めたときは `details_omitted` と `issues_omitted` も返す。`viewport_preset` は実効サイズがプリセット（未指定時は既定の `ipad_portrait`）と一致するときのみエコーし、`viewport_width`/`viewport_height` の上書きで実効サイズがプリセットから変わったときは含めません。その場合は代わりに `viewport_preset_overridden: true` を返します（プリセットと同一サイズを指定したときは出しません）。`ignored_nodes`（`web:<selector>`。件数は `ignored_count` と一致）/ `unmatched_ignores` / `unmatched_ignore_regions` / `unresolved_parent_refs` / `duplicate_node_identifiers` / `duplicate_web_selectors` / `parent_overflow_skipped_zero_geom` / `skipped_parent_refs` / `skipped_zero_geometry` は該当時のみ。

意図的な横スクロール領域（カルーセル、`overflow-x: auto` の表、マーキーなど）では、スクロールコンテナ自身はビューポート内に収まっていても、子要素のボックスが `viewport_width` を越えると `viewport_overflow_x` として検出されます。これは崩れではないため CSS で「直す」対象ではなく、`ignore_nodes`（例: `.carousel-*`）や `ignore_region` で明示的に除外し、除外が効いたかは `unmatched_ignores` / `unmatched_ignore_regions` で確認してください（除外がすべて一致していればこれらのフィールドは出ません）。

同じように、意図的に親ボックスをはみ出す要素（`position: absolute` / `fixed` の popover・dropdown・tooltip、負マージンなど）は `parent_overflow` として検出されますが崩れではありません。`parentOverflow` は幾何だけを比較して `position` を見ないため、これらも CSS で「直す」対象ではなく `ignore_nodes`（例: `.dropdown-*`）や `ignore_region` で明示的に除外し、`unmatched_ignores` / `unmatched_ignore_regions` が空であることを確認してください。

横向きを検査するときは、ブラウザを **1024×768 にリサイズしたあと** の DOM 座標を渡してください。縦向きで撮った座標に横向きの幅を当てても意味がありません。

---

### 一様画像（ベタ塗り）の警告 (`warnings`)

`perceptual` モードでは、aHash が各画像自身の平均輝度で明暗を2値化するため、一様（単色のベタ塗り）画像は全セルが同一ビットになります。その結果、全面白 vs 全面黒のようなペアでも一致率100%・`success` となり、撮影失敗（真っ黒スクショ等）が無検証で合格する恐れがあります。

image A / B のいずれかが一様と検出された場合、status / match_rate は従来どおり変えず、代わりに応答へ `warnings` フィールド（例: `["degenerate aHash: image A is uniform; perceptual match may be unreliable"]`）を付けて通知します。通常の明暗パターンを持つ画像ペアではこのフィールドは含まれません。

両画像のアスペクト比（幅/高さ）の大きい方と小さい方の比が 2.0 を超える場合も、16x16 への引き伸ばしで幾何が歪むため同じ `warnings` に `aspect ratio mismatch: ...` を追加します。status / match_rate は変えません。

`ignore_region` 指定時に両画像のピクセル寸法が異なる場合も、同じ `x,y,w,h` が各画像自身の座標に当たるため `warnings` に注意を追加します（`details` の注記と同じ趣旨。範囲内なら `out_of_bounds_regions` は出ません）。

`perceptual` で `min_match` が 1.0 未満（0 を含む）の場合も、合否がほぼ画像内容に依存しないため status / match_rate は変えず `warnings` に `min_match is X.XX% (< 1.0%); nearly every perceptual comparison passes regardless of the images` を付けます。`min_match` が 1.0 以上のときはこの警告は付きません。

`strict` モードでも、差分ピクセル数が 0 かつマスク後の両画像が単色ベタ塗りのとき（真っ白スクショ同士、`ignore_region` による全面マスクなど）、status / match_rate は変えず `warnings` に `degenerate comparison: both images are uniform; strict match may be vacuous (blank capture failure or over-broad ignore_region)` を付けます。透過は perceptual と同じ白背景合成で判定します。通常の明暗パターンを持つ同一ペアではこの警告は付きません。

`strict` で `ignore_region` を指定し、画像内にクリップした各領域の面積合計が画像全体の 50% 以上のときも、残りの一致だけで合格し得るため status / match_rate は変えず `warnings` に `ignore_region masks up to about N% of the image (upper bound: overlapping regions are counted twice); the remaining pixels may not prove layout fidelity` を付けます。重なった領域は二重に数えるため N は上限値です（100% で頭打ち）。画像と交差しない領域は数えません。

`diff_regions` を 10 件に切り詰めたときは、切り詰め前の総数を `diff_region_count` として返します（`len(diff_regions) < diff_region_count` なら打ち切り）。`diff_regions` の 10 件を全件と誤認して 11 件目以降の崩れを見落とさないよう、`diff_region_count` とあわせて読んでください。切り捨ては `warnings` には載せません (Issue #918)。

---

## 2. パラメータリファレンス (`compare_design`)

`compare_design` ツールの全パラメータを以下に示します。`mode`（必須）には `layout_tree` / `perceptual` / `strict` / `layout_integrity` のいずれかを指定します（各モードの詳細は「1. 4つの検証モード (`mode`)」を参照）。なお `strict` では比較前に両画像のピクセル寸法（縦横の画素数）が完全に一致している必要があり、異なる場合は `image size mismatch` エラーになります（同一ビューポート・DPR で撮り直すか `perceptual` モードを使用）。

**注意:** モードごとに意味やスケールが異なるパラメータ（特に `threshold`）があります。また、当該モードでは効果を持たないパラメータ（例: `layout_tree` への `min_match`、`perceptual` への `pass_rate`）を指定すると、比較を実行せずに `parameter 'X' is not supported in mode 'Y'` のツール実行エラーが返ります。パラメータと有効モードの対応表は「9. 破壊的変更」を参照してください。

表の型が `string` のパラメータに string 以外を渡した場合の扱いは次のとおりです。

- `figma_layout` / `web_layout` は string に加えてノードの JSON 配列をそのまま受け付けます。単一オブジェクト（ネイティブ map / オブジェクト JSON 文字列）は受け付けず、`Layout tree mode input error: figma_layout must be a JSON array of node objects (a JSON object is not supported); pass the nodes as an array, e.g. [{"id":"1","name":"header","x":0,"y":0,"w":100,"h":50}]`（`layout_integrity` では同じ文面に `Layout integrity mode input error: ` が付く）になります。数値・真偽値・`null` などのその他の型では `Layout tree mode input error: figma_layout must be a JSON-encoded string or a JSON array` になります（`web_layout` や `layout_integrity` ではモード名と引数名が対応して変わります）。
- 文字列で渡した layout JSON の形が違う場合も、Go の内部型名ではなく配列形式を案内します。配列でない payload（例: `123`）は `failed to parse Figma layout JSON: figma_layout must be a JSON array of node objects (a JSON number is not supported); pass the nodes as an array, e.g. [...]`、要素が object でない配列（例: `[1]`）は `failed to parse Figma layout JSON at element 0: figma_layout element at index 0 must be a JSON object (a JSON number is not supported); pass node objects such as {...}` になります（`web_layout` と `layout_integrity` も同形）。
- `ignore_nodes` はカンマ区切り文字列に加えて文字列要素の JSON 配列を受け付けます。それ以外の型（数値・オブジェクト・`null`、文字列以外の要素を含む配列）は `argument 'ignore_nodes' must be a string or a JSON array of strings` のツール実行エラーになります。
- `ignore_region` はセミコロン区切り文字列に加えて、各要素が `x,y,w,h` の文字列 JSON 配列を受け付けます。それ以外の型は `argument 'ignore_region' must be a string or a JSON array of strings` のツール実行エラーになります。
- 上記以外の string 型パラメータ（`image_path_a` / `image_path_b` / `image_a_base64` / `image_b_base64` / `figma_layout_path` / `web_layout_path` / `viewport_preset`）は、string 以外を渡すと空文字へ黙って落とさず `argument 'X' must be a string` のツール実行エラーになります。
- 画像・レイアウト入力（`image_path_a` / `image_path_b` / `image_a_base64` / `image_b_base64` / `figma_layout` / `figma_layout_path` / `web_layout` / `web_layout_path`）に空文字を明示的に渡した場合は未指定とは区別され、入力名を主語にした `argument 'X' is empty; ...` のエラーになります（未指定時は `either ... or ... is required (an empty string is treated as not specified)`）。片方の入力が空文字でも他方に有効な値を渡した場合は、その有効な値で解決します。

`number` / `boolean` も変換不能な値は同様にエラーで、それぞれ `argument 'X' must be a number`（`max_details` は整数のみなので `argument 'X' must be an integer`）、`argument 'X' must be a boolean` を返します。boolean が真偽値として受け付ける数値は `0` / `1` のみで、`0.5` や `2` などそれ以外の数値は「非ゼロなら true」とは扱わず、同じ `argument 'X' must be a boolean` エラーになります。

Go サーバーのツールの JSON Schema では `figma_layout` / `web_layout` / `ignore_nodes` / `ignore_region` をいずれも string 型として宣言しているため、MCP 直結で引数をスキーマ検証するクライアントでは配列が拒否される場合があります。その場合は文字列で渡してください（`ignore_nodes` はカンマ区切り、`ignore_region` はセミコロン区切り、レイアウトは JSON 配列文字列）。Pi 拡張のツールスキーマは同じ 4 パラメータを string または配列として宣言しているため、Pi 経由では配列をそのまま渡せます。サーバー側のハンドラは上記のとおり JSON 配列も受け付けますが、単一オブジェクトは拒否します。

### 入力データ

| パラメータ | 型 | 対象モード | 説明 |
| :--- | :--- | :--- | :--- |
| `image_path_a` | string | `perceptual` / `strict` | 参照画像 A（Figma 側）のローカルファイルパス。`image_a_base64` と排他で、どちらか一方が必須。対応フォーマット: PNG / JPEG / GIF / WebP（静止画。アニメーション WebP は非対応）。 |
| `image_path_b` | string | `perceptual` / `strict` | 比較対象画像 B（Web 側）のローカルファイルパス。`image_b_base64` と排他で、どちらか一方が必須。対応フォーマット: PNG / JPEG / GIF / WebP（静止画。アニメーション WebP は非対応）。 |
| `image_a_base64` | string | `perceptual` / `strict` | 参照画像 A の base64 エンコード文字列。`data:image/png;base64,...` 形式の data URI も受け付け（`;base64,` までのプレフィックスは自動で除去）。改行・スペース等の ASCII 空白はデコード前に除去する（MIME 76 文字折り返しなど）。標準 base64 のみ（URL-safe は不可）。末尾のパディング (`=`) は省略可。`image_path_a` と排他。対応フォーマット: PNG / JPEG / GIF / WebP（静止画。アニメーション WebP は非対応）。 |
| `image_b_base64` | string | `perceptual` / `strict` | 比較対象画像 B の base64 エンコード文字列。`data:image/png;base64,...` 形式の data URI も受け付け（`;base64,` までのプレフィックスは自動で除去）。改行・スペース等の ASCII 空白はデコード前に除去する（MIME 76 文字折り返しなど）。標準 base64 のみ（URL-safe は不可）。末尾のパディング (`=`) は省略可。`image_path_b` と排他。対応フォーマット: PNG / JPEG / GIF / WebP（静止画。アニメーション WebP は非対応）。 |
| `figma_layout` | string / object[] | `layout_tree` | Figma ノードリストの JSON 文字列（インライン指定）。ノードの JSON 配列をそのまま渡すこともできる。単一オブジェクト（ネイティブ / 文字列）は専用エラー。`figma_layout_path` と排他で、どちらか一方が必須。 |
| `figma_layout_path` | string | `layout_tree` | Figma ノードリスト JSON ファイルのローカルパス。`figma_layout` と排他。 |
| `web_layout` | string / object[] | `layout_tree` / `layout_integrity` | Web DOM ノードリストの JSON 文字列（インライン指定）。ノードの JSON 配列をそのまま渡すこともできる。単一オブジェクト（ネイティブ / 文字列）は専用エラー。`web_layout_path` と排他で、どちらか一方が必須。 |
| `web_layout_path` | string | `layout_tree` / `layout_integrity` | Web DOM ノードリスト JSON ファイルのローカルパス。`web_layout` と排他。 |

ファイルパス入力（`image_path_a` / `image_path_b` / `figma_layout_path` / `web_layout_path`）は通常ファイルのみ受け付け、読み込み前にサイズを確認する。上限は画像 512 MiB、レイアウト JSON（インライン文字列も同じ）32 MiB（33554432 bytes）。超過時は読み込まずエラーになる。また `layout_tree` は Figma / Web 各側のノード数が 20,000 を超えると比較せずエラーになる（総当たりマッチングのため）。base64 画像入力（`image_a_base64` / `image_b_base64`）も、data URI プレフィックスと空白を除いたペイロード長が画像上限 512 MiB の 4/3（715,827,882 文字）を超える場合はデコードせずエラーになる。

画像の幅・高さはそれぞれ最大 8192px。超過時は自動リサイズされずエラーになるため、比較前にリサイズまたは切り出しが必要。あわせてフルデコード前に総ピクセル 50,000,000 の上限も検査し、超過時は展開せずエラーになる。

### 比較条件（閾値・除外・ビューポート）

| パラメータ | 型 | 対象モード | 範囲 | デフォルト | 説明 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `threshold` | number | `layout_tree` | 0.0–1.0 | 0.15 | BoundingBox の幾何差分（相対座標・相対サイズの L2 距離）に対する許容差。 |
| `threshold` | number | `perceptual` | 1.0–100.0 | 98.0 | 後方互換のため `min_match`（一致率%）のエイリアスとして受け付ける。1.0 未満は strict モードの 0.0–1.0 スケールとの混同を防ぐためエラーになる。`min_match` との同時指定もエラー。**`min_match` の使用を推奨。** |
| `threshold` | number | `strict` | 0.0–1.0 | 0.1 | 色差の許容度（pixelmatch の color diff tolerance）。 |
| `min_match` | number | `perceptual` | 0.0–100.0 | 98.0 | 合格に必要な最低一致率（%）。実効値（`threshold` エイリアス解決後を含む）は応答の `min_match` として常に返される。判定は表示桁（小数第2位）に丸めた一致率に対して行う。1.0 未満を指定すると、ほぼどんな画像ペアでも合格するため `warnings` が付けられる（status は変えない）。 |
| `min_match` | number | `strict` | 0.0–100.0 | なし | 合格に必要な最低一致率（%）。未指定なら判定に使わず `max_diff_pixels` のみで判定する。指定時は `max_diff_pixels` と併用され、どちらか一方でも超過すると `mismatch`。`max_diff_pixels` を省略したまま指定し、既定 0 が判定を支配して `mismatch` になったときだけ（一致率は `min_match` 以上なのに差分ピクセルで落ちた場合）、status / match_rate は変えず応答へ `warnings` を付ける。合格時（差分 0 など）には付けない。判定は表示桁（小数第2位）に丸めた一致率に対して行う。 |
| `pass_rate` | number | `layout_tree` | 0.0–100.0 | 98.0 | 合格に必要な最低一致率（%）。判定は表示桁（小数第2位）に丸めた一致率に対して行う。 |
| `absolute_tolerance_px` | number | `layout_tree` | 0 以上 | 未指定時は `threshold` の実効値 | 絶対座標（生 px）空間で比較されるペア（親なし、幅・高さ 0 の親、解決できない `parent`）に対する許容差（px、L2 距離）。親比で比較されるペアには引き続き `threshold`（0.0–1.0）が適用される。未指定時は `threshold` の値を px として使うため、既定 `threshold`=0.15 のときは従来どおり 0.15px で判定され、応答の `absolute_tolerance_px` に実効値が返る（常時）。 |
| `max_diff_pixels` | integer | `strict` | 0 以上 | 0 | 許容される差分ピクセル数の上限。デフォルトの 0 は「1px でも差分があれば `mismatch`」を意味する。 |
| `include_aa` | boolean | `strict` | true / false | false | `true` の場合、アンチエイリアス境界ピクセルも差分として数える（pixelmatch の IncludeAntiAlias）。既定 `false` は現行どおり AA 境界を差分カウントから除外する。 |
| `ignore_nodes` | string / string[] | `layout_tree` / `layout_integrity` | — | 空 | 比較から除外する識別子。カンマ区切り文字列、または文字列要素の JSON 配列（例: `["nav", "#footer"]`）。`layout_tree` では Figma Node ID / Node Name / Web Selector、`layout_integrity` では Web Selector。末尾が `*` のエントリはプレフィックス一致（例: `.ad-*` は `.ad-banner` に一致）として扱われ、命名規則に従うグループを列挙なしで除外できる。先頭が `.` / `#` の完全一致エントリはセレクタ種別を区別する（`#card` は `#card` だけに一致し `card` / `.card` には一致しない）。マーカーなしのエントリ（例: `card`、Figma ノード名）は `.card` / `#card` のノードにも一致する。一方、末尾 `*` のエントリは先頭の `.` / `#` を除いた名前でも照合するため、`.ad-*` は `#ad-top` や `ad-top` にも一致する（`.*` / `#*` は記号付きのまま照合する）。この過剰除外は `unmatched_ignores` に出ないため、`ignored_nodes` / `ignored_count` で確認する。どのノードにも一致しなかった除外エントリは `unmatched_ignores` として応答される（プレフィックスエントリは一致ノードが1つも無い場合のみ報告）。全ノードが除外されて比較ペアがなくなった場合は比較を実施せず、status は `skipped`（比較未実施）になる。string / string[] 以外は `argument 'ignore_nodes' must be a string or a JSON array of strings` のエラー。Go サーバーのツールスキーマ上は string 型の宣言なので、MCP 直結でスキーマ検証を行うクライアントではカンマ区切り文字列を使う（Pi 拡張は string / string[] を宣言している）。 |
| `ignore_region` | string / string[] | 全モード | — | 空 | 除外する矩形領域。`x,y,w,h`（px 単位、`w,h > 0` 必須。`perceptual` / `strict` では `x,y >= 0`、`layout_tree` / `layout_integrity` では負の `x`/`y` も可）をセミコロン区切りで列挙（例: `10,20,100,50;200,300,80,60`）、または各要素が `x,y,w,h` の文字列 JSON 配列（例: `["10,20,100,50","200,300,80,60"]`）。各値は小数可で、格納時に整数へ丸められる。`perceptual` / `strict` では比較前に両画像を白でマスクし、パースできた領域数は応答の `ignored_regions` に常に含まれる。画像と全く交差しない領域は `out_of_bounds_regions` として応答される。画像と交差するが一部が画像外へはみ出す領域はクリップされて意図より狭くマスクされるため、`partially_out_of_bounds_regions` として応答される。`perceptual` で両画像のサイズが異なる場合、同じ `x,y,w,h` は各画像自身のピクセル座標として適用されるため別の領域をマスクし得る（範囲内なら `out_of_bounds_regions` は出ない）。`details` に注記し、`warnings` にも同じ注意を付ける。`layout_tree` / `layout_integrity` では BoundingBox の中心点が領域内にあるノードを除外し（`layout_tree` では両側から、`layout_integrity` では Web ノードを）、除外数は `ignored_count` に加算される（全件除外時は `skipped`）。入力中のどのノード中心とも重ならない領域は `unmatched_ignore_regions` として応答される。`layout_tree` では Figma 側・Web 側に同一の領域座標が適用される（Figma キャンバスにオフセットがある場合は要座標合わせ）。string / string[] 以外は `argument 'ignore_region' must be a string or a JSON array of strings` のエラー。Go サーバーのツールスキーマ上は string 型の宣言なので、MCP 直結でスキーマ検証を行うクライアントではセミコロン区切り文字列を使う（Pi 拡張は string / string[] を宣言している）。 |
| `viewport_preset` | string | `layout_integrity` | `ipad_portrait` / `ipad_landscape` | 未指定時は縦向き相当 | iPad 既定サイズ。`ipad_portrait` = 768×1024、`ipad_landscape` = 1024×768。 |
| `viewport_width` | number | `layout_integrity` | 0 より大 | 768 | CSS ピクセルのビューポート幅。指定時は `viewport_preset` の幅を上書きする。 |
| `viewport_height` | number | `layout_integrity` | 0 より大 | 1024 | CSS ピクセルのビューポート高さ。指定時は `viewport_preset` の高さを上書きする。 |
| `count_extra_web` | boolean | `layout_tree` | true / false | false | `true` の場合、どの Figma ノードにもマッチしなかった Web ノード（実装側の余分な要素）を一致率の分母に加算して一致率を下げる。 |
| `check_overlap` | boolean | `layout_integrity` | true / false | false | `true` の場合、検査対象ノード（`ignore_nodes` / `ignore_region` 適用後・非ゼロ幾何）の全ペアのうち、`parent` の連鎖で祖先・子孫の関係にないものの Bounding Box が幅・高さともに 1px 超で交差するとき `sibling_overlap` を返す。`detail` に重なっている相手の selector と交差の幅・高さ（px）、`overflow_px` に交差の幅と高さの小さい方が入る（`edge` は空、`child_edge` / `limit_edge` は 0）。既定 `false` では既存の応答は変わらない。意図的な重なり（ドロップダウン等）は `ignore_nodes` で除外する。実効値は応答の `check_overlap` に返る。 |
| `max_details` | integer | `layout_tree` / `layout_integrity` | 0 以上 | 0 | `details` 行の最大件数。0（未指定）は無制限。1 以上のとき先頭の要約行は件数に数えず残し、続く行を先頭から指定件数に切り詰めて、末尾に `... and N more details omitted (max_details=M)` を付け、省略件数を `details_omitted` で返す。`layout_tree` は加えて `mismatched_pairs` / `mismatched_nodes` / `extra_web_nodes` / `matched_pairs` も同じ件数に切り詰め、省略時は `mismatched_pairs_omitted` / `mismatched_nodes_omitted` / `extra_web_nodes_omitted` / `matched_pairs_omitted` を返す（`extra_web_count` は実件数のまま。`ignored_nodes` は `ignored_count` と一致させるため対象外）。`layout_integrity` は `details` と `issues` を同じ件数に切り詰め、省略時は `issues_omitted` を返す（`issue_count` は実件数のまま）。 |
| `max_diff_cells` | integer | `perceptual` | 0 以上 | 0 | `diff_cells` の最大件数。0（未指定）は無制限。1 以上のとき先頭（行優先順）から指定件数に切り詰め、省略した件数を `diff_cells_omitted` で返す。`diff_blocks` / `total_blocks` / `diff_region` は影響を受けず、全不一致セルを表す。CLI では `--max-diff-cells` に対応する。 |
| `max_matched_details` | integer | `layout_tree` | 0 以上 | 20（未指定時） | `details` の一致ペア行（`Matched: '…' ↔ '…'`）の最大件数。未指定時は 20。超過時は先頭から指定件数を残し、末尾に `... and N more matched pairs omitted (max_matched_details=M)` を付ける。明示的な 0 は無制限。`matched_nodes` は全件の件数のまま返し、`matched_pairs` は `max_details` 未指定なら全件返す。`max_details` とは独立に適用され、`max_details` の切り詰めはその後に行われる。CLI では `--max-matched-details` に対応する。 |
| `generate_diff` | boolean | `perceptual` / `strict` | true / false | true | `false` の場合は差分画像の PNG/base64 化を行わず、`diff_image` は空文字列で返される。`strict` の `diff_regions` は in-memory マスクから算出するため `false` でも返る。 |
| `diff_on_mismatch` | boolean | `perceptual` / `strict` | true / false | false | `true` かつ判定が `success` の場合、応答の `diff_image` を空文字列にする（失敗時の分析用に差分画像は残しつつ、成功時のトークン消費を抑える）。`generate_diff=false` のときはもともと空。 |
| `diff_image_content` | boolean | `perceptual` / `strict` | true / false | false | `true` かつ `diff_image` が空でない場合、JSON テキストの後に MCP image コンテンツ（`image/png`）を付ける。既定は JSON のみ。 |

### `layout_tree` / `layout_integrity` 入力 JSON スキーマ

`figma_layout` / `figma_layout_path` の内容は **FigmaNode オブジェクトの配列**（`layout_tree` のみ）、`web_layout` / `web_layout_path` の内容は **WebNode オブジェクトの配列** の JSON です（`layout_tree` と `layout_integrity` で共通）。

**Figma 側（FigmaNode）:**

| フィールド | 型 | 必須 | 説明 |
| :--- | :--- | :--- | :--- |
| `id` | string | ○ | Figma ノード ID。`parent` の参照先、および `ignore_nodes` の除外対象としても使用される。同一 `id` が複数ある場合、親参照インデックスは先勝ち（最初のノード）を使い、応答に `duplicate_node_identifiers` が付く（`status` / `match_rate` は変えない）。 |
| `name` | string | ○ | Figma ノード名。details 出力、および `ignore_nodes` の除外対象としても使用される。 |
| `x` / `y` / `w` / `h` | number | ○ | ノードの BoundingBox（Figma キャンバス上の絶対座標とサイズ）。 |
| `parent` | string | — | 親ノードの `id`。省略時は親なしとして扱われる。入力内のどの `id` にも一致しない場合は絶対座標比較へフォールバックし、応答に `unresolved_parent_refs` が付く。 |

**Web 側（WebNode）:**

| フィールド | 型 | 必須 | 説明 |
| :--- | :--- | :--- | :--- |
| `selector` | string | ○ | 要素識別子（CSS セレクタ等）。`parent` の参照先、および `ignore_nodes` の除外対象としても使用される。同一 `selector` が複数ある場合、親参照インデックスは先勝ち（最初のノード）を使い、応答に `duplicate_node_identifiers` と `duplicate_web_selectors`（接頭辞なしの selector 一覧）が付く（`status` / `match_rate` は変えない）。 |
| `x` / `y` / `w` / `h` | number | ○ | 要素の BoundingBox（**絶対 CSS px**。ドキュメント／ページ共通の座標空間。キー名は `w` / `h` であり `width` / `height` ではない）。 |
| `parent` | string | — | 親要素の `selector`。省略時は親なしとして扱われる。入力内のどの `selector` にも一致しない場合は絶対座標比較へフォールバックし、応答に `unresolved_parent_refs` が付く。 |

DOM からの抽出手順（`getBoundingClientRect()` + `window.scrollX` / `window.scrollY` で絶対 CSS px にするコピペ用スニペット、親相対オフセットを `x` / `y` に入れない注意、`layout_integrity` でも同じ WebNode JSON を使うこと）は [`skills/design-compare/SKILL.md`](skills/design-compare/SKILL.md) の **Step 2** を参照してください。

最小例 — `figma_layout`（`figma_layout_path` で指定するファイルも同じ形式）:

```json
[
  {"id": "1", "name": "Card", "x": 0, "y": 0, "w": 400, "h": 300},
  {"id": "2", "name": "Button", "x": 100, "y": 100, "w": 200, "h": 50, "parent": "1"}
]
```

最小例 — `web_layout`（`web_layout_path` で指定するファイルも同じ形式）:

```json
[
  {"selector": "#card", "x": 0, "y": 0, "w": 400, "h": 300},
  {"selector": "#card button.primary", "x": 100, "y": 100, "w": 200, "h": 50, "parent": "#card"}
]
```

`parent` を持つノードは「親の BoundingBox に対する相対的な位置・サイズ（比率 0–1）」で比較され、レスポンシブなスケール差が吸収されます。親を持たないノード（および幅・高さが 0 の親を持つノード、解決できない `parent`）は絶対座標のまま比較され、比較ペアの片側でも絶対座標なら両側を生ピクセルにそろえます。このとき比率の `threshold`（0.0–1.0、既定 0.15）ではなく **px 差分** に対して `absolute_tolerance_px`（0 以上、単位 px）が適用されます。`absolute_tolerance_px` 未指定時は `threshold` の値を px として使うため、既定の組み合わせでは 0.15px で従来どおり判定されます（親なしの最小構成で数 px のズレを許容したい場合は `absolute_tolerance_px` を明示してください）。実比較されたペアのうち絶対座標空間で比較された件数は応答の `absolute_mode_pairs` に、その Figma ノード名は `absolute_mode_nodes` に入り、`details` にも 1 行注記されます。`parent` が空でないのに解決できない参照、および自己参照（`parent` がそのノード自身）は `status` を変えず `unresolved_parent_refs`（例: `Figma: '999'` / `Web: '.foo'`）として応答されます（`unmatched_ignores` と同様の誤用検出）。同一 Figma `id` / Web `selector` が複数ある場合も `status` / `match_rate` は変えず、親参照は先勝ちのまま `duplicate_node_identifiers`（例: `Figma: '1:23'` / `Web: '.item'`）で通知します。Web `selector` の重複は接頭辞なしの一覧 `duplicate_web_selectors`（例: `[".item"]`）でも返します。

`id` / `name`（Figma）と `selector`（Web）は空文字を拒否します。`x` / `y` / `w` / `h` はキー欠落を拒否します（明示的な `0` は許可）。欠落や空識別子はツール実行エラーになり、メッセージにノードインデックスとフィールド名が含まれます（例: `Figma layout node at index 1 is missing required field 'w'`）。

必須キーは揃っているが Figma または Web のいずれかで過半数のノードの幅または高さが 0 の場合、`status` は変えず応答に `zero_geometry_warning` を付けます（`unmatched_ignores` と同様の誤用検出）。警告文はゼロ幾何が過半数だった側のキー名を案内します（Figma 側なら `{"id","name","x","y","w","h","parent"}`、Web 側なら `{"selector","x","y","w","h","parent"}`。両側とも過半数なら Figma 側）。`layout_integrity` でも Web 側だけで同じ過半数判定を行い、警告に加えて `details` へ `checked_nodes` と入力ノード数の差を 1 行で説明します（全ノードが 0 の既存 `mismatch` はそのまま）。

---

## 3. レスポンスフィールド (`compare_design`)

`compare_design` の成功時レスポンス（ツール実行エラーではない JSON）のフィールドをモード別に示します。合否は `status` が唯一の判定です。`match_rate`（例: `"100.00%"`）は表示用文字列なのでパースしないでください。数値の一致率が必要なときは、判定と同じ値を見たいなら `judged_match_rate`、丸め前の生値を見たいなら `match_rate_value` を使ってください。

### `status` の取りうる値

| 値 | 意味 | 出るモード |
| :--- | :--- | :--- |
| `success` | 合格（閾値を満たした、または崩れ 0 件） | 全モード |
| `mismatch` | 不合格（閾値未達、または崩れ 1 件以上 / 検査対象なし） | 全モード |
| `skipped` | 比較・検査を実施していない（全ノードが `ignore_nodes` / `ignore_region` で除外された等） | `layout_tree` / `layout_integrity` のみ |

`perceptual` / `strict` に `skipped` はありません。入力エラーやモード非対応パラメータは JSON 応答ではなくツール実行エラー (`IsError: true`) になります。

### 比較モード共通（`layout_tree` / `perceptual` / `strict`）

| フィールド | 型 | 説明 |
| :--- | :--- | :--- |
| `status` | string | 上記の合否。 |
| `mode` | string | 実行したモード名。 |
| `match_rate` | string | 一致率の表示用文字列（`%.2f%%`）。パースせず表示に使う。 |
| `match_rate_value` | number | 丸め前の一致率の生値（0.0–100.0）。合否は小数第2位に丸めた値で判定するため、丸め帯では `pass_rate` / `min_match` との大小比較が `status` と食い違うことがある。合否の再判定には使わない。 |
| `judged_match_rate` | number | 合否判定に実際に使った一致率（`match_rate_value` を小数第2位に丸めた値、`match_rate` の表示桁と同じ）。`pass_rate` / `min_match` と直接大小比較できる。 |
| `details` | string / string[] | 人間向けの補足。`layout_tree` は文字列配列、画像モードも配列。 |

`layout_integrity` は Figma 比較ではないため `match_rate` / `match_rate_value` / `judged_match_rate` を返しません（`status` / `mode` / `details` は返す）。

### `layout_tree`

| フィールド | 型 | 常に返す | 説明 |
| :--- | :--- | :--- | :--- |
| `matched_nodes` | number | ○ | 一致したノード対数。 |
| `total_nodes` | number | ○ | 分母（比較ペア数。`count_extra_web=true` なら余分な Web ノードも含む）。 |
| `ignored_count` | number | ○ | `ignore_nodes` / `ignore_region` で除外したノード数。 |
| `ignored_nodes` | string[] | 非空時のみ | 除外したノードの識別子（例: `figma:1:23`, `web:#date-banner`）。件数は `ignored_count` と一致する。`layout_integrity` でも同フィールドを `web:<selector>` 形式で返す（件数は `ignored_count` と一致）。 |
| `effective_threshold` | number | ○ | 判定に使った BoundingBox 許容差（未指定時は既定 0.15）。 |
| `absolute_tolerance_px` | number | ○ | 絶対座標ペアに実際に使った px 許容差（未指定時は `effective_threshold` と同じ値。既定は 0.15）。 |
| `pass_rate` | number | ○ | 合格に使った最低一致率 %（未指定時は既定 98.0）。 |
| `count_extra_web` | boolean | ○ | 余分な Web ノードを一致率の分母に加算したか（未指定時は既定 `false`）。 |
| `extra_web_count` | number | ○ | どの Figma ノードにもマッチしなかった Web ノード数（不一致ペアの相手側は含まない）。 |
| `absolute_mode_pairs` | number | ○ | 実比較ペアのうち絶対座標（生 px）空間で比較された件数。この件数では比率の `threshold` ではなく `absolute_tolerance_px` が px に対して適用される。 |
| `absolute_mode_nodes` | string[] | 非空時のみ | 絶対座標（生 px）空間で比較した Figma ノード名。件数は `absolute_mode_pairs` と一致する。`parent` の付け忘れやサイズ 0 の親を探す手がかりに使う。 |
| `unmatched_ignores` | string[] | 非空時のみ | `ignore_nodes` のうちどのノードにも一致しなかったエントリ。 |
| `unmatched_ignore_regions` | string[] | 非空時のみ | 入力中のどのノード中心とも重ならない `ignore_region`（`ignore_nodes` で除外したノードも数える）。 |
| `extra_web_nodes` | string[] | 非空時のみ | 余分な Web ノードのセレクタ。`max_details` > 0 のときは先頭からその件数までに切り詰め（`extra_web_count` は実件数のまま）。 |
| `details_omitted` | number | 切り詰め時のみ | `details` から省略した件数（`max_details` > 0 かつ実件数が上限超のとき）。 |
| `extra_web_nodes_omitted` | number | 切り詰め時のみ | `extra_web_nodes` から省略した件数（`max_details` > 0 かつ実件数が上限超のとき）。 |
| `mismatched_nodes` | object[] | 非空時のみ | tolerance 超過の不一致ペア。`figma_id` / `figma_name` / `web_selector` / `diff` / `dx` / `dy` / `dw` / `dh` / `space`（`relative` = 親ボックス比、`absolute` = 生 px。`dx`/`dw` の単位はこの値に従う。`details` の幾何差分と同じ数値）。`max_details` > 0 のときは先頭からその件数までに切り詰め。 |
| `mismatched_nodes_omitted` | number | 切り詰め時のみ | `mismatched_nodes` から省略した件数（`max_details` > 0 かつ実件数が上限超のとき）。`mismatched_pairs` は `no_unused_web_elements` も含むため `mismatched_pairs_omitted` とは一致しない。 |
| `mismatched_pairs` | object[] | 非空時のみ | 不一致ペア（tolerance 超過と Web 候補枯渇の両方）。`figma_id` / `figma_name` / `reason`（`exceeds_tolerance` \| `no_unused_web_elements`）。超過時は `web_selector` / `geometric_diff` / `tolerance` / `space`（`relative` \| `absolute`）も付く。`max_details` > 0 のときは先頭からその件数までに切り詰め。 |
| `mismatched_pairs_omitted` | number | 切り詰め時のみ | `mismatched_pairs` から省略した件数（`max_details` > 0 かつ実件数が上限超のとき）。 |
| `matched_pairs` | object[] | 非空時のみ | 一致ペア。`figma_name` / `web_selector`（details の `Matched: '…' ↔ '…'` と同じ対応）。`matched_pairs` 自体は `max_details` 未指定（0）なら全件返し、`max_details` > 0 のときは先頭からその件数までに切り詰める。details の `Matched:` 行は `max_matched_details`（既定 20、明示 0 で無制限）で切り詰められ、省略時は `... and N more matched pairs omitted` 行を付ける。 |
| `matched_pairs_omitted` | number | 切り詰め時のみ | `matched_pairs` から省略した件数（`max_details` > 0 かつ実件数が上限超のとき）。`matched_nodes` は実件数のまま。 |
| `zero_geometry_warning` | string | 非空時のみ | 過半数ノードの `w` または `h` が 0 のときの誤用検出。 |
| `canvas_offset_warning` | string | 非空時のみ | 絶対座標で比較されたペアが少なくとも 1 件不一致で、全ペアの `dw` / `dh` が 1px 以内かつ `dx` / `dy` が一律（1px 以内）のときの原点ズレ検出。Figma キャンバス原点と Web の原点がずれている可能性がある旨と平行移動量（dx, dy）を案内し、`details` にも同じ文を 1 行追加する。`status` / `match_rate` は変えない。 |
| `unresolved_parent_refs` | string[] | 非空時のみ | 解決できない、または自己参照の `parent`。 |
| `duplicate_node_identifiers` | string[] | 非空時のみ | 入力内で重複した Figma `id` / Web `selector`（例: `Figma: '1:23'` / `Web: '.item'`）。親参照インデックスは先勝ちのまま。`status` / `match_rate` は変えない。 |
| `duplicate_web_selectors` | string[] | 非空時のみ | 入力内で 2 回以上現れた Web `selector`（接頭辞なし、初出順に 1 回ずつ。例: `.card`）。`duplicate_node_identifiers` の Web 側と同じ対象を、`mismatched_pairs` の `web_selector` とそのまま突き合わせられる形で返す。親参照は先勝ちのまま、`status` / `match_rate` は変えない。`layout_integrity` でも同フィールドを返す（`status` / `issue_count` は変えない）。 |
| `duplicate_ids` | string[] | 非空時のみ | 入力内で 2 回以上現れた Figma `id`（接頭辞なし、初出順に 1 回ずつ。例: `1:23`）。`duplicate_node_identifiers` の Figma 側と同じ対象。親参照は先勝ちのまま、`status` / `match_rate` は変えない。 |
| `duplicate_selectors` | string[] | 非空時のみ | 入力内で 2 回以上現れた Web `selector`（接頭辞なし、初出順に 1 回ずつ。例: `.card`）。`duplicate_web_selectors` と同じ内容を返す。親参照は先勝ちのまま、`status` / `match_rate` は変えない。`layout_integrity` でも同フィールドを返す（`status` / `issue_count` は変えない）。 |

### `perceptual`

| フィールド | 型 | 常に返す | 説明 |
| :--- | :--- | :--- | :--- |
| `min_match` | number | ○ | 判定に使った最低一致率 %（`threshold` エイリアス解決後を含む。未指定時は既定 98.0）。 |
| `diff_image` | string | ○ | 差分画像の base64 data URI。`generate_diff=false` または `diff_on_mismatch=true` かつ `success` のときは空文字列。空の理由は `generate_diff` / `diff_on_mismatch` と `details` の末尾 1 行（`diff image not generated (generate_diff=false)` / `diff image omitted (diff_on_mismatch=true, status=success)`）で判別できる。 |
| `generate_diff` | boolean | ○ | 判定に使った実効値（未指定時は既定 true）。 |
| `diff_on_mismatch` | boolean | ○ | 判定に使った実効値（未指定時は既定 false）。 |
| `total_blocks` | number | ○ | aHash セル総数（常に 256）。 |
| `diff_blocks` | number | ○ | 不一致セル数。 |
| `image_size_a` / `image_size_b` | string | ○ | 各画像のピクセル寸法（例: `"800x600"`）。 |
| `ignored_regions` | number | ○ | パースできた `ignore_region` の件数。 |
| `warnings` | string[] | 非空時のみ | 一様画像・アスペクト比差、および `ignore_region` 指定時の画像サイズ差など。`status` / `match_rate` は変えない。 |
| `out_of_bounds_regions` | string[] | 非空時のみ | 画像と交差しない `ignore_region`。 |
| `partially_out_of_bounds_regions` | string[] | 非空時のみ | 画像と交差するが一部が画像外へはみ出す `ignore_region`（はみ出した分はマスクされない）。 |
| `diff_cells` | object[] | 非空時のみ | 不一致セルの `{grid_x, grid_y}`（16x16、0–15）。 |
| `diff_cells_omitted` | number | 切り詰め時のみ | `diff_cells` から省略した件数（`max_diff_cells` > 0 かつ不一致セル数が上限超のとき）。 |
| `diff_region` | string | 非空時のみ | 不一致セルの bounding box（画像 A の `"x,y,w,h"`）。 |

### `strict`

| フィールド | 型 | 常に返す | 説明 |
| :--- | :--- | :--- | :--- |
| `total_pixels` | number | ○ | 比較したピクセル総数。 |
| `diff_pixels` | number | ○ | 色差が `threshold` を超えた差分ピクセル数（既定ではアンチエイリアス除外後。`include_aa=true` なら AA 境界も含む）。 |
| `min_match` | number | 指定時のみ | 指定したときだけ判定に使い、応答へ echo する。 |
| `diff_image` | string | ○ | pixelmatch 差分画像の base64 data URI。`generate_diff=false` または `diff_on_mismatch=true` かつ `success` のときは空文字列。空の理由は `generate_diff` / `diff_on_mismatch` と `details` の末尾 1 行で判別できる（文言は `perceptual` と同じ）。 |
| `generate_diff` | boolean | ○ | 判定に使った実効値（未指定時は既定 true）。 |
| `diff_on_mismatch` | boolean | ○ | 判定に使った実効値（未指定時は既定 false）。 |
| `image_size` | string | ○ | 両画像共通のピクセル寸法。 |
| `effective_threshold` | number | ○ | 判定に使った色差許容（未指定時は既定 0.1）。 |
| `include_aa` | boolean | ○ | 判定に使った AA 境界の扱い（未指定時は既定 false。`diff_pixels` が AA 除外後か含むかを示す）。 |
| `ignored_regions` | number | ○ | パースできた `ignore_region` の件数。 |
| `warnings` | string[] | 条件付き | 両画像が単色ベタ塗りで差分 0 のとき（空洞比較）、および `min_match` のみ指定し `max_diff_pixels` を省略したうえで既定 0 が判定を支配して `mismatch` になったとき（既定 0 が判定を支配する旨。合格時は付けない）。`ignore_region` の面積合計（重なりは二重計上）が画像の 50% 以上のとき。`diff_regions` の切り捨てはここには載せず、`diff_region_count` で知らせます。 |
| `out_of_bounds_regions` | string[] | 非空時のみ | 画像と交差しない `ignore_region`。 |
| `partially_out_of_bounds_regions` | string[] | 非空時のみ | 画像と交差するが一部が画像外へはみ出す `ignore_region`（はみ出した分はマスクされない）。 |
| `diff_regions` | object[] | 非空時のみ | 赤い差分ピクセルの bounding box（`generate_diff=false` でも返す）。差分ピクセル数の多い順に最大 10 件。 |
| `diff_region_count` | number | `diff_regions` 非空時のみ | `diff_regions` の切り詰め前の連結成分総数。`len(diff_regions) < diff_region_count` なら上限 10 件で打ち切られています。 |
| `max_diff_pixels` | number | ○ | 判定に使った許容差分ピクセル数（省略時は既定 0）。 |

### `layout_integrity`

| フィールド | 型 | 出現条件 | 説明 |
| :--- | :--- | :--- | :--- |
| `status` | string | 常時 | `success` / `mismatch` / `skipped` |
| `mode` | string | 常時 | 常に `layout_integrity` |
| `viewport_width` / `viewport_height` | number | 常時 | 実効ビューポート（CSS px） |
| `viewport_preset` | string | 実効サイズがプリセットと一致するときのみ | 実効プリセット名。未指定時は既定の `ipad_portrait`。`viewport_width` / `viewport_height` の上書きで実効サイズがプリセットから変わったときは含めない |
| `viewport_preset_overridden` | boolean | 実効サイズがプリセットと一致しないときのみ (`true`) | `viewport_width` / `viewport_height` の上書きで実効サイズがプリセット（未指定時は既定の `ipad_portrait`）から変わったことを示す。プリセットと同一サイズを指定したときは含めない |
| `checked_nodes` | number | 常時 | 検査したノード数（除外・ゼロ幾何を除く） |
| `parsed_nodes` | number | 常時 | `ignore_nodes` / `ignore_region` 適用前の解析した Web ノード総数（0 件でも返る。`checked_nodes` と比較して全件検査されたか判定できる） |
| `skipped_zero_geometry_nodes` | number | 常時 | `w`/`h` ≤ 0 のため検査しなかったノード数（0 のときも返る。`status` / `checked_nodes` は変えない。検査対象が残る場合は `details` の要約行直後にも件数を出す。全件ゼロのときは既存の 1 行メッセージのみ） |
| `parent_checked_nodes` | number | 常時 | `parent` を解決して包含検査した件数。0 なら `parent_overflow` 未適用（`details` の要約行に注記。`layout_tree` の `absolute_mode_pairs` と同種） |
| `issue_count` | number | 常時 | 検出した崩れ件数。合格判定は `status`（`success` のみ合格）で行い、0 でも検査未実施（`status` が `mismatch` / `skipped`）なら不合格 |
| `unchecked_reason` | string | 検査未実施のときのみ | `empty_web_layout`（`web_layout` が空）/ `no_non_zero_geometry`（残りが全てゼロ幾何）/ `all_nodes_ignored`（全件 ignore）。`status` / `issue_count` は変えない |
| `check_overlap` | boolean | 常時 | 兄弟要素の重なり検査（`sibling_overlap`）を行ったか（未指定時は既定 `false`） |
| `issues` | object[] | 崩れあり | 各件の `type` / `selector` / `detail` / `edge`（`left` / `right` / `top` / `bottom`）/ `overflow_px`（はみ出し量の正の px）/ `child_edge`（はみ出した子の辺の座標。左・上は負値もあり得る）/ `limit_edge`（超えた上限。`viewport_overflow_x` は viewport の該当辺で、`right` は `viewport_width`・`left` は `0`。`parent_overflow` は親の該当辺）/ `node`（対象ノードの `x` / `y` / `w` / `h`）。`overflow_px` は常に `child_edge` と `limit_edge` の差の絶対値。`parent_overflow` のときは `parent_selector` も付く。`max_details` > 0 のときは先頭からその件数までに切り詰め（`issue_count` は実件数のまま） |
| `details_omitted` | number | 切り詰め時のみ | `details` から省略した件数（`max_details` > 0 かつ実件数が上限超のとき） |
| `issues_omitted` | number | 切り詰め時のみ | `issues` から省略した件数（`max_details` > 0 かつ実件数が上限超のとき） |
| `details` | string[] | 常時 | 要約行＋各 issue の detail。`parent_overflow` スキップ時は要約に件数を追記。`parent_checked_nodes=0` のときは未適用注記を同じ要約行に追記（`max_details` の切り詰めで issue の detail を押し出さないため）。過半数ゼロ幾何のときは `checked_nodes` と入力差の 1 行も付く。少数の零サイズ除外時は `skipped_zero_geometry` に対応する 1 行注記も付く。ゼロ幾何除外があるときは要約行の直後に `<N> nodes were not checked because their width/height is 0 (hidden elements or mis-keyed geometry)` の行も付く（全件ゼロ・全件除外のときは付かない）。`max_details` > 0 のときは先頭からその件数＋省略行（`... and N more details omitted`）になる |
| `ignored_count` | number | 常時 | `ignore_nodes` / `ignore_region` で除外したノード数 |
| `ignored_nodes` | string[] | 非空時のみ | 除外したノード（`web:<selector>`。件数は `ignored_count` と一致） |
| `unmatched_ignores` | string[] | 非空時のみ | どのノードにも一致しなかった `ignore_nodes` エントリ |
| `unmatched_ignore_regions` | string[] | 非空時のみ | どのノード中心とも重ならなかった `ignore_region` |
| `unresolved_parent_refs` | string[] | 非空時のみ | 入力に無い、または自己参照の `parent`（例: `Web: '.foo'`）。`status` は変えない |
| `duplicate_node_identifiers` | string[] | 非空時のみ | 入力内で重複した Web `selector`（例: `Web: '.card'`）。`duplicate_web_selectors` と同じ対象を `layout_tree` と同じ形式で返す。`status` / `issue_count` は変えない |
| `duplicate_web_selectors` | string[] | 非空時のみ | 入力内で 2 回以上現れた Web `selector`（接頭辞なし、初出順に 1 回ずつ。例: `.card`）。親参照は先勝ちのため 2 件目以降は親として解決されない。`status` / `issue_count` は変えない |
| `duplicate_selectors` | string[] | 非空時のみ | `duplicate_web_selectors` と同じ内容（接頭辞なしの重複 selector 一覧）。`status` / `issue_count` は変えない |
| `parent_overflow_skipped_zero_geom` | number | 1 以上のとき | 親の `w`/`h` が 0 以下のため `parent_overflow` をスキップした子の件数 |
| `parent_overflow_skipped_ambiguous_parent` | number | 1 以上のとき | `parent` の selector が入力内で重複しており親を特定できないため `parent_overflow` をスキップした子の件数（`details` 要約行にも追記。`status` / `issue_count` はスキップ後の結果に従う） |
| `skipped_parent_refs` | string[] | 非空時のみ | 親の `w`/`h` が 0 以下のため `parent_overflow` をスキップした子ごとの selector（出現順。件数は `parent_overflow_skipped_zero_geom` と一致。`status` は変えない） |
| `skipped_zero_geometry` | number | 1 以上のとき | `w`/`h` ≤ 0 のため検査対象から外したノード数（`status` は変えない。少数除外時は `details` に 1 行注記） |
| `zero_geometry_warning` | string | 非空時のみ | 過半数ノードの `w` または `h` が 0 のときの誤用検出（`status` / `issue_count` は変えない。`details` に `checked_nodes` と入力差の 1 行も付く） |

---

## 4. 開発とビルド方法

### 前提条件
- Go 1.26 以上

### ビルド手順
リポジトリルートで以下のコマンドを実行し、バイナリをコンパイルします。

```bash
go build -o design-compare
```

コミット前に `gofmt -w .` で整形してください（CI でも `gofmt -l .` を検査します）。

### CLI ワンショット比較

引数付きで起動すると MCP ハンドシェイクなしで `compare_design` を1回実行し、ツールと同じ応答 JSON を stdout に出して終了します（`0` = success / `2` = mismatch・skipped（比較未実施を含む）/ `1` = エラー）。エラー（`1`）時のエラー本文は、stdout を JSON としてパースする呼び出し側を壊さないよう stderr に出ます。引数なし起動は従来どおり stdio MCP サーバーです。

```bash
./design-compare --mode strict --image-a a.png --image-b b.png --generate-diff=false
./design-compare --mode strict --image-a a.png --image-b b.png --diff-out diff.png
./design-compare --mode perceptual --image-a a.png --image-b b.png --diff-on-mismatch
base64 -w0 a.png > a.b64
base64 -w0 b.png > b.b64
./design-compare --mode strict --image-a-base64-file a.b64 --image-b-base64-file b.b64 --generate-diff=false
base64 -w0 a.png | ./design-compare --mode strict --image-a-base64 - --image-b b.png --generate-diff=false
./design-compare --mode layout_tree --figma-layout-file figma.json --web-layout-file web.json
./design-compare --mode layout_tree --figma-layout '[{"id":"1","name":"card","x":0,"y":0,"w":400,"h":300}]' --web-layout '[{"selector":"#card","x":0,"y":0,"w":400,"h":300}]'
./design-compare --help
./design-compare --version
```

既定では応答 JSON の `diff_image` に base64 PNG が入ります。ターミナルや CI で合否だけを見る場合は `--generate-diff=false`、不一致時だけ画像が欲しい場合は `--diff-on-mismatch` を使ってください（CLI の既定値は MCP と同じで変えていません）。

主なフラグ: `--mode` / `--image-a` / `--image-b` / `--image-a-base64` / `--image-b-base64` / `--image-a-base64-file` / `--image-b-base64-file` / `--figma-layout` / `--web-layout` / `--figma-layout-file` / `--web-layout-file` / `--threshold` / `--min-match` / `--pass-rate` / `--max-diff-pixels` / `--include-aa` / `--ignore-region` / `--generate-diff` / `--viewport-preset` / `--viewport-width` / `--viewport-height` / `--ignore-nodes` / `--count-extra-web` / `--max-details` / `--max-diff-cells` / `--diff-on-mismatch` / `--diff-image-content` / `--diff-image-out` / `--diff-out` / `--fail-on-warnings` / `--version`

真偽値フラグは `--include-aa`（値なしで true）または `--generate-diff=false` の形式で指定し、空白区切りの値（例: `--generate-diff false`）は受け付けません。位置引数や解釈できなかった引数はエラーになります。

`--fail-on-warnings` は CLI 専用です。指定時は応答 JSON の `warnings` が非空なら stderr に `warnings present: ...` の 1 行を出し、終了コード 2 で終了します（JSON 本文と `status` は変えません）。未指定時の挙動は従来どおりで、警告付きの合格でも終了コード 0 になります。CI で終了コードだけを見る場合は、撮影失敗由来の空洞比較（真っ白スクショ同士など）を失敗として検知するためにこのフラグを指定してください。

`--diff-image-out <path>` は CLI 専用です（`--diff-out <path>` はその別名で、両方を指定する場合は同じパスでなければなりません）。指定時のみ応答 JSON の `diff_image`（PNG data URI）をデコードしてそのパスへ（パーミッション 0600 で）書き出し、stdout の JSON では `diff_image` を空文字にし、`details` が配列のときは `diff image written to <path> (diff_image is empty)` を1行追記します（他のフィールドは変わりません）。`--diff-image-out` は `perceptual` / `strict` モードでのみ使用でき、`layout_tree` / `layout_integrity` ではエラーになります。`--generate-diff=false` と同時に指定すると書き出す差分画像が無いためエラー（exit 1）になります。`diff_image` が空のときは書き出さず stderr にその旨を出します。書き出しに失敗したときは stderr にエラーを出して exit 1 とし、比較結果の JSON は出しません。`--diff-image-content` は CLI でも受け付けますが、CLI の出力は JSON テキストのみのため MCP の image コンテンツブロックは出ません（MCP と同じ引数をスクリプトで共有できるようにするための対称性フラグです。差分 PNG は応答 JSON の `diff_image`、または `--diff-image-out` で得てください）。入力側の `image_a_base64` / `image_b_base64` / `figma_layout` / `web_layout` はそれぞれ `--image-a-base64` / `--image-b-base64` / `--figma-layout` / `--web-layout` で渡せます。`--image-a-base64 -` / `--image-b-base64 -` とすると値の代わりに標準入力から base64 を読みます（両方を `-` にはできません）。`--image-a-base64-file <path>` / `--image-b-base64-file <path>` とすると、そのファイルの内容を base64 として読みます（`--image-a-base64` と `--image-a-base64-file` を同時に指定するとエラーになります）。大きな画像はシェル引数として渡すと execve の引数長上限で起動自体が失敗するため、ファイル指定（`--image-a-base64-file` など）または stdin 経由を推奨します。`--image-a-base64` / `--image-b-base64` へ直接渡せるのは、Linux の1引数あたりの上限（128KiB）未満の base64 のみです。実サイズの画像は `--image-a` / `--image-b` のパス入力（またはファイル指定・stdin 経由）を使用してください。

### 単体テストの実行
ブラウザの起動を必要としない超高速なメモリ内画像/ツリーデータ検証テストが実行できます。

```bash
go test -v ./...
```

拡張機能の MCP クライアント（timeout / abort / 子プロセス回収）は Node 組み込みの test runner で検証します。`npm test` は実バイナリ比較ケース用に `go build -o design-compare .` を実行してからテストします（Node 22.18 以降が必要です）。

```bash
npm test
# または: go build -o design-compare . && node --test extensions/design-compare/mcp-client.test.ts
```

### npm への自動リリース
`main` に取り込まれた変更が **10 件**たまるたびに、`.github/workflows/release.yml` が npm へ自動でリリースします。手動でのバージョン更新や `npm publish` は不要です。

- **発火条件:** `main` への push から始まった `ci.yml` が成功したときだけです。PR の CI 完了やフォークリポジトリからの実行では起動しません。`workflow_dispatch` で手動実行する場合は `main` 上で起動してください（他のブランチを指定しても実行されません）。失敗したコミットはリリース対象になりません。
- **件数の数え方:** 直近の `v*` タグ以降のコミット数。`v*` タグがまだ無いリポジトリでは初回コミット以降の全コミットを数えます。CI 完了からリリース処理までの間に `main` が進んでいた場合は公開せずスキップし、最新の `main` の CI 完了時に改めて判定します。
- **版番号:** `package.json` と npm の最新公開版のうち大きい方のパッチを 1 つ上げ、`plugin.yaml`、`.codex-plugin/plugin.json`、各 `marketplace.json` の `plugins[].version`、`main.go` の `version` 定数（`--version` と MCP serverInfo が返す値）も同じ値に揃えます（marketplace 最上位の `version` は形式の版なので更新しません）。
- **処理順:** 公開が成功してから `chore: release vX.Y.Z [skip ci]` を `main` にコミットし、`vX.Y.Z` タグと GitHub リリースを作成します（レジストリとタグのずれを避けるため）。
- **リリースノート:** GitHub リリースの本文は「前回の `v*` タグ以降のコミット件名」から `.github/scripts/release-notes.mjs` で組み立てます。件名先頭の `<type>` だけで節を決め、`feat` は「新機能」、`fix` は「不具合修正」、それ以外は「その他」に並べます。件名は書き換えず、前回タグ以降の比較リンク（Full Changelog）を末尾に付けます。リリース用コミット（`chore: release vX.Y.Z [skip ci]`）は本文に入りません。本文は npm へ公開する前に生成するため、生成に失敗したリリースは公開されません。PR のタイトル（squash 後のコミット件名）を `<type> #issue: 内容 (#PR)` の形で書いておくと、そのまま読みやすいノートになります。
- **必要な設定:** npm の Trusted Publishing（OIDC）。npm 側でリポジトリ `TomokiMatsubuchi/design-compare` とワークフロー `release.yml` を trusted publisher として登録しておいてください。npm 用のリポジトリシークレットは不要です。ワークフロー側には `permissions: id-token: write` が必要で、`.github/workflows/release.yml` に設定済みです。Trusted Publishing には npm 11.5.1 以降が必要なため、ワークフローは公開前に `npm install -g npm@latest` で npm を更新します。trusted publisher の登録が漏れていると、公開はスキップされず publish ステップがエラーで終了します。`main` に PR 必須のブランチ保護をかけている場合は、`github-actions[bot]` からの直接 push が拒否されるため、リリース用の bypass を許可するか保護の対象外にしてください。

---

## 5. 各種ツール（Codex / Claude）へのセットアップ手順

本サーバーは、Codexのローカルプラグインとして動作するほか、Claude DesktopやClaude Codeなどの一般的なMCPクライアントにインポートして使用することができます。

### A. Codex（Piプラグイン）としてインストールする場合
1. **`~/.codex/config.toml` にローカルマーケットプレイスを設定:**
   ```toml
   [marketplaces.design-compare-marketplace]
   source_type = "local"
   source = "/Users/username/workspace/design-compare" # リポジトリへの絶対パス
   ```
2. **Codex CLIでプラグインをインストール:**
   ```bash
   codex plugin add design-compare@design-compare-marketplace
   ```

### B. Claude Desktop に追加する場合
設定ファイル（Mac: `~/Library/Application Support/Claude/claude_desktop_config.json`）の `mcpServers` セクションに以下の設定を追記します。

```json
{
  "mcpServers": {
    "design-compare": {
      "command": "/Users/username/workspace/design-compare/design-compare"
    }
  }
}
```

### C. Claude Code (CLI) に追加する場合
以下のコマンドを実行して、MCPサーバーとして追加します。

```bash
claude mcp add design-compare "/Users/username/workspace/design-compare/design-compare"
```

### D. Pi に追加する場合
npm からインストールすると、`compare_design` ツールと `design-compare` スキルが有効になります。初回ロード時に Go バイナリをビルドするため、利用マシンに **Go 1.26 以上** が必要です。

```bash
pi install npm:design-compare
pi update npm:design-compare   # 更新
pi remove npm:design-compare   # アンインストール
```

---

## 6. 全自動でのデザイン検証ワークフロー

有効化されると、AIエージェントは自動的に他のツール（Figma MCPやChrome-DevTools MCP）と連携して、ログイン状態などを維持したまま全自動でVRT/構造検証を実行します。

### プロンプト例:
> 「Figmaのこのデザイン（Figma URL）と、ローカルの http://localhost:3000/dashboard を比較して。テンプレート（配置）が同じかどうかを検証したい」

### AIの自律的な処理フロー:
実行ごとに一意な作業ディレクトリ（例: `/tmp/design-compare-<一意な接尾辞>/`）を作り、成果物はそこにだけ保存する。`/tmp` 直下の固定名は使わない（並列呼び出しや縦横の取り直しでキャプチャが混ざるのを防ぐ）。

1. **デザインデータの取得:**
   AIが `figma` MCPを使ってデザイン画像やレイアウト座標（JSON）を取得し、例として `$RUN/figma.png` に保存する。
2. **実装データの取得:**
   AIが `chrome-devtools` MCP等を使ってWebページを自動操作（必要なら自動ログイン）し、実装された要素のスクショやDOM座標（JSON）を取得し、例として `$RUN/web.png` に保存する。
3. **比較の実行:**
   AIが本ツールの `compare_design` を呼び出して比較を実行。
   * 例: `compare_design(mode="layout_tree", figma_layout="...", web_layout="...", pass_rate=95.0)`
   * 画像比較の例: `compare_design(mode="perceptual", image_path_a="$RUN/figma.png", image_path_b="$RUN/web.png")`（`strict` も同じパス）
   * 加えて、ブラウザを iPad 縦向き 768×1024 と横向き 1024×768 にリサイズして DOM を取り直し、向きごとに別名で保存する（例: `$RUN/web-portrait.json` / `$RUN/web-landscape.json`）。`mode="layout_integrity"` をそれぞれ別ファイルで呼び出す（横向きは `viewport_preset="ipad_landscape"`）。縦向きの座標やファイルを横向き検査に使い回さない。
4. **結果の分析とコード修正:**
   AIが一致率や差分を分析し、レイアウトがズレているCSSやHTMLを自動で修正・再検証します。

---

## 7. 注意・制限事項 (環境による表示の揺らぎ)

比較アルゴリズム（ハッシュ計算や幾何判定）自体はプログラムとして決定論的ですが、以下の**プラットフォーム固有のレンダリング差（非決定的な要素）**により、同じWebコードであっても実行マシンによって比較結果に微細なブレが生じる場合があります。

1. **OS/ブラウザによるフォントレンダリングの差:**
   フォントエンジン（MacのCoreText、LinuxのFreeTypeなど）の違いにより、文字のピクセル位置やアンチエイリアスの太さが微妙に変化します。
2. **ディスプレイ解像度 (DPI) の差:**
   Retinaディスプレイ環境と非Retina環境では、スクリーンショットの画素数や縮小処理時のブレンドピクセルが変化します。
3. **GPUハードウェアアクセラレーションの差:**
   ブラウザのGPUレンダリングによって、グラデーションや色の境界部分で数カラー値の微差が生じることがあります。
4. **巨大画像:** 画像入力の唯一の通過点で、PNG（IHDR）と GIF（Logical Screen Descriptor）の先頭バイトから各辺 8192px 超をデコード前に拒否する（JPEG・WebP はヘッダ解析が複雑なためこの段階では対象外。後段の `DecodeConfig` / 展開後チェックが担保する）。あわせてフルデコード前にヘッダ寸法を確認し、総ピクセル 50,000,000 を超える入力は展開せずエラーにする（フルページ撮り直しミスなどによる OOM 防止）。超過時はリサイズまたは切り出しが必要。パス入力では読み込み前にファイルサイズも確認し、512 MiB 超は拒否する（8192×8192 画像を符号化した現実的な最大より十分大きい安全網で、正常な入力は拒否しない）。
5. **巨大レイアウト JSON:** レイアウト JSON はインライン・パスとも 32 MiB（33554432 bytes）まで。超過時はエラーになる。

---

## 8. セキュリティ上の注意（信頼モデル）

本サーバーはローカル実行のMCPサーバーとして設計されています。以下のパラメータで指定された
ファイルパスはそのまま解決され、**サーバープロセスの権限で**ローカルファイルシステムから
読み込まれます（ディレクトリ制限やサンドボックス化は行われません）。

- `image_path_a` / `image_path_b`（`perceptual` / `strict` モード）
- `figma_layout_path`（`layout_tree` モード）
- `web_layout_path`（`layout_tree` / `layout_integrity` モード）

そのため、信頼できない入力に由来するパスをこれらのパラメータに渡す構成（例: 不特定多数の
ユーザー入力をMCPクライアント経由で渡す、サーバーをネットワーク越しに公開する）では、
任意のローカルファイルを読み取られる可能性があります（パストラバーサル的な読み取り）。

安全に利用するための指針:

1. 本サーバーを呼び出すMCPクライアント（Claude Desktop / Claude Code / Codex など）は、
   ユーザー自身が設定した信頼できるものに限定してください。
2. 本サーバーを信頼できないネットワーク越しに公開しないでください。
3. 信頼できない入力を扱うシステムからファイルを渡す必要がある場合は、パスではなく
   内容を直接渡せる `image_a_base64` / `image_b_base64`（base64文字列）や
   `figma_layout` / `web_layout`（インラインJSON）を使用してください。

---

## 9. 破壊的変更 (Breaking Changes)

### `diff_image_path` → `diff_image` （フィールド名変更）

`perceptual` モードのレスポンスにおいて、差分画像のフィールド名を `diff_image_path` から `diff_image` に変更しました。`strict` モードと命名を統一し、いずれのモードでも base64 data URI 形式で返却するようになりました。

**影響:** 既存クライアントが `diff_image_path` を参照している場合、フィールド名の更新が必要です。

なお `generate_diff` を `false` に指定した場合は差分画像を生成せず、`diff_image` は空文字列で返されます。

### モード非対応パラメータの明示的エラー化

従来は、モードごとに効果を持たないパラメータ（例: `perceptual` / `strict` モードへの `ignore_nodes`、`layout_tree` モードへの `max_diff_pixels`、`perceptual` モードへの `pass_rate`）を指定しても警告なく無視され、呼び出し側は「除外・合格ラインが効いているつもり」のまま判定結果を受け取る状態でした。

これを防ぐため、モードごとのパラメータ許可マップによる照合を導入しました。非対応モードでパラメータを指定すると、比較を実行せずに `parameter 'X' is not supported in mode 'Y'` のツール実行エラー (`IsError: true`) を返します。

各パラメータが有効なモード:

| パラメータ | 有効なモード |
| :--- | :--- |
| `image_path_a` / `image_path_b` / `image_a_base64` / `image_b_base64` | `perceptual`, `strict` |
| `figma_layout` / `figma_layout_path` | `layout_tree` |
| `web_layout` / `web_layout_path` | `layout_tree`, `layout_integrity` |
| `ignore_nodes` | `layout_tree`, `layout_integrity` |
| `count_extra_web` / `pass_rate` / `absolute_tolerance_px` / `max_matched_details` | `layout_tree` |
| `check_overlap` | `layout_integrity` |
| `max_details` | `layout_tree`, `layout_integrity` |
| `max_diff_cells` | `perceptual` |
| `ignore_region` | `layout_tree`, `perceptual`, `strict`, `layout_integrity` |
| `generate_diff` / `diff_on_mismatch` / `diff_image_content` / `min_match` | `perceptual`, `strict` |
| `max_diff_pixels` / `include_aa` | `strict` |
| `threshold` | `layout_tree`, `perceptual`, `strict` (`perceptual` では `min_match` の後方互換エイリアスとして 1.0–100.0 を受け付ける。`min_match` との同時指定は不可) |
| `viewport_preset` / `viewport_width` / `viewport_height` | `layout_integrity` |

**影響:** 既存クライアントがモード非対応のパラメータを渡していた場合、それらの呼び出しはエラーになります。該当パラメータを除外するか、対応するモードで指定し直してください。

### perceptual モードの `min_match` と `threshold` の同時指定

従来は `perceptual` モードで `min_match` と `threshold` を同時に渡すと、`threshold` は範囲検証もされず黙って無視され、`min_match` のみで判定されていました。呼び出し側は `threshold` が効いているつもりで結果を受け取り、誤った確信を得る状態でした（例: `threshold=0.1` は `min_match` 未指定時には strict スケールとの混同としてエラーになる値でも、同時指定では無視されていました）。

これを防ぐため、`image_path_a` と `image_a_base64` と同様に相互排他とし、同時指定時は比較を実行せずに `only one of min_match and threshold can be specified` のツール実行エラー (`IsError: true`) を返します。`threshold` 単独指定の後方互換は維持されます。

**影響:** 既存クライアントが `perceptual` モードで両方を渡していた場合、どちらか一方に揃えてください。新規呼び出しでは `min_match` を使ってください。
