package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseTaskStatus(t *testing.T) {
	for in, want := range map[string]TaskStatus{
		"draft": TaskDraft, "In_Progress": TaskInProgress, "in-progress": TaskInProgress,
		" in progress ": TaskInProgress, "DONE": TaskDone,
	} {
		got, err := ParseTaskStatus(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	_, err := ParseTaskStatus("approved")
	assert.Error(t, err)
}

func TestFeatureStoryValidate(t *testing.T) {
	assert.NoError(t, (&Feature{ID: "f", Title: "t"}).Validate())
	assert.Error(t, (&Feature{Title: "t"}).Validate())
	assert.Error(t, (&Feature{ID: "f"}).Validate())
	assert.Error(t, (&Feature{ID: "f", Title: "t", Status: "x"}).Validate())

	assert.NoError(t, (&Story{ID: "s", ParentID: "f", Title: "t", Priority: PriorityHigh}).Validate())
	assert.Error(t, (&Story{ID: "s", Title: "t"}).Validate(), "без родителя")
	assert.Error(t, (&Story{ID: "s", ParentID: "f", Title: "t", Priority: "urgent"}).Validate())
}

func TestBuildTaskTree(t *testing.T) {
	tree, orphans := BuildTaskTree("epic_001", "E",
		[]*Feature{{ID: "b", Title: "B"}, {ID: "a", Title: "A"}},
		[]*Story{
			{ID: "s2", ParentID: "a", Status: TaskDone},
			{ID: "s1", ParentID: "a", Status: TaskInProgress},
			{ID: "x", ParentID: "ghost"},
		})

	require.Len(t, tree.Features, 2)
	assert.Equal(t, "a", tree.Features[0].ID)
	assert.Equal(t, "s1", tree.Features[0].Stories[0].ID)
	assert.Equal(t, TaskInProgress, tree.Features[0].EffectiveStatus())
	assert.Equal(t, TaskDraft, tree.Features[1].EffectiveStatus())
	require.Len(t, orphans, 1)
	assert.Equal(t, "x", orphans[0].ID)
}

func TestBranchForStory(t *testing.T) {
	assert.Equal(t, "feature/story_001", BranchForStory("story_001"))
}
