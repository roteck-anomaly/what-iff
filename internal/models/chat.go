package models

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/theimaginaryfoundation/what-iff/internal/modeltypes"
)

// DiscordPrompts is the owner panel's edit of one personality and its DM
// scratchpad. Revision covers all three fields so a checkpoint wins over
// an older draft. No guild route receives this object.
type DiscordPrompts struct {
	SystemPrompt           string `json:"system_prompt"`
	Scratchpad             string `json:"scratchpad"`
	ScratchpadUpdatePrompt string `json:"scratchpad_update_prompt"`
	Revision               string `json:"revision"`
}

// These two keys are scoped to signed Discord turns. They never become account
// utility roles, so existing bots still inherit the memory model for both notes.
const (
	DiscordSummary    UtilityRole = "summary"
	DiscordScratchpad UtilityRole = "scratchpad"
)

// DiscordAssignments exposes only the IDs needed to match the panel's catalog.
// The image tool has its own provider registry, separate from chat and vision.
type DiscordAssignments struct {
	Defaults     map[string]string    `json:"defaults"`
	Channels     map[uuid.UUID]string `json:"channels"`
	ImageModels  []DiscordImageModel  `json:"image_models"`
	ImageEnabled []uuid.UUID          `json:"image_enabled"`
	// Omit inaccessible sandboxes from the editor. An explicit false means
	// the owner can enable the tool here, while a missing entry cannot be edited.
	ImagePermissions map[uuid.UUID]bool `json:"image_permissions"`
}

type DiscordImageModel struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Name     string `json:"name"`
}

// DiscordTask selects one model for one kind of work. An omitted model
// inherits the sandbox's model. Zero keeps the task's normal output budget.
type DiscordTask struct {
	AgentLoop       AgentLoop       `json:"agent_loop,omitempty"`
	ContextDepth    ContextDepth    `json:"context_depth,omitempty"`
	ModelID         *uuid.UUID      `json:"model_id"`
	MaxOutputTokens int             `json:"max_output_tokens"`
	ReasoningEffort ReasoningEffort `json:"reasoning_effort"`
}

// VerifiedDiscordTurn belongs to one authenticated event. The owner permission
// is separate from the route so even an owner speaking in a guild gets no DM grant.
// Copying a chat to another account, personality or thread cannot transfer access.
type VerifiedDiscordTurn struct {
	ImageModel string
	Remember   *bool
	Task       DiscordTask
	Utilities  []UtilityModelSetting
	Timezone   string
	OwnerDM    bool
	// OwnerAuthor is true when the bridge signed the owner's Discord ID as the
	// author of the message being answered, in the DM or in a paired channel.
	OwnerAuthor bool
	// Character collects update_character calls for the reply. Every copy of the
	// turn shares the same recorder, so a change made through any copy reaches it.
	Character *DiscordCharacterRecorder
	// Only the signed owner's current message can authorize sharing. The webhook
	// converts the named Discord destinations to paired sandbox IDs before dispatch.
	MemoryChannels                         []uuid.UUID
	MemoryPublic                           bool
	PairedChats                            []uuid.UUID
	Context                                string
	Images                                 [][]byte
	SharedFacts                            []string
	UserID, ChatID, PersonalityID, EventID uuid.UUID
}

// DiscordCharacterRecorder holds the character sheet changes of one signed turn.
// Tool calls can run at the same time, so the list has its own lock.
type DiscordCharacterRecorder struct {
	lock    sync.Mutex
	changes []modeltypes.DiscordCharacterChange
}

// Add records one change in the order the bot made it.
func (recorder *DiscordCharacterRecorder) Add(change modeltypes.DiscordCharacterChange) {
	recorder.lock.Lock()
	defer recorder.lock.Unlock()
	recorder.changes = append(recorder.changes, change)
}

// Changes returns a copy of the changes recorded so far.
func (recorder *DiscordCharacterRecorder) Changes() []modeltypes.DiscordCharacterChange {
	recorder.lock.Lock()
	defer recorder.lock.Unlock()
	return append([]modeltypes.DiscordCharacterChange(nil), recorder.changes...)
}

// IsOwnerDM requires a verified DM event as well as an exact destination.
func (binding *VerifiedDiscordTurn) IsOwnerDM(chat *Chat) bool {
	return binding.Matches(chat) && binding.OwnerDM
}

// Matches ties the proof to the destination even when a tool copies a chat.
func (binding *VerifiedDiscordTurn) Matches(chat *Chat) bool {
	return binding != nil && binding.EventID != uuid.Nil && binding.ChatID == chat.ID &&
		binding.UserID == chat.UserID && binding.PersonalityID == chat.PersonalityID
}

type discordTurnKey struct{}

// WithDiscordTurn limits the proof to the part of the turn loading the chat and recall.
func WithDiscordTurn(ctx context.Context, binding *VerifiedDiscordTurn) context.Context {
	return context.WithValue(ctx, discordTurnKey{}, binding)
}

// DiscordTurnFromContext returns nil for ordinary chat reads and unrelated jobs.
func DiscordTurnFromContext(ctx context.Context) *VerifiedDiscordTurn {
	binding, _ := ctx.Value(discordTurnKey{}).(*VerifiedDiscordTurn)
	return binding
}

// NewFactAudience is the rule for a fact this protected chat saves on its own. A fact from the owner's DMs, or
// from a conversation whose place this turn cannot prove, stays Local. On shared or open, a fact from a paired
// server channel is Restricted to that channel, which also lets the owner's DMs recall it.
func (chat *Chat) NewFactAudience() *MemoryAudience {
	audience := &MemoryAudience{Visibility: MemoryVisibilityLocal, UserID: chat.UserID, PersonalityID: chat.PersonalityID}
	if (chat.MemorySharing == MemorySharingShared || chat.MemorySharing == MemorySharingOpen) && chat.DiscordTurn.Matches(chat) && !chat.DiscordTurn.OwnerDM {
		audience.Visibility, audience.AllowedChatIDs = MemoryVisibilityRestricted, []uuid.UUID{chat.ID}
	}
	return audience
}

// Chat represents a named chat session that allows users to maintain specific contexts for particular tasks
type Chat struct {
	// This turn's verified destination accompanies memory and note checks, never chat JSON.
	DiscordTurn *VerifiedDiscordTurn `json:"-"`
	// MemoryPrivacy requires verified source memories before using a shared note.
	MemoryPrivacy bool `json:"-"`
	// MemorySharing is the personality's rule for new facts (models.MemorySharing).
	MemorySharing MemorySharing `json:"-"`
	// Keep only the IDs behind notes that passed the current read check. The
	// next checkpoint can reload their facts without copying previous prose.
	NoteMemoryIDs []uuid.UUID `json:"-"`
	// A fingerprint detects concurrent edits even when the note itself is hidden.
	ScratchpadHash         string     `json:"-"`
	ScratchpadUpdatePrompt string     `json:"-"`
	ID                     uuid.UUID  `json:"id"`
	UserID                 uuid.UUID  `json:"user_id"`
	Name                   string     `json:"name"`
	UnreadCount            int        `json:"unread_count"`
	LastMessageTime        *time.Time `json:"last_message_time,omitempty"`
	ResponseID             *string    `json:"-"`
	CheckpointSummary      string     `json:"-"`
	// CheckpointUserMessageCount stores the total number of assistant messages at the time of the last checkpoint.
	// It is used by the checkpoint decision policy (postprocessing_policy.go) to determine *when* to
	// trigger the next checkpoint based on message cadence.
	CheckpointUserMessageCount int `json:"-"`
	// LastCheckpointAt is where the live history window starts after the last checkpoint: just after
	// the last message its summary covers (not when the checkpoint finished; see
	// agent.checkpointWindowStart). It is used as a DB range cursor to scope history fetches to the
	// current checkpoint period (messages with sent_at >= LastCheckpointAt). Both this and CheckpointUserMessageCount are always written
	// atomically in UpdateChatCheckpointStateAndClearResponseID — they represent the same event and
	// will never drift relative to each other.
	LastCheckpointAt *time.Time `json:"-"`
	ModelID          uuid.UUID  `json:"model_id"`
	ModelName        string     `json:"model_name,omitempty"`
	ToolsEnabled     bool       `json:"-"`
	DisabledTools    []string   `json:"disabled_tools,omitempty"`
	Tags             []string   `json:"tags,omitempty"`
	// IsFavorite is nil when the field was not provided (PATCH semantics).
	// When non-nil, it reflects an explicit true/false from the caller.
	IsFavorite *bool `json:"is_favorite,omitempty"`
	// VoiceAutoplay overrides the personality's voice autoplay for this chat (ADR 0x052 §9):
	// nil follows the personality. Set on its own route.
	VoiceAutoplay   *bool     `json:"voice_autoplay"`
	PersonalityID   uuid.UUID `json:"personality_id"`
	PersonalityName string    `json:"personality_name,omitempty"`
	// PersonalityExpressionsEnabled is populated from the personality edge on GetChat
	// (not stored on the chat row). Defaults to true when no personality is assigned.
	PersonalityExpressionsEnabled bool `json:"-"`
	// ContextDepth overrides the personality's context depth for this chat (ADR 0x056); nil
	// follows the personality. SetContextDepth marks it as sent on an update (nil then clears).
	ContextDepth    *ContextDepth `json:"context_depth"`
	SetContextDepth bool          `json:"-"`
	// PersonalityContextDepth is the personality's context depth, populated from the personality
	// edge on GetChat (not stored on the chat row). See EffectiveContextDepth.
	PersonalityContextDepth *ContextDepth `json:"-"`
	SystemPrompt            string        `json:"-"`
	Scratchpad              string        `json:"-"`
	// ActiveMoodID is the effective mood currently used for response generation.
	ActiveMoodID *uuid.UUID `json:"active_mood_id,omitempty"`
	// IsAutoMood controls mood selection policy (true = auto, false = manually pinned mood).
	IsAutoMood bool `json:"is_auto_mood"`
	// Archived reflects stored archive state when loaded from the DB (non-nil).
	// Nil means "omit on UpdateChat" so PATCH callers that do not send archived preserve the row.
	Archived *bool `json:"archived,omitempty"`
	// Source is the origin of an imported chat (e.g. "openai", "anthropic"). Internal-only; not exposed in JSON.
	Source *string `json:"-"`
	// ImportHash is the per-conversation dedup key used by the import pipeline. Internal-only; not exposed in JSON.
	ImportHash *string `json:"-"`
	// ContextScope is how much of the account the chat may read (ContextScope). A sandbox cannot
	// read anything outside itself (memories other than those created in it, other conversations,
	// the personality scratchpad, account-wide files, jobs, skills or personalities), writes only
	// Chat-scoped memories, and starts with its heavier tools off and no connectors. It is chosen
	// when the chat is created: a chat can leave the sandbox later, never enter one. CreateChat
	// applies it; UpdateChat applies it only when SetContextScope is true. Empty reads as account.
	ContextScope ContextScope `json:"context_scope"`
	// SetContextScope marks ContextScope as an explicit change on UpdateChat. Internal writers
	// (turn bookkeeping, naming) save a copy of the chat they loaded at the start of the turn;
	// without this flag they cannot write back a stale value over a change the user made while
	// the turn ran. Only the chat HTTP handlers set it.
	SetContextScope bool `json:"-"`
	// RehydrationState tracks lazy summarization of imported threads on unarchive:
	// "" (none) / "pending" / "processing" / "ready" / "failed". Surfaced read-only so the UI can
	// show a "preparing thread" affordance while the summary is generated.
	RehydrationState string `json:"rehydration_state,omitempty"`
	// TurnSettingValues are the thread's reasoning effort and agent loop (ADR 0x026), seeded at
	// creation from the personality or account default and thread-local after. CreateChat
	// applies them as given (nil seeds); UpdateChat writes each only when its Set flag is true.
	TurnSettingValues
	// SetReasoningEffort / SetAgentLoop mark an explicit change on UpdateChat, for the same reason
	// as SetContextScope. Only the chat HTTP handlers set them.
	SetReasoningEffort bool      `json:"-"`
	SetAgentLoop       bool      `json:"-"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
	// IsFirstChat is an internal-only flag set by CreateChat to indicate whether
	// this row is the user's first chat at creation time.
	IsFirstChat bool `json:"-"`
	// ForkedFromChatID / ForkedFromMessageID record branch lineage ("What if…" forks): the thread
	// and message this chat diverged from. Nil for non-branch threads; the parent may be deleted.
	ForkedFromChatID    *uuid.UUID `json:"forked_from_chat_id,omitempty"`
	ForkedFromMessageID *uuid.UUID `json:"forked_from_message_id,omitempty"`
}

// IsSandboxed reports whether the chat is a sandbox. Every sandbox rule asks this one accessor
// (or the helpers built on it), so the boundary can later be redefined, for example as a project,
// without touching the call sites.
func (c *Chat) IsSandboxed() bool {
	return c != nil && c.ContextScope == ContextScopeSandbox
}

// ChatFilters defines filters for listing chats
type ChatFilters struct {
	Name          *string    `json:"name,omitempty"`
	Query         *string    `json:"query,omitempty"`
	Tag           *string    `json:"tag,omitempty"`
	PersonalityID *uuid.UUID `json:"personality_id,omitempty"`
	IsFavorite    *bool      `json:"is_favorite,omitempty"`
	// Archived, when non-nil, filters list results: true = only archived, false = only non-archived.
	// When nil, list endpoints default to non-archived threads only.
	Archived *bool `json:"archived,omitempty"`
	// IncludeArchived disables the default archived=false predicate so callers can
	// discover both active and archived threads without changing HTTP list behavior.
	// IDs takes precedence: explicit IDs always bypass archive filtering.
	IncludeArchived bool       `json:"-"`
	MinDate         *time.Time `json:"min_date,omitempty"`
	MaxDate         *time.Time `json:"max_date,omitempty"`
	// Source, when set, filters to chats imported from that source (e.g. ChatSourceOpenAI,
	// ChatSourceAnthropic). Used by the post-import thread picker to list just-imported threads.
	Source *string `json:"source,omitempty"`
	// IDs, when set, restricts results to these chat IDs (still scoped to the authenticated user).
	IDs []uuid.UUID `json:"ids,omitempty"`
	// HasMessages, when true, excludes empty shells (no chat messages yet). Uses last_message_time
	// IS NOT NULL — that field is set on first message create.
	HasMessages *bool `json:"has_messages,omitempty"`
}

// ChatExport is the user-facing export of a chat
type ChatExport struct {
	ID              uuid.UUID  `json:"id"`
	Name            string     `json:"name"`
	LastMessageTime *time.Time `json:"last_message_time,omitempty"`
	ModelName       string     `json:"model_name"`
	PersonalityName string     `json:"personality_name"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

type ChatContext struct {
	ChatID           uuid.UUID `json:"chat_id"`
	ActiveScratchpad string    `json:"active_scratchpad"`
	Summary          string    `json:"summary"`
}
