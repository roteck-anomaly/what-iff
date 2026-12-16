package datastore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/theimaginaryfoundation/what-iff/ent"
	"github.com/theimaginaryfoundation/what-iff/ent/chat"
	"github.com/theimaginaryfoundation/what-iff/ent/memory"
	"github.com/theimaginaryfoundation/what-iff/ent/personality"
	"github.com/theimaginaryfoundation/what-iff/ent/user"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
)

// discordFacts is the common boundary for panel reads, edits and fresh sharing.
// Only individual active facts in this bot's current sandboxes qualify. Account
// memories, source messages, summaries and scratchpads never cross this boundary.
func discordFacts(client *ent.Client, pairing *models.VerifiedDiscordTurn) *ent.MemoryQuery {
	return client.Memory.Query().Where(memory.OwnerID(pairing.UserID), memory.StatusEQ(memory.StatusActive), memory.ScopeEQ(memory.ScopeChat),
		memory.Or(memory.PinnedPersonalityIDIsNil(), memory.PinnedPersonalityID(pairing.PersonalityID)),
		memory.HasChatWith(chat.IDIn(pairing.PairedChats...), chat.HasOwnerWith(user.ID(pairing.UserID)), chat.Archived(false),
			chat.ContextScopeEQ(chat.ContextScopeSandbox), chat.HasPersonalityWith(personality.ID(pairing.PersonalityID))))
}

// DiscordMemories returns a bounded page in stable order. A nil destination is
// the authenticated operator's editor. A turn only receives approved facts
// from other paired threads, with each grant evaluated against its own event.
func (d *Datastore) DiscordMemories(ctx context.Context, pairing *models.VerifiedDiscordTurn, destination *models.Chat, offset int) ([]*models.Memory, error) {
	query := discordFacts(d.dbClient, pairing).WithChat(func(query *ent.ChatQuery) { query.Select(chat.FieldID) })
	if destination != nil {
		if !pairing.Matches(destination) || !destination.IsSandboxed() || !destination.MemoryPrivacy {
			return nil, ErrOwnerDMRejected
		}
		query.Where(memory.AudienceNotNil(), memory.Not(memory.HasChatWith(chat.ID(destination.ID))))
	}
	rows, err := query.Order(ent.Desc(memory.FieldCreatedAt), ent.Desc(memory.FieldID)).Offset(offset).Limit(100).All(ctx)
	if err != nil {
		return nil, err
	}
	facts := make([]*models.Memory, 0, len(rows))
	for _, row := range rows {
		fact := toMemoryModel(row)
		if fact.Audience != nil && fact.Audience.PersonalityID != pairing.PersonalityID {
			continue
		}
		if destination != nil && (fact.Audience == nil || !fact.Audience.Allows(destination, fact.ChatID)) {
			continue
		}
		facts = append(facts, fact)
	}
	return facts, nil
}

// SetDiscordMemoryAudience locks the exact revision the operator viewed. A stale
// editor cannot change access to text that was edited or merged in the meantime.
func (d *Datastore) SetDiscordMemoryAudience(ctx context.Context, pairing *models.VerifiedDiscordTurn, edit models.DiscordMemoryEdit) error {
	for _, target := range edit.AllowedChatIDs {
		if !slices.Contains(pairing.PairedChats, target) || target == pairing.ChatID {
			// The DM is implicit and still needs a fresh signed event.
			return ErrOwnerDMRejected
		}
	}
	tx, err := d.dbClient.Tx(ctx)
	if err != nil {
		return err
	}
	existing, err := discordFacts(tx.Client(), pairing).Where(memory.ID(edit.ID)).Modify(lockRowForUpdate).Only(ctx)
	if err != nil {
		return rollbackWith(tx, d.logger, err)
	}
	if !existing.UpdatedAt.Equal(edit.UpdatedAt) || (existing.Audience != nil && existing.Audience.PersonalityID != pairing.PersonalityID) {
		return rollbackWith(tx, d.logger, ErrOwnerDMRejected)
	}
	rule := models.MemoryAudience{UserID: pairing.UserID, PersonalityID: pairing.PersonalityID, Visibility: edit.Visibility, AllowedChatIDs: edit.AllowedChatIDs}
	stored, err := d.memoryAudienceForStorage(ctx, tx, pairing.UserID, rule, true, existing.PinnedPersonalityID)
	if err != nil {
		return rollbackWith(tx, d.logger, err)
	}
	if err := tx.Memory.UpdateOne(existing).SetAudience(stored).Exec(ctx); err != nil {
		return rollbackWith(tx, d.logger, err)
	}
	return tx.Commit()
}

// ArchiveDiscordFacts previews or archives the unstarred facts in one operator pairing.
// A confirmation can only act on the exact versions shown in the preview. There is no
// delete step. The owner can reactivate the rows in WhatIff's ordinary Archived view.
func (d *Datastore) ArchiveDiscordFacts(ctx context.Context, pairing *models.VerifiedDiscordTurn, since *time.Time, revision string) (int, string, error) {
	tx, err := d.dbClient.Tx(ctx)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback()
	query := discordFacts(tx.Client(), pairing).Where(memory.Starred(false))
	if since != nil {
		query.Where(memory.CreatedAtGTE(*since))
	}
	// Select only IDs, revisions and audience ownership. Never return the fact text in a Discord command.
	if revision != "" {
		query.Modify(lockRowsForUpdate)
	}
	rows, err := query.Order(ent.Asc(memory.FieldID)).Select(memory.FieldID, memory.FieldUpdatedAt, memory.FieldAudience).All(ctx)
	if err != nil {
		return 0, "", err
	}
	digest := sha256.New()
	ids := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		if row.Audience != nil && row.Audience.PersonalityID != pairing.PersonalityID {
			continue
		}
		digest.Write(row.ID[:])
		digest.Write([]byte(row.UpdatedAt.UTC().Format(time.RFC3339Nano)))
		ids = append(ids, row.ID)
	}
	current := hex.EncodeToString(digest.Sum(nil))
	if revision == "" {
		return len(ids), current, nil
	}
	if revision != current || len(ids) == 0 {
		return 0, "", ErrOwnerDMRejected
	}
	// Row locks and a single transaction keep a concurrent edit or failure from partially applying a confirmation.
	count, err := tx.Memory.Update().Where(memory.IDIn(ids...), memory.StatusEQ(memory.StatusActive), memory.Starred(false)).
		SetStatus(memory.StatusInactive).SetUpdatedAt(time.Now().UTC()).Save(ctx)
	if err != nil {
		return 0, "", err
	}
	if count != len(ids) {
		return 0, "", ErrOwnerDMRejected
	}
	return count, current, tx.Commit()
}
