# Desktop workstation

## Build

Run from the repository root with Go 1.27.3. Linux requires GTK 3 and a graphical session. The renderer can fall back to software rendering.

```sh
mkdir -p dist
go -C apps/desktop build -mod=readonly -trimpath -o ../../dist/newbeing .
./dist/newbeing
```

The module replacement pins [evil-mygo commit `4417a3339186da292496b111eaf594c53246e22e`](https://github.com/caelyreth/evil-mygo/commit/4417a3339186da292496b111eaf594c53246e22e). Its resolved version and checksums are tracked in `go.mod` and `go.sum`.

## Controls

- Ctrl+1 through Ctrl+5 switch workspaces. Use Command on macOS. At narrow widths, tabs expose the workspace overview and its controls. At wider widths, drag the watchlist and inspector dividers or focus them with the keyboard.
- **Markets** accepts a base asset with the venue's default quote currency or an explicit pair such as BTC/USDC. Press Enter or choose **Apply market** to load the change. The watchlist can export TradingView-format symbols. Drag or use the arrows to pan, and use Ctrl+scroll or pinch to zoom.
- **Research** runs the reviewed SMA, RSI and momentum/reversal strategies. It accepts 2–1000 recent bars, a UTC range up to 5000 bars within provider coverage, or the completed candles already loaded on the chart. Strategy settings and costs are available below the run controls. A saved run can be rerun on its exact frozen sample.
- **Replay** reveals one completed bar at a time. F7 toggles playback and F8 reveals one bar. Ending a session saves journal edits and cancels pending orders in the same transaction. The Replay account and permitted candle prefix are isolated from current markets and research.
- **Spot Paper** shares assets within a venue and settlement currency. Open the account in its ticket, choose a side and quantity, and review the quote and price protection. If protection is blank, the current quote becomes the ceiling for buys or floor for sells. Confirming checks a fresh quote and the current balance in the same transaction as the ledger write. Multiple confirmations of the same preview settle it once. Accounts shows balances, recent confirmed fills appear in the market ticket, and prepared orders can be discarded.
- **Derivatives** uses the instrument's settlement currency and venue timestamp. Isolated linear products and paid-premium long options are supported. The review shows the side, contracts and protection. Funding and exchange liquidation are outside the interactive Paper account model. Expired positions await official settlement.
- **Arbitrage** uses recorded market events and exact instrument-rule revisions. Start an experiment from comparable books or enter advanced JSON. Funding and valuation depend on recorded evidence. Maker fills require a recorded opposing trade, spot sells require inventory, and terminal closes consume available recorded depth. Separate settlement currencies have separate ledgers. Stress tests change available depth, order delay, or taker fees and compare against the same frozen baseline.
- **Context** copies available evidence for an external research client. Factor expressions evaluate in a bounded language. Saved strategy drafts are text. The settings menu offers English or Simplified Chinese control labels and a blue/orange direction palette.

## Data and MCP

Set `NEWBEING_DATA_DIR` to change the directory holding `newbeing-v2.sqlite`. The desktop and MCP process share this file when pointed to the same directory. v2 uses a fresh database. Back up any local data through your own filesystem tools.

Launch stdio mode with `newbeing mcp`. Discover tool parameters with `tools/list`. For example, `prepare_order` accepts a venue, a spot pair, a side, a quantity as a decimal string, and an optional `price_protection` decimal string. Open the relevant Paper account in the desktop before preparing its first order. Confirmation and discard are available in the desktop **Accounts** panel. `run_research_sweep` takes a nested `sweep`, `freeze_arbitrage_experiment` takes a nested `draft`, and `run_arbitrage_stress` takes a nested `scenario`.

Public venue requests require network access. Binance, Coinbase Exchange, OKX and Kraken supply spot data. OKX and Deribit supply derivatives data. All order execution is local simulation.
