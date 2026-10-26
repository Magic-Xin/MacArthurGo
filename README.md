## MacArthurGo
[![Go Report Card](https://goreportcard.com/badge/github.com/Magic-Xin/MacArthurGo)](https://goreportcard.com/report/github.com/Magic-Xin/MacArthurGo)
[![GitHub release (latest by date)](https://img.shields.io/github/v/release/Magic-Xin/MacArthurGo)](https://github.com/Magic-Xin/MacArthurGo/releases/latest)
[![Build Release](https://github.com/Magic-Xin/MacArthurGo/actions/workflows/release.yml/badge.svg)](https://github.com/Magic-Xin/MacArthurGo/actions/workflows/release.yml)
[![Build Dev](https://github.com/Magic-Xin/MacArthurGo/actions/workflows/dev.yml/badge.svg?branch=dev)](https://github.com/Magic-Xin/MacArthurGo/actions/workflows/dev.yml)
[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2FMagic-Xin%2FMacArthurGo.svg?type=shield)](https://app.fossa.com/projects/git%2Bgithub.com%2FMagic-Xin%2FMacArthurGo?ref=badge_shield)

**MacArthurGo** is a chatbot developed for the **OneBot V11** protocol using Golang. It provides plugin loading to support various functions.

If you have any comments or suggestions, you are welcome to discuss and provide feedback in the [issues](https://github.com/Magic-Xin/MacArthurGo/issues) section

**Highly recommend using [NapCatQQ](https://github.com/NapNeko/NapCatQQ) as the OneBot server**

## How to use

- Stable version: Download the archive for your system and architecture from the [release](https://github.com/Magic-Xin/MacArthurGo/releases). Extract it, fill in `config.json.default`, rename it to `config.json`, and run the program from the extracted directory so it can find `jieba_dict`.
- Dev version: Download compressed package from the newest [github actions](https://github.com/Magic-Xin/MacArthurGo/actions/workflows/dev.yml)

**Attention: Cannot guarantee the availability of the Dev version**

## Architecture

Startup is explicit and ordered: configuration is loaded and validated first,
then shared infrastructure is opened, plugins are registered, background
workers are started, and finally the OneBot WebSocket client begins running.
Plugins no longer depend on package `init()` side effects.

The WebSocket client keeps a bounded event queue, a bounded worker pool, and a
persistent outbound queue. A disconnected OneBot server is reconnected with
bounded exponential backoff. Plugin callbacks are serialized per plugin while
different plugins can still run concurrently, which keeps stateful plugins safe
without allowing unbounded goroutine growth. Shutdown cancellation is shared by
the WebSocket client, plugin schedulers, cache cleanup, database cleanup, and
statistics flushing.

## Development

CGO is required. Enable it before building or testing:

```powershell
$env:CGO_ENABLED = "1"
go test ./...
go build ./...
```

Integration tests live in the top-level `test/` directory. Package-level tests live alongside the code they exercise.

## Plugins
- Essential Plugins
  - Help
  - Info
  - Database (sqlite3)
  - Update (dev version only)
- Chat AI
  - ChatGPT
  - Alibaba QianWen
  - Google Gemini
  - Github Models
- Music url parser
  - Netease Cloud Music
  - QQ Music
- BiliBili
  - Url parser (video, live)
  - AI Summarize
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

### Gemini

- `/gp question` uses `gemini-4-argon`; `/gf question` uses `gemini-3.8-flash`.
- Add `low`, `mid`/`medium`, or `high` as a separate word immediately after the
  command to choose a thinking level, for example `/gp high question` or `/gf mid question`.
- Group forward replies preserve the sender and command-stripped prompt,
  followed by one `[model] [effort] answer:` node,
  for example `[gemini-4-argon] [medium] answer:`.
  Quoted messages also appear with their original sender before the prompt.
  The same options work when replying to an earlier message.
- If OneBot reports a failed group forward, the bot replies to the original
  request with the same complete answer in one normal message, preserving the
  `[model] [effort] answer:` heading. Duplicate failure receipts do not resend it.
- Without a level, reasoning defaults to `medium`, matching the official default
  for both models. `mid` is displayed as `medium`.
  Thinking remains enabled; thought summaries are not requested or included in replies.
  See [Google's thinking documentation](https://ai.google.dev/gemini-api/docs/generate-content/thinking).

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
