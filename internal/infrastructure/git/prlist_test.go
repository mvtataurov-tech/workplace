package git

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParsePRListJSON(t *testing.T) {
	data := []byte(`[
		{"headRefName": "feature/story_001", "state": "OPEN"},
		{"headRefName": "feature/story_002", "state": "MERGED"},
		{"headRefName": "feature/story_003", "state": "CLOSED"}
	]`)

	states, err := parsePRListJSON(data)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"feature/story_001": "OPEN",
		"feature/story_002": "MERGED",
		"feature/story_003": "CLOSED",
	}, states)
}

func TestParsePRListJSONEmptyAndBroken(t *testing.T) {
	states, err := parsePRListJSON([]byte(`[]`))
	require.NoError(t, err)
	assert.Empty(t, states)

	_, err = parsePRListJSON([]byte(`не json`))
	require.Error(t, err)
}
