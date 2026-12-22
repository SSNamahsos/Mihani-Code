# Mihani Code

Mihani Code is a terminal AI coding agent. Open it in a project, ask for a change, and it reads, edits, and runs commands in that folder.

Version 1.7 shows your dollar API credit in place of the old weekly limit. Version 1.6 stops model errors from being reported as "weekly quota used up", lists each conversation once in `/resume`, starts every folder on its last-used model and retries flaky connections in the background. Version 1.5 adds a live `/stats` dashboard (tokens per second, prompt cache hit rate, time to first token), on top of subagents with Git worktree isolation, real LSP and an AST repo map (1.4), right-to-left Persian and Arabic input, MCP servers, skills, custom slash commands, Mihani account sign-in with live usage tracking, and an Iran-hardened streaming connection that recovers from dropped requests.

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
- **Sign in to Mihani** when you are signed out, then **New session** (`ctrl+n`), **Resume session**, **Changelog**, and **Quit** (`ctrl+q`)
- once signed in, your email and the API credit you have left

Mouse capture is on by default, so those rows are clickable. The prompt sits at the bottom with the current model on the right. `/mouse` turns capture off again if you want the terminal's own text selection.

## What it can do

- Stream a reply and run tools until the task is done, with parallel execution for read/search calls
- Read (with line numbers), write, edit, multi-edit atomically, delete, list, search, grep, and glob files
- Real LCS unified diffs, scrollable `/diff` viewer, instant syntax diagnostics (`.go`, `.json`, `.py`, `.js`), and multi-step `/undo`
- Delegate broad codebase investigation to `Mihani_Subagent` in an isolated read-only context window
- Run bounded shell commands, search the web, fetch a page, and inspect an image
- Ask you a question mid-task, with options or a typed answer
- Collapsible session sidebar (`ctrl+b`) showing modified files (`+`/`-`), live todos, context meter, and workspace stats
- Build, plan, research, and ask modes, plus granular saved permission rules (`[p]` in the approval prompt)
- **Mihani Mode** (`shift+tab`): tools run without a permission prompt. The header turns into a red MIHANI pill
- Persian and Arabic text, shaped and ordered for the terminal
- Live fuzzy `@file` picker, `!command` shell passthrough, `#note` project memory in `.mihani.md`, and custom `.mihani/commands/*.md` slash commands
- Searchable `/models` and `/resume` overlays, smart LLM `/compact` summarization, and `ctrl+o` to expand/collapse tool cards
- A live API credit balance for your Mihani account

## Signing in

Mihani Code signs in via your browser on [iran.ai.mihani-circle.ir](https://iran.ai.mihani-circle.ir) and talks to the Mihani API at `https://iran.mihani-circle.ir/api/v1`.

1. Run `mihani` and type `/login` (or click **Sign in to Mihani** on the home screen).
2. Mihani opens [iran.ai.mihani-circle.ir](https://iran.ai.mihani-circle.ir) in your browser with a local loopback callback so you can sign in with Google or your account.
3. You can also paste an API key (`mc-...` from [iran.mihani-circle.ir/ai.html](https://iran.mihani-circle.ir/ai.html)) or a browser `mc_session` token directly into the `/login` prompt (or press `e` for email/password fallback).
4. Once authorized, Mihani stores your key locally in `~/.mihani/config.json`, loads your account's live model catalogue, and displays your active plan and API credit in the status bar. The key never leaves the machine except to call the Mihani API, and it is scrubbed from any tool output.

**Plans.** Plus, Pro and Ultra include API access. A free account gets a clear message telling you that, with the upgrade link — it is not a broken login.

**Usage.** API keys spend a dollar API credit; the site's weekly quotas apply only to its apps and website chat. The status bar shows the credit left (green while under 75% of it is used, amber from 75%, red from 90% or at zero) and refreshes after every turn. `/usage` prints the account, plan, balance, amount used and a bar; `/settings` shows a summary. Buy more by messaging @ssnamahsos on Telegram.

**Signing out.** `/logout` removes the stored key and account from this machine. Any providers you added yourself with `/connect` are untouched.

`MIHANI_API_BASE` points the provider at another API host (staging, or your own mirror).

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
| `tab` | cycle build, plan, research, ask (or insert selected `@file`) |
| `shift+tab` | Mihani Mode |
| `ctrl+b` | toggle session sidebar |
| `ctrl+o` | expand or collapse tool output cards |
| `ctrl+r` | cycle reasoning effort |
| `ctrl+up` / `ctrl+down` | previous prompts |
| `ctrl+y` | copy the last reply |
| `esc` | clear the prompt, or press twice to stop a turn |
| `ctrl+c` | cancel the turn, or quit |
| click | home menu, message actions, drag to select |
| `[` / `]` | keyboard menu on a message: copy, fork, revert |

`/mouse` toggles mouse capture. While it is on, drag-select copies on release. While it is off, the terminal's own selection is used.

## Commands

`/help` `/init` `/clear` `/new` `/resume` (`/seasons`, `/sessions`) `/login` `/logout` `/usage` `/mode` `/mihani` `/providers` `/models` `/connect` `/refresh` `/git` `/diff` `/sidebar` `/expand` `/status` `/session` `/mcp` `/skills` `/undo` `/compact` `/todos` `/rtl` `/paste` `/mouse` `/settings` `/update` `/export` `/quit`

`/paste` inserts the clipboard without sending. That is the reliable way to paste a long prompt. Custom Markdown prompt templates placed in `.mihani/commands/<name>.md` (or `.agents/commands/` / `~/.mihani/commands/`) appear automatically in the `/` palette and support `$ARGUMENTS` and `$1..$9`.

## Modes

- **build** edits the workspace
- **plan** reads and writes a plan, and does not change the project
- **research** reads freely and can write notes or reports
- **ask** explains only

Mihani Mode skips the permission prompt. It does not override the mode: plan and ask stay read-only.

## Providers

The built-in **Mihani API** provider (`mihani`) connects to `https://iran.mihani-circle.ir/api/v1` using your signed-in account (`/login`) and defaults to `Mihani/Mihani auto`. Run `/refresh` to pull the latest live model catalogue.

`/providers` and `/models` switch (both support live type-to-filter search). `/connect` adds any OpenAI-compatible or Anthropic endpoint. Endpoints that strip native tool calls can set `"native_tools": false`; Mihani then drives tools through its text protocol.

## Persian and Arabic

`/rtl` cycles three display modes, saved as `"rtl_display"`:

- **bidi** (default) reorders the text and lets the terminal shape the letters. Right for Windows Terminal.
- **shaped** uses pre-joined letters for terminals that do neither.
- **off** leaves the text alone.

## Configuration

`~/.mihani/config.json` holds the provider, model, mouse, RTL, and budget settings. API keys for the built-in endpoints are not stored there.

If box-drawing characters show up as `?`, set `"plain_ui": true` or toggle Plain UI in `/settings`.

Mouse capture defaults to on. Set `"use_mouse": false` to leave selection to the terminal.

Project instructions live in `.mihani.md` in the workspace. `/init` can write that file. Skills are `SKILL.md` folders under `.mihani/skills` or `.agents/skills`. Custom slash commands live in `.mihani/commands/*.md`. MCP servers are declared in `.mihani/mcp.json`. Saved tool allow-rules are stored in `"allow_patterns"` inside `~/.mihani/config.json`.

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
