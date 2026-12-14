# Purpose and design

handwheel exists so that a coding agent can use a real browser without being trusted with yours.
It owns three things: the commands an agent types (`internal/api`, `internal/cli`), the host that runs the browsers (`internal/host`), and the console where a person takes over (`ui/`).

I built it because the tools I had each failed in one of two ways.
A browser extension drives your own signed-in browser, and stops working when it disconnects.
A shared browser with a debugging port lets every program on the machine in, and one stuck tab held up every agent for 10 seconds.

## Goals

Each goal has a check that fails when it is missed.

| Goal | Check |
|---|---|
| An agent finishes real browser work from `handwheel help` alone | `go run ./evals` scores ten tasks by what reached the server |
| A page cannot take over: not the agent, the network, or another session | The egress, marking and takeover tests in `internal/host` and `internal/egress` |
| A person can tell who is driving, and change it in one action | The takeover tests, and the review recorded in [the console's design](console-design.md) |
| Cheap to use | `go test -bench . ./internal/host` times the common commands; a reply stops at 24,000 bytes unless asked for more |
| Nothing to audit but this repository | `go.mod` requires nothing |

## Not goals

- Driving your everyday browser, or reading its sign-ins.
- Crawling at scale, or getting past bot checks and paywalls. A site puts them there on purpose; handwheel names the check and hands the page to a person.
- Replacing a test framework: there are no assertions, retries or reports.
- A protocol server. A command line works in every agent that has a shell, and costs no context until it is used.

## Principles

1. **The agent may be fooled, so the limits are kept where it cannot reach them.** The network list is in the host's proxy, and only a person widens it.
2. **One hand on the wheel.** The agent or the person drives, never both.
3. **Refuse rather than guess.** An old ref or a target that matches twice is an error, because a click on the wrong button cannot be taken back.
4. **A page's words are marked as a page's words.** Everything else in a reply is the tool speaking.
5. **Say what to do next.** An error names the command that gets past it, since its reader is usually an agent.
6. **Fail closed.** A host that cannot be checked is not reached, and a process outside a session has no network.
7. **Leave nothing behind.** Profiles, downloads and sign-ins go when a session ends, unless you keep a sign-in; browsers, the host and the console tab close when idle.

## How a command runs

```text
agent's sandbox            |  outside it
handwheel click 'button:Go' -> host -> session -> browser
        ^                  |    |        its own cookies
        +-- reply, exit code    |        its own proxy -> allowed hosts
                           |    +-> console -> you
```

The client sends the words it was given to the host, over 127.0.0.1 with a secret token.
The host finds the session by name, takes its turn, and waits for the target to be visible, still and uncovered.
It acts, waits for what the action started, and answers with the page's address, any notes, and an exit code.
The browser is controlled through a pipe that only the host holds.

## What I tried first

- **Playwright in Python** worked, and spent about 400 ms of every command starting up. The same check took 504 ms there, 105 ms in Node and 16 ms in Go.
- **One debugging port shared by all agents** was simple. Any local program could attach to it, and the agents shared their cookies.
- **Allowing the whole of `localhost`** seemed harmless. Through a proxy, though, the browser stops guarding local services from public pages, so a page could have reached every development server. An agent now names each port.

## Known limits

- The evals run on sites made for them. They show that the commands can be used, not that every site works.
- Snapshots come from the accessibility tree, so an unlabelled control shows only as its role.
- The console shows the live page as a picture. A screen reader can operate the console, but cannot read the page through it.
- Some sites send an empty page or a robot check to a browser with no window. handwheel does not disguise it; `--headed` or a person gets past some of them.
- There is no video, no trace file and no heap inspection.
- Taking the wheel opens the pages again in new tabs if the agent ran a script of its own. An unsent form, the Back button and what a site keeps for one tab alone are lost.
- [The threat model](threat-model.md) lists the limits that matter to security.
