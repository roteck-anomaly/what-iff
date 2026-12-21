package datastore_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/stretchr/testify/require"
	"github.com/theimaginaryfoundation/what-iff/internal/agent/tools"
	"github.com/theimaginaryfoundation/what-iff/internal/datastore"
	"github.com/theimaginaryfoundation/what-iff/internal/memorysave"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
	"go.uber.org/zap"
)

// Save and re-label a single DM fact through the same tool the model calls.
// The real datastore enforces the audience. Only the embedding endpoint is local test data.
func TestDiscordOwnerMemoryPrivacy(t *testing.T) {
	store, database := datastore.NewMemorySaveTestDatastore(t)
	userID := datastore.InsertMemorySaveTestUser(t, database)
	personalityID := datastore.InsertMemorySaveTestPersonality(t, database, userID, true)
	ownerID := datastore.InsertMemorySaveTestChat(t, database, userID, personalityID)
	channelID := datastore.InsertMemorySaveTestChat(t, database, userID, personalityID)
	// The import fixture normally reads only a chat ID. Editing an existing
	// fact loads its source chat, including the three optional import fields.
	_, err := database.Exec(`
		ALTER TABLE chats ADD COLUMN source text;
		ALTER TABLE chats ADD COLUMN import_hash text;
		ALTER TABLE chats ADD COLUMN rehydration_state text;
		UPDATE chats SET context_scope = 'sandbox';
	`)
	require.NoError(t, err)
	turn := &models.VerifiedDiscordTurn{UserID: userID, PersonalityID: personalityID, ChatID: ownerID, EventID: uuid.New(), OwnerDM: true, PairedChats: []uuid.UUID{ownerID, channelID}}
	chat := &models.Chat{ID: ownerID, UserID: userID, PersonalityID: personalityID, ContextScope: models.ContextScopeSandbox, DiscordTurn: turn, MemoryPrivacy: true}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"test"}`))
	}))
	defer server.Close()
	client := openai.NewClient(option.WithBaseURL(server.URL), option.WithAPIKey("test-key"), option.WithMaxRetries(0))
	tool := tools.NewVectorStoreMemoryTool(store, &client, zap.NewNop())
	var memoryID string
	apply := func(visibility, content string, expected bool) {
		t.Helper()
		input, err := json.Marshal(map[string]string{"visibility": visibility, "content": content, "memory_id": memoryID})
		require.NoError(t, err)
		output, err := tool.CreateMemoryTool(t.Context(), chat, input)
		require.NoError(t, err)
		var result struct {
			Success    bool   `json:"success"`
			MemoryID   string `json:"memory_id"`
			Visibility string `json:"visibility"`
			Scope      string `json:"scope"`
		}
		require.NoError(t, json.Unmarshal([]byte(output), &result))
		require.Equal(t, expected, result.Success, output)
		if expected {
			require.Equal(t, "Chat", result.Scope)
			require.Equal(t, visibility, result.Visibility)
			require.NotEmpty(t, result.MemoryID)
			if memoryID != "" {
				require.Equal(t, memoryID, result.MemoryID)
			}
			memoryID = result.MemoryID
		}
	}
	const content = "Prefers tea with lemon"
	// A tool call alone cannot confer owner authority, choose an unpaired
	// destination or make an ordinary memory public without permission.
	turn.OwnerDM = false
	apply("private", content, false)
	turn.OwnerDM = true
	apply("public", content, false)
	apply("restricted", content, false)
	turn.MemoryChannels = []uuid.UUID{uuid.New()}
	apply("restricted", content, false)
	turn.MemoryChannels = nil
	apply("private", content, true)
	turn.MemoryChannels = []uuid.UUID{channelID}
	apply("restricted", "Changed content", false)
	apply("restricted", content, true)
	facts, err := store.DiscordMemories(t.Context(), turn, nil, 0, false)
	require.NoError(t, err)
	require.Len(t, facts, 1)
	require.Equal(t, turn.MemoryChannels, facts[0].Audience.AllowedChatIDs)
	turn.MemoryChannels, turn.MemoryPublic = nil, true
	apply("public", content, true)
	turn.MemoryPublic = false
	apply("local", content, true)
	apply("private", content, true)
	facts, err = store.DiscordMemories(t.Context(), turn, nil, 0, false)
	require.NoError(t, err)
	require.Len(t, facts, 1)
	require.Equal(t, models.MemoryVisibilityPrivate, facts[0].Audience.Visibility)
	require.Empty(t, facts[0].Audience.AllowedChatIDs)
	require.Equal(t, content, facts[0].Content)
}

// The bot's sharing level decides the rule of a fact it saves on its own. A server fact on shared reaches only that
// channel and the owner's DMs, and only open lets the bot make a new DM fact public without being asked.
func TestMemorySharingLevels(t *testing.T) {
	store, database := datastore.NewMemorySaveTestDatastore(t)
	userID := datastore.InsertMemorySaveTestUser(t, database)
	personalityID := datastore.InsertMemorySaveTestPersonality(t, database, userID, true)
	ownerID := datastore.InsertMemorySaveTestChat(t, database, userID, personalityID)
	channelID := datastore.InsertMemorySaveTestChat(t, database, userID, personalityID)
	otherChannelID := datastore.InsertMemorySaveTestChat(t, database, userID, personalityID)
	_, err := database.Exec(`
		ALTER TABLE chats ADD COLUMN source text;
		ALTER TABLE chats ADD COLUMN import_hash text;
		ALTER TABLE chats ADD COLUMN rehydration_state text;
		UPDATE chats SET context_scope = 'sandbox';
	`)
	require.NoError(t, err)
	paired := []uuid.UUID{ownerID, channelID, otherChannelID}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"test"}`))
	}))
	defer server.Close()
	client := openai.NewClient(option.WithBaseURL(server.URL), option.WithAPIKey("test-key"), option.WithMaxRetries(0))
	tool := tools.NewVectorStoreMemoryTool(store, &client, zap.NewNop())
	// save calls the tool from chatID as the model would and returns the saved visibility, or "" when it was refused.
	save := func(chatID uuid.UUID, sharing models.MemorySharing, arguments map[string]string) string {
		t.Helper()
		turn := &models.VerifiedDiscordTurn{UserID: userID, PersonalityID: personalityID, ChatID: chatID, EventID: uuid.New(), OwnerDM: chatID == ownerID, PairedChats: paired}
		chat := &models.Chat{ID: chatID, UserID: userID, PersonalityID: personalityID, ContextScope: models.ContextScopeSandbox, DiscordTurn: turn, MemoryPrivacy: true, MemorySharing: sharing}
		input, err := json.Marshal(arguments)
		require.NoError(t, err)
		output, err := tool.CreateMemoryTool(t.Context(), chat, input)
		require.NoError(t, err)
		var result struct {
			Success    bool   `json:"success"`
			Visibility string `json:"visibility"`
		}
		require.NoError(t, json.Unmarshal([]byte(output), &result))
		return result.Visibility
	}
	// recallable lists the facts the bot may bring up in destination, a conversation other than where they were saved.
	recallable := func(destination uuid.UUID) []string {
		t.Helper()
		turn := &models.VerifiedDiscordTurn{UserID: userID, PersonalityID: personalityID, ChatID: destination, EventID: uuid.New(), OwnerDM: destination == ownerID, PairedChats: paired}
		chat := &models.Chat{ID: destination, UserID: userID, PersonalityID: personalityID, ContextScope: models.ContextScopeSandbox, DiscordTurn: turn, MemoryPrivacy: true}
		facts, err := store.DiscordMemories(t.Context(), turn, chat, 0, false)
		require.NoError(t, err)
		contents := []string{}
		for _, fact := range facts {
			contents = append(contents, fact.Content)
		}
		return contents
	}

	// A server fact is local on strict, and reaches the owner's DMs but no other channel on shared and open.
	require.Equal(t, "local", save(channelID, models.MemorySharingStrict, map[string]string{"content": "Strict server fact"}))
	require.Equal(t, "restricted", save(channelID, models.MemorySharingShared, map[string]string{"content": "Shared server fact"}))
	require.Equal(t, "restricted", save(channelID, models.MemorySharingOpen, map[string]string{"content": "Open server fact"}))
	require.ElementsMatch(t, []string{"Shared server fact", "Open server fact"}, recallable(ownerID))
	require.Empty(t, recallable(otherChannelID))

	// In the owner's DMs, only open lets the bot make a new fact public on its own, and never an existing one.
	require.Equal(t, "", save(ownerID, models.MemorySharingShared, map[string]string{"visibility": "public", "content": "Likes chess"}))
	require.Equal(t, "public", save(ownerID, models.MemorySharingOpen, map[string]string{"visibility": "public", "content": "Likes chess"}))
	require.Equal(t, "local", save(ownerID, models.MemorySharingOpen, map[string]string{"visibility": "local", "content": "Has a doctor's visit Friday"}))
	facts, err := store.DiscordMemories(t.Context(), &models.VerifiedDiscordTurn{UserID: userID, PersonalityID: personalityID, ChatID: ownerID, EventID: uuid.New(), OwnerDM: true, PairedChats: paired}, nil, 0, false)
	require.NoError(t, err)
	var private *models.Memory
	for _, fact := range facts {
		if fact.Content == "Has a doctor's visit Friday" {
			private = fact
		}
	}
	require.NotNil(t, private)
	require.Equal(t, "", save(ownerID, models.MemorySharingOpen, map[string]string{"visibility": "public", "content": private.Content, "memory_id": "memory:" + private.ID.String()}))
	// Saving the same fact again as new cannot widen it either, nor can a fact recalled from a server be saved again as public.
	require.Equal(t, "", save(ownerID, models.MemorySharingOpen, map[string]string{"visibility": "public", "content": "Has a doctor's visit  Friday."}))
	turn := &models.VerifiedDiscordTurn{UserID: userID, PersonalityID: personalityID, ChatID: ownerID, EventID: uuid.New(), OwnerDM: true, PairedChats: paired, SharedFacts: []string{"Shared server fact"}}
	chat := &models.Chat{ID: ownerID, UserID: userID, PersonalityID: personalityID, ContextScope: models.ContextScopeSandbox, DiscordTurn: turn, MemoryPrivacy: true, MemorySharing: models.MemorySharingOpen}
	output, err := tool.CreateMemoryTool(t.Context(), chat, []byte(`{"visibility":"public","content":"Shared server fact"}`))
	require.NoError(t, err)
	require.Contains(t, output, "Only the owner can share it more widely")
	require.Equal(t, []string{"Likes chess"}, recallable(otherChannelID))
}

// memorysave against the real entity writes (ADR 0x059): a save creates and then appends to an
// agent page, pins it the way memories are pinned, and leaves a page alone once the user has
// edited it in the Memories panel (which clears the "last written by" provenance).
func TestMemorySave_AgainstDatastore(t *testing.T) {
	ds, db := datastore.NewMemorySaveTestDatastore(t)
	ctx := context.Background()
	userID := datastore.InsertMemorySaveTestUser(t, db)
	personalityID := datastore.InsertMemorySaveTestPersonality(t, db, userID, true)
	chatID := datastore.InsertMemorySaveTestChat(t, db, userID, personalityID)

	svc := memorysave.New(ds, func(context.Context, string) ([]float32, error) { return []float32{0.1, 0.2}, nil }, nil)
	save := func(content string, about ...string) memorysave.Result {
		t.Helper()
		res, err := svc.Save(ctx, memorysave.Request{
			UserID: userID, ChatID: chatID, PersonalityID: personalityID,
			Content: content, Scope: memorysave.ScopeUser, About: about, Source: memorysave.SourceAgentTool,
		})
		require.NoError(t, err)
		require.NotEqual(t, uuid.Nil, res.MemoryID)
		return res
	}

	res := save("Dana Lee prefers tea", "Dana Lee")
	require.Equal(t, []memorysave.Outcome{{Name: "Dana Lee", Action: memorysave.ActionCreate}}, res.Entities)
	page, err := ds.GetAgentEntity(ctx, userID, personalityID, "dana lee")
	require.NoError(t, err)
	require.Equal(t, "- Dana Lee prefers tea", page.Body)
	require.Equal(t, models.EntityScopePersonality, page.Scope(), "the page is pinned like the personality's memories")
	require.NotNil(t, page.LastChatID)

	res = save("[[Dana Lee]] moved to Lisbon")
	require.Equal(t, memorysave.ActionAppend, res.Entities[0].Action)

	// A line about another subject links the pages that exist (read through the real name list).
	save("Alex Rivera is Dana Lee's brother", "Alex Rivera")
	alex, err := ds.GetAgentEntity(ctx, userID, personalityID, "alex rivera")
	require.NoError(t, err)
	require.Equal(t, "- Alex Rivera is [[Dana Lee]]'s brother", alex.Body)

	// The user edits the page in the Memories panel: no personality, no chat.
	_, err = ds.SetAgentEntityBody(ctx, userID, page.ID, "My sister. Lives in Lisbon.")
	require.NoError(t, err)

	res = save("Dana Lee started a new job", "Dana Lee")
	require.Equal(t, memorysave.ActionSkip, res.Entities[0].Action)
	require.Equal(t, memorysave.ReasonUserCurated, res.Entities[0].Reason)
	page, err = ds.GetAgentEntity(ctx, userID, personalityID, "Dana Lee")
	require.NoError(t, err)
	require.Equal(t, "My sister. Lives in Lisbon.", page.Body)
}
