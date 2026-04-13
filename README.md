# codex-web

`codex-web` is a small Go web app that wraps `Codex CLI` in a browser UI.

The page looks like a regular browser window: almost all space is occupied by the terminal, while the top bar contains tabbed Codex sessions, a `+` button, a directory picker, and a `run as root` checkbox.

Each tab keeps its own long-lived PTY-backed `codex` process. Switching tabs reconnects to the running session and restores scrollback from the in-memory snapshot.

## Features

- Tabbed `codex` terminal sessions in one browser window
- Create a new tab from any server directory
- Optional `run as root` launch mode
- Persistent PTY session per tab
- Directory browser with parent navigation
- Built on top of `github.com/jasminedavis999/termstream`
- Bundled frontend assets, no CDN required

## Requirements

- Linux host with `codex` installed and available in `PATH`
- Go `1.24+`
- Browser with WebSocket support

## Quick Start

```bash
git clone git@github.com:jasminedavis999/codex-web.git
cd codex-web
go run .
```

Open `http://127.0.0.1:8080`.

## Environment

- `LISTEN_ADDR` sets the HTTP listen address. Default: `:8080`
- `CODEX_BROWSE_ROOT` limits the directory picker root. Default: `/`
- `CODEX_DEFAULT_DIR` sets the initial directory shown in the picker. Default: current working directory
- `CODEX_RUN_USER` sets the non-root Linux user used for unchecked launches when the web server itself runs as `root`
- `CODEX_SCROLLBACK_BYTES` caps the in-memory terminal snapshot per tab. Default: `2097152`

## Root Behavior

If the server runs as a non-root user:

- unchecked launches run as the current user
- checked launches use `sudo -H -u root -- codex ...`

If the server runs as `root`:

- checked launches run directly as `root`
- unchecked launches also run as `root` unless `CODEX_RUN_USER` is set

## Run Examples

Default:

```bash
go run .
```

Restrict the picker to `/root`:

```bash
CODEX_BROWSE_ROOT=/root go run .
```

Start on a specific folder and prefer running unchecked tabs as `ubuntu`:

```bash
CODEX_DEFAULT_DIR=/root/projects CODEX_RUN_USER=ubuntu go run .
```

## Security Notes

- This app exposes interactive `codex` shells through the browser.
- Do not expose it to untrusted networks without an external authentication layer or reverse-proxy protection.
- The `run as root` mode is powerful by design. Treat access to this app as privileged access.

## Development

```bash
go test ./...
```

## Project Files

- `main.go` bootstraps the server
- `app.go` implements the HTTP API and directory browsing
- `session_manager.go` manages long-lived `codex` tabs and WebSocket streaming
- `web/` contains the browser UI and bundled terminal assets

## Third-Party Assets

See `THIRD_PARTY_NOTICES.md`.
