package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/theimaginaryfoundation/what-iff/internal/agent/provider"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
)

// Replay the exact same saved text twice. Only the live audience changes between
// replies, so neither the earlier permission nor the chat handle can grant access.
func TestBuild_RechecksMemoryAndSummaryVisibilityOnEveryReplay(t *testing.T) {
	t.Parallel()
	chat := &models.Chat{ID: uuid.New(), UserID: uuid.New(), PersonalityID: uuid.New()}
	audience := &models.MemoryAudience{UserID: chat.UserID, PersonalityID: chat.PersonalityID, Visibility: models.MemoryVisibilityRestricted, AllowedChatIDs: []uuid.UUID{chat.ID}}
	fact := &models.Memory{ID: uuid.New(), Scope: "User", Audience: audience}
	summary := &models.Memory{ID: uuid.New(), Level: models.MemoryLevelSummary, ChatID: uuid.New(), ChatName: "Private source", Content: "Old summary", Audience: audience}
	snippet := summaryContextItem(summary, 100, time.Now())
	require.Equal(t, &summary.ID, snippet.MemoryID)
	history := []*models.ChatMessage{
		{ID: uuid.New(), Origin: models.MessageOriginUser, Message: "Earlier question", AdditionalContext: []models.AdditionalContextItem{memoryItem(&fact.ID, "Old fact"), snippet}},
		{ID: uuid.New(), Origin: models.MessageOriginAssistant, Message: "Earlier reply", ToolCalls: []*models.ToolCall{
			{ToolName: "find_context", ToolOutput: `{"mode":"search","memories":["Raw copy"],"chunks":[{"source_type":"summary","text":"Raw summary"}]}`},
			{ToolName: "update_memory", ToolOutput: `{"before":"Before edit","content":"After edit"}`},
		}},
	}
	// The retry includes the same fact again. A single batch covers both copies
	// and the summary, and each new build requests the current rules again.
	builder := testBuilderWithLookup(t, history, func(_ context.Context, userID, onlyChatID uuid.UUID, memoryIDs []uuid.UUID) ([]*models.Memory, error) {
		require.Equal(t, chat.UserID, userID)
		require.Equal(t, uuid.Nil, onlyChatID)
		require.ElementsMatch(t, []uuid.UUID{fact.ID, summary.ID}, memoryIDs)
		return []*models.Memory{fact, summary}, nil
	})
	retry := &models.ChatMessage{ID: uuid.New(), AdditionalContext: []models.AdditionalContextItem{memoryItem(&fact.ID, "Old fact")}}
	request := messageContextBuildRequest{UserID: chat.UserID, Chat: chat, CurrentMessage: retry, UserPrompt: "Now"}
	before, err := builder.build(context.Background(), request)
	require.NoError(t, err)
	require.Contains(t, segmentText(before, provider.SegmentKindMemoryContext), "Old fact")
	require.Contains(t, segmentText(before, provider.SegmentKindRetrievedContext), "Old summary")
	require.Len(t, before.MemoryRefs, 1)
	require.Len(t, before.LoadedContext, 1)

	// Unverified DM access grants nothing, including through the raw tool outputs
	// and the structured records that the checkpoint audit would otherwise receive.
	audience.Visibility = models.MemoryVisibilityPrivate
	after, err := builder.build(context.Background(), request)
	require.NoError(t, err)
	require.Empty(t, segmentText(after, provider.SegmentKindMemoryContext))
	require.Empty(t, segmentText(after, provider.SegmentKindRetrievedContext))
	require.Empty(t, segmentText(after, provider.SegmentKindToolResult))
	require.Empty(t, after.MemoryRefs)
	require.Empty(t, after.LoadedContext)
	require.Equal(t, "Old fact", history[0].AdditionalContext[0].Content, "the original message stays intact")
}

// In an ordinary chat, a memory archived since an earlier turn loaded it is not replayed from that
// turn (ADR 0x036); active memories and unrelated context still are.
func TestBuild_OrdinaryChatDropsReplayedMemoriesNoLongerActive(t *testing.T) {
	t.Parallel()
	activeID, archivedID := uuid.New(), uuid.New()
	history := []*models.ChatMessage{{
		ID: uuid.New(), Origin: models.MessageOriginUser, Message: "earlier question",
		AdditionalContext: []models.AdditionalContextItem{
			memoryItem(&activeID, "Prefers dark mode"),
			memoryItem(&archivedID, "Lives in Berlin"),
			memoryItem(nil, "A legacy memory line without an id"),
			{Type: models.AdditionalContextTypeUserName, Content: "The user's name is Ada"},
		},
	}}
	b := testBuilderWithLookup(t, history, nil)
	var asked []uuid.UUID
	b.replayMemoryLookup = func(_ context.Context, _, _ uuid.UUID, ids []uuid.UUID) ([]*models.Memory, error) {
		asked = ids
		return []*models.Memory{{ID: activeID, Scope: "User"}}, nil
	}

	chat := &models.Chat{ID: uuid.New(), SystemPrompt: "p"}
	mc, err := b.build(context.Background(), messageContextBuildRequest{UserID: uuid.New(), Chat: chat, UserPrompt: "now"})
	require.NoError(t, err)

	mem := segmentText(mc, provider.SegmentKindMemoryContext)
	require.Contains(t, mem, "Prefers dark mode")
	require.NotContains(t, mem, "Lives in Berlin", "an archived memory is not replayed")
	require.NotContains(t, mem, "legacy memory line", "a line without a source cannot be verified")
	require.Contains(t, mem, "Ada")
	require.ElementsMatch(t, []uuid.UUID{activeID, archivedID}, asked, "one lookup covers every persisted id")
	for _, ref := range mc.MemoryRefs {
		require.NotEqual(t, archivedID.String(), ref.MemoryID)
	}
}

// A database failure skips the unverifiable copy while the new turn continues.
func TestBuild_OrdinaryChatSkipsReplayWhenTheLookupFails(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	history := []*models.ChatMessage{{ID: uuid.New(), Origin: models.MessageOriginUser, Message: "q",
		AdditionalContext: []models.AdditionalContextItem{memoryItem(&id, "Some memory")}}}
	b := testBuilderWithLookup(t, history, nil)
	b.replayMemoryLookup = func(context.Context, uuid.UUID, uuid.UUID, []uuid.UUID) ([]*models.Memory, error) {
		return nil, errors.New("db down")
	}
	mc, err := b.build(context.Background(), messageContextBuildRequest{UserID: uuid.New(), Chat: &models.Chat{ID: uuid.New()}, UserPrompt: "now"})
	require.NoError(t, err)
	require.NotContains(t, segmentText(mc, provider.SegmentKindMemoryContext), "Some memory")
}
