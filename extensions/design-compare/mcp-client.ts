// Minimal stdio JSON-RPC client for the design-compare MCP server.
//
// Kept free of Pi and TypeBox imports so mcp-client.test.ts can exercise it
// directly, including the abort and timeout paths that a real comparison
// finishes too quickly to trigger.

import { spawn } from "node:child_process";
import { StringDecoder } from "node:string_decoder";

/** One MCP tools/call content block (text and/or image). */
export interface McpContent {
  type: string;
  text?: string;
  data?: string;
  mimeType?: string;
}

export interface McpCallResult {
  content?: McpContent[];
  structuredContent?: Record<string, unknown>;
  isError?: boolean;
}

/** Pi AgentToolResult content shapes without importing pi-coding-agent. */
export type ToolResultContent =
  | { type: "text"; text: string }
  | { type: "image"; data: string; mimeType: string };

export interface ToolResult {
  content: ToolResultContent[];
  details: Record<string, unknown>;
}

/**
 * Map an MCP tools/call result onto Pi tool content.
 *
 * Text blocks are joined into a single leading text item (unchanged). Image
 * blocks are forwarded as native image content so diff_image_content works.
 * Errors stay text-only.
 */
export function toToolResult(result: McpCallResult): ToolResult {
  const text = (result.content ?? [])
    .filter((item) => item.type === "text" && typeof item.text === "string")
    .map((item) => item.text as string)
    .join("\n")
    .trim();

  if (result.isError) {
    return {
      content: [{ type: "text", text: `Error: ${text || "compare_design failed"}` }],
      details: { error: "tool_error" },
    };
  }

  const content: ToolResultContent[] = [{ type: "text", text: text || "(empty result)" }];
  let hasImageContent = false;
  for (const item of result.content ?? []) {
    if (item.type !== "image" || typeof item.data !== "string" || item.data === "") continue;
    content.push({
      type: "image",
      data: item.data,
      mimeType: item.mimeType || "image/png",
    });
    hasImageContent = true;
  }

  const details: Record<string, unknown> = {};
  if (result.structuredContent !== undefined && result.structuredContent !== null) {
    details.result = result.structuredContent;
  }
  if (hasImageContent) details.has_image_content = true;

  return { content, details };
}

/** Maximum code points of `go build` stderr kept in the failure detail. */
const BUILD_STDERR_TAIL_LIMIT = 2000;

/**
 * Combine a build failure reason (timeout or exit code, as decided by the
 * caller) with the tail of the build's stderr. Only the tail is kept so a
 * verbose build log cannot flood the tool result; truncation is by code
 * point so a multi-byte character at the cut is never split.
 */
export function formatBuildFailure(reason: string, stderr: string): string {
  const trimmed = stderr.trim();
  if (!trimmed) return reason;
  const points = [...trimmed];
  if (points.length <= BUILD_STDERR_TAIL_LIMIT) return `${reason}: ${trimmed}`;
  const tail = points.slice(-BUILD_STDERR_TAIL_LIMIT).join("");
  return `${reason}: …${tail}`;
}

/**
 * Tool result returned when the Go binary could not be built at extension
 * load time. The failure detail names the cause (missing/outdated toolchain,
 * build error, or timeout); the remedy tells the user how to recover instead
 * of leaving the model with a silently missing tool.
 */
export function buildFailureResult(detail: string): ToolResult {
  return {
    content: [
      {
        type: "text",
        text:
          `design-compare is unavailable: ${detail}\n` +
          "Remedy: install Go 1.26 or newer, then run `go build -o design-compare .` " +
          "in the repository root and restart the Pi session.",
      },
    ],
    details: { error: "build_failed" },
  };
}

interface JsonRpcMessage {
  id?: number;
  result?: McpCallResult;
  error?: { message?: string };
}

export interface CallOptions {
  /** Absolute path to the design-compare binary. */
  binaryPath: string;
  /** Arguments forwarded verbatim to the compare_design tool. */
  args: Record<string, unknown>;
  /** Working directory, so relative image paths resolve as the caller expects. */
  cwd: string;
  signal?: AbortSignal;
  timeoutMs: number;
}

const INIT_REQUEST = JSON.stringify({
  jsonrpc: "2.0",
  id: 1,
  method: "initialize",
  params: {
    protocolVersion: "2024-11-05",
    capabilities: {},
    clientInfo: { name: "pi-design-compare", version: "1.0.0" },
  },
});
const INITIALIZED_NOTIFICATION = JSON.stringify({ jsonrpc: "2.0", method: "notifications/initialized" });

/**
 * Run one `compare_design` call against a freshly spawned server process.
 *
 * The server handles requests sequentially, so the handshake and the call are
 * written in one batch and the response for id 2 is awaited. The child is
 * always killed before this promise settles, including on abort and timeout.
 */
export function callCompareDesign(options: CallOptions): Promise<McpCallResult> {
  const { binaryPath, args, cwd, signal, timeoutMs } = options;

  return new Promise((fulfill, reject) => {
    if (signal?.aborted) return reject(new Error("compare_design was aborted"));

    const child = spawn(binaryPath, [], { cwd, stdio: ["pipe", "pipe", "pipe"] });

    let settled = false;
    let stdout = "";
    let stderr = "";
    // Decode across chunk boundaries so multi-byte UTF-8 (e.g. Japanese
    // node names) is not corrupted into U+FFFD by Buffer.toString().
    const stdoutDecoder = new StringDecoder("utf8");
    const stderrDecoder = new StringDecoder("utf8");

    const finish = (error: Error | undefined, value?: McpCallResult): void => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      signal?.removeEventListener("abort", onAbort);
      child.kill();
      if (error) reject(error);
      else fulfill(value as McpCallResult);
    };

    const onAbort = (): void => finish(new Error("compare_design was aborted"));
    const timer = setTimeout(() => finish(new Error(`compare_design timed out after ${timeoutMs}ms`)), timeoutMs);

    signal?.addEventListener("abort", onAbort, { once: true });

    // Logs go to stderr, so they never corrupt the stdout JSON-RPC stream.
    child.stderr.on("data", (chunk: Buffer) => {
      stderr += stderrDecoder.write(chunk);
    });

    child.stdout.on("data", (chunk: Buffer) => {
      stdout += stdoutDecoder.write(chunk);
      let newlineIndex = stdout.indexOf("\n");
      while (newlineIndex !== -1) {
        const line = stdout.slice(0, newlineIndex).trim();
        stdout = stdout.slice(newlineIndex + 1);
        newlineIndex = stdout.indexOf("\n");
        if (line === "") continue;

        let message: JsonRpcMessage;
        try {
          message = JSON.parse(line) as JsonRpcMessage;
        } catch {
          continue; // Ignore anything that is not a JSON-RPC frame.
        }
        // Reject any JSON-RPC error frame immediately (e.g. initialize id=1, or
        // parse/invalid-request errors that omit id). Filtering on id first would
        // discard them and wait until the call timeout.
        if (message.error) return finish(new Error(message.error.message ?? "Unknown JSON-RPC error"));
        if (message.id !== 2) continue;
        return finish(undefined, message.result ?? {});
      }
    });

    child.on("error", (error: Error) => finish(new Error(`Failed to run ${binaryPath}: ${error.message}`)));
    child.on("close", (code) =>
      finish(new Error(`design-compare exited with code ${code} before responding${stderr ? `: ${stderr.trim()}` : ""}`)),
    );
    // Early-exit stubs close stdin before the handshake write; ignore EPIPE so
    // the close handler can report the real exit status instead.
    child.stdin.on("error", () => {});

    const callRequest = JSON.stringify({
      jsonrpc: "2.0",
      id: 2,
      method: "tools/call",
      params: { name: "compare_design", arguments: args },
    });
    child.stdin.write(`${INIT_REQUEST}\n${INITIALIZED_NOTIFICATION}\n${callRequest}\n`);
  });
}
