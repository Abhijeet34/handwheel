# handwheel

One Go binary that is three things: a thin client (`main.go`), a host that owns the browsers (`host.go`), and the console the host serves (`ui/`).
The client may run in a sandbox; the host must not.
`docs/explanation/design.md` holds the purpose, goals and principles; `docs/explanation/threat-model.md` says what must hold against whom.

- `verbs.go`: the command table, and every command.
- `session.go`: one agent's browser context, its tabs, and who is driving.
- `snap.go`: the page as text, refs, and finding a target.
- `act.go`: clicking, filling, emulating, screenshots.
- `proxy.go`: which hosts a session may reach.
- `debug.go`: mocks, cookies, timings and the audit. `signin.go`: the sign-ins a person keeps.
- `browser.go`, `tab.go`, `cdp.go`: the process, the page, the wire.

## Build

```sh
go build -trimpath -o handwheel .
```

`./dist.sh v0.1.0` builds the release archives into `dist/`.
A pushed tag such as `v0.1.0` does the same in CI and leaves a draft release for a person to publish.
Before a tag, `gh workflow run ci.yml` runs the tests ten times on each system; one failure is a defect to fix, not a run to repeat.

## Test

```sh
gofmt -l . && go vet ./... && go test ./...
```

It takes about 60 seconds and needs Chrome, Brave, Chromium or Edge.
A browser cannot start inside most agent sandboxes, so run the tests outside one.
Run `go test -race ./...` after touching anything two goroutines share.
Run `go test -run - -bench .` before and after a change meant to make it faster.
After changing what an agent reads (help, errors, `snap`), run the [evals](evals/README.md).

## Rules a change is held to

- Standard library only, so there is nothing to audit but this repository.
- Text a page wrote is printed only between the page marks or inside quotes. An agent reads the rest as the tool's own words.
- Nothing the agent can run widens its own network limit. Only a person does, in the console.
- The client reads and writes the agent's files, never the host: the host has more rights than the agent that calls it.
- A ref is never reused and an ambiguous target is refused, so a stale command cannot act on the wrong thing.
- A test drives the real binary against a real browser. A fake browser would prove the fake.
- `ui/hw/` is a copy of the Halderworks design system. Change it there, not here; the console's own values are in `ui/app.css`.
