package mcp

import (
	"context"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/SwufeFox/newBeing/desktop/internal/workstation"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type alphaRunRequest struct {
	ID string `json:"run_id"`
}

func registerAlpha(server *sdk.Server, s workstation.Service) {
	add(server, "import_alpha_dataset", "Freeze a local point-in-time AlphaLab panel with recorded opening prices and provenance.", false, false,
		func(ctx context.Context, in struct {
			Dataset engine.AlphaDataset `json:"dataset"`
		}) (record, error) {
			dataset, err := s.SaveAlphaDataset(ctx, in.Dataset)
			return record{"dataset": dataset}, err
		})
	add(server, "capture_alpha_daily", "Freeze completed public daily candles for distinct pairs sharing one quote currency on one exchange.", false, true,
		func(ctx context.Context, in model.AlphaCapture) (record, error) {
			dataset, err := s.CaptureAlphaDaily(ctx, in)
			return record{"dataset": dataset}, err
		})
	add(server, "list_alpha_datasets", "List frozen AlphaLab panels and their source, currency and session bounds.", true, false,
		func(ctx context.Context, _ struct{}) (record, error) {
			datasets, err := s.DB.AlphaDatasets(ctx)
			return record{"datasets": datasets}, err
		})
	add(server, "run_alpha", "Simulate a bounded cross-asset factor on a frozen AlphaLab panel and save the local results. Signals rebalance at the next recorded open.", false, false,
		func(ctx context.Context, in engine.AlphaInput) (record, error) {
			review, err := s.RunAlpha(ctx, in)
			return record{"review": review}, err
		})
	add(server, "list_alpha_runs", "List saved AlphaLab simulations with their inputs and metrics.", true, false,
		func(ctx context.Context, _ struct{}) (record, error) {
			runs, err := s.DB.AlphaRuns(ctx)
			return record{"runs": runs}, err
		})
	add(server, "get_alpha_run", "Read a verified AlphaLab simulation and its local screening results.", true, false,
		func(ctx context.Context, in alphaRunRequest) (record, error) {
			review, err := s.ReviewAlpha(ctx, in.ID)
			return record{"review": review}, err
		})
	add(server, "compare_alpha_pnl", "Compare a saved daily PnL series with a supplied daily reference on matching ISO session dates.", true, false,
		func(ctx context.Context, in struct {
			alphaRunRequest
			Reference []engine.AlphaPnL `json:"reference"`
		}) (record, error) {
			run, err := s.DB.AlphaRun(ctx, in.ID)
			if err != nil {
				return nil, err
			}
			comparison, err := engine.CompareAlphaPnL(run, in.Reference)
			if err != nil {
				return nil, err
			}
			return record{"comparison": comparison}, s.DB.LiveAllowed(ctx)
		})
	add(server, "admit_alpha", "Record a passing local candidate and its research hypothesis in the AlphaLab factor pool, subject to PnL correlation checks.", false, false,
		func(ctx context.Context, in struct {
			alphaRunRequest
			Hypothesis string `json:"hypothesis"`
		}) (record, error) {
			entry, err := s.AdmitAlpha(ctx, in.ID, in.Hypothesis)
			return record{"entry": entry}, err
		})
	add(server, "list_alpha_pool", "Read locally admitted AlphaLab factors and manually recorded feedback.", true, false,
		func(ctx context.Context, _ struct{}) (record, error) {
			entries, err := s.DB.AlphaPool(ctx)
			return record{"entries": entries}, err
		})
	add(server, "record_alpha_feedback", "Append manual feedback to an admitted candidate in the local AlphaLab factor pool.", false, false,
		func(ctx context.Context, in struct {
			alphaRunRequest
			Feedback model.AlphaFeedback `json:"feedback"`
		}) (record, error) {
			entry, err := s.DB.RecordAlphaFeedback(ctx, in.ID, in.Feedback)
			return record{"entry": entry}, err
		})
}
