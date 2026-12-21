package datastore

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	entmemory "github.com/theimaginaryfoundation/what-iff/ent/memory"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
)

// A sandboxed chat's checkpoint merge or link is confined to memories that chat created
// (WithChatMemoriesOnly): it may not fold, rewrite, retire or relink anything else, and what it
// creates is always Chat-scoped.

func newChatOnlyFixture(t *testing.T) (ds *Datastore, userID, chatID, otherChatID uuid.UUID) {
	t.Helper()
	ds, userID, chatID = newFoldTestDatastore(t)
	otherChatID = uuid.New()
	require.NoError(t, insertMemoryMergeTestChat(t, ds, userID, otherChatID))
	return ds, userID, chatID, otherChatID
}

func chatOnlyGroup(canonical, scope string) models.MemoryMergeGroupProposal {
	return models.MemoryMergeGroupProposal{CanonicalContent: canonical, Scope: scope, Confidence: models.MemoryConfidenceHigh}
}

func TestPersistMemoryMergeGroup_ChatMemoriesOnly_RefusesForeignSurvivorAndAbsorbed(t *testing.T) {
	ds, userID, chatID, otherChatID := newChatOnlyFixture(t)
	ctx := context.Background()
	mine, mine2, owners, elsewhere := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	require.NoError(t, insertMemoryMergeTestMemory(t, ds, mine, userID, chatID, entmemory.ScopeChat, "Likes tea", nil))
	require.NoError(t, insertMemoryMergeTestMemory(t, ds, mine2, userID, chatID, entmemory.ScopeChat, "likes TEA", nil))
	require.NoError(t, insertMemoryMergeTestMemory(t, ds, owners, userID, uuid.Nil, entmemory.ScopeUser, "The owner's PIN is 1234", nil))
	require.NoError(t, insertMemoryMergeTestMemory(t, ds, elsewhere, userID, otherChatID, entmemory.ScopeChat, "Another chat's note", nil))

	statusOf := func(id uuid.UUID) entmemory.Status {
		row, err := ds.dbClient.Memory.Get(ctx, id)
		require.NoError(t, err)
		return row.Status
	}
	contentOf := func(id uuid.UUID) string {
		row, err := ds.dbClient.Memory.Get(ctx, id)
		require.NoError(t, err)
		return row.Content
	}

	// A survivor the chat did not create (owner's User-scope memory, or another chat's).
	for _, foreign := range []uuid.UUID{owners, elsewhere} {
		_, err := ds.PersistMemoryMergeGroup(ctx, userID, chatID, chatOnlyGroup("rewritten by a stranger", "Chat"), 2,
			&foreign, []uuid.UUID{mine}, foldTestVector(3), uuid.Nil, nil, nil, WithChatMemoriesOnly())
		require.ErrorIs(t, err, ErrMemoryOutsideChat)
		require.Equal(t, entmemory.StatusActive, statusOf(foreign))
		require.Equal(t, entmemory.StatusActive, statusOf(mine), "nothing was retired")
	}
	require.Equal(t, "The owner's PIN is 1234", contentOf(owners), "the owner's memory was not rewritten")

	// A survivor of this chat absorbing a memory it did not create: also refused, nothing retired.
	for _, foreign := range []uuid.UUID{owners, elsewhere} {
		_, err := ds.PersistMemoryMergeGroup(ctx, userID, chatID, chatOnlyGroup("Likes tea", "Chat"), 2,
			&mine, []uuid.UUID{foreign}, nil, uuid.Nil, nil, nil, WithChatMemoriesOnly())
		require.ErrorIs(t, err, ErrMemoryOutsideChat)
		require.Equal(t, entmemory.StatusActive, statusOf(foreign), "a foreign memory is not retired")
	}

	// Control: without the option the same call goes through (the guard is what stops it).
	_, err := ds.PersistMemoryMergeGroup(ctx, userID, chatID, chatOnlyGroup("Likes tea", "Chat"), 2,
		&mine, []uuid.UUID{elsewhere}, nil, uuid.Nil, nil, nil)
	require.NoError(t, err)
	require.Equal(t, entmemory.StatusInactive, statusOf(elsewhere))

	// Folding this chat's own memories is allowed.
	_, err = ds.PersistMemoryMergeGroup(ctx, userID, chatID, chatOnlyGroup("Likes tea", "Chat"), 2,
		&mine, []uuid.UUID{mine2}, nil, uuid.Nil, nil, nil, WithChatMemoriesOnly())
	require.NoError(t, err)
	require.Equal(t, entmemory.StatusInactive, statusOf(mine2))
}

func TestPersistMemoryMergeGroup_ChatMemoriesOnly_NewMemoryIsChatScoped(t *testing.T) {
	ds, userID, chatID, _ := newChatOnlyFixture(t)
	ctx := context.Background()

	// A new-only group the grouping model proposed at User scope is still created Chat-scoped in
	// the asking chat: nothing a sandbox writes reaches the owner's account.
	mem, err := ds.PersistMemoryMergeGroup(ctx, userID, chatID, chatOnlyGroup("Prefers metric units", "User"), 1,
		nil, nil, foldTestVector(1), uuid.Nil, nil, nil, WithChatMemoriesOnly())
	require.NoError(t, err)
	row, err := ds.dbClient.Memory.Get(ctx, mem.ID)
	require.NoError(t, err)
	require.Equal(t, entmemory.ScopeChat, row.Scope)
	source, err := row.QueryChat().OnlyID(ctx)
	require.NoError(t, err, "it records the chat it came from")
	require.Equal(t, chatID, source)
	// ... so the same sandboxed chat can fold it on a later checkpoint.
	_, err = ds.PersistMemoryMergeGroup(ctx, userID, chatID, chatOnlyGroup("Prefers metric units", "User"), 2,
		&mem.ID, nil, nil, uuid.Nil, nil, nil, WithChatMemoriesOnly())
	require.NoError(t, err)

	// A Chat-scoped one is created in the asking chat, as before.
	mem, err = ds.PersistMemoryMergeGroup(ctx, userID, chatID, chatOnlyGroup("Mallory runs the Discord server", "Chat"), 1,
		nil, nil, foldTestVector(2), uuid.Nil, nil, nil, WithChatMemoriesOnly())
	require.NoError(t, err)
	row, err = ds.dbClient.Memory.Get(ctx, mem.ID)
	require.NoError(t, err)
	require.Equal(t, entmemory.ScopeChat, row.Scope)
	createdIn, err := row.QueryChat().OnlyID(ctx)
	require.NoError(t, err)
	require.Equal(t, chatID, createdIn)

	// Control: without the option, a User-scoped proposal stays User-scoped.
	mem, err = ds.PersistMemoryMergeGroup(ctx, userID, chatID, chatOnlyGroup("Speaks French", "User"), 1,
		nil, nil, foldTestVector(3), uuid.Nil, nil, nil)
	require.NoError(t, err)
	row, err = ds.dbClient.Memory.Get(ctx, mem.ID)
	require.NoError(t, err)
	require.Equal(t, entmemory.ScopeUser, row.Scope)
}

func TestPersistMemoryLinkGroup_ChatMemoriesOnly_RefusesForeignMembers(t *testing.T) {
	ds, userID, chatID, otherChatID := newChatOnlyFixture(t)
	ctx := context.Background()
	mine, elsewhere := uuid.New(), uuid.New()
	require.NoError(t, insertMemoryMergeTestMemory(t, ds, mine, userID, chatID, entmemory.ScopeChat, "Likes tea", nil))
	require.NoError(t, insertMemoryMergeTestMemory(t, ds, elsewhere, userID, otherChatID, entmemory.ScopeChat, "Another chat's note", nil))

	_, err := ds.PersistMemoryLinkGroup(ctx, userID, chatID, "User", "angles", []uuid.UUID{mine, elsewhere}, nil, nil, nil, uuid.Nil, WithChatMemoriesOnly())
	require.ErrorIs(t, err, ErrMemoryOutsideChat)
	for _, id := range []uuid.UUID{mine, elsewhere} {
		row, err := ds.dbClient.Memory.Get(ctx, id)
		require.NoError(t, err)
		require.Nil(t, row.LinkGroupID, "nothing was linked")
	}

	// This chat's own memory plus a new member links, and the new member is Chat-scoped even when
	// the group was proposed at User scope.
	ev, err := ds.PersistMemoryLinkGroup(ctx, userID, chatID, "User", "angles", []uuid.UUID{mine},
		[]LinkGroupNewMember{{Content: "Tea is calming", Embedding: foldTestVector(1)}}, nil, nil, uuid.Nil, WithChatMemoriesOnly())
	require.NoError(t, err)
	require.NotNil(t, ev)
	scopes, err := ds.dbClient.Memory.Query().Where(entmemory.LinkGroupID(*ev.LinkGroupID)).All(ctx)
	require.NoError(t, err)
	require.Len(t, scopes, 2)
	for _, m := range scopes {
		require.Equal(t, entmemory.ScopeChat, m.Scope)
	}
}

func TestActiveMemoriesForReplay_ReturnsOnlyThisChatsMemories(t *testing.T) {
	ds, userID, chatID, otherChatID := newChatOnlyFixture(t)
	ctx := context.Background()
	mine, theirs, owners := uuid.New(), uuid.New(), uuid.New()
	require.NoError(t, insertMemoryMergeTestMemory(t, ds, mine, userID, chatID, entmemory.ScopeChat, "Likes tea", nil))
	require.NoError(t, insertMemoryMergeTestMemory(t, ds, theirs, userID, otherChatID, entmemory.ScopeChat, "Another chat's note", nil))
	require.NoError(t, insertMemoryMergeTestMemory(t, ds, owners, userID, uuid.Nil, entmemory.ScopeUser, "The owner's PIN", nil))

	got, err := ds.ActiveMemoriesForReplay(ctx, userID, chatID, []uuid.UUID{mine, theirs, owners, uuid.New()})
	require.NoError(t, err)
	require.Len(t, got, 1, "only this chat’s active memory can replay")
	require.Equal(t, mine, got[0].ID)
	require.Equal(t, chatID, got[0].ChatID)

	got, err = ds.ActiveMemoriesForReplay(ctx, uuid.New(), chatID, []uuid.UUID{mine})
	require.NoError(t, err)
	require.Empty(t, got, "another user's lookup finds nothing")

	got, err = ds.ActiveMemoriesForReplay(ctx, userID, chatID, nil)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestListMemoryMergeEvents_OnlyChatID_ShowsFoldsOfThisChatsMemories(t *testing.T) {
	ds, userID, chatID, otherChatID := newChatOnlyFixture(t)
	ctx := context.Background()
	mine, mine2, theirs, theirs2 := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	require.NoError(t, insertMemoryMergeTestMemory(t, ds, mine, userID, chatID, entmemory.ScopeChat, "Likes tea", nil))
	require.NoError(t, insertMemoryMergeTestMemory(t, ds, mine2, userID, chatID, entmemory.ScopeChat, "likes TEA", nil))
	require.NoError(t, insertMemoryMergeTestMemory(t, ds, theirs, userID, otherChatID, entmemory.ScopeChat, "Likes coffee", nil))
	require.NoError(t, insertMemoryMergeTestMemory(t, ds, theirs2, userID, otherChatID, entmemory.ScopeChat, "likes COFFEE", nil))
	_, err := ds.PersistMemoryMergeGroup(ctx, userID, chatID, chatOnlyGroup("Likes tea", "Chat"), 2, &mine, []uuid.UUID{mine2}, nil, uuid.Nil, nil, nil)
	require.NoError(t, err)
	_, err = ds.PersistMemoryMergeGroup(ctx, userID, otherChatID, chatOnlyGroup("Likes coffee", "Chat"), 2, &theirs, []uuid.UUID{theirs2}, nil, uuid.Nil, nil, nil)
	require.NoError(t, err)

	all, err := ds.ListMemoryMergeEvents(ctx, userID, 1, 20, models.MemoryMergeEventFilters{})
	require.NoError(t, err)
	require.Equal(t, 2, all.TotalCount)

	scoped, err := ds.ListMemoryMergeEvents(ctx, userID, 1, 20, models.MemoryMergeEventFilters{OnlyChatID: &chatID})
	require.NoError(t, err)
	require.Equal(t, 1, scoped.TotalCount, "only the fold of this chat's own memory")
	ev, ok := scoped.Results[0].(*models.MemoryMergeEvent)
	require.True(t, ok)
	require.Equal(t, mine, ev.SurvivorMemoryID)
}

// ----[ Protected checkpoint writes ]----\

// Comparison stays inside the current bot's conversation. Other conversations,
// archived facts and ordinary Local observations must not suppress new learning.
func TestCheckpointFactHashesRespectTheSourceConversation(t *testing.T) {
	store, cleanup := newTestDatastore(t, createMemoryImportTestSchema, alterChatsTableForAgentJobTests)
	defer cleanup()
	ctx := t.Context()
	userID, chatID, otherChatID, personalityID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	createTestUser(t, store, userID)
	createTestPersonality(t, store, personalityID, userID)
	for _, destination := range []uuid.UUID{chatID, otherChatID} {
		createTestChat(t, store, destination, userID)
		require.NoError(t, store.dbClient.Chat.UpdateOneID(destination).SetPersonalityID(personalityID).Exec(ctx))
	}
	chat := &models.Chat{ID: chatID, UserID: userID, PersonalityID: personalityID}
	for _, visibility := range []models.MemoryVisibility{models.MemoryVisibilityPrivate, models.MemoryVisibilityRestricted, models.MemoryVisibilityPublic, models.MemoryVisibilityLocal} {
		rule := models.MemoryAudience{UserID: userID, PersonalityID: personalityID, Visibility: visibility}
		if visibility == models.MemoryVisibilityRestricted {
			rule.AllowedChatIDs = []uuid.UUID{otherChatID}
		}
		content := "Prefers   tea " + string(visibility) + "."
		_, err := store.CreateMemory(ctx, userID, models.Memory{ChatID: chatID, Content: content, Scope: "Chat", Audience: &rule}, nil, personalityID)
		require.NoError(t, err)
	}
	private := models.MemoryAudience{UserID: userID, PersonalityID: personalityID, Visibility: models.MemoryVisibilityPrivate}
	_, err := store.CreateMemory(ctx, userID, models.Memory{ChatID: otherChatID, Content: "Only elsewhere", Scope: "Chat", Audience: &private}, nil, personalityID)
	require.NoError(t, err)
	_, err = store.CreateMemory(ctx, userID, models.Memory{ChatID: chatID, Content: "Archived", Scope: "Chat", Status: models.MemoryStatusInactive, Audience: &private}, nil, personalityID)
	require.NoError(t, err)
	hashes, err := store.CheckpointFactHashes(ctx, chat, models.MemoryAudience{UserID: userID, PersonalityID: personalityID, Visibility: models.MemoryVisibilityLocal})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{
		CheckpointFactHash("PREFERS tea private"):    true,
		CheckpointFactHash("Prefers tea restricted"): true,
		CheckpointFactHash("Prefers tea public"):     true,
	}, hashes)

	// On open, the public batch merges with public facts and must recognize every other rule instead.
	hashes, err = store.CheckpointFactHashes(ctx, chat, models.MemoryAudience{UserID: userID, PersonalityID: personalityID, Visibility: models.MemoryVisibilityPublic})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{
		CheckpointFactHash("PREFERS tea private"):    true,
		CheckpointFactHash("Prefers tea restricted"): true,
		CheckpointFactHash("Prefers tea local"):      true,
	}, hashes)
}

// Chat scope alone is insufficient. Even in one conversation, a shared
// memory must never be rewritten, linked or retired by local extraction.
func TestProtectedCheckpointFoldsAndLinks(t *testing.T) {
	// Assigning the personality reads the complete chat row, including
	// the import columns absent from the smaller merge fixture.
	store, cleanup := newTestDatastore(t, createMemoryImportTestSchema, alterChatsTableForAgentJobTests, createCompactionEventTestSchema, createMemoryMergeEventTestSchema)
	defer cleanup()
	ctx := context.Background()
	userID, chatID, otherChatID, personalityID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	createTestUser(t, store, userID)
	createTestChat(t, store, chatID, userID)
	createTestChat(t, store, otherChatID, userID)
	createTestPersonality(t, store, personalityID, userID)
	require.NoError(t, store.dbClient.Chat.UpdateOneID(chatID).SetPersonalityID(personalityID).Exec(ctx))
	public := models.MemoryAudience{UserID: userID, PersonalityID: personalityID, Visibility: models.MemoryVisibilityPublic}
	shared, err := store.CreateMemory(ctx, userID, models.Memory{ChatID: chatID, Content: "Shared", Scope: "Chat", Audience: &public}, nil, personalityID)
	require.NoError(t, err)
	local := models.MemoryAudience{UserID: userID, PersonalityID: personalityID, Visibility: models.MemoryVisibilityLocal}

	// A direct save and a new checkpoint row both stay local, regardless
	// of the scope requested by the model.
	first, err := store.CreateMemory(ctx, userID, models.Memory{ChatID: chatID, Content: "Coffee", Scope: "User"}, nil, personalityID)
	require.NoError(t, err)
	require.Equal(t, entmemory.ScopeChat, first.Scope)
	require.NotNil(t, first.Audience)
	require.Equal(t, string(models.MemoryVisibilityLocal), first.Audience.Visibility)
	second, err := store.PersistMemoryMergeGroup(ctx, userID, chatID, chatOnlyGroup("Likes coffee", "User"), 1, nil, nil, nil, personalityID, nil, nil, WithCheckpointRule(local))
	require.NoError(t, err)
	require.Equal(t, models.MemoryLevelThread, second.Level)
	require.NotNil(t, second.Audience)
	require.Equal(t, models.MemoryVisibilityLocal, second.Audience.Visibility)

	// Check the actual target IDs even when a caller omits a protected
	// target from its audit details or tries the ordinary merge path.
	sources := []models.MemoryMergeSourceMember{{MemoryID: &first.ID, Content: first.Content}, {MemoryID: &second.ID, Content: second.Content}}
	group := chatOnlyGroup("Likes coffee", "Chat")
	_, err = store.PersistMemoryMergeGroup(ctx, userID, chatID, group, 2, &first.ID, []uuid.UUID{shared.ID}, nil, personalityID, sources, nil, WithCheckpointRule(local))
	require.ErrorIs(t, err, ErrInvalidRequestBody)
	_, err = store.PersistMemoryLinkGroup(ctx, userID, chatID, "Chat", "Mixed", []uuid.UUID{first.ID, shared.ID}, nil, sources, nil, personalityID, WithCheckpointRule(local))
	require.ErrorIs(t, err, ErrInvalidRequestBody)
	_, err = store.PersistMemoryMergeGroup(ctx, userID, otherChatID, group, 2, &first.ID, []uuid.UUID{second.ID}, nil, uuid.Nil, sources, nil)
	require.ErrorIs(t, err, ErrInvalidRequestBody)
	_, err = store.PersistMemoryMergeGroup(ctx, userID, chatID, group, 1, nil, nil, nil, personalityID, nil, nil)
	require.ErrorIs(t, err, ErrInvalidRequestBody)

	// A valid fold leaves the survivor local. Every newly linked fact
	// gets its own grant and ID so both can be verified in the next note.
	survivor, err := store.PersistMemoryMergeGroup(ctx, userID, chatID, group, 2, &first.ID, []uuid.UUID{second.ID}, nil, personalityID, sources, nil, WithCheckpointRule(local))
	require.NoError(t, err)
	require.Equal(t, first.ID, survivor.ID)
	require.Equal(t, models.MemoryVisibilityLocal, survivor.Audience.Visibility)
	event, err := store.PersistMemoryLinkGroup(ctx, userID, chatID, "User", "Coffee", []uuid.UUID{first.ID}, []LinkGroupNewMember{{Content: "Blue mug"}}, sources[:1], nil, personalityID, WithCheckpointRule(local))
	require.NoError(t, err)
	require.Len(t, event.LinkedMemoryIDs, 2)
	linked, err := store.NoteFacts(ctx, userID, personalityID, event.LinkedMemoryIDs)
	require.NoError(t, err)
	require.Len(t, linked, 2)
	for _, fact := range linked {
		require.Equal(t, chatID, fact.ChatID)
		require.Equal(t, models.MemoryVisibilityLocal, fact.Audience.Visibility)
	}

	// The owner keeps the original audit trail. Agent search cannot
	// reproduce the old text, including after a permission change.
	ownerHistory, err := store.ListMemoryMergeEvents(ctx, userID, 1, 20, models.MemoryMergeEventFilters{})
	require.NoError(t, err)
	require.Equal(t, 2, ownerHistory.TotalCount)
	agentHistory, err := store.ListMemoryMergeEvents(ctx, userID, 1, 20, models.MemoryMergeEventFilters{ForAgent: true})
	require.NoError(t, err)
	require.Zero(t, agentHistory.TotalCount)
	require.Empty(t, agentHistory.Results)
	require.NoError(t, store.SetMemoryAudience(ctx, userID, first.ID, public))
	_, err = store.PersistMemoryMergeGroup(ctx, userID, chatID, group, 2, &first.ID, nil, nil, personalityID, sources[:1], nil, WithCheckpointRule(local))
	require.ErrorIs(t, err, ErrInvalidRequestBody)

	// A server fact on the shared level is Restricted to its own channel, and a new row keeps exactly that rule.
	// A plan cannot claim a rule that names any other conversation.
	ownChannel := models.MemoryAudience{UserID: userID, PersonalityID: personalityID, Visibility: models.MemoryVisibilityRestricted, AllowedChatIDs: []uuid.UUID{chatID}}
	restricted, err := store.PersistMemoryMergeGroup(ctx, userID, chatID, chatOnlyGroup("Plays chess", "Chat"), 1, nil, nil, nil, personalityID, nil, nil, WithCheckpointRule(ownChannel))
	require.NoError(t, err)
	require.Equal(t, models.MemoryVisibilityRestricted, restricted.Audience.Visibility)
	require.Equal(t, []uuid.UUID{chatID}, restricted.Audience.AllowedChatIDs)
	otherChannel := models.MemoryAudience{UserID: userID, PersonalityID: personalityID, Visibility: models.MemoryVisibilityRestricted, AllowedChatIDs: []uuid.UUID{otherChatID}}
	_, err = store.PersistMemoryMergeGroup(ctx, userID, chatID, chatOnlyGroup("Plays go", "Chat"), 1, nil, nil, nil, personalityID, nil, nil, WithCheckpointRule(otherChannel))
	require.ErrorIs(t, err, ErrInvalidRequestBody)
}

// ------- /
