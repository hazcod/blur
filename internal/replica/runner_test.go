package replica

import (
	"context"
	"errors"
	"testing"

	"github.com/hazcod/blur/internal/testdir"
)

func TestRunnerRemembersWhetherTheLastPassFailed(t *testing.T) {
	ctx := context.Background()
	d := newDevice(t, testdir.Private(t), testKey(t, "runner status"))
	healthy := d.w.Resolve
	var failure error
	d.w.Resolve = func(ctx context.Context) (Target, error) {
		if failure != nil {
			return Target{}, failure
		}
		return healthy(ctx)
	}
	var absent *Runner
	runner := &Runner{Writer: d.w}
	if absent.LastPassFailed() || runner.LastPassFailed() {
		t.Fatal("failure reported before any pass")
	}
	for _, step := range []struct {
		err    error
		failed bool
	}{{errors.New("disk"), true}, {nil, false}, {ErrFolderNotReady, false}} {
		for _, pass := range []func(){func() { _, _ = runner.Sync(ctx) }, func() { _ = runner.FlushNow(ctx) }} {
			failure = step.err
			pass()
			if runner.LastPassFailed() != step.failed {
				t.Fatalf("after %v: failed = %t", step.err, runner.LastPassFailed())
			}
		}
	}
}
