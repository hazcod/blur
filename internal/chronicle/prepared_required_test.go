package chronicle

import (
	"context"
	"errors"
	"testing"

	"github.com/hazcod/blur/internal/power"
)

type unpreparedGenerationRepo struct {
	base   *workerRepo
	writes int
}

func (r *unpreparedGenerationRepo) GetChronicle(ctx context.Context, id string) (Summary, bool, error) {
	return r.base.GetChronicle(ctx, id)
}

func (r *unpreparedGenerationRepo) BeginChronicleGeneration(_ context.Context, hour string) (GenerationReceipt, error) {
	return GenerationReceipt{HourID: hour}, nil
}
func (r *unpreparedGenerationRepo) PutChronicleGeneration(_ context.Context, _ Summary, _ GenerationReceipt) error {
	r.writes++
	return nil
}

func TestWorkerRejectsUnpreparedGenerationRepository(t *testing.T) {
	repo := &unpreparedGenerationRepo{base: &workerRepo{rows: map[string]Summary{}}}
	gen := &workerModel{count: 10}
	w := NewWorker(repo, &workerPolicy{value: performance()}, gen, WorkerConfig{Enabled: true, Provider: power.LocalProvider})
	defer w.Close()
	if err := w.Process(context.Background(), workerHour(t)); !errors.Is(err, ErrWorkerUnavailable) {
		t.Fatalf("unprepared repository error = %v", err)
	}
	if gen.callCount() != 0 || repo.writes != 0 {
		t.Fatal("unprepared repository reached generation or publication")
	}
}
