# MacArthurGo V2

This development branch targets the Milky API provided by [Yogurt](https://github.com/LagrangeDev/acidify). It runs the Go bot only. Account login and signing stay on the server.

## Run from source

Use the Go toolchain specified in `go.mod`. The packaged bot builds with CGO disabled.

1. Copy `config.json.default` to `config.v2.json`. Keep the old configuration for rollback. A separate working directory also isolates the database and plugin state.
2. Set `address` to the Milky HTTP(S) base URL, for example `http://127.0.0.1:3000` or `https://bot.example.org/milky`. A path prefix is supported. The client appends `/event` for WebSocket events and `/api/<method>` for HTTP calls. Old OneBot WebSocket addresses are rejected.
3. Set `authToken` to the raw access token if authentication is enabled. The client uses a Bearer header on both transports. Set `admin` to your QQ number, review plugin permissions and enable the plugins you need.
4. Start with `go run . config.v2.json`. Without a path the default is `config.json`. Check `/info` and `/help` before enabling additional plugins.

## Optional SignServer commands

Set the top-level `signserver` field to the NTSignServerGo base URL, for example `"signserver": "http://127.0.0.1:8081"`. For a server started with `-api-token`, use a separate configuration object with its raw token.

```json
{
  "signserver": {
    "address": "https://sign.example.org",
    "authToken": "replace-with-signserver-token"
  }
}
```

Omit the field or leave the address empty to disable both commands. When enabled, the bot quotes the original message in groups and private chats. Use a private network or HTTPS with authentication. The Milky token is independent.

- `/signer` shows the lifetime success count, P05/P50/P95 timings for up to 4096 recent successful business signatures, and server uptime.
- `/sign` shows the random input, signature and signing time of a server-side self-test. It uses the last successful business version (54395 at startup) without changing account state or statistics. It accepts no user input.

Both commands display each signing time in ns, µs, ms or s according to its magnitude. Uptime stays in days, hours, minutes and seconds.

## Migration notes

- V2 handles group and friend messages. Temporary chats and self messages are ignored. Music has been removed.
- Corpus rules keep `reply` as literal text. Convert embedded CQ codes to the new `segments` array. For example, a rule can use `"segments": [{"type":"text","text":"Hello"},{"type":"image","uri":"https://example.org/hello.png"}]`. Both `friend` and the old `private` scene name select friend messages.
- Use `/bili_login` from the administrator's private chat. Login QR links are never posted to a group.
- With Bilibili AI summaries enabled, the bot checks the session at startup and every 24 hours. It refreshes only when Bilibili requests it. Transient failures are retried after 15 minutes. An expired login prompts the administrator privately to run `/bili_login`. Keep `bili_info.dat` private and writable in the bot's working directory. The bot verifies and saves new credentials before confirming the rotation, and resumes pending confirmations after a restart.
- Bilibili summary code `-504` triggers one retry after one second. If the retry fails, the bot still posts the video details without a summary. A timeout alone never triggers a cookie refresh.
- AI follow-ups to merged forwards use local SQLite records in `cache.db`. A confirmed send stores text, names, sender IDs and the source message sequence and positions of incoming images. The bot fetches those images again from the same chat for the next forward and for Gemini or Grok. If an image cannot be recovered, the bot asks for it again. Image bytes, temporary URLs and generated images are excluded from the record. Older text-only records cannot recover images. Lookups require the same bot, chat type, peer and message sequence, plus a bot-authored forward. Pre-migration forwards have no local history. The default `plugins.chatAI.historyHours` is 24. Set it to 0 to disable recording and lookup. Expired entries are excluded immediately and cleaned periodically while history is enabled.
- Group summaries page through Milky history on demand using `next_message_seq`, up to 30 messages per request. Available history depends on the server. Up to three summaries run at once across all groups. Each job has a 10-minute timeout and a 512 KiB transcript budget. Configure `plugins.groupSummary.modelArg` with a configured text-model command such as `/gh`, `/gn` or `/gr` (optionally with an effort level like `/gh low`). Missing `plugins.groupSummary.dataDir` defaults to `data/group_summary` and is written back to the config file at startup.
- JM uploads use `file://`. Both processes must be able to read the same files. Set `plugins.jm.dataDir` to the bot's directory and `plugins.jm.serverDataDir` to the absolute path of that directory as seen by Yogurt. Leave the latter empty when both paths are identical. Use a dedicated shared directory.

## Architecture and tests

`internal/bot` defines messages, typed segments, references, receipts and the API used by plugins. `internal/adapter/milky` handles WebSocket events and HTTP calls. Plugins receive a parsed message and a session. They call `Send`, `Reply`, `Forward` or `Lookup` directly. A lost receipt never triggers automatic resend.

The WebSocket reconnects with bounded exponential backoff. Each connection refreshes account and contact data. A failed refresh is retried after one minute. Command-only plugins skip unrelated messages. Each enabled plugin has its own bounded queue with 128 places in total. If a queue fills, the dispatcher skips that delivery for the saturated plugin, logs the running count and continues dispatching to other plugins. Shutdown cancels network requests and waits for workers before closing the database.

Concurrency is built in and requires no configuration. Most plugins process up to six messages concurrently. Picture search uses three workers because each request already queries several services. Ban commands run in sequence. Repeat and group summary commands use six FIFO queues selected by chat ID, preserving order within a chat. Chats sharing one queue can wait for each other. ChatAI checks permissions and quotas in order before starting parallel requests. Group statistics count messages in order and render charts from snapshots. Concurrent lookups for the same video, uncached image or group membership can share a request.

The test runner includes integration tests in `test/` and overlays package tests from `test/testdata/unit/`. The Milky tests use local mock servers. The lifecycle test starts the bot in a temporary directory, exercises the startup requests, banned-user filtering, private help and group image lookup, then interrupts the process and checks for a clean exit.

```sh
go build ./...
go vet ./...
go run ./test/runner -count=1
go run ./test/runner -race -count=1
```

## Plugins
- Essential Plugins
  - Help
  - Info
  - Database (sqlite3)
- Chat AI
  - ChatGPT
  - Alibaba QianWen
  - Google Gemini
  - Grok
  - Github Models
- BiliBili
  - Url parser (video, live)
  - AI Summarize
- Hourly group message charts for today and yesterday. Changed counts are saved every 30 seconds in `statics.db` under `plugins.statics.dataDir`. Legacy daily JSON counts are imported without word frequencies.
- Group chat summary
- Picture Search
  - SauceNao
  - Ascii2d
  - SoutuBot
  - Google Lens (SerpApi)
- Poke
- Roll
- Repeat
- Corpus reply
- Daily waifu
- JM comic downloader

### ChatAI group access

The configured bot administrator can use `/chatai <provider> on|off` in a group. Supported names are `gemini`, `grok`, `chatgpt`, `qwen` and `github`. A provider switch applies to all its commands, including custom aliases. For example, `/chatai gemini on` grants access to Gemini in that group and `/chatai grok off` removes group access to Grok.

Group membership in `plugins.chatAI.groupWhitelist` supplies the default. Per-group exceptions are saved under `plugins.chatAI.groupProviders`, keyed by group ID. Use `/chatai on` or `/chatai off` to reset that group's exceptions and enable or disable all providers together. A globally disabled provider stays unavailable.

The administrator and users granted access with `/chatai add` keep their individual access across groups and in private chats. Use `/chatai del` to remove an individual grant. Only the administrator can change these settings. `/aihelp` and `/ai帮助` show the providers available to the caller.

After permission and rate checks, ChatAI adds 👀 to the incoming group question using Milky 1.2. A failed reaction does not cancel the answer. Private messages, help and access commands skip reactions.

ChatAI checks permissions and quotas in arrival order. Up to six questions can run concurrently across all providers, groups and private chats, including multiple questions from the same group. Answers are sent as they finish. When all six slots are busy, the bot asks the caller to retry without consuming RPM or adding a reaction.

AI replies start with a line such as `(已深度思考 12.3 秒)`. This measures elapsed API call time, including network latency and response delivery. It excludes queueing, quoted message lookups, input image downloads and sending the answer. Group summaries add up the time spent on each model call. Follow-up forwards keep the original timing and model headings, while model requests omit both from assistant turns.

### ChatAI rate limits

Set `plugins.chatAI.userRPM` and `plugins.chatAI.groupRPM` to positive integers and restart the bot. Missing or zero values default independently to 1 request per minute per user and 3 per group. All models share these limits. Each user's quota spans private chats and groups. A group request needs both quotas to be available. Each quota starts full and recovers one request every `60 / RPM` seconds.

Gemini and Grok accept up to 8 images and 20 MiB total per request, including quoted history. Each image is limited to 24 megapixels. Oversized requests are rejected in full.

### Gemini

- Helium (`/gh` by default) accepts `minimal`, `low`, `medium`, `high` and `xhigh`.
- Neon (`/gn` by default) accepts `low`, `medium`, `high` and `xhigh`.
- Configure per-model defaults under `plugins.chatAI.gemini.reasoningEffort`:

```json
{
  "reasoningEffort": {
    "flash": "medium",
    "pro": "medium"
  }
}
```

- Missing `flash` or `pro` defaults are filled with `medium` and written back to the config file at startup. Put the level immediately
  after the command as a separate word to override it for a single turn, e.g. `/gh minimal question` or `/gn xhigh question`.
  A level unsupported by that model remains part of the question.
- Gemini and Grok omit the command and recognized effort from the question
  in group forwards and saved history. Each forward keeps the original sender,
  followed by one `[model] [effort] answer:` node,
  for example `[gemini-4-neon] [medium] answer:`.
  Quoted messages also appear with their original sender before the prompt.
  The same options work when replying to an earlier message.
- If Milky explicitly rejects a group forward, the bot replies to the original
  request with the same complete answer in one normal message, preserving the
  `[model] [effort] answer:` heading. Duplicate failure receipts do not resend it.
- The bot does not request or display thought summaries.
  See [Google's thinking documentation](https://ai.google.dev/gemini-api/docs/generate-content/thinking).

### Grok

Enable ChatAI and add the following object under `plugins.chatAI.grok`. Supply a Grok API key and restart the bot. The command is registered only when enabled with a nonempty key.

```json
{
  "enable": true,
  "args": ["/gr"],
  "apiKey": "",
  "reasoningEffort": "medium"
}
```

The bot uses `grok-4.7-latest` through the [Grok Responses API](https://docs.grok.com/developers/model-capabilities/text/reasoning). `/gr question` defaults to `medium` unless configured otherwise. Add `low`, `medium`, `high` or `xhigh` as a separate word to override it for a single turn, for example `/gr xhigh question`. ChatAI access lists, rate limits, quoted images and merged-forward history apply. The bot sends `store: false` and uses its local conversation history.

Grok can choose [Web Search](https://docs.grok.com/developers/tools/web-search), [X Search](https://docs.grok.com/developers/tools/x-search), [Code Execution](https://docs.grok.com/developers/tools/code-execution) and [Image Generation](https://docs.grok.com/developers/tools/image-generation) as needed. These tools run on Grok's servers and may incur [additional charges](https://docs.grok.com/developers/pricing). Generated images are sent as chat images and excluded from local history.

### CloudflareBypassForScraping

Run [CloudflareBypassForScraping](https://github.com/sarperavci/CloudflareBypassForScraping) alongside MacArthurGo:

```powershell
docker run -d --name=cf-bypass -p 127.0.0.1:8000:8000 --restart unless-stopped ghcr.io/sarperavci/cloudflarebypassforscraping:latest
```

The default configuration connects to the service at `http://127.0.0.1:8000`. MacArthurGo uses it for:

- **ascii2d:** loading color and feature search result pages and downloading protected thumbnails.
- **SoutuBot:** loading the homepage state and forwarding image-search requests through mirror mode.

## TODO
- [ ] Add more plugins

## Thanks to the following projects or services
- [cq-picsearcher-bot](https://github.com/Tsuk1ko/cq-picsearcher-bot)
- [saucenao](https://saucenao.com/)
- [ascii2d](https://ascii2d.net)
- [SoutuBot-go](https://github.com/Miuzarte/SoutuBot-go)
- [go-cqhttp](https://github.com/Mrs4s/go-cqhttp)
- [Lagrange.Core](https://github.com/KonataDev/Lagrange.Core)
- [onebot-11](https://github.com/botuniverse/onebot-11)
- [OpenShamrock](https://github.com/whitechi73/OpenShamrock)
- [bilibili-API-collect](https://github.com/SocialSisterYi/bilibili-API-collect)
- [NapCatQQ](https://github.com/NapNeko/NapCatQQ)

## Special thanks
![JetBrains](https://resources.jetbrains.com/storage/products/company/brand/logos/jb_beam.svg)

**Special thanks to [JetBrains](https://jb.gg/OpenSourceSupport) for providing the open source license for this project.**

## License
[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2FMagic-Xin%2FMacArthurGo.svg?type=large)](https://app.fossa.com/projects/git%2Bgithub.com%2FMagic-Xin%2FMacArthurGo?ref=badge_large)
