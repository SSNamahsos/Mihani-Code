# Mihani Code

Mihani Code is a terminal AI coding agent. Open it in a project, ask for a change, and it reads, edits, and runs commands in that folder.

Version 1.0 is a new home screen, mouse control, and shell runs that actually stop.

## Install

**Windows (PowerShell):**

```powershell
irm https://raw.githubusercontent.com/SSNamahsos/Mihani-Code/main/install.ps1 | iex
```

**Linux / macOS:**

```sh
curl -fsSL https://raw.githubusercontent.com/SSNamahsos/Mihani-Code/main/install.sh | sh
```

**From source (Go 1.24+):**

```sh
go install github.com/SSNamahsos/Mihani-Code/cmd/mihani@latest
```

Run `mihani` inside the project you want it to work on. Prebuilt binaries for Windows, Linux, and macOS are attached to every [release](https://github.com/SSNamahsos/Mihani-Code/releases).

On startup Mihani asks GitHub if a newer release exists. The home screen and the header show it when one does. `/update` shows the changelog, then `i` installs it, `o` opens the release, and `d` hides the notice for this session.

## Home screen

The first screen is a single card:

- a text logo, drawn from the Mihani mark
- the name and version
- a short note about what is new
- **New session** (`ctrl+n`), **Resume session**, **Changelog**, and **Quit** (`ctrl+q`)

Mouse capture is on by default, so those rows are clickable. The prompt sits at the bottom with the current model on the right. `/mouse` turns capture off again if you want the terminal's own text selection.

## What it can do

- Stream a reply and run tools until the task is done
- Read, write, edit, delete, list, search, and glob files
- Run shell commands, search the web, fetch a page, and inspect an image
- Ask you a question mid-task, with options or a typed answer
- Keep a live todo list on screen
- Build, plan, research, and ask modes
- **Mihani Mode** (`shift+tab`): tools run without a permission prompt. The header turns into a red MIHANI pill
- Persian and Arabic text, shaped and ordered for the terminal
- `!command` runs a shell command now, `#note` appends to `.mihani.md`, `@file` inlines a file
- Sessions you can resume, `/undo` for the last file snapshot, and `/compact` when the context grows
- A daily spend meter for the built-in endpoints

## Shell commands that keep running

`Mihani_Bash` runs the command and streams its output into the tool card. If the process is still going when the time limit hits (60 seconds, or the `timeout` you pass, up to 300), Mihani kills the whole process tree and sends the agent a report: why it stopped, and everything the program printed.

That covers a game loop, a server, or a check such as `python snake.py`. The script does not stay running in the background, and the agent is not left guessing.

## Command line

```
mihani [flags] [initial prompt]

  -p              headless print mode: run one prompt, stream the answer, exit
  -c              continue the most recent session in this workspace
  -r <id>         resume a specific session id
  -model <name>   override the model for this run
  -provider <id>  override the provider for this run
  -y              auto-approve tool use (print mode only)
  -version        print version and exit
```

```sh
mihani
mihani "explain the config loader"
mihani -p "summarize this repo"
mihani -p -y "run go test ./... and fix failures"
```

## Keys

| Key | Action |
| --- | --- |
| `enter` | send the prompt, or run the highlighted command |
| `ctrl+j` | newline in the prompt |
| `ctrl+n` | new session |
| `ctrl+q` | quit |
| `tab` | cycle build, plan, research, ask |
| `shift+tab` | Mihani Mode |
| `ctrl+r` | cycle reasoning effort |
| `ctrl+up` / `ctrl+down` | previous prompts |
| `ctrl+y` | copy the last reply |
| `esc` | clear the prompt, or press twice to stop a turn |
| `ctrl+c` | cancel the turn, or quit |
| click | home menu, message actions, drag to select |
| `[` / `]` | keyboard menu on a message: copy, fork, revert |

`/mouse` toggles mouse capture. While it is on, drag-select copies on release. While it is off, the terminal's own selection is used.

## Commands

`/help` `/init` `/clear` `/new` `/resume` (`/seasons`, `/sessions`) `/mode` `/mihani` `/providers` `/models` `/connect` `/git` `/status` `/session` `/mcp` `/skills` `/undo` `/compact` `/todos` `/rtl` `/paste` `/mouse` `/settings` `/update` `/export` `/quit`

`/paste` inserts the clipboard without sending. That is the reliable way to paste a long prompt.

## Modes

- **build** edits the workspace
- **plan** reads and writes a plan, and does not change the project
- **research** reads freely and can write notes or reports
- **ask** explains only

Mihani Mode skips the permission prompt. It does not override the mode: plan and ask stay read-only.

## Providers

| Provider | Label | Default model |
| --- | --- | --- |
| `mihani` | Mihani Cloud | `DeepSeek-V4-Pro` |
| `mihani-pro` | Mihani Pro | `claude-sonnet-5` |

`/providers` and `/models` switch. `/connect` adds any OpenAI-compatible endpoint. Endpoints that strip native tool calls can set `"native_tools": false`; Mihani then drives tools through its text protocol.

Built-in endpoints share a rolling 24-hour budget (default `$10`). Providers you connect yourself are not capped. Change it with `"budget_usd"` in `~/.mihani/config.json`. A negative value turns the cap off.

## Persian and Arabic

`/rtl` cycles three display modes, saved as `"rtl_display"`:

- **bidi** (default) reorders the text and lets the terminal shape the letters. Right for Windows Terminal.
- **shaped** uses pre-joined letters for terminals that do neither.
- **off** leaves the text alone.

## Configuration

`~/.mihani/config.json` holds the provider, model, mouse, RTL, and budget settings. API keys for the built-in endpoints are not stored there.

If box-drawing characters show up as `?`, set `"plain_ui": true` or toggle Plain UI in `/settings`.

Mouse capture defaults to on. Set `"use_mouse": false` to leave selection to the terminal.

Project instructions live in `.mihani.md` in the workspace. `/init` can write that file. Skills are `SKILL.md` folders under `.mihani/skills` or `.agents/skills`. MCP servers are declared in `.mihani/mcp.json`.

To keep upstream keys off the client, point `MIHANI_GATEWAY` at a gateway. See `docs/gateway.md` and `gateway-worker/DEPLOY.md`.

## Build

```sh
go build -o mihani ./cmd/mihani
go test ./...
```

```powershell
go build -o mihani.exe ./cmd/mihani
```

Release builds are produced by tagging `v*`. CI attaches binaries for Windows, Linux, and macOS.

```
cmd/mihani         entry point and version
internal/ui        terminal UI, home screen, mouse
internal/agent     model loop and tool reports
internal/tools     file and shell tools
internal/config    ~/.mihani/config.json
internal/session   saved conversations
internal/update    release check and self-update
```

MIT License. Made by Faz Pad Studio.
