# Desktop workstation

## Build

Run from the repository root with Go 1.27.3. On Linux, the GUI requires GTK 3 and a graphical session. The renderer can fall back to software rendering. The runtime can run as a standalone binary on a headless machine.

```sh
mkdir -p dist
go -C apps/desktop build -mod=readonly -trimpath -o ../../dist/newbeing .
go -C apps/desktop build -mod=readonly -trimpath -o ../../dist/newbeing-runtime ./cmd/newbeing-runtime
./dist/newbeing
```

Keep both binaries in the same directory for local desktop use. Use `.exe` for both on Windows. The GUI starts a child runtime automatically. The runtime owns SQLite, public venue calls, and execution. The GUI uses a versioned loopback API.

The module replacement pins [evil-mygo commit `4417a3339186da292496b111eaf594c53246e22e`](https://github.com/caelyreth/evil-mygo/commit/4417a3339186da292496b111eaf594c53246e22e). Its resolved version and checksums are tracked in `go.mod` and `go.sum`.

## Controls

- Ctrl+1 through Ctrl+5 switch workspaces. Use Command on macOS. At narrow widths, tabs expose the workspace overview and its controls. At wider widths, drag the watchlist and inspector dividers or focus them with the keyboard.
- **Markets** accepts a base asset with the venue's default quote currency or an explicit pair such as BTC/USDC. Press Enter or choose **Apply market** to load the change. The watchlist can export TradingView-format symbols. Drag or use the arrows to pan, and use Ctrl+scroll or pinch to zoom.
- **Research** opens in **AlphaLab**. Switch to **Backtest** for the reviewed SMA, RSI and momentum/reversal strategies. Backtests accept 2–1000 recent bars, a UTC range up to 5000 bars within provider coverage, or the completed candles already loaded on the chart. A saved run can be rerun on its exact frozen sample.
- **Replay** reveals one completed bar at a time. F7 toggles playback and F8 reveals one bar. Ending a session saves journal edits and cancels pending orders in the same transaction. The Replay account and permitted candle prefix are isolated from current markets and research.
- **Spot Paper** shares assets within a venue and settlement currency. Open the account in its ticket, choose a side and quantity, and review the quote and price protection. If protection is blank, the current quote becomes the ceiling for buys or floor for sells. Confirming checks a fresh quote and the current balance in the same transaction as the ledger write. Multiple confirmations of the same preview settle it once. Accounts shows balances, recent confirmed fills appear in the market ticket, and prepared orders can be discarded.
- **Derivatives** uses the instrument's settlement currency and venue timestamp. Isolated linear products and paid-premium long options are supported. The review shows the side, contracts and protection. Funding and exchange liquidation are outside the interactive Paper account model. Expired positions await official settlement.
- **Arbitrage** uses recorded market events and exact instrument-rule revisions. Start an experiment from comparable books or enter advanced JSON. Funding and valuation depend on recorded evidence. Maker fills require a recorded opposing trade, spot sells require inventory, and terminal closes consume available recorded depth. Separate settlement currencies have separate ledgers. Stress tests change available depth, order delay, or taker fees and compare against the same frozen baseline.
- **Context** copies evidence for the active workspace. AlphaLab copies the selected run's input, metrics and checks. Arbitrage copies the selected run and report. Markets and Replay expose their matching candle context. Saved strategy drafts are text. The settings menu offers English or Simplified Chinese control labels and a blue/orange direction palette.

## AlphaLab

Open **Research → AlphaLab**. Import an AlphaLab JSON panel or freeze completed public daily candles on one exchange for distinct pairs with the same quote currency. For example, select Coinbase Exchange and enter `BTC/USD, ETH/USD, SOL/USD`. Choose a frozen dataset and run `rank(-ts_delta(close, 5))`. The result shows metrics, yearly results and local checks. Reopen a run from the recent list or by ID. A candidate that passes screening can enter the local pool after a PnL correlation check. Pool feedback is recorded manually.

The expression language supports intermediate assignments and a final expression, for example `momentum = ts_delta(close, 5); group_rank(momentum, sector)`. It includes `rank`, `zscore`, `trade_when`, `if_else`, rolling statistics and group operators. Use positional arguments. A group expression requires the corresponding classifications in the panel.

A JSON panel has `name`, `currency`, `source` and ordered `sessions`, plus optional `received_at`. Each session has a `YYYY-MM-DD` `date`, RFC 3339 `open_at` and `close_at`, and an `assets` object keyed by a stable instrument ID. Each observation can carry a recorded `open`, numeric `values`, string `groups`, `universes`, `source` and `received_at`. Provide `available_at` for features, groups and membership. Values learned after that session's close are unavailable to its signal. To use them later, provide the point-in-time snapshot on a later session. Use explicit nulls for absent numeric evidence. An optional `values.open` can contain a research feature distinct from the recorded execution `open`. Use a single currency and a continuous recorded price basis throughout a panel. A named universe, such as `TOP3000`, uses the membership supplied for each session. Public spot candles include OHLCV and close-to-close `returns` where a previous close exists.

The Go simulator uses closing signals, next-session opening marks and opening rebalances. It applies the per-instrument cap after neutralization and sizing, leaves clipped exposure unallocated, charges the specified fee on turnover and keeps the last recorded positions open at the end. A cap of zero disables truncation. Metrics use 250 sessions for annualization. Each saved result is tied to an immutable, hash-verified dataset and its exact settings. Saved alpha research and the pool are gated while Replay is active.

AlphaLab follows the local simulation, screening and pool workflows in the upstream reboot. The upstream calibration in #54 remains open, and the repair playbook in #55 is a proposal. This implementation uses local or public data and reports screening on newBeing's execution assumptions. [Reboot PR #53](https://github.com/dafu-zhu/alpha-lab/pull/53) · [Calibration #54](https://github.com/dafu-zhu/alpha-lab/issues/54) · [Repair playbook #55](https://github.com/dafu-zhu/alpha-lab/issues/55)

MCP exposes `import_alpha_dataset`, `capture_alpha_daily`, `list_alpha_datasets`, `list_alpha_runs`, `run_alpha`, `get_alpha_run`, `compare_alpha_pnl`, `admit_alpha`, `list_alpha_pool` and `record_alpha_feedback`. Use `tools/list` for parameter schemas. `compare_alpha_pnl` accepts a local reference as dated daily PnL and reports the overlap and correlation.

## Headless use

Set `NEWBEING_DATA_DIR` to the directory holding `newbeing-v2.sqlite`. An existing v2 workspace can be reused. For standalone research, run the CLI on the host that owns the data directory.

```sh
./dist/newbeing-runtime tools alpha
./dist/newbeing-runtime tools --json arbitrage
./dist/newbeing-runtime import alpha panel.json
./dist/newbeing-runtime import arbitrage events.json
./dist/newbeing-runtime call list_alpha_runs
./dist/newbeing-runtime call freeze_arbitrage_experiment draft-request.json
```

`call` accepts a single JSON arguments object from a file or `-` for stdin and writes structured JSON to stdout. Use `tools` to discover the schema. `freeze_arbitrage_experiment` accepts a nested `draft`, and `run_arbitrage_stress` accepts a nested `scenario`. A paused arbitrage experiment can resume from its verified checkpoint with `run_arbitrage_experiment`.

For a persistent runtime on a small machine, deploy only `newbeing-runtime`. For example, build for Linux ARM64 from the repository root.

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go -C apps/desktop build -mod=readonly -trimpath -o ../../dist/newbeing-runtime-arm64 ./cmd/newbeing-runtime
```

The daemon serves HTTP on a numeric loopback address and requires a bearer token. Generate one on the host and provide the same token to authorized clients via `NEWBEING_RUNTIME_TOKEN`.

```sh
export NEWBEING_RUNTIME_TOKEN="$(openssl rand -hex 32)"
./newbeing-runtime serve --listen 127.0.0.1:18743
```

To use the GUI on a different machine, forward the same loopback port with `ssh -N -L 18743:127.0.0.1:18743 user@runtime-host`. Set `NEWBEING_RUNTIME_URL=http://127.0.0.1:18743` on the GUI or CLI host and provide the token there. The GUI uses the running daemon, and `tools`, `call` and `import` use that same daemon. The daemon defaults to one expensive research job at a time. If it is occupied, another job receives a busy response while saved results remain readable. Set `NEWBEING_RESEARCH_WORKERS` or `--research-workers` to choose from one to eight on the runtime host.

For MCP, configure `newbeing-runtime mcp` as the stdio command or use the daemon's `http://127.0.0.1:18743/mcp` endpoint with the bearer token. MCP can prepare a spot Paper review. Confirm or discard it from the GUI **Accounts** panel.

Public venue requests require network access. Binance, Coinbase Exchange, OKX and Kraken supply spot data. OKX and Deribit supply derivatives data. All order execution is local simulation.

### Dedicated Paper execution on Raspberry Pi

Use the Linux ARM64 build on a 64-bit Raspberry Pi OS. For a 32-bit ARMv7 installation, build with `CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7`. Run a persistent daemon and reuse the authenticated loopback connection across operations. Set `NEWBEING_RUNTIME_TOKEN` and use a dedicated `NEWBEING_DATA_DIR` to keep other runtimes from competing for the same SQLite writer.

```sh
./newbeing-runtime-arm64 serve --execution-only --listen 127.0.0.1:18743
```

This profile serves market, account, and Paper commands. Research, Replay mutation, strategy draft, and MCP endpoints are absent. An active Replay in the selected workspace still blocks Paper execution. Finish it from the regular runtime before switching profiles.

Clients can prepare a spot review with `POST /v1/command/spot-prepare` and explicitly confirm its ID with `POST /v1/command/spot-confirm-receipt`. Send `Content-Type: application/json` and the runtime bearer token. The receipt endpoint accepts `{"id":"<review id>"}` and returns the saved `PaperPreview` and its `fill`. Retrying a confirmed ID returns the same receipt. The `spot-confirm` endpoint includes the full account history for existing clients.

The first successful fill on an existing wallet moves its inline history into the SQLite journal in the same transaction as its balance and review update. Older runtimes require a pre-upgrade copy to open that wallet with complete history. Keep all clients and runtimes that share the database on the journal-aware version.

Measure local validation, authenticated loopback dispatch, and durable settlement separately. The benchmark fixtures use temporary databases and deterministic quotes. Public venue round trips and storage durability determine real end-to-end latency on the device.

On the Pi, set `TMPDIR` to an existing directory on the planned storage volume so that the benchmark measures that filesystem. These three commands measure authenticated loopback Paper, in-process derivative execution, and derivative SQLite commits respectively.

```sh
go -C apps/desktop test -mod=readonly ./internal/runtimehost -run '^$' -bench '^BenchmarkPaperLoopback$' -benchtime=256x -benchmem
go -C apps/desktop test -mod=readonly ./internal/engine -run '^$' -bench '^BenchmarkDerivative(Validation|Fill)$' -benchtime=120ms -count=5 -cpu=1
go -C apps/desktop test -mod=readonly ./internal/store -run '^$' -bench '^BenchmarkDerivativeSQLite$' -benchtime=120ms -count=5 -cpu=1
```

If Go is installed on the build machine only, cross-compile each package with `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go -C apps/desktop test -mod=readonly -c -o <file> <package>`. Copy the test executables to the Pi and run each with the corresponding `-test.run`, `-test.bench`, and `-test.benchtime` flags. The loopback benchmark reports p50, p95, and p99 per request. `history_1024` starts with a wallet containing 1,024 historical fills.
