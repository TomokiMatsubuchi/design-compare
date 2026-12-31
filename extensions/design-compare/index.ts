// Pi extension that exposes this repository's `compare_design` MCP tool as a
// native Pi tool, so Pi can call it without separate MCP configuration.
//
// The Go binary stays the single source of truth for comparison behavior. The
// extension only owns the Pi tool schema and stdio JSON-RPC transport.
//
// Parameter `description` strings below must stay aligned with Go's
// compare_design tool in main.go (newCompareDesignTool / mcp.Description).
// Pi models only see this schema — keep self-repair hints (ignore_nodes '*',
// base64 data URIs, ignore_region feedback fields, viewport > 0) in sync.

import { realpathSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { Type } from "typebox";
import { buildFailureResult, callCompareDesign, formatBuildFailure, toToolResult } from "./mcp-client.ts";

// Pi may load an installed package through a symlink. Resolve the physical path
// before locating the repository root and its Go binary.
const extensionPath = realpathSync(fileURLToPath(import.meta.url));
const repoDir = resolve(dirname(extensionPath), "..", "..");
const binaryPath = join(repoDir, "design-compare");

const BUILD_TIMEOUT_MS = 180_000;
const CALL_TIMEOUT_MS = 120_000;

export default async function designCompareExtension(pi: ExtensionAPI) {
  // Always invoke `go build`: Go's build cache keeps this cheap, while this
  // guarantees that an ignored but stale or platform-incompatible binary is
  // never used after the plugin source changes.
  // A failed build must not skip registerTool: if compare_design is never
  // registered, the model cannot tell a missing Go toolchain from a missing
  // tool. Register it anyway and report the build failure from execute.
  let buildFailureDetail: string | undefined;
  try {
    const build = await pi.exec("go", ["build", "-o", "design-compare", "."], {
      cwd: repoDir,
      timeout: BUILD_TIMEOUT_MS,
    });
    if (build.code !== 0 || build.killed) {
      const reason = build.killed
        ? `go build timed out after ${BUILD_TIMEOUT_MS}ms (killed)`
        : `go build failed (exit ${build.code})`;
      const stderr = build.stderr.trim();
      buildFailureDetail = formatBuildFailure(reason, stderr);
      console.warn(`[design-compare] could not build ${binaryPath} (${reason})\n${stderr}`);
    }
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    buildFailureDetail = `go build failed: ${message}`;
    console.warn(`[design-compare] could not build ${binaryPath} (${message})`);
  }

  pi.registerTool({
    name: "compare_design",
    label: "Design Compare",
    description: [
      "Compare a Figma design against a web implementation using four deterministic modes:",
      "'layout_tree' (Figma vs DOM bounding-box hierarchy),",
      "'perceptual' (aHash macro-layout image match),",
      "'strict' (pixelmatch visual regression), or",
      "'layout_integrity' (Web DOM overflow at a CSS viewport without Figma; default iPad portrait 768x1024).",
      "Results include both formatted match_rate and numeric match_rate_value except in layout_integrity.",
    ].join(" "),
    promptSnippet: "Verify Figma-to-web fidelity by layout tree, perceptual, strict pixel, or iPad layout-integrity comparison",
    parameters: Type.Object({
      mode: Type.Union(
        [
          Type.Literal("layout_tree"),
          Type.Literal("perceptual"),
          Type.Literal("strict"),
          Type.Literal("layout_integrity"),
        ],
        {
          description:
            "Comparison mode: 'layout_tree' (DOM/Figma hierarchy comparison), 'perceptual' (aHash image template check; works when image sizes differ), 'strict' (pixelmatch VRT; both images must have identical pixel dimensions), or 'layout_integrity' (detect horizontal viewport overflow and parent overflow from Web bounding boxes only; default iPad portrait 768x1024 CSS px)",
        },
      ),
      image_path_a: Type.Optional(
        Type.String({
          description:
            "Trusted local path to reference image A for perceptual/strict; mutually exclusive with image_a_base64. Supported formats: PNG / JPEG / GIF / WebP (still images; animated WebP is not supported). Each side must be at most 8192px; larger images are rejected without resizing",
        }),
      ),
      image_path_b: Type.Optional(
        Type.String({
          description:
            "Trusted local path to target image B for perceptual/strict; mutually exclusive with image_b_base64. Supported formats: PNG / JPEG / GIF / WebP (still images; animated WebP is not supported). Each side must be at most 8192px; larger images are rejected without resizing",
        }),
      ),
      image_a_base64: Type.Optional(
        Type.String({
          description:
            "Base64-encoded reference image A for perceptual/strict; mutually exclusive with image_path_a. Supported formats: PNG / JPEG / GIF / WebP (still images; animated WebP is not supported). Also accepts a data URI ('data:<mime>;base64,...') as returned by screenshot tools or this tool's diff_image; the prefix is stripped before decoding. ASCII whitespace in the base64 payload is ignored; standard base64 alphabet only; padding ('=') may be omitted. Each side must be at most 8192px; larger images are rejected without resizing",
        }),
      ),
      image_b_base64: Type.Optional(
        Type.String({
          description:
            "Base64-encoded target image B for perceptual/strict; mutually exclusive with image_path_b. Supported formats: PNG / JPEG / GIF / WebP (still images; animated WebP is not supported). Also accepts a data URI ('data:<mime>;base64,...') as returned by screenshot tools or this tool's diff_image; the prefix is stripped before decoding. ASCII whitespace in the base64 payload is ignored; standard base64 alphabet only; padding ('=') may be omitted. Each side must be at most 8192px; larger images are rejected without resizing",
        }),
      ),
      figma_layout: Type.Optional(
        Type.Union(
          [Type.String(), Type.Array(Type.Record(Type.String(), Type.Any()))],
          {
            description:
              "Inline JSON Figma node list for layout_tree; mutually exclusive with figma_layout_path. A native JSON array is also accepted and marshaled to the same string form. A single JSON object is not accepted; wrap the nodes in [...]. The layout JSON must be at most 32 MiB (33554432 bytes); larger input is rejected",
          },
        ),
      ),
      web_layout: Type.Optional(
        Type.Union(
          [Type.String(), Type.Array(Type.Record(Type.String(), Type.Any()))],
          {
            description:
              "Inline JSON Web DOM node list for layout_tree and layout_integrity; mutually exclusive with web_layout_path. A native JSON array is also accepted and marshaled to the same string form. A single JSON object is not accepted; wrap the nodes in [...]. The layout JSON must be at most 32 MiB (33554432 bytes); larger input is rejected",
          },
        ),
      ),
      figma_layout_path: Type.Optional(
        Type.String({
          description:
            "Trusted local path to Figma layout JSON for layout_tree; mutually exclusive with figma_layout. The layout JSON must be at most 32 MiB (33554432 bytes); larger input is rejected",
        }),
      ),
      web_layout_path: Type.Optional(
        Type.String({
          description:
            "Trusted local path to Web layout JSON for layout_tree and layout_integrity; mutually exclusive with web_layout. The layout JSON must be at most 32 MiB (33554432 bytes); larger input is rejected",
        }),
      ),
      viewport_preset: Type.Optional(
        Type.Union([Type.Literal("ipad_portrait"), Type.Literal("ipad_landscape")], {
          description: "Named CSS viewport for layout_integrity; default is iPad portrait 768x1024",
        }),
      ),
      viewport_width: Type.Optional(
        Type.Number({
          description:
            "CSS pixel viewport width for layout_integrity only (default 768, iPad portrait); passing it in another mode is rejected. Must be greater than 0. Combined with viewport_preset, an explicit value overrides the preset width",
        }),
      ),
      viewport_height: Type.Optional(
        Type.Number({
          description:
            "CSS pixel viewport height for layout_integrity only (default 1024, iPad portrait); passing it in another mode is rejected. Must be greater than 0. Combined with viewport_preset, an explicit value overrides the preset height",
        }),
      ),
      ignore_nodes: Type.Optional(
        Type.Union([Type.String(), Type.Array(Type.String())], {
          description:
            "Comma-separated list of Figma Node IDs, Figma Node Names, or Web Selectors to ignore (for 'layout_tree' and 'layout_integrity' modes). A JSON array of strings (e.g. [\"#ad-banner\",\".cookie\"]) is also accepted and joined the same way; non-string, non-array values are rejected. In 'layout_integrity' only Web selectors apply. An entry ending with '*' matches by prefix (e.g. '.ad-*' matches '.ad-banner', 'Icon/*' matches 'Icon/Home'), so naming-convention groups can be excluded without enumerating every element; a prefix entry that matches no node is reported in 'unmatched_ignores'. Exact entries starting with '.' or '#' distinguish selector kinds ('#card' matches only '#card', not 'card' or '.card'); entries without a marker (e.g. 'card' or a Figma node name) also match nodes named '.card' or '#card'. Entries ending with '*' are also matched with the leading '.' or '#' removed, so '.ad-*' also matches '#ad-top' and 'ad-top' ('.*' and '#*' keep the marker); check 'ignored_nodes' / 'ignored_count' for over-exclusion, which 'unmatched_ignores' does not report.",
        }),
      ),
      ignore_region: Type.Optional(
        Type.Union([Type.String(), Type.Array(Type.String())], {
          description:
            "Semicolon-separated rectangular regions to ignore, each region formatted as 'x,y,w,h' in pixels (e.g. '10,20,100,50;200,300,80,60'). A JSON array of region strings (e.g. [\"10,20,100,50\",\"200,300,80,60\"]) is also accepted; non-string, non-array values are rejected. In 'perceptual' and 'strict' modes, x,y must be >= 0 and w,h > 0; both images are masked with white in these regions before comparison; the number of parsed regions is always reported as 'ignored_regions' (empty segments are skipped). Regions that do not intersect the image at all mask nothing and are reported in the 'out_of_bounds_regions' response field so coordinate mistakes are noticeable. Regions that intersect the image but extend beyond it are clipped (masking less than intended) and reported in 'partially_out_of_bounds_regions'. When the two images differ in size in 'perceptual' mode, the same x,y,w,h is applied in absolute pixels of each image (a note is added to 'details', and 'warnings' notes that the same region may mask different areas). In 'layout_tree' and 'layout_integrity' modes, negative x/y are allowed (viewport overflow left of origin, Figma canvas offset) while w,h must still be > 0; nodes whose bounding-box center lies inside a region are excluded (from both sides in layout_tree; Web nodes in layout_integrity) and counted in 'ignored_count'; regions that contain no node center exclude nothing and are reported in 'unmatched_ignore_regions'. In layout_tree the same region coordinates are applied to both Figma and Web (align coordinates when the Figma canvas is offset). Useful to exclude dynamic content (dates, ads, banners) that always differs.",
        }),
      ),
      count_extra_web: Type.Optional(
        Type.Boolean({
          description: "Whether unmatched extra Web nodes lower the layout_tree match rate; default false",
        }),
      ),
      check_overlap: Type.Optional(
        Type.Boolean({
          description:
            "For 'layout_integrity' mode only: report 'sibling_overlap' issues for each pair of checked Web nodes that are not ancestor/descendant (resolved via 'parent') and whose boxes intersect by more than 1px in both width and height; default false",
        }),
      ),
      max_details: Type.Optional(
        Type.Integer({
          description:
            "For 'layout_tree' and 'layout_integrity' modes: maximum number of detail lines to return (default 0 = unlimited). When greater than 0, the leading lines (summary first) are kept up to this count and a final omit line is appended ('... and N more details omitted'). In 'layout_tree', mismatched_pairs / mismatched_nodes / extra_web_nodes are also truncated to the same cap with mismatched_pairs_omitted / extra_web_nodes_omitted reporting how many were dropped (ignored_nodes is not truncated so it stays aligned with ignored_count). Useful to keep large layout comparisons from flooding the MCP client context. In 'layout_integrity', 'details' and 'issues' are truncated to the same cap with issues_omitted reporting how many issues were dropped; 'issue_count' stays the full count so pass/fail and total size remain visible.",
        }),
      ),
      max_diff_cells: Type.Optional(
        Type.Integer({
          description:
            "For 'perceptual' mode only: maximum number of diff_cells entries to return (default 0 = unlimited). When greater than 0, the leading cells (row-major order) are kept up to this count and diff_cells_omitted reports how many were dropped. diff_blocks, total_blocks and diff_region are not affected and still describe all differing cells.",
        }),
      ),
      max_matched_details: Type.Optional(
        Type.Integer({
          description:
            "For 'layout_tree' mode only: maximum number of 'Matched:' lines in 'details' (default 20 when omitted). When the matched-pair count exceeds the cap, the leading lines are kept and a final '... and N more matched pairs omitted' line is appended; 'matched_nodes' and 'matched_pairs' always report the full count. Explicit 0 = unlimited. Passing it in another mode is rejected as an unsupported parameter.",
        }),
      ),
      threshold: Type.Optional(
        Type.Number({
          description:
            "Sensitivity threshold. For 'strict' mode, color diff tolerance (0.0 to 1.0, default 0.1). For 'layout_tree', BoundingBox tolerance (0.0 to 1.0, default 0.15). For backward compatibility, 'perceptual' mode also accepts this as a minimum match percentage (1.0 to 100.0, default 98.0) when 'min_match' is omitted; specifying both in perceptual mode is an error. Prefer 'min_match' to avoid confusion with the 0.0–1.0 tolerance scale.",
        }),
      ),
      min_match: Type.Optional(
        Type.Number({
          description:
            "Minimum match percentage (0.0 to 100.0) required to pass. For 'perceptual' mode: default 98.0; use this instead of 'threshold' (mutually exclusive with 'threshold' in perceptual mode), since 'threshold' uses a 0.0–1.0 scale in other modes. For 'strict' mode: optional with no default; when omitted, strict mode judges only by 'max_diff_pixels', and when specified the match rate must be at least this value (combinable with 'max_diff_pixels'; exceeding either causes mismatch)."
        }),
      ),
      pass_rate: Type.Optional(
        Type.Number({
          description: "Minimum layout_tree match percentage from 0.0 to 100.0; default 98.0",
        }),
      ),
      absolute_tolerance_px: Type.Optional(
        Type.Number({
          description:
            "For 'layout_tree' only: tolerance in pixels (>= 0) applied to pairs compared in absolute pixel space (no usable parent, or a parent with zero width/height), where 'threshold' would otherwise apply as raw px. Pairs compared as parent ratios still use 'threshold' (0.0 to 1.0). When omitted, the effective 'threshold' value is used as px, so with the default threshold (0.15) absolute pairs keep the previous 0.15px behavior. Passing it in another mode is rejected. The effective value is echoed as 'absolute_tolerance_px' in the response.",
        }),
      ),
      max_diff_pixels: Type.Optional(
        Type.Integer({
          description:
            "Maximum differing pixels allowed in strict mode; default 0 (any differing pixel causes mismatch). Combined with 'min_match', both limits apply: exceeding either limit causes mismatch, so set this explicitly when 'min_match' alone should pass despite some differing pixels",
        }),
      ),
      include_aa: Type.Optional(
        Type.Boolean({
          description: "Whether strict mode counts anti-aliased boundary pixels as diffs; default false",
        }),
      ),
      generate_diff: Type.Optional(
        Type.Boolean({
          description:
            "Whether to generate a diff image (default true). When false, no diff image is produced and 'diff_image' is empty for 'perceptual' and 'strict' modes. In 'strict' mode, 'diff_regions' is still returned from an in-memory diff mask without PNG/base64 encoding. Useful to avoid large base64 payloads in responses while keeping machine-readable mismatch locations.",
        }),
      ),
      diff_on_mismatch: Type.Optional(
        Type.Boolean({
          description: "Whether perceptual/strict omit diff_image on success; default false",
        }),
      ),
      diff_image_content: Type.Optional(
        Type.Boolean({
          description: "Whether perceptual/strict also return the diff as an MCP image content block; default false",
        }),
      ),
    }),
    executionMode: "parallel",
    async execute(_toolCallId, params, signal, _onUpdate, ctx) {
      if (buildFailureDetail !== undefined) {
        return buildFailureResult(buildFailureDetail);
      }
      // Drop unset optionals so the Go server applies its own defaults.
      const args = Object.fromEntries(Object.entries(params).filter(([, value]) => value !== undefined));
      try {
        const result = await callCompareDesign({
          binaryPath,
          args,
          cwd: ctx.cwd,
          signal,
          timeoutMs: CALL_TIMEOUT_MS,
        });
        return toToolResult(result);
      } catch (error) {
        const message = error instanceof Error ? error.message : String(error);
        return {
          content: [{ type: "text", text: `Error: ${message}` }],
          details: { error: "execution_failed" },
        };
      }
    },
  });
}
