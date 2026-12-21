# Package: `internal/handlers/webhook`

## Role

- The paired Discord route checks both scopes, the exact signed body, server-selected chat, guild and bot identities, and request age.
  Only owner messages may request public memory access or name specific paired Discord IDs, which the handler resolves to sandbox IDs before dispatch.
  The media operation restricts relay downloads to images produced by the matching event and job.
  Only the owner route accepts archive, editor, model catalog and stateless planning operations.
  `save_image_permissions` accepts explicit changes to the image tool only for current paired sandbox IDs.
  `memory_sharing` reads and `save_memory_sharing` saves the bot's memory sharing level, accepting only strict, shared or open.
  The owner can page through archived facts separately from active ones.
  Single archive, restore and delete require the selected fact ID and timestamp independently of the bulk archive preview.
  The owner-only `providers`, `provider_models` and `save_provider_models` actions use the account-key deployment's connection handler and reject writes on read operations.
  Provider settings and changes use a separate owner-only dispatch with a write-only payload and no credentials in the response.
  A signed owner can create a personality or a sandbox, read the bot prompts and submit a revision-checked edit.
  A signed reply and a stateless decision can report provider token counts without the context manifest.
  The catalog lists effective reasoning choices, utility service tiers and bridge output presets without exposing connection credentials.
  An owner can request inherited assignments and available image generators with `include_assignments`.
  Signed messages can select separate summary and scratchpad utilities and an exact image engine.
  A signed message marks whether the owner wrote it (`OwnerAuthor`), which needs both the owner's author ID and the bridge's `owner_authored` statement that the owner wrote every bundled message.
  It also gives the turn a recorder for `update_character`, whose changes the reply returns as `discord_character`.
  Only an explicit `include_output_limits` catalog read contacts configured providers for output maxima and capability restrictions.
  An explicit provider restriction can remove a chat option or disallow pictures for that request.

HTTP handlers for the **webhook surface**: static-token management for the signed-in user, and the scoped routes an outside integration calls with that token.

## Responsibilities

- **Token management** (`tokens.go`): create, list and revoke webhook tokens under `/api/webhook-tokens`, authenticated as the account (session JWT).
  Creation takes the token's scopes and stores exactly those; omitting them gives `messages:write` only.
- **Send** (`messages.go`): `POST /api/webhooks/chat/{chatId}/messages` in `user`, `owner_dm`, `assistant` or `background` mode.
  `owner_dm.go` checks the operator's pairing and a fresh HMAC over the account, destination and exact message before dispatch.
  A paired thread refuses all other webhook sends, including background runs.
- **Read** (`reads.go`, `read_params.go`): `GET /api/webhooks/chat`, `/personality`, `/chat/{chatId}/messages`, `/chat/{chatId}/summary`, `/chat/chat-message/{id}` and `/job/{id}`.
  `/summary` serves a thread's running summary and `window_start`, derived from the messages the scope already serves; remote sync copies it (ADR 0x033).
  Each mirrors a session-API read and calls the same datastore method, but returns an allow-listed shape.
- Does **not** authenticate requests or check scopes itself: `middleware.WebhookAuthMiddleware` and `middleware.RequireWebhookScope` do, wired in `RegisterWebhookRoutes`.

## Key types and entry points

| Symbol | Notes |
|--------|--------|
| `Handler`, `NewHandler` | Takes a `Provider` (datastore reads and token storage), a `MessageAgent` (runs sends), and a logger. |
| `RegisterWebhookRoutes` | Mounts the webhook routes and attaches the scope each requires: `messages:write` for the POST, `chat:read` for the six GETs. |
| `RegisterTokenRoutes` | Mounts the session-authenticated token management routes. |
| `pagingFrom`, `*FiltersFrom` | Strict query parsing shared by the list routes. |

## Dependencies

- **Inbound:** `internal/server` (router setup).
- **Outbound:** `internal/datastore` (through `Provider`), `internal/agent` (through `MessageAgent`), `internal/middleware`, `internal/models`, `internal/handlers/handlerutils`, `mux`, `zap`.

## Non-obvious decisions

- **Reads need their own scope.**
  A token with no stored scopes (every token created before scopes existed) is write-only, so adding the read routes gave no existing token read access.
  See [ADR 0x023](../../../docs/adr/0x023-webhook-read-access.md).
- **Responses are a subset, not the internal structs.**
  Messages use `models.WebhookMessage` and personas use `models.WebhookPersonality`, so tool calls, model reasoning, portrait thumbnails, storage keys and a persona's system prompt and scratchpad are never served.
  Threads and jobs are returned as the session API returns them because their JSON already omits private fields.
- **Not yours is not found.**
  The datastore folds ownership into its queries, and `readFailed` maps every "missing or someone else's" outcome (including a job lookup's unauthorized) to the same 404 wording.
- **Malformed filters are rejected, not ignored.**
  The session list routes skip a filter they cannot parse; these return 400, so an integration cannot believe it filtered when it did not.
- **`limit` is clamped to 100** (default 20); every read response is `Cache-Control: no-store`.
- **Reads are audited without content:** `auditRead` logs the operation, token id and row count.

## Testing

- `messages_test.go` — ordinary send modes, cross-account denial and a signed owner DM fixture from the bridge.
- `reads_test.go` — every read route through a real router with the scope middleware: token and scope enforcement, the allow-listed response shapes, cursor and page paths, malformed input, not-found behaviour, persona filtering, and the audit log.
  `reads_mock_test.go` holds the mock provider's read methods.
- `tokens_test.go` — scope handling at token creation.
- The scope rules themselves are tested in `internal/models/webhook_token_test.go` and `internal/middleware/webhook_scope_test.go`; storage of scopes, including pre-scopes tokens, is in `internal/datastore/webhooktoken_test.go`.

## Related documentation

- [ADR 0x023: Webhook read access and token scopes](../../../docs/adr/0x023-webhook-read-access.md)
- [Webhooks guide](https://whatiff.chat/guides/webhooks.html) — how to use the API, with examples; published on the docs site and linked from the token help hint in the app.
- [Integration reference](../../../docs/integrations.md) — capability inventory and recommended patterns.
- [Architecture summary](../../../docs/ARCHITECTURE_SUMMARY.md) — HTTP Layer.
