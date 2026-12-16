# Integrating with What Iff

How an outside program (a bridge, an automation, another project) talks to a What Iff account, which API to use, and what to expect from it.
For how to *use* the webhook API, with examples, see the [webhooks guide](https://whatiff.chat/guides/webhooks.html).
This page is the maintainers' reference: the rationale for the webhook surface is in [ADR 0x023](adr/0x023-webhook-read-access.md); the contract is in [`openapi.yaml`](../openapi.yaml).

## Two surfaces

| | Session API | Webhook surface |
|---|---|---|
| **For** | First-party clients (the web app) | Non-interactive, server-to-server integrations |
| **Credential** | An account session (JWT), obtained by signing in | A static `wht_` token created under Integrations, sent as `Authorization: Bearer wht_...` |
| **Paths** | `/api/...` | `/api/webhooks/...` |
| **Reach** | The whole product | A deliberately small set of operations, each behind a scope |
| **Response shapes** | Full internal shapes | Allow-listed subsets that never include private working state |

A webhook token acts as the account that created it, limited to the scopes it was created with.
Integrations should use the webhook surface and never hold an account credential.

## Capability inventory

The spec has 132 operations on 100 paths.
By area (`tags` in the spec):

| Area | Operations | On the webhook surface |
|---|---:|---|
| Personality Management | 17 | List (names only) |
| Chat Management | 17 | List threads |
| Memory Management | 15 | No |
| MCP Integrations | 13 | No |
| Chat Messages | 9 | List, get one |
| User Management | 7 | No |
| AgentJob Management | 7 | No |
| Ritual Management | 6 | No |
| Webhooks | 6 | (the surface itself) |
| Admin | 5 | No |
| Billing | 5 | No |
| Job Management | 5 | Get one |
| Account Export | 5 | No |
| File Attachments | 5 | No (metadata is inside messages) |
| Authentication | 3 | No |
| Webhook Tokens | 3 | No (session-managed) |
| System | 2 | No |
| Model Management | 1 | No |
| Search | 1 | No |

### The webhook surface today

| Operation | Scope | Purpose |
|---|---|---|
| `POST /webhooks/chat/{chatId}/messages` | `messages:write` | Post a message (`user`, `owner_dm`, `assistant` or `background` mode) |
| `GET /webhooks/chat` | `chat:read` | List threads; `personality_id` filters by persona |
| `GET /webhooks/personality` | `chat:read` | List personas (id, name, cover) to choose a filter from |
| `GET /webhooks/chat/{chatId}/messages` | `chat:read` | Read a thread, newest first, paged or by cursor |
| `GET /webhooks/chat/{chatId}/summary` | `chat:read` | Read a thread's running summary and where it ends |
| `GET /webhooks/chat/chat-message/{id}` | `chat:read` | Read one message |
| `GET /webhooks/job/{id}` | `chat:read` | Poll a background job |

### Verified owner DMs

A self-hosted operator can trust a Discord bridge to attest to an incoming one-to-one DM. The bridge must check the logged-in bot, sender and DM channel against an independent pairing. Keep the bridge and its key private. Anyone with both the signing key and a write token for the account can act as that bridge.

Set `WHATIFF_OWNER_DM_BINDINGS` to the path of a private JSON file readable by the API process. For Docker, mount the file read-only and use its container path. Use a nonempty array with one object per paired personality and one dedicated sandbox per object. Each object contains:

- `user_id`, `thread_id`, `personality_id` as canonical WhatIff UUID strings.
- `discord_user_id`, `discord_bot_id`, `discord_channel_id` as positive integers for the owner, bot user and direct conversation.
- `signing_key` as 32 random bytes encoded in hex. Generate a separate key for each pairing, independent of all bearer tokens.

With the variable unset, ordinary sends work as before and signed mode is unavailable. A configured file that cannot be read or parsed blocks webhook sends. The server rereads it on each send. Stop the bridge before unpairing because removing a thread from the file reopens ordinary webhook writes to it.

Send a text-only `owner_dm` request with the usual write token, `message`, `client_timezone` and `owner_dm_proof`. Form the proof as `v1.<timestamp>.<message ID>.<signature>`. The signature is the hex HMAC-SHA256 of these UTF-8 fields joined by single line feeds, with no final separator:

1. The literal `v1`, WhatIff user ID, thread ID and personality ID.
2. Discord owner ID, bot user ID and DM channel ID.
3. Unix time in seconds at send time and the Discord message ID, both in decimal.
4. The time zone string and the trimmed message, preserving internal line breaks.

The time must be within 60 seconds of the API clock. The database rejects another delivery of that event to the same thread while its message exists. The server refuses native relay destinations, archived threads, non-sandboxes, attachments, rituals and model or response overrides. A successful request starts one normal billable user turn. The pairing grants no additional webhook read scope and does not conceal stored messages from the account or its read tokens.

### Paired Discord operations

The optional `channels` array in each pairing lists objects with numeric `guild_id`, numeric `discord_channel_id` and a distinct sandbox `thread_id`. Never reuse a DM thread for a guild. Ordinary webhook sends are blocked for all reserved threads.

Send `POST /api/webhooks/chat/{chatId}/discord` with both token scopes. Set `X-Discord-Bridge-Signature` to the hexadecimal HMAC-SHA256 of the UTF-8 bytes of `v2`, a line feed, the canonical destination chat UUID, a line feed and the exact JSON body. Include the paired account, personality, owner, bot, channel, guild (zero for DM), current Unix timestamp and action. The API accepts a 60-second clock difference. The full schema is in OpenAPI.

- `message` includes actual author and event IDs. Only direct events from the owner receive DM access. A signed context and up to eight inline images are used for one input. The complete request must fit in 9 MiB. Each accepted event starts a billable reply. A repeated event cannot start another reply while the saved message exists.
- Set `remember` to false on a message to turn off fact recall, explicit sharing and new fact extraction through the usual turn options. This leaves the transcript, summaries and scratchpad in place.
- `archive` on the owner route previews the number of active, unstarred paired facts plus a revision. An optional RFC 3339 `since` limits creation time. Confirm with the same filter and the returned `revision`. A changed set fails with HTTP 409. Restore individual facts from Archived in WhatIff. This leaves messages and notes intact.
- `media` requires the original Discord `message_id`, WhatIff `job_id` and its `result_id` on the same signed route. It returns up to four images (8 MiB total) as base64 strings in `images` and a `skipped` count. Existing gallery copies and context references are excluded. No caller-supplied paths or attachment IDs are accepted.
- `list` returns up to 100 paired chat facts from the requested offset. `save` requires the displayed ID and revision plus the new visibility and allowed chat IDs. A conflict requires a reload. Only the DM route accepts these operator commands.
- For one selected fact, confirm the action with the owner and send `archive_memory` or `delete_memory` with just the listed `id` and `updated_at` in `edit`. Show the `starred` flag because both actions accept a deliberate selection of a starred fact. Archive keeps the audience for **Unarchive**. Delete permanently removes the fact and its embeddings. Neither edits messages or notes. On HTTP 409, reload the list and confirm again.
- On the signed owner route, `list_archived` accepts the same offset as `list` and returns only inactive paired facts. Send `restore_memory` with the displayed `id` and `updated_at` in `edit`. Restore keeps the original permissions and star. On HTTP 409, reopen the archive before confirming again. No archived facts enter Discord replies.
- A paired owner can send `new_personality` with `setup_name` and `setup_prompt`, or `new_sandbox` with `setup_name` and `setup_personality_id`. Each returns the new ID with HTTP 201. List the account again after an interrupted request before creating another record.
- On the owner route, `prompts` reads the personality's system prompt and custom scratchpad update prompt, the owner's DM sandbox scratchpad and a revision. Send all four values under `prompts` with `save_prompts`. Reload before retrying an HTTP 409. A manually entered note on a protected bot is available only on that verified owner DM.
- A signed message can choose `task.agent_loop` (standard or advanced) and `task.context_depth` (standard or extended). Omit either to follow the sandbox. The wider window does not expand permissions. Assistant message reads and stateless decisions can include `discord_usage`, a list of model/provider token counts. Each input count includes cached reads and writes. These counts exclude separate background jobs and media charges.
- On the signed owner route, `provider_settings` returns `presets` and `providers` including the provider origin, four-character key hint, enabled model IDs and revision. Only servers where accounts supply keys expose this menu.
- For `add_provider`, send a private `provider_change` with the preset, optional name and key, plus `base_url` and `flavor` for Custom. For `replace_provider_key` or `remove_provider`, send the top-level `connection_id` with the reviewed `revision` inside `provider_change`. A replacement takes a new `key`. All three writes require the current WhatIff password in `provider_change.current_password`. Keep credentials out of Discord and logs. Adds and replacements test the listing before saving. Removal returns HTTP 204 and deletes the connection's models.
- On servers where accounts supply keys, the signed owner route also manages chat models on existing connections. `providers` returns a `providers` list with only `id` and `name`. Send `provider_models` with `connection_id` to fetch that provider's `models`. Each entry has a provider `id`, display `name`, nullable `tools` and `vision` flags and a `model_id` UUID when enabled (null when off).
- Send `save_provider_models` with the same `connection_id`, provider IDs in `enable_models` and enabled account UUIDs in `disable_models`. A batch contains 1 to 400 changes. The server checks the provider again and saves the changes together. A stale choice or protected default returns HTTP 409. Check local task assignments before disabling models. After a timeout, reload before retrying.
- The signed model menus exclude known specialist endpoints such as embeddings and voice-only models. An enabled specialist can still be disabled in provider management. A provider refresh checks text input and output when reported, and a negative image flag suppresses vision. An omitted tool flag means unknown. Ordinary chat does not require tools.
- `models` lists the account's chat models. `task` can select a model, supported reasoning effort and token budget on a message or a stateless call. A message may also override the memory, memory_merge, summary, scratchpad and simple utility roles for that turn. The summary and scratchpad each inherit memory unless selected separately.
  With `include_assignments`, `assignments.defaults` maps dm, think, memory, memory_merge, simple and image to catalog IDs. A utility can report `off` or `unset`. An unresolved default has no ID. `assignments.channels` maps paired channel sandbox IDs to their own model IDs. `assignments.image_models` contains the usable generators with id, name and provider. Pass the exact id in `image_model` on a message. The selection never changes the list of sandboxes with the image tool enabled (`assignments.image_enabled`).
- `assignments.image_permissions` maps each editable sandbox UUID to a boolean. On the signed owner route, send `save_image_permissions` with an `image_permissions` map containing only changed UUIDs and their new booleans. Omitted destinations and unrelated tools stay unchanged. A stale switch rejects the entire edit with HTTP 409. Reload before retrying.
  Each model includes `reasoning_efforts`, `service_tiers` for those utility roles and `output_token_limits` for ordinary tasks. An empty list offers only the default. Toggle reasoning uses `medium` for On. Custom connections omit explicit effort and tier choices. Set `include_output_limits` to true on a signed `models` request to read output limits from the account's enabled provider connections. This only lists models. Pairing omits the flag. A missing or unavailable provider maximum gives `provider_output_limit: null`. A positive value is the reported output maximum, separate from context length.
  Use `min_output_tokens` through `max_output_tokens` for a custom cap or zero for Default. The range starts at 16 and ends at the lower of 32,768 and any reported maximum. A maximum below the minimum leaves only Default. Providers may enforce additional limits when their maximum is unknown.
- `think` makes a metered stateless call with the paired personality and supplied prompt. It has no tools, history, scratchpad or memory access. Treat timeouts as uncertain and never retry a paid call automatically.

A pairing key together with the account token grants access to paired memory text and changes. Keep the files private. Model responses, posted messages and existing conversation history can repeat information already shared. Revoking a fact prevents future retrieval and cannot retract past text.

### Where new operations belong

An operation goes on the webhook surface only if all of these hold:

1. A non-interactive integration genuinely needs it.
2. It has its own scope, off by default for existing tokens.
3. It returns an allow-listed shape (see `internal/models/webhook_message.go`), not an internal struct.
4. It never exposes private working state: system prompts, scratchpads, memories, credentials, or other accounts' data.

Everything that manages the account (creating or editing personas, memories, connectors, billing, export) stays on the session API.

## Recommended integration paths

The step-by-step recipes, with copy-and-paste examples, are in the [webhooks guide](https://whatiff.chat/guides/webhooks.html): sending a message, following the job to the reply, walking a thread's history, and finding threads by persona.
The principles behind them, for anyone designing an integration or extending the API:

- **Sends that run the agent are asynchronous.** Follow the job until `result_id` is set (it appears at `inference_complete`); waiting for `complete` is unnecessary.
- **Walk history with `cursor`, not `page`.** A cursor stays correct while new messages arrive; offsets do not.
- **Look threads up by persona** instead of hard-coding thread ids, because threads are created and archived over time.

**Bridges (Slack, Discord and similar).**
The bridge holds one token with only the scopes it needs, keeps its own mapping from an external channel to a What Iff chat id, posts inbound messages, and polls for replies.
One token per bridge lets you revoke it alone.
First-party clients use the session API instead.

**A self-hosted copy (remote sync).**
What Iff itself is the first-party client of this surface: a self-hosted server with remote sync on holds a `chat:read` token from the hosted app and copies its owner's threads in, walking the thread list and each changed thread's messages with `cursor` ([ADR 0x033](adr/0x033-mullet-mode-remote-sync.md)).
It needs nothing beyond `chat:read`, which is why persona prompts, memories and attachments are not part of the copy.
It syncs when the local app is used rather than on a clock, so a connected home server costs this surface little more than its owner's own visits; see the [remote sync guide](../web/app/guides/remote-sync.md).

## What to expect from the contract

| Topic | Status | Detail |
|---|---|---|
| Authentication | Implemented | `Authorization: Bearer wht_...`; revoked or unknown tokens are 401. |
| Authorization | Implemented | Scopes `messages:write` and `chat:read`; a missing scope is 403, checked before any lookup. Tokens from before scopes are write-only. Reads cover the token owner's data only. |
| Unavailable, other people's, deleted | Implemented | A chat, message or job that is not yours and one that does not exist are both 404 with the same wording. There is no soft-delete or redaction state: a deleted thread is a 404. |
| Errors | Implemented | JSON body with an `error` message. 400 for malformed input (filters are rejected, never ignored), 401, 403, 404, 500. |
| Pagination and ordering | Implemented | Messages newest first, ordered by `sent_at` then `id`. `limit` defaults to 20, clamped to 100. Offset (`page`) or keyset (`cursor`). |
| Consistency | Implemented | Live reads, `Cache-Control: no-store`. A message is readable once it is stored; a reply is readable once the job reports its `result_id`. |
| Provenance | Partly | `origin`, `generation_model`, `generation_personality`. Webhook-written assistant messages are marked `none` / `webhook`. A user message posted by webhook looks the same as one typed in the app. |
| Read and delivery state | Partly | `read_status` per message; job `status` for processing. No delivery receipts. |
| Audit | Partly | Each read logs the operation and token id (never content). No per-token audit trail in the product UI; `last_used_at` is shown per token. |
| Retries | Guidance | `GET` is safe to retry. `POST` is not idempotent. |
| Idempotency | Tracked | No idempotency key on `POST`; a retried `POST` can create a duplicate message. |
| Rate limits | Tracked | None on the webhook routes yet ([#247](https://github.com/theimaginaryfoundation/what-iff/issues/247)). The page-size cap bounds the cost of one request, not the request rate. Poll job status at a sensible interval (a second or more). |
| Push / callbacks | Not available | What Iff does not call out to integrations. Poll. |

## Follow-ups

Tracked in ADR 0x023: per-chat token scoping; an ascending "messages since" read for cheaper polling; rate limiting; an idempotency key on `POST`; marking webhook-posted user messages; attachment downloads; outbound event delivery; message search.
