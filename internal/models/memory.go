package models

import (
	"slices"
	"time"

	"github.com/google/uuid"
)

type MemoryLevel string

const (
	MemoryLevelGlobal      MemoryLevel = "global"
	MemoryLevelPersonality MemoryLevel = "personality"
	MemoryLevelThread      MemoryLevel = "thread"
	MemoryLevelSummary     MemoryLevel = "summary"
)

// MemoryVisibility limits where a retrieved fact may be used. The existing memory level
// still determines which records the datastore can return in the first place.
type MemoryVisibility string

const (
	MemoryVisibilityPrivate    MemoryVisibility = "private"
	MemoryVisibilityRestricted MemoryVisibility = "restricted"
	MemoryVisibilityLocal      MemoryVisibility = "local"
	MemoryVisibilityPublic     MemoryVisibility = "public"
)

// MemorySharing is a protected bot's rule for the facts it saves on its own, chosen by the owner.
// It never changes a fact that already has a rule, and the owner can still change any single fact.
type MemorySharing string

const (
	// MemorySharingStrict keeps every new fact in the conversation it came from.
	MemorySharingStrict MemorySharing = "strict"
	// MemorySharingShared also lets the owner's DMs recall a fact learned in a server channel.
	MemorySharingShared MemorySharing = "shared"
	// MemorySharingOpen is shared, and also lets the bot make a harmless fact from the owner's DMs public.
	MemorySharingOpen MemorySharing = "open"
)

// MemoryAudience describes one fact's permitted destinations within one account and personality.
// IDs refer to WhatIff chats. A Discord channel and a thread inside it need distinct chat IDs
// to be independently selectable. Names and message text never confer access.
type MemoryAudience struct {
	Visibility     MemoryVisibility
	UserID         uuid.UUID
	PersonalityID  uuid.UUID
	AllowedChatIDs []uuid.UUID
}

// Allows checks an individual rule against a destination, including when the
// fact is an input to a shared note rather than a direct search hit.
func (audience *MemoryAudience) Allows(chat *Chat, sourceChatID uuid.UUID) bool {
	// Existing records carry no audience. For a labelled fact, require a known destination
	// and an exact account and personality match before considering the individual rule.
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
	case MemoryVisibilityPrivate:
		return chat.DiscordTurn.IsOwnerDM(chat)
	case MemoryVisibilityRestricted:
		return chat.DiscordTurn.IsOwnerDM(chat) || slices.Contains(audience.AllowedChatIDs, chat.ID)
	case MemoryVisibilityLocal:
		return chat.ID == sourceChatID
	case MemoryVisibilityPublic:
		return true
	default:
		return false
	}
}

// SameRule reports whether two rules allow exactly the same destinations. Automatic merges combine
// only facts with the same rule, so a merge can never widen or narrow what anyone chose.
func (audience *MemoryAudience) SameRule(other *MemoryAudience) bool {
	return audience != nil && other != nil && audience.Visibility == other.Visibility && audience.PersonalityID == other.PersonalityID &&
		slices.Equal(audience.AllowedChatIDs, other.AllowedChatIDs)
}

// NoteReadableBy requires every source to have an explicit, current grant. A nil
// audience still works for direct legacy recall, but cannot authorize sharing a note.
func (memory *Memory) NoteReadableBy(chat *Chat) bool {
	if len(memory.NoteSources) == 0 {
		return false
	}
	for _, source := range memory.NoteSources {
		if source.Audience == nil || !source.Audience.Allows(chat, source.ChatID) {
			return false
		}
		if source.PinnedPersonalityID != nil && *source.PinnedPersonalityID != chat.PersonalityID {
			return false
		}
		if (chat.IsSandboxed() || source.Level == MemoryLevelThread) && (source.ChatID != chat.ID || source.Level != MemoryLevelThread) {
			return false
		}
	}
	return true
}

type MemoryType string

const (
	MemoryTypeContext MemoryType = "Context"
)

type MemoryStatus string

const (
	MemoryStatusActive   MemoryStatus = "active"
	MemoryStatusInactive MemoryStatus = "inactive"
)

// MemoryConfidence is the coarse confidence bucket the extraction/merge LLM emits. Buckets
// calibrate far better than raw floats, so the model keeps producing these — but they are stored
// as a float (see Memory.Confidence) for granularity + forward-compat.
type MemoryConfidence string

const (
	MemoryConfidenceLow    MemoryConfidence = "low"
	MemoryConfidenceMedium MemoryConfidence = "medium"
	MemoryConfidenceHigh   MemoryConfidence = "high"
)

// DefaultMemoryConfidence is the stored float anchor for medium/unknown confidence.
const DefaultMemoryConfidence = 0.6

// Float maps a coarse confidence bucket to its stored float anchor in [0,1].
func (c MemoryConfidence) Float() float64 {
	switch c {
	case MemoryConfidenceLow:
		return 0.3
	case MemoryConfidenceHigh:
		return 0.9
	default:
		return DefaultMemoryConfidence
	}
}

// MemoryConfidenceFromFloat buckets a stored float back into a coarse label — used for display and
// for the LLM-facing pipeline, which still reasons in buckets.
func MemoryConfidenceFromFloat(f float64) MemoryConfidence {
	switch {
	case f < 0.45:
		return MemoryConfidenceLow
	case f < 0.75:
		return MemoryConfidenceMedium
	default:
		return MemoryConfidenceHigh
	}
}

// ClampConfidence bounds a confidence float to [0,1].
func ClampConfidence(f float64) float64 {
	if f < 0 {
		return 0
	}
	if f > 1 {
		return 1
	}
	return f
}

type MemoryChainMetadata struct {
	DuplicateCount          int         `json:"duplicate_count"`
	VerifiedTimestampsFirst []string    `json:"verified_timestamps_first,omitempty"`
	VerifiedTimestampsLast  []string    `json:"verified_timestamps_last,omitempty"`
	MergedFromMemoryIDs     []uuid.UUID `json:"merged_from_memory_ids,omitempty"`
}

type MemorySort string

const (
	MemorySortCreatedDesc MemorySort = "created_desc"
	MemorySortCreatedAsc  MemorySort = "created_asc"
	MemorySortUpdatedDesc MemorySort = "updated_desc"
)

type Memory struct {
	ID uuid.UUID `json:"id"`
	// Audience is internal retrieval metadata. Nil preserves existing scope rules for unlabelled
	// records. A supplied audience with a missing or unrecognized visibility grants no access.
	Audience *MemoryAudience `json:"-"`
	// Only the datastore supplies these verified dependencies. A missing or
	// changed input leaves NoteSources empty and the entire note unavailable.
	RequiresSources bool         `json:"-"`
	NoteSources     []*Memory    `json:"-"`
	ChatID          uuid.UUID    `json:"chat_id,omitempty,omitzero"`
	ChatName        string       `json:"chat_name,omitempty"`
	Content         string       `json:"content"`
	Level           MemoryLevel  `json:"level"`
	Type            MemoryType   `json:"type"`
	Status          MemoryStatus `json:"status"`
	// Confidence is a stored float in [0,1]. The extraction/merge LLM emits coarse buckets that
	// map to anchors (see MemoryConfidence.Float); other signals (e.g. the reconfirmation tally)
	// can refine it to finer values over time.
	Confidence float64 `json:"confidence"`
	Starred    bool    `json:"starred"`
	// Provenance is user (the default) or external: learned in a Discord relay thread from
	// people outside the account, and unverified. SourceSpeaker is the Discord display name it came
	// from, when known.
	Provenance          MemoryProvenance     `json:"provenance"`
	SourceSpeaker       *string              `json:"source_speaker,omitempty"`
	Scope               string               `json:"-"`
	ChainMetadata       *MemoryChainMetadata `json:"chain_metadata,omitempty"`
	PinnedPersonalityID *uuid.UUID           `json:"pinned_personality_id,omitempty"`
	// ArchivedAt is set while an agent's archive_memory archive stands (ADR 0x036): the memory is then
	// inactive, and ArchivedByPersonalityID / ArchivedByChatID say where it was archived from.
	ArchivedAt              *time.Time `json:"archived_at,omitempty"`
	ArchivedByPersonalityID *uuid.UUID `json:"archived_by_personality_id,omitempty"`
	ArchivedByChatID        *uuid.UUID `json:"archived_by_chat_id,omitempty"`
	CreatedAt               time.Time  `json:"created_at"`
	UpdatedAt               time.Time  `json:"updated_at"`
	// Relevance is a transient, retrieval-time cosine similarity in [0,1] set by the vector search
	// (GetRelatedMemories). It is not persisted; it's nil for memories not loaded via a query.
	Relevance *float64 `json:"relevance,omitempty"`
}

// MemoryFilters defines filters for listing memories
type MemoryFilters struct {
	ChatID               *uuid.UUID    `json:"chat_id,omitempty"`
	Level                *MemoryLevel  `json:"level,omitempty"`
	Type                 *MemoryType   `json:"type,omitempty"`
	Starred              *bool         `json:"starred,omitempty"`
	PinnedPersonalityID  *uuid.UUID    `json:"pinned_personality_id,omitempty"`
	PinnedPersonalityIDs []uuid.UUID   `json:"pinned_personality_ids,omitempty"`
	GlobalOnly           *bool         `json:"global_only,omitempty"`
	Query                *string       `json:"query,omitempty"`
	Sort                 *MemorySort   `json:"sort,omitempty"`
	MinDate              *time.Time    `json:"min_date,omitempty"`
	MaxDate              *time.Time    `json:"max_date,omitempty"`
	Scope                *string       `json:"-"`
	Status               *MemoryStatus `json:"status,omitempty"`
	// Provenance, when set, lists only memories of that provenance (the manager's External filter).
	Provenance *MemoryProvenance `json:"provenance,omitempty"`
}

type CreateMemoryInput struct {
	Content             string           `json:"content"`
	Level               MemoryLevel      `json:"level"`
	ChatID              *uuid.UUID       `json:"chat_id,omitempty"`
	PinnedPersonalityID *uuid.UUID       `json:"pinned_personality_id,omitempty"`
	Type                MemoryType       `json:"type"`
	Starred             bool             `json:"starred"`
	Confidence          MemoryConfidence `json:"confidence,omitempty"`
}

type BatchCreateMemoryInput struct {
	Items     []CreateMemoryInput `json:"items"`
	AllOrNone bool                `json:"all_or_none"`
}

// MaxMemoryBatchIDs bounds one bulk memory operation to prevent pathological
// transaction/request fan-out. It matches the Memory Manager's 100-item page;
// keep it in sync with MemoryBatch{Delete,Patch}Request.ids.maxItems in
// openapi.yaml.
const MaxMemoryBatchIDs = 100

// BatchDeleteMemoryInput deletes multiple memories owned by the caller.
type BatchDeleteMemoryInput struct {
	IDs       []uuid.UUID `json:"ids"`
	AllOrNone bool        `json:"all_or_none"`
}

// BatchDeleteMemoryResult reports how many memories were deleted.
type BatchDeleteMemoryResult struct {
	DeletedCount int `json:"deleted_count"`
}

// BatchPatchMemoryInput applies the same patch to multiple memories.
type BatchPatchMemoryInput struct {
	IDs       []uuid.UUID `json:"ids"`
	Patch     MemoryPatch `json:"patch"`
	AllOrNone bool        `json:"all_or_none"`
}

// BatchPatchMemoryResult reports the patched memories.
type BatchPatchMemoryResult struct {
	Results      []*Memory `json:"results"`
	UpdatedCount int       `json:"updated_count"`
}

type MemoryPatch struct {
	Content                *string           `json:"content,omitempty"`
	Level                  *MemoryLevel      `json:"level,omitempty"`
	ChatID                 *uuid.UUID        `json:"chat_id,omitempty"`
	SetChatID              bool              `json:"-"`
	PinnedPersonalityID    *uuid.UUID        `json:"pinned_personality_id,omitempty"`
	SetPinnedPersonalityID bool              `json:"-"`
	Type                   *MemoryType       `json:"type,omitempty"`
	Starred                *bool             `json:"starred,omitempty"`
	Status                 *MemoryStatus     `json:"status,omitempty"`
	Confidence             *MemoryConfidence `json:"confidence,omitempty"`
	// Provenance lets the owner re-label a memory: user marks an external memory as verified.
	Provenance *MemoryProvenance `json:"provenance,omitempty"`
}

// MemoryScopeMove moves one memory to another level (POST /memory/{id}/scope): a thread memory
// up to global or personality, or a global/personality memory back to a thread. The record
// itself moves; see datastore.MoveMemoryScope for the rules.
type MemoryScopeMove struct {
	Level MemoryLevel `json:"level"`
	// ChatID is the destination of a move to thread level, and is required there: the caller
	// always names the thread (the memory manager preselects the one the memory came from).
	ChatID *uuid.UUID `json:"chat_id,omitempty"`
	// PersonalityID is the personality a move to personality level pins to. For a thread memory
	// it defaults to, and must be, the thread's own personality.
	PersonalityID *uuid.UUID `json:"personality_id,omitempty"`
}

// MemoryEmbeddingCandidate identifies a memory that has no Embedding row and
// the content to embed for it. CreatedAt doubles as the keyset cursor when
// paging through backfill candidates.
type MemoryEmbeddingCandidate struct {
	MemoryID uuid.UUID
	// OwnerID is the memory's account: its embedding is made as that account,
	// with that account's provider key when keys belong to accounts.
	OwnerID   uuid.UUID
	Content   string
	CreatedAt time.Time
}

// DiscordFact includes the origin and star for the panel's confirmation.
// Neither field can be changed through the embedded revision request.
type DiscordFact struct {
	DiscordMemoryEdit
	Starred bool      `json:"starred"`
	Content string    `json:"content"`
	ChatID  uuid.UUID `json:"chat_id"`
}

// DiscordMemoryEdit names one displayed revision, never a replacement fact
// or a claimed owner. Both the account and the personality come from the pairing.
type DiscordMemoryEdit struct {
	ID             uuid.UUID        `json:"id"`
	UpdatedAt      time.Time        `json:"updated_at"`
	Visibility     MemoryVisibility `json:"visibility"`
	AllowedChatIDs []uuid.UUID      `json:"allowed_chat_ids"`
}

// ArchivedAudience travels only in protected.json. Keeping scope and pin beside
// the grant lets older readers ignore the whole fact instead of losing its rule.
// Ownership comes from the importing account. No live Discord proof is portable.
type ArchivedAudience struct {
	Visibility          MemoryVisibility `json:"visibility"`
	PersonalityID       uuid.UUID        `json:"personality_id"`
	AllowedChatIDs      []uuid.UUID      `json:"allowed_chat_ids,omitempty"`
	Scope               string           `json:"scope"`
	PinnedPersonalityID *uuid.UUID       `json:"pinned_personality_id,omitempty"`
}

// MemoryRecord is a single memory in the export (used inside each section).
// The Chat edge must be preloaded (WithChat) for ChatID and ChatName to populate.
type MemoryRecord struct {
	Audience  *ArchivedAudience `json:"audience,omitempty"`
	ID        uuid.UUID         `json:"id"`
	Content   string            `json:"content"`
	ChatID    *uuid.UUID        `json:"chat_id,omitempty"`
	ChatName  *string           `json:"chat_name,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	// Provenance and SourceSpeaker round-trip too; absent in old exports, which import as user.
	Provenance    MemoryProvenance `json:"provenance,omitempty"`
	SourceSpeaker *string          `json:"source_speaker,omitempty"`
}

// MemoryImportResult reports import execution stats for a ZIP upload.
type MemoryImportResult struct {
	ImportedCount             int                        `json:"imported_count"`
	DuplicateCount            int                        `json:"duplicate_count"`
	InvalidRecordCount        int                        `json:"invalid_record_count"`
	InvalidReasons            MemoryImportInvalidReasons `json:"invalid_reasons"`
	SkippedMissingChat        int                        `json:"skipped_missing_chat_count"`
	SkippedMissingPersonality int                        `json:"skipped_missing_personality_count"`
}

// MemoryImportInvalidReasons classifies records counted by MemoryImportResult.InvalidRecordCount.
// It deliberately omits memory content so import progress remains safe to display and audit.
type MemoryImportInvalidReasons struct {
	MalformedJSON    int `json:"malformed_json"`
	MissingID        int `json:"missing_id"`
	EmptyContent     int `json:"empty_content"`
	MissingCreatedAt int `json:"missing_created_at"`
	MissingChatID    int `json:"missing_chat_id"`
}
