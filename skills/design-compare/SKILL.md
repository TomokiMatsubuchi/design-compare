---
name: "design-compare"
description: "MANDATORY. This skill MUST be activated for any tasks involving implementing, modifying, or styling web pages/components based on Figma designs. It enforces verifying the visual and structural fidelity using `design-compare`."
---

# Design Compare (Layout and Visual Verification) Skill

This skill enforces verification of visual and structural fidelity by comparing Figma designs with Web implementations.

> [!IMPORTANT]
> **CRITICAL MANDATORY RULE:**
> You **MUST** run the verification workflow described below before declaring any Figma-to-Web implementation task complete. **Do NOT report task completion without executing `design-compare` and outputting its comparison results.**

## Prerequisites

Ensure the following MCP servers are configured:
1. **Figma Dev Mode MCP Server**: To download figma frames/nodes and retrieve layout metadata.
2. **chrome-devtools-mcp** (or **playwright-cli**): To capture web screenshots and extract DOM element geometry (Bounding Boxes).
3. **design-compare**: To perform layout-tree, perceptual, strict, or layout-integrity comparisons.

## Core Verification Workflow

When asked to verify how well a web page implementation matches a Figma design, execute the following multi-mcp workflow:

**Working directory for artifacts:** Create one unique directory per verification run (e.g. `/tmp/design-compare-<unique-suffix>/` where `<unique-suffix>` is a timestamp, PID, or random id). Save every capture under that directory and reuse the **same filenames** across Steps 1–3. Do **not** write fixed names under `/tmp/` itself — `compare_design` may run in parallel, and reusing `/tmp/figma.png` (etc.) can mix captures across calls or orientations.

Example layout for one run (`RUN=/tmp/design-compare-<unique-suffix>`):
- `$RUN/figma.png` — Figma node image
- `$RUN/web.png` — Web screenshot
- `$RUN/figma_layout.json` — Figma node list for `layout_tree` (Step 3)
- `$RUN/web_layout.json` — Web DOM boxes for `layout_tree` (Step 3)
- `$RUN/web-portrait.json` — DOM boxes at iPad portrait (Step 5)
- `$RUN/web-landscape.json` — DOM boxes at iPad landscape (Step 5)

### Step 1: Gather Figma Design Data
Use the **Figma MCP server** to fetch:
- Node image: Save to `$RUN/figma.png` (e.g. `/tmp/design-compare-20261029-a1b2/figma.png`).
- Node metadata: Extract the layout bounding boxes into a **FigmaNode** JSON array for `figma_layout` / `figma_layout_path`.

**FigmaNode schema** (required keys: `id`, `name`, `x`, `y`, `w`, `h`; optional `parent` = parent node's `id`):

```json
[
  {"id": "1", "name": "Card", "x": 0, "y": 0, "w": 400, "h": 300},
  {"id": "2", "name": "Button", "x": 100, "y": 100, "w": 200, "h": 50, "parent": "1"}
]
```

Keys are `w` / `h` — **not** `width` / `height`. Save the array to `$RUN/figma_layout.json` (or pass it inline as `figma_layout`).

| Field | Required | Meaning |
| :--- | :--- | :--- |
| `id` | yes | Figma node id; the target other nodes reference via `parent` |
| `name` | yes | Figma node name (used in details output and `ignore_nodes`) |
| `x` / `y` / `w` / `h` | yes | Bounding box in absolute px on the Figma canvas |
| `parent` | no | Parent node's `id` (must match another node's `id` in the same array); omit for a root node |

See [README §2](../../README.md) ("Figma 側（FigmaNode）" table) for the full field definitions.

If the Figma tool returns only parent-relative `x` / `y`, convert them to absolute coordinates by adding the parent's absolute `x` / `y` (starting from the root) before passing them. A `parent` that matches no `id` is reported in `unresolved_parent_refs`, and that node is compared in raw px (counted in `absolute_mode_pairs`, which also includes root nodes); as in Step 6, verification is not complete until `unresolved_parent_refs` is empty.

**Coordinate origin — align the frame origin with the Web document origin:** a root node (no `parent`) is compared in raw px (absolute mode; `absolute_tolerance_px` applies), not as a ratio of a parent box. If you pass Figma canvas coordinates as-is, the frame's canvas offset (often far from 0,0) becomes a false mismatch against the Web node's document coordinates. Rebase the coordinates so the frame origin is the shared origin — e.g. set the root node's `x` / `y` to `0` (subtract the frame's canvas offset) — mirroring Step 2's rule that every Web node lives in one shared absolute space.

### Step 2: Gather Web Implementation Data
Use your browser automation MCP tools (chrome-devtools-mcp or playwright-cli):
- Capture page screenshot: Save to `$RUN/web.png` (e.g. `/tmp/design-compare-20261029-a1b2/web.png`).
- Extract DOM bounding boxes into a **WebNode** JSON array for `web_layout` / `web_layout_path`. For each node include `selector`, `x`, `y`, `w`, and `h`, and also `parent` (the parent element's `selector` in the same array) whenever a parent/child relationship should be checked. Schema-wise `parent` remains optional (README §1), but captures that omit it never run `parent_overflow` in `layout_integrity`.

**WebNode schema** (same JSON for `layout_tree` and `layout_integrity`; required keys: `selector`, `x`, `y`, `w`, `h`; optional `parent` = parent node's `selector`):

```json
[
  {"selector": "#card", "x": 0, "y": 0, "w": 400, "h": 300},
  {"selector": "#card button.primary", "x": 100, "y": 100, "w": 200, "h": 50, "parent": "#card"}
]
```

| Field | Required | Meaning |
| :--- | :--- | :--- |
| `selector` | yes | Element id used for matching and as the target of `parent` |
| `x` / `y` / `w` / `h` | yes | Bounding box in **absolute CSS px** (document / page coordinates shared by every node) |
| `parent` | no | Parent node's `selector` string (not a DOM parentNode walk result unless that string matches an entry's `selector`) |

Keys are `w` / `h` — **not** `width` / `height`. Coordinates must live in one shared absolute space; do **not** pass parent-relative offsets as `x` / `y` (the comparator derives parent ratios itself via `getWebRelativeCoords`). Do not mix scrolled and unscrolled samples in the same array.

**Copy-paste extraction snippet** (run in the page; add `window.scrollX` / `window.scrollY` to `getBoundingClientRect()`):

```javascript
// nodes: [{ selector: '.frame' }, { selector: '.card', parent: '.frame' }, ...]
function extractWebLayout(nodes) {
  return nodes.map(({ selector, parent }) => {
    const els = document.querySelectorAll(selector);
    if (els.length === 0) throw new Error(`missing: ${selector}`);
    if (els.length > 1) throw new Error(`${selector} matches ${els.length} elements; split it into unique selectors (e.g. :nth-of-type)`);
    const el = els[0];
    const r = el.getBoundingClientRect();
    const node = {
      selector,
      x: r.left + window.scrollX,
      y: r.top + window.scrollY,
      w: r.width,
      h: r.height,
    };
    if (parent) node.parent = parent;
    return node;
  });
}
JSON.stringify(extractWebLayout([
  { selector: '.frame' },
  { selector: '.card', parent: '.frame' },
]));
```

**Repeated elements (cards, list rows):** `selector` is also the node's unique key, and `layout_integrity` only checks the nodes you pass in, so a capture that silently keeps only the first match leaves the other instances unchecked while the run still reports `success`. The snippet therefore throws when a selector matches more than one element. Split such selectors with `:nth-of-type(n)` (or similar) and list every instance, confirming that `querySelectorAll(selector).length` equals the number of `web_layout` entries for that selector. Enumerate the Figma side at the same granularity.

Pass the resulting array as `web_layout` (or write it to a file and use `web_layout_path`). For Step 5 `layout_integrity`, resize the viewport to **768×1024** (portrait) or **1024×768** (landscape), then recapture DOM boxes in this same WebNode shape — do not reuse coordinates from a different viewport size.

### Step 3: Run the Comparison
Call the `compare_design` tool from **design-compare** using the appropriate mode:

*   **Mode: `layout_tree` (Recommended for pure structural/template validation)**
    *   Use when you want to verify if components are placed in the correct hierarchy and alignment without worrying about precise text changes, fonts, or minor coloring.
    *   Parameters: `mode: "layout_tree"`, plus either `figma_layout: "[...]"` **or** `figma_layout_path: "/tmp/design-compare-<unique-suffix>/figma_layout.json"`, and either `web_layout: "[...]"` **or** `web_layout_path: "/tmp/design-compare-<unique-suffix>/web_layout.json"`.
    *   `figma_layout` and `figma_layout_path` are mutually exclusive (provide exactly one); same for `web_layout` and `web_layout_path`.
    *   For pages with many nodes, write the browser/Figma tool output to files under `$RUN` and pass `*_path` instead of inlining large JSON (avoids token bloat and escaping mistakes).
*   **Mode: `perceptual` (Recommended for visual template verification)**
    *   Use when comparing images, but you want to ignore minor sub-pixel rendering quirks, text content differences, or anti-aliasing details. It scales down and checks macro-layout blocks.
    *   Parameters: `mode: "perceptual"`, `image_path_a: "/tmp/design-compare-<unique-suffix>/figma.png"`, `image_path_b: "/tmp/design-compare-<unique-suffix>/web.png"`
*   **Mode: `strict` (Recommended for visual regression / detail verification)**
    *   Use when checking exact visual styles (color matches, border widths, exact layouts) using Pixelmatch.
    *   Parameters: `mode: "strict"`, `image_path_a: "/tmp/design-compare-<unique-suffix>/figma.png"`, `image_path_b: "/tmp/design-compare-<unique-suffix>/web.png"`
    *   **Both images must have identical pixel dimensions (width and height) before comparison; otherwise it fails with `image size mismatch`.** First choice is to recapture both with the same viewport and DPR (e.g. match a Retina 2x Figma export with a DPR 2 screenshot). If you need to compare differently sized images as-is, switch to `perceptual`.

### Step 4: Verify Interaction States (Scroll & Button Interactions)
Static rendering alone is not enough. You **MUST** also confirm that the UI/UX does not break (no layout collapse, overlap, clipping, or overflow) after user interactions such as scrolling and pressing buttons.

For each meaningful interactive state, re-run the capture → compare cycle:
1. **Trigger the interaction** with your browser tools (e.g. `chrome-devtools-mcp` / `playwright-cli`): scroll the page/containers to top, middle, and bottom, and click buttons or controls that change the view (modals, dropdowns, accordions, tabs, drawers, sticky headers, etc.).
2. **Re-capture** the resulting screenshot and DOM bounding boxes for that post-interaction state.
3. **Re-compare** against the matching Figma state using `compare_design`:
    *   **States that have a Figma frame** (modal, dropdown, tab, drawer, etc.): use `layout_tree` to confirm elements keep their correct hierarchy and alignment, and `perceptual` or `strict` to verify the visuals still match.
    *   **Scroll states** (usually no Figma frame for the scrolled position): do not use the `layout_tree` `match_rate` as a pass condition. Run `layout_integrity` (Figma-free) at the scrolled position to confirm there is no horizontal overflow or parent overflow. Page coordinates of `fixed` / `sticky` elements change with the scroll offset, so against an unscrolled Figma frame a correct implementation reports a false mismatch (e.g. a fixed header at y=0 in Figma appears at y=`scrollY` after scrolling, giving `dy: -<scrollY>`).
    *   Use `layout_tree` on a scroll state only when a Figma frame for that exact scrolled state exists.
4. **Watch for breakage signals**: sudden large drops in `match_rate` (Figma-frame states only), nodes appearing far outside the parent's bounding box, or diff regions concentrated around the elements you just interacted with usually indicate a broken interaction state.

If a state that has a Figma frame fails the threshold, or a scroll state fails `layout_integrity`, fix the CSS/HTML (e.g. overflow handling, z-index, sticky/fixed positioning, responsive breakpoints) and re-run this step until those states pass. Do not edit CSS to chase a `layout_tree` mismatch that comes only from `fixed` / `sticky` elements in a scroll state.

### Step 5: Verify iPad / Tablet Layout Integrity (Web DOM only — no Figma)

A pixel-perfect match against Figma desktop/mobile frames does **NOT** prove that the layout survives tablet widths. You **MUST** additionally verify layout integrity at **both** iPad orientations:

Use **separate files** per orientation under the same `$RUN` directory (never overwrite one capture with the other — portrait and landscape checks may run in parallel):

1. **Portrait (default):** resize the browser to **768×1024 CSS px**, recapture **DOM bounding boxes only** (not Figma) into `$RUN/web-portrait.json` **including `parent`** (same WebNode shape as Step 2: `selector` / `x` / `y` / `w` / `h` / `parent`), then call `compare_design` with `mode: "layout_integrity"` and `web_layout_path: "/tmp/design-compare-<unique-suffix>/web-portrait.json"` (or inline `web_layout` from that capture). On large or badly broken pages, pass `max_details` (same as `layout_tree`) so `details` and `issues` stay bounded; `issue_count` remains the full count. Captures without `parent` skip `parent_overflow` entirely.
2. **Landscape:** resize to **1024×768 CSS px**, recapture DOM boxes **including `parent`** into `$RUN/web-landscape.json`, then call again with `viewport_preset: "ipad_landscape"` (or `viewport_width: 1024` and `viewport_height: 768`) and `web_layout_path: "/tmp/design-compare-<unique-suffix>/web-landscape.json"` (reuse the same `max_details` if set). Do **not** reuse portrait coordinates or the portrait file for the landscape check. Captures without `parent` skip `parent_overflow` entirely.
3. Treat `viewport_overflow_x` and `parent_overflow` as failures, except for intentional overlays (popovers, dropdowns, tooltips, negative margins) excluded with `ignore_nodes` / `ignore_region`. To verify that elements do not overlap, add `check_overlap: true` (CLI: `--check-overlap`; default false): each pair of checked nodes that are not ancestor/descendant (resolved via `parent`) and whose boxes intersect by more than 1px in both width and height is reported as `sibling_overlap` (the detail names the other selector and the intersection size). Capture `parent` so nesting is not misreported, and exclude intentional overlaps (dropdowns, badges) with `ignore_nodes`. Vertical overflow of the viewport is expected page scroll and is not a failure.
4. **Confirm parent checks ran:** each response includes `parent_checked_nodes` (how many nodes had a resolvable `parent` and ran containment). If it is `0`, `parent_overflow` was **not** applied — do **not** treat `status: success` as proof that parent overflow passed. Recapture with correct `parent` selectors (matching another node's `selector` in the same JSON). Non-empty `unresolved_parent_refs` (same labels as `layout_tree`, e.g. `Web: '#card-typo'`) means a `parent` value did not resolve; fix the typo or missing parent node before claiming success. `parent_overflow_skipped_zero_geom` ≥ 1 means `parent_overflow` was skipped for that many child nodes (listed in `skipped_parent_refs`) because their parent's `w`/`h` is 0 or less — parent overflow is only partially verified even when `parent_checked_nodes > 0`. Check whether those parents really have zero size (e.g. `display: contents` or hidden elements); if so, point `parent` at the nearest ancestor with a real box and recapture. A non-empty `duplicate_web_selectors` means the same `selector` appears more than once; children whose `parent` is such a selector are not checked for `parent_overflow` (counted in `parent_overflow_skipped_ambiguous_parent`), so capture distinct selectors (e.g. `:nth-child()`).
5. Fix overflow / parent overflow, then re-run **both** orientations (each with its own file) until each returns `status: success` with no `unresolved_parent_refs`, and `parent_checked_nodes > 0` when the DOM has parent/child structure to verify. `mismatch` or `skipped` leaves verification incomplete.

Intentional horizontal scroll regions (carousels, `overflow-x: auto` tables, marquees, and similar) still fire `viewport_overflow_x` on their children when a child's box extends past the viewport width, even if the scroll container itself fits inside the viewport. Do **not** treat that as a CSS bug to "fix" — exclude those children with `ignore_nodes` (e.g. `.carousel-*`) or `ignore_region`, and confirm the exclusion matched via `unmatched_ignores` / `unmatched_ignore_regions` (empty when every ignore took effect).

Likewise, elements that intentionally extend past their parent box (`position: absolute` / `fixed` popovers, dropdowns, tooltips, negative margins) fire `parent_overflow` because the check compares geometry only and ignores `position`. Do **not** treat that as a CSS bug to "fix" — exclude those elements with `ignore_nodes` (e.g. `.dropdown-*`) or `ignore_region`, and confirm `unmatched_ignores` / `unmatched_ignore_regions` are empty.

### Step 6: Analyze Results and Fix Code
- Check the output `status` and, for Figma-compare modes, `match_rate`.
- In `layout_tree`, `details` `Matched:` lines are capped by default (20; `max_matched_details`, explicit `0` = unlimited) with a `... and N more matched pairs omitted` line when exceeded — the full count is still in `matched_nodes` / `matched_pairs`, so do not treat the omitted line as missing matches.
- In `layout_tree` and `layout_integrity`, missing required keys (`id`/`name`/`selector`/`x`/`y`/`w`/`h`), null array elements, or empty identifiers are input errors (same WebNode path; leading UTF-8 BOM is accepted). If `zero_geometry_warning` is present despite valid keys, most nodes have `w` or `h` explicitly set to 0 — do not treat a 100% match / `status: success` as valid until the geometry is corrected.
- In `layout_integrity` mode, if `zero_geometry_warning` is present despite `status: success`, most nodes have `w` or `h` explicitly set to 0 and were excluded from checks (`checked_nodes` is smaller than the input) — do not treat success as verification complete until the geometry is corrected.
- In `layout_tree` mode, also check misuse-detection fields that do **not** change `status` / `match_rate`: if `unresolved_parent_refs` or `unmatched_ignores` is non-empty, the requested relative compare / exclusion did not take effect — fix the `parent` references and `ignore_nodes` spellings and re-run; do **not** treat verification as complete until they are empty. If `absolute_mode_pairs` > 0, those pairs (Figma node names listed in `absolute_mode_nodes`) were compared in raw px (`absolute_tolerance_px` applies as px, not ratio; when omitted, the effective `threshold` value is used as px, so 0.15px by default), so set `absolute_tolerance_px` (e.g. a few px) to tune it — a below-threshold `pass_rate` is not necessarily an implementation bug. A non-empty `duplicate_web_selectors` / `duplicate_selectors` means the same `selector` appears more than once, so every node after the first resolves `parent` against the first one's box — a geometric diff on repeated cards/rows may be that ambiguity, not a CSS bug (capture distinct selectors such as `:nth-child()`). A non-empty `duplicate_ids` in `layout_tree` likewise means a Figma `id` repeats and later nodes resolve `parent` against the first one. In `layout_tree`, non-empty `extra_web_count` / `extra_web_nodes` means Web elements with no matching Figma node remain even when `status: success` / `match_rate` is 100% — confirm whether each is an intended addition, and re-run with `count_extra_web: true` when you want them counted in the match rate (`count_extra_web` defaults to false, so extra elements are always reported in `extra_web_count` / `extra_web_nodes` but not in the denominator).
- When using `ignore_nodes` / `ignore_region`, check exclusion misuse-detection fields that do **not** change `status` / `match_rate`: non-empty `unmatched_ignores`, `unmatched_ignore_regions`, or `out_of_bounds_regions` means the exclusion did not take effect — fix the selector or coordinates and re-run before treating verification as complete. Non-empty `partially_out_of_bounds_regions` means an `ignore_region` extends past the image edge and was clipped (masking less than intended) — check the coordinates against the image size. For `ignore_region`, `layout_tree` / `layout_integrity` allow negative x/y (to exclude `viewport_overflow_x` left of the origin), while `perceptual` / `strict` require x,y >= 0; in both cases w,h must be > 0. If `ignored_count` (and in `layout_tree` / `layout_integrity`, the listed `ignored_nodes`) is larger than expected, you may be excluding too much — tighten the exclusion scope. In particular, an `ignore_nodes` entry ending with `*` also matches with its leading `.` / `#` removed (`.ad-*` also excludes `#ad-top`), and `unmatched_ignores` stays empty in that case. See README §3 (`ignored_count` / `ignored_nodes` / `unmatched_ignores` / `unmatched_ignore_regions` / `out_of_bounds_regions` / `partially_out_of_bounds_regions`).
- If the response includes a non-empty `warnings` array (perceptual / strict only; omitted when empty), do **not** treat `status: success` as verification complete while it contains an actionable warning. Act on the warning content: recapture blank/uniform screenshots (all-white or all-black), fix viewport or aspect-ratio mismatches, or explicitly set `max_diff_pixels` when a `strict` call that specified only `min_match` returned `mismatch` because the default of 0 dominated the pass/fail decision (this warning is not emitted on success). The one exception is the `ignore_region is applied to each image's own pixel coordinates; image sizes differ ...` warning: it is informational only (it does not change `status` / `match_rate`) and cannot be cleared while `ignore_region` is used with differently sized images, so it does not block completion — do not loop on recapturing for it (check that the region still masks the intended area in each image). See README §1 (`warnings`) for the full list.
- If discrepancies exist, analyze in this order, then correct the HTML/CSS and re-run until the comparison passes:
  1. Inspect `details` (and mode-specific text fields such as `issues` in `layout_integrity`). `layout_tree` / `layout_integrity` have no diff image — rely on those text fields.
  2. Prefer machine-readable location fields before looking at images. `perceptual` returns `diff_cells` (16×16 grid `{grid_x, grid_y}`; `max_diff_cells` caps the count, with `diff_cells_omitted` reporting how many were dropped) and `diff_region` (image A bounding box as `"x,y,w,h"`). `strict` returns `diff_regions` (red-pixel connected-component boxes, at most 10) together with `diff_region_count` (total clusters before the cap — when `len(diff_regions) < diff_region_count`, more clusters existed than returned; this truncation is not reported via `warnings`). These location fields are still returned when `generate_diff=false`; only `diff_image` is emptied. An empty `diff_image` is explained by the echoed `generate_diff` / `diff_on_mismatch` booleans and a trailing `details` line (`diff image not generated (generate_diff=false)` or `diff image omitted (diff_on_mismatch=true, status=success)`), so do not read it as "no differences". On iterative verify loops where location fields suffice, prefer `generate_diff=false` to avoid large base64 payloads. When you still want the diff image on `mismatch` but not on `success`, set `diff_on_mismatch: true` (CLI: `--diff-on-mismatch`) instead — `success` then returns an empty `diff_image`, while `mismatch` returns it as usual; reserve `generate_diff=false` for calls that need no diff image even on mismatch (the location fields above — `perceptual` `diff_cells` / `diff_region`, `strict` `diff_regions` — are still returned with `generate_diff=false`).
  3. The JSON `diff_image` field is a base64 PNG data URI string — agents cannot view it as an image. When you need to see the visualization, call `perceptual` / `strict` with `diff_image_content: true` so the MCP response includes an `image/png` content block after the JSON text (default is `false`). `diff_image_content` only attaches an image when `diff_image` is non-empty, so keep `generate_diff` at its default `true` (or omit it) for that call. For how the visualization is colored, see README §1.

## Guardrails & Best Practices

1. **Mandatory Execution**: You are strictly prohibited from submitting a final response or claiming success until you have successfully executed `compare_design` and confirmed the match rate meets the required threshold. For `perceptual` / `strict`, verification is also incomplete while `warnings` contains an actionable warning (uniform image, aspect-ratio difference, or the `strict` default `max_diff_pixels`; the informational `ignore_region ... image sizes differ` warning does not count) — resolve those warnings (recapture, fix aspect/viewport, or — when `strict` returned `mismatch` with only `min_match` set and the default `max_diff_pixels` of 0 dominated — set `max_diff_pixels` explicitly) before claiming success.
2. **Match Threshold & Exclusions**: The passing criteria depend on the mode:
    *   `layout_tree` (judged by `pass_rate`) and `perceptual` (judged by `min_match`): the default passing threshold is **98.0%**. If the match rate is below 98.0%, you must analyze the diff details, fix the implementation, and run the comparison again until it passes.
    *   `strict` is **not** judged by match rate by default. Its default criterion is `max_diff_pixels` = **0** (zero differing pixels is required, so even a 99.9% match rate results in `mismatch` with a single differing pixel). To judge strict results by match rate, specify `min_match` together with an appropriate `max_diff_pixels` (the default of 0 allows no differing pixels at all, so a high match rate alone still yields `mismatch`).
    *   `layout_integrity` has no `match_rate`. It passes only when `status` is `success`; `issue_count` is the number of detected breakages, and 0 with `status` `mismatch`/`skipped` means nothing was checked (see `unchecked_reason`), which is a failure. Also confirm `parent_checked_nodes > 0` when parent/child structure should be verified — `0` means `parent_overflow` never ran. `parent_overflow_skipped_zero_geom` ≥ 1 means the children in `skipped_parent_refs` were not checked because their parent has `w`/`h` ≤ 0 (e.g. `display: contents` or hidden parents); confirm those parent boxes before reporting the tablet layout as unbroken. Non-empty `zero_geometry_warning` means most nodes were zero-geometry and excluded — do not treat that success as complete.
    *   `layout_integrity` does not report overflow within 1 CSS px (`layoutSlopPx`, sub-pixel rounding), so `status: success` can still hide a ≤1px overflow such as `width: calc(100% + 1px)`; the `details[0]` summary states this tolerance.
    *   Exclusions: the `ignore_nodes` parameter is effective in `layout_tree` and `layout_integrity` (e.g. dynamic placeholders or elements requested by the user). For `perceptual` / `strict` comparisons, use `ignore_region` instead. Non-empty `unmatched_ignores`, `unmatched_ignore_regions`, or `out_of_bounds_regions` means the exclusion did not take effect (typos / bad coordinates) — fix selectors or regions and re-run even when `status` looks fine. Non-empty `partially_out_of_bounds_regions` means a region was clipped at the image edge; verify its coordinates. If `ignored_count` (and `ignored_nodes` in `layout_tree` / `layout_integrity`) is larger than expected, review whether you excluded too much (see README §3). Non-empty `unresolved_parent_refs` means verification is incomplete; `parent_checked_nodes=0` means parent overflow was not applied; `absolute_mode_pairs` > 0 means `absolute_tolerance_px` is px for those pairs (`absolute_mode_nodes` names the Figma nodes; add a missing `parent` or fix a zero-size parent if they should be relative). In `layout_tree`, non-empty `extra_web_count` / `extra_web_nodes` means Web elements with no matching Figma node remain despite `status: success` — verify they are intended additions (or remove them), and re-run with `count_extra_web: true` to include them in the match rate.
3. **Viewport Matching**: For Figma compare (`layout_tree` / `perceptual` / `strict`), the browser viewport must match the Figma mockup frame size. Image inputs for `perceptual` / `strict` are limited to **8192px** on each side and **50,000,000 total pixels**; a square capture above ~7,070px per side exceeds the pixel cap, so downscale oversized captures (e.g. high-DPR Retina or full-page screenshots) to fit both limits before comparison. Additionally you **MUST** run `layout_integrity` at iPad portrait **and** landscape unless the user specifies other tablet sizes.
4. **Interaction Integrity**: Verification is not complete until you confirm the UI/UX stays intact **after** interactions. You **MUST** exercise scrolling (top/middle/bottom) and press interactive controls (buttons, tabs, modals, dropdowns, accordions, drawers), then re-run `compare_design` on the resulting states to prove nothing overlaps, clips, overflows, or collapses.
5. **Tablet Layout Integrity**: Verification is not complete until `layout_integrity` succeeds at both iPad portrait (768×1024) and landscape (1024×768), each with DOM captured at that viewport.
6. **Large Layout JSON via Files**: Prefer `figma_layout_path` / `web_layout_path` (files under `$RUN`) over inline `figma_layout` / `web_layout` when the node list is large. Do not pass both the inline parameter and its `*_path` counterpart for the same side. The layout JSON must be at most 32 MiB (33554432 bytes), inline or via file; larger input is rejected.
