# AgentsMD

A macOS app for the one file every coding agent reads: `AGENTS.md`.

You keep writing in your own words, in your own language. AgentsMD organizes
that text into the document agents actually read — translated, de-duplicated,
compressed to the rules that matter — while your original stays untouched.

It keeps two scopes: your global `~/.agents/AGENTS.md`, and one document per
project in `<repo>/.agents/AGENTS.md`.

![AgentsMD: the source file on the left, the organized document on the right](docs/screenshot.png)

## Why

`AGENTS.md` is a prompt file that grows by accretion: repeated rules, three
ways of saying "be concise", a paragraph of history nobody needs, mixed
languages. It is read by every agent on every task, so every redundant line
costs attention forever.

AgentsMD treats the file like a hosts file manager treats `hosts`: the raw text
is yours and is never rewritten, and what lands in `AGENTS.md` is generated
from it.

## Features

- **Two panes, one document.** The left pane is always your source file, fully
  editable. The right pane is the result agents read, always in full. Picking a
  section marks it in both.
- **Modules from headings.** Every `##` heading becomes a module with its own
  switch. Turning one off removes it from `AGENTS.md` without touching your
  text.
- **Three rewrites, on by default.** Translate prose to English, strip filler
  and repetition, merge duplicate or conflicting rules. Paths, commands, code
  spans and URLs are preserved verbatim.
- **Headings translated too.** A Chinese section publishes as an English one in
  `AGENTS.md`, while the sidebar keeps the name you wrote.
- **Only what changed is re-sent.** Each rewrite records the hash of the text it
  came from. Editing one section never rewords the others, and a restart spends
  no model calls on unchanged text.
- **Waits for you.** Rewrites are debounced and never repaint the editor, so
  typing — including IME composition — is never interrupted. A rewrite landing
  mid-sentence does not move your cursor.
- **Your file survives.** Writes are atomic with a verified read-back, every
  write backs up the previous version first, and the raw file has a mirror that
  restores it after a crash.
- **Global and project documents.** Switch with the path button in the title
  bar or open a folder with `⌘O` (or `agentsmd ~/code/app`). A project keeps its
  text and decisions in the repository, so a teammate who clones it publishes
  the same document without spending a model call.
- **What the agent will see.** A project's preview merges the global document
  with the project's own, in the order an agent reads them.
- **Never fights git.** A project's `AGENTS.md` is committed, so a branch
  switch or a teammate's commit makes the app stop instead of overwriting it.
  Sections edited on both sides are offered side by side.

## How it works

```
~/.agents/AGENTS.raw.md   your text, written by you, never rewritten by the app
~/.agents/AGENTS.md       the generated document agents read
```

Every keystroke is saved to `AGENTS.raw.md`. The app parses it into modules,
asks the configured model for each module that changed, and composes
`AGENTS.md` from the rewrites of the enabled modules.

A project uses the same two files in its own repository, plus a record of the
decisions the team shares:

```
<repo>/AGENTS.md                              committed, what agents in this repo read
<repo>/.agents/configs/agentsmd/source.md     committed, your own words
<repo>/.agents/configs/agentsmd/state.json    committed, the switches and options
```

The document sits at the repository root because that is where the format is
defined and where every tool looks. A repository that already has one is adopted
as it is: opening the project edits that file and never creates a second one
beside it. A repository that keeps its document in `.agents/` keeps it there.

`source.md` is deliberately not named `AGENTS.md`: agents look for that exact
name, and a draft must never be read as instructions.

Rewrites, backups and crash mirrors stay on this machine, in
`~/Library/Application Support/AgentsMD/`, one folder per project. Projects are
identified by their git `origin` URL, so moving or re-cloning a checkout keeps
its history.

## The model gateway

AgentsMD talks to a local OpenAI-compatible gateway and holds no cloud
credentials of its own:

```
base URL   http://127.0.0.1:3425/v1, or MAGPIE_BASE_URL
API key    MAGPIE_API_KEY, sent as a bearer token when it is set
```

Pick a model in Settings. The app uses exactly that model for every request and
reports the reason when a request fails; it never switches models behind your
back.

Anything that speaks the OpenAI chat API works. Set `MAGPIE_BASE_URL` and
`MAGPIE_API_KEY`, or change the base URL in Settings.

## Install

Download the latest `.dmg` from
[Releases](https://github.com/iwangjie/agentsmd/releases), open it, and drag
AgentsMD into Applications.

The build is unsigned, so the first launch needs
**System Settings → Privacy & Security → Open Anyway**.

Requires macOS 12 or later on Apple silicon.

## Build from source

Prerequisites: Go 1.27+, [Bun](https://bun.sh), and Xcode command line tools.

```bash
git clone https://github.com/iwangjie/agentsmd.git
cd agentsmd
bun install
bun run dev          # dev window with hot reload
```

```bash
bun run build        # build/darwin-<arch>/AgentsMD.app and .dmg
```

```bash
bun run typecheck    # TypeScript
go test ./internal/...   # Go
bun run generate     # regenerate the typed Go↔TS bindings
```

## Project layout

```
main.go                 app window, menu, single-instance lock
internal/desk/          the service the UI calls: scopes, parse, compile, persist
internal/desk/doc.go    one document: its text, switches, rewrites and conflicts
internal/prompt/        markdown parsing, composition, rewrite instructions
internal/project/       repository root, stable project identity
internal/engine/        OpenAI-compatible chat client
internal/store/         atomic files, backups, rewrite cache, app state, manifest
src/main.ts             the whole UI: two panes, sidebar, scope switcher, settings
src/render.ts           markdown rendering and source highlighting
src/style.css           light and dark themes
```

Built with [mygo](https://github.com/egoist/mygo) — a Go app with a native
webview and typed Go↔TypeScript IPC.

## Contributing

Issues and pull requests are welcome. Before opening a PR:

```bash
bun run typecheck && go vet ./... && go test ./internal/...
```

Keep the source file sacred: anything that rewrites `AGENTS.raw.md` or a
project's `source.md` is a bug. And keep the app out of the way of git: a
project's files belong to the team, so a write the app did not originate is
never overwritten silently.

## License

[MIT](LICENSE)
