package workstation

import (
	"context"
	"io"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/SwufeFox/newBeing/desktop/internal/store"
	"github.com/shopspring/decimal"
)

// ResearchGate bounds the number of expensive research operations in flight.
// A nil gate leaves admission unlimited.
type ResearchGate struct {
	slots chan struct{}
}

func NewResearchGate(workers int) *ResearchGate {
	return &ResearchGate{slots: make(chan struct{}, max(1, workers))}
}

func (g *ResearchGate) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if g == nil {
		return nil
	}
	select {
	case g.slots <- struct{}{}:
		if err := ctx.Err(); err != nil {
			g.release()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	default:
		return model.ErrResearchBusy
	}
}

func (g *ResearchGate) release() {
	if g != nil {
		<-g.slots
	}
}

type researchReader struct {
	ctx context.Context
	io.Reader
}

func (r researchReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func (s Service) CaptureArb(ctx context.Context, in model.CaptureInput) (model.CaptureResult, error) {
	if err := s.Research.acquire(ctx); err != nil {
		return model.CaptureResult{}, err
	}
	defer s.Research.release()
	return s.captureArb(ctx, in)
}

func (s Service) RunArb(ctx context.Context, id string, options model.ArbRunOptions) (model.ArbRun, error) {
	if err := s.Research.acquire(ctx); err != nil {
		return model.ArbRun{}, err
	}
	defer s.Research.release()
	return s.DB.RunArb(ctx, id, options)
}

func (s Service) RunArbStress(ctx context.Context, id string, input engine.ArbStress) (model.ArbStressResult, error) {
	if err := s.Research.acquire(ctx); err != nil {
		return model.ArbStressResult{}, err
	}
	defer s.Research.release()
	return s.DB.RunArbStress(ctx, id, input)
}

func (s Service) ArbOpportunities(ctx context.Context, id string, buy, sell *decimal.Decimal) (model.OpportunityReport, error) {
	if err := s.Research.acquire(ctx); err != nil {
		return model.OpportunityReport{}, err
	}
	defer s.Research.release()
	return s.DB.RecordedOpportunities(ctx, id, buy, sell)
}

func (s Service) FreezeArb(ctx context.Context, draft engine.ArbDraft) (engine.ArbSpec, error) {
	if err := s.Research.acquire(ctx); err != nil {
		return engine.ArbSpec{}, err
	}
	defer s.Research.release()
	return s.DB.FreezeArb(ctx, draft)
}

func (s Service) ImportArbDataset(ctx context.Context, source io.Reader) (model.ArbDataset, error) {
	if err := s.Research.acquire(ctx); err != nil {
		return model.ArbDataset{}, err
	}
	defer s.Research.release()
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return model.ArbDataset{}, err
	}
	events, rules, err := store.DecodeArbEvidence(researchReader{ctx, source})
	if ctx.Err() != nil {
		return model.ArbDataset{}, ctx.Err()
	}
	if err != nil {
		return model.ArbDataset{}, err
	}
	return s.DB.SaveArbEvidence(ctx, events, rules)
}
