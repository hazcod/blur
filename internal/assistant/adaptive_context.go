package assistant

import (
	"context"

	"github.com/hazcod/blur/internal/model"
)

// prepareMemoryInput first retains the existing conservative admission path.
// Providers with an independent byte limit and native request-token counting
// can then spend otherwise unused token capacity on additional evidence. Every
// candidate is counted with the actual schema/guidance before it is selected.
func prepareMemoryInput(ctx context.Context, counter TokenCounter, inputBudget, attempts int, pack func(int, int) (memoryContext, error)) (memoryContext, int, error) {
	byteBudget := inputBudget
	var current memoryContext
	var tokens int
	for attempt := 0; ; attempt++ {
		packed, err := pack(byteBudget, 0)
		if err != nil {
			if attempt > 0 {
				return memoryContext{}, 0, ErrTokenBudget
			}
			return memoryContext{}, 0, err
		}
		count, err := countMemoryInput(ctx, counter, packed.PackedContext, inputBudget)
		if err != nil {
			return memoryContext{}, 0, err
		}
		if count < 0 {
			return memoryContext{}, 0, ErrTokenBudget
		}
		if count <= inputBudget {
			current, tokens = packed, count
			break
		}
		if attempt >= attempts || count-inputBudget >= byteBudget {
			return memoryContext{}, 0, ErrTokenBudget
		}
		byteBudget -= count - inputBudget
	}
	adaptive, ok := counter.(interface{ MemoryInputByteLimit() int })
	if !ok || current.Omitted == 0 && current.Truncated == 0 {
		return current, tokens, nil
	}
	limit := adaptive.MemoryInputByteLimit()
	if limit <= byteBudget || limit > model.MaxRequestBytes {
		return current, tokens, nil
	}
	// Four probes bound tokenizer work even when the source is enormous. The
	// best already-admitted request is retained if an optional probe fails.
	low, high := byteBudget, limit
	for attempt := 0; attempt < 4 && low < high; attempt++ {
		if err := ctx.Err(); err != nil {
			return memoryContext{}, 0, err
		}
		mid := low + (high-low+1)/2
		candidate, err := pack(mid, mid)
		if err != nil {
			high = mid - 1
			continue
		}
		if candidate.InputBytes <= current.InputBytes && candidate.Omitted >= current.Omitted && candidate.Truncated >= current.Truncated {
			break
		}
		count, err := countMemoryInput(ctx, counter, candidate.PackedContext, inputBudget)
		if err != nil {
			if ctx.Err() != nil {
				return memoryContext{}, 0, ctx.Err()
			}
			return current, tokens, nil
		}
		if count < 0 {
			return current, tokens, nil
		}
		if count <= inputBudget {
			current, tokens, low = candidate, count, mid
			if current.Omitted == 0 && current.Truncated == 0 {
				break
			}
		} else {
			high = mid - 1
		}
	}
	return current, tokens, nil
}

func countMemoryInput(ctx context.Context, counter TokenCounter, packed PackedContext, budget int) (int, error) {
	if bounded, ok := counter.(memoryInputBudgetCounter); ok {
		return bounded.CountMemoryInputTokensWithinBudget(ctx, packed.System, packed.User, budget)
	}
	if exact, ok := counter.(interface {
		CountMemoryInputTokens(context.Context, string, string) (int, error)
	}); ok {
		return exact.CountMemoryInputTokens(ctx, packed.System, packed.User)
	}
	return counter.CountInputTokens(ctx, packed.System, packed.User)
}
