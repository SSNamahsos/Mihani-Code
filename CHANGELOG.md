# Changelog

All notable changes to Mihani Code are documented here.

## v1.7.1

### Fixed
- **Crash while the agent was working.** The sidebar, and a save from `/session` or quitting, read the conversation while the running turn was rewriting it (trimming old tool output, repairing history). Go aborts the whole process on that. A running turn now hands the UI a copy.

## v1.7.0

### Changed
- **Usage is now your dollar API credit, not the weekly limit.** The site moved API keys, including Mihani Code, to a dollar credit; the weekly quotas cover only the apps and website chat. The status bar and home card show the credit left (for example `$3.50 credit`), and `/usage` and `/settings` show the balance, the amount used and the total.

### Fixed
- **Running out of credit no longer reports a weekly quota.** `api_credit_exhausted` and a bare 402 about credit now say the API credit is used up and how to buy more, with no Saturday refill.

## v1.6.2

### Fixed
- **Fixed the crash in a session left running while the connection dropped.** When a request failed and the CLI reconnected, the retry loop ran on a background goroutine and edited the screen state (status line, transcript blocks, scroll position) directly while the UI redrew it every 120ms. Go aborts the whole process on that kind of simultaneous access and prints a wall of goroutines, which is what you saw in the morning. The loop now only sends events, and the UI applies them on its own goroutine. The Go race detector reported this exact race before the change and none of the end-to-end tests report it after.

### Added
- **Crashes are saved to `~/.mihani/crash.log`.** A fatal Go error cannot be caught, and its dump is lost once the terminal scrolls or closes. It is now also written to that file (capped at 1 MB), so the cause survives the night.

## v1.6.1

### Fixed
- **The home card no longer announces the previous release.** The "New in ..." blurb was hard-coded to 1.5. It now describes the current release, and a test fails if it drifts from `CHANGELOG.md` or the CLI version.
- **`/resume` lists each conversation once.** Launching and quitting without chatting used to save an empty record, and re-sending the same first prompt after a failed attempt saved another near-identical one, so the list showed the same conversation several times. Empty and never-answered records are now skipped and superseded retries are collapsed into the newest, fullest copy. Sessions also keep their original creation time on re-save.
- **Each folder starts on the model you last used there.** The last provider and model are remembered per folder (case-insensitively on Windows, so `C:\WINDOWS\system32` and `C:\Windows\System32` match), including folders you only used before this release. Resuming a conversation switches back to the model it was using. An explicit `-model` / `-provider` still wins, and a model that was removed from its provider is ignored.
- **Unfamiliar relay errors retry in the background instead of failing instantly.** A relay error the CLI did not recognise (for example a generic `new_api_error` such as "upstream load saturated, try again later") used to end the turn on the first hit. It now reconnects like a network drop, up to 4 attempts in a row, then shows the server's own message. Errors that cannot heal by waiting (auth, content filter, bad request, quota, missing model) still fail at once. HTTP 425 is also retried, and the first reconnect now waits 2s instead of 5s.

## v1.6.0

### Fixed
- **Model errors no longer show up as "Your Mihani weekly quota is used up".** Errors that arrive inside a 200 response (SSE error events and JSON error bodies) used to be classified as if they were HTTP 402, so any model-side failure that was not an upstream relay error was reported as the user's weekly quota being spent, even at 2% usage. They are now classified without a status, so only the site's explicit codes (`credits_exhausted`, `device_credits_exhausted`, "weekly quota", "insufficient credits") count as your own quota.
- **A bare HTTP 402 is only your quota when it talks about credit.** Classification now reads the server's own body instead of the status-prefixed message, so the status text "Payment Required" no longer looks like a billing failure. A 402 with no credit, quota or balance wording shows the server's real text and is not retried.
- **Model refusals say so.** A denial about the model itself (not enabled for your plan, requires a higher tier, retired, and similar) is reported as a model error that quotes the server's reason and points at `/models`, instead of as a usage problem.

## v1.5.0

### Added
- **Live Session Telemetry & `/stats` Dashboard.** Tracks and displays real-time **Tokens/sec (TPS)**, **Prompt Cache Hit %** (OpenAI `prompt_tokens_details.cached_tokens`, DeepSeek `prompt_cache_hit_tokens`, and Anthropic `cache_read_input_tokens`), **Average TTFT**, **Turns & Steps**, **LLM vs Tool time**, cumulative session tokens (`Uncached input`, `Cached input`, `Output`), and **Context Breakdown** (`System prompt`, `Tool definitions`, `Messages`) in the sidebar, status bar, and the new `/stats` command.

### Fixed
- **Fixed Windows `Mihani_Bash` shell quoting bug (`shell_windows.go`).** Switched Windows command execution to `SysProcAttr.CmdLine` with `cmd.exe /D /S /C "<cmd>"` so Go's `syscall.EscapeArg` no longer mangles double quotes or `$` variables inside `powershell -Command "..."`, `python -c "..."`, or `node -e "..."`.
- **Eliminated invisible ghost characters in the composer blocking `/`.** `Composer.InsertString` and `Composer.SetValue` now strip NUL, C0/C1 control bytes, and stray zero-width characters at input time, and typing `/` over stray whitespace clears it immediately so the slash command palette opens on the first keypress.
- **Cleaned duplicate aborted `thinking` blocks on Attempt-1 reconnects.** When a first request drops mid-stream before any tool completes, retrying now replaces the aborted partial blocks instead of stacking repeated `thinking` starts in the transcript.

## v1.4.1

### Fixed
- **Replaced Go's default `Go-http-client/1.1` User-Agent across all API clients.** Every request to OpenAI-compatible endpoints, Anthropic endpoints, `/models`, and Mihani account endpoints now sends `User-Agent: Mihani-Code/1.4.1`, fixing Cloudflare Error 1010 blocks on `mihani-circle.ir` and WAF throttling on `iran.mihani-circle.ir`.
- **Non-streaming `application/json` response fallback.** When a proxy or upstream answers a `stream: true` request with a standard `application/json` completion object instead of SSE `data:` chunks, Mihani now parses it cleanly instead of looping 10× on `errEmptyResponse`.
- **Fail fast on non-retriable inline SSE errors (`content_filter_error`, `invalid_request_error`, etc.).** Inline SSE error events are now classified accurately instead of unconditionally returning HTTP 502 and triggering reconnect loops.
- **Automatic `stream_options` fallback on reconnect + visible reconnect reasons & `MIHANI_DEBUG_HTTP=1`.** Reconnect retries drop optional `stream_options` automatically, surface the exact short failure reason on `reconnecting` lines (both TUI and `-p` mode), and support `MIHANI_DEBUG_HTTP=1` for wire-level HTTP diagnostics without leaking credentials.

## v1.4.0

### Added
- **Upgraded Subagent System (`internal/agents`, `internal/gitx/worktree.go`, `Mihani_Subagent`).**
  - **Built-in specialized profiles:** `explore` (read-only codebase researcher), `reviewer` (bug/security/diff audit), `architect` (system design & planning), and `coder` (isolated write-capable worker).
  - **Custom subagents (`.mihani/agents/*.md` & `~/.mihani/agents/*.md`):** define custom roles with YAML frontmatter (`name`, `description`, `mode`, `model`, `max_iterations`, `worktree`).
  - **Git Worktree isolation:** `coder` (or `worktree: true`) subagents execute inside an isolated `.mihani/worktrees/<id>` branch so parallel workers can edit and test safely without touching your working tree; unchanged worktrees auto-clean, and modified ones report branch + diff summary.
  - **Live step streaming & retry resilience:** subagents stream step-by-step progress into their tool card, support per-call `model` overrides, and automatically retry transient network drops with context preserved.
  - **New slash commands:** `/agents` lists all built-in and custom subagents; `/worktrees [clean]` inspects or cleans subagent Git worktrees.

### Fixed
- **Eliminated stuck-on-reconnecting freezes on Iran servers.** Replaced the shared HTTP/2 transport with a dedicated HTTP/1.1 SSE transport (`ForceAttemptHTTP2: false`, `IdleConnTimeout: 20s`, `ResponseHeaderTimeout: 75s`, `streamIdleTimeout: 90s`), added explicit connection-pool resets + fresh TCP dial (`req.Close = true`) on every reconnect attempt so half-open proxy/NAT sockets can never poison subsequent retries, and added inline OpenAI SSE `error` event parsing so server-side errors surface immediately instead of looping.

## v1.3.0

### Added
- **Real Language Server Protocol (LSP) engine (`internal/lsp` & `Mihani_LSP`).** Pure-Go JSON-RPC 2.0 LSP client with automatic PATH detection for `gopls`, `typescript-language-server`/`vtsls`, `basedpyright`/`pyright`/`pylsp`, `rust-analyzer`, `clangd`, `dart language-server`, `csharp-ls`, and `intelephense`:
  - **Live post-edit type & compiler diagnostics:** `Mihani_Write_File`, `Mihani_Edit_File`, and `Mihani_Multi_Edit` now automatically surface real cross-file LSP errors and warnings (`[lsp diagnostics]`) right after edits.
  - **IDE-grade navigation tool (`Mihani_LSP`):** supports `definition`, `references`, `hover`, `symbols`, `workspace_symbols`, `diagnostics`, and `status` — shared cleanly with read-only subagents and shut down gracefully on exit.
  - **`/lsp` command & sidebar status:** inspect detected workspace languages, installed language servers, and active LSP processes directly in the terminal.
- **AST & Multi-Language Symbol Repo Map (`internal/repomap` & `Mihani_Repo_Map`).** Pure-Go codebase mapper using Go's stdlib `go/ast` for exact Go signatures plus multi-language extractors for TypeScript/JavaScript, Python, Rust, Dart, Java/Kotlin/C#, C/C++, PHP, and Ruby:
  - Ranks files by cross-file symbol reference centrality, entrypoint importance, and optional `query`/`path` focus within a strict token budget.
  - Automatically injects a compact cached architectural map into the agent's workspace context on Turn 1, and exposes both `Mihani_Repo_Map` (for zooming into subfolders/queries) and the `/map [path]` slash command.

## v1.2.2

### Added
- **Mihani server selector in `/settings` (Iran vs Global).** Switch between `Iran (iran.mihani-circle.ir)` and `Global (mihani-circle.ir)` directly from `/settings` → `Mihani server` so users inside Iran (no VPN) and outside Iran / with VPN both get stable connections. Updates API, `/login`, and `/usage` endpoints immediately and persists in `config.json`.

### Fixed
- **Preserved full context and completed tool steps across reconnects.** Reconnecting after a mid-turn network drop now sanitizes and resumes the turn from the last completed tool result (`ResumeTurn`) instead of calling `TrimHistory` back to the start of the turn and wiping out everything the agent had already done.
- **Scaled automatic context compaction to the configured context window.** Removed the hardcoded `240K`-char (~60K token) ceiling that silently slashed context in half on 500K–4M windows, and protected the most recent 4 messages during automatic trimming so the agent no longer forgets active files mid-task.
- **Fixed chunked drag-and-drop image absorption & Persian-layout clipboard paste.** Chunked bracketed pastes on Windows Terminal now run `absorbComposerImagePath()` after insertion, Windows console NUL/control bytes are stripped before path checks, bare local image paths in submitted prompts are automatically attached on Enter, and clipboard image paste now also binds **`F2`** and **`Alt+ر`** (Persian keyboard `V`) in addition to `Alt+V` / `Ctrl+V`.

## v1.2.1

### Fixed
- **Live drag-and-drop image absorption on Windows Terminal.** Windows Terminal delivers dragged file paths as raw keystrokes instead of bracketed paste; Mihani now detects dropped image file paths immediately in the composer (whether empty or appended after text) and converts them into image attachment chips on the fly.
- **Clipboard image shortcut (`Alt+V` / `Ctrl+V`).** Updated hints and bindings for `Alt+V` (which Windows Terminal passes straight through when the clipboard holds a screenshot, whereas `Ctrl+V` is intercepted by Windows Terminal itself).
- **Deduplicate Mihani model display names.** Cleaned up paired `Mihani/<display>` + raw upstream alias entries in `/models` (both during live discovery and for previously cached `config.json` lists).

## v1.2.0

### Added
- **Multimodal image prompts (PNG, JPEG, WebP, GIF).** Attach screenshots, mockups, or error images directly in the terminal and send them to vision-capable models (both OpenAI-compatible `image_url` and Anthropic base64 image blocks):
  - **Clipboard paste (`Ctrl+V` / `Alt+V` / `/paste`):** pastes clipboard screenshots (or copied image files) directly as attachments, falling back to normal text paste when no image is in the clipboard.
  - **Drag & drop:** dragging an image file onto the terminal attaches it cleanly instead of cluttering the composer with a raw path.
  - **`@image.png` mentions & `/image <path|clear>`:** reference workspace images with `@` (without binary text inlining) or attach/clear images with `/image`, plus `-image <path>` support in headless `-p` mode.
  - **Attachment strip & transcript badges:** pending images appear in a compact strip above the composer (`Backspace` removes last, `Esc` clears) and display as `📎` badges on sent messages and resumed sessions, with bounded token estimates so images never distort the context meter.

### Fixed
- **Welcome screen stays intact on startup.** Background model-list discovery on startup now runs silently instead of appending a `model refresh` transcript block that immediately dismissed the welcome card.
- **Right sidebar stays hidden until chat begins.** The collapsible session sidebar (`Ctrl+B`) now waits until an actual conversation starts (first user/assistant message) instead of appearing on startup or after non-chat info commands.

## v1.1.3

### Fixed
- **Reconcile API key against `/api/ai/keys` to prevent `401 Invalid API key`.** Both browser `/login` and background session refresh now verify the stored/callback API key against the active key list on `iran.mihani-circle.ir/api/ai/keys` and automatically switch to an active key if the callback returned a stale or unsynced key.
- **Fixed `/login` opened from `/settings`.** Selecting `Mihani account` in `/settings` now properly returns the browser callback listener command.
- **Removed stale `"Shared limit reached - using your personal API key"` toast** that fired on every turn after shared keys were retired.

## v1.1.2

### Fixed
- **Editable Context window, Max output tokens, and Max iterations in `/settings`.** Pressing Enter on `Context window`, `Max output tokens`, or `Max iterations` inside `/settings` now opens a preset selector (32K–4M context window, 4K–128K max output, 20–200 tool iterations), saves the choice to `config.json`, updates the active agent and status bar immediately, and returns to `/settings` instead of closing the menu.

## v1.1.1

### Fixed
- **Browser-first `/login` on `https://iran.ai.mihani-circle.ir`.** `/login` now launches your browser on `https://iran.ai.mihani-circle.ir` with a local loopback callback (`127.0.0.1`) so Google sign-in and browser verification work natively. You can also paste an API key (`mc-...`) or browser session token directly into the modal, or press `e` for email/password fallback.
- **Subscription plan, weekly usage, and account models now refresh reliably.** `mihaniapi.Me()` now parses `user.credits.monthly` embedded on `iran.ai.mihani-circle.ir/api/auth/me` alongside `/api/ai/credits`, `finishLogin` automatically refreshes both the weekly quota/plan meter and the live `/api/v1/models` list, and the status bar and home card display your active plan alongside weekly usage.

## v1.1.0

### Added
- **Sign in with your Mihani account.** `/login` authorizes this CLI with your account on [iran.mihani-circle.ir](https://iran.mihani-circle.ir/ai.html). The CLI creates an API key for you, stores it only on this machine, and signs you in. **Plus, Pro and Ultra** plans include API access; a free account is told exactly why it cannot use it and where to upgrade. `/logout` removes the stored key.
- **Your real plan usage, live in the terminal.** The status bar shows the percentage of this week's quota you have used, coloured green → amber → red. It refreshes after every turn and on startup. `/usage` prints the full report: email, plan, tokens used against the limit, the refill time, and a bar. `/settings` shows the account and the weekly usage too.
- **The Mihani API provider is the real site API.** Models come from `https://iran.mihani-circle.ir/api/v1` (51 models live when this shipped), and the provider's model list can be re-fetched with `/refresh`.
- **Collapsible session sidebar (`ctrl+b` / `/sidebar`).** Automatically opens on wide terminals during active sessions to display model/mode info, context meter, modified files with `+added / -removed` line stats, live todos, git branch, and workspace skills/MCP/commands counts.
- **Live fuzzy `@file` picker.** Typing `@` in the prompt opens a live fuzzy file selector above the composer (`↑`/`↓` to navigate, `tab`/`enter` to insert, `esc` to dismiss). Email addresses like `user@example.com` are ignored.
- **Searchable overlays.** `/models`, `/resume`, and `/providers` now support instant type-to-filter search so finding a model or past conversation takes a few keystrokes.
- **Scrollable `/diff` viewer and expandable tool cards (`ctrl+o` / `/expand`).** `/diff` opens a full-screen colorized unified diff viewer for workspace and session changes; `ctrl+o` toggles tool outputs between compact previews and expanded full diffs/logs.
- **Atomic `Mihani_Multi_Edit` and indentation-tolerant edits.** Apply multiple ordered replacements to one file atomically in a single turn (validating every edit in memory before writing), with CRLF and whitespace-tolerant matching fallback in `Mihani_Edit_File`.
- **Parallel read-only tool execution and `Mihani_Subagent`.** Consecutive read/search tool calls in a turn execute concurrently while preserving result order. For broad codebase exploration, the agent can launch `Mihani_Subagent` in an isolated read-only context without filling the main session window.
- **Instant post-edit syntax diagnostics.** Writes and edits automatically run fast, read-only syntax checks for `.go`, `.json`, `.py`, and `.js`/`.mjs`/`.cjs` files and attach `[diagnostics]` when errors are detected.
- **Smart `/compact` summarization.** `/compact` summarizes earlier turns into a structured handoff using the active model while keeping recent context intact (`/compact fast` runs local tool-output trimming immediately).
- **Custom project slash commands.** Drop Markdown templates into `.mihani/commands/<name>.md` (or `.agents/commands/` / `~/.mihani/commands/`) with `$ARGUMENTS` and `$1..$9` placeholders to expose custom `/<name>` commands in the palette.
- **Granular permission rules (`[p]`).** In the approval modal, press `p` to save a scoped allow rule (such as `Mihani_Bash:go test` or `Mihani_Edit_File`) in `config.json`. Chained shell commands (`;`, `&`, `|`) are never auto-allowed by prefix rules.
- **Multi-step `/undo` with created-file tracking.** `/undo` now removes newly created files from their snapshot and steps cleanly backward through earlier snapshots on repeated calls.

### Changed
- **Redesigned home screen emblem.** Replaced the pixel-sphere mark with a cleaner geometric `M` terminal badge aligned with the app's warm dark palette, including an ASCII variant for Plain UI mode.
- **Real unified diff engine.** File previews and `/diff` now compute line-level LCS unified diffs with `@@` hunk headers and context lines instead of flat line matching.
- **Line-numbered file reads.** `Mihani_Read_File` prefixes every line with its 1-based line number (`   1| ...`) for more reliable navigation and edits.
- **Mihani Cloud and Mihani Pro are gone**, together with their shared gateway and the local USD daily budget. A single **Mihani API** provider remains; you pay nothing to the app, your own plan covers usage. Old configs migrate automatically: the providers disappear, and any key you had is carried over to the new provider so you are not signed out by upgrading. Your own connected providers are untouched.
- **`MIHANI_API_BASE`** overrides the API endpoint for staging or a self-hosted mirror. `MIHANI_GATEWAY` is no longer used.

### Fixed
- **CLI `-c` flag now restores the latest workspace session.** `mihani -c` properly loads the most recent saved conversation for the current directory.
- **The agent stops dying after a tool call.** An interrupted or failed tool left a `tool_calls` message with no result behind, and every later request was rejected — the session looked permanently broken until you started a new one. The stored history is now healed before each request, so a dropped call can never poison the conversation.
- **Bad tool arguments no longer end the turn.** A model that emitted malformed JSON (trailing commas, a cut-off object) used to fail the whole request and trigger ten reconnects. Repairable arguments are fixed, and unrepairable ones get one clear "resend this call" retry. A string cut off mid-value is never repaired, so a truncated file body can never be written.
- **Streams that omit the space after `data:` are read.** Some gateways send `data:{...}`; every chunk used to be discarded, producing an empty reply after a long wait.
- **Optional request fields fall back instead of failing.** A gateway that rejects `stream_options` or `reasoning_effort` now gets one retry without the field rather than ten failed reconnects.
- **A background panic no longer closes the terminal.** Panics inside a tool, a provider call, a discovery request, a download or a usage refresh are caught and reported as an error in the transcript; the app keeps running. Panics are still logged to `mihani-panic.log`.
- **No more crash when streaming after `/clear` or `/new`.** Those commands reset the transcript but left the live block cursors pointing at the removed blocks, so the next streamed token indexed a stale position. Every cursor now resets, and stale indexes are absorbed.
- **No more data-race crashes.** The agent used to be handed the live config and read it from its own goroutine while the UI mutated it (Go aborts the process on concurrent map access). Each turn gets a private config snapshot, and UI changes never write into a running turn. Background commands no longer read Model state.
- **Switching provider or model mid-turn is refused** with a short notice, instead of changing the credential under a request that is already streaming.
- **A corrupt `config.json` no longer prevents the app from starting.** It falls back to defaults and preserves the damaged file as `config.json.broken`.
- **"Agent stopped after 40 tool iterations" now says what to do**: raise `max_iterations`, or continue with a follow-up. It also no longer triggers reconnects.

## v1.0.4

### Fixed
- **Files outside the workspace are fully accessible.** The artificial boundary that blocked the AI from reading or writing outside the folder where Mihani was started is gone. The agent can now read, list, grep, search, edit, and write files anywhere on the user's computer using relative (`../`) or absolute paths. Prompts with `@file` mentions can reference outside files too. Snapshots and `/undo` safely back up and restore changes made across directories and drives.
- **The AI no longer gets prematurely cut off and stuck in reconnect loops.**
  - The stream watchdog now resets when response headers arrive, giving the model its full timeout to begin streaming rather than having the prompt processing time eat into the stream idle budget.
  - Increased stream idle timeout to 3 minutes to accommodate deep reasoning pauses without false stalls.
  - Increased stream scanner line buffer to 16MB so large file writes and extensive tool payloads never abort with buffer errors.
  - Handled reasoning-only completions with an action nudge so thinking traces are not misclassified as empty responses.
  - Fixed headless reconnect history trimming so retries preserve existing conversation context instead of resetting to zero.

## v1.0.3

### Fixed
- **The context token count stopped forgetting your session.** The number in the status line is now the size of the conversation Mihani is actually holding. It used to be overwritten by whatever the endpoint reported for the last request, and those reports are unreliable: an endpoint that bills only the uncached part of the prompt answers ~1k tokens for a session holding 150k, and a closing usage line that leaves `prompt_tokens` out resets the count to the length of the reply alone. That is why it sat near 10k and then dropped to 1k after an answer, as if the AI had forgotten everything — the conversation was always intact, only the reading was wrong. Tool call arguments and tool schemas are counted too, so a session that writes large files no longer reads as nearly empty.
- **The count climbs while the AI is thinking.** It changed only when a request finished, so a long thinking run looked frozen at the previous number. It now moves as the reply streams, including while Mihani is writing a file through a tool.
- **Long thinking runs are no longer cut off at three minutes.** Every request carried a hard 3-minute deadline that killed a healthy stream mid-reply and sent the app into "reconnecting". Mihani now waits as long as the model keeps sending data, and drops a stream only after it has genuinely gone quiet for 90 seconds — saying the model stopped sending, rather than failing silently into a retry.
- **A reconnect reads honestly.** The partial work of a dropped attempt is still rewound so the prompt is not sent twice, but the meter is re-derived from the history that remains instead of jumping between 10k and 8k.
- **`/compact`, resume, revert, fork and `/clear` update the meter** to the history you are left with, instead of showing the old session's number until the next reply finished.
- **A small context window is respected.** History was compacted against a fixed size written for a 200k-token model, so a model with a smaller window received requests it rejected — which looked like the connection dropping over and over. The budget now follows the context window in `/settings`.
- **Plain-chat providers stopped re-sending the tool catalog.** On endpoints without native tool calling, the system prompt and tool list were appended again on every turn and every retry, growing the real context by thousands of tokens each time.

## v1.0.2

### Fixed
- **Text can be copied again.** Drag across a message and release to copy it. Right-click copies that message. `Ctrl+Shift+C` copies Mihani's last reply. A drag that only hits a card border still copies the message text.
- **The transcript has a scrollbar.** It sits on the right. Click or drag it to jump. The wheel and arrow keys still scroll.
- **Answering a question no longer leaves its card spinning.** `Mihani_Ask_User` shows your answer and stops that loader as soon as you reply. The status line says it is continuing with your answer.
- **The unnamed loader between shell commands is labeled.** After a command finishes, the gap says "planning the next step" instead of looking like another task stuck loading. Reasoning text no longer carries its own spinner.

### Changed
- The home-screen mark is a red sphere with a bright ring and arrows, in place of the earlier hash drawing.

## v1.0.1

### Fixed
- **`/update` reported "check failed" once GitHub's API rate limit was used up.** The check now reads the public releases page when `api.github.com` answers 403, and still finds the new version and its download. The install scripts use the same fallback.

## v1.0.0

### Added
- **Home screen.** Launch opens a card with a text logo, the version, a short "what's new" line, and a menu: New session, Resume session, Changelog, and Quit. The shortcuts are `ctrl+n` and `ctrl+q`. The model name sits inside the prompt box.
- **Mouse on the home screen.** Mouse capture is on by default. Click a menu row to run it, and click a message for its actions. `/mouse` still hands selection back to the terminal.
- **Shell commands that do not exit are stopped and explained.** Running a game, a server, or a script such as `snake.py` no longer leaves the process running. At the time limit Mihani kills the whole process tree (including children on Windows) and tells the agent why it stopped and what the program printed. Output streams into the tool card while the command runs.

### Changed
- Version is now 1.0.0.

## v0.4.6

### Fixed
- **Keystrokes reached the composer while a modal was open.** `/connect`, the API-key editor, `/update` and the approval and question prompts own the screen, but mouse and key events were falling through to the composer underneath, so typing into a dialog could leave stray edits in the prompt behind it. Modal events are now consumed by the modal.
- **`/mouse` could leave the terminal in the wrong mouse-reporting mode.** The setting was applied only when a program handle happened to be set, so toggling mouse capture could silently do nothing, or leave the terminal still reporting in a mode that blocked native text selection. Both halves of the enable/disable sequence are now written together to the app's own output, so terminal text selection reliably comes back.

## v0.4.5

### Fixed
- **Enter stopped sending long messages.** The anti-fragmentation paste guard measured typing by *total* characters instead of speed, so after ~40 characters of continuous typing, Enter inserted newlines instead of sending — and kept doing so. The guard now measures burst *rate*, so long hand-typed prompts (single or multi-line) always send on the first Enter, while a genuine paste is still protected.
- **Typed commands needed Enter twice.** A fully-typed command like `/clear` only inserted its name on the first Enter; it ran on the second, so every command looked like it ignored the keypress. Exact matches now run immediately; partial prefixes still complete as before.

### Added
- **Automated UI test suite** — a headless harness that drives the real program with real keystrokes: every slash command, every key binding, mouse press/drag/wheel, modals, the command palette, a full agent turn with a tool call against a live fake server, a failing provider, and a 400-keystroke input storm. It fails on any panic, hang, blank screen, or dead-end, so this class of bug cannot come back unnoticed.

## v0.4.4

### Fixed
- **`mihani` failed with "not a valid application for this OS platform" after updating.** A download cut short by a dropped connection keeps a valid PE header, so the truncated binary passed every check, got installed, and Windows then refused to run it. The updater and both installer scripts now compare the downloaded size against the size published for the release and retry (or fall back to a source build) instead of installing a broken file.

## v0.4.3

### Fixed
- **`/update` gave up with "connection timed out" on slow or flaky networks.** The release check now retries transient failures (3 attempts with backoff) instead of a single 10-second shot, the download cap went from 3 to 10 minutes with one automatic retry, and when GitHub is still unreachable the error spells out what happened and hands over the exact manual-install command instead of a bare timeout.

## v0.4.2

### Fixed
- **`/connect` failed on a pasted base URL** with `net/url: invalid control character in URL`. The classic Windows console delivers a clipboard paste with a leading NUL byte, so the URL arrived as `\x00https://…`. Typed and pasted values in `/connect` and the API-key editor are now sanitized (control characters stripped), and an invalid base URL gets a plain-language message instead of a raw Go parse error. Pastes into the composer get the same treatment so no stray byte reaches the model.

## v0.4.1

### Fixed
- **Persian text rendered with the wrong font, weight, and connections.** The shaped (presentation-forms) output bypassed Windows Terminal's own text shaper, so glyphs fell back to a different font — disconnected letters, lost bold, misplaced words. RTL display is now a three-mode system: **bidi** (default) reorders text but keeps the standard Arabic codepoints so the terminal's own shaper joins them correctly; **shaped** pre-joins glyphs for terminals with no shaper; **off** passes text through for fully bidi-native terminals. `/rtl` cycles the modes and remembers the choice.
- **RTL lines started at the left edge.** Persian paragraphs and typed composer text are now right-aligned, anchoring to the right edge of the screen like proper RTL layout.
- **The app could hard-crash the terminal.** Update and render paths are now panic-guarded: an internal error is logged to `mihani-panic.log` in your TEMP folder, a toast announces it, and the app keeps running instead of taking the terminal down.

## v0.4.0

### Added
- **Persian / RTL support — type and read فارسی correctly.** Terminals without native bidi show Arabic-script text disconnected and reversed. Mihani now shapes letters into their joined forms and reorders right-to-left runs for display everywhere: assistant replies, your prompts, tool cards, questions, menus, and the composer — typed Persian appears shaped live while the text sent to the model stays logical. Toggle with `/rtl` or `"rtl_display": false` in config.json if your terminal implements bidi natively.
- **`!command` shell passthrough** — type `! git status` to run a command in the workspace directly; the output lands in the transcript.
- **`#note` project memory** — `# always run go vet first` appends the line to `.mihani.md`; future sessions read it automatically.
- **`@file` mentions** — `explain @main.go` inlines the file's contents into the prompt for the model (16 KB per file cap, secrets redacted, unknown paths left untouched).
- **`/compact`** — force-trim stored tool output now instead of waiting for automatic context compaction; reports how much context was freed.
- **`/todos`** — show the current todo list on demand.
- **Prompt history** — `ctrl+up` / `ctrl+down` walk previously submitted prompts; your in-progress draft is preserved and restored.

### Changed
- **The composer is a custom editor now**: identical behavior for Latin text plus RTL-aware rendering (cursor mapped into visual space), soft-wrap, `ctrl+w` word delete, `ctrl+u` / `ctrl+k` line kill, and `home` / `end`.
- A Persian example joined the home page's TRY list, and `/help` documents the new shortcuts.

## v0.3.0

### Added
- **Mihani Mode — the no-interruptions toggle (Shift+Tab).** Press Shift+Tab (or run `/mihani`) and Mihani stops asking before dangerous tools: writes, edits, deletions, and shell commands just run. While it is armed the header pill turns into a red **⚡ MIHANI** badge and the composer border glows red, so you always know it is on. The choice persists in `config.json`; modes still gate what the agent may do (plan/ask stay read-only) — Mihani Mode removes the per-tool permission prompts.
- **`Mihani_Grep`** — regex search that returns the actual matches as `path:line: text` (optional case-insensitive matching), so the agent can jump straight to the right spot instead of only learning which files match.
- **`Mihani_Image_Reader`** — inspect an image file's format (png/jpeg/gif), pixel dimensions, and byte size right from the chat; handy for screenshot and asset work.
- **Git branch in the status bar and home page** — the active branch is detected at launch and refreshed after every turn.

### Changed
- **Every tool is now Mihani-branded: `Mihani_Read_File`, `Mihani_Write_File`, `Mihani_Edit_File`, `Mihani_Delete_File`, `Mihani_List_Dir`, `Mihani_Search_Files`, `Mihani_Glob`, `Mihani_Bash`, `Mihani_Web_Search`, `Mihani_Web_Fetch`, `Mihani_Ask_User`, `Mihani_Todo_Write`.** The system prompt, tool catalog, previews, and nudges all use the new names. Old spellings are normalized automatically — pre-v0.3.0 sessions replay with the new cards, and a model that still emits a legacy name gets the same tool, so nothing breaks.
- **UI polish** — the home page shows the Mihani Mode state and the git branch; Shift+Tab is documented in the quick keys and the idle status bar; `/help` reflects the new binding; `/settings` lists Mihani Mode as its first toggle.

### Notes
- Tab still cycles modes (build → plan → research → ask); Shift+Tab now toggles Mihani Mode instead of cycling backwards.
- The `/settings` Auto confirm toggle keeps working and counts as part of Mihani Mode's no-prompt behavior.

## v0.2.31

### Fixed
- **Large pastes no longer send one fragment per line.** On terminals without bracketed paste (notably the classic Windows console), a 5 KB prompt used to shed its first line as an instant send, then every following line as another send. The paste guard now recognizes the first line of a machine-speed burst, stays alive across blank lines, and keeps riding after short lines.

### Added
- **`/paste`** — inserts the clipboard into the composer without sending. The bulletproof way to paste big prompts in any terminal.
- **Selections that span more than one screen** (in mouse-capture mode, `/mouse`): the drag selection now extends across scrolling — the wheel grows it mid-drag, and dragging against the transcript's top/bottom edge auto-scrolls and keeps selecting.

## v0.2.30

### Fixed
- **A UTF-8 BOM in `config.json` prevented launch** with `invalid character 'ï' looking for beginning of value`. Editors on Windows (Notepad, PowerShell) commonly save the config with a BOM; the loader now strips it before parsing instead of dead-ending the app.

## v0.2.29

### Fixed
- **Mihani Pro and Mihani Cloud share one upstream's model lists no more.** The gateway's Pro route is back on the seekai upstream with its own key, and each built-in provider lists exactly what its own upstream serves: **Mihani Pro** = `claude-sonnet-5` (default), `claude-haiku-4-5`, `gpt-5.6-luna`; **Mihani Cloud** = `DeepSeek-V4-Pro` (default) + the hcnsec lineup, all verified with native tool calling. Existing configs with a removed model reset automatically on first launch.
- **`-provider` no longer carries the old model across.** `mihani -provider mihani` after using Mihani Pro silently sent the Pro model to the Cloud endpoint — every turn died. Switching provider now switches to that provider's own model.
- **A model with no upstream channel retried for ten minutes.** `model_not_found` / "No available channel" answers are recognized and fail immediately with a message telling you to pick another model with `/models`.
- **The shipped gateway buffered streaming responses**, so long replies produced zero visible output until Cloudflare killed the request (~100 s) — mid-task reconnect loops. The worker now streams the upstream response through untouched.
- **Text selection now works everywhere.** Mouse capture used to be on by default, and because capturing the mouse disables the terminal's own selection (and mouse reporting is unreliable on some consoles), dragging could select nothing at all. Capture now defaults **off** — select text with your terminal's native drag, exactly like opencode. `/mouse` toggles the click-menu mode live; `"use_mouse": true` in config.json keeps it permanently. In-app selection also fixed for non-ASCII content (selection columns were byte offsets, garbling CJK/box-drawing text).

### Added
- **`/init`** — analyzes the project and writes `.mihani.md` project instructions (build/test commands, layout, conventions) that every future session reads automatically.
- **opencode-style theme** — new signature dark palette (neutral grays + peach-orange accent) across the header, transcript, and composer.

## v0.2.28

### Added
- **Key-protecting gateway** (`gateway/`, separate Go module) to stop shipping the built-in providers' upstream API keys inside the distributed binary. It is an OpenAI-compatible pass-through: `/pro/…` and `/cloud/…` forward to the Mihani Pro / Cloud upstreams, authenticating the client with a token you issue and swapping it for the real upstream key server-side. Streams SSE verbatim, rate-limits per IP, caps concurrency, and returns `401` on a bad token. Design in `docs/gateway.md`; rotation + deployment in `docs/gateway-deploy.md`.
- **Opt-in client support for the gateway.** When `MIHANI_GATEWAY` is set, the built-in Pro/Cloud providers route through the gateway (Pro → `<gw>/pro/v1`, Cloud → `<gw>/cloud/v1`) and present `MIHANI_GATEWAY_TOKEN` as the client token. **Default is unchanged** — nothing routes through the gateway unless you set that env var, so no existing install is affected.

### Notes
- The gateway holds the upstream keys; the client only ever sends a revocable client token. To actually protect the keys: rotate the ones that shipped in old binaries, deploy the gateway, point the client at it, then stop embedding keys in release builds. Existing already-distributed binaries still contain the old keys, which is why rotation is required.
- Verified live: the gateway routed `/pro/models` (seekai) and `/cloud/models` (hcnsec) and rejected a bad token with `401`.

## v0.2.27

### Fixed
- **Malformed-tool-call recovery now also covers prompt-based providers** (endpoints with `native_tools: false`, e.g. DeepSeek / longcat via hcnsec). The fix landed in v0.2.26 only covered the native-tool path, so a model that emitted a botched call like `<Longcat_tool_call>…</ask_user>` on a prompt-based endpoint still silently stopped. Both paths now nudge the model to resend the call with valid syntax instead of stopping on a half-call.

### Changed
- **Read-only modes now hide the file tools instead of merely denying them.** In **ask** and **plan** mode, `write_file`, `edit_file`, `delete_file`, and `bash` are no longer even offered to the model (the other tools — read, search, web, ask_user — remain). This is cleaner than the previous runtime denial: the model simply has no write tools to call. **build** and **research** keep the full tool set, so research can still create deliverables.

## v0.2.26

### Fixed
- **A malformed tool call silently stopped the turn.** Some models (seen on the Mihani Pro gateway) emit a tool call under a non-standard tag — e.g. `<Longcat_tool_call>…</ask_user>` — that Mihani can't parse as a tool call. Previously that ended the turn with a half-call shown to the user and no recovery. Now Mihani detects a botched tool call (an aliased `*_tool_call` tag, a `</toolname>` closing tag, or a block that was opened but not parsed) and nudges the model to resend it using the required `<tool_call>{…}` format — bounded so it never loops. The turn carries on instead of stopping.

### Changed
- **Research mode can now write.** Research previously was hard-locked read-only (and its prompt said “Do NOT modify files”), so asking it to “research and create files” silently failed. Research now reads freely **and** can create deliverables (notes, reports, docs, files); it still keeps research accurate and won't refactor or delete existing code. *Plan* and *Ask* remain read-only.

## v0.2.25

### Fixed
- **Reconnection did not kick in on timeouts / network drops.** A provider timeout (`context deadline exceeded` / `Client.Timeout`) and a raw network error were classified as *not* retriable, so the turn just failed with a red error instead of reconnecting. Provider timeouts and network errors are now retried through the reconnect loop (you'll see `reconnecting n/10 · retry in …s`), while a deliberate user cancel (Esc) still stops immediately.
- **Errors leaked the provider endpoint.** A failed request used to dump the raw Go error — e.g. `Post "https://api.…/v1/chat/completions": context deadline exceeded (Client.Timeout …)` — exposing the provider's URL/host. Error messages are now provider-neutral: a timeout shows “The model took too long to respond…”, a network drop shows “Could not reach the model (network error)…”, and after the reconnect retries are exhausted you get a clean explanation of the dropped connection and token usage — none of it names the provider or shows the link.

## v0.2.24

### Fixed
- **The auto-reopen window came up dark/blank.** The updater's relaunch used the `CREATE_NEW_CONSOLE` flag, which (when the parent console process is still winding down) hands the new process the dying console's input/output — so the new window stayed blank and the real output went to the old window. The relaunch now uses `start`, which asks the console host for a brand-new console with fresh input/output, so the reopened window actually renders. The in-place binary swap itself was already working and is unchanged.

### Notes
- After updating, the original window returns to the prompt and a **new** window opens with the updated Mihani — just close the old one. This v0.2.24 still needs to be installed manually once (the updaters before it are the broken ones); from v0.2.24 on, `/update` → `i` works end to end.

## v0.2.23

### Changed
- **Modes no longer force a provider.** The v0.2.21 mode→provider routing was too rigid — switching to build mode kicked you off your chosen provider. Now the **mode controls behavior** (whether the agent may mutate files) and the **provider is your free choice in any mode**: `tab`/`shift+tab`/`/mode` switch the mode, `/providers` and `/models` set the backend, and they don't fight each other. Each provider still remembers its own model via `/models`.
- Note: the provider determines whether the model can actually use file/shell tools. Mihani Cloud (DeepSeek) can; on the Mihani Pro gateway the models only expose that gateway's own tools, so file edits work best in **build** mode on Mihani Cloud, and Mihani Pro is best for reading/explaining/planning.

## v0.2.22

### Fixed
- **Windows self-update did nothing.** The previous updater spawned a hidden background PowerShell helper to swap the binary after the process exited, but that helper was unreliable (often killed or never ran), so the app said "reopening" and then never actually changed. The updater now does the swap **in-process** — a running Windows `.exe` is opened with `FILE_SHARE_DELETE`, so it can be renamed in place: the current binary is moved aside, the new one is installed in its place, the old file is deleted, and a fresh copy is opened in its own window. No background process, nothing to be killed. A leftover `.old` file from an interrupted update is cleaned up on the next launch.

### Notes
- This is the update that must be installed **manually once**: the in-app updater running inside v0.2.20/v0.2.21 is the old, broken one, so it cannot fix itself. Run the installer (or download the release) to get v0.2.22; from then on `/update` → `i` closes and reopens Mihani on the new version automatically.

## v0.2.21

### Added
- **Mode → provider routing.** Switching modes now binds the right backend automatically, because the two providers are genuinely different: **build** runs on **Mihani Cloud** (its model can actually receive and use the file/shell tools), while **plan / research / ask** run on **Mihani Pro** (Claude for reading and discussion). `tab` / `shift+tab`, `/mode`, and `/providers` all stay in sync (two-way): picking a provider snaps the mode to it, and switching modes picks the provider that mode is bound to. Each provider remembers its own model via `/models`, so coming back to a mode restores the model you had chosen there. A custom provider you picked by hand (e.g. Ollama) is never yanked by a mode change.

### Fixed
- **Misleading tool-availability behavior.** The agent prompt previously told the model to *never* say a tool was unavailable. On a gateway that does not forward Mihani's file/shell tools (verified on the Mihani Pro gateway, which injects its own web-search/image tools and drops the file tools for its models), that instruction made the model fight its own honest answer. The prompt now tells Mihani to be strictly honest: never claim a read/write/shell happened unless that tool actually returned a result this session, and if a tool is genuinely absent from the session, say so plainly and offer the best alternative instead of pretending.

### Notes
- File/shell tool access depends on the provider/gateway. Mihani Cloud (DeepSeek-V4-Pro) is verified to run file tools. On the Mihani Pro gateway the Claude models only expose the gateway's own tools, so keep code-changing work in **build** mode (Mihani Cloud) and use **ask/plan/research** on Mihani Pro for reading and discussion.
- If a provider answers "I have no tools," that is a gateway/key limitation, not a Mihani bug.

## v0.2.20

### Fixed
- **Windows self-update didn't actually apply.** A deferred cleanup deleted the downloaded binary the moment the download returned — before the deferred Windows swap (which runs only after the process exits, since a running .exe is locked) could move it into place. So after a restart Mihani was still on the old version. The cleanup now only happens on a failed download; the swap consumes the file.
- **Windows update now swaps reliably and restarts itself.** The replace helper waits for Mihani to fully exit, retries the file swap for a few seconds (so the file handle has time to release), then relaunches the new binary in a fresh window. After you pick **install**, the app closes and reopens on its own on the updated version — no more manual close-and-rerun.

### Notes
- If the reopened window still shows the old version, either a file lock / antivirus blocked the replace, or you have more than one `mihani` on your PATH. Run `where mihani`, and delete the stale copy so both the in-app updater and the `mihani` command point at the same file.

## v0.2.19

### Added
- **`/skills` command** — lists every installed skill (name, description, path).
- **Skills are now actually used by the AI.** Skills are discovered from `.mihani/skills/` and `.agents/skills/` (per project) and `~/.mihani/skills/` and `~/.agents/skills/` (globally). `.agents/skills` is where Claude Code / codex and most skill installers put them. The `description` field from each skill's YAML frontmatter is parsed (previously only the first line was read, which was the `---` fence and therefore useless), and the full `SKILL.md` path is passed to the model with an instruction to open it and follow it when a task matches.
- **Plain UI (ASCII) mode** — for terminals whose font can't render the rounded box corners or the animated braille spinner (they show up as `?`). Toggle **Plain UI (ASCII)** in `/settings`, or set `"plain_ui": true` in config, to switch to plain ASCII borders and spinner. Only Mihani's own chrome is affected; non-Latin text still needs a font with those glyphs.

### Fixed
- **`/update` didn't show the full changelog when you were already current.** It only fetched the detailed changelog when a *newer* release existed; otherwise it showed the sparse auto-generated GitHub release body (just a compare link). Now the full changelog for the version is always fetched from `CHANGELOG.md` and is shown in a scrollable panel (↑↓ / pgup / pgdn), with the source release link.

### Removed
- **"Reset usage window" from `/settings`** — the option and its handler are gone.

### Notes
- If Persian/Arabic (or the corners/spinner) still render as `?`, run Mihani in **Windows Terminal** with a Unicode font such as Cascadia Code or Noto Sans Mono (add a fallback font with Arabic/Persian coverage in the font settings), and keep the console in UTF-8 (`chcp 65001`). `plain_ui` fixes the corners/spinner but cannot substitute for a font that lacks the glyphs themselves.

## v0.2.18

### Added
- **In-app update check + self-update.** On startup Mihani checks GitHub for a newer release (a plain HTTPS call to `api.github.com` — no model call, zero tokens). When one exists, the home page and the header show a marker, and `/update` opens a panel with the full changelog for the new version ("what's new"), the source (the GitHub release), and one-key actions: `i` downloads the new binary and installs it over the current one (on Windows the swap happens automatically when you close the window), `o` opens the release on GitHub, `d` hides the notice for this session.
- **`/update` command** — manually re-check for a newer version and open the update panel.

### Changed
- **Mihani Cloud model lineup replaced.** Now ships `DeepSeek-V4-Pro` (default), `Qwen3.8-27B`, `step-3.7-flash`, `sensenova-6.8-flash-lite`, and `MiniMax-M3`. The previous `glm-5.2`, `glm-5.3`, `kat-coder-pro-v2.5`, and `mimo-v2.5` models are removed.
- **Mihani Pro trimmed to the Claude family.** `gpt-5.6-sol` and `grok-4-5` are removed; `claude-opus-5`, `claude-opus-4-8`, `claude-fable-5`, and `claude-sonnet-5` remain.

### Notes
- If your saved active model was one of the removed models, Mihani resets it to that provider's first model automatically on the next launch — nothing to fix by hand.
- This is the first release to include the update feature, so it will not yet notify users still on earlier versions (they do not have the checker yet). Install v0.2.18 once — via the installer script or manually — and every release after it is detected automatically in-app.

## v0.2.17

### Fixed
- **Reconnect counter continued across failure episodes.** After the AI kept working following a reconnect and the connection dropped again, the counter kept climbing (e.g. 8/10, 9/10) instead of restarting. It now counts consecutive failures since the provider last produced real output — after live progress the counter restarts from 1/10. The per-turn attempt cap of 10 is unchanged. (The optimistic "thinking" marker sent before every request does not count as progress; only streamed text/reasoning/tool calls do.)
- **Silent token usage spike after a failed turn.** Every reconnect retry re-sends the prompt, so a failed turn could burn tokens while the UI only showed a red error. The error block now states how many times the provider was retried, e.g. `(retried 9 times with growing delay - the provider kept failing, so token usage went up while reconnecting)`.

### Notes
- This release also ships all v0.2.16 fixes (message-menu/selection mouse deadlock, long-paste handling, native tools on Mihani Pro, token-limit continuation) — v0.2.16 was never published.

## v0.2.16

### Fixed
- **The AI "having no tools" on Mihani Pro.** The gateway now supports real OpenAI function calling (verified by probe: streamed `tool_calls` with `finish_reason: tool_calls`), so Mihani Pro and any seekai-host provider send native tools instead of the fragile text-based tool protocol. Opus models frequently refused the text protocol and answered in prose ("I can't write files here") — that failure mode is gone. Older configs' stale `native_tools: false` is upgraded automatically on load.
- **Turns dying without continuing when the reply hit the output token limit.** A response cut off mid tool-call (truncated JSON arguments) or an empty stream at `finish_reason: length` now continues the same turn with an in-conversation nudge to split work into smaller chunks (budget: 3 nudges per turn) instead of surfacing a dead error. Default max output tokens raised 8192 → 16384 so long single-file writes stop getting cut off.
- **Provider credit exhaustion was a silent-ish hard stop.** 402 / credit / balance / quota errors are now recognized and surfaced with the exact fix: reset the usage window in /settings, add a personal key, or switch provider. They are never retried.
- **Text selection deadlocked after clicking a message.** While the message menu was open, every mouse event was dropped — after one click the user could not drag-select any text until pressing esc. Clicking a menu item row now selects it, clicking anywhere else closes the menu, and a click outside the menu box closes it AND immediately arms a drag selection.
- **Long pastes were split and half-sent.** Bracketed paste (one clipboard block) is now inserted into the composer as one multiline message with a "pasted N lines" indicator and never auto-sent. For terminals without bracketed paste, a fast paste burst ending in Enter on a multiline composer keeps the newline instead of submitting the first half.

### Added
- **`web_search` tool** — web search results (title, URL, snippet) without any API key, so the agent can find sources and image URLs on its own.
- **`web_fetch` tool** — fetch any URL as readable text, or pass `save_to` to download raw bytes (images, assets) into the workspace, e.g. for a website's photos.
- **`glob` tool** — find files by pattern (`**/*.go`, `*.png`) with vendored directories skipped.
- **`bash` timeout parameter** — long-running commands (downloads, builds) can pass `timeout` up to 300s instead of being cut at 60s.

## v0.2.15

### Added
- **Live effort state while the model is reasoning.** The status line now shows `thinking · effort:off` (provider default) or `thinking · effort:high` etc. for every model that exposes levels — non-reasoning models show no effort state at all.
- **`ctrl+r` — quick effort toggle.** Cycles the active model through the levels it exposes (off → low → medium → high → off) without opening any menu; works while composing or mid-turn (applies from the next request onward), and refuses with a toast for models that have no effort levels. Documented in `/help`.

### Notes
- Effort support is detected from the model name family (same approach Claude Code and opencode take — OpenAI-compatible gateways expose no capability API). Effort levels are the real OpenAI `reasoning_effort` values; there is no "extra high" in the API, so the top level is `high`.

## v0.2.14

### Added
- **Automatic reconnect.** When a turn fails with a retriable provider error (network drop/timeout, HTTP 5xx, 429, 408), Mihani now retries with a growing backoff — 5s, 10s, 15s, then 30s and beyond — up to 10 attempts, showing progress in the status line like `reconnecting 3/10 · retry in 15s`. After the 10th failure the underlying error is shown in red. Non-retriable failures (bad key 401/403, bad request 400, user interrupt) fail immediately — a bad key is never retried ten times. Failed attempts are rolled back in history so the prompt is never sent twice.
- **`/effort` — per-model reasoning effort.** `/effort` opens a menu of the levels the active model actually exposes (`none / low / medium / high` for reasoning models, only `none` for plain models — no fake options); `/effort high` sets it directly. The level is stored per model, sent to the provider as `reasoning_effort` (omitted entirely when unset), and shown next to the model name in the header, e.g. `Mihani Pro · claude-opus-5 · effort:high`.

## v0.2.13

### Fixed
- **Provider and API key data loss with multiple windows open.** Every config save wrote the whole file from memory, so a stale instance (started before `/connect`, or a second open window) could silently delete recently added providers and their keys on its next save. Saves now merge: providers that exist on disk but not in memory are preserved; in-memory values win on conflict; migration-driven deletions still win.

## v0.2.12

### Fixed
- **Custom providers that answered with a web page instead of a model stream.** Base URLs pasted without the `/v1` suffix (e.g. `https://seekai.cc`) now get normalized for both model discovery and chat requests, so a bare domain no longer produces an instant silent "cancelled" turn.
- **API keys entered in `/connect` were lost on restart.** Keys now persist in the provider's `personal_key` field and are resolved by `Key()` after a save/reload cycle. They are also scrubbed from tool output like every other secret.
- **HTML responses are no longer swallowed.** If a provider answers `chat/completions` with 200 + `text/html` (gateway web app), the turn now fails with an explicit base-URL error instead of an empty reply.
- Up/down arrow keys navigate the `/` command palette (previously the keys were dropped into the text input and only Tab worked).
- Command palette: Enter no longer crashes when typing narrows the list under a stale highlight.
- Message menu readability, real revert semantics, and a click dead-zone for Windows Terminal's spurious 1-cell motion events.

### Added
- **`/refresh`** — re-fetches the model lists of all custom (user-added) providers, saves them, and reports per-provider results. Stale active models reset to the first fresh one.
- **Live local model discovery on startup.** When the active provider points at `localhost`/`127.0.0.1` (e.g. Ollama), the app pulls the models the server actually has instead of trusting a stored (possibly fake) list. A stopped server keeps the stored list.
- Visible todo list (`todo_write`) rendered as an in-place updating card.
- `ask_user` question menus with answer delivery back into the agent loop.
- `mihani-probe` diagnostic input probe and `MIHANI_DEBUG` mouse logging.

### Removed
- Legacy built-in providers `openai`, `openrouter`, and `anthropic` are dropped from saved configs on load; a selection pointing at one falls back to the Mihani Cloud built-in.

### Notes
- If a custom provider was added before this release, run `/connect` once more with the same name and key (old keys were not persisted), or `/refresh` afterwards to re-list models.
- Ollama lists only models that are actually pulled (`ollama pull <model>`); an empty local installation keeps its stored list rather than blanking out.

## v0.2.11
- Selection-first by default, home page = new season, `/seasons` for past work.
