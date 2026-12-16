package datastore

import (
	"context"

	"github.com/google/uuid"

	"github.com/theimaginaryfoundation/what-iff/ent"
	entchat "github.com/theimaginaryfoundation/what-iff/ent/chat"
	"github.com/theimaginaryfoundation/what-iff/ent/memory"
	"github.com/theimaginaryfoundation/what-iff/ent/predicate"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
)

// memoryOfChat matches the memories that belong to chatID in the sandbox sense: created in it AND
// scoped to it (Chat, or its checkpoint Summary). The chat edge alone is provenance: a User-scoped
// memory created in the chat is the account's, and a sandbox may neither read nor rewrite it.
func memoryOfChat(chatID uuid.UUID) predicate.Memory {
	return memory.And(
		memory.HasChatWith(entchat.ID(chatID)),
		memory.ScopeIn(memory.ScopeChat, memory.ScopeSummary),
	)
}

// ActiveMemoriesForReplay loads the current permissions for saved snippets in one batch.
// Only the referenced, active rows belonging to this account can authorize replay. A
// sandbox also limits the query to its own chat memories and checkpoint summary.
func (d *Datastore) ActiveMemoriesForReplay(ctx context.Context, userID, onlyChatID uuid.UUID, memoryIDs []uuid.UUID) ([]*models.Memory, error) {
	if len(memoryIDs) == 0 {
		return nil, nil
	}
	query := d.dbClient.Memory.Query().Where(memory.OwnerID(userID), memory.StatusEQ(memory.StatusActive), memory.IDIn(memoryIDs...))
	if onlyChatID != uuid.Nil {
		query.Where(memoryOfChat(onlyChatID))
	}

	// Fetch only the permission fields and source IDs. The saved text is already on
	// the message, and no conversation body or memory content is needed to check it.
	rows, err := query.WithChat(func(chatQuery *ent.ChatQuery) { chatQuery.Select(entchat.FieldID) }).
		Select(memory.FieldID, memory.FieldOwnerID, memory.FieldAudience, memory.FieldScope, memory.FieldPinnedPersonalityID).
		All(ctx)
	if err != nil {
		return nil, err
	}
	memories := make([]*models.Memory, 0, len(rows))
	for _, row := range rows {
		memories = append(memories, toMemoryModel(row))
	}
	return memories, nil
}
