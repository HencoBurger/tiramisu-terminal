<p align="center">
  <img src="build/appicon.png" alt="Tiramisu" width="128" />
</p>

<h1 align="center">Tiramisu</h1>

<p align="center">A pure-Go desktop manager for AI coding sessions — tabbed chat, an embedded terminal, and a Neovim-backed editor.</p>

---

Tiramisu runs and manages multiple AI coding sessions side by side. Each session lives in its own tab with real-time status indicators, and you get a sound when a task completes. It drives both the Claude CLI and native provider runtimes (Ollama / OpenRouter), and bundles a terminal and a Neovim-based editor as additional tab types.

## Features

- **Tabbed sessions** — Chat, terminal, and editor tabs side by side, restored across restarts
- **Two chat backends** — the `claude` CLI, or a native agent runtime over Ollama / OpenRouter (with tool use, sub-agent delegation, plan/brainstorm modes, and context auto-compaction)
- **Embedded terminal** — a real PTY per terminal tab, with best-effort scrollback
- **Neovim editor** — editor tabs host your own Neovim (file tree + click-to-open, buffer persistence, external-change reload) driven over msgpack-RPC
- **Activity indicators** — see which sessions are thinking, using tools, done, or errored, plus live token/timing meters
- **Notification sounds** — configurable sounds when sessions complete (per-tab / per-window overrides)
- **Session browser** — browse and resume previous Claude sessions
- **Window sessions** — group tabs into named sessions; spawn new windows as separate processes
- **Permission modes, model selection, profiles, themes** — configurable globally and per session

## Tech Stack

- **Language:** Go (single static binary, no web stack)
- **UI:** [Fyne](https://fyne.io) v2
- **Terminal / editor:** [fyne-io/terminal](https://github.com/fyne-io/terminal) hosting a PTY or Neovim
- **Editor control:** [neovim/go-client](https://github.com/neovim/go-client) over msgpack-RPC
- **Chat integration:** the `claude` CLI (`--output-format stream-json`) or provider HTTP APIs

## Prerequisites

- [Go](https://go.dev/) 1.23+ (cgo enabled — Fyne needs a C toolchain)
- [Neovim](https://neovim.io/) 0.9+ on `PATH` (only for editor tabs)
- [Claude CLI](https://docs.anthropic.com/en/docs/claude-cli) installed and authenticated (only for the Claude backend)
- Linux build dependencies for Fyne/OpenGL:
  ```bash
  sudo apt install gcc libgl1-mesa-dev xorg-dev libxxf86vm-dev neovim
  ```

## Getting Started

```bash
# Build
go build -o tiramisu .

# Run
./tiramisu

# Test (parser + nvim/Ollama integration tests skip when those aren't available)
go test ./...
```

On first launch, pick or create a **window session**, then add chat / terminal / editor tabs.

## Keyboard Shortcuts

| Shortcut | Action |
|---|---|
| `Ctrl+T` | New chat tab |
| `Ctrl+Shift+W` | Close tab (Ctrl+W is left to the terminal/nvim pane when focused) |
| `Ctrl+Tab` / `Ctrl+Shift+Tab` | Next / previous tab |
| `Ctrl+1-9` | Jump to tab |
| `Ctrl+Shift+S` | Switch session |

In a chat tab, type `/` for slash commands (`/plan`, `/diff`, `/model`, `/sessions`, …).

## Configuration

State lives under `~/.tiramisu/`: `config.json` (global settings), `sessions/<id>.json` (window sessions + tab layout), `sessions/agent/<tab>.json` (native chat history), and `scrollback/<tab>.ansi` (terminal scrollback). These formats are unchanged from earlier versions.

## License

MIT
