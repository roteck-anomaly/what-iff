package tools

import (
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/theimaginaryfoundation/what-iff/internal/models"
)

// A sandboxed chat (models.Chat.Sandboxed) cannot read anything outside itself, and has a
// locked-down tool set. Every tool that can read the user's account data asks this file, not the
// chat's raw flag, so the rules live in one place:
//
//   - memories: only those created in this conversation (a Chat-scoped memory or its own
//     checkpoint summary); the owner's User-scoped memories and other conversations' memories are
//     not readable (memoryReadableBy, and the SQL scoping in the datastore for searches);
//   - conversations: only this one (conversationReadable);
//   - files: only the files uploaded to this conversation (fileInChatScope), not the personality's
//     documents or the account's library;
//   - the personality-wide scratchpad is not readable or writable (the chat keeps its own sandbox
//     scratchpad instead, which update_scratchpad writes), and account-wide listings
//     (jobs, skills, personalities, other conversations) are not available;
//   - memories it creates are always Chat-scoped, so nothing it learns reaches the account.
//
// Tools build their refusal text with sandboxedNote so the model gets one consistent message.

// sandboxedNote is the refusal text for a capability a sandboxed chat does not have.
func sandboxedNote(what string) string {
	return fmt.Sprintf("%s is not available in this sandboxed conversation. "+
		"It can use only this conversation, the memories created in it and the files uploaded to it.", what)
}

// ReadableMemories gives automatic retrieval the same access check as Find Context.
// Keep the search order and leave the original results untouched. In particular, a
// rejected summary must be gone before its title, source chat ID or text is formatted.
func ReadableMemories(chat *models.Chat, candidates []*models.Memory) []*models.Memory {
	readable := make([]*models.Memory, 0, len(candidates))
	for _, candidate := range candidates {
		if memoryReadableBy(chat, candidate) {
			readable = append(readable, candidate)
		}
	}
	return readable
}

// memoryReadableBy applies the same restrictions to direct lookups, search hits and related
// memories before their contents can reach either the answering model or a search distiller.
func memoryReadableBy(chat *models.Chat, memory *models.Memory) bool {
	if chat == nil || memory == nil {
		return false
	}

	// A sandbox can only read its own thread memories and checkpoint summaries. Even an
	// explicitly public fact cannot grant access to a different conversation through this check.
	if chat.IsSandboxed() {
		scope := memoryScopeOf(memory)
		if chat.ID == uuid.Nil || memory.ChatID != chat.ID || (scope != MemoryScopeChat && scope != memoryScopeSummary) {
			return false
		}
	}

	// Existing records carry no audience. For a labelled fact, require a known destination
	// and an exact account and personality match before considering the individual rule.
	audience := memory.Audience
	if audience == nil {
		return true
	}
	if chat.ID == uuid.Nil || chat.UserID == uuid.Nil || chat.PersonalityID == uuid.Nil ||
		chat.UserID != audience.UserID || chat.PersonalityID != audience.PersonalityID {
		return false
	}

	// Only Restricted consults the allow-list. Old selections cannot expand Private or Local
	// after a change, and a channel grant cannot implicitly include its child threads.
	switch audience.Visibility {
	case models.MemoryVisibilityPrivate:
		return chat.ID == audience.OwnerDMChatID
	case models.MemoryVisibilityRestricted:
		return chat.ID == audience.OwnerDMChatID || slices.Contains(audience.AllowedChatIDs, chat.ID)
	case models.MemoryVisibilityLocal:
		return chat.ID == memory.ChatID
	case models.MemoryVisibilityPublic:
		return true
	default:
		return false
	}
}

// memoryScopeSummary is the checkpoint-summary memory scope.
const memoryScopeSummary = "Summary"

// memoryScopeOf is m's scope ("User", "Chat" or "Summary"), from Scope when the loader set it and
// from Level otherwise.
func memoryScopeOf(m *models.Memory) string {
	switch m.Scope {
	case MemoryScopeUser, MemoryScopeChat, memoryScopeSummary:
		return m.Scope
	}
	switch m.Level {
	case models.MemoryLevelGlobal, models.MemoryLevelPersonality:
		return MemoryScopeUser
	case models.MemoryLevelThread:
		return MemoryScopeChat
	case models.MemoryLevelSummary:
		return memoryScopeSummary
	}
	return ""
}

// sandboxChatID is the one conversation a sandboxed chat may search the summaries of (its own), or
// uuid.Nil when the chat is not sandboxed and may search all of them.
func sandboxChatID(chat *models.Chat) uuid.UUID {
	if chat.IsSandboxed() {
		return chat.ID
	}
	return uuid.Nil
}

// conversationReadable reports whether chat may read conversationID (its messages, bookmarks, or
// the source turns of a memory). A chat that is not sandboxed always may; a sandboxed chat may read
// only itself.
func conversationReadable(chat *models.Chat, conversationID uuid.UUID) bool {
	return !chat.IsSandboxed() || conversationID == chat.ID
}

// fileInChatScope reports whether fa is within what a sandboxed chat may read: a file uploaded to
// this conversation. Chats that are not sandboxed are not limited here.
func fileInChatScope(chat *models.Chat, fa *models.FileAttachment) bool {
	if fa == nil {
		return false
	}
	if !chat.IsSandboxed() {
		return true
	}
	return fa.ChatID != nil && *fa.ChatID == chat.ID
}
