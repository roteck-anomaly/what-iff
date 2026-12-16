package agent

import (
	"github.com/google/uuid"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
)

// Context assembly for sandboxed chats (models.Chat.Sandboxed).
//
// The flag can change mid-thread, and earlier turns persist what they loaded: memory snippets on
// the user message (additional context) and tool results on the assistant message. Both are
// replayed into later turns, so they are re-filtered against the chat's CURRENT flag here, in the
// one place the replay is assembled. The personality's scratchpad stays out: the loader gives a
// sandboxed chat its own sandbox scratchpad instead (datastore.GetChat, SandboxScratchpad).

// userNameLineAllowed reports whether a chat is given the owner's name line ("The user's name
// is ...", the USER_NAME additional-context item). A sandboxed chat is one strangers may talk in,
// so it is never given the name, neither fresh nor replayed from an earlier turn.
func userNameLineAllowed(sandboxed bool) bool {
	return !sandboxed
}

// persistedAdditionalContext gathers the persisted memory items of the turns about to be replayed.
func persistedAdditionalContext(carryOver [][2]*models.ChatMessage, history []*models.ChatMessage, current *models.ChatMessage) [][]models.AdditionalContextItem {
	var out [][]models.AdditionalContextItem
	add := func(m *models.ChatMessage) {
		if m != nil && len(m.AdditionalContext) > 0 {
			out = append(out, m.AdditionalContext)
		}
	}
	for _, t := range carryOver {
		add(t[0])
		add(t[1])
	}
	for _, m := range history {
		add(m)
	}
	add(current)
	return out
}

// checkpointSteps decides which archival steps a checkpoint runs for chat. The scratchpad update
// runs for any chat with a personality; a sandboxed chat updates its own sandbox scratchpad, never
// the personality's (Datastore.UpdateChatScratchpad). Memory extraction runs after a successful
// scratchpad update, and always in a sandboxed chat, so what it learns is still captured, as
// Chat-scoped memories, even when its scratchpad update fails.
func checkpointSteps(chat *models.Chat, scratchpadWritten bool) (runScratchpad, runExtraction bool) {
	sandboxed := chat.IsSandboxed()
	runScratchpad = chat.PersonalityID != uuid.Nil
	runExtraction = scratchpadWritten || sandboxed
	return runScratchpad, runExtraction
}

// sandboxScope is the context scope a conversation carved out of a chat (a sub-agent's tool loop,
// say) is given: the parent's sandbox, or the account.
func sandboxScope(sandboxed bool) models.ContextScope {
	if sandboxed {
		return models.ContextScopeSandbox
	}
	return models.ContextScopeAccount
}
