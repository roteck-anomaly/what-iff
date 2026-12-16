package agent

import (
	"context"

	"github.com/google/uuid"
	"github.com/theimaginaryfoundation/what-iff/internal/agent/tools"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
	"go.uber.org/zap"
)

// replayMemoryLookup returns the current permissions for active memories owned by
// the requesting account. A nonzero onlyChatID limits the lookup to one sandbox.
type replayMemoryLookup func(ctx context.Context, userID, onlyChatID uuid.UUID, memoryIDs []uuid.UUID) ([]*models.Memory, error)

// persistedMemoryFilter checks saved snippets from checkpoint carry-over, history and
// the current message before they can enter the next reply or its context manifest.
func (b *messageContextBuilder) persistedMemoryFilter(ctx context.Context, userID uuid.UUID, chat *models.Chat, persisted ...[]models.AdditionalContextItem) func(models.AdditionalContextItem) bool {
	// ----[ Collect the distinct source records ]----\
	// A saved snippet may appear on several turns. Query its original row only once,
	// even if the same memory also appears on the message being retried.
	sandboxed := chat.IsSandboxed()
	var onlyChatID uuid.UUID
	if sandboxed {
		onlyChatID = chat.ID
	}
	var memoryIDs []uuid.UUID
	seen := make(map[uuid.UUID]bool)
	for _, items := range persisted {
		for _, item := range items {
			if item.Type != models.AdditionalContextTypeMemory && item.Type != models.AdditionalContextTypeSummary {
				continue
			}
			if sandboxed && item.Type == models.AdditionalContextTypeSummary {
				continue
			}
			if item.MemoryID != nil && *item.MemoryID != uuid.Nil && !seen[*item.MemoryID] {
				seen[*item.MemoryID] = true
				memoryIDs = append(memoryIDs, *item.MemoryID)
			}
		}
	}
	// ------- /

	// ----[ Check current permissions ]----\
	// Start with no grants. A failed lookup leaves the reply usable without exposing
	// saved text whose permissions could have changed since the previous turn.
	allowed := make(map[uuid.UUID]*models.Memory)
	lookup := b.replayMemoryLookup
	if lookup == nil && b.ds != nil {
		lookup = b.ds.ActiveMemoriesForReplay
	}
	if len(memoryIDs) > 0 && lookup != nil {
		memories, err := lookup(ctx, userID, onlyChatID, memoryIDs)
		if err != nil {
			b.telemetry.Logger.Warn("failed to verify saved memory permissions, skipping memory replay", zap.String("chat_id", chat.ID.String()), zap.Error(err))
		} else {
			for _, memory := range tools.ReadableMemories(chat, memories) {
				// A move to a different thread or a new personality pin can revoke
				// access independently of the visibility label on the saved fact.
				if memory.Scope == tools.MemoryScopeChat && memory.ChatID != chat.ID {
					continue
				}
				if memory.PinnedPersonalityID != nil && *memory.PinnedPersonalityID != chat.PersonalityID {
					continue
				}
				allowed[memory.ID] = memory
			}
		}
	}
	// ------- /

	// ----[ Filter saved context before combining it with fresh results ]----\
	return func(item models.AdditionalContextItem) bool {
		if item.Type == models.AdditionalContextTypeUserName {
			return userNameLineAllowed(sandboxed)
		}
		if sandboxed && models.IsRetrievedContextType(item.Type) {
			return false
		}
		if item.Type != models.AdditionalContextTypeMemory && item.Type != models.AdditionalContextTypeSummary {
			return true
		}

		// Text, titles and chat names cannot prove which memory supplied a snippet.
		// Older snippets without a source ID must be retrieved afresh.
		if item.MemoryID == nil || *item.MemoryID == uuid.Nil {
			return false
		}
		memory, found := allowed[*item.MemoryID]
		if !found {
			return false
		}
		if item.Type == models.AdditionalContextTypeSummary {
			// Verify the source conversation as well as the summary row. Replacing
			// a summary in the same chat cannot authorize a copy of the old one.
			return memory.Level == models.MemoryLevelSummary && memory.ChatID != uuid.Nil && item.Ref == "summary:"+memory.ChatID.String()
		}
		return true
	}
	// ------- /
}
