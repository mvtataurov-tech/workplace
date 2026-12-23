package agent

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// --- AGENT-SEC-07: защита от злоупотреблений --------------------------------------

func TestUsageGuard_TokenLimit(t *testing.T) {
	g := NewUsageGuard(1000, 0)
	assert.False(t, g.Exceeded())

	g.Add(600, 300)
	assert.False(t, g.Exceeded()) // 900 < 1000

	g.Add(50, 60)
	assert.True(t, g.Exceeded()) // 1010 >= 1000

	snap := g.Snapshot()
	assert.Equal(t, 650, snap.PromptTokens)
	assert.Equal(t, 360, snap.CompletionTokens)
	assert.Equal(t, 1010, snap.TotalTokens)
}

func TestUsageGuard_CostLimit(t *testing.T) {
	g := NewUsageGuard(0, 0.5)
	g.AddCost(0.3)
	assert.False(t, g.Exceeded())
	g.AddCost(0.25)
	assert.True(t, g.Exceeded()) // 0.55 >= 0.5
	assert.InDelta(t, 0.55, g.Snapshot().CostUSD, 1e-9)
}

func TestUsageGuard_NoLimits(t *testing.T) {
	g := NewUsageGuard(0, 0)
	g.Add(1<<20, 1<<20)
	assert.False(t, g.Exceeded())
	assert.Equal(t, 1<<20, g.MaxTokens()-1<<20+1<<20) // sanity: MaxTokens == 0
}

func TestUsageGuard_NegativeTokensIgnored(t *testing.T) {
	g := NewUsageGuard(100, 0)
	g.Add(-5, -5)
	snap := g.Snapshot()
	assert.Zero(t, snap.TotalTokens)
}
