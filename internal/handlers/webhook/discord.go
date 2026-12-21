package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"github.com/theimaginaryfoundation/what-iff/internal/handlers/handlerutils"
	"github.com/theimaginaryfoundation/what-iff/internal/metering"
	"github.com/theimaginaryfoundation/what-iff/internal/middleware"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
	"github.com/theimaginaryfoundation/what-iff/internal/modeltypes"
	"github.com/theimaginaryfoundation/what-iff/internal/relaykit"
)

// The bridge retains its own ceiling even when a provider reports a larger maximum.
const discordOutputLimit = 32768

// discordRequest carries one signed command from the local bridge. The raw body,
// including images and every ID, is authenticated before any command is acted on.
type discordRequest struct {
	IncludeAssignments  bool                         `json:"include_assignments,omitempty"`
	ImageModel          string                       `json:"image_model,omitempty"`
	ImagePermissions    map[uuid.UUID]*bool          `json:"image_permissions,omitempty"`
	Prompts             *models.DiscordPrompts       `json:"prompts,omitempty"`
	MemorySharing       *models.MemorySharing        `json:"memory_sharing,omitempty"`
	SetupName           string                       `json:"setup_name,omitempty"`
	SetupPrompt         string                       `json:"setup_prompt,omitempty"`
	SetupPersonalityID  uuid.UUID                    `json:"setup_personality_id,omitempty"`
	ProviderChange      json.RawMessage              `json:"provider_change,omitempty"`
	ConnectionID        uuid.UUID                    `json:"connection_id,omitempty"`
	EnableModels        []string                     `json:"enable_models,omitempty"`
	DisableModels       []uuid.UUID                  `json:"disable_models,omitempty"`
	IncludeOutputLimits bool                         `json:"include_output_limits,omitempty"`
	Remember            *bool                        `json:"remember"`
	MemoryChannels      []string                     `json:"memory_channels,omitempty"`
	MemoryPublic        bool                         `json:"memory_public,omitempty"`
	Since               *time.Time                   `json:"since"`
	Revision            string                       `json:"revision"`
	JobID               uuid.UUID                    `json:"job_id"`
	ResultID            uuid.UUID                    `json:"result_id"`
	Task                models.DiscordTask           `json:"task"`
	Utilities           []models.UtilityModelSetting `json:"utilities"`
	Action              string                       `json:"action"`
	Timestamp           int64                        `json:"timestamp"`
	UserID              uuid.UUID                    `json:"user_id"`
	PersonalityID       uuid.UUID                    `json:"personality_id"`
	OwnerID             uint64                       `json:"discord_user_id"`
	BotID               uint64                       `json:"discord_bot_id"`
	GuildID             uint64                       `json:"guild_id"`
	ChannelID           uint64                       `json:"discord_channel_id"`
	AuthorID            uint64                       `json:"author_id"`
	// OwnerAuthored is the bridge's statement that the owner wrote every message bundled into this turn.
	OwnerAuthored bool                      `json:"owner_authored"`
	MessageID     uint64                    `json:"message_id"`
	Message       string                    `json:"message"`
	Context       string                    `json:"context"`
	Images        [][]byte                  `json:"images"`
	Timezone      string                    `json:"client_timezone"`
	Edit          *models.DiscordMemoryEdit `json:"edit"`
	Offset        int                       `json:"offset"`
}

// Discord checks both scoped webhook authentication and the operator's independent
// pairing. The path selects the actual destination, never a caller-supplied DM flag.
func (h *Handler) Discord(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	userID, authenticated := middleware.GetUserIDFromContext(ctx)
	chatID, err := uuid.Parse(mux.Vars(r)["chatId"])
	deny := func() {
		handlerutils.RespondWithError(w, h.logger, http.StatusForbidden, handlerutils.CodeNotSet, "Discord pairing or request rejected", nil)
	}
	if !authenticated || err != nil {
		deny()
		return
	}
	binding, valid := discordBinding(chatID)
	if !valid || binding == nil || binding.UserID != userID {
		deny()
		return
	}

	// ----[ Authenticate the exact bytes and destination ]----\
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 9<<20))
	if err != nil {
		handlerutils.RespondWithError(w, h.logger, http.StatusRequestEntityTooLarge, handlerutils.CodeNotSet, "Discord request too large", nil)
		return
	}
	key, err := hex.DecodeString(binding.SigningKey)
	if err != nil || len(key) != 32 {
		deny()
		return
	}
	signature, err := hex.DecodeString(r.Header.Get("X-Discord-Bridge-Signature"))
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("v2\n" + chatID.String() + "\n"))
	mac.Write(body)
	var request discordRequest
	now := time.Now().Unix()
	if err != nil || !hmac.Equal(signature, mac.Sum(nil)) || json.Unmarshal(body, &request) != nil ||
		request.Timestamp < now-60 || request.Timestamp > now+60 || request.UserID != userID || request.PersonalityID != binding.PersonalityID ||
		request.BotID != binding.DiscordBotID || request.OwnerID != binding.DiscordUserID {
		deny()
		return
	}
	// ------- /

	// Only an event in the exact owner DM can receive the private grant.
	// Listing or editing facts is an operator action and never starts a DM turn.
	ownerDM := chatID == binding.ThreadID && request.GuildID == 0 && request.ChannelID == binding.DiscordChannelID
	paired := []uuid.UUID{binding.ThreadID}
	channel := false
	for _, route := range binding.Channels {
		paired = append(paired, route.ThreadID)
		if route.ThreadID == chatID && route.ChannelID == request.ChannelID && route.GuildID == request.GuildID {
			channel = true
		}
	}
	if !ownerDM && !channel {
		deny()
		return
	}
	turn := &models.VerifiedDiscordTurn{UserID: userID, ChatID: chatID, PersonalityID: binding.PersonalityID, PairedChats: paired}
	if request.Task.MaxOutputTokens < 0 || request.Task.MaxOutputTokens > discordOutputLimit || (request.Task.ReasoningEffort != "" && !request.Task.ReasoningEffort.Valid()) {
		deny()
		return
	}
	if request.Action == "message" {
		// Empty choices follow this sandbox's settings. Reject invalid values before a job is submitted.
		if (request.Task.AgentLoop != "" && !request.Task.AgentLoop.Valid()) || (request.Task.ContextDepth != "" && !request.Task.ContextDepth.Valid()) {
			deny()
			return
		}
		turn.Task, turn.Utilities, turn.Timezone, turn.Remember = request.Task, request.Utilities, request.Timezone, request.Remember
		if len(request.ImageModel) > 200 || (request.ImageModel != "" && !strings.HasPrefix(request.ImageModel, "image:")) {
			deny()
			return
		}
		turn.ImageModel = request.ImageModel
		roles := make(map[models.UtilityRole]bool)
		for _, choice := range turn.Utilities {
			if (choice.Role != models.UtilityRoleSimple && choice.Role != models.UtilityRoleMemory && choice.Role != models.UtilityRoleMemoryMerge &&
				choice.Role != models.DiscordSummary && choice.Role != models.DiscordScratchpad) ||
				roles[choice.Role] || choice.ModelID == nil || !choice.ServiceTier.Valid() || (choice.ReasoningEffort != "" && !choice.ReasoningEffort.Valid()) {
				deny()
				return
			}
			roles[choice.Role] = true
		}
		if request.AuthorID == 0 || request.AuthorID == binding.DiscordBotID || (ownerDM && request.AuthorID != binding.DiscordUserID) ||
			request.MessageID == 0 || strings.TrimSpace(request.Message) == "" || len(request.Message) > 32768 || len(request.Context) > 131072 || len(request.Images) > 8 {
			deny()
			return
		}
		for _, image := range request.Images {
			switch http.DetectContentType(image) {
			case "image/png", "image/jpeg", "image/gif", "image/webp":
			default:
				deny()
				return
			}
		}
		turn.OwnerDM, turn.Context, turn.Images = ownerDM, request.Context, request.Images
		// A channel turn can bundle several people's messages, so update_character accepts a requested
		// change only when the signed author is the owner and the bridge signed that the owner wrote all of them.
		// Only this message turn can record character changes for its reply.
		turn.OwnerAuthor = request.AuthorID == binding.DiscordUserID && request.OwnerAuthored
		turn.Character = &models.DiscordCharacterRecorder{}
		// ----[ Sharing requested in this one owner DM ]----\
		// Only the bridge can name destinations. Resolve every Discord ID against the
		// operator's current binding, excluding the DM, duplicates and partial matches.
		// A channel message, even from the owner, cannot carry these permissions.
		if request.MemoryPublic || len(request.MemoryChannels) != 0 {
			if !ownerDM || (request.MemoryPublic && len(request.MemoryChannels) != 0) {
				deny()
				return
			}
			turn.MemoryPublic = request.MemoryPublic
			destinations := make(map[string]uuid.UUID, len(binding.Channels))
			for _, route := range binding.Channels {
				destinations[strconv.FormatUint(route.ChannelID, 10)] = route.ThreadID
			}
			for _, channelID := range request.MemoryChannels {
				threadID, paired := destinations[channelID]
				if !paired {
					deny()
					return
				}
				turn.MemoryChannels = append(turn.MemoryChannels, threadID)
				delete(destinations, channelID)
			}
		}
		// ------- /
		// Use the same event namespace as the first version of the bridge.
		turn.EventID = uuid.NewSHA1(chatID, []byte("discord-dm:"+strconv.FormatUint(request.MessageID, 10)))
		message := models.WebhookChatMessageRequest{Message: request.Message, ClientTimezone: request.Timezone, Mode: models.WebhookMessageModeUser}
		h.handleWebhookUserMode(w, ctx, message, chatID, turn)
		return
	}

	// ----[ Pictures produced by this exact Discord exchange ]----\
	// A file ID, gallery path or model-supplied URL is never a download capability. The original event determines
	// the user message ID. Its job and resulting assistant message must both belong to the signed destination.
	if request.Action == "media" {
		if request.MessageID == 0 || request.JobID == uuid.Nil || request.ResultID == uuid.Nil {
			deny()
			return
		}
		chat, err := h.provider.GetChat(ctx, userID, chatID)
		if err != nil || !chat.IsSandboxed() || chat.Archived == nil || *chat.Archived || chat.PersonalityID != binding.PersonalityID {
			deny()
			return
		}
		if external, err := h.provider.IsExternalRelayChat(ctx, userID, chatID); err != nil || external {
			deny()
			return
		}
		source := uuid.NewSHA1(chatID, []byte("discord-dm:"+strconv.FormatUint(request.MessageID, 10)))
		job, err := h.provider.GetJob(ctx, userID, request.JobID)
		if err != nil || job.JobType != "chat_message" || job.Reference != source.String() || job.ResultID == nil || *job.ResultID != request.ResultID {
			deny()
			return
		}
		reply, err := h.provider.GetChatMessage(ctx, userID, request.ResultID)
		if err != nil || reply.ID != request.ResultID || reply.ChatID != chatID || reply.Origin != models.MessageOriginAssistant {
			deny()
			return
		}

		// Share the native relay's storage and size checks. Exclude existing gallery copies and files the agent merely
		// opened for reference, and verify the actual image bytes before returning anything to the bot.
		output := &models.ChatMessage{}
		for _, attachment := range reply.Attachments {
			if attachment != nil && !attachment.ContextOnly && attachment.OriginalID == nil && strings.HasPrefix(attachment.FileType, "image/") {
				output.Attachments = append(output.Attachments, attachment)
			}
		}
		files, skipped := relaykit.LoadReplyFiles(ctx, h.agent.FileStore(), output, 4, 8<<20, h.logger)
		images := make([][]byte, 0, len(files))
		for _, file := range files {
			switch http.DetectContentType(file.Data) {
			case "image/jpeg", "image/png", "image/gif", "image/webp":
				images = append(images, file.Data)
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, map[string]any{"images": images, "skipped": len(skipped) + len(files) - len(images)})
		return
	}
	// ------- /

	// ----[ Private panel and planning requests ]----\
	// These operations use the configured owner route, never a guild route.
	// In particular a scheduled plan cannot read the DM's history or memories.
	if !ownerDM || request.Offset < 0 || request.Offset > 1000000 {
		deny()
		return
	}
	chat, err := h.provider.GetChat(ctx, userID, chatID)
	if err != nil || !chat.IsSandboxed() || chat.Archived == nil || *chat.Archived || chat.PersonalityID != binding.PersonalityID {
		deny()
		return
	}
	for _, id := range paired {
		external, err := h.provider.IsExternalRelayChat(ctx, userID, id)
		if err != nil || external {
			deny()
			return
		}
	}
	switch request.Action {
	case "save_image_permissions":
		// Only the signed owner route can change sandbox tools. Accept explicit
		// switches for current destinations, never a replacement disabled-tools list.
		if len(request.ImagePermissions) == 0 || len(request.ImagePermissions) > len(paired) {
			deny()
			return
		}
		changes := make(map[uuid.UUID]bool, len(request.ImagePermissions))
		for destination, enabled := range request.ImagePermissions {
			if enabled == nil || !slices.Contains(paired, destination) {
				deny()
				return
			}
			changes[destination] = *enabled
		}
		if err := h.provider.SaveDiscordImagePermissions(ctx, turn, changes); err != nil {
			handlerutils.RespondWithError(w, h.logger, http.StatusConflict, handlerutils.CodeNotSet, "Reload the bot before editing image generation", nil)
			return
		}
		handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, map[string]bool{"saved": true})
	case "memory_sharing", "save_memory_sharing":
		// Only the signed owner route reads or changes how widely the bot shares the facts it saves on its own.
		if (request.Action == "save_memory_sharing") != (request.MemorySharing != nil) {
			deny()
			return
		}
		if level := request.MemorySharing; level != nil && *level != models.MemorySharingStrict && *level != models.MemorySharingShared && *level != models.MemorySharingOpen {
			deny()
			return
		}
		level, err := h.provider.DiscordMemorySharing(ctx, userID, binding.PersonalityID, request.MemorySharing)
		if err != nil {
			handlerutils.RespondWithError(w, h.logger, http.StatusConflict, handlerutils.CodeNotSet, "Reload the bot before changing memory sharing", nil)
			return
		}
		handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, map[string]models.MemorySharing{"memory_sharing": level})
	case "prompts", "save_prompts":
		// The signed DM binding supplies both IDs. A form cannot redirect a
		// scratchpad edit to a different conversation or personality.
		if (request.Action == "save_prompts") != (request.Prompts != nil) {
			deny()
			return
		}
		if edit := request.Prompts; edit != nil {
			if strings.TrimSpace(edit.SystemPrompt) == "" || edit.Revision == "" || models.UTF16CodeUnitCount(edit.SystemPrompt) > models.TextLimitHardMax ||
				models.UTF16CodeUnitCount(edit.Scratchpad) > models.TextLimitHardMax || models.UTF16CodeUnitCount(edit.ScratchpadUpdatePrompt) > models.TextLimitHardMax {
				deny()
				return
			}
		}
		prompts, err := h.provider.DiscordPrompts(ctx, userID, chatID, binding.PersonalityID, request.Prompts)
		if err != nil {
			handlerutils.RespondWithError(w, h.logger, http.StatusConflict, handlerutils.CodeNotSet, "Reload the bot prompts before editing", nil)
			return
		}
		handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, prompts)
	case "new_personality", "new_sandbox":
		// Only an already verified owner can provision another bot. Return one ID
		// at a time so a failed later step can reuse the object already created.
		name := strings.TrimSpace(request.SetupName)
		if name == "" || len([]rune(name)) > 100 {
			deny()
			return
		}
		if request.Action == "new_personality" {
			// A bot made for the bridge starts on shared: facts from its server channels can also come up in the owner's DMs.
			personality := models.Personality{Name: name, SystemPrompt: strings.TrimSpace(request.SetupPrompt), MemoryPrivacy: true, MemorySharing: models.MemorySharingShared}
			if request.SetupPersonalityID != uuid.Nil || models.NormalizeAndValidatePersonality(&personality) != nil {
				deny()
				return
			}
			created, err := h.provider.CreatePersonality(ctx, userID, personality)
			if err != nil {
				handlerutils.RespondWithError(w, h.logger, http.StatusBadRequest, handlerutils.CodeNotSet, "Cannot create personality", nil)
				return
			}
			handlerutils.RespondWithJSON(w, h.logger, http.StatusCreated, map[string]uuid.UUID{"id": created.ID})
			return
		}
		// The datastore checks ownership and applies its normal sandbox tool restrictions and default model.
		if request.SetupPersonalityID == uuid.Nil || request.SetupPrompt != "" {
			deny()
			return
		}
		created, err := h.provider.CreateChat(ctx, userID, models.Chat{Name: name, PersonalityID: request.SetupPersonalityID, ContextScope: models.ContextScopeSandbox})
		if err != nil {
			handlerutils.RespondWithError(w, h.logger, http.StatusBadRequest, handlerutils.CodeNotSet, "Cannot create sandbox", nil)
			return
		}
		handlerutils.RespondWithJSON(w, h.logger, http.StatusCreated, map[string]uuid.UUID{"id": created.ID})
	case "archive":
		// A preview carries no revision. The confirmation must match the same set of facts and versions.
		count, revision, err := h.provider.ArchiveDiscordFacts(ctx, turn, request.Since, request.Revision)
		if err != nil {
			handlerutils.RespondWithError(w, h.logger, http.StatusConflict, handlerutils.CodeNotSet, "Reload the facts before archiving", nil)
			return
		}
		handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, map[string]any{"count": count, "revision": revision})
	case "save", "archive_memory", "restore_memory", "delete_memory":
		// The signed owner route selects one displayed revision. Missing or
		// stale selections cannot fall through to the bulk archive operation.
		if request.Edit == nil || h.provider.EditDiscordMemory(ctx, turn, request.Action, *request.Edit) != nil {
			handlerutils.RespondWithError(w, h.logger, http.StatusConflict, handlerutils.CodeNotSet, "Reload the memory and check the selected action", nil)
			return
		}
		handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, map[string]bool{"saved": true})
	case "list", "list_archived":
		// Archive browsing uses the same owner proof and paging as active facts.
		// A distinct action prevents older servers from returning active facts here.
		facts, err := h.provider.DiscordMemories(ctx, turn, nil, request.Offset, request.Action == "list_archived")
		if err != nil {
			handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Cannot load paired memories", nil)
			return
		}
		// Return the editor's allowlisted fields only. Unlabelled facts keep
		// their original scope until the operator explicitly saves a rule.
		rows := make([]models.DiscordFact, 0, len(facts))
		for _, fact := range facts {
			row := models.DiscordFact{Content: fact.Content, ChatID: fact.ChatID, Starred: fact.Starred}
			row.ID, row.UpdatedAt = fact.ID, fact.UpdatedAt
			if fact.Audience != nil {
				row.Visibility, row.AllowedChatIDs = fact.Audience.Visibility, fact.Audience.AllowedChatIDs
			}
			rows = append(rows, row)
		}
		handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, map[string]any{"facts": rows, "threads": paired})
	case "provider_settings", "add_provider", "replace_provider_key", "remove_provider":
		// Restrict writes to explicit operator actions on the paired owner
		// route. No key or password is interpreted as message text.
		existing := request.Action == "replace_provider_key" || request.Action == "remove_provider"
		if h.ManageProviders == nil || existing != (request.ConnectionID != uuid.Nil) ||
			(request.Action == "provider_settings") != (len(request.ProviderChange) == 0) {
			deny()
			return
		}
		h.ManageProviders(w, r, userID, request.Action, request.ConnectionID, request.ProviderChange)
	case "providers", "provider_models", "save_provider_models":
		// This branch runs only after the exact signed owner sandbox and both
		// webhook scopes have passed. Reading cannot carry a hidden write.
		changeCount := len(request.EnableModels) + len(request.DisableModels)
		if h.ManageChatModels == nil || (request.Action == "providers") != (request.ConnectionID == uuid.Nil) ||
			(request.Action == "save_provider_models") != (changeCount > 0) || changeCount > 400 {
			deny()
			return
		}
		h.ManageChatModels(w, r, userID, request.ConnectionID, request.EnableModels, request.DisableModels)
	case "models":
		// The bot only needs names, capabilities and IDs. Connection secrets
		// and provider configuration stay in the account.
		available, err := h.provider.ListModelsForUser(ctx, userID)
		if err != nil {
			deny()
			return
		}
		// Pairing and startup also read the catalog. Only an explicit metadata refresh may contact providers.
		var reported map[uuid.UUID]models.ConnectionModelInfo
		if request.IncludeOutputLimits && h.OutputLimits != nil {
			reported = h.OutputLimits(ctx, userID, available)
		}
		choices := make([]map[string]any, 0, len(available))
		for _, model := range available {
			if model.Deleted || model.EffectiveKind() != models.ModelKindChat || reported[model.ID].CannotChat {
				continue
			}
			// Preserve the actual provider maximum separately from the editable range.
			// A missing maximum is unknown. Zero in a saved task still means use the default.
			maximum := discordOutputLimit
			var providerLimit *int
			if limit := reported[model.ID].OutputLimit; limit > 0 {
				providerLimit = &limit
				maximum = min(maximum, limit)
			}
			limits := []int{}
			for limit := 512; limit <= maximum; limit *= 2 {
				if limit >= models.MinTurnMaxOutputTokens {
					limits = append(limits, limit)
				}
			}
			// Use the agent's effort mapping, including any administrator override. An always-on model
			// excludes Off. A toggle model exposes only Off and Medium (On). The Anthropic preset
			// applies Claude effort on all three paths. Generic connection adapters skip this step.
			efforts := []models.ReasoningEffort{}
			tiers := []models.UtilityServiceTier{}
			if model.ConnectionID == nil || model.Provider == string(models.ModelProviderAnthropic) {
				for _, effort := range models.ReasoningEfforts {
					if models.EffectiveReasoningEffort(model.ReasoningSupport, effort) == effort {
						efforts = append(efforts, effort)
					}
				}
			}
			// Only the native Responses route passes a service tier to a utility call.
			if model.ConnectionID == nil && models.UsesOpenAIResponsesAPI(model.Provider, model.Name) {
				tiers = append(tiers, models.UtilityServiceTierPriority, models.UtilityServiceTierFlex)
			}
			choices = append(choices, map[string]any{
				"id": model.ID, "name": model.Name, "provider": model.Provider, "connection": model.ConnectionName, "vision": model.VisionSupport && !reported[model.ID].NoVision,
				"reasoning_efforts": efforts, "service_tiers": tiers, "output_token_limits": limits,
				"provider_output_limit": providerLimit, "min_output_tokens": models.MinTurnMaxOutputTokens, "max_output_tokens": maximum,
			})
		}
		// Login checks need only the catalog. Resolve defaults only for a panel
		// or owner command, after the account and paired destinations are known.
		result := map[string]any{"models": choices}
		if request.IncludeAssignments {
			result["assignments"] = h.agent.DiscordModelAssignments(ctx, chat, paired)
		}
		handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, result)
	case "think":
		// Use WhatIff's metered, stateless completion path. There is no
		// transcript, tool access or inherited authorization for this call.
		if strings.TrimSpace(request.Message) == "" || len(request.Message) > 32768 {
			deny()
			return
		}
		modelID := chat.ModelID
		if request.Task.ModelID != nil {
			modelID = *request.Task.ModelID
		}
		limit := request.Task.MaxOutputTokens
		if limit == 0 {
			limit = 1800
		}
		reply, err := h.agent.Complete(ctx, models.CompletionRequest{
			UserID: userID, ModelID: modelID, Source: metering.TurnSourceWebhook, MaxOutputTokens: int64(limit), ReasoningEffort: request.Task.ReasoningEffort,
			Messages: []models.CompletionMessage{{Role: models.CompletionRoleSystem, Text: chat.SystemPrompt}, {Role: models.CompletionRoleUser, Text: request.Message}},
		})
		if err != nil {
			handlerutils.RespondWithError(w, h.logger, http.StatusBadGateway, handlerutils.CodeNotSet, "Could not complete the planning request", nil)
			return
		}
		// Planning and listening never create a chat message. Hand their
		// usage back with the result so the panel counts each call once.
		usage := modeltypes.DiscordCall{Provider: reply.UsageProvider, Model: reply.Model, Input: reply.InputTokens, Cached: reply.CachedInputTokens, Written: reply.CacheWriteTokens, Output: reply.OutputTokens}
		handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, map[string]any{"text": reply.Text, "discord_usage": []modeltypes.DiscordCall{usage}})
	default:
		deny()
	}
	// ------- /
}
