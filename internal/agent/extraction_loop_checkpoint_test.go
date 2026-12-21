package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/theimaginaryfoundation/what-iff/ent"
	entmemory "github.com/theimaginaryfoundation/what-iff/ent/memory"
	entpersonality "github.com/theimaginaryfoundation/what-iff/ent/personality"
	"github.com/theimaginaryfoundation/what-iff/internal/agent/provider"
	"github.com/theimaginaryfoundation/what-iff/internal/agent/tools"
	"github.com/theimaginaryfoundation/what-iff/internal/datastore"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
)

// withExtractionLoop forces the extraction loop on for one test, as MEMORY_EXTRACTION_LOOP=on does.
func withExtractionLoop(t *testing.T, maxRounds int) {
	t.Helper()
	withExtractionLoopConfig(t, extractionLoopConfig{mode: extractionLoopForcedOn, maxRounds: maxRounds})
}

func withExtractionLoopConfig(t *testing.T, cfg extractionLoopConfig) {
	t.Helper()
	prev := extractionLoopSettings
	extractionLoopSettings = func() extractionLoopConfig { return cfg }
	t.Cleanup(func() { extractionLoopSettings = prev })
}

// responsesFunctionCalls is a Responses API body asking for the given calls (name, arguments).
func responsesFunctionCalls(t *testing.T, id string, calls ...[2]string) string {
	t.Helper()
	output := make([]map[string]any, 0, len(calls))
	for i, c := range calls {
		output = append(output, map[string]any{
			"type": "function_call", "id": "fc_" + string(rune('a'+i)), "call_id": "call_" + string(rune('a'+i)),
			"name": c[0], "arguments": c[1], "status": "completed",
		})
	}
	b, err := json.Marshal(map[string]any{
		"id": id, "object": "response", "created_at": 1, "model": "test", "status": "completed",
		"output": output,
		"usage":  map[string]int{"input_tokens": 5, "output_tokens": 7, "total_tokens": 12},
	})
	require.NoError(t, err)
	return string(b)
}

// extractionLoopServer is a fake OpenAI memory model for a whole checkpoint: the extraction loop's
// requests (they carry log_note) go to loop(round), everything else (scratchpad, summary, merge,
// the one-shot extraction) gets the checkpoint text.
type extractionLoopServer struct {
	mu        sync.Mutex
	bodies    []string
	loopCalls int
}

func (s *extractionLoopServer) start(t *testing.T, loop func(round int) (status int, body string)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		s.mu.Lock()
		s.bodies = append(s.bodies, body)
		isLoop := strings.Contains(body, `"log_note"`)
		if isLoop {
			s.loopCalls++
		}
		round := s.loopCalls
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if isLoop {
			status, out := loop(round)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(out))
			return
		}
		_, _ = w.Write([]byte(responseTextJSONBody("resp_other", "CHECKPOINT-TEXT")))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (s *extractionLoopServer) count(marker string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, b := range s.bodies {
		if strings.Contains(b, marker) {
			n++
		}
	}
	return n
}

// onlyCompactionEvent is the chat's one compaction event, loaded in full.
func onlyCompactionEvent(t *testing.T, ds *datastore.Datastore, userID, chatID uuid.UUID) *models.CompactionEvent {
	t.Helper()
	ctx := context.Background()
	page, err := ds.ListCompactionEvents(ctx, userID, 1, 10, &chatID, nil)
	require.NoError(t, err)
	require.Len(t, page.Results, 1)
	var id uuid.UUID
	switch ev := page.Results[0].(type) {
	case models.CompactionEvent:
		id = ev.ID
	case *models.CompactionEvent:
		id = ev.ID
	default:
		t.Fatalf("unexpected compaction event page item %T", ev)
	}
	full, err := ds.GetCompactionEvent(ctx, userID, id)
	require.NoError(t, err)
	return full
}

// withPersonality gives the fixture chat a personality: extraction runs only after a scratchpad
// update, and the scratchpad belongs to the personality.
func withPersonality(t *testing.T, ds *datastore.Datastore, client *ent.Client, userID uuid.UUID, chat *models.Chat) {
	t.Helper()
	ctx := context.Background()
	p, err := ds.CreatePersonality(ctx, userID, models.Personality{Name: "Ada", SystemPrompt: "You are Ada."})
	require.NoError(t, err)
	require.NoError(t, client.Chat.UpdateOneID(chat.ID).SetPersonalityID(p.ID).Exec(ctx))
	chat.PersonalityID = p.ID
}

func seedExtractionMemory(t *testing.T, client *ent.Client, userID uuid.UUID, content string) *models.Memory {
	t.Helper()
	row, err := client.Memory.Create().
		SetOwnerID(userID).
		SetContent(content).
		SetScope(entmemory.ScopeUser).
		SetType(entmemory.TypeContext).
		SetStatus(entmemory.StatusActive).
		Save(context.Background())
	require.NoError(t, err)
	return &models.Memory{ID: row.ID, Content: content, Scope: "User", Status: models.MemoryStatusActive, Type: models.MemoryTypeContext}
}

// A checkpoint with the loop on, the dedup and correction the loop exists for: the conversation
// mentions tea (already stored, but not loaded) and a move (contradicting a loaded memory). The model
// checks the store with find_context before writing, skips the tea memory it finds, archives the
// stale Berlin memory, and finishes. The archive is real, the one-shot extraction never runs, and the
// self-notes log on the compaction record shows every step.
func TestCheckpointExtractionLoop_ChecksBeforeWritingArchivesAndLogs(t *testing.T) {
	withExtractionLoop(t, 10)
	a, ds, client, userID, chat := newSkillsAgentFixture(t)
	ctx := withTestUtilityModels(context.Background())
	withPersonality(t, ds, client, userID, chat)
	a.recallTool = tools.NewRecallTool(ds, nil, nil, nil, zap.NewNop())

	berlin := seedExtractionMemory(t, client, userID, "Lives in Berlin")
	tea := seedExtractionMemory(t, client, userID, "Prefers tea over coffee")

	srv := &extractionLoopServer{}
	a.OpenAIProvider = newHTTPTestOpenAIProvider(srv.start(t, func(round int) (int, string) {
		switch round {
		case 1:
			return http.StatusOK, responsesFunctionCalls(t, "resp_loop_1",
				[2]string{"log_note", `{"kind":"intent","text":"Check whether the tea preference is stored before saving it."}`},
				[2]string{"find_context", `{"mode":"fetch","target":"memory:` + tea.ID.String() + `"}`},
			)
		case 2:
			return http.StatusOK, responsesFunctionCalls(t, "resp_loop_2",
				[2]string{"log_note", `{"kind":"skip","text":"Tea preference is already stored.","memory_ids":["memory:` + tea.ID.String() + `"]}`},
				[2]string{"archive_memory", `{"memory_id":"memory:` + berlin.ID.String() + `","reason":"moved to Lisbon"}`},
			)
		}
		return http.StatusOK, responseTextJSONBody("resp_loop_3", "Archived the Berlin memory; tea was already stored.")
	}).URL)

	userMsg, err := ds.CreateChatMessage(ctx, userID, models.ChatMessage{ChatID: chat.ID, Message: "I moved to Lisbon. Still on tea.", Origin: models.MessageOriginUser})
	require.NoError(t, err)
	reply, err := ds.CreateChatMessage(ctx, userID, models.ChatMessage{ChatID: chat.ID, Message: "Noted!", Origin: models.MessageOriginAssistant})
	require.NoError(t, err)

	chatCtx := &chatContext{chat: chat, liveMemories: []*models.Memory{berlin}}
	a.runCheckpointClaude(ctx, userID, userMsg, reply, chatCtx, 1, &provider.ModelContext{}, "test")

	assert.Equal(t, 3, srv.loopCalls, "two rounds of tools, then the closing reply")
	assert.Equal(t, 1, srv.count("memory:"+berlin.ID.String()+" (User) Lives in Berlin"), "the loaded memory is listed with its id once, in the first call")
	assert.Zero(t, srv.count(`"MemoryExtraction"`), "the one-shot extraction does not run")
	assert.Zero(t, srv.count(`"update_scratchpad"`), "the loop is never offered a scratchpad write")
	assert.GreaterOrEqual(t, srv.count(`"function_call_output"`), 2, "tool results go back to the model each round")

	archived, err := client.Memory.Get(ctx, berlin.ID)
	require.NoError(t, err)
	assert.Equal(t, entmemory.StatusInactive, archived.Status)
	kept, err := client.Memory.Get(ctx, tea.ID)
	require.NoError(t, err)
	assert.Equal(t, entmemory.StatusActive, kept.Status)
	n, err := client.Memory.Query().Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, n, "nothing new was written: the tea memory was a duplicate")

	ev := onlyCompactionEvent(t, ds, userID, chat.ID)
	log := ev.ExtractionLog
	require.NotNil(t, log, "the self-notes log is on the compaction record")
	assert.Equal(t, models.ExtractionModeLoop, log.Mode)
	assert.Equal(t, models.ExtractionStatusDone, log.Status)
	assert.Equal(t, 3, log.Rounds)
	assert.Equal(t, 10, log.MaxRounds)
	assert.Equal(t, testUtilityModel, log.Model)
	assert.Equal(t, "Archived the Berlin memory; tea was already stored.", log.Outcome)
	require.NotNil(t, log.FinishedAt)
	require.Len(t, log.Entries, 4)

	assert.Equal(t, models.ExtractionEntryIntent, log.Entries[0].Kind)
	assert.Equal(t, 1, log.Entries[0].Round)
	assert.Equal(t, "find_context", log.Entries[1].Tool)
	assert.Equal(t, "fetch: memory:"+tea.ID.String(), log.Entries[1].Summary)
	assert.Equal(t, []uuid.UUID{tea.ID}, log.Entries[1].MemoryIDs)
	assert.Empty(t, log.Entries[1].Error)
	assert.Equal(t, models.ExtractionEntrySkip, log.Entries[2].Kind)
	assert.Equal(t, 2, log.Entries[2].Round)
	assert.Equal(t, []uuid.UUID{tea.ID}, log.Entries[2].MemoryIDs)
	assert.Equal(t, "archive_memory", log.Entries[3].Tool)
	assert.Equal(t, []uuid.UUID{berlin.ID}, log.Entries[3].MemoryIDs)
	assert.Equal(t, "Lives in Berlin", log.Entries[3].Before)
	assert.Equal(t, "moved to Lisbon", log.Entries[3].Summary)
	assert.Empty(t, log.Entries[3].Error)

	// The log is an audit receipt, not a memory: none of its text reached the store.
	notes, err := client.Memory.Query().Where(entmemory.ContentContains("already stored")).Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, notes)
}

// A loop that cannot start (the memory model refuses the first call, e.g. no tool support) falls
// back to the one-shot extraction, and the log says so.
func TestCheckpointExtractionLoop_FirstCallFailureFallsBackToOneShot(t *testing.T) {
	withExtractionLoop(t, 10)
	a, ds, client, userID, chat := newSkillsAgentFixture(t)
	ctx := withTestUtilityModels(context.Background())
	withPersonality(t, ds, client, userID, chat)

	srv := &extractionLoopServer{}
	a.OpenAIProvider = newHTTPTestOpenAIProvider(srv.start(t, func(int) (int, string) {
		return http.StatusBadRequest, `{"error":{"message":"tools are not supported for this model","type":"invalid_request_error"}}`
	}).URL)

	userMsg, err := ds.CreateChatMessage(ctx, userID, models.ChatMessage{ChatID: chat.ID, Message: "hello", Origin: models.MessageOriginUser})
	require.NoError(t, err)
	reply, err := ds.CreateChatMessage(ctx, userID, models.ChatMessage{ChatID: chat.ID, Message: "hi", Origin: models.MessageOriginAssistant})
	require.NoError(t, err)

	a.runCheckpointClaude(ctx, userID, userMsg, reply, &chatContext{chat: chat}, 1, &provider.ModelContext{}, "test")

	assert.GreaterOrEqual(t, srv.loopCalls, 1)
	assert.Equal(t, 1, srv.count(`"MemoryExtraction"`), "the one-shot extraction ran instead")

	ev := onlyCompactionEvent(t, ds, userID, chat.ID)
	require.NotNil(t, ev.ExtractionLog)
	assert.Equal(t, models.ExtractionModeSingle, ev.ExtractionLog.Mode)
	assert.Contains(t, ev.ExtractionLog.Error, "one-shot extraction ran instead")
}

// With the loop off (the default: no deployment override, account not opted in), a checkpoint
// makes the one-shot extraction call and records no extraction log: behaviour is unchanged.
func TestCheckpointExtractionLoop_OffIsUnchanged(t *testing.T) {
	withExtractionLoopConfig(t, extractionLoopConfig{maxRounds: 10})
	a, ds, client, userID, chat := newSkillsAgentFixture(t)
	require.NoError(t, client.UserPreference.Create().SetUserID(userID).Exec(context.Background()))
	ctx := withTestUtilityModels(context.Background())
	withPersonality(t, ds, client, userID, chat)

	srv := &extractionLoopServer{}
	a.OpenAIProvider = newHTTPTestOpenAIProvider(srv.start(t, func(int) (int, string) {
		t.Fatal("the loop must not run when it is off")
		return 0, ""
	}).URL)

	userMsg, err := ds.CreateChatMessage(ctx, userID, models.ChatMessage{ChatID: chat.ID, Message: "hello", Origin: models.MessageOriginUser})
	require.NoError(t, err)
	reply, err := ds.CreateChatMessage(ctx, userID, models.ChatMessage{ChatID: chat.ID, Message: "hi", Origin: models.MessageOriginAssistant})
	require.NoError(t, err)
	a.runCheckpointClaude(ctx, userID, userMsg, reply, &chatContext{chat: chat}, 1, &provider.ModelContext{}, "test")

	assert.Zero(t, srv.loopCalls)
	assert.Equal(t, 1, srv.count(`"MemoryExtraction"`))
	ev := onlyCompactionEvent(t, ds, userID, chat.ID)
	assert.Nil(t, ev.ExtractionLog)
}

// Without a deployment override, the account's opt-in decides; MEMORY_EXTRACTION_LOOP=off wins
// over an opt-in, and a preference that cannot be read keeps the one-shot extraction.
func TestExtractionLoopOn_AccountOptInAndOverrides(t *testing.T) {
	a, _, client, userID, _ := newSkillsAgentFixture(t)
	ctx := context.Background()
	perUser := extractionLoopConfig{mode: extractionLoopPerUser, maxRounds: 10}

	assert.False(t, a.extractionLoopOn(ctx, userID, perUser), "no preferences row: unreadable, so off")

	prefs, err := client.UserPreference.Create().SetUserID(userID).Save(ctx)
	require.NoError(t, err)
	assert.False(t, a.extractionLoopOn(ctx, userID, perUser), "off by default")
	assert.True(t, a.extractionLoopOn(ctx, userID, extractionLoopConfig{mode: extractionLoopForcedOn}), "forced on for everyone")

	require.NoError(t, prefs.Update().SetExperimentalMemoryExtractionLoop(true).Exec(ctx))
	assert.True(t, a.extractionLoopOn(ctx, userID, perUser), "opted in")
	assert.False(t, a.extractionLoopOn(ctx, userID, extractionLoopConfig{mode: extractionLoopForcedOff}), "forced off beats the opt-in")
}

// An account that opted in gets the loop at its checkpoints with no deployment override.
func TestCheckpointExtractionLoop_RunsForAnAccountThatOptedIn(t *testing.T) {
	withExtractionLoopConfig(t, extractionLoopConfig{mode: extractionLoopPerUser, maxRounds: 10})
	a, ds, client, userID, chat := newSkillsAgentFixture(t)
	ctx := withTestUtilityModels(context.Background())
	require.NoError(t, client.UserPreference.Create().SetUserID(userID).SetExperimentalMemoryExtractionLoop(true).Exec(ctx))
	withPersonality(t, ds, client, userID, chat)

	srv := &extractionLoopServer{}
	a.OpenAIProvider = newHTTPTestOpenAIProvider(srv.start(t, func(int) (int, string) {
		return http.StatusOK, responseTextJSONBody("resp_done", "Nothing new worth keeping.")
	}).URL)

	userMsg, err := ds.CreateChatMessage(ctx, userID, models.ChatMessage{ChatID: chat.ID, Message: "hello", Origin: models.MessageOriginUser})
	require.NoError(t, err)
	reply, err := ds.CreateChatMessage(ctx, userID, models.ChatMessage{ChatID: chat.ID, Message: "hi", Origin: models.MessageOriginAssistant})
	require.NoError(t, err)
	a.runCheckpointClaude(ctx, userID, userMsg, reply, &chatContext{chat: chat}, 1, &provider.ModelContext{}, "test")

	assert.Equal(t, 1, srv.loopCalls)
	assert.Zero(t, srv.count(`"MemoryExtraction"`), "the loop replaced the one-shot extraction")
	ev := onlyCompactionEvent(t, ds, userID, chat.ID)
	require.NotNil(t, ev.ExtractionLog)
	assert.Equal(t, models.ExtractionModeLoop, ev.ExtractionLog.Mode)
	assert.Equal(t, models.ExtractionStatusDone, ev.ExtractionLog.Status)
}

// ----[ Checkpoints with verified sources ]----\

// Exercise both checkpoint entry points against a local model stand-in. A stale
// snippet, a raw turn and a response chain must never become hidden inputs.
func TestCheckpointUsesOnlyVerifiedFacts(t *testing.T) {
	for _, entry := range []string{"OpenAI", "Claude", "Separate", "Same selection", "Scratchpad unavailable"} {
		t.Run(entry, func(t *testing.T) {
			agent, store, client, userID, chat := newSkillsAgentFixture(t)
			ctx := withTestUtilityModels(context.Background())
			withPersonality(t, store, client, userID, chat)
			// The fixture omits PostgreSQL vector tables. SQLite can store the
			// mock vector as text because this test never performs vector search.
			_, err := client.ExecContext(ctx, "CREATE TABLE embeddings (id uuid PRIMARY KEY, embedding text NOT NULL, embedding_memory uuid NOT NULL)")
			require.NoError(t, err)
			fact := seedExtractionMemory(t, client, userID, "Verified tea preference")
			audience := models.MemoryAudience{UserID: userID, PersonalityID: chat.PersonalityID, Visibility: models.MemoryVisibilityPublic}
			require.NoError(t, store.SetMemoryAudience(ctx, userID, fact.ID, audience))
			chat, err = store.GetChat(ctx, userID, chat.ID)
			require.NoError(t, err)
			require.True(t, chat.MemoryPrivacy)

			// Exercise the signed turn's pinned targets without real credentials.
			// The memory extractor retains the fixture's original model.
			split := entry == "Separate" || entry == "Scratchpad unavailable"
			if split || entry == "Same selection" {
				summary := utilityTarget{modelID: uuid.New(), name: "gpt-5.1", provider: "openai"}
				scratchpad := summary
				if split {
					scratchpad.modelID, scratchpad.name = uuid.New(), "gpt-5.2"
				}
				ctx = withUtilityTarget(ctx, models.DiscordSummary, summary)
				ctx = withUtilityTarget(ctx, models.DiscordScratchpad, scratchpad)
				chat.ScratchpadUpdatePrompt = "Keep the scratchpad in bullets."
			}

			// Both the summarizer and the embedding endpoint are local. Inspect
			// the exact outbound request before returning the two generated notes.
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(request.URL.Path, "/embeddings") {
					_, _ = io.WriteString(writer, `{"data":[{"index":0,"embedding":[0.2,0.5]}]}`)
					return
				}
				body, err := io.ReadAll(request.Body)
				assert.NoError(t, err)
				assert.NotContains(t, string(body), "UNVERIFIED")
				assert.NotContains(t, string(body), "previous_response_id")

				// The owner's request contains two independent facts. Only the cup
				// can enter local grouping, even if extraction repeats the waffles.
				if strings.Contains(string(body), "MemoryExtraction") {
					assert.Contains(t, string(body), "My cup is blue")
					assert.NotContains(t, string(body), fact.Content)
					_, _ = io.WriteString(writer, responseTextJSONBody("resp_extract", `{\"memories\":[{\"content\":\"The user loves waffles with peach syrup.\",\"scope\":\"Chat\",\"confidence\":\"high\"},{\"content\":\"Blue cup\",\"scope\":\"User\",\"confidence\":\"high\"},{\"content\":\"Cup is blue\",\"scope\":\"Chat\",\"confidence\":\"high\"}]}`))
					return
				}
				assert.NotContains(t, string(body), "peach syrup")
				assert.NotContains(t, string(body), "My cup is blue")
				if strings.Contains(string(body), "MemoryMergeGrouping") {
					assert.NotContains(t, string(body), fact.Content)
					assert.Equal(t, 2, strings.Count(string(body), "[scope=Chat]"))
					_, _ = io.WriteString(writer, responseTextJSONBody("resp_group", `{\"groups\":[{\"member_indices\":[0,1],\"relation\":\"merge\",\"canonical_content\":\"Owns a blue cup\",\"scope\":\"Chat\",\"confidence\":\"high\"}]}`))
					return
				}

				// The note writer sees the complete verified set, including
				// the stored result of the local fold and the public fact.
				assert.Equal(t, 1, strings.Count(string(body), fact.Content))
				assert.Contains(t, string(body), "Owns a blue cup")
				if split {
					assert.NotContains(t, string(body), "Likes tea")
					if strings.Contains(string(body), "Write only a compact summary") {
						assert.Contains(t, string(body), "gpt-5.1")
						assert.NotContains(t, string(body), "in bullets")
						_, _ = io.WriteString(writer, responseTextJSONBody("resp_summary", "Likes tea"))
					} else {
						assert.Contains(t, string(body), "gpt-5.2")
						assert.Contains(t, string(body), "in bullets")
						if entry == "Scratchpad unavailable" {
							writer.WriteHeader(http.StatusBadRequest)
							return
						}
						_, _ = io.WriteString(writer, responseTextJSONBody("resp_scratchpad", "Offer tea"))
					}
					return
				}
				if entry == "Same selection" {
					assert.Contains(t, string(body), "CheckpointNotes")
					assert.Contains(t, string(body), "gpt-5.1")
				}
				_, _ = io.WriteString(writer, responseTextJSONBody("resp_notes", `{\"summary\":\"Likes tea\",\"scratchpad\":\"Offer tea\"}`))
			}))
			defer server.Close()
			agent.OpenAIProvider = newHTTPTestOpenAIProvider(server.URL)
			embeddingClient := openai.NewClient(option.WithAPIKey("test-key"), option.WithBaseURL(server.URL))
			agent.memoryTool = tools.NewVectorStoreMemoryTool(store, &embeddingClient, zap.NewNop())

			_, err = store.CreateChatMessage(ctx, userID, models.ChatMessage{ChatID: chat.ID, Message: "UNVERIFIED excluded turn", Origin: models.MessageOriginUser, ExcludeFromMemory: true})
			require.NoError(t, err)
			message, err := store.CreateChatMessage(ctx, userID, models.ChatMessage{ChatID: chat.ID, Message: "My cup is blue. Remember I love waffles with peach syrup. Keep that between us.", Origin: models.MessageOriginUser})
			require.NoError(t, err)
			// The memory tool saves this after the original recall snapshot. Do
			// not include it in liveMemories or MemoryRefs for this checkpoint.
			private := models.MemoryAudience{UserID: userID, PersonalityID: chat.PersonalityID, Visibility: models.MemoryVisibilityPrivate}
			waffles, err := store.CreateMemory(ctx, userID, models.Memory{ChatID: chat.ID, Scope: "Chat", Content: "The user loves waffles with peach syrup.", Audience: &private}, nil, chat.PersonalityID)
			require.NoError(t, err)
			reply, err := store.CreateChatMessage(ctx, userID, models.ChatMessage{ChatID: chat.ID, Message: "UNVERIFIED reply", Origin: models.MessageOriginAssistant})
			require.NoError(t, err)
			responseID := "UNVERIFIED chain"
			reply.ResponseID = &responseID
			turn := &chatContext{chat: chat, liveMemories: []*models.Memory{fact}}
			modelContext := &provider.ModelContext{MemoryRefs: []provider.ContextMemoryRef{{MemoryID: fact.ID.String(), Content: "UNVERIFIED cached copy"}}}
			modelContext.Append(provider.SegmentKindHistoryTurn, provider.RoleAssistant, "UNVERIFIED history", false)
			if entry == "Claude" {
				agent.runCheckpointClaude(ctx, userID, message, reply, turn, 1, modelContext, "test")
			} else {
				agent.runCheckpointOpenAI(ctx, userID, message, reply, turn, 1, modelContext, "test")
			}

			// Reload through the normal prompt builder's datastore entry point.
			loaded, err := store.GetChat(ctx, userID, chat.ID)
			require.NoError(t, err)
			if entry == "Scratchpad unavailable" {
				require.Empty(t, loaded.CheckpointSummary)
				require.Empty(t, loaded.Scratchpad)
				require.Nil(t, loaded.LastCheckpointAt)
				return
			}
			require.Equal(t, "Likes tea", loaded.CheckpointSummary)
			require.Equal(t, "Offer tea", loaded.Scratchpad)
			require.Equal(t, 1, loaded.CheckpointUserMessageCount)
			require.NotNil(t, loaded.LastCheckpointAt)
			// The original record keeps its identity, text and visibility. The
			// only other thread fact must be the unrelated cup preference.
			original, err := client.Memory.Get(ctx, waffles.ID)
			require.NoError(t, err)
			require.Equal(t, waffles.Content, original.Content)
			require.Equal(t, waffles.Audience, original.Audience)
			require.Equal(t, entmemory.StatusActive, original.Status)
			require.NotContains(t, loaded.NoteMemoryIDs, waffles.ID)
			local, err := client.Memory.Query().Where(entmemory.ScopeEQ(entmemory.ScopeChat), entmemory.IDNEQ(waffles.ID)).Only(ctx)
			require.NoError(t, err)
			require.Equal(t, "Owns a blue cup", local.Content)
			require.NotNil(t, local.Audience)
			require.Equal(t, string(models.MemoryVisibilityLocal), local.Audience.Visibility)
			require.Equal(t, chat.PersonalityID, local.Audience.PersonalityID)
			require.Contains(t, loaded.NoteMemoryIDs, local.ID)
			require.Contains(t, loaded.NoteMemoryIDs, fact.ID)
		})
	}
}

// A checkpoint gives each new fact the rule the bot's sharing level sets for its place. Only the owner's DMs on open
// ask the memory model which facts are harmless, and only those become public.
func TestCheckpointFollowsMemorySharing(t *testing.T) {
	for _, entry := range []struct {
		name          string
		sharing       models.MemorySharing
		ownerDM       bool
		chess, doctor models.MemoryVisibility
	}{
		{"Open DM", models.MemorySharingOpen, true, models.MemoryVisibilityPublic, models.MemoryVisibilityLocal},
		{"Shared DM", models.MemorySharingShared, true, models.MemoryVisibilityLocal, models.MemoryVisibilityLocal},
		{"Open server", models.MemorySharingOpen, false, models.MemoryVisibilityRestricted, models.MemoryVisibilityRestricted},
		{"Strict server", models.MemorySharingStrict, false, models.MemoryVisibilityLocal, models.MemoryVisibilityLocal},
	} {
		t.Run(entry.name, func(t *testing.T) {
			agent, store, client, userID, chat := newSkillsAgentFixture(t)
			ctx := withTestUtilityModels(context.Background())
			withPersonality(t, store, client, userID, chat)
			_, err := client.ExecContext(ctx, "CREATE TABLE embeddings (id uuid PRIMARY KEY, embedding text NOT NULL, embedding_memory uuid NOT NULL)")
			require.NoError(t, err)
			require.NoError(t, client.Personality.UpdateOneID(chat.PersonalityID).SetMemoryPrivacy(true).SetMemorySharing(entpersonality.MemorySharing(entry.sharing)).Exec(ctx))
			chat, err = store.GetChat(ctx, userID, chat.ID)
			require.NoError(t, err)
			require.Equal(t, entry.sharing, chat.MemorySharing)
			chat.DiscordTurn = &models.VerifiedDiscordTurn{UserID: userID, PersonalityID: chat.PersonalityID, ChatID: chat.ID, EventID: uuid.New(), OwnerDM: entry.ownerDM, PairedChats: []uuid.UUID{chat.ID}}

			// The extractor marks the chess fact harmless in every case. Only the open DM may act on that.
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(request.URL.Path, "/embeddings") {
					_, _ = io.WriteString(writer, `{"data":[{"index":0,"embedding":[0.2,0.5]}]}`)
					return
				}
				body, err := io.ReadAll(request.Body)
				assert.NoError(t, err)
				if strings.Contains(string(body), "MemoryExtraction") {
					assert.Equal(t, entry.sharing == models.MemorySharingOpen && entry.ownerDM, strings.Contains(string(body), "shareable"))
					_, _ = io.WriteString(writer, responseTextJSONBody("resp_extract", `{\"memories\":[{\"content\":\"Likes chess\",\"scope\":\"Chat\",\"confidence\":\"high\",\"shareable\":true},{\"content\":\"Has a doctor visit on Friday\",\"scope\":\"Chat\",\"confidence\":\"high\",\"shareable\":false}]}`))
					return
				}
				_, _ = io.WriteString(writer, responseTextJSONBody("resp_notes", `{\"summary\":\"Chess and a visit\",\"scratchpad\":\"\"}`))
			}))
			defer server.Close()
			agent.OpenAIProvider = newHTTPTestOpenAIProvider(server.URL)
			embeddingClient := openai.NewClient(option.WithAPIKey("test-key"), option.WithBaseURL(server.URL))
			agent.memoryTool = tools.NewVectorStoreMemoryTool(store, &embeddingClient, zap.NewNop())

			message, err := store.CreateChatMessage(ctx, userID, models.ChatMessage{ChatID: chat.ID, Message: "I like chess. I have a doctor visit on Friday.", Origin: models.MessageOriginUser})
			require.NoError(t, err)
			reply, err := store.CreateChatMessage(ctx, userID, models.ChatMessage{ChatID: chat.ID, Message: "Noted.", Origin: models.MessageOriginAssistant})
			require.NoError(t, err)
			agent.runCheckpointClaude(ctx, userID, message, reply, &chatContext{chat: chat}, 1, &provider.ModelContext{}, "test")

			for content, visibility := range map[string]models.MemoryVisibility{"Likes chess": entry.chess, "Has a doctor visit on Friday": entry.doctor} {
				saved, err := client.Memory.Query().Where(entmemory.Content(content)).Only(ctx)
				require.NoError(t, err, content)
				require.Equal(t, string(visibility), saved.Audience.Visibility, content)
				if visibility == models.MemoryVisibilityRestricted {
					require.Equal(t, []uuid.UUID{chat.ID}, saved.Audience.AllowedChatIDs)
				} else {
					require.Empty(t, saved.Audience.AllowedChatIDs)
				}
			}
		})
	}
}

// ------- /
