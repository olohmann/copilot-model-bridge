package copilot

import (
	"context"

	"github.com/olohmann/copilot-model-bridge/internal/metrics"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
)

// nanoPerAIU converts Copilot's nano AI units to AI units.
const nanoPerAIU = 1e9

// RecordUsage meters one completion's usage in Prometheus and in the
// request's activity record. Call it once per reported usage.
func RecordUsage(ctx context.Context, model string, u *Usage) {
	if u == nil {
		return
	}
	aiu := u.NanoAIU / nanoPerAIU
	metrics.RecordUsage(model, u.InputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.OutputTokens, u.ReasoningTokens, aiu)
	observe.From(ctx).AddUsage(observe.Usage{
		InputTokens:      u.InputTokens,
		OutputTokens:     u.OutputTokens,
		CacheReadTokens:  u.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens,
		ReasoningTokens:  u.ReasoningTokens,
		Cost:             aiu,
	})
}
