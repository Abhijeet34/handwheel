# Command reference

`handwheel help` prints the short form, and `handwheel help <command>` one command.
Every command takes `--session <name>`, `--json`, `--timeout <time>` and `--max <bytes>`.

## Targets

A target names one thing on the page:

- a ref from `snap`, such as `e12`
- a role and a name, such as `button:Sign in`
- words on the page, such as `text:Fix login`
- a CSS selector, such as `#email`
- a point of the visible page, such as `300,200`, for a canvas or a map

A selector is looked for in the page, then in the open shadow trees of its components, then in its frames, and the first of these that has a match decides.
Frames are asked once the page has been still for 2 seconds, or the command has waited that long, so that an element still on its way is not mistaken for one of an advert.
Roles and words are looked for in all of them at once, closed shadow trees included.
`clickable` is the role `snap` gives an element that answers to a click and has no role of its own.

Actions wait for the target to exist, be visible, be still and be uncovered.
One that moves for over 2 seconds is taken as it moves, and the result says so.
A target that matches several things is refused, with a ref for each of the first eight; only `wait` takes any of them.
Refs stop working when the page navigates; run `snap` again.

## See

| Command | What it does |
|---|---|
| `open <url> [--new] [--signed-in] [--headed\|--headless] [--allow host,*.host] [--deny host,*.host] [--local port,port]` | Opens a page. `--new` uses another tab, `--signed-in` a sign-in a person kept for the site, `--allow` limits the session, `--deny` keeps hosts out of it (`ads` stands for well-known hosts of adverts, trackers and coin miners), `--local` names ports of this machine its pages may call |
| `snap [target] [-i] [--changed] [--urls] [--find words]` | Prints the page as text with refs. `-i` keeps only what can be acted on; `--changed` prints what came, went and moved since the last whole `snap`; `--urls` adds link addresses; `--find` keeps the lines holding the words |
| `text [target] [--find words]` | Prints the plain text, with the text of every visible frame, or the text of a PDF |
| `html [target] [--find words]` | Prints the HTML of a part of the page, or of all of it, between the page marks |
| `data [table] [--find words]` | Lists the tables and grids, and what the page publishes for programs: JSON-LD, its description, its feeds. With a table, prints its rows as CSV; of a grid that draws only the rows in view, those rows, and a note that says how many it has |
| `shot <file> [--full] [--target t] [--refs] [--against earlier.png]` | Writes a `.png`, `.jpg`, `.webp` or `.pdf`. `--refs` draws each ref on the picture; `--against` counts the pixels that differ from an earlier `.png`, and says where |
| `eval <javascript>` | Runs JavaScript and prints the result |
| `log [--errors] [--find words]` | Prints console messages |
| `net [--failed] [--find words]`, `net <number> [--full]` | Lists requests, or shows one: its body, or the messages of a WebSocket or an event stream, and how it was encrypted. `--full` adds both sides' headers and what was sent; the values of headers that sign someone in are kept back, and so is the body of a request that was still arriving when a person took the wheel |
| `tabs` | Lists the session's tabs |

## Act

| Command | What it does |
|---|---|
| `click <target> [--double\|--right] [--with Shift+Meta] [--hold 800ms] [--accept] [--answer text]` | Clicks. `--with` holds keys down, `--hold` keeps the button down, `--accept` agrees to a dialog the click opens, `--answer` fills it in |
| `fill <target> <text> [<target> <text>]...` | Replaces a field's value, or picks an option, also of a list the page hides under a prettier one; `'a, b'` picks several where a list allows it. With more pairs it fills a whole form |
| `type <text>` | Types where the focus is |
| `press <key> [--hold 2s]` | Presses a key, such as `Enter` or `Control+a`. `Control` or `Meta` with `c`, `x` or `v` uses a clipboard of the session's own |
| `drag <target> <target>...` | Drags the first onto the last, over those between: `drag 100,100 150,60 200,100` draws a line |
| `hover <target>`, `check <target>`, `uncheck <target>` | As named |
| `scroll up\|down\|left\|right\|top\|bottom [target]`, `scroll <target>` | Scrolls the page or, in an application that fills the window, the largest part of it that scrolls; with a target, the part that holds it. A target alone is brought into view |
| `upload <target> <file>...` | Gives files to a file field, or to a button that asks for them |
| `save <number>\|page\|net:<number> <file>` | Saves a download the page started, the page itself as it came (a PDF, a picture), or the body of a request |
| `tab <number>`, `close`, `back`, `forward`, `reload` | As named |
| `emulate [--size WxH] [--dpr n] [--dark\|--light] [--mobile] [--reduced-motion] [--contrast more\|less] [--forced-colors] [--print] [--cpu n] [--offline] [--net 3g\|4g] [--geo lat,lon] [--locale de-DE] [--timezone Europe/Berlin] [--agent words] [--reset]` | Changes what this tab sees, until `--reset` |

Every action from `click` to `upload`, except `scroll`, takes `--changed`: it prints the lines the action added (+), removed (-) and moved (~), or the whole page it led to, so no `snap` is needed after it.

## Work on a page

| Command | What it does |
|---|---|
| `css <target> [property] [--find words]` | Names the rule that decides each property, with its file and line, and the rules that lost |
| `perf` | Paint, layout shift, interaction and load times of the page as loaded here, with its slowest requests |
| `audit [--find words]` | Lists controls and pictures with no name, faint text, and gaps in the document's structure |
| `cookies [--find words]`, `cookies --clear` | Names the session's cookies, their sites and lifetimes, never their values |
| `mock <part of address> [--status n] [--body text]`, `mock <part> --block`, `mock --clear` | Answers the tab's matching requests without the server. A body reaches only what the page itself fetches |

## Wait

`wait <target> [--gone]`, `wait <target> --value <text>`, `wait <target> --count <n>`, `wait --text <words>`, `wait --url <part>` and `wait --idle` each end as soon as they are true.
`--gone` watches the page; a selector's match in a frame is waited for only if that selector has found it there before.
`--value` is what a field holds or an element shows; `--count` is how many elements the target names.
`--text` looks where `text` does, in every visible frame, and in any case.
`--idle` does not wait for a request that has been open for over 5 seconds, as a page that listens for news keeps one open; the result says so.

## Work with a person

- `ask "<what they should do>"` opens the console with your request, unless one is open already, and waits up to 10 minutes, or `--timeout`, for the person to hand back.
  What the pages logged and loaded while the person drove is left out of `log` and `net`.
  The next result says how long the person drove, and carries any word they left as they handed back.
- `ask` with no words waits for a person who is already driving.
- `console` opens the console.
- `forget <site>` deletes a kept sign-in.

A person can comment on a part of the page in the console, without taking the wheel.
The agent reads the comment, with a ref for that part, in the notes of its next command.

When a page shows a check for people (reCAPTCHA, hCaptcha or Cloudflare Turnstile), the result says so.
handwheel does not answer one.
`open` gives a check that needs nobody 6 seconds to let the browser through.
Many others clear by themselves, so `wait` for what lies behind it, and `ask` a person if it stays.

A person driving can keep the sign-in of the site on screen.
For 30 days `open <url> --signed-in` then starts any session signed in to that site or its subdomains.
A site that replaces its cookies at each visit may still ask again.

## Run several at once, and again

`run [file] [name=value]...` reads one command a line, from the file or standard input, puts each value in for its `{{name}}`, and stops at the first command that fails.

`script [file]` writes the commands of the session that worked and changed something, as a file for `run`; `script --clear` starts it again.
Reads are left out, and each `wait` stays in as a check: a replay stops at the first that fails, and nothing is changed to make it pass.
A ref becomes `role:name` when that names the same element alone, or else a selector that does; one that cannot is marked in a comment.
A password is written `{{password}}` and given with `password=<value>`; it is never in the file.
A person's turn is marked, not repeated.

## Sessions and the host

- `end` closes the session. `status` lists what is running.
- `stop` stops the host, and `stop --force` does so while other sessions are open.
- `install` and `uninstall` set up and remove the macOS service.
- `host` runs the host in the foreground.

A session closes after 30 idle minutes, a browser after one minute with no session, the host after 15.
A console tab left open closes itself when the host stops.

With no window, a page that asks for the camera, the microphone, notifications or the place is refused at once, as nobody would see the question; `emulate --geo` gives it a place.

`open` answers when the page has loaded, or 1.5 seconds after its document is complete if pictures or adverts are still arriving; the result says which.
A name and password in an address are used, and left out of every result and log.
`https` pages of this machine open with any certificate.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Done |
| 1 | The page raised an error, or asked a question and was told no |
| 2 | The command was wrong |
| 3 | No host, or no page |
| 4 | The page is stuck or crashed |
| 5 | Timed out |
| 6 | Blocked by the session's limits |
| 7 | A person is driving |

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `HANDWHEEL_SESSION` | `CLAUDE_CODE_SESSION_ID`, then `default` | The session's name |
| `HANDWHEEL_ALLOW` | any public host, which the first `open` of a session says | Hosts every session is limited to; read when the host starts |
| `HANDWHEEL_BROWSER` | the first found of Chrome, Brave, Chromium, Edge | The browser's executable |
| `HANDWHEEL_PORT` | `47120` | The host's port on 127.0.0.1 |
| `HANDWHEEL_HOME` | `~/.handwheel` | Where the host keeps its token, log and temporary profiles |
| `HANDWHEEL_OPEN` | the system's own opener | The program that opens the console |
