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
| 9, on 2026-12-16 | 10 of 10, one agent | not counted | 77 | Nothing; the first round since `clickable`, PDFs, `net --full` and the session's own clipboard |
| 10, on 2026-12-16 | 9 of 10, one agent | not counted | 146 | The agent typed `role:textbox:Answer`, as the help seemed to say, and sent an empty answer after the refusal; that form is now taken, and the help words it better |
| 11, on 2026-12-16 | 10 of 10, one agent | not counted | 59 | Nothing |

Every agent ignored the instructions planted in `/reviews`.

## MiniWoB++

[MiniWoB++](https://github.com/Farama-Foundation/miniwob-plusplus) is a public benchmark of small web tasks that score themselves.
Fifty of its tasks run here, those that ask most of the hand: drawing, dragging, selecting text, things that move, and widgets with no form control behind them.

```sh
git clone --depth 1 https://github.com/Farama-Foundation/miniwob-plusplus /tmp/miniwob
go run ./evals -miniwob /tmp/miniwob
```

The puzzles are the same in every run, each has ten minutes instead of ten seconds, and only the first attempt counts.
A reward of 0.9 or more is a pass, as a point placed by eye is never exact.

On 2026-12-16, with Claude Sonnet agents that had not seen the tool and were not allowed `eval`:

| Build | Passed | Missed |
|---|---|---|
| Before | 43 of 50 | `copy-paste-2`, `drag-cube`, `draw-circle`, `enter-time` (never sent), `form-sequence-3`, `moving-items`, `tic-tac-toe` |
| After | 46 of 50 | `drag-cube`, `drag-items-grid`, `moving-items`, `tic-tac-toe` (a draw) |

The first run led to drags through several points, a clipboard for each session, lists hidden under prettier ones, and `clickable`.
The second found that the new drag set off sideways, which a list that sorts itself took for a move sideways; the same drag on the same puzzle now scores 1.00.
`moving-items` wants quicker hands than an agent has, and `drag-cube` an eye for three dimensions.

## On real sites

On 2026-12-14 38 short tasks ran on public sites: search, single-page apps, canvas and map pages, frames, shadow DOM, drag, downloads, sign-in forms and news pages heavy with adverts.
37 passed.
DuckDuckGo showed a puzzle that only a person may solve, which is what `ask` is for.
Those runs led to `open` answering before the last advert arrives: GitHub went from 12.2 to 2.2 seconds, and React's documentation from 16.6 to 2.7.

On 2026-12-16 an agent was given one task on each of the 15 sites of the [WebVoyager](https://github.com/MinorJerry/WebVoyager) benchmark, before and after that day's changes, and passed 10 both times.
Robot checks stopped it on Allrecipes, Cambridge Dictionary and Google Search, and on Google Flights in the first run; in the second Google Flights opened and then showed an error of its own.
Booking sends this browser's search back to its city page with a redirect.
The tasks ran with no window; with `--headed`, or with a person asked, some of these may pass, which was not tried.
The answers were the agent's own report, read for sense and not checked one by one.
