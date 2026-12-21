package datastore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/theimaginaryfoundation/what-iff/ent"
	"github.com/theimaginaryfoundation/what-iff/ent/chat"
	"github.com/theimaginaryfoundation/what-iff/ent/memory"
	"github.com/theimaginaryfoundation/what-iff/ent/personality"
	"github.com/theimaginaryfoundation/what-iff/ent/personalitypromptchange"
	"github.com/theimaginaryfoundation/what-iff/ent/sandboxscratchpad"
	"github.com/theimaginaryfoundation/what-iff/ent/schema"
	"github.com/theimaginaryfoundation/what-iff/ent/user"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
)

// A note typed by the operator has one known source. Bind its exact bytes to
// the owner DM so copying it cannot authorize a different chat or personality.
func ownerScratchpadHash(userID, chatID, personalityID uuid.UUID, text string) string {
	return contentHash("owner-dm:" + userID.String() + chatID.String() + personalityID.String() + text)
}

// SaveDiscordImagePermissions changes only the image tool in the selected
// sandboxes. A draft contains just switches that moved, so the expected
// value of each switch is the opposite of the requested value.
func (d *Datastore) SaveDiscordImagePermissions(ctx context.Context, pairing *models.VerifiedDiscordTurn, changes map[uuid.UUID]bool) error {
	const imageTool = "generate_image"
	transaction, err := d.dbClient.Tx(ctx)
	if err != nil {
		return err
	}
	defer transaction.Rollback()

	// Lock in a consistent order so overlapping edits cannot take the same
	// two rows in reverse order. Exclude archived, detached and foreign chats.
	destinations := make([]uuid.UUID, 0, len(changes))
	for destination := range changes {
		if !slices.Contains(pairing.PairedChats, destination) {
			return ErrOwnerDMRejected
		}
		destinations = append(destinations, destination)
	}
	sandboxes, err := transaction.Chat.Query().Where(chat.IDIn(destinations...), chat.HasOwnerWith(user.ID(pairing.UserID)),
		chat.HasPersonalityWith(personality.ID(pairing.PersonalityID), personality.HasUserWith(user.ID(pairing.UserID))),
		chat.ContextScopeEQ(chat.ContextScopeSandbox), chat.Archived(false)).
		Order(ent.Asc(chat.FieldID)).Select(chat.FieldID, chat.FieldDisabledTools).Modify(lockRowForUpdate).All(ctx)
	if err != nil {
		return err
	}
	if len(sandboxes) != len(changes) {
		return ErrOwnerDMRejected
	}
	for _, sandbox := range sandboxes {
		// Read the current list under lock. Preserve unrelated tool edits and
		// roll back the entire selection if any switch has changed elsewhere.
		external, err := externalRelayChat(ctx, transaction.Client(), pairing.UserID, sandbox.ID)
		enabled := changes[sandbox.ID]
		alreadyEnabled := !slices.Contains(sandbox.DisabledTools, imageTool)
		if err != nil || external || enabled == alreadyEnabled {
			return ErrOwnerDMRejected
		}
		disabled := sandbox.DisabledTools
		if enabled {
			disabled = slices.DeleteFunc(disabled, func(name string) bool { return name == imageTool })
		} else {
			disabled = append(disabled, imageTool)
		}
		if err := transaction.Chat.UpdateOneID(sandbox.ID).SetDisabledTools(disabled).Exec(ctx); err != nil {
			return err
		}
	}
	return transaction.Commit()
}

// DiscordPrompts reads or edits only the three fields displayed by the paired
// operator. Lock the DM before its personality, just as a sandbox writer does.
// Keep the prompt history, note provenance and edit in the same transaction.
func (d *Datastore) DiscordPrompts(ctx context.Context, userID, chatID, personalityID uuid.UUID, edit *models.DiscordPrompts) (*models.DiscordPrompts, error) {
	tx, err := d.dbClient.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := lockSandboxChatTx(ctx, tx, userID, chatID, personalityID); err != nil {
		return nil, err
	}
	active, err := tx.Chat.Query().Where(chat.ID(chatID), chat.Archived(false), chat.HasPersonalityWith(personality.ID(personalityID))).Exist(ctx)
	if err != nil || !active {
		return nil, ErrOwnerDMRejected
	}
	current, err := d.lockOwnedPersonalityTx(ctx, tx, userID, personalityID)
	if err != nil {
		return nil, err
	}
	notes, err := sandboxScratchpadTx(ctx, tx, chatID, personalityID)
	if err != nil {
		return nil, err
	}
	result := models.DiscordPrompts{SystemPrompt: current.SystemPrompt, Scratchpad: notes, ScratchpadUpdatePrompt: current.ScratchpadUpdatePrompt}
	// Hash a fixed array of strings so embedded spaces and line breaks are unambiguous.
	revision := func(value models.DiscordPrompts) string {
		data, _ := json.Marshal([3]string{value.SystemPrompt, value.Scratchpad, value.ScratchpadUpdatePrompt})
		return contentHash(string(data))
	}
	if edit != nil {
		if edit.Revision != revision(result) {
			return nil, ErrInvalidRequestBody
		}
		if edit.SystemPrompt != current.SystemPrompt {
			if _, err := createPersonalityPromptChangeTx(ctx, tx, userID, personalityID, current.SystemPrompt, edit.SystemPrompt, personalitypromptchange.ActionEdit, nil); err != nil {
				return nil, err
			}
		}
		if edit.SystemPrompt != current.SystemPrompt || edit.ScratchpadUpdatePrompt != current.ScratchpadUpdatePrompt {
			if err := tx.Personality.UpdateOneID(personalityID).SetSystemPrompt(edit.SystemPrompt).SetScratchpadUpdatePrompt(edit.ScratchpadUpdatePrompt).Exec(ctx); err != nil {
				return nil, err
			}
		}
		if edit.Scratchpad != notes {
			source := &schema.NoteSources{PersonalityID: personalityID, NoteHash: ownerScratchpadHash(userID, chatID, personalityID, edit.Scratchpad)}
			err = tx.SandboxScratchpad.Create().SetUserID(userID).SetChatID(chatID).SetPersonalityID(personalityID).SetContent(edit.Scratchpad).SetSources(source).
				OnConflictColumns(sandboxscratchpad.FieldChatID, sandboxscratchpad.FieldPersonalityID).
				Update(func(update *ent.SandboxScratchpadUpsert) { update.UpdateContent().UpdateSources().UpdateUpdatedAt() }).Exec(ctx)
			if err != nil {
				return nil, err
			}
		}
		result = *edit
	}
	result.Revision = revision(result)
	return &result, tx.Commit()
}

// DiscordMemorySharing reads the bot's memory sharing level, or saves level first when it is given. The signed owner
// DM's binding supplies both IDs, so a form cannot change another bot's level.
func (d *Datastore) DiscordMemorySharing(ctx context.Context, userID, personalityID uuid.UUID, level *models.MemorySharing) (models.MemorySharing, error) {
	tx, err := d.dbClient.Tx(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	current, err := d.lockOwnedPersonalityTx(ctx, tx, userID, personalityID)
	if err != nil {
		return "", err
	}
	if level == nil {
		return models.MemorySharing(current.MemorySharing), tx.Commit()
	}
	// The level decides only facts saved from now on. Every existing fact keeps the rule it has.
	if err := tx.Personality.UpdateOneID(personalityID).SetMemorySharing(personality.MemorySharing(*level)).Exec(ctx); err != nil {
		return "", err
	}
	return *level, tx.Commit()
}

// discordFacts is the common boundary for panel reads, edits and fresh sharing.
// Only individual facts in this bot's current sandboxes qualify. Account
// memories, source messages, summaries and scratchpads never cross this boundary.
func discordFacts(client *ent.Client, pairing *models.VerifiedDiscordTurn, archived bool) *ent.MemoryQuery {
	// Keep the archive separate from active recall. Only an explicit archive
	// listing or restore can target an inactive row in these same sandboxes.
	status := memory.StatusActive
	if archived {
		status = memory.StatusInactive
	}
	return client.Memory.Query().Where(memory.OwnerID(pairing.UserID), memory.StatusEQ(status), memory.ScopeEQ(memory.ScopeChat),
		memory.Or(memory.PinnedPersonalityIDIsNil(), memory.PinnedPersonalityID(pairing.PersonalityID)),
		memory.HasChatWith(chat.IDIn(pairing.PairedChats...), chat.HasOwnerWith(user.ID(pairing.UserID)), chat.Archived(false),
			chat.ContextScopeEQ(chat.ContextScopeSandbox), chat.HasPersonalityWith(personality.ID(pairing.PersonalityID))))
}

// DiscordMemories returns a bounded page in stable order. A nil destination is
// the authenticated operator's editor. A turn only receives approved facts
// from other paired threads, with each grant evaluated against its own event.
func (d *Datastore) DiscordMemories(ctx context.Context, pairing *models.VerifiedDiscordTurn, destination *models.Chat, offset int, archived bool) ([]*models.Memory, error) {
	query := discordFacts(d.dbClient, pairing, archived).WithChat(func(query *ent.ChatQuery) { query.Select(chat.FieldID) })
	if destination != nil {
		if archived || !pairing.Matches(destination) || !destination.IsSandboxed() || !destination.MemoryPrivacy {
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

// EditDiscordMemory locks the exact fact displayed in the signed owner's editor.
// A merge, edit or change of pairing invalidates the selection before any write.
func (d *Datastore) EditDiscordMemory(ctx context.Context, pairing *models.VerifiedDiscordTurn, action string, edit models.DiscordMemoryEdit) error {
	// Archive, restore and delete accept only the selected revision. A pending visibility draft
	// must never change which conversations can recall a restored memory.
	if edit.ID == uuid.Nil || edit.UpdatedAt.IsZero() || (action != "save" && (edit.Visibility != "" || len(edit.AllowedChatIDs) != 0)) {
		return ErrOwnerDMRejected
	}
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
	existing, err := discordFacts(tx.Client(), pairing, action == "restore_memory").Where(memory.ID(edit.ID)).Modify(lockRowForUpdate).Only(ctx)
	if err != nil {
		return rollbackWith(tx, d.logger, err)
	}
	if !existing.UpdatedAt.Equal(edit.UpdatedAt) || (existing.Audience != nil && existing.Audience.PersonalityID != pairing.PersonalityID) {
		return rollbackWith(tx, d.logger, ErrOwnerDMRejected)
	}
	// ----[ Apply one confirmed change while the fact is locked ]----\
	switch action {
	case "save":
		rule := models.MemoryAudience{UserID: pairing.UserID, PersonalityID: pairing.PersonalityID, Visibility: edit.Visibility, AllowedChatIDs: edit.AllowedChatIDs}
		stored, validationError := d.memoryAudienceForStorage(ctx, tx, pairing.UserID, rule, true, existing.PinnedPersonalityID)
		if validationError != nil {
			return rollbackWith(tx, d.logger, validationError)
		}
		err = tx.Memory.UpdateOne(existing).SetAudience(stored).Exec(ctx)
	case "archive_memory":
		// An explicit selection can include a starred fact. Preserve its star
		// and audience so Unarchive in WhatIff restores the original settings.
		err = tx.Memory.UpdateOne(existing).SetStatus(memory.StatusInactive).SetUpdatedAt(time.Now().UTC()).Exec(ctx)
	case "restore_memory":
		// Restore the saved audience, star and search data by leaving them
		// untouched. Close an agent's archive event in this same transaction
		// so a later Undo cannot reopen an older version of the fact.
		now := time.Now().UTC()
		if existing.ArchivedAt != nil {
			if err := closeArchiveEventsTx(ctx, tx, pairing.UserID, existing.ID, now); err != nil {
				return rollbackWith(tx, d.logger, err)
			}
		}
		err = tx.Memory.UpdateOne(existing).SetStatus(memory.StatusActive).ClearArchivedAt().
			ClearArchivedByPersonalityID().ClearArchivedByChatID().SetUpdatedAt(now).Exec(ctx)
	case "delete_memory":
		// Use the account editor's deletion path to remove the fact and its
		// embeddings together. Source messages and notes have separate owners.
		err = d.deleteOwnedMemoryInTx(ctx, tx, pairing.UserID, existing.ID)
	default:
		return rollbackWith(tx, d.logger, ErrOwnerDMRejected)
	}
	// ------- /
	if err != nil {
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
	query := discordFacts(tx.Client(), pairing, false).Where(memory.Starred(false))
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
