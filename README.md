# Passy Mi

Passy Mi is a local private gateway with minimal impact on your machine, combine multiple subscriptions (even login ones like Codex, Antigrativity and Claude), per usage providers and trace endpoints right from your own machine,
Into simple cards with an API key, track your usage and analyse your history. Stop swapping keys in terminals and config files.

Passy Mi will forever be free and yours!

<p align="center">
  <a href="screenshots/utility.png"><img src="screenshots/utility.png" alt="Passy Mi Utility screen" width="760"></a>
</p>

Passy Mi is in public beta. The core gateway and features have been tested, not every provider or subscription. If one gives you trouble, build from source and send a PR with the fix. It only takes a few minutes.

A menubar app that runs an OpenAI-compatible gateway on your own Mac, so your agents can use
the subscriptions and API keys you already pay for through one URL: `http://127.0.0.1:3201/v1`.

One status item, no Dock icon, no account. Everything it knows is files under
`~/Library/Application Support/passybar/`.

<p align="center">
  <a href="screenshots/usage.png"><img src="screenshots/usage.png" alt="Passy Mi Usage screen" width="240"></a>
  <a href="screenshots/models.png"><img src="screenshots/models.png" alt="Passy Mi Models screen" width="240"></a>
  <a href="screenshots/connections.png"><img src="screenshots/connections.png" alt="Passy Mi Connections screen" width="240"></a>
</p>
<p align="center">
  <a href="screenshots/cards.png"><img src="screenshots/cards.png" alt="Passy Mi Cards screen" width="240"></a>
  <a href="screenshots/settings.png"><img src="screenshots/settings.png" alt="Passy Mi Settings screen" width="240"></a>
</p>

## The flow

1. **Add a connection.** Sign in to a plan you already have (Claude Code, Codex, Antigravity),
   paste an API key (Passy, CommandCode, OpenCode Go, anything OpenAI-compatible), or point at
   your own endpoint.
2. **Put connections in a card.** A card is a name, the connections it may spend, and the key
   your app presents. One card per app keeps apps out of each other's limits and traces.
3. **Point the app at the gateway.** Base URL `http://127.0.0.1:3201/v1`, the card's key as the
   bearer token. Requests arrive, get routed to a connection, get priced and recorded.

## What the panel does

| Page | What it is |
| --- | --- |
| Utility | Every limit you have, with the spend behind it: session and week windows per connection, caps per card |
| Usage | Requests, tokens and money over 1, 3, 7 or 30 days, with the trace list |
| Models | What the connections you added can actually answer, with prices |
| Connections | The subscriptions and keys, their state, and what each one can reach |
| Cards | Create a card, pick its connections, copy its key |
| Settings | The endpoint URL, traces, export, and the app |

## Install

Download the latest DMG from [Releases](https://github.com/passy-ai/passy-mi/releases), drag
Passy Mi into Applications, and open it. The build is signed ad hoc, not notarized, so the
first launch needs Open Anyway in System Settings > Privacy & Security.

## Run it

Needs macOS with the Xcode command line tools, and Go 1.26 or newer for the gateway. There is
no Xcode project and no package manager step: `swiftc` and `go build` from a shell.

```bash
./Scripts/build.sh                  # build/Passy Mi.app, development build
open "build/Passy Mi.app"
./Scripts/install.sh                # copy to /Applications
RELEASE=1 ./Scripts/build.sh        # the build that ships: development surfaces compiled out
./Scripts/dmg.sh                    # a disk image of that build
```

A development build carries surfaces that are not ready to ship, such as Settings' Get started
section, which reopens the first-run flow. `RELEASE=1` compiles them out with `#if DEV_BUILD`,
so a released binary does not contain the strings rather than hiding them.

The gateway is built from `gateway/` during the same script, then signed and copied into the
bundle, so the app is one file tree and one process tree.

## What it serves

On `127.0.0.1:3201`, bearer token = a card's key:

| Route | What it does |
| --- | --- |
| `POST /v1/chat/completions` | OpenAI chat completions, translated per connection |
| `POST /v1/responses` | OpenAI Responses API |
| `POST /v1/messages` | Anthropic Messages API |
| `GET /v1/models` | What the cards you hold may reach |

Admin routes, bearer token = the gateway key, used by the panel and by `curl`:

| Route | What it does |
| --- | --- |
| `GET /v1/usage`, `/v1/history` | Spend, tokens and the request ledger |
| `GET /v1/traces`, `POST /v1/traces` | Trace list and export endpoints |
| `GET/POST /v1/keys`, `GET/POST /v1/providers` | Keys and connections |
| `GET /v1/catalogue`, `/v1/usage/limits`, `/v1/usage/plan` | Model catalogue and the plan windows each connection reports |

## Where it keeps things

`~/Library/Application Support/passybar/`: `settings.json` (connections, cards, keys with their
prefixes), `credentials/` (subscription logins, one file each), `passy.db` (the request ledger),
`usage.jsonl`, and the caches. Files are mode `0600` and land under your home directory rather
than in the Keychain, because an ad-hoc signed build changes identity on every rebuild and the
prompts would land on every launch. The ledger is metadata, not conversations, and it is
protected by file modes rather than encryption.

## A note on other people's software

It routes to plans and APIs that are not this project's, by translating their wire formats and
reading their own quota endpoints. That is the same traffic their own CLIs send, with your own
login. Where a vendor's terms matter to you, read them: this app does not decide that for you.

## Licence

MIT. See `LICENSE`. Third-party work, including the vendor marks, is listed in `NOTICE.md`.

## Screenshots

[Utility](screenshots/utility.png) | [Usage](screenshots/usage.png) | [Models](screenshots/models.png) | [Connections](screenshots/connections.png) | [Cards](screenshots/cards.png) | [Settings](screenshots/settings.png)
