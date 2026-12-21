---
title: Webhooks & API
heading: Webhooks: Connect Other Apps to Your Threads
summary: Connect other apps to your threads: create an API token, send messages, follow replies, and read conversations over HTTPS.
description: Connect other apps to your WhatIff threads: create an API token, send messages, follow replies, and read your conversations over HTTPS.
intro: Post a message into a thread, wait for your personality's reply, and read the conversation back, all from your own app, script, or automation.
section: connect-and-extend
order: 30
editions: [oss, hosted]
covers: [web/app/src/app/features/integrations/integrations-webhooks-tab.component.html, web/app/src/app/features/integrations/integrations-webhooks-tab.component.ts, docs/integrations.md]
---

Webhooks use plain HTTPS and JSON, so they work from `curl`, a script, or any language. Every call acts as **you**, using a token you create and can revoke at any time.

## What You Can Do

<!-- table: What each webhook request does and which token permission it needs. -->
| You want to | Use | Token needs |
| --- | --- | --- |
| Post a message into a thread and get a reply | `POST /webhooks/chat/{chatId}/messages` | Post messages |
| Check whether a reply has finished | `GET /webhooks/job/{jobId}` | Read threads |
| Read a thread's messages | `GET /webhooks/chat/{chatId}/messages` | Read threads |
| Read one message | `GET /webhooks/chat/chat-message/{messageId}` | Read threads |
| List your threads, optionally for one personality | `GET /webhooks/chat` | Read threads |
| List your personalities, to pick one | `GET /webhooks/personality` | Read threads |

A token can only ever see and change **your own** threads. It can't create, edit, or delete threads or personalities, change settings, or read a personality's instructions, scratchpad, or memories.

## 1. Create a Token

1. Open **Tools** in the sidebar (the wrench icon) and choose the **Webhooks** tab.
2. Give the token a name that says what it's for, like `Slack bridge`.
3. Choose what it may do: **Post messages** lets the app post into your threads and trigger replies; **Read threads** lets it read your threads, messages, reply progress, and personality names. Tick only what the app needs. A bridge usually needs both; a read-only dashboard needs only reading.
4. Select **Create Token** and copy the token. It starts with `wht_` and is shown **once**.

Each token shows what it can do and when it was last used. Revoke one at any time and anything using it stops working immediately.

<!-- slot: plan-note -->
<!-- /slot -->

### Where to Send Requests

The examples use two placeholders:

<!-- slot: api-address -->
```
export WHATIFF_API="http://localhost:8080/api"   # your API server's address, plus /api
export WHATIFF_TOKEN="wht_..."                   # the token you just copied
```
<!-- /slot -->

Send the token in the `Authorization` header on every request: `Authorization: Bearer $WHATIFF_TOKEN`.

## 2. Find the IDs You Need

A **thread's ID** is the last part of its address. Open the thread in WhatIff and copy it from the URL: `https://<your WhatIff address>/chat/<chatId>`.

You can also list your threads (needs **Read threads**):

```
curl -s -H "Authorization: Bearer $WHATIFF_TOKEN" "$WHATIFF_API/webhooks/chat?limit=5"
```

## 3. Send a Message

```
curl -s -X POST "$WHATIFF_API/webhooks/chat/$CHAT_ID/messages" \
  -H "Authorization: Bearer $WHATIFF_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"mode": "user", "message": "Summarise the latest alerts"}'
```

`mode` says what you want to happen:

<!-- table: The four message modes, what each does, and what comes back. -->
| Mode | What it does | Response |
| --- | --- | --- |
| `user` | Posts your message as you, and your personality replies. | `202 Accepted`, with a `job_id` to follow |
| `owner_dm` | Posts a signed Discord DM to a paired sandbox on a self-hosted server. | `202 Accepted`, with a `job_id` |
| `background` | Asks your personality to do something without adding your instruction to the thread. Optionally add `"model_id": "<id>"` to use a different model for this run. | `202 Accepted`, with a `job_id` |
| `assistant` | Adds a message to the thread as the assistant. Nothing is run. Handy for notes and alerts. | `201 Created` |

You can also send `"client_timezone": "Europe/London"` so the personality sees times in your timezone.

Use `owner_dm` only with a Discord bridge paired by your server operator. The bridge signs each message. A paired thread rejects other webhook sends. Anyone with **Read threads** can still read its messages. A paired Discord bridge can pass facts you explicitly share to another paired conversation. It cannot use that permission to read the original messages. If you enable picture delivery in the bridge, it can also fetch images produced by its own signed exchange. Files opened only for reference stay in WhatIff. An owner can also archive unstarred facts in the paired threads after reviewing the count. Restore them from Archived. Messages and notes remain in the threads.

In a paired WhyNott panel, choose **New Bot** to create a personality and separate sandbox conversations or select existing ones. The bot starts offline. **System Prompt** and **Custom scratchpad update prompt** affect the personality across conversations. **Scratchpad** edits the owner DM’s notes. Keep private details out of the shared prompts.

Open the bot’s **Task Models** box in WhyNott to see the models it inherits. **Checkpoint summaries** and **Scratchpads** follow **Memory extraction** until you choose a model for either task. With memory privacy enabled, matching selections write both notes in one request. Different models or settings use two requests with the same verified facts.

Open **Task Models → Image generation** in WhyNott to choose a generator. Press Tab to reach **Allow image generation**. Use ↑ and ↓ to select **Owner DM** or a paired channel and ← and → to switch it off or on. Press Enter to return to the bot page, then Enter to save. Choosing a generator alone leaves permissions unchanged.

Turn on **Discord Behavior → Deliver reply pictures** if you want generated images sent to Discord. **Pictures** selects the model that reads incoming images.

In your paired owner DM, ask a bot with memory tools enabled to “Remember that I prefer tea. Keep it between us.” This saves a **Private** fact for verified owner DMs. **Local** keeps a fact in its original conversation. To change a saved DM fact, identify it clearly. “Share my tea preference in #general” selects **Restricted** for your DM and that paired channel. “Remember my tea preference everywhere” selects **Public** for all paired conversations, including future ones. Send one request at a time. If a channel name is ambiguous, use a Discord channel mention. Check the result under **Memories → Active memories** in WhyNott.

A paired bot's **memory sharing** level decides where the facts it saves on its own can be recalled. On **Strict**, every new fact is **Local**; existing bots start on Strict. On **Shared with you**, where a bot the Discord bridge creates starts, a fact learned in a paired server channel is **Restricted** to that channel and your DMs, and a fact from your DMs stays **Local**. **Open** works like Shared with you, and the bot also marks each new fact from your DMs harmless or not: harmless ones, such as a hobby, become **Public**, and anything personal stays **Local**. The bot can misjudge, so choose Open only if that risk is acceptable. A new level applies to facts saved afterwards. A bridge reads and changes the level with the owner-only `memory_sharing` and `save_memory_sharing` actions.

When a checkpoint finds the same wording as an active fact with a different rule in that conversation, it keeps the original permissions and skips the new copy. Capitalization, spacing and a final period can differ. A paraphrase can still become a separate fact.

In WhyNott, open a memory and press **Tab** to reach **Actions**. Choose **Archive memory** to stop using that fact in replies. To bring it back, open **Memories → Archived memories** in WhyNott, select the fact and confirm **Restore memory**. Its saved visibility applies again. You can also choose **Unarchive** under **Memory Manager → Archived** in WhatIff. **Delete memory** permanently removes the selected fact. All three actions ask for confirmation and leave messages, summaries and scratchpads intact. Your bot may learn the same fact again from those sources.

**Agent Loop** and **Context depth** apply to the bot’s next replies. Extended gives a sandbox a larger context window while keeping its access restrictions. The Spending table estimates model costs from reported tokens. A dash means usage or prices were unavailable. Separate background tasks and media may add costs.

A paired bridge can list your chat models and show the reasoning and background service options WhatIff supports for each one. It can check output limits and filter out known speech, embedding and other specialist models without generating a reply. A model can answer text without tools. Choose a model with image support for pictures. You can set a custom limit from 16 to 32,768 tokens. A lower reported provider maximum reduces that range. When the maximum is unknown, the provider can still reject a setting. Choose the default to leave the limit up to WhatIff.

A `user` message answers like this:

```
{
  "id": "5b0e8f1a-6c1d-4b8e-9d51-2e4f7a9c0b33",
  "job_id": "8d9b7e54-3f0a-4a52-9a43-0f6f2d7a1c11",
  "type": "chat_message",
  "mode": "user"
}
```

`id` is your message's ID. `job_id` is the reply being written. Replies take a few seconds, so the call returns right away and you follow the job.

<!-- slot: cost -->
> **What it costs.** A `user`, `owner_dm` or `background` message runs your personality, so your model provider bills it like any other reply. An `assistant` message runs no model, so it costs nothing.
<!-- /slot -->

## 4. Get the Reply

Ask about the job until it has a `result_id`:

```
curl -s -H "Authorization: Bearer $WHATIFF_TOKEN" "$WHATIFF_API/webhooks/job/$JOB_ID"
```

```
{
  "id": "8d9b7e54-3f0a-4a52-9a43-0f6f2d7a1c11",
  "job_type": "chat_message",
  "status": "inference_complete",
  "result_id": "a1b2c3d4-e5f6-4a7b-8c9d-0e1f2a3b4c5d",
  "created_at": "2026-10-01T14:30:05Z",
  "updated_at": "2026-10-01T14:30:11Z"
}
```

- **`result_id` appears** as soon as the reply exists, when `status` reaches `inference_complete`. That is the ID of the reply message.
- `status` finishes at **`complete`** once the reply's follow-up work (picking an expression, tidying up context) is done too. You don't need to wait for it.
- **`failed`** or **`cancelled`** means no reply is coming. A failed job has an `error` saying why.
- Earlier values (`pending`, `processing`) mean it's still working. Check again in a second or two.

Then read the reply:

```
curl -s -H "Authorization: Bearer $WHATIFF_TOKEN" "$WHATIFF_API/webhooks/chat/chat-message/$RESULT_ID"
```

```
{
  "id": "a1b2c3d4-e5f6-4a7b-8c9d-0e1f2a3b4c5d",
  "chat_id": "3e8c1f20-7a4b-4d6e-9f12-5b8a0c2d4e66",
  "message": "Here's the summary you asked for.",
  "origin": "Assistant",
  "read_status": "unread",
  "sent_at": "2026-10-01T14:30:10Z",
  "generation_model": "claude-sonnet-4",
  "generation_personality": "Vix",
  "generation_mood_name": "Research",
  "generation_expression_label": "warm smile",
  "attachments": [
    { "id": "f0e1d2c3-b4a5-4968-8776-655443322110", "name": "chart.png", "file_type": "image/png", "description": "quarterly chart" }
  ]
}
```

`origin` is `User` or `Assistant`. `sent_at` is always present. The `generation_*` fields describe the reply: the model, the personality, the [mode](advanced-features.md#modes) that was active (the API still calls modes "moods", hence `generation_mood_name`), and the expression it showed. Fields that don't apply are left out. Attachments are listed (name, type, description) but their files can't be downloaded this way. For a `background` run, follow the job the same way; the reply lands in the thread, so read the newest messages (below).

### All Together, in Python

This sends a message, waits for the reply, and prints it. It uses only the standard library.

```
import json, os, time, urllib.request

API, TOKEN = os.environ["WHATIFF_API"], os.environ["WHATIFF_TOKEN"]

def call(method, path, body=None):
    req = urllib.request.Request(
        f"{API}{path}", method=method,
        data=json.dumps(body).encode() if body is not None else None,
        headers={"Authorization": f"Bearer {TOKEN}", "Content-Type": "application/json"},
    )
    with urllib.request.urlopen(req) as resp:
        return json.load(resp)

def ask(chat_id, text, timeout=120):
    sent = call("POST", f"/webhooks/chat/{chat_id}/messages", {"mode": "user", "message": text})
    deadline = time.time() + timeout
    while time.time() < deadline:
        job = call("GET", f"/webhooks/job/{sent['job_id']}")
        if job.get("result_id"):
            return call("GET", f"/webhooks/chat/chat-message/{job['result_id']}")["message"]
        if job["status"] in ("failed", "cancelled"):
            raise RuntimeError(job.get("error") or f"job {job['status']}")
        time.sleep(1.5)
    raise TimeoutError("no reply yet; check the job later")

print(ask(os.environ["CHAT_ID"], "Summarise the latest alerts"))
```

## 5. Read a Thread

```
curl -s -H "Authorization: Bearer $WHATIFF_TOKEN" "$WHATIFF_API/webhooks/chat/$CHAT_ID/messages?limit=20"
```

Messages come back **newest first**:

```
{
  "results": [ { "id": "a1b2c3d4-…", "origin": "Assistant", "message": "Here's the summary you asked for.", "sent_at": "2026-10-01T14:30:10Z" } ],
  "total_count": 42,
  "page": 1,
  "next_cursor": "MjAyNi0xMC0wMVQxNDozMDowNVp8NWIw…"
}
```

(Each entry is a full message like the one above; two fields are shown here to keep it short.)

To go further back, pass `next_cursor` as `cursor`:

```
curl -s -H "Authorization: Bearer $WHATIFF_TOKEN" "$WHATIFF_API/webhooks/chat/$CHAT_ID/messages?limit=100&cursor=$NEXT_CURSOR"
```

Use `cursor` rather than `page` for walking a whole thread: it stays correct even if new messages arrive while you read, which page numbers don't. When a page comes back empty, you've reached the start.

Filters (all optional):

<!-- table: Optional filters for reading a thread's messages. -->
| Parameter | Meaning |
| --- | --- |
| `limit` | Messages per page. Default 20, at most 100 (larger values are capped). |
| `origin` | `user` or `assistant`: only that side of the conversation. |
| `min_date`, `max_date` | Only messages sent at or after / at or before this time, like `2026-10-01T00:00:00Z`. |

## 6. Find Threads by Personality

List your personalities to find the one you want:

```
curl -s -H "Authorization: Bearer $WHATIFF_TOKEN" "$WHATIFF_API/webhooks/personality"
```

```
{
  "results": [
    { "id": "9c8b7a6f-5e4d-4c3b-8a29-1807f6e5d4c3", "name": "Vix", "accent_color": "#7a5cff",
      "cover_image_url": "https://…", "created_at": "2026-07-01T14:30:05Z", "updated_at": "2026-10-01T14:30:05Z" }
  ],
  "total_count": 1,
  "page": 1
}
```

Then list that personality's threads:

```
curl -s -H "Authorization: Bearer $WHATIFF_TOKEN" "$WHATIFF_API/webhooks/chat?personality_id=$PERSONALITY_ID"
```

Threads come back with their `id` and `name`, so you can look them up by personality whenever you need them instead of saving thread IDs that may change. Other filters: `search`, `name`, `tag`, `is_favorite`, `archived` (archived threads are left out unless you ask), `min_date`, `max_date`, plus `page` and `limit` as above. The personality list also accepts `name` and `search`.

## Errors

Errors come back with the matching status and a JSON body:

```
{ "error": "…", "message": "Chat not found", "code": "not_found" }
```

Read `message` for the explanation and `code` for something to branch on (`error` is an older copy of `message`).

<!-- table: Error statuses and what they mean. -->
| Status | Meaning |
| --- | --- |
| `400` | Something in the request is wrong: a malformed ID, `limit=0`, an unknown `origin`, a date that isn't RFC 3339, a bad `cursor`, or a missing `message`. The message says which. Filters are never silently ignored. |
| `401` | No token, a malformed `Authorization` header, or a token that is wrong or revoked. |
| `403` | For an owner DM verification error, check the pairing, clock and whether the message already arrived. For a missing permission, `chat:read` is **Read threads** and `messages:write` is **Post messages**. Create a token that has it. |
| `404` | The thread, message, or job doesn't exist **or isn't yours**. WhatIff answers both the same way on purpose. |
| `500` | Something went wrong on our side. Try again shortly. |

Good to know:

- Reading is safe to retry. **Posting isn't:** if a post fails or times out, check the thread before sending again, or you may get the message twice.
- Please poll for replies no more than about once a second.
- WhatIff doesn't call your app when something happens, so poll for replies as shown above. However, you *can* wire WhatIff to your app the other way: attach your app as an MCP connector under **Tools → Connectors** and ask your agent to use it. See [MCP Connectors](mcp-connectors.md).

## Keeping Your Tokens Safe

- A token acts as you. Treat it like a password: keep it out of source control, chat logs, and screenshots.
- Give each app its own token, with only the permissions it needs, so you can revoke one without breaking the others.
- If a token leaks, revoke it under **Tools → Webhooks** and make a new one.
- A token that can post can run your personality and <!-- slot: token-cost -->spend money on your provider account<!-- /slot -->. Prefer a read-only token for anything that only looks.

## Not Available Yet

Sending attachments (this guide doesn't cover them), downloading attachment files, searching message text, restricting a token to specific threads, and notifications pushed to your app.

## For Developers

The full request and response definitions are in the [OpenAPI spec](https://github.com/theimaginaryfoundation/what-iff/blob/main/openapi.yaml) (see the **Webhooks** and **Webhook Tokens** sections).
