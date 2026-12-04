# Repository Guidelines

newBeing is a Go research workstation. The module lives in `apps/desktop`. `newbeing` is the native GUI and `newbeing-runtime` provides the standalone runtime, human CLI and MCP service.

- Keep deterministic calculations in `internal/engine`, shared data contracts in `internal/model`, venue REST adapters in `internal/market`, SQLite code in `internal/store`, composed workflows in `internal/workstation`, and MCP calls in `internal/mcp`. The GUI calls the versioned protocol in `internal/runtimeapi`. Keep persistence, venue clients and the runtime host out of the GUI executable and GUI dependencies out of the runtime.
- Use public market data. Preserve source, receipt time, exchange time, and provenance when available. Leave missing evidence unavailable. Never fabricate prices, fills, positions, or FX conversions.
- All execution is Paper only. Keep live orders, keys, and model credentials out of the app. AI strategy drafts are text. Reviewed built-ins and the bounded factor language own execution and validation.
- Replay exposes only the revealed prefix of its frozen dataset. Keep normal market access, Paper balances, and saved research gated during active Replay. Re-check this gate inside any publishing or balance mutation transaction.
- Keep immutable research inputs and rule hashes verifiable. Backtests fill close signals at the next open. Ambiguous protection hits favor the stop. Maker evidence requires a qualifying recorded trade, and multi-leg venue fills remain independent.
- Keep changes to balances, reviews, and published results atomic. Repeated confirmation must be idempotent. Use a temporary database in tests.
- Evil-mygo is pinned by commit. Keep the pinned revision unless a change explicitly updates it. Use native controls and preserve keyboard focus, explicit status, narrow layouts, and accessible labels.
- Verify with `go -C apps/desktop mod verify`, `go -C apps/desktop vet -mod=readonly ./...`, and `go -C apps/desktop test -mod=readonly -race ./...`. Exercise affected UI flows in a graphical session.
