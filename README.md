# newBeing

newBeing is a Go workstation for Alpha and arbitrage research. `newbeing` is the native GUI. `newbeing-runtime` owns market data, research execution and SQLite, and can run with a CLI, stdio MCP, or as a local service. All order execution is simulated.

## Build and launch

Build with Go 1.27.3. The Linux GUI requires GTK 3 and a graphical session. The standalone runtime can run headlessly.

```sh
mkdir -p dist
go -C apps/desktop build -mod=readonly -trimpath -o ../../dist/newbeing .
go -C apps/desktop build -mod=readonly -trimpath -o ../../dist/newbeing-runtime ./cmd/newbeing-runtime
./dist/newbeing
```

On Windows, add `.exe` to both output filenames. Keep the executables next to each other so the GUI can start and stop its local runtime. A fresh GUI session opens **Research → AlphaLab**.

- **Markets** shows public candles, quotes, order books and recent trades. Press Enter to apply a pair. Use **Research these candles** to carry the exact chart sample into a backtest.
- **Research** saves the data, parameters and assumptions for each run. Compare results on the same frozen sample or evaluate a fixed holdout or walk-forward split. **AlphaLab** runs cross-asset expressions on frozen daily panels and screens candidates for a local factor pool.
- **Replay** freezes historical data and reveals completed bars one at a time. Playback and single-step controls stay visible across layouts.
- **Derivatives** discovers public OKX and Deribit instruments and simulates protected orders against fresh quotes.
- **Arbitrage** captures or imports recorded evidence, freezes an experiment, and compares baseline and stressed runs. The experiment form exposes quantities, capital and costs, with JSON available for advanced inputs.
- **Accounts** shows spot and derivative balances and orders waiting for review. Spot cash is shared by venue and settlement currency. An order affects the account only after confirmation.

## Headless research and MCP

`newbeing-runtime tools alpha` and `newbeing-runtime tools arbitrage` show available tools and their input schemas. Run a tool with `newbeing-runtime call TOOL input.json` or import raw evidence with `newbeing-runtime import alpha|arbitrage FILE`. The runtime uses `newbeing-v2.sqlite` in `newBeing` under the OS configuration directory by default. Set `NEWBEING_DATA_DIR` to choose a directory.

For AI clients, use `newbeing-runtime mcp` for stdio or the authenticated `/mcp` endpoint of `newbeing-runtime serve`. The GUI and CLI can connect to the same daemon over loopback or an SSH port forward.

[Desktop controls, headless deployment, CLI and MCP details](apps/desktop/README.md)

## Checks

```sh
go -C apps/desktop mod verify
go -C apps/desktop vet -mod=readonly ./...
go -C apps/desktop test -mod=readonly -race ./...
```

Earlier Web architecture and research decision records in `docs/` describe their original implementation. Current behavior is documented here and in the desktop guide.
