package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
)

// ownerDMBinding is the operator's private pairing, never part of the webhook payload.
// A write token alone cannot choose a Discord account, redirect a DM or sign a message.
type ownerDMBinding struct {
	Channels         []discordChannel `json:"channels,omitempty"`
	UserID           uuid.UUID        `json:"user_id"`
	ThreadID         uuid.UUID        `json:"thread_id"`
	PersonalityID    uuid.UUID        `json:"personality_id"`
	DiscordUserID    uint64           `json:"discord_user_id"`
	DiscordBotID     uint64           `json:"discord_bot_id"`
	DiscordChannelID uint64           `json:"discord_channel_id"`
	SigningKey       string           `json:"signing_key"`
}

// Each enabled location owns a separate sandbox, including threads inside a channel.
type discordChannel struct {
	GuildID   uint64    `json:"guild_id"`
	ChannelID uint64    `json:"discord_channel_id"`
	ThreadID  uuid.UUID `json:"thread_id"`
}

// verifyOwnerDM reserves paired threads for signed webhook sends. An ordinary
// unpaired send returns (nil, true). A failed check never becomes an ordinary send.
func verifyOwnerDM(userID, chatID uuid.UUID, request models.WebhookChatMessageRequest, now int64) (*models.VerifiedDiscordTurn, bool) {
	ordinary := request.Mode != models.WebhookMessageModeOwnerDM && request.OwnerDMProof == ""
	selected, valid := discordBinding(chatID)
	if !valid {
		return nil, false
	}
	if selected == nil {
		return nil, ordinary
	}

	// ----[ Verify one text-only user turn ]----\
	// Unsigned options must never add a file, a ritual or a previous model response.
	if selected.ThreadID != chatID || selected.UserID != userID || request.Mode != models.WebhookMessageModeOwnerDM || request.ModelID != nil ||
		request.ResponseID != nil || len(request.Attachments) != 0 || len(request.Rituals) != 0 || strings.Contains(request.ClientTimezone, "\n") {
		return nil, false
	}
	key, err := hex.DecodeString(selected.SigningKey)
	parts := strings.Split(request.OwnerDMProof, ".")
	if err != nil || len(key) != 32 || len(parts) != 4 || parts[0] != "v1" {
		return nil, false
	}
	timestamp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || timestamp < now-60 || timestamp > now+60 {
		return nil, false
	}
	messageID, err := strconv.ParseUint(parts[2], 10, 64)
	if err != nil || messageID == 0 {
		return nil, false
	}

	// Reconstruct the signed bytes from trusted IDs and the exact text about to be
	// saved. Only the final field can span lines. The signing key stays off the wire.
	signature, err := hex.DecodeString(parts[3])
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "v1\n%s\n%s\n%s\n%d\n%d\n%d\n%d\n%d\n%s\n%s", userID, chatID, selected.PersonalityID,
		selected.DiscordUserID, selected.DiscordBotID, selected.DiscordChannelID, timestamp, messageID, request.ClientTimezone, request.Message)
	if err != nil || !hmac.Equal(signature, mac.Sum(nil)) {
		return nil, false
	}
	// ------- /

	// The same Discord event always produces the same database key, even if
	// re-signed later. The message insert decides which concurrent send wins.
	eventID := uuid.NewSHA1(chatID, []byte("discord-dm:"+strconv.FormatUint(messageID, 10)))
	return &models.VerifiedDiscordTurn{OwnerDM: true, UserID: userID, ChatID: chatID, PersonalityID: selected.PersonalityID, EventID: eventID}, true
}

// discordBinding checks the entire file so two bots cannot claim the same
// sandbox and an ordinary webhook cannot write into a reserved channel.
func discordBinding(chatID uuid.UUID) (*ownerDMBinding, bool) {
	path, configured := os.LookupEnv("WHATIFF_OWNER_DM_BINDINGS")
	if !configured {
		return nil, true
	}

	// Read on each send so revoking a pairing takes effect without restarting the API.
	// Missing or ambiguous configuration cannot prove which threads are reserved.
	contents, err := os.ReadFile(path)
	var bindings []ownerDMBinding
	if err != nil || json.Unmarshal(contents, &bindings) != nil || len(bindings) == 0 {
		return nil, false
	}
	var selected *ownerDMBinding
	threads := make(map[uuid.UUID]bool)
	personalities := make(map[uuid.UUID]bool)
	for index := range bindings {
		binding := &bindings[index]
		if binding.UserID == uuid.Nil || binding.ThreadID == uuid.Nil || binding.PersonalityID == uuid.Nil ||
			binding.DiscordUserID == 0 || binding.DiscordBotID == 0 || binding.DiscordChannelID == 0 ||
			threads[binding.ThreadID] || personalities[binding.PersonalityID] {
			return nil, false
		}
		threads[binding.ThreadID], personalities[binding.PersonalityID] = true, true
		channels := map[uint64]bool{binding.DiscordChannelID: true}
		for _, route := range binding.Channels {
			if route.ThreadID == uuid.Nil || route.ChannelID == 0 || route.GuildID == 0 || channels[route.ChannelID] || threads[route.ThreadID] {
				return nil, false
			}
			channels[route.ChannelID], threads[route.ThreadID] = true, true
			if route.ThreadID == chatID {
				selected = binding
			}
		}
		if binding.ThreadID == chatID {
			selected = binding
		}
	}
	return selected, true
}
