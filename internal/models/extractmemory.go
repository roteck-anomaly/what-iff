package models

type ExtractedMemory struct {
	Content    string           `json:"content" jsonschema_description:"The content of the memory"`
	Scope      string           `json:"scope" jsonschema_description:"The scope of the memory. e.g. 'User' or 'Chat'" jsonschema:"enum=User,enum=Chat"`
	Confidence MemoryConfidence `json:"confidence" jsonschema_description:"How confident you are that this memory is factually correct and durable." jsonschema:"enum=low,enum=medium,enum=high"`
	// Speaker is set only by the relay-thread extraction variant (ExtractedRelayMemory): the
	// display name of the Discord user the memory came from. It is not part of the default schema.
	Speaker string `json:"-"`
	// Shareable is set only by the open-sharing variant (ExtractedShareableMemory): whether the fact is
	// harmless enough for every conversation of the bot.
	Shareable bool `json:"-"`
}

type ExtractedMemoryResponse struct {
	Memories []ExtractedMemory `json:"memories"`
}

// ExtractedRelayMemory is the extraction schema variant used in a Discord relay thread,
// where the people talking are Discord users labelled by name ("alice (Discord, #general): ..."),
// not the account owner. It adds the speaker each memory came from.
type ExtractedRelayMemory struct {
	Content    string           `json:"content" jsonschema_description:"The content of the memory"`
	Scope      string           `json:"scope" jsonschema_description:"The scope of the memory. e.g. 'User' or 'Chat'" jsonschema:"enum=User,enum=Chat"`
	Confidence MemoryConfidence `json:"confidence" jsonschema_description:"How confident you are that this memory is factually correct and durable." jsonschema:"enum=low,enum=medium,enum=high"`
	Speaker    string           `json:"speaker" jsonschema_description:"The display name of the Discord user this memory came from, exactly as labelled before '(Discord' in their message. Use an empty string when it is unclear or the memory is your own observation."`
}

// ExtractedRelayMemoryResponse is the response of the relay-thread extraction variant.
type ExtractedRelayMemoryResponse struct {
	Memories []ExtractedRelayMemory `json:"memories"`
}

// ToExtracted converts the relay variant to ExtractedMemory, keeping the speaker.
func (r ExtractedRelayMemoryResponse) ToExtracted() []ExtractedMemory {
	out := make([]ExtractedMemory, 0, len(r.Memories))
	for _, m := range r.Memories {
		out = append(out, ExtractedMemory{
			Content:    m.Content,
			Scope:      m.Scope,
			Confidence: m.Confidence,
			Speaker:    m.Speaker,
		})
	}
	return out
}

// ExtractedShareableMemory is the extraction schema variant used in the owner's DMs with a bot on the open
// memory sharing level. It adds whether each fact is harmless enough for every conversation.
type ExtractedShareableMemory struct {
	Content    string           `json:"content" jsonschema_description:"The content of the memory"`
	Scope      string           `json:"scope" jsonschema_description:"The scope of the memory. e.g. 'User' or 'Chat'" jsonschema:"enum=User,enum=Chat"`
	Confidence MemoryConfidence `json:"confidence" jsonschema_description:"How confident you are that this memory is factually correct and durable." jsonschema:"enum=low,enum=medium,enum=high"`
	Shareable  bool             `json:"shareable" jsonschema_description:"True only when the fact is clearly harmless to mention in any of the bot's conversations, such as a taste, a hobby or a plan. False for anything about health, money, relationships, where the user lives or works, other people, or anything said in confidence, and false when unsure."`
}

// ExtractedShareableMemoryResponse is the response of the open-sharing extraction variant.
type ExtractedShareableMemoryResponse struct {
	Memories []ExtractedShareableMemory `json:"memories"`
}

// RetrievalPlan is the extended context depth's planning output (ADR 0x056 §4): the memory query
// plus hints for the other sources, from the same single utility call. Standard depth keeps
// MemoryQuery, so its call is unchanged.
type RetrievalPlan struct {
	Query         string   `json:"query" jsonschema_description:"The semantic search query for memories and past conversation summaries; empty when should_enrich is false"`
	ShouldEnrich  bool     `json:"should_enrich" jsonschema_description:"Whether the message would benefit from recalled memories and past conversations"`
	Names         []string `json:"names" jsonschema_description:"Names of specific people, places, pets, projects, files or other things the message refers to, as written; empty when none"`
	AboutDocument bool     `json:"about_document" jsonschema_description:"Whether the message is about a document or file the user shared"`
	RefersBack    bool     `json:"refers_back" jsonschema_description:"Whether the message refers back to something said earlier in this conversation"`
}

type MemoryQuery struct {
	Query        string `json:"query" jsonschema_description:"The query to search for memories"`
	ShouldEnrich bool   `json:"should_enrich" jsonschema_description:"Whether to message the message context with the memories based on the user message"`
}
