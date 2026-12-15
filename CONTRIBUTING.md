# Contributing

Passy Mi is a Swift menubar app and a Go gateway in one repository. Both build from this checkout with the command line tools.

## What you need

- macOS 14 or newer, with Xcode command line tools (`xcode-select --install`)
- Go 1.26 or newer (`brew install go`)

## Build and run

```bash
./Scripts/build.sh             # build/Passy Mi.app, a development build
open "build/Passy Mi.app"
./Scripts/install.sh           # copy to Applications and relaunch
```

The first build compiles the gateway from `gateway/` and takes a minute. Later builds are faster.

A development build is what you want while working. It compiles with `-D DEV_BUILD`, which turns on surfaces that do not ship: Settings' Get started section, the snapshot harness, and the self tests. `RELEASE=1 ./Scripts/build.sh` is the build that ships; the flag is compiled in, so a release binary does not contain those strings.

State lives under `~/Library/Application Support/passybar/`. Set `PASSYBAR_CONFIG_DIR` to use another directory; the check scripts and a migration rehearse against that without touching your install.

## Check your work

```bash
Scripts/check-routes.sh         # every route an agent and the panel use, on the live gateway
Scripts/check-connections.sh    # the connection paths, sign in to a completion
```

Both expect the app and its gateway to be running. They create only what they remove again.

Photograph a page:

```bash
"build/Passy Mi.app/Contents/MacOS/Passy Mi" --snapshot /tmp/usage.png --tab tracing --theme light --util-live
```

`--tab` is one of `active` (Utility), `tracing` (Usage), `models`, `providers`, `cards`, `gateway` (Settings). `--theme` is `dark`, `glass` or `light`. `--util-live` reads the running gateway instead of the cached ledger, which is needed for plan windows and real usage. Other flags show states a pointer cannot photograph: `--util-open <id>`, `--util-tip <row>:<window>`, `--usage-range "All time"`, `--usage-open <id>`.

`--awake-selftest` and `--shortcut-selftest` check the two system switches end to end.

## Code

- `Sources/PassyBar/` the app: `Views/` has one file per page, `Services/` talks to the gateway and the system, `Design/` holds the theme.
- `gateway/` the Go gateway, including the provider readers.
- `Resources/` logos, `Scripts/` build and checks, `Tools/` small helpers.

Keep changes small and say why in the commit message. One behaviour per commit. No secrets, credentials, settings files or `~/Library` contents in a commit: the repository carries code, the README, this guide, and the licence and notices.

## Pull requests

Open one against `main`. Say what was wrong and what changed. If a provider or subscription misbehaves, the best PR carries the fix and the check that proves it. Releases are published by a maintainer, so no version bump is needed.
