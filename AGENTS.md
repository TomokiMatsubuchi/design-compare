# AGENTS.md

## Cursor Cloud specific instructions

This repo is a single Go module (`design-compare`), an MCP server that compares
Figma designs against web implementations. There is no database, web port, or
frontend — the "application" is a stdio JSON-RPC MCP server.

### Toolchain
- Requires **Go 1.26+** (`go.mod` pins `go 1.26`). The VM snapshot has Go 1.26.x
  installed and `go` on `PATH` resolves to it. If `go version` ever reports an
  older toolchain, the pinned version won't build.

### Standard commands (from `README.md`)
- Build: `go build -o design-compare .`
- Test: `go test -v ./...` (fast, in-memory image/tree checks; no browser needed)
- Vet: `go vet ./...`
- Extension tests: `npm test` (Node 22.18+; runs `go build -o design-compare .` then Node's test runner for `extensions/` and `.github/scripts/`). `go test ./...` does not cover `extensions/` or `.github/scripts/`.
- Format: `gofmt -l .` (CI fails if it prints any file; format with `gofmt -w .`)

### Running the server (non-obvious)
- With **no arguments**, it communicates over **stdio using newline-delimited MCP JSON-RPC**, not HTTP.
  Running `./design-compare` alone just blocks waiting for stdin — that is normal.
- With **arguments**, it runs a one-shot CLI compare (no MCP handshake) and prints the same JSON as the `compare_design` tool, then exits (`0` success / `2` mismatch / `1` error). Example: `./design-compare --mode strict --image-a a.png --image-b b.png`.
- To exercise the MCP server manually, pipe an `initialize` request, an
  `notifications/initialized` message, then `tools/list` / `tools/call` into the
  binary's stdin (see the handshake used during setup). The only tool is
  `compare_design` with modes `layout_tree`, `perceptual`, `strict`, and
  `layout_integrity` (Figma-free Web DOM check at a CSS viewport: default iPad
  portrait 768x1024; landscape 1024x768 via `viewport_preset=ipad_landscape`).
- Logs (e.g. "design-compare MCP server starting...") are written to
  **stderr**, so they do not corrupt the stdout JSON-RPC stream.
