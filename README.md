# newBeing

newBeing is a local trading research workstation. One Go executable provides the native desktop and local stdio MCP server. All order execution is simulated.

## Build and launch

Install Go 1.27.3. On Linux, run from a graphical session with GTK 3 installed.

```sh
mkdir -p dist
go -C apps/desktop build -mod=readonly -trimpath -o ../../dist/newbeing .
./dist/newbeing
```

On Windows, add `.exe` to the output filename.

- **Markets** shows public candles, quotes, order books and recent trades. Press Enter to apply a pair. Use **Research these candles** to carry the exact chart sample into a backtest.
- **Research** saves the data, parameters and assumptions for each run. Compare results on the same frozen sample or evaluate a fixed holdout or walk-forward split.
- **Replay** freezes historical data and reveals completed bars one at a time. Playback and single-step controls stay visible across layouts.
- **Derivatives** discovers public OKX and Deribit instruments and simulates protected orders against fresh quotes.
- **Arbitrage** captures or imports recorded evidence, freezes an experiment, and compares baseline and stressed runs. The experiment form exposes quantities, capital and costs, with JSON available for advanced inputs.
- **Accounts** shows spot and derivative balances and orders waiting for review. Spot cash is shared by venue and settlement currency. An order affects the account only after confirmation.

## Data and MCP

The default data file is `newbeing-v2.sqlite` inside `newBeing` in your OS configuration directory. Use `NEWBEING_DATA_DIR` to select a different directory. The v2 application starts with a fresh database.

Configure your MCP client to run the binary with the argument `mcp`. Give the MCP client the same data directory as the desktop. MCP can prepare spot Paper orders for review under **Accounts**.

[Desktop controls, dependency pin and MCP details](apps/desktop/README.md)

## Checks

```sh
go -C apps/desktop mod verify
go -C apps/desktop vet -mod=readonly ./...
go -C apps/desktop test -mod=readonly -race ./...
```

Earlier Web architecture and research decision records in `docs/` describe their original implementation. Current behavior is documented here and in the desktop guide.
