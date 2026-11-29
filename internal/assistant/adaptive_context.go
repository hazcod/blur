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
	var baselineErr error
	hasBaseline := false
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return memoryContext{}, 0, err
		}
		packed, err := pack(byteBudget, 0)
		if err != nil {
			if ctx.Err() != nil {
				return memoryContext{}, 0, ctx.Err()
			}
			if attempt > 0 {
				baselineErr = ErrTokenBudget
			} else {
				baselineErr = err
			}
			break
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
			hasBaseline = true
			break
		}
		if attempt >= attempts || count-inputBudget >= byteBudget {
			baselineErr = ErrTokenBudget
			break
		}
		byteBudget -= count - inputBudget
	}
	adaptive, ok := counter.(interface{ MemoryInputByteLimit() int })
	if !ok || hasBaseline && current.Omitted == 0 && current.Truncated == 0 {
		if !hasBaseline {
			return memoryContext{}, 0, baselineErr
		}
		return current, tokens, nil
	}
	limit := adaptive.MemoryInputByteLimit()
	if limit <= byteBudget || limit > model.MaxRequestBytes {
		if !hasBaseline {
			return memoryContext{}, 0, baselineErr
		}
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
			if hasBaseline {
				high = mid - 1
			} else {
				low = mid
			}
			continue
		}
		if hasBaseline && candidate.InputBytes <= current.InputBytes && candidate.Omitted >= current.Omitted && candidate.Truncated >= current.Truncated {
			break
		}
		count, err := countMemoryInput(ctx, counter, candidate.PackedContext, inputBudget)
		if err != nil {
			if ctx.Err() != nil {
				return memoryContext{}, 0, ctx.Err()
			}
			if !hasBaseline {
				return memoryContext{}, 0, err
			}
			return current, tokens, nil
		}
		if count < 0 {
			if !hasBaseline {
				return memoryContext{}, 0, ErrTokenBudget
			}
			return current, tokens, nil
		}
		if count <= inputBudget {
			current, tokens, low = candidate, count, mid
			hasBaseline = true
			if current.Omitted == 0 && current.Truncated == 0 {
				break
			}
		} else {
			if !hasBaseline {
				baselineErr = ErrTokenBudget
			}
			high = mid - 1
		}
	}
	if err := ctx.Err(); err != nil {
		return memoryContext{}, 0, err
	}
	if !hasBaseline {
		return memoryContext{}, 0, baselineErr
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

// prepareGeneralInput preserves the current question and, when the selected
// provider advertises independent tokenizer and wire limits, can retain more
// already-authorized general conversation and writing rules.
func prepareGeneralInput(ctx context.Context, counter TokenCounter, inputBudget int, ruleCount int, pack func(int) (generalContext, error)) (generalContext, int, error) {
	byteBudget := inputBudget
	var current generalContext
	var tokens int
	var baselineErr error
	hasBaseline := false
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return generalContext{}, 0, err
		}
		packed, err := pack(byteBudget)
		if err != nil {
			if ctx.Err() != nil {
				return generalContext{}, 0, ctx.Err()
			}
			if attempt > 0 {
				baselineErr = ErrTokenBudget
			} else {
				baselineErr = err
			}
			break
		}
		count, err := counter.CountInputTokens(ctx, packed.System, packed.User)
		if err != nil {
			return generalContext{}, 0, err
		}
		if count < 0 {
			return generalContext{}, 0, ErrTokenBudget
		}
		if count <= inputBudget {
			current, tokens, hasBaseline = packed, count, true
			break
		}
		if attempt >= 4 || count-inputBudget >= byteBudget {
			baselineErr = ErrTokenBudget
			break
		}
		byteBudget -= count - inputBudget
	}
	adaptive, ok := counter.(interface{ MemoryInputByteLimit() int })
	if !ok || hasBaseline && current.Omitted == 0 && current.Truncated == 0 && len(current.Rules) == ruleCount {
		if !hasBaseline {
			return generalContext{}, 0, baselineErr
		}
		return current, tokens, nil
	}
	limit := adaptive.MemoryInputByteLimit()
	if limit <= byteBudget || limit > model.MaxRequestBytes {
		if !hasBaseline {
			return generalContext{}, 0, baselineErr
		}
		return current, tokens, nil
	}
	low, high := byteBudget, limit
	for attempt := 0; attempt < 4 && low < high; attempt++ {
		if err := ctx.Err(); err != nil {
			return generalContext{}, 0, err
		}
		mid := low + (high-low+1)/2
		candidate, err := pack(mid)
		if err != nil {
			if hasBaseline {
				high = mid - 1
			} else {
				low = mid
			}
			continue
		}
		if hasBaseline && len(candidate.System)+len(candidate.User) <= len(current.System)+len(current.User) && candidate.Omitted >= current.Omitted && candidate.Truncated >= current.Truncated && len(candidate.Rules) <= len(current.Rules) {
			break
		}
		count, err := counter.CountInputTokens(ctx, candidate.System, candidate.User)
		if err != nil {
			if ctx.Err() != nil {
				return generalContext{}, 0, ctx.Err()
			}
			if !hasBaseline {
				return generalContext{}, 0, err
			}
			return current, tokens, nil
		}
		if count < 0 {
			if !hasBaseline {
				return generalContext{}, 0, ErrTokenBudget
			}
			return current, tokens, nil
		}
		if count <= inputBudget {
			current, tokens, low, hasBaseline = candidate, count, mid, true
			if current.Omitted == 0 && current.Truncated == 0 && len(current.Rules) == ruleCount {
				break
			}
		} else {
			if !hasBaseline {
				baselineErr = ErrTokenBudget
			}
			high = mid - 1
		}
	}
	if err := ctx.Err(); err != nil {
		return generalContext{}, 0, err
	}
	if !hasBaseline {
		return generalContext{}, 0, baselineErr
	}
	return current, tokens, nil
}
