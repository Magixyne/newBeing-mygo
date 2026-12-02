# Arbitrage Lab

The Arbitrage Lab researches one **mechanism hypothesis** at a time, not a return curve. An experiment freezes a hypothesis, a multi-leg basket, instrument rule versions, recorded market events, an execution model, per-account capital and pre-declared falsification conditions; a run replays those events deterministically and reconciles the result against its own ledger.

The browser workbench is at `/arbitrage`. MCP exposes the same use cases through the `*_arbitrage_*` tools, including frozen runs and stress comparisons.

## What exists today

| Stage | Implemented | Evidence |
| --- | --- | --- |
| Instrument rule versions | `InstrumentSpecVersion` with native product id, economic underlying, quote/settlement/margin currency, quantity unit, multiplier, step, minimum size, funding, expiry, conversion, source URI + raw hash, confirmation, `observedAt`, `effectiveAt`. Key is `venue:productId`; a changed rule becomes a new `version`, and an unchanged rule is reused so captures do not churn versions | `packages/core/src/arbitrage/types.ts`, `packages/storage/src/arbitrage.ts` |
| Event datasets | `newbeing-events-v1`: book snapshots/deltas, trades, quotes, mark/index, funding settlements, rule changes, halts, official settlements, each with exchange time, local receive time, sequence, collector version, precision, quality | `packages/storage/src/events.ts` |
| Quality reporting | duplicates, out-of-order arrival, sequence gaps, snapshot resets, stale quotes, unknown precision | `inspectEvents` in `packages/core/src/arbitrage/events.ts` |
| Frozen experiments | The spec ID binds every effective input, the sample window, exact instrument rule hashes and the compiled implementation. Identical requests reuse the ID and first publication time | `packages/application/src/arbitrage.ts`, `implementation.ts` |
| Multi-leg execution | order/cancel delay, post-only, partial fills, queue models (`trade-through`, `queue-position`, `depth-share`), late fills after a cancel request, remediation (`complete-missing`, `unwind-unhedged`, `hold-and-flag`) | `packages/core/src/arbitrage/engine.ts` |
| Multi-account ledger | per-account cash, reserve, positions with average entry, fees, funding, borrow fees, optional margin input, per-account risk state | same file |
| Reconciliation | single-currency net PnL must equal cash delta + position value delta; unmarked positions and mixed currencies report `null` with a reason | `reconcile` in the engine |
| Markout | 30s / 5m / 15m samples in settlement currency, sized by the contract multiplier and kept separate from net PnL | engine `matureMarkouts` |
| Bounded capture | public spot depth and native derivatives quotes, per-response receive time, event/duration/byte limits, cancellation, and retention of events recorded before a later public-read failure | `packages/application/src/capture.ts` |
| Run persistence and resume | Version 2 checkpoints store a running fill digest. Resume replays and verifies the saved prefix before applying later events. The report and its ordered fills publish together | `runFrozenExperiment` |
| Paired stress tests | Replays explicit fee, latency, depth, and size assumptions against one baseline, then saves each scenario with its own spec and outcome IDs | `runArbitrageStress`, Evidence → Stress test |
| UI | `/arbitrage` loads spreads and run evidence when their respective panels are selected | `apps/web/src/components/arbitrage-lab.tsx` |

## Usage

The capture endpoint accepts a spot symbol, a derivative instrument ID, or both.

```sh
curl -X POST http://127.0.0.1:3000/api/arbitrage/capture \
  -H 'Content-Type: application/json' -H 'Origin: http://127.0.0.1:3000' \
  -d '{"spotSymbol":"BTC/USDT","derivativeInstrumentId":"okx:perpetual:BTC-USDT-SWAP","maxEvents":60,"maxDurationMs":30000}'
```

Import a previously recorded file:

```sh
curl -X POST http://127.0.0.1:3000/api/arbitrage/datasets \
  -H 'Content-Type: application/json' -H 'Origin: http://127.0.0.1:3000' \
  -d '{"events":[ ... ]}'
```

Publish a rule version (the response returns its content hash), freeze an experiment against a dataset, then run it:

```sh
curl -X POST http://127.0.0.1:3000/api/arbitrage/experiments -H 'Content-Type: application/json' -H 'Origin: http://127.0.0.1:3000' -d @experiment.json
curl -X POST http://127.0.0.1:3000/api/arbitrage/runs -H 'Content-Type: application/json' -H 'Origin: http://127.0.0.1:3000' -d '{"specId":"sha256:…"}'
```

`experiment.json` declares `hypothesis`, `datasetId`, `instrumentKeys`, `legs`, `policy`, `execution`, `capital`, `terminalPolicy`, `falsification` and `evidence`. The optional `sample` uses inclusive `startAt` and `endAt` receive times in epoch milliseconds. Use `null` or omit it for the full dataset. Freeze rejects windows without events, missing parent specs and invalid order terms before it saves the spec.

### MCP workflow

1. Use `capture_arbitrage_dataset` with a public spot symbol or derivative instrument ID. For historical evidence, use `import_arbitrage_dataset` with recorded `MarketEvent` rows and publish their rule versions with `publish_arbitrage_instrument`. Retain the returned dataset ID and rule hashes.
2. Use `get_arbitrage_dataset` to verify the evidence and inspect coverage. Use `list_arbitrage_instruments` with an `instrument_key` and `version` or `content_hash` to retrieve the exact rule. Quote collection provides prices and can leave size, funding settlements and other evidence unavailable.
3. Use `freeze_arbitrage_experiment` with the dataset and instrument keys. MCP accepts `sample: { start_at, end_at }` and `sample: { startAt, endAt }`. The returned spec records the selected window and exact rule hashes. `get_arbitrage_experiment` retrieves a saved spec by ID.
4. Start `run_arbitrage_experiment` with `spec_id`. With `stop_after_events`, the tool returns `status: "paused"`, `runId`, `eventCursor`, and the action to resume. Use `resume: true` with the same `spec_id`. Repeating resume after publication returns the existing report.
5. Read `get_arbitrage_run` with `include_fills: true` for ordered fills, including price, quantity, fee and the source event ID for observed execution. Modelled terminal closes are marked as remediation. Pass `fills.nextCursor` as `fill_cursor` to continue. Historical reports without stored fills return `items: null`. A recorded run with zero fills returns `items: []`.

Application failures preserve the error code and next action in the MCP response. The SDK rejects invalid input shapes before calling the tool.

### Paired stress tests

Run the frozen baseline and open **Evidence → Stress test**. To reopen a completed baseline or scenario from **Experiments**, select **View saved evidence**. Give the scenario a label and change at least one assumption. Each scenario keeps the baseline's event dataset, sample window, rule hashes, capital, terminal policy, and falsification conditions. An identical request reuses its saved scenario identity and first publication time.

```sh
curl -X POST http://127.0.0.1:3000/api/arbitrage/stress \
  -H 'Content-Type: application/json' -H 'Origin: http://127.0.0.1:3000' \
  -d '{"specId":"<baseline spec ID>","scenario":{"label":"Higher fees and thinner book","takerFeeRate":"0.0015","bookLiquidityFraction":"0.25"}}'
```

`makerFeeRate` and `takerFeeRate` are absolute decimal fractions of notional. `orderDelayMs` is an absolute submit delay in milliseconds. `sizeMultiplier` scales every leg in its native units and the resulting sizes must satisfy each venue's lot rules. Setting `bookLiquidityFraction` in `[0, 1]` lets aggressive orders share that fraction of the recorded depth at each price. Only increases in observed size replenish available depth at an existing price, even at fraction `1`. Leaving the field empty inherits the baseline's snapshot behavior. Resting maker queues and last-mark terminal closes keep their declared execution rules.

Capacity and depth scenarios require size evidence for the affected legs inside the frozen sample. Capacity on a post-only leg requires recorded trades. The comparison gives a net PnL difference only when both runs finish with comparable, reconciled PnL in the same currency. Each summary shows the filled and requested native quantities per leg and the residual base-unit exposure per underlying alongside PnL.

`GET /api/arbitrage/stress?specId=<spec ID>` and `get_arbitrage_stress` return the newest 20 scenarios by default. A child spec ID also returns its exact saved scenario in `selectedScenario`, including results outside the current page. In MCP, use `limit` and pass `nextCursor` as `cursor` to continue. `run_arbitrage_stress` takes `spec_id` and snake_case scenario fields. Saved comparisons remain readable after a build change. Running new scenarios requires the recorded build or a new baseline frozen on the current build.

## Binding rules

- **Event visibility is local receive time.** A rule effective at 10:00, published at 10:02 and received at 10:03 is invisible before 10:03. `visiblePrefix` and the engine both key on `observedAt`.
- **Recorded liquidity.** Book and trade fills share the available quantity across orders. Quote-only market fills use the observed ask for buys and bid for sells. Valuation can use a recorded mark or index. A modeled terminal close requires a recorded mark. Opportunity rows pair books received within 30 seconds and expose both receive times.
- **Maker execution price.** A qualifying public trade supplies evidence and bounds the fill quantity. Each resting order fills at its own limit. The fill links to the trade event, and fees, PnL and markout use the resting price.
- **Lot rules are instrument rules.** Before matching, the engine rejects a leg below `minimumQuantity` or off `quantityStep` and rounds partial fills down to the venue's quantity step.
- **No atomicity assumption.** Each leg fills independently. Per-underlying risk reports the gross filled exposure, absolute net filled exposure and worst exposure if working orders fill. The order-risk limit includes working orders when configured. Naked time measures how long filled positions are unhedged. Opposing fills at the same timestamp create zero elapsed naked time.
- **Accounts are separate.** An underfunded account buys only what its own cash covers; another account's profit or balance is never transferred.
- **Currencies are separate.** USDT, USDC, USD1 and USD are never merged. Multi-currency capital needs an observed FX input, and mixed-settlement reports have `netPnl: null`.
- **Recorded funding only.** Post each recorded funding settlement when its event is received. Evaluate eligibility against the position held before `settlementTime` and use a mark or index visible at settlement. Missing funding evidence leaves funding falsification unavailable even if the posted ledger subtotal is zero. `assumed` funding is rejected at freeze time.
- **Fixtures never substitute.** `test-fixture` provenance is accepted for flow tests only; a mixed fixture/public dataset is refused, and a public read failure fails the capture.
- **Dataset quality gates execution.** Imports can retain a quality report for inspection. An invalid dataset cannot back an opportunity or frozen run. Freeze selects the rule visible at the sample start, and later runs resolve that exact rule hash.
- **Implementation drift is detected.** `arbitrageImplementationHash()` walks all compiled JS under `@newbeing/core/dist` and `@newbeing/application/dist`, so a change in the event engine, matching model or normalization invalidates a frozen spec rather than silently reproducing a different number. The existing spot `researchImplementationHash()` and historical research results are unchanged.
- **Replay stays authoritative.** Arbitrage routes and MCP tools refuse while a frozen Replay owns the workspace.

## Model limits

- Queue models are declared assumptions. Fewer fills is not automatically more conservative; `depth-share` and `queue-position` can produce different fill sets from the same events, and the report exposes which model ran.
- Derivative margin is a local input, not an exchange liquidation engine. Liquidation safety is **not modelled**: `margin: null` in a report means the input was absent, and a local shortfall is a warning, not proof a real account would survive.
- With `official-settlement`, a report with open positions awaiting a recorded settlement reports `awaiting-settlement` and identifies the affected instruments.
- Funding evidence is scoped to the applied sample and the relevant derivative positions. Historical reports retain their original evidence and risk fields.
- Options and inverse contracts are not modelled by this engine.
- Markout is a diagnostic. It never changes the reconciled result.
- Run lists carry summaries. Retrieve a saved report with `GET /api/arbitrage/runs?runId=…` or the `get_arbitrage_run` MCP tool.

## Tests

```sh
pnpm --filter @newbeing/core exec vitest run tests/arbitrage.test.ts
pnpm --filter @newbeing/storage exec vitest run tests/events.test.ts
pnpm --filter @newbeing/application exec vitest run tests/arbitrage.test.ts tests/capture.test.ts
pnpm mcp:smoke
```
