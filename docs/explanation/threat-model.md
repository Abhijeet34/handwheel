# Threat model

handwheel gives a coding agent a real browser.
The agent reads pages strangers wrote, and it can be talked into things, so the design assumes that sooner or later it will be.
This page says what handwheel defends, against whom, and where it stops.
The code it describes is `internal/egress` and `internal/host`.

## What is defended

- Your everyday browser and the accounts signed in to it.
- Your private network, and the services listening on your own machine.
- Files the agent's sandbox keeps from it.
- One agent's session from another's, by accident. They are told apart by name, and names are not secrets.
- Your decisions: what an agent may reach, and who is driving.

## Who is assumed hostile

- **A page.** It controls its scripts, its text, its redirects, its popups and its downloads.
- **An agent following a page's instructions.** It can run any handwheel command.
- **Another website open in your own browser.** It can send requests to ports on your machine.

## What holds, and how

| Threat | What stops it |
|---|---|
| A page reaches a host outside the session's list | Each session has its own proxy; the browser is given no other way out, and traffic outside a session goes to a closed port |
| A page leaks data over WebRTC, which ignores an HTTP proxy | The browser is started so that WebRTC may not send UDP around the proxy |
| A name resolves to a public address, then a private one | The proxy dials the address it checked, and does not look the name up again |
| A page probes your dev servers | Only ports the agent opened or named with `--local` answer, or any if `localhost` is on the list |
| A page or agent drives another browser through its debugging port | handwheel's browser has no debugging port, and ports 9222, 9229 and 9333 are refused on this machine |
| The agent widens its own limit | A list is set once; it outlives `end` and the host itself, until a day after its last use. It never goes past `HANDWHEEL_ALLOW`. A wider one is refused with exit 6, and a narrower one ends the connections already open |
| A public name leads to this machine or its network | The machine's own addresses, and the networks it sits on, count as private. With IPv6 they are public addresses |
| A page writes text that looks like the tool's | Page text sits between marks made new for each reply, or in quotes; control characters and look-alike marks are removed |
| A page hides instructions in characters nobody sees | Unicode tags, the extra variation selectors and marks that turn the direction of text are left out of every reply. The joiners that real scripts and emoji need stay |
| The agent uses handwheel to read a file its sandbox denies | `file:` pages are refused, and uploads and saves are read and written by the client, with the agent's own rights |
| A website calls the host | Every request needs a secret token or cookie, a known `Host`, and for the console a header a form cannot send |
| Another program takes the host's port and waits for an agent's commands | The client sends nothing until the host has proved, by answering a challenge, that it holds the same token |
| The agent opens the console as if it were you | The host opens it itself, with a key that works once and is never printed; a key that arrives twice signs every console out |
| The agent sees what you type or where you are | While you drive its commands are refused, a command caught halfway returns nothing from the page, even one that finished, the pages' events from your turn are all handled and dropped before the agent's next command, your downloads are not kept, and addresses, titles, notes and the time of each key are kept from it. What the pages logged and loaded meanwhile is not handed over afterwards |
| The agent leaves a script behind to listen | If it ran any in the session, taking the wheel closes every tab, removes background workers, and opens the pages again in new tabs before your first key reaches one |
| A frame claims the keyboard | Where the focus is gets asked outside the page's own scripts |
| A page asks you something while you drive | Its question is shown to you and waits for your answer; the agent cannot answer it |
| Someone reads a kept sign-in from the disk | It is sealed with AES-256, and the key is in the macOS login keychain, which an agent's sandbox keeps closed |
| An agent keeps a sign-in without you | Only the console can keep one, and only while you drive |
| An agent's made-up answer (`mock`) outlives its tab | It can answer only what a page fetches, never a document or a script, and it counts as a script the agent ran |
| A page swaps the host you are about to allow | Allow carries the reason you were shown, and is refused if it has changed |
| A comment of yours lends a page your voice | Your words and the page's own name for the part are quoted apart, the tag is kept to the letters a tag has, and the part is named by its ref |
| A script keeps a password | A password typed or filled is written as `{{password}}`, and an address's sign-in is left out |
| The agent stops the host under you | `stop` is refused while a person drives |
| A page or agent fills memory or disk | Uploads are read one at a time, a session holds at most 1 GB of files, and notes, logs and blocked hosts are capped |

## Against a quantum computer

The risk today is a recording: traffic captured now and decrypted years later.

- **Pages.** The browser makes every TLS connection itself, end to end, and the proxy passes it through. Current Chromium offers the X25519MLKEM768 key exchange, which resists this; a test fails if the browser stops offering it. A site has to support it too, and `handwheel net <number>` says what was agreed.
- **handwheel's own secrets** are 256 random bits each, compared and never used with public-key cryptography, and they never leave the machine. The best known quantum search still leaves 128 bits of work.
- **What is not covered.** Certificates on the web are still signed with classical algorithms. Forging one needs a quantum computer at the time of the attack, not a recording, and only browsers and certificate authorities can change it. A plain `http` page has no protection at all.

## Known limits

- **An open session is open.** Without `--allow` a session reaches any public host, so an agent that has been talked round can send out whatever it has read. Set `HANDWHEEL_ALLOW` when you install the host to limit every session.
- **A per-session limit belongs to its name.** An agent that picks another `--session` name starts without it; only `HANDWHEEL_ALLOW` covers them all.
- **After you hand back, the agent holds what you signed in to** until the session ends. That is the purpose of signing in, and the risk of it.
- **A kept sign-in serves every agent on this machine** for 30 days, so keep one only for an account you would hand to any of them. The console lists them and forgets them. If the agent changed what a site stored before you signed in, that is kept too.
- **A password you type and leave in its field** can be read by the agent after you hand back, as it must be able to submit what you typed. Submit the form before you hand back.
- **Any program on this machine can use a session's proxy** while the session is open, and reach what the session may reach. Chromium takes a proxy's password only by having every request stopped and asked about.
- **`--deny` is a convenience, not a limit.** The list behind `ads` is short, and an advert served from the page's own host passes.
- **With `--headed`, pages share your clipboard:** a Copy button in one replaces what you had copied. Without a window the browser has a clipboard of its own.
  What an agent copies and pastes with `press` stays in its session, with or without a window.
- **A program running as you, outside a sandbox,** can read the host's token from `~/.handwheel` and ask the keychain for the sign-in key, as it can read your browser's own files.
  If `handwheel install` was not run, or such a program undoes it, the next host also takes its settings from that program: `HANDWHEEL_ALLOW`, and `HANDWHEEL_OPEN`, which is given the console's key.
- **An agent that controls your desktop or your everyday browser** can press the console's buttons.
- **One agent can open every session slot,** 32 of them, and so keep others waiting until they go idle.
- **A site can still work against you** if the agent changed something on it that the site itself plays back, such as a saved script on a page it controls.
- **The browser's own sandbox is trusted.** A browser exploit is out of reach of this design; keep the browser up to date.
- **An allowed host can pass data on.** The list says which hosts are reached, not what is sent to them.

## Reports in scope

A path through this repository's code that breaks a row of the table above.
The known limits are not vulnerabilities, though a way to remove one is welcome as an issue.
