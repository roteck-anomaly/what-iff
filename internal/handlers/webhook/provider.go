package webhook

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
	"github.com/theimaginaryfoundation/what-iff/internal/storage"
)

type Provider interface {
	SaveDiscordImagePermissions(ctx context.Context, pairing *models.VerifiedDiscordTurn, changes map[uuid.UUID]bool) error
	DiscordPrompts(ctx context.Context, userID, chatID, personalityID uuid.UUID, edit *models.DiscordPrompts) (*models.DiscordPrompts, error)
	DiscordMemorySharing(ctx context.Context, userID, personalityID uuid.UUID, level *models.MemorySharing) (models.MemorySharing, error)
	CreatePersonality(ctx context.Context, userID uuid.UUID, personality models.Personality) (*models.Personality, error)
	CreateChat(ctx context.Context, userID uuid.UUID, chat models.Chat) (*models.Chat, error)
	ArchiveDiscordFacts(ctx context.Context, pairing *models.VerifiedDiscordTurn, since *time.Time, revision string) (int, string, error)
	ListModelsForUser(ctx context.Context, userID uuid.UUID) ([]*models.Model, error)
	GetChat(ctx context.Context, userID, chatID uuid.UUID) (*models.Chat, error)
	IsExternalRelayChat(ctx context.Context, userID, chatID uuid.UUID) (bool, error)
	DiscordMemories(ctx context.Context, pairing *models.VerifiedDiscordTurn, destination *models.Chat, offset int, archived bool) ([]*models.Memory, error)
	EditDiscordMemory(ctx context.Context, pairing *models.VerifiedDiscordTurn, action string, edit models.DiscordMemoryEdit) error
	CreateWebhookToken(ctx context.Context, userID uuid.UUID, name string, scopes []models.WebhookScope) (*models.WebhookToken, string, error)
	ListWebhookTokens(ctx context.Context, userID uuid.UUID) ([]*models.WebhookToken, error)
	RevokeWebhookToken(ctx context.Context, userID, tokenID uuid.UUID) error
	CreateChatMessage(ctx context.Context, userID uuid.UUID, chatMessage models.ChatMessage) (*models.ChatMessage, error)

	// Reads, behind the chat:read scope. These are the same datastore calls the session handlers
	// use, so ownership is enforced in the query: a record that belongs to another account is
	// indistinguishable from one that does not exist.
	ListChats(ctx context.Context, userID uuid.UUID, page, pageSize int, filters models.ChatFilters) (*models.PaginatedResponse, error)
	ListPersonalities(ctx context.Context, userID uuid.UUID, page, pageSize int, filters models.PersonalityFilters) (*models.PaginatedResponse, error)
	ListChatMessages(ctx context.Context, userID, chatID uuid.UUID, page, pageSize int, filters models.ChatMessageFilters) (*models.PaginatedResponse, error)
	ListChatMessagesBefore(ctx context.Context, userID, chatID uuid.UUID, beforeSentAt time.Time, beforeID uuid.UUID, pageSize int, filters models.ChatMessageFilters) (*models.PaginatedResponse, error)
	GetChatMessage(ctx context.Context, userID, messageID uuid.UUID) (*models.ChatMessage, error)
	GetChatSummary(ctx context.Context, userID, chatID uuid.UUID) (*models.ChatSummary, error)
	GetJob(ctx context.Context, userID, jobID uuid.UUID) (*models.Job, error)
}

type MessageAgent interface {
	DiscordModelAssignments(ctx context.Context, chat *models.Chat, paired []uuid.UUID) models.DiscordAssignments
	FileStore() storage.FileStore
	Complete(ctx context.Context, request models.CompletionRequest) (*models.Completion, error)
	HandleUserMessage(ctx context.Context, request models.ChatMessage) (*models.ChatMessageResponse, error)
	HandleAgentJobPromptAsync(ctx context.Context, chatID uuid.UUID, prompt string, modelOverrideID *uuid.UUID, personalityOverrideID *uuid.UUID) (*models.ChatMessageResponse, error)
	HandleAgentJobPrompt(ctx context.Context, chatID uuid.UUID, prompt string, modelOverrideID *uuid.UUID, personalityOverrideID *uuid.UUID, ritualIDs []uuid.UUID, trackingJob *models.Job) (*models.ChatMessage, error)
}
