<p align="center">
  <img src="build/appicon.png" alt="Tiramisu" width="128" />
</p>

<h1 align="center">Tiramisu</h1>

<p align="center">A pure-Go desktop manager for AI coding sessions — tabbed terminals that know Claude, and a Neovim-backed editor.</p>

---

Tiramisu runs and manages multiple AI coding sessions side by side. Each session lives in its own tab with real-time status indicators, and you get a sound when a task completes. It drives both the Claude CLI and native provider runtimes (Ollama / OpenRouter), and bundles a terminal and a Neovim-based editor as additional tab types.

## Features

- **Tabbed sessions** — Terminal and editor tabs side by side, restored across restarts
- **Chat tabs (deprecated)** — new ones can no longer be opened, use `claude` in a terminal; saved ones that have been used still work. They have two backends: the `claude` CLI, or a native agent runtime over Ollama / OpenRouter (with tool use, sub-agent delegation, plan/brainstorm modes, and context auto-compaction)
- **Embedded terminal** — a real PTY per terminal tab, with best-effort scrollback
- **Neovim editor** — editor tabs host your own Neovim (file tree + click-to-open, buffer persistence, external-change reload) driven over msgpack-RPC
- **Activity indicators** — see which sessions are thinking, using tools, done, or errored, plus live token/timing meters. Terminal tabs running the `claude` CLI get the same dot: amber while it works, blue while it waits for your input, green once it has finished, and the tab carries a Claude mark while the CLI runs; the session's row in the drawer and a badge on the drawer button carry it across sessions
- **Notification sounds** — configurable sounds when sessions complete (per-tab / per-window overrides)
- **Session browser** — browse and resume previous Claude sessions
- **Stop a tab without closing it** — right-click a tab → Stop ends its processes and frees their memory but keeps the tab; Start brings it back (a terminal with its scrollback or resumed Claude session). Stopped tabs stay stopped across restarts
- **Quiet tabs are dimmed** — a terminal sitting at its prompt, or a stopped tab, is drawn greyed so the tabs in use stand out
- **Session drawer** — every named session in a drawer that slides over the side of the window, with a status dot and an optional colour code; a session starts when first clicked and keeps running in the background until stopped; running sessions show the memory their tabs hold (Linux with systemd)
- **Stages** — Claude can open a web page in Chrome, a desktop app on a private virtual screen, or an Android app on an emulator, see it, click and type in it, while you watch live in a tab next to its terminal (Linux; see [Stages](#stages-let-claude-test-your-app))
- **Remote access** — from a laptop, use the terminals and websites of your main computer over Tailscale, and start new sessions on it (see [Remote access](#remote-access-use-your-main-computer-from-a-laptop))
- **Permission modes, model selection, profiles, themes** — configurable globally and per session

## Tech Stack

- **Language:** Go (single static binary, no web stack)
- **UI:** [Fyne](https://fyne.io) v2
- **Terminal / editor:** [fyne-io/terminal](https://github.com/fyne-io/terminal) hosting a PTY or Neovim
- **Editor control:** [neovim/go-client](https://github.com/neovim/go-client) over msgpack-RPC
- **Chat integration:** the `claude` CLI (`--output-format stream-json`) or provider HTTP APIs

## Installing

On Ubuntu, Linux Mint and other Debian-based systems, from the repo root:

```bash
./install.sh
```

It installs the missing packages (asking for your password), downloads Go if yours
is missing or too old, builds Tiramisu, and adds it to `~/.local/bin` and the
applications menu. Run it again after `git pull` to update. `./install.sh --help`
lists the options, including `--uninstall`.

To do it by hand, follow the next sections.

## Prerequisites

- [Go](https://go.dev/) 1.24.2+ (cgo enabled — Fyne needs a C toolchain)
- [Neovim](https://neovim.io/) 0.9+ on `PATH` (only for editor tabs)
- [Claude CLI](https://docs.anthropic.com/en/docs/claude-cli) installed and authenticated (only for the Claude backend)
- Linux build dependencies for Fyne/OpenGL:
  ```bash
  sudo apt install gcc libgl1-mesa-dev xorg-dev libxxf86vm-dev neovim
  ```

## Building & Running

Tiramisu is a standard Go module — no separate frontend build, no `wails`/`npm`
step. Make sure the [prerequisites](#prerequisites) above are installed (on
Linux the C toolchain and OpenGL/X11 headers are required because Fyne uses
cgo), then:

```bash
# Clone
git clone <repo-url> tiramisu && cd tiramisu

# Quick run (compiles and launches in one step — good for trying it out)
go run .

# Build a binary, then run it
go build -o tiramisu .
./tiramisu

# Install to your Go bin dir ($(go env GOPATH)/bin, usually ~/go/bin on PATH)
go install .
tiramisu
```

The build produces a single self-contained executable — copy it anywhere and run
it directly. A release build with debug symbols stripped:

```bash
go build -ldflags="-s -w" -o tiramisu .
```

On first launch, create a **session** from the session drawer (or click an
existing one to start it), then add terminal / editor tabs with the `+`
button in the tab bar (or `Ctrl+T`). Picking a session closes the drawer; the
menu button at the left of the tab bar (or `Ctrl+Shift+B`) opens it again, and `Esc` or a
click beside it closes it. Right-click a session to stop, colour, rename or
delete it.

### Running the tests

```bash
# All tests. The nvim RPC and Ollama chat integration tests skip automatically
# when nvim isn't on PATH or Ollama isn't reachable on :11434.
go test ./...

# Just the fast unit tests (event parsers, config round-trip), with the race detector
go test -race -short ./internal/...
```

### Development shortcut

To skip the session picker while hacking on a single tab type, set
`TIRAMISU_DEV_TAB` (`chat`, `terminal`, or `ide`) — it opens a scratch session
with one tab of that type. `TIRAMISU_DEV_WORKDIR` sets its working directory and
`TIRAMISU_DEBUG=1` enables verbose PTY/nvim bring-up logging:

```bash
TIRAMISU_DEV_TAB=ide TIRAMISU_DEV_WORKDIR="$PWD" TIRAMISU_DEBUG=1 go run .
```

## Stages: let Claude test your app

A stage is a virtual screen of its own with one app on it. The Claude CLI in a
terminal tab gets tools to open an app there, take screenshots, use the mouse
and keyboard, and read the app's output — without touching your desktop, mouse
or keyboard. A **Stage** tab next to the terminal shows it live.

Setup, once:

```bash
sudo apt install xvfb
claude mcp add --scope user tiramisu -- /full/path/to/tiramisu mcp
```

If you use several Claude accounts, run the second command once for each, with
its `CLAUDE_CONFIG_DIR`. Then open a **new** terminal tab, start `claude`, and
ask it to test your app, for example: *"open the app with `./myapp` on the stage
and check that the save dialog works"*. Outside Tiramisu the server offers no
tools, so registering it for every project is harmless.

Good to know:

- Closing the Stage tab, its **Stop** button, or closing the terminal ends the app.
- **It is not a sandbox.** The app runs as you, with your files and network. Ask
  for a temporary home folder (`HOME=$(mktemp -d) ./myapp`) to keep it away from
  your real data.
- Apps must run on X11 (most do; Wayland-only ones don't) and draw with software
  OpenGL. They get a D-Bus session of their own, so they can't reach your
  desktop's keyring or an already running copy of themselves.

### Several stages at once

Claude can open more than one stage in a terminal, each with a name and a tab of
its own, for example: *"open the rider app and the driver app side by side, book a
ride in one and accept it in the other"*, or *"sign in as two users and check that
the chat arrives"*.

- Up to four per terminal. Each has its own **Take over**, **Replay** and **Stop**;
  the session's secrets work on all of them.
- An Android emulator needs 4–6 GB of memory. If there isn't enough for another,
  Claude is told so instead of slowing your computer down.
- Terminals, and the panes of a split one, have stages of their own.

### Replay

**Replay**, in the Stage tab, shows what Claude did there: the screen at every
click, key press and look, with a mark where it was. Step through it, drag the
slider, or play it. **Back to live** returns to the app.

- It still works after the app has ended, until you close the Stage tab.
- What you do yourself after **Take over** isn't recorded.
- It is kept in memory only, not on disk: the last 500 moments or 64 MB of
  pictures for each terminal. Secrets Claude types are shown by name.
- It is for looking back; it doesn't repeat the steps.

### Did you check it?

Tiramisu can remind Claude to test its work. If Claude changed the app and is about
to finish without having looked at it on a stage since, it is sent back once, to
test it or to tell you why it didn't.

Turn it on per project: right-click a terminal tab in that project and choose
*Remind Claude to Test …*. It applies at once, to all of the project's git
worktrees.

Each Claude account needs these hooks first, once, in its `settings.json`
(`~/.claude/settings.json`, or in the account's own folder). Add them to the
`hooks` you have, if any:

```json
{
  "hooks": {
    "PostToolUse": [{
      "matcher": "Edit|Write|NotebookEdit|Bash",
      "hooks": [{"type": "command", "command": "/full/path/to/tiramisu", "args": ["hook"], "timeout": 10}]
    }],
    "PostToolUseFailure": [{
      "matcher": "Edit|Write|NotebookEdit|Bash",
      "hooks": [{"type": "command", "command": "/full/path/to/tiramisu", "args": ["hook"], "timeout": 10}]
    }],
    "Stop": [{
      "hooks": [{"type": "command", "command": "/full/path/to/tiramisu", "args": ["hook"], "timeout": 10}]
    }]
  }
}
```

- Documentation, tests and files git ignores don't count, nor does what a merge
  brings in or what you save yourself while Claude isn't at work.
- Outside git, only files changed with Claude's own edit tools are noticed, not
  those changed by a command.
- Two Claudes at work in the same folder at the same time can be reminded of each
  other's changes. In separate git worktrees they aren't.
- It proves that Claude looked, not that it tested well. **Replay** shows that.
- Outside Tiramisu the hooks do nothing.

### Take over and hand back

**Take over**, in the Stage tab, lets you use the app with your own mouse and
keyboard, for example to sign in. What Claude was doing there stops. **Hand back
to Claude** when you are done.

- Claude can ask you to take over. You get a notification, the tab's dot changes,
  and the tab says what Claude needs. *No thanks* tells it to go on without you.
- While you have control, Claude can't see the stage. It does see what is on it
  when you hand it back, and afterwards the app's output from in between.
- Pasting uses your own clipboard; what you pasted is cleared from the stage when
  you hand it back.
- **Screenshot**, next to the picture, saves one in `Pictures/Tiramisu` and copies
  it, so you can paste it into a chat with Claude. You don't need to take over
  for that. (Copying needs `xclip`, or `wl-copy` on Wayland.)
- Click the picture to give it the keyboard. It then gets every shortcut, so use
  the mouse to go to another tab. On a phone, Esc is Back and Home is Home.

### Logins and keys

Right-click a session in the sidebar and choose *Secrets…* to store logins and
keys with it. They are kept in the system keyring (GNOME Keyring, KWallet, …),
not in Tiramisu's own files, and are deleted with the session.

Claude gets their names and usernames (`stage_secrets`). To sign in, it names the
secret and Tiramisu types the value. On web pages that only works

- on the website you gave, or on this computer if you gave none,
- over https, unless you put `http://` in front of the website,
- for the password of a login, in a password field.

In desktop and Android apps there is no such check: a password typed into a
field that shows its text can be seen in Claude's next screenshot.

A secret can also be passed as an environment variable:

- *To the app on the stage*: for an API key your dev server needs. If the app
  prints it, Tiramisu replaces it in what Claude reads.
- *To the app and the terminals*: also for the Claude CLI and what it runs, so
  **Claude can read it**. It applies to terminals opened afterwards.

A login is passed as two variables: `NAME` holds the password and
`NAME_USERNAME` the username.

This keeps values out of Claude's conversation in normal use. It isn't a wall:
Claude can change the app under test, and that app does get the value. Use test
accounts and test keys, not your own.

### Web apps

The same tools open a web page in Chrome (Chromium, Edge and Brave work too). For
example: *"start `npm run dev` on the stage, open http://localhost:3000 and check
the sign-up form, also at phone width"*.

- The browser is separate from yours: it starts with an **empty profile**, so
  nobody is signed in, and the profile is deleted when the stage closes. Downloads
  go there as well.
- Claude also gets the page's console messages, script errors and failed requests,
  and a list of the buttons, links and fields with their positions.
- If Claude started the server, it ends with the stage. A server that was already
  running is left alone.
- Claude can **resize** the page while it stays open, to see the layout adapt. You
  can too: **Take over**, then **Size** for a phone, tablet, laptop, or whatever
  fits the tab. This works for desktop apps as well.
- A phone width shows the phone layout, but it is still desktop Chrome with a
  mouse. Contents of frames from another site are seen in screenshots only.

### Android apps

The same tools drive an Android emulator, with no window on your desktop. You
need the Android SDK and at least one emulator (AVD); nothing else to set up. For
example: *"open the app on the stage with the Android emulator `my_avd`: install
app-debug.apk, start it, and check the sign-up form"*.

- The stage starts **its own copy** of the emulator, with the apps and sign-ins
  on it. What happens there is thrown away when the stage closes, unless you ask
  Claude to keep the changes. Sign-ins are real, though: actions in an app that
  reach a server are not undone.
- Phones and emulators you started yourself are never touched.
- After **Take over**, the buttons next to the phone are Back, Home, Recents,
  Rotate, Volume and Power. Rotate turns the phone on its side and back; apps
  that only work upright stay that way.
- Starting takes 30–60 seconds; running the app again after that is quick. It
  needs about 4 GB of free memory, and uses 6 GB if there is plenty.
- The stage asks for the graphics card (`-gpu host`). On Linux the emulator often
  falls back to the CPU by itself, which is slow; the same flag helps emulators
  you start by hand.
- If you change accounts with a separate `HOME`, start `adb` from your real home
  folder, or the emulator rejects it.

To run the test against a real emulator:
`TIRAMISU_TEST_AVD=my_avd go test -run RealEmulator -v ./internal/stage`

## History of what you entered

Everything you enter is kept, so you can find it and use it again: prompts to the
Claude CLI, commands in terminals, and messages in chat tabs. Open it with
the clock button in the top bar, or `Ctrl+Shift+H`. Search, pick an entry, and
**Copy** it or **Put in terminal**, which types it without pressing Enter. It shows what you
entered in the session on screen; choose *This tab* for less, or *All sessions* to
search everything.

- It is kept in `~/.tiramisu/history.jsonl`, which only you can read. Nothing is
  sent anywhere.
- Claude prompts come from the CLI's own history, of all your accounts, including
  those from before and from outside Tiramisu; these are only under *All sessions*,
  unless their conversation is open in a tab. Long pastes are kept in full from
  now on; the CLI itself forgets their text after a while.
- Passwords asked for without showing them (`sudo`, `ssh`) are never recorded, and
  secrets of the session are replaced by their names. Anything you can see on the
  screen is recorded, also a key that is part of a command. Put a space in front of
  a command to leave it out, or remove it in the window.
- What you type in full-screen programs, such as vim or tmux, isn't recorded.
- Turn it off in Settings: *Record what I enter in terminals and chats*.

## Remote access: use your main computer from a laptop

Leave the main computer at home and take a light laptop. Both run the same
Tiramisu. The laptop has sessions of its own, and below them in the drawer those
of the main computer: the same live terminals, with Claude still working in them.
Everything runs on the main computer, also when the laptop is off or loses its
connection.

### Set up

1. Install [Tailscale](https://tailscale.com/download) on both computers and sign
   in to the same account on each. Tiramisu uses it to find the other computer.
2. On the main computer, open **Remote access** in the session drawer, turn on
   **Allow remote access** and choose **Pair a device…**.
3. On the laptop, open **Remote access**, choose **Add remote computer…**, and
   enter the address and the code. The code works once, within 5 minutes.

A paired device gets full use of your terminals, as if it sat at the computer.
Tiramisu listens on the Tailscale address only (port 47433), and each side checks
the other's key on every connection. The main computer shows a bar while a device
is connected; **Disconnect** keeps that device out until you let it back in, and
**Revoke** in *Remote access* makes it pair again. If you lose the laptop, revoke
it, and remove it from your Tailscale account.

### Using it

- Click a session to open it. **+** next to the computer's name makes a new
  session there, in a folder you pick there; **+** in the tab bar adds a terminal
  or an editor.
- Closing a tab or session on the laptop only takes it off its screen.
- A terminal has one size: that of whoever typed last. The other side shows it at
  that size, smaller if it doesn't fit.
- When the connection drops, a line above the terminal says so, and it catches up
  once it is back. What you type in the meantime is not sent.
- **Websites…** (in the computer's **⋯** menu) makes a port of the main computer
  available on the laptop: add 3000 and open `localhost:3000` in its browser. If
  the laptop uses that port itself, another one is shown.
- An editor is the main computer's own Neovim, with one more screen. Its size, too,
  is that of whoever used it last. `Ctrl+C` and `Ctrl+V` use the laptop's clipboard.
  *Run* and the Markdown preview are only on the main computer.
- A stage can be watched, taken over and handed back. On a slow connection you get
  fewer and coarser pictures, and a sharp one once it holds still. Nothing is sent
  while its tab isn't shown. A screenshot is saved on the laptop. The replay is
  only on the main computer.
- Pasting an image doesn't reach the other computer, and chat tabs can't be opened
  from it.

### Before you leave

The main computer has to stay on, with Tiramisu running, and come back by itself
after a power cut:

- Turn off sleep: `sudo systemctl mask sleep.target suspend.target hibernate.target`
  (`unmask` turns it on again).
- Tailscale starts by itself, but its sign-in expires. In its admin console, choose
  *Disable key expiry* for the main computer.
- In the BIOS, set the computer to turn on when the power returns.
- Turn on automatic login, and start Tiramisu with it: copy its `.desktop` file (see
  below) to `~/.config/autostart/`. Anyone who turns on the computer is then signed
  in. With an encrypted disk it waits for the password, so it can't come back
  alone.
- After an automatic login the keyring is locked. Terminals of sessions with stored
  [logins and keys](#logins-and-keys) wait for its password for a while, and then
  start without them.
- Try it: restart the main computer, don't touch it, and connect with the laptop on
  your phone's hotspot.

To try both ends on one computer, start the main one with
`TIRAMISU_REMOTE_ADDR=127.0.0.1:47433` and another `HOME`, and pair with that
address. Only loopback addresses are accepted there.

## Desktop integration (Ubuntu / GNOME icon & launcher)

The app icon (`build/appicon.png`) is embedded in the binary, so the running app
already shows a proper icon in the **window title bar and the dock**. For a
permanent entry in the applications menu (and to pin it / group dock windows
correctly), install a `.desktop` file. The easiest way is Fyne's packaging tool,
which generates and installs one for you:

```bash
go install fyne.io/tools/cmd/fyne@latest   # one-time: install the fyne CLI

# From the repo root — installs the binary, icon, and a .desktop entry for the
# current user (adds it to the GNOME/Ubuntu applications menu):
fyne install --name Tiramisu --icon build/appicon.png
```

Prefer to do it by hand? Drop a file at
`~/.local/share/applications/tiramisu.desktop`:

```ini
[Desktop Entry]
Type=Application
Name=Tiramisu
Comment=AI coding session manager
Exec=/full/path/to/tiramisu
Icon=/full/path/to/build/appicon.png
Terminal=false
Categories=Development;
```

Then refresh the menu with `update-desktop-database ~/.local/share/applications`
(or just log out and back in). The app can now be launched from the Activities
overview, pinned to the dock, and will use the correct icon everywhere.

> **Wayland note:** GNOME on Wayland matches a running window to its `.desktop`
> entry by app id. Tiramisu's Fyne app id is `com.tiramisu.app`; if you want the
> dock to associate the window with your launcher, name the file
> `com.tiramisu.app.desktop` and set `StartupWMClass=com.tiramisu.app` in it.

## Keyboard Shortcuts

| Shortcut | Action |
|---|---|
| `Ctrl+T` | New terminal tab |
| `Ctrl+Shift+W` | Close tab (Ctrl+W is left to the terminal/nvim pane when focused) |
| `Ctrl+Tab` / `Ctrl+Shift+Tab` | Next / previous tab |
| `Ctrl+1-9` | Jump to tab |
| `Ctrl+Shift+S` | Switch session |
| `Ctrl+Shift+B` | Open / close the session drawer |
| `Ctrl+Shift+H` | History of what you entered |

In a chat tab, type `/` for slash commands (`/plan`, `/diff`, `/model`, `/sessions`, …).

## Configuration

State lives under `~/.tiramisu/`: `config.json` (global settings), `sessions/<id>.json` (window sessions + tab layout), `sessions/agent/<tab>.json` (native chat history), and `scrollback/<tab>.ansi` (terminal scrollback). Remote access keeps its settings in `remote.json` and this computer's key in `remote-key.pem`; don't copy the key to another computer. These formats are unchanged from earlier versions.

## License

MIT
