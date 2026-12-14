# Third-party notices

Passy Mi is MIT licensed (see `LICENSE`). It carries other people's work, and this is where
that is written down.

## The local gateway

`gateway/` is Manifest's own gateway, `github.com/mnfst/llm-gateway`, the same code and the
same MIT terms as the rest of this repository: Copyright (c) 2026 MNFST, Inc.

## Go dependencies

| Module | Licence |
| --- | --- |
| `github.com/router-for-me/CLIProxyAPI/v8` | MIT |
| `fyne.io/systray` | Apache-2.0 |
| `github.com/Microsoft/go-winio` | MIT |
| `github.com/zalando/go-keyring` | MIT |
| `golang.org/x/crypto`, `golang.org/x/sync`, `golang.org/x/sys` | BSD-3-Clause |
| `modernc.org/sqlite` | BSD-3-Clause |

Each module's own licence text is in the module cache after `go mod download`, and the full
dependency graph is `gateway/go.sum`.

## Model vendor marks

`Resources/Logos/` holds vendor logos, and the app draws them beside model names to say whose
model it is. Each mark is the trademark of its owner (Anthropic, OpenAI, Google, Alibaba,
Meta, Mistral, DeepSeek, Z.ai, Moonshot, MiniMax, xAI, Cohere, Nous Research and others) and
is used only to identify that owner's model. It is not a claim of affiliation or endorsement.
If you own one of these marks and want it used differently, open an issue and it changes.

The menu bar icon and `brand assets/` are this project's own drawing: three rising bars.
