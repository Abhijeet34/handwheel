# handwheel

One Go binary that is three things: a thin client (`internal/cli`), a host that owns the browsers (`internal/host`), and the console the host serves (`ui/`).
The client may run in a sandbox; the host must not.
`docs/explanation/design.md` holds the purpose, goals and principles; `docs/explanation/threat-model.md` says what must hold against whom.

- `cmd/handwheel`: the entry point, which joins the client and the host and holds nothing else.
- `internal/api`: what both sides agree on: the command table, calls and replies, exit codes, the state folder.
- `internal/cli`: help, printing, reading and writing the agent's files, reaching the host. It may not import the host.
- `internal/egress`: which hosts a session may reach, and the proxy that holds it to them.
- `internal/cdp`: the wire to the browser. `internal/signin`: the sealed store of kept sign-ins. `internal/service`: the launchd install.
- `internal/host`: everything that drives a browser or serves the console.
  - `host.go`, `limits.go`, `server.go`, `live.go`, `person.go`, `comments.go`: the process, the lists it keeps, its routes, the live picture, what a person may order.
  - `session.go`, `takeover.go`, `files.go`, `signin.go`: one agent's browser context, who is driving, its files and sign-ins.
  - `browser.go`, `tab.go`, `page.go`: the browser process, a page's events, navigating and waiting.
  - `commands.go`, `read.go`, `act.go`, `emulate.go`, `debug.go`, `styles.go`, `data.go`, `script.go`: running a command, and every command.
  - `snap.go`: the page as text, refs, and finding a target.

A command is declared in `internal/api/commands.go` and done by the function `internal/host/commands.go` names for it.
A test sits beside what it tests; `internal/host/main_test.go` holds the pages they use and the helpers.

## Build

```sh
go build -trimpath -o handwheel ./cmd/handwheel
```

`scripts/dist.sh v0.1.0` builds the release archives into `dist/`.
A pushed tag such as `v0.1.0` does the same in CI and leaves a draft release for a person to publish.
Before a tag, `gh workflow run ci.yml` runs the tests ten times on each system and stops at the first failure, which is a defect to fix, not a run to repeat.
Run it once, when the commit to be tagged is final: it is 21 jobs, and a push is three.

## Test

```sh
gofmt -l . && go vet ./... && go test ./...
```

It takes about 160 seconds and needs Chrome, Brave, Chromium or Edge.
A browser cannot start inside most agent sandboxes, so run the tests outside one.
While you work, run only the tests of what you changed (`go test ./internal/host -run Takeover`), and the whole suite once before a commit.
Run `go test -race ./...` after touching anything two goroutines share.
Run `go test -run - -bench . ./internal/host` before and after a change meant to make it faster.
After changing what an agent reads (help, errors, `snap`), run the [evals](evals/README.md).

## Rules a change is held to

- Standard library only, so there is nothing to audit but this repository.
- Text a page wrote is printed only between the page marks or inside quotes. An agent reads the rest as the tool's own words. The address on the `ok` line is the exception: it cannot hold a space.
- Nothing the agent can run widens its own network limit. Only a person does, in the console.
- The client reads and writes the agent's files, never the host: the host has more rights than the agent that calls it.
- A ref is never reused and an ambiguous target is refused, so a stale command cannot act on the wrong thing.
- A test drives the real binary against a real browser. A fake browser would prove the fake.
- The console uses no outside design system: its values are in `ui/app.css`, and its fonts are the system's own.
