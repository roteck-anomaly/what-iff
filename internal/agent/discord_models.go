package agent

import (
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/theimaginaryfoundation/what-iff/internal/agent/provider"
	"github.com/theimaginaryfoundation/what-iff/internal/agent/tools"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
)

// DiscordModelAssignments reports what an unassigned task would actually use.
// Resolve through the same account, connection and deployment rules as a turn.
// No conversation content, credentials or model requests leave this lookup.
func (a *Agent) DiscordModelAssignments(ctx context.Context, chat *models.Chat, paired []uuid.UUID) models.DiscordAssignments {
	result := models.DiscordAssignments{
		Defaults: make(map[string]string), Channels: make(map[uuid.UUID]string),
		ImageModels: []models.DiscordImageModel{}, ImageEnabled: []uuid.UUID{}, ImagePermissions: make(map[uuid.UUID]bool),
	}

	// A DM and each channel can use a different sandbox model. A missing or
	// reassigned channel must not turn into an apparent match with the DM.
	for _, id := range paired {
		destination := chat
		if id != chat.ID {
			result.Channels[id] = ""
			channel, err := a.ds.GetChat(ctx, chat.UserID, id)
			if err != nil || !channel.IsSandboxed() || channel.PersonalityID != chat.PersonalityID || channel.Archived == nil || *channel.Archived {
				continue
			}
			destination = channel
		}
		// Keep the enabled list for earlier bridge versions. The editor needs
		// a positive record of every readable destination, including those off.
		result.ImagePermissions[id] = !slices.Contains(destination.DisabledTools, tools.GenerateImageToolSpec.Name)
		if result.ImagePermissions[id] {
			result.ImageEnabled = append(result.ImageEnabled, id)
		}
		resolved := a.resolveModelForChat(ctx, destination)
		if resolved.row != nil {
			if id == chat.ID {
				result.Defaults["dm"] = resolved.row.ID.String()
			} else {
				result.Channels[id] = resolved.row.ID.String()
			}
		}
	}
	// Stateless planning passes the DM's saved model ID directly to Complete.
	if chat.ModelID != uuid.Nil {
		result.Defaults["think"] = chat.ModelID.String()
	}
	for _, role := range []models.UtilityRole{models.UtilityRoleMemory, models.UtilityRoleMemoryMerge, models.UtilityRoleSimple} {
		target, err := a.utilityTargetFor(ctx, role)
		switch {
		case err == nil:
			result.Defaults[string(role)] = target.modelID.String()
		case errors.Is(err, ErrUtilityRoleOff):
			result.Defaults[string(role)] = "off"
		case errors.Is(err, ErrUtilityRoleNotSet):
			result.Defaults[string(role)] = "unset"
		}
	}
	// Only return engines backed by an available credential for this account.
	// An explicit choice never falls back to a different provider on removal.
	for _, generator := range a.usableImageGenerators(ctx) {
		result.ImageModels = append(result.ImageModels, models.DiscordImageModel{
			ID: discordImageID(generator), Provider: imageProviderName(generator.Provider()), Name: generator.Model(),
		})
	}
	if generator, err := a.imageGeneratorForUser(ctx, chat.UserID); err == nil {
		result.Defaults["image"] = discordImageID(generator)
	}
	return result
}

// A provider can change its built-in engine between releases. Keep both
// parts of the selection so a saved choice cannot silently switch engines.
func discordImageID(generator provider.ImageGenerator) string {
	return "image:" + string(generator.Provider()) + ":" + generator.Model()
}

// Keep extraction on the memory assignment. Only the individual note request
// inherits a Discord override, including any secondary scratchpad compression.
func checkpointTaskContext(ctx context.Context, task models.UtilityRole) context.Context {
	if selected, ok := pinnedUtilityTarget(ctx, task); ok {
		return withUtilityTarget(ctx, models.UtilityRoleMemory, selected)
	}
	return ctx
}
