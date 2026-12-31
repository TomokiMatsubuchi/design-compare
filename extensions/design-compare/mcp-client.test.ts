// Run with: go build -o design-compare . && node --test extensions/design-compare/mcp-client.test.ts
// (realBinary cases need the design-compare binary in the repo root; npm test runs the same.)
//
// Covers the failure paths a real comparison finishes too quickly to exercise:
// timeout, abort mid-flight, abort before start, and a server that exits
// without replying. Each case also asserts the child process is reaped.
//
// Stubs sleep only a few seconds on purpose: if the kill logic regresses, these
// tests must still terminate rather than wedge the runner.

import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { after, before, test } from "node:test";
import { fileURLToPath } from "node:url";
import { crc32, deflateSync } from "node:zlib";
import { buildFailureResult, callCompareDesign, formatBuildFailure, toToolResult } from "./mcp-client.ts";

const repoDir = resolve(dirname(fileURLToPath(import.meta.url)), "..", "..");
const realBinary = join(repoDir, "design-compare");

let workDir: string;
let hangingServer: string;
let silentExitServer: string;
let initErrorServer: string;

/** Count live processes spawned from a given stub path. */
function liveStubs(path: string): number {
  try {
    return execFileSync("pgrep", ["-f", path], { encoding: "utf-8" }).trim().split("\n").filter(Boolean).length;
  } catch {
    return 0; // pgrep exits 1 when nothing matches.
  }
}

function writeStub(name: string, body: string): string {
  const path = join(workDir, name);
  writeFileSync(path, `#!/bin/sh\n${body}\n`);
  chmodSync(path, 0o755);
  return path;
}

function pngChunk(type: string, data: Buffer): Buffer {
  const body = Buffer.concat([Buffer.from(type, "ascii"), data]);
  const length = Buffer.alloc(4);
  length.writeUInt32BE(data.length);
  const checksum = Buffer.alloc(4);
  checksum.writeUInt32BE(crc32(body));
  return Buffer.concat([length, body, checksum]);
}

/** Write a truecolor PNG whose pixels come from `pixel(x, y)`. */
function writePng(name: string, w: number, h: number, pixel: (x: number, y: number) => number[]): string {
  const header = Buffer.alloc(13);
  header.writeUInt32BE(w, 0);
  header.writeUInt32BE(h, 4);
  header[8] = 8; // bit depth
  header[9] = 2; // color type: truecolor

  const rows: Buffer[] = [];
  for (let y = 0; y < h; y++) {
    const row = [Buffer.from([0])]; // filter type: none
    for (let x = 0; x < w; x++) row.push(Buffer.from(pixel(x, y)));
    rows.push(Buffer.concat(row));
  }

  const path = join(workDir, name);
  writeFileSync(
    path,
    Buffer.concat([
      Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
      pngChunk("IHDR", header),
      pngChunk("IDAT", deflateSync(Buffer.concat(rows))),
      pngChunk("IEND", Buffer.alloc(0)),
    ]),
  );
  return path;
}

function parseResult(result: { content?: { text?: string }[] }): Record<string, unknown> {
  return JSON.parse((result.content ?? []).map((c) => c.text ?? "").join(""));
}

async function compare(args: Record<string, unknown>) {
  return parseResult(await callCompareDesign({ binaryPath: realBinary, args, cwd: workDir, timeoutMs: 30_000 }));
}

// Solid red vs solid red (identical), solid blue (different color, same macro
// layout), and a top/bottom split (different macro layout).
let redA: string;
let redB: string;
let blue: string;
let split: string;

before(() => {
  workDir = mkdtempSync(join(tmpdir(), "dc-mcp-client-"));
  // Reads the request then never answers, emulating a wedged server.
  hangingServer = writeStub("hanging-server", "cat > /dev/null\nsleep 5");
  // Closes stdout immediately without producing a JSON-RPC reply.
  silentExitServer = writeStub("silent-exit-server", "echo 'boom' >&2\nexit 3");
  // Returns an initialize (id=1) JSON-RPC error then hangs; the client must
  // reject on that frame instead of waiting for the tools/call timeout.
  initErrorServer = writeStub(
    "init-error-server",
    `printf '%s\\n' '{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"bad init"}}'\ncat > /dev/null\nsleep 5`,
  );

  redA = writePng("red-a.png", 64, 64, () => [255, 0, 0]);
  redB = writePng("red-b.png", 64, 64, () => [255, 0, 0]);
  blue = writePng("blue.png", 64, 64, () => [0, 0, 255]);
  split = writePng("split.png", 64, 64, (_x, y) => (y < 32 ? [0, 0, 0] : [255, 255, 255]));
});

after(() => {
  rmSync(workDir, { recursive: true, force: true });
});

// The image-parameter descriptions exist on two schemas: the Go tool schema
// (pinned by TestImageParamDescriptionsStateFormatsAndSizeLimit in main_test.go)
// and the Pi extension schema in ./index.ts. This test pins the extension copy.
//
// The source text is asserted instead of the imported schema because index.ts
// imports typebox / the pi-coding-agent package, which are peer dependencies of
// this repo with no node_modules installed here; importing ./index.ts would fail
// before any assertion ran.
const supportedFormats =
  "Supported formats: PNG / JPEG / GIF / WebP (still images; animated WebP is not supported)";
const sizeLimit = "Each side must be at most 8192px; larger images are rejected without resizing";
const dataUri = "data URI";

/** Count non-overlapping occurrences of `needle` in `haystack`. */
function countOccurrences(haystack: string, needle: string): number {
  let count = 0;
  for (let i = haystack.indexOf(needle); i >= 0; i = haystack.indexOf(needle, i + needle.length)) {
    count++;
  }
  return count;
}

test("index.ts image parameters state the supported formats and the per-side 8192px limit", () => {
  const source = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "index.ts"), "utf-8");

  const params: { name: string; wantsDataUri: boolean }[] = [
    { name: "image_path_a", wantsDataUri: false },
    { name: "image_path_b", wantsDataUri: false },
    { name: "image_a_base64", wantsDataUri: true },
    { name: "image_b_base64", wantsDataUri: true },
  ];

  // 1200 characters comfortably covers one parameter's declaration and its
  // description, but it also spills into the following parameters, so a plain
  // slice.includes() could be satisfied by a neighbour's sentence. The
  // exact-count assertions below (one copy per parameter) are what make
  // borrowing impossible.
  for (const { name, wantsDataUri } of params) {
    const marker = `${name}: Type.Optional(`;
    const start = source.indexOf(marker);
    assert.ok(start >= 0, `${name} must be declared as ${name}: Type.Optional(`);
    const slice = source.slice(start, start + 1200);
    const wants = wantsDataUri ? [supportedFormats, sizeLimit, dataUri] : [supportedFormats, sizeLimit];
    for (const want of wants) {
      assert.ok(slice.includes(want), `${name} must state ${JSON.stringify(want)}`);
    }
  }

  assert.equal(countOccurrences(source, supportedFormats), 4, "each image parameter needs its own formats sentence");
  assert.equal(countOccurrences(source, sizeLimit), 4, "each image parameter needs its own size-limit sentence");
});

test("index.ts layout parameters state the 32 MiB layout JSON limit", () => {
  const source = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "index.ts"), "utf-8");
  const ordered = ["figma_layout", "web_layout", "figma_layout_path", "web_layout_path", "viewport_preset"];
  const limitSentence = "The layout JSON must be at most 32 MiB (33554432 bytes); larger input is rejected";
  const sliceFor = (name: string): string => {
    const marker = `${name}: Type.Optional(`;
    const start = source.indexOf(marker);
    assert.ok(start >= 0, `${name} must be declared as ${name}: Type.Optional(`);
    const next = ordered[ordered.indexOf(name) + 1];
    const end = next === undefined ? source.length : source.indexOf(`${next}: Type.Optional(`, start);
    assert.ok(end > start, `${name} must be followed by ${next}`);
    return source.slice(start, end);
  };

  for (const name of ordered.slice(0, 4)) {
    const slice = sliceFor(name);
    assert.ok(slice.includes(limitSentence), `${name} must state ${JSON.stringify(limitSentence)}`);
  }
});

// The native-array forwarding tests below bypass the Pi schema (they call
// callCompareDesign directly), so pin the schema declarations themselves:
// figma_layout/web_layout and ignore_nodes/ignore_region must each accept a
// native array as well as a string, matching what Go accepts and what their
// descriptions advertise. Source-text assertion, same approach as above,
// because importing ./index.ts needs the peer dependencies.
test("index.ts layout/ignore parameters accept a native array in addition to a string", () => {
  const source = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "index.ts"), "utf-8");
  const ordered = ["figma_layout", "web_layout", "figma_layout_path", "ignore_nodes", "ignore_region", "count_extra_web"];
  const sliceFor = (name: string): string => {
    const marker = `${name}: Type.Optional(`;
    const start = source.indexOf(marker);
    assert.ok(start >= 0, `${name} must be declared as ${name}: Type.Optional(`);
    const next = ordered[ordered.indexOf(name) + 1];
    const end = next === undefined ? source.length : source.indexOf(`${next}: Type.Optional(`, start);
    assert.ok(end > start, `${name} must be followed by ${next}`);
    return source.slice(start, end);
  };

  const wants: Record<string, string[]> = {
    figma_layout: ["Type.Union(", "Type.String()", "Type.Array(Type.Record(Type.String(), Type.Any()))"],
    web_layout: ["Type.Union(", "Type.String()", "Type.Array(Type.Record(Type.String(), Type.Any()))"],
    ignore_nodes: ["Type.Union([Type.String(), Type.Array(Type.String())]"],
    ignore_region: ["Type.Union([Type.String(), Type.Array(Type.String())]"],
  };
  for (const [name, phrases] of Object.entries(wants)) {
    const slice = sliceFor(name);
    for (const phrase of phrases) {
      assert.ok(slice.includes(phrase), `${name} must state ${JSON.stringify(phrase)}`);
    }
  }
  assert.equal(countOccurrences(source, "Type.Array(Type.Record(Type.String(), Type.Any()))"), 2, "each layout parameter needs its own array form");
  assert.equal(countOccurrences(source, "Type.Array(Type.String())"), 2, "each ignore parameter needs its own string-array form");
});

test("index.ts integer parameters are declared as Type.Integer", () => {
  const source = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "index.ts"), "utf-8");
  for (const name of ["max_details", "max_diff_pixels", "max_diff_cells"]) {
    const marker = `${name}: Type.Optional(`;
    const start = source.indexOf(marker);
    assert.ok(start >= 0, `${name} must be declared as ${name}: Type.Optional(`);
    const slice = source.slice(start, start + 200);
    assert.ok(slice.includes("Type.Integer("), `${name} must use Type.Integer`);
    assert.ok(!slice.includes("Type.Number("), `${name} must not use Type.Number`);
  }
});

test("index.ts min_match/threshold/max_diff_pixels state the strict default-0 trap and perceptual mutual exclusion", () => {
  const source = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "index.ts"), "utf-8");

  // Slice each parameter only up to the next parameter declaration so a
  // neighbouring description cannot satisfy another parameter's assertion.
  const ordered = ["threshold", "min_match", "pass_rate", "absolute_tolerance_px", "max_diff_pixels", "include_aa", "generate_diff", "diff_on_mismatch"];
  const sliceFor = (name: string): string => {
    const marker = `${name}: Type.Optional(`;
    const start = source.indexOf(marker);
    assert.ok(start >= 0, `${name} must be declared as ${name}: Type.Optional(`);
    const next = ordered[ordered.indexOf(name) + 1];
    const end = next === undefined ? source.length : source.indexOf(`${next}: Type.Optional(`, start);
    assert.ok(end > start, `${name} must be followed by ${next}`);
    return source.slice(start, end);
  };

  const wants: Record<string, string[]> = {
    threshold: [
      "Sensitivity threshold. For 'strict' mode, color diff tolerance (0.0 to 1.0, default 0.1).",
      "For backward compatibility, 'perceptual' mode also accepts this as a minimum match percentage (1.0 to 100.0, default 98.0) when 'min_match' is omitted; specifying both in perceptual mode is an error.",
      "Prefer 'min_match' to avoid confusion with the 0.0–1.0 tolerance scale.",
    ],
    min_match: [
      "For 'perceptual' mode: default 98.0; use this instead of 'threshold' (mutually exclusive with 'threshold' in perceptual mode)",
      "For 'strict' mode: optional with no default; when omitted, strict mode judges only by 'max_diff_pixels'",
      "combinable with 'max_diff_pixels'; exceeding either causes mismatch",
    ],
    max_diff_pixels: [
      "default 0 (any differing pixel causes mismatch)",
      "exceeding either limit causes mismatch",
    ],
    generate_diff: [
      "When false, no diff image is produced and 'diff_image' is empty for 'perceptual' and 'strict' modes.",
      "In 'strict' mode, 'diff_regions' is still returned from an in-memory diff mask without PNG/base64 encoding.",
    ],
  };
  for (const [name, phrases] of Object.entries(wants)) {
    const slice = sliceFor(name);
    for (const phrase of phrases) {
      assert.ok(slice.includes(phrase), `${name} must state ${JSON.stringify(phrase)}`);
    }
  }
});

test("times out and kills the child when the server never replies", async () => {
  await assert.rejects(
    callCompareDesign({ binaryPath: hangingServer, args: { mode: "layout_tree" }, cwd: workDir, timeoutMs: 400 }),
    /timed out after 400ms/,
  );
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(liveStubs(hangingServer), 0, "timed-out child must be killed");
});

test("aborts mid-flight and kills the child", async () => {
  const controller = new AbortController();
  const pending = callCompareDesign({
    binaryPath: hangingServer,
    args: { mode: "layout_tree" },
    cwd: workDir,
    signal: controller.signal,
    timeoutMs: 60_000,
  });

  setTimeout(() => controller.abort(), 200);
  await assert.rejects(pending, /was aborted/);

  await new Promise((r) => setTimeout(r, 300));
  assert.equal(liveStubs(hangingServer), 0, "aborted child must be killed");
});

test("rejects without spawning when the signal is already aborted", async () => {
  await assert.rejects(
    callCompareDesign({
      binaryPath: hangingServer,
      args: { mode: "layout_tree" },
      cwd: workDir,
      signal: AbortSignal.abort(),
      timeoutMs: 60_000,
    }),
    /was aborted/,
  );
  assert.equal(liveStubs(hangingServer), 0, "no process should be spawned");
});

test("surfaces stderr when the server exits before replying", async () => {
  await assert.rejects(
    callCompareDesign({ binaryPath: silentExitServer, args: { mode: "layout_tree" }, cwd: workDir, timeoutMs: 10_000 }),
    /exited with code 3.*boom/s,
  );
});

test("rejects immediately on an initialize JSON-RPC error frame", async () => {
  await assert.rejects(
    callCompareDesign({ binaryPath: initErrorServer, args: { mode: "layout_tree" }, cwd: workDir, timeoutMs: 60_000 }),
    /^Error: bad init$/,
  );
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(liveStubs(initErrorServer), 0, "errored child must be killed");
});

test("preserves Japanese UTF-8 when stdout chunks split mid-character", async () => {
  // Stub writes one JSON-RPC reply in two flushes that cut inside a multi-byte
  // sequence. Buffer.toString() would inject U+FFFD; StringDecoder must not.
  const japanese = "ヒーローバナー";
  const stubPath = join(workDir, "utf8-split-server.mjs");
  writeFileSync(
    stubPath,
    `#!/usr/bin/env node
import { stdin, stdout } from "node:process";
stdin.resume();
const japanese = ${JSON.stringify(japanese)};
const payload = JSON.stringify({
  status: "mismatch",
  details: "Figmaノード「" + japanese + "」が一致しません",
  mismatched_nodes: [{ name: japanese, web_selector: ".hero" }],
});
const line =
  JSON.stringify({
    jsonrpc: "2.0",
    id: 2,
    result: { content: [{ type: "text", text: payload }] },
  }) + "\\n";
const buf = Buffer.from(line, "utf8");
let splitAt = -1;
for (let i = 1; i < buf.length; i++) {
  if ((buf[i] & 0xc0) === 0x80) {
    splitAt = i;
    break;
  }
}
if (splitAt < 0) throw new Error("no multi-byte sequence to split");
stdout.write(buf.subarray(0, splitAt), () => {
  setTimeout(() => stdout.write(buf.subarray(splitAt)), 30);
});
`,
  );
  chmodSync(stubPath, 0o755);

  const result = await callCompareDesign({
    binaryPath: stubPath,
    args: { mode: "layout_tree" },
    cwd: workDir,
    timeoutMs: 10_000,
  });

  const text = (result.content ?? []).map((c) => c.text ?? "").join("");
  assert.equal(text.includes("\uFFFD"), false, "must not contain replacement characters");
  assert.match(text, new RegExp(japanese));
  const parsed = JSON.parse(text) as {
    details: string;
    mismatched_nodes: { name: string }[];
  };
  assert.equal(parsed.mismatched_nodes[0]?.name, japanese);
  assert.match(parsed.details, new RegExp(japanese));
});

// The Go comparator reads `w`/`h` (not width/height) and matches Figma nodes to
// Web nodes by relative geometry, so a child under a shared root is needed for
// the comparison to be meaningful.
const figmaLayout = JSON.stringify([
  { id: "0", name: "root", x: 0, y: 0, w: 100, h: 100 },
  { id: "1", name: "hero", parent: "0", x: 0, y: 0, w: 50, h: 50 },
]);
const matchingWebLayout = JSON.stringify([
  { selector: "body", x: 0, y: 0, w: 100, h: 100 },
  { selector: ".hero", parent: "body", x: 0, y: 0, w: 50, h: 50 },
]);
const shiftedWebLayout = JSON.stringify([
  { selector: "body", x: 0, y: 0, w: 100, h: 100 },
  { selector: ".hero", parent: "body", x: 60, y: 70, w: 20, h: 10 },
]);

test("resolves a matching layout_tree comparison against the real binary", async () => {
  const result = await callCompareDesign({
    binaryPath: realBinary,
    args: { mode: "layout_tree", figma_layout: figmaLayout, web_layout: matchingWebLayout },
    cwd: workDir,
    timeoutMs: 30_000,
  });

  const text = (result.content ?? []).map((c) => c.text ?? "").join("");
  assert.match(text, /"status": "success"/);
  assert.match(text, /"match_rate": "100.00%"/);
});

// Pi schema accepts native arrays (not only JSON strings); mcp-client forwards
// args verbatim, so this pins the same path the extension execute() uses.
const figmaLayoutNative = [
  { id: "0", name: "root", x: 0, y: 0, w: 100, h: 100 },
  { id: "1", name: "hero", parent: "0", x: 0, y: 0, w: 50, h: 50 },
];
const matchingWebLayoutNative = [
  { selector: "body", x: 0, y: 0, w: 100, h: 100 },
  { selector: ".hero", parent: "body", x: 0, y: 0, w: 50, h: 50 },
];

test("resolves layout_tree when figma_layout/web_layout are native JSON arrays", async () => {
  const result = await callCompareDesign({
    binaryPath: realBinary,
    args: { mode: "layout_tree", figma_layout: figmaLayoutNative, web_layout: matchingWebLayoutNative },
    cwd: workDir,
    timeoutMs: 30_000,
  });

  const text = (result.content ?? []).map((c) => c.text ?? "").join("");
  assert.match(text, /"status": "success"/);
  assert.match(text, /"match_rate": "100.00%"/);
});

// Pi schema declares ignore_nodes / ignore_region as string or string[]; the
// array form must reach the server unescaped and actually take effect (without
// it the first case is a mismatch and the second masks nothing).
test("accepts a native string array for ignore_nodes", async () => {
  const out = await compare({
    mode: "layout_tree",
    figma_layout: figmaLayout,
    web_layout: shiftedWebLayout,
    ignore_nodes: ["hero"],
  });
  assert.equal(out.status, "success");
  assert.equal(out.match_rate, "100.00%");
  assert.equal(out.ignored_count, 2);
  assert.deepEqual(out.ignored_nodes, ["figma:1", "web:.hero"]);
});

test("accepts a native string array for ignore_region", async () => {
  const out = await compare({
    mode: "strict",
    image_path_a: redA,
    image_path_b: blue,
    ignore_region: ["0,0,64,64"],
  });
  assert.equal(out.status, "success");
  assert.equal(out.ignored_regions, 1);
  assert.equal(out.diff_pixels, 0);
});

test("reports a mismatch instead of silently passing", async () => {
  const result = await callCompareDesign({
    binaryPath: realBinary,
    args: { mode: "layout_tree", figma_layout: figmaLayout, web_layout: shiftedWebLayout },
    cwd: workDir,
    timeoutMs: 30_000,
  });

  const text = (result.content ?? []).map((c) => c.text ?? "").join("");
  assert.match(text, /"status": "mismatch"/);
  assert.match(text, /did not match closest Web element/);
});

test("strict: identical images pass with zero diff pixels", async () => {
  const out = await compare({ mode: "strict", image_path_a: redA, image_path_b: redB });
  assert.equal(out.status, "success");
  assert.equal(out.diff_pixels, 0);
  assert.equal(out.match_rate, "100.00%");
  assert.equal(out.match_rate_value, 100);
  assert.match(out.diff_image as string, /^data:image\/png;base64,/);
});

test("strict: a color change is reported as a mismatch", async () => {
  const out = await compare({ mode: "strict", image_path_a: redA, image_path_b: blue });
  assert.equal(out.status, "mismatch");
  assert.ok((out.diff_pixels as number) > 0, "diff pixels should be non-zero");
});

test("perceptual: identical images pass", async () => {
  const out = await compare({ mode: "perceptual", image_path_a: redA, image_path_b: redB });
  assert.equal(out.status, "success");
  assert.equal(out.match_rate, "100.00%");
  assert.equal(out.match_rate_value, 100);
  assert.match(out.diff_image as string, /^data:image\/png;base64,/);
});

test("perceptual: ignores a pure color change that keeps the macro layout", async () => {
  const out = await compare({ mode: "perceptual", image_path_a: redA, image_path_b: blue });
  assert.equal(out.status, "success");
});

test("perceptual: a different macro layout is reported as a mismatch", async () => {
  const out = await compare({ mode: "perceptual", image_path_a: redA, image_path_b: split });
  assert.equal(out.status, "mismatch");
});

test("strict: generate_diff=false omits the diff payload", async () => {
  const out = await compare({
    mode: "strict",
    image_path_a: redA,
    image_path_b: blue,
    generate_diff: false,
  });
  assert.equal(out.status, "mismatch");
  assert.equal(out.diff_image, "");
});

test("perceptual: rejects a strict-scale threshold instead of silently passing", async () => {
  const result = await callCompareDesign({
    binaryPath: realBinary,
    args: { mode: "perceptual", image_path_a: redA, image_path_b: split, threshold: 0.1 },
    cwd: workDir,
    timeoutMs: 30_000,
  });
  assert.equal(result.isError, true);
  const text = (result.content ?? []).map((c) => c.text ?? "").join("");
  assert.match(text, /threshold for perceptual mode must be 1\.0.100\.0/);
});

test("perceptual: diff_image_content returns text then image/png", async () => {
  const result = await callCompareDesign({
    binaryPath: realBinary,
    args: {
      mode: "perceptual",
      image_path_a: redA,
      image_path_b: split,
      diff_image_content: true,
    },
    cwd: workDir,
    timeoutMs: 30_000,
  });

  assert.equal(result.isError, undefined);
  assert.ok((result.content?.length ?? 0) >= 2, "expected text + image content");
  assert.equal(result.content?.[0]?.type, "text");
  assert.match(result.content?.[0]?.text ?? "", /"status": "mismatch"/);

  const image = result.content?.[1];
  assert.equal(image?.type, "image");
  assert.equal(image?.mimeType, "image/png");
  assert.ok(typeof image?.data === "string" && image.data.length > 0, "image data must be non-empty base64");

  const mapped = toToolResult(result);
  assert.equal(mapped.content[0]?.type, "text");
  assert.equal(mapped.content[1]?.type, "image");
  if (mapped.content[1]?.type === "image") {
    assert.equal(mapped.content[1].data, image?.data);
    assert.equal(mapped.content[1].mimeType, "image/png");
  }
  assert.equal(mapped.details.has_image_content, true);
});

test("toToolResult: forwards image blocks and keeps errors text-only", () => {
  const withImage = toToolResult({
    content: [
      { type: "text", text: '{"status":"mismatch"}' },
      { type: "image", data: "abc123", mimeType: "image/png" },
    ],
  });
  assert.deepEqual(withImage.content, [
    { type: "text", text: '{"status":"mismatch"}' },
    { type: "image", data: "abc123", mimeType: "image/png" },
  ]);
  assert.equal(withImage.details.has_image_content, true);

  const missingMime = toToolResult({
    content: [
      { type: "text", text: "ok" },
      { type: "image", data: "xyz" },
    ],
  });
  assert.equal(missingMime.content[1]?.type, "image");
  if (missingMime.content[1]?.type === "image") {
    assert.equal(missingMime.content[1].mimeType, "image/png");
  }

  const onError = toToolResult({
    isError: true,
    content: [
      { type: "text", text: "boom" },
      { type: "image", data: "should-drop", mimeType: "image/png" },
    ],
  });
  assert.deepEqual(onError.content, [{ type: "text", text: "Error: boom" }]);
  assert.equal(onError.details.error, "tool_error");
});

test("buildFailureResult: states the build failure detail and the Go 1.26 remedy", () => {
  const detail = "go build failed (exit 1): go.mod requires go >= 1.26";
  const result = buildFailureResult(detail);

  assert.equal(result.content.length, 1);
  const block = result.content[0];
  assert.equal(block?.type, "text");
  if (block?.type === "text") {
    assert.ok(block.text.includes(detail), "result must state the build failure reason");
    assert.ok(block.text.includes("Go 1.26"), "result must state the required Go version");
    assert.ok(
      block.text.includes("go build -o design-compare ."),
      "result must state the manual build command",
    );
    assert.ok(block.text.includes("restart the Pi session"), "result must state the session restart remedy");
  }
  assert.equal(result.details.error, "build_failed");
});

test("formatBuildFailure: keeps the reason and only the tail of long stderr", () => {
  const reason = "go build failed (exit 1)";

  // Short and empty stderr pass through unchanged (whitespace-only is empty).
  assert.equal(formatBuildFailure(reason, "boom"), `${reason}: boom`);
  assert.equal(formatBuildFailure(reason, ""), reason);
  assert.equal(formatBuildFailure(reason, "  \n "), reason);

  // Long stderr: the head is dropped, the tail survives, marked with ….
  const long = `HEAD${"x".repeat(3000)}TAIL-END`;
  const detail = formatBuildFailure(reason, long);
  assert.ok(detail.startsWith(`${reason}: …`), "truncated detail must keep the reason and mark the cut");
  assert.ok(detail.endsWith("TAIL-END"), "truncated detail must keep the stderr tail");
  assert.ok(!detail.includes("HEAD"), "truncated detail must drop the stderr head");
  assert.ok([...detail].length <= [...reason].length + 3 + 2000, "detail must stay within reason + tail limit");

  // A multi-byte character straddling the cut is dropped whole, never split
  // into a lone surrogate.
  const emojiDetail = formatBuildFailure(reason, `😀${"y".repeat(2000)}`);
  assert.ok(emojiDetail.isWellFormed(), "truncated detail must not contain a lone surrogate");
  assert.ok(!emojiDetail.includes("😀"), "a leading emoji beyond the tail limit must be dropped whole");
});

// Importing ./index.ts needs the peer dependencies, so pin the wiring by
// source text: the build-failure branch must delegate to
// buildFailureResult, and compare_design must be registered exactly once
// (not skipped when the build fails). Same approach as the other
// index.ts source-text tests above.
test("index.ts registers compare_design once and returns buildFailureResult on build failure", () => {
  const source = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "index.ts"), "utf-8");

  assert.equal(countOccurrences(source, "pi.registerTool({"), 1, "compare_design must be registered exactly once");
  assert.ok(
    source.includes("return buildFailureResult(buildFailureDetail);"),
    "execute must return the build failure result instead of calling the binary",
  );
  // Registration must not be conditional on build success: it has to come
  // after the try/catch that records the failure, with no early return in
  // between, and both failure branches must record a detail.
  const registerAt = source.indexOf("pi.registerTool({");
  const catchAt = source.indexOf("catch (error)");
  assert.ok(catchAt >= 0 && catchAt < registerAt, "registerTool must follow the build try/catch");
  assert.ok(!source.slice(catchAt, registerAt).includes("return;"), "no early return may skip registerTool");
  assert.ok(
    source.includes("buildFailureDetail = formatBuildFailure(reason, stderr);"),
    "non-zero/timeout builds must record the reason with the stderr tail",
  );
  assert.ok(source.includes("buildFailureDetail = `go build failed: ${message}`"), "exec exceptions must record a detail");
  assert.ok(
    source.indexOf("return buildFailureResult(buildFailureDetail);") < source.indexOf("await callCompareDesign("),
    "execute must check the build failure before calling the binary",
  );
});

test("toToolResult: exposes structuredContent as details.result", () => {
  const structured = { status: "success", match_rate: "100.00%", match_rate_value: 100 };
  const mapped = toToolResult({
    content: [{ type: "text", text: JSON.stringify(structured) }],
    structuredContent: structured,
  });
  const result = mapped.details.result as Record<string, unknown>;
  assert.equal(result.status, "success");
  assert.equal(typeof result.match_rate_value, "number");
  assert.equal(mapped.details.has_image_content, undefined);

  const withImage = toToolResult({
    content: [
      { type: "text", text: "{}" },
      { type: "image", data: "abc", mimeType: "image/png" },
    ],
    structuredContent: structured,
  });
  assert.equal(withImage.details.has_image_content, true);
  assert.deepEqual(withImage.details.result, structured);

  assert.deepEqual(toToolResult({ content: [{ type: "text", text: "x" }] }).details, {});
});
