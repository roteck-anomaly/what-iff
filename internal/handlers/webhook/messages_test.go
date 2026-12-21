package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"github.com/theimaginaryfoundation/what-iff/internal/datastore"
	"github.com/theimaginaryfoundation/what-iff/internal/middleware"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
	"github.com/theimaginaryfoundation/what-iff/internal/storage"
	"go.uber.org/zap"
)

type mockProvider struct {
	Provider
	createChatMessageFn func(ctx context.Context, userID uuid.UUID, chatMessage models.ChatMessage) (*models.ChatMessage, error)
	createTokenFn       func(ctx context.Context, userID uuid.UUID, name string, scopes []models.WebhookScope) (*models.WebhookToken, string, error)

	// Reads (see reads_test.go). Each records what the handler asked for.
	listChatsFn          func(ctx context.Context, userID uuid.UUID, page, pageSize int, filters models.ChatFilters) (*models.PaginatedResponse, error)
	listPersonalitiesFn  func(ctx context.Context, userID uuid.UUID, page, pageSize int, filters models.PersonalityFilters) (*models.PaginatedResponse, error)
	listMessagesFn       func(ctx context.Context, userID, chatID uuid.UUID, page, pageSize int, filters models.ChatMessageFilters) (*models.PaginatedResponse, error)
	listMessagesBeforeFn func(ctx context.Context, userID, chatID uuid.UUID, beforeSentAt time.Time, beforeID uuid.UUID, pageSize int, filters models.ChatMessageFilters) (*models.PaginatedResponse, error)
	getMessageFn         func(ctx context.Context, userID, messageID uuid.UUID) (*models.ChatMessage, error)
	getSummaryFn         func(ctx context.Context, userID, chatID uuid.UUID) (*models.ChatSummary, error)
	getJobFn             func(ctx context.Context, userID, jobID uuid.UUID) (*models.Job, error)
}

func (m *mockProvider) CreateWebhookToken(ctx context.Context, userID uuid.UUID, name string, scopes []models.WebhookScope) (*models.WebhookToken, string, error) {
	if m.createTokenFn != nil {
		return m.createTokenFn(ctx, userID, name, scopes)
	}
	return nil, "", errors.New("not implemented")
}

func (m *mockProvider) ListWebhookTokens(ctx context.Context, userID uuid.UUID) ([]*models.WebhookToken, error) {
	return nil, errors.New("not implemented")
}

func (m *mockProvider) RevokeWebhookToken(ctx context.Context, userID, tokenID uuid.UUID) error {
	return errors.New("not implemented")
}

func (m *mockProvider) CreateChatMessage(ctx context.Context, userID uuid.UUID, chatMessage models.ChatMessage) (*models.ChatMessage, error) {
	if m.createChatMessageFn != nil {
		return m.createChatMessageFn(ctx, userID, chatMessage)
	}
	return nil, errors.New("not implemented")
}

type mockAgent struct {
	MessageAgent
	handleUserMessageFn     func(ctx context.Context, request models.ChatMessage) (*models.ChatMessageResponse, error)
	handleBackgroundAsyncFn func(ctx context.Context, chatID uuid.UUID, prompt string, modelOverrideID *uuid.UUID, personalityOverrideID *uuid.UUID) (*models.ChatMessageResponse, error)
	lastUserMessageInput    *models.ChatMessage
	lastBackgroundPrompt    string
	lastBackgroundChatID    uuid.UUID
}

func (m *mockAgent) HandleUserMessage(ctx context.Context, request models.ChatMessage) (*models.ChatMessageResponse, error) {
	msg := request
	m.lastUserMessageInput = &msg
	if m.handleUserMessageFn != nil {
		return m.handleUserMessageFn(ctx, request)
	}
	return nil, errors.New("not implemented")
}

func (m *mockAgent) HandleAgentJobPrompt(ctx context.Context, chatID uuid.UUID, prompt string, modelOverrideID *uuid.UUID, personalityOverrideID *uuid.UUID, ritualIDs []uuid.UUID, trackingJob *models.Job) (*models.ChatMessage, error) {
	return nil, errors.New("not implemented")
}

func (m *mockAgent) HandleAgentJobPromptAsync(ctx context.Context, chatID uuid.UUID, prompt string, modelOverrideID *uuid.UUID, personalityOverrideID *uuid.UUID) (*models.ChatMessageResponse, error) {
	m.lastBackgroundPrompt = prompt
	m.lastBackgroundChatID = chatID
	if m.handleBackgroundAsyncFn != nil {
		return m.handleBackgroundAsyncFn(ctx, chatID, prompt, modelOverrideID, personalityOverrideID)
	}
	return nil, errors.New("not implemented")
}

func newWebhookRequest(t *testing.T, body any, chatID uuid.UUID) *http.Request {
	t.Helper()
	bodyBytes, err := json.Marshal(body)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/chat/"+chatID.String()+"/messages", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req = mux.SetURLVars(req, map[string]string{"chatId": chatID.String()})
	return req
}

func TestSendChatMessage_Unauthorized(t *testing.T) {
	t.Parallel()

	h := NewHandler(&mockProvider{}, &mockAgent{}, zap.NewNop())
	rec := httptest.NewRecorder()
	req := newWebhookRequest(t, map[string]any{
		"mode":    "user",
		"message": "hello",
	}, uuid.New())

	h.SendChatMessage(rec, req)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestSendChatMessage_UserMode(t *testing.T) {
	t.Parallel()

	chatID := uuid.New()
	userID := uuid.New()
	agent := &mockAgent{
		handleUserMessageFn: func(ctx context.Context, request models.ChatMessage) (*models.ChatMessageResponse, error) {
			return &models.ChatMessageResponse{
				ID:    uuid.New(),
				JobID: "job-123",
				Type:  "chat_message",
			}, nil
		},
	}
	h := NewHandler(&mockProvider{}, agent, zap.NewNop())

	req := newWebhookRequest(t, map[string]any{
		"mode":    "user",
		"message": "hello webhook",
	}, chatID)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rec := httptest.NewRecorder()

	h.SendChatMessage(rec, req)
	require.Equal(t, http.StatusAccepted, rec.Code)
	require.NotNil(t, agent.lastUserMessageInput)
	require.Equal(t, chatID, agent.lastUserMessageInput.ChatID)
	require.Equal(t, models.MessageOriginUser, agent.lastUserMessageInput.Origin)
}

func TestSendChatMessage_AssistantMode(t *testing.T) {
	t.Parallel()

	chatID := uuid.New()
	userID := uuid.New()
	provider := &mockProvider{
		createChatMessageFn: func(ctx context.Context, gotUserID uuid.UUID, chatMessage models.ChatMessage) (*models.ChatMessage, error) {
			require.Equal(t, userID, gotUserID)
			require.Equal(t, chatID, chatMessage.ChatID)
			require.Equal(t, models.MessageOriginAssistant, chatMessage.Origin)
			require.Equal(t, "none", chatMessage.GenerationModel)
			require.Equal(t, "webhook", chatMessage.GenerationPersonality)
			return &models.ChatMessage{ID: uuid.New()}, nil
		},
	}
	h := NewHandler(provider, &mockAgent{}, zap.NewNop())

	req := newWebhookRequest(t, map[string]any{
		"mode":    "assistant",
		"message": "assistant payload",
	}, chatID)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rec := httptest.NewRecorder()

	h.SendChatMessage(rec, req)
	require.Equal(t, http.StatusCreated, rec.Code)
}

func TestSendChatMessage_BackgroundMode(t *testing.T) {
	t.Parallel()

	modelID := uuid.New()
	tests := []struct {
		name    string
		modelID *uuid.UUID
	}{
		{name: "without model override"},
		{name: "with model override", modelID: &modelID},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chatID := uuid.New()
			userID := uuid.New()
			agent := &mockAgent{
				handleBackgroundAsyncFn: func(ctx context.Context, gotChatID uuid.UUID, prompt string, modelOverrideID *uuid.UUID, personalityOverrideID *uuid.UUID) (*models.ChatMessageResponse, error) {
					require.Equal(t, chatID, gotChatID)
					require.Equal(t, "run now", prompt)
					require.Equal(t, tt.modelID, modelOverrideID)
					require.Nil(t, personalityOverrideID)
					jobID := uuid.New()
					return &models.ChatMessageResponse{
						ID:    jobID,
						JobID: jobID.String(),
						Type:  "agent_job_run",
					}, nil
				},
			}
			h := NewHandler(&mockProvider{}, agent, zap.NewNop())

			body := map[string]any{
				"mode":    "background",
				"message": "run now",
			}
			if tt.modelID != nil {
				body["model_id"] = tt.modelID
			}
			req := newWebhookRequest(t, body, chatID)
			req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
			rec := httptest.NewRecorder()

			h.SendChatMessage(rec, req)
			require.Equal(t, http.StatusAccepted, rec.Code)
		})
	}
}

func TestSendChatMessage_CrossUserChatNotFound(t *testing.T) {
	t.Parallel()

	chatID := uuid.New()
	userID := uuid.New()
	provider := &mockProvider{
		createChatMessageFn: func(ctx context.Context, _ uuid.UUID, _ models.ChatMessage) (*models.ChatMessage, error) {
			return nil, datastore.ErrChatNotFound
		},
	}
	h := NewHandler(provider, &mockAgent{}, zap.NewNop())

	req := newWebhookRequest(t, map[string]any{
		"mode":    "assistant",
		"message": "cross user attempt",
	}, chatID)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rec := httptest.NewRecorder()

	h.SendChatMessage(rec, req)
	require.Equal(t, http.StatusNotFound, rec.Code)
}

// This fixed synthetic request was signed by the Python bridge. It exercises
// UTF-8 and line breaks without reimplementing the signing algorithm in the test.
func TestOwnerDMProof(t *testing.T) {
	const timestamp = 1800000000
	binding := ownerDMBinding{
		UserID: uuid.MustParse("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"), ThreadID: uuid.MustParse("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"),
		PersonalityID: uuid.MustParse("cccccccc-cccc-4ccc-8ccc-cccccccccccc"), DiscordUserID: 111, DiscordBotID: 222, DiscordChannelID: 333,
		SigningKey: strings.Repeat("ab", 32),
	}
	request := models.WebhookChatMessageRequest{
		Mode: models.WebhookMessageModeOwnerDM, Message: "First line\n你好!", ClientTimezone: "America/Indiana/Indianapolis",
		OwnerDMProof: "v1.1800000000.444.a75bdae3d5117d440e78994e1e301046dd950afdeed26625ec6667075f78e43f",
	}
	path := t.TempDir() + "/pairings.json"
	t.Setenv("WHATIFF_OWNER_DM_BINDINGS", path)
	writePairings := func(pairings ...ownerDMBinding) {
		contents, err := json.Marshal(pairings)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, contents, 0600))
	}
	writePairings(binding)
	verified, allowed := verifyOwnerDM(binding.UserID, binding.ThreadID, request, timestamp)
	require.True(t, allowed)
	require.NotNil(t, verified)
	require.Equal(t, binding.PersonalityID, verified.PersonalityID)
	require.NotEqual(t, uuid.Nil, verified.EventID)

	// Every signed input is authoritative. Neither another destination nor
	// unsigned model context can borrow the proof for this message.
	denied := func(userID, chatID uuid.UUID, candidate models.WebhookChatMessageRequest, now int64) {
		t.Helper()
		result, ok := verifyOwnerDM(userID, chatID, candidate, now)
		require.False(t, ok)
		require.Nil(t, result)
	}
	denied(uuid.New(), binding.ThreadID, request, timestamp)
	denied(binding.UserID, uuid.New(), request, timestamp)
	denied(binding.UserID, binding.ThreadID, request, timestamp+61)
	denied(binding.UserID, binding.ThreadID, request, timestamp-61)
	changed := request
	changed.Message += "!"
	denied(binding.UserID, binding.ThreadID, changed, timestamp)
	changed = request
	changed.Rituals = []*models.Ritual{{}}
	denied(binding.UserID, binding.ThreadID, changed, timestamp)
	for _, mode := range []models.WebhookMessageMode{models.WebhookMessageModeUser, models.WebhookMessageModeAssistant, models.WebhookMessageModeBackground, models.WebhookMessageModeOwnerDM} {
		denied(binding.UserID, binding.ThreadID, models.WebhookChatMessageRequest{Mode: mode}, timestamp)
	}
	for _, field := range []string{"owner", "bot", "channel", "personality", "key"} {
		other := binding
		switch field {
		case "owner":
			other.DiscordUserID++
		case "bot":
			other.DiscordBotID++
		case "channel":
			other.DiscordChannelID++
		case "personality":
			other.PersonalityID = uuid.New()
		case "key":
			other.SigningKey = strings.Repeat("cd", 32)
		}
		writePairings(other)
		denied(binding.UserID, binding.ThreadID, request, timestamp)
	}
	writePairings(binding, binding)
	denied(binding.UserID, binding.ThreadID, request, timestamp)
	require.NoError(t, os.Remove(path))
	denied(binding.UserID, binding.ThreadID, request, timestamp)
}

// The reply download fixture records every object read. An assistant response can include a gallery reference
// beside its generated image. The object behind that reference must never even be requested from storage.
type discordFixture struct {
	*mockProvider
	storage.FileStore
	chat         *models.Chat
	keys         []string
	imageChanges map[uuid.UUID]bool
	sharing      *models.MemorySharing
}

func (fixture *discordFixture) DiscordMemorySharing(_ context.Context, _, _ uuid.UUID, level *models.MemorySharing) (models.MemorySharing, error) {
	fixture.sharing = level
	if level == nil {
		return models.MemorySharingShared, nil
	}
	return *level, nil
}

func (fixture *discordFixture) SaveDiscordImagePermissions(_ context.Context, _ *models.VerifiedDiscordTurn, changes map[uuid.UUID]bool) error {
	fixture.imageChanges = changes
	return nil
}

func (fixture *discordFixture) GetChat(context.Context, uuid.UUID, uuid.UUID) (*models.Chat, error) {
	return fixture.chat, nil
}

func (fixture *discordFixture) IsExternalRelayChat(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
	return false, nil
}

// Exercise each reasoning mode and the difference between a native model and a custom connection.
func (fixture *discordFixture) ListModelsForUser(context.Context, uuid.UUID) ([]*models.Model, error) {
	connectionID := uuid.New()
	return []*models.Model{
		{Name: "gpt-5", Provider: "openai", ReasoningSupport: models.ReasoningSupportOptional},
		{Name: "toggle", Provider: "xiaomi", ReasoningSupport: models.ReasoningSupportToggle},
		{Name: "always", Provider: "anthropic", ReasoningSupport: models.ReasoningSupportAlways},
		{ID: uuid.New(), Name: "plain", Provider: "google", VisionSupport: true, ReasoningSupport: models.ReasoningSupportNone},
		{Name: "gpt-5", Provider: "openai", ConnectionID: &connectionID, ReasoningSupport: models.ReasoningSupportOptional},
		{ID: uuid.New(), Name: "claude-sonnet-5-5", Provider: "anthropic", ConnectionID: &connectionID, ReasoningSupport: models.ReasoningSupportAlways},
		{Name: "removed", Deleted: true}, {Name: "voice", Kind: models.ModelKindSpeech},
	}, nil
}

func (fixture *discordFixture) DownloadFile(_ context.Context, key string) ([]byte, error) {
	fixture.keys = append(fixture.keys, key)
	return []byte("GIF89a"), nil
}

type discordMediaAgent struct {
	*mockAgent
	store storage.FileStore
}

func (agent *discordMediaAgent) FileStore() storage.FileStore { return agent.store }

// Exercise the real scoped route and dispatch. A guild message by the owner is
// still a guild event. Changing its text or moving its signature to the DM fails.
func TestSignedDiscordDispatch(t *testing.T) {
	binding := ownerDMBinding{UserID: testOwner, ThreadID: uuid.New(), PersonalityID: uuid.New(), DiscordUserID: 11, DiscordBotID: 22,
		DiscordChannelID: 33, SigningKey: strings.Repeat("aa", 32), Channels: []discordChannel{{GuildID: 44, ChannelID: 55, ThreadID: uuid.New()}}}
	path := t.TempDir() + "/pairings.json"
	t.Setenv("WHATIFF_OWNER_DM_BINDINGS", path)
	encoded, err := json.Marshal([]ownerDMBinding{binding})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, encoded, 0600))
	agent := &mockAgent{handleUserMessageFn: func(ctx context.Context, message models.ChatMessage) (*models.ChatMessageResponse, error) {
		return &models.ChatMessageResponse{ID: message.DiscordTurn.EventID, JobID: "test"}, nil
	}}
	archived := false
	fixture := &discordFixture{mockProvider: &mockProvider{}, chat: &models.Chat{PersonalityID: binding.PersonalityID, ContextScope: models.ContextScopeSandbox, Archived: &archived}}
	handler := NewHandler(fixture, &discordMediaAgent{mockAgent: agent, store: fixture}, zap.NewNop())
	post := func(scopes []models.WebhookScope, pathID, signatureID uuid.UUID, request discordRequest, alter bool) int {
		t.Helper()
		body, err := json.Marshal(request)
		require.NoError(t, err)
		key, err := hex.DecodeString(binding.SigningKey)
		require.NoError(t, err)
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte("v2\n" + signatureID.String() + "\n"))
		mac.Write(body)
		if alter {
			body = bytes.Replace(body, []byte("hello"), []byte("other"), 1)
		}
		incoming := httptest.NewRequest(http.MethodPost, "/webhooks/chat/"+pathID.String()+"/discord", bytes.NewReader(body))
		incoming.Header.Set("Authorization", "Bearer test")
		incoming.Header.Set("X-Discord-Bridge-Signature", hex.EncodeToString(mac.Sum(nil)))
		response := httptest.NewRecorder()
		readRouter(handler, scopes).ServeHTTP(response, incoming)
		// Inspect the signed response itself so missing arrays and an accidental null both fail the contract.
		if request.Action == "models" && response.Code == http.StatusOK {
			var catalog struct {
				Models []struct {
					Efforts       []string `json:"reasoning_efforts"`
					Tiers         []string `json:"service_tiers"`
					Limits        []int    `json:"output_token_limits"`
					ProviderLimit *int     `json:"provider_output_limit"`
					Vision        bool     `json:"vision"`
					Minimum       int      `json:"min_output_tokens"`
					Maximum       int      `json:"max_output_tokens"`
				} `json:"models"`
			}
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &catalog))
			require.Len(t, catalog.Models, 6)
			for index, expected := range [][]string{{"off", "low", "medium", "high"}, {"off", "medium"}, {"low", "medium", "high"}, {}, {}, {"low", "medium", "high"}} {
				require.Equal(t, expected, catalog.Models[index].Efforts)
				model := catalog.Models[index]
				require.Equal(t, models.MinTurnMaxOutputTokens, model.Minimum)
				if index == 3 {
					require.Equal(t, !request.IncludeOutputLimits, model.Vision)
				}
				if request.IncludeOutputLimits && index == 3 {
					require.Equal(t, 3000, model.Maximum)
					require.Equal(t, []int{512, 1024, 2048}, model.Limits)
				} else {
					require.Equal(t, 32768, model.Maximum)
					require.Equal(t, []int{512, 1024, 2048, 4096, 8192, 16384, 32768}, model.Limits)
				}
				if request.IncludeOutputLimits && index == 5 {
					require.Equal(t, 64000, *model.ProviderLimit)
				} else if index != 3 {
					require.Nil(t, model.ProviderLimit)
				}
				if index == 0 {
					require.Equal(t, []string{"priority", "flex"}, catalog.Models[index].Tiers)
				} else {
					require.Equal(t, []string{}, catalog.Models[index].Tiers)
				}
			}
		}
		return response.Code
	}
	event := discordRequest{Action: "message", Timestamp: time.Now().Unix(), UserID: testOwner, PersonalityID: binding.PersonalityID,
		OwnerID: 11, BotID: 22, ChannelID: 55, GuildID: 44, AuthorID: 11, OwnerAuthored: true, MessageID: 66, Message: "hello"}
	channel := binding.Channels[0].ThreadID
	// A valid signature on a guild message cannot authorize a tool change.
	// Only an explicit boolean on the owner route may target a paired sandbox.
	enabled := true
	permissions := event
	permissions.Action = "save_image_permissions"
	permissions.ImagePermissions = map[uuid.UUID]*bool{channel: &enabled}
	require.Equal(t, 403, post(models.AllWebhookScopes, channel, channel, permissions, false))
	permissions.GuildID, permissions.ChannelID = 0, 33
	require.Equal(t, 403, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, permissions, true))
	require.Nil(t, fixture.imageChanges)
	require.Equal(t, 200, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, permissions, false))
	require.Equal(t, map[uuid.UUID]bool{channel: true}, fixture.imageChanges)
	for _, changes := range []map[uuid.UUID]*bool{{}, {channel: nil}, {uuid.New(): &enabled}} {
		permissions.ImagePermissions = changes
		require.Equal(t, 403, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, permissions, false))
	}
	// Only the owner route reads or saves the sharing level, and only one of the three levels can be saved.
	sharing := event
	sharing.Action = "save_memory_sharing"
	open := models.MemorySharingOpen
	sharing.MemorySharing = &open
	require.Equal(t, 403, post(models.AllWebhookScopes, channel, channel, sharing, false))
	sharing.GuildID, sharing.ChannelID = 0, 33
	require.Equal(t, 200, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, sharing, false))
	require.Equal(t, &open, fixture.sharing)
	for _, level := range []models.MemorySharing{"", "everywhere"} {
		sharing.MemorySharing = &level
		require.Equal(t, 403, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, sharing, false))
	}
	sharing.MemorySharing = nil
	require.Equal(t, 403, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, sharing, false))
	sharing.Action = "memory_sharing"
	require.Equal(t, 200, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, sharing, false))
	require.Nil(t, fixture.sharing)
	for _, action := range []string{"new_personality", "new_sandbox", "prompts", "save_prompts", "memory_sharing", "save_memory_sharing", "list_archived", "archive_memory", "restore_memory", "delete_memory"} {
		event.Action = action
		require.Equal(t, 403, post(models.AllWebhookScopes, channel, channel, event, false))
	}
	event.Action = "message"
	event.Task.AgentLoop = "invalid"
	require.Equal(t, 403, post(models.AllWebhookScopes, channel, channel, event, false))
	event.Task.AgentLoop, event.Task.ContextDepth = "advanced", "invalid"
	require.Equal(t, 403, post(models.AllWebhookScopes, channel, channel, event, false))
	event.Task.ContextDepth = "extended"
	require.Equal(t, 403, post(readScopes, channel, channel, event, false))
	require.Equal(t, 403, post(writeScopes, channel, channel, event, false))
	require.Equal(t, 403, post(models.AllWebhookScopes, channel, channel, event, true))
	require.Equal(t, 403, post(models.AllWebhookScopes, binding.ThreadID, channel, event, false))
	require.Nil(t, agent.lastUserMessageInput)
	require.Equal(t, 202, post(models.AllWebhookScopes, channel, channel, event, false))
	require.False(t, agent.lastUserMessageInput.DiscordTurn.OwnerDM)
	// Media requires the original event, an account-owned job and its actual result in this sandbox.
	source := agent.lastUserMessageInput.DiscordTurn.EventID
	// The signed author decides whether update_character accepts a requested change, in a channel too.
	require.True(t, agent.lastUserMessageInput.DiscordTurn.OwnerAuthor)
	require.NotNil(t, agent.lastUserMessageInput.DiscordTurn.Character)
	event.AuthorID, event.MessageID = 77, 67
	require.Equal(t, 202, post(models.AllWebhookScopes, channel, channel, event, false))
	require.False(t, agent.lastUserMessageInput.DiscordTurn.OwnerAuthor)
	// The owner's message is the trigger, but someone else's message is bundled into the same turn.
	event.AuthorID, event.OwnerAuthored, event.MessageID = 11, false, 68
	require.Equal(t, 202, post(models.AllWebhookScopes, channel, channel, event, false))
	require.False(t, agent.lastUserMessageInput.DiscordTurn.OwnerAuthor)
	event.OwnerAuthored, event.MessageID = true, 66
	event.Action, event.JobID, event.ResultID = "media", uuid.New(), uuid.New()
	job := &models.Job{JobType: "chat_message", Reference: source.String(), ResultID: &event.ResultID}
	fixture.getJobFn = func(_ context.Context, userID, id uuid.UUID) (*models.Job, error) {
		require.Equal(t, testOwner, userID)
		require.Equal(t, event.JobID, id)
		return job, nil
	}
	reply := &models.ChatMessage{ID: event.ResultID, Origin: models.MessageOriginAssistant, ChatID: channel, Attachments: []*models.FileAttachment{
		{FileType: "image/gif", S3Key: "generated"},
		{FileType: "image/gif", S3Key: "reference", ContextOnly: true},
		{FileType: "image/gif", S3Key: "gallery", OriginalID: &event.JobID},
		{FileType: "text/plain", S3Key: "notes"},
	}}
	fixture.getMessageFn = func(_ context.Context, userID, id uuid.UUID) (*models.ChatMessage, error) {
		require.Equal(t, testOwner, userID)
		require.Equal(t, event.ResultID, id)
		return reply, nil
	}
	require.Equal(t, 200, post(models.AllWebhookScopes, channel, channel, event, false))
	event.MessageID++
	require.Equal(t, 403, post(models.AllWebhookScopes, channel, channel, event, false))
	event.MessageID--
	reply.ChatID = binding.ThreadID
	require.Equal(t, 403, post(models.AllWebhookScopes, channel, channel, event, false))
	reply.ChatID, reply.Origin = channel, models.MessageOriginUser
	require.Equal(t, 403, post(models.AllWebhookScopes, channel, channel, event, false))
	require.Equal(t, []string{"generated"}, fixture.keys)

	event.Action = "list"
	require.Equal(t, 403, post(models.AllWebhookScopes, channel, channel, event, false))
	event.Action, event.GuildID, event.ChannelID, event.AuthorID = "message", 0, 33, 77
	require.Equal(t, 403, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	event.AuthorID = 11
	require.Equal(t, 202, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	require.True(t, agent.lastUserMessageInput.DiscordTurn.OwnerDM)
	// Checkpoint assignments are signed like the message. Each note
	// accepts one selection and the image tool has a separate catalog.
	modelID := uuid.New()
	event.Utilities = []models.UtilityModelSetting{{Role: models.DiscordSummary, ModelID: &modelID}, {Role: models.DiscordScratchpad, ModelID: &modelID}}
	event.ImageModel = "image:google:test"
	require.Equal(t, 202, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	require.Equal(t, event.Utilities, agent.lastUserMessageInput.DiscordTurn.Utilities)
	require.Equal(t, event.ImageModel, agent.lastUserMessageInput.DiscordTurn.ImageModel)
	event.Utilities[1].Role = models.DiscordSummary
	require.Equal(t, 403, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	event.Utilities, event.ImageModel = nil, modelID.String()
	require.Equal(t, 403, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	event.ImageModel = ""
	// A fresh signed DM may select a paired channel by Discord ID. The agent
	// receives its sandbox ID only after the exact pairing has been checked.
	event.MemoryChannels = []string{"55"}
	require.Equal(t, 202, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	require.Equal(t, []uuid.UUID{channel}, agent.lastUserMessageInput.DiscordTurn.MemoryChannels)
	event.GuildID, event.ChannelID = 44, 55
	require.Equal(t, 403, post(models.AllWebhookScopes, channel, channel, event, false))
	event.GuildID, event.ChannelID = 0, 33
	for _, invalid := range [][]string{{"33"}, {"55", "55"}, {"55", "99"}, {channel.String()}} {
		event.MemoryChannels = invalid
		require.Equal(t, 403, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	}
	event.MemoryChannels, event.MemoryPublic = []string{"55"}, true
	require.Equal(t, 403, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	event.MemoryChannels = nil
	require.Equal(t, 202, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	require.True(t, agent.lastUserMessageInput.DiscordTurn.MemoryPublic)
	require.Empty(t, agent.lastUserMessageInput.DiscordTurn.MemoryChannels)
	event.MemoryPublic = false
	// Signing the owner route alone cannot turn an empty edit into a status change or deletion.
	for _, action := range []string{"archive_memory", "restore_memory", "delete_memory"} {
		event.Action = action
		require.Equal(t, 409, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	}
	event.Action = "models"
	refreshes := 0
	handler.OutputLimits = func(_ context.Context, userID uuid.UUID, available []*models.Model) map[uuid.UUID]models.ConnectionModelInfo {
		require.Equal(t, testOwner, userID)
		refreshes++
		return map[uuid.UUID]models.ConnectionModelInfo{available[3].ID: {OutputLimit: 3000, NoVision: true}, available[5].ID: {OutputLimit: 64000}}
	}
	require.Equal(t, 200, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	require.Zero(t, refreshes)
	event.IncludeOutputLimits = true
	require.Equal(t, 200, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	require.Equal(t, 1, refreshes)
	// Model management requires both scopes, the operator's signed owner
	// route and a deployment that permits accounts to manage connections.
	event.Action = "providers"
	require.Equal(t, 403, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	calls := 0
	handler.ManageChatModels = func(w http.ResponseWriter, r *http.Request, userID, connectionID uuid.UUID, enable []string, disable []uuid.UUID) {
		require.Equal(t, testOwner, userID)
		require.Equal(t, event.ConnectionID, connectionID)
		require.Equal(t, event.EnableModels, enable)
		calls++
		w.WriteHeader(http.StatusOK)
	}
	require.Equal(t, 200, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	event.Action, event.ConnectionID = "provider_models", uuid.New()
	require.Equal(t, 200, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	event.EnableModels = []string{"alpha"}
	require.Equal(t, 403, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	event.Action = "save_provider_models"
	require.Equal(t, 403, post(models.AllWebhookScopes[:1], binding.ThreadID, binding.ThreadID, event, false))
	require.Equal(t, 403, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, true))
	require.Equal(t, 200, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	event.GuildID, event.ChannelID = 44, 55
	require.Equal(t, 403, post(models.AllWebhookScopes, channel, channel, event, false))
	require.Equal(t, 3, calls)
	// A credential change must reach the configured handler only on a
	// valid signed owner request, never from a guild or through a menu read.
	event.Action, event.EnableModels = "remove_provider", nil
	event.ProviderChange = json.RawMessage(`{"current_password":"test"}`)
	handler.ManageProviders = func(w http.ResponseWriter, r *http.Request, userID uuid.UUID, action string, connectionID uuid.UUID, details json.RawMessage) {
		require.Equal(t, testOwner, userID)
		require.Equal(t, "remove_provider", action)
		require.Equal(t, event.ConnectionID, connectionID)
		require.JSONEq(t, string(event.ProviderChange), string(details))
		w.WriteHeader(http.StatusNoContent)
	}
	require.Equal(t, 403, post(models.AllWebhookScopes, channel, channel, event, false))
	event.GuildID, event.ChannelID = 0, 33
	require.Equal(t, 403, post(readScopes, binding.ThreadID, binding.ThreadID, event, false))
	require.Equal(t, 403, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, true))
	require.Equal(t, 204, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	event.Action, event.ConnectionID = "provider_settings", uuid.Nil
	require.Equal(t, 403, post(models.AllWebhookScopes, binding.ThreadID, binding.ThreadID, event, false))
	_, allowed := verifyOwnerDM(testOwner, channel, models.WebhookChatMessageRequest{Mode: models.WebhookMessageModeUser}, time.Now().Unix())
	require.False(t, allowed)
}
