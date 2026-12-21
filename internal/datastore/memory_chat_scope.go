package datastore

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
	"github.com/google/uuid"

	"github.com/theimaginaryfoundation/what-iff/ent"
	entchat "github.com/theimaginaryfoundation/what-iff/ent/chat"
	"github.com/theimaginaryfoundation/what-iff/ent/chatmessage"
	"github.com/theimaginaryfoundation/what-iff/ent/memory"
	entpersonality "github.com/theimaginaryfoundation/what-iff/ent/personality"
	"github.com/theimaginaryfoundation/what-iff/ent/predicate"
	entschema "github.com/theimaginaryfoundation/what-iff/ent/schema"
	"github.com/theimaginaryfoundation/what-iff/ent/user"
	"github.com/theimaginaryfoundation/what-iff/internal/memoryutil"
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
	// An old, unlabelled snippet from a protected bot is also off limits
	// when the receiving chat uses a different personality.
	query.Where(memory.Or(memory.ScopeNEQ(memory.ScopeSummary), memory.Not(memory.HasChatWith(entchat.HasPersonalityWith(entpersonality.MemoryPrivacy(true))))))
	if onlyChatID != uuid.Nil {
		query.Where(memoryOfChat(onlyChatID))
	}

	// Fetch only the permission fields and source IDs. The saved text is already on
	// the message, and no conversation body or memory content is needed to check it.
	rows, err := query.WithChat(func(chatQuery *ent.ChatQuery) { chatQuery.Select(entchat.FieldID) }).
		Select(memory.FieldID, memory.FieldOwnerID, memory.FieldAudience, memory.FieldSummarySources, memory.FieldScope, memory.FieldPinnedPersonalityID).
		All(ctx)
	if err != nil {
		return nil, err
	}
	memories := make([]*models.Memory, 0, len(rows))
	for _, row := range rows {
		// The saved snippet may predate a rewrite of the same summary row.
		// Protected summaries are fetched fresh instead of trusting that older text.
		if row.SummarySources != nil {
			continue
		}
		memories = append(memories, toMemoryModel(row))
	}
	return memories, nil
}

// ----[ Verified checkpoint notes ]----\

// CheckpointUserMessages reads the original user text for this window from
// the owned chat. Replies can paraphrase restricted recall, so neither replies
// nor saved context, tool output or attachments enter the extraction request.
func (d *Datastore) CheckpointUserMessages(ctx context.Context, chat *models.Chat, through time.Time, limit int) ([]string, error) {
	query := d.dbClient.ChatMessage.Query().Where(
		chatmessage.HasChatWith(entchat.ID(chat.ID), entchat.HasOwnerWith(user.ID(chat.UserID)),
			entchat.HasPersonalityWith(entpersonality.ID(chat.PersonalityID), entpersonality.MemoryPrivacy(true))),
		chatmessage.OriginEQ(chatmessage.OriginUser), chatmessage.SupersededAtIsNil(), chatmessage.SentAtLTE(through),
		chatmessage.Or(chatmessage.ExcludeFromMemoryIsNil(), chatmessage.ExcludeFromMemoryEQ(false)),
	)
	if chat.LastCheckpointAt != nil {
		query.Where(chatmessage.SentAtGTE(*chat.LastCheckpointAt))
	}

	// Match the live history budget. Read newest first so an overdue
	// checkpoint cannot send an entire imported thread to the memory model.
	rows, err := query.Order(ent.Desc(chatmessage.FieldSentAt), ent.Desc(chatmessage.FieldID)).
		Limit(limit).Select(chatmessage.FieldMessage).All(ctx)
	if err != nil {
		return nil, err
	}
	messages := make([]string, 0, len(rows))
	for index := len(rows) - 1; index >= 0; index-- {
		if text := strings.TrimSpace(rows[index].Message); text != "" {
			messages = append(messages, text)
		}
	}
	return messages, nil
}

// CheckpointFactHashes lets extraction recognize an existing fact without
// granting access to its text, source ID or permissions. Only the current
// conversation is checked, including facts saved after recall ran for this turn.
// Facts with exactly rule stay on the merge path, so they are left out.
func (d *Datastore) CheckpointFactHashes(ctx context.Context, chat *models.Chat, rule models.MemoryAudience) (map[string]bool, error) {
	// Restrict the database read to protected text from this bot, even in a large chat.
	rows, err := d.dbClient.Memory.Query().Where(
		memory.OwnerID(chat.UserID), memory.ScopeEQ(memory.ScopeChat), memory.StatusEQ(memory.StatusActive), memory.AudienceNotNil(),
		memory.Or(memory.PinnedPersonalityIDIsNil(), memory.PinnedPersonalityID(chat.PersonalityID)),
		memory.HasChatWith(entchat.ID(chat.ID), entchat.HasOwnerWith(user.ID(chat.UserID)),
			entchat.HasPersonalityWith(entpersonality.ID(chat.PersonalityID), entpersonality.MemoryPrivacy(true))),
		func(selector *entsql.Selector) {
			selector.Where(sqljson.ValueEQ(memory.FieldAudience, chat.PersonalityID.String(), sqljson.Path("personality_id")))
		},
	).Select(memory.FieldContent, memory.FieldAudience).All(ctx)
	if err != nil {
		return nil, err
	}

	hashes := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.Audience.Visibility == string(rule.Visibility) && slices.Equal(row.Audience.AllowedChatIDs, rule.AllowedChatIDs) {
			continue
		}
		hashes[CheckpointFactHash(row.Content)] = true
	}
	return hashes, nil
}

// CheckpointFactHash ignores capitalization, spacing and a final sentence
// period. Preserve numbers, names and internal punctuation so separate facts
// about the same subject can still be learned independently.
func CheckpointFactHash(content string) string {
	return contentHash(strings.TrimSuffix(memoryutil.NormalizeContentForDedupe(content), "."))
}

// NoteFacts loads only active, explicitly labelled facts. A missing row invalidates
// the entire set. Summaries cannot act as leaf facts, which rules out cycles and
// avoids mistaking a summary's own label for permission to use its inputs.
func (d *Datastore) NoteFacts(ctx context.Context, userID, personalityID uuid.UUID, memoryIDs []uuid.UUID) ([]*models.Memory, error) {
	return noteFacts(ctx, d.dbClient, userID, personalityID, memoryIDs)
}

// The checkpoint writer repeats the same lookup inside its transaction. This
// catches edits and grant changes made while the model was generating the notes.
func noteFacts(ctx context.Context, client *ent.Client, userID, personalityID uuid.UUID, memoryIDs []uuid.UUID) ([]*models.Memory, error) {
	if len(memoryIDs) == 0 {
		return nil, nil
	}
	rows, err := client.Memory.Query().Where(
		memory.OwnerID(userID), memory.StatusEQ(memory.StatusActive), memory.ScopeNEQ(memory.ScopeSummary),
		memory.AudienceNotNil(), memory.IDIn(memoryIDs...),
	).WithChat(func(query *ent.ChatQuery) { query.Select(entchat.FieldID) }).All(ctx)
	if err != nil || len(rows) != len(memoryIDs) {
		return nil, err
	}
	facts := make([]*models.Memory, 0, len(rows))
	for _, row := range rows {
		if row.Audience == nil || row.Audience.PersonalityID != personalityID || row.SummarySources != nil {
			return nil, nil
		}
		facts = append(facts, toMemoryModel(row))
	}
	return facts, nil
}

// Bind the note to its entire list of source IDs and revisions. Sorting
// makes the fingerprint independent of the order of keys returned by JSON.
// A partially lost list must not turn a restricted note into a public one.
func checkpointNoteHash(text string, hashes map[uuid.UUID]string) string {
	revisions := make([]string, 0, len(hashes))
	for memoryID, hash := range hashes {
		revisions = append(revisions, memoryID.String()+":"+hash)
	}
	sort.Strings(revisions)
	return contentHash(contentHash(text) + strings.Join(revisions, ","))
}

// verifiedNoteSources checks the saved note and every source against their original
// text, then returns the current permissions. An edit, deletion, archive or missing
// record invalidates the entire note, even if the remaining facts are all public.
func verifiedNoteSources(ctx context.Context, client *ent.Client, userID uuid.UUID, text string, sources *entschema.NoteSources) ([]*models.Memory, error) {
	if sources == nil || sources.PersonalityID == uuid.Nil || sources.NoteHash != checkpointNoteHash(text, sources.MemoryHashes) {
		return nil, nil
	}
	memoryIDs := make([]uuid.UUID, 0, len(sources.MemoryHashes))
	for memoryID := range sources.MemoryHashes {
		memoryIDs = append(memoryIDs, memoryID)
	}
	facts, err := noteFacts(ctx, client, userID, sources.PersonalityID, memoryIDs)
	if err != nil {
		return nil, err
	}
	for _, fact := range facts {
		if sources.MemoryHashes[fact.ID] != contentHash(fact.Content) {
			return nil, nil
		}
	}
	return facts, nil
}

// memoryWithNoteSources covers direct lookup, Find Context and automatic retrieval.
// Old summaries from a protected personality also need proof when a different bot
// tries to fetch them. A destination cannot disable the source's privacy setting.
func (d *Datastore) memoryWithNoteSources(ctx context.Context, row *ent.Memory) (*models.Memory, error) {
	result := toMemoryModel(row)
	if row.Scope != memory.ScopeSummary {
		return result, nil
	}
	var err error
	if row.SummarySources != nil {
		result.NoteSources, err = verifiedNoteSources(ctx, d.dbClient, row.OwnerID, row.Content, row.SummarySources)
	} else if result.ChatID != uuid.Nil {
		result.RequiresSources, err = d.dbClient.Chat.Query().Where(entchat.ID(result.ChatID), entchat.HasPersonalityWith(entpersonality.MemoryPrivacy(true))).Exist(ctx)
	}
	return result, err
}

// ------- /
