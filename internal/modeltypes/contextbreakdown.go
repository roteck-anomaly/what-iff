// Package modeltypes holds plain value types shared between the models layer and
// the Ent schema. It imports no generated Ent code (nor internal/models), so the
// Ent schema can depend on it without creating a schema → models → generated-ent
// bootstrap cycle when the generated code is absent (it is produced by
// `go generate ./ent`, not checked in).
package modeltypes

import (
	"encoding/json"
	"time"
)

// ContextBreakdownVersion is the schema version stamped on every persisted ContextBreakdown.
// Bump it when the shape changes in a way readers must branch on (additive fields do not need
// a bump; tolerant unmarshal handles those). Stored so old rows can be interpreted or skipped.
const ContextBreakdownVersion = 1

// ContextSegmentStat is a single row of the per-turn context breakdown: one model-context
// segment kind, how many segments of that kind were present, their aggregated estimated
// token count, whether any were part of the cacheable prompt prefix, and how many image
// payloads they carried. Named buckets are estimates except vendor_prompt_other, which
// reconciles the snapshot to vendor-reported input usage when available.
type ContextSegmentStat struct {
	Kind      string `json:"kind"`
	Segments  int    `json:"segments"`
	Tokens    int    `json:"tokens"`
	Cacheable bool   `json:"cacheable"`
	Images    int    `json:"images,omitempty"`
}

// DiscordCall holds one provider report. Cached reads and writes are already
// part of Input, and reasoning is already part of Output. Keep calls separate
// because a long-context rate applies to a single call, not a daily total.
type DiscordCall struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Input    int64  `json:"input"`
	Cached   int64  `json:"cached"`
	Written  int64  `json:"written"`
	Output   int64  `json:"output"`
}

// DiscordCharacterChange is one update_character call a paired bot made during a signed
// turn: the character sheet fields it set, by name, why ("own_growth" or
// "owner_request"), and the bot's one-line note explaining it, which the owner reads in
// the history. WhatIff only carries it back on the reply. The bridge owns the sheet,
// validates every field again and rewrites the prompt.
type DiscordCharacterChange struct {
	Fields map[string]json.RawMessage `json:"fields"`
	Reason string                     `json:"reason"`
	Note   string                     `json:"note"`
	// PromptEdits build the change into the bot's own instructions, which are the only personality
	// text the model gets. The bridge makes them in order and keeps them so the owner can undo both.
	PromptEdits []DiscordPromptEdit `json:"prompt_edits"`
}

// DiscordPromptEdit is one exact edit to the bot's instructions: the text Find, which appears exactly
// once, becomes Replace. Adding a sentence replaces a nearby sentence with itself plus the new one.
type DiscordPromptEdit struct {
	Find    string `json:"find"`
	Replace string `json:"replace"`
}

// ContextBreakdown is a snapshot of the model context assembled for one assistant turn:
// the segment rows in the order they were laid out, the estimated total, the display
// budget, and the model/provider that consumed it. It is captured at generation time and
// persisted on the assistant ChatMessage so the UI can show "what was in the model's head"
// for that reply. The total uses vendor-reported input usage when available; named
// context and tool-definition buckets are cl100k estimates, with a remainder bucket
// for vendor framing, image input, and other un-attributable tokens.
type ContextBreakdown struct {
	DiscordUsage []DiscordCall `json:"discord_usage,omitempty"`
	// DiscordCharacter lists the character sheet changes a paired bot made in this turn.
	DiscordCharacter []DiscordCharacterChange `json:"discord_character,omitempty"`
	// Version is the ContextBreakdownVersion in effect when this snapshot was written.
	Version     int                  `json:"version"`
	Segments    []ContextSegmentStat `json:"segments"`
	TotalTokens int                  `json:"total_tokens"`
	// BudgetTokens is the thread's checkpoint ceiling: once the turn's starting context passes
	// it, older turns are summarized at a later checkpoint.
	BudgetTokens int `json:"budget_tokens"`
	// CheckpointInputTokens is the input size the checkpoint compares to BudgetTokens: the
	// final call's input on a Standard turn (TotalTokens), the first call's on an Advanced one,
	// whose later calls also carry the run's own work. 0 when unknown (older snapshots).
	CheckpointInputTokens int `json:"checkpoint_input_tokens,omitempty"`
	// AgentLoop is the loop the turn ran ("standard" or "advanced"); "" on older snapshots.
	AgentLoop string `json:"agent_loop,omitempty"`
	// RunBudgetTokens is an Advanced run's own ceiling: a call input past it makes the run
	// compact its earlier steps into a work log before its next step. 0 on Standard turns.
	RunBudgetTokens int `json:"run_budget_tokens,omitempty"`
	// RunCompactions is how many times an Advanced run compacted its context.
	RunCompactions int       `json:"run_compactions,omitempty"`
	Model          string    `json:"model,omitempty"`
	Provider       string    `json:"provider,omitempty"`
	CapturedAt     time.Time `json:"captured_at"`
	// Inputs lists, by reference, what this context was built from. Absent on snapshots
	// captured before it existed.
	Inputs *ContextInputs `json:"inputs,omitempty"`
}

// Memory input stages: how a memory reached this turn's context.
const (
	// ContextMemoryStagePrefetch: loaded automatically for this turn by memory enrichment.
	ContextMemoryStagePrefetch = "prefetch"
	// ContextMemoryStageTool: pulled in by the agent during the turn (find_context).
	ContextMemoryStageTool = "tool"
)

// ContextInputs is the turn's input manifest: references (IDs and short content hashes, never
// content) to what the model saw, so "why was this loaded?" can be answered after the fact and
// retrieval can be evaluated offline. It is the first version of the invocation manifest.
type ContextInputs struct {
	// Memories are the memories retrieved for this turn, in load order.
	Memories []ContextMemoryInput `json:"memories,omitempty"`
	// ReplayedMemoryIDs are memories carried into this turn from earlier turns' context.
	ReplayedMemoryIDs []string `json:"replayed_memory_ids,omitempty"`
	// MemoryEnrichmentFailed is true when automatic memory loading failed for this turn.
	MemoryEnrichmentFailed bool `json:"memory_enrichment_failed,omitempty"`
	// MoodID is the active mode (mood) when one shaped the turn.
	MoodID string `json:"mood_id,omitempty"`
	// ScratchpadSHA and SummarySHA identify the scratchpad and checkpoint summary versions that
	// were in context (first 12 hex characters of their SHA-256).
	ScratchpadSHA string `json:"scratchpad_sha,omitempty"`
	SummarySHA    string `json:"summary_sha,omitempty"`
	// ContextScope is the chat's context scope when the turn ran ("account" or "sandbox"); a
	// sandboxed turn's context holds only memories created in the chat and no scratchpad. Always
	// present on a turn with a manifest.
	ContextScope string `json:"context_scope"`
	// ContextDepth is the chat's context depth when the turn ran ("standard" or "extended", ADR
	// 0x056); absent on older snapshots.
	ContextDepth string `json:"context_depth,omitempty"`
	// Retrieved are the items pre-turn retrieval added besides memories (ADR 0x056), by handle.
	Retrieved []ContextRetrievedInput `json:"retrieved,omitempty"`
}

// ContextRetrievedInput is one retrieved item besides memories: its type (ENTITY, SUMMARY,
// FILE_POINTER) and the handle that fetches it in full.
type ContextRetrievedInput struct {
	Type string `json:"type"`
	Ref  string `json:"ref"`
}

// ContextMemoryInput is one retrieved memory: which one, how it got here, and how relevant the
// retrieval scored it.
type ContextMemoryInput struct {
	ID        string   `json:"id"`
	Scope     string   `json:"scope,omitempty"`
	Stage     string   `json:"stage"`
	Relevance *float64 `json:"relevance,omitempty"`
}
