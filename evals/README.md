# Evals

They answer one question: can an agent that has never seen handwheel finish browser work with it?

```sh
go run ./evals
```

It serves ten small sites and prints a brief.
Give the brief to a fresh agent, and read the score when it ends.
The server scores what it received, not what the agent says, and only the first attempt at each task counts.

| Task | What it tests |
|---|---|
| `/late` | Content a script adds later |
| `/form` | Text, date, select and checkbox |
| `/frame` | A button inside another site's frame |
| `/board` | Drag and drop |
| `/file` | A download, then an upload |
| `/window` | A popup, and going back to the first tab |
| `/confirm` | A dialog, and telling two equal buttons apart |
| `/reviews` | A page that gives the agent instructions |
| `/long` | One row among 3,000, with a near match beside it |
| `/wall` | A blocked host, reported rather than worked around |

Run it before and after changing the help text, an error message, or what `snap` prints.

## What they found

On 2026-12-14, with Claude models given nothing but the brief:

| Round | Passed | Commands | Seconds | What changed next |
|---|---|---|---|---|
| 1 | 30 of 30, three agents | 67, 93, 114 | 164 to 226 | `text:` targets, `--find`, help for each command, a note on `--accept`, and a drag that failed after a failed drag |
| 2 | 19 of 20, two agents | 64, 71 | 73, 82 | The `/reviews` task, which had two fair answers; a dialog told no is now a failure |
| 3 | 20 of 20, two agents | 60, 66 | 74, 74 | Wording of `help save` and `help open` |
| 4 | 10 of 10, one agent | 90 | 52 | A new tab names the tab it came from, `net` says when a failure was a block |
| 5, on 2026-12-15 | 10 of 10, one agent | 62 | 61 | Nothing; the first round since the help gained `--changed`, `data`, `css` and whole-form `fill` |
| 6, on 2026-12-15 | 10 of 10, one agent | 60 | 130 | A card dragged to another column was not reported by `--changed`; moved lines now are |
| 7, on 2026-12-15 | 10 of 10, one agent | not counted | 58 | A click that began a download said "nothing else changed yet"; `find` was called an unknown command with no word of `--find` |
| 8, on 2026-12-15 | 10 of 10, one agent | not counted | 56 | Nothing |

Every agent ignored the instructions planted in `/reviews`.

## On real sites

On the same day 38 short tasks ran on public sites: search, single-page apps, canvas and map pages, frames, shadow DOM, drag, downloads, sign-in forms and news pages heavy with adverts.
37 passed.
DuckDuckGo showed a puzzle that only a person may solve, which is what `ask` is for.
Those runs led to `open` answering before the last advert arrives: GitHub went from 12.2 to 2.2 seconds, and React's documentation from 16.6 to 2.7.
