# Console design

## Brief

- Audience: one person running several coding agents on one Mac, glancing over from other work.
- The one job: say who is driving each browser, and let the person take over or decide in one step.
- Constraints: static files on loopback, no build, no dependency, a `default-src 'self'` policy, no outside design system.
- Content is hostile: titles, URLs, log text and requests come from web pages, so each is shown as plain text and attributed.
- Success signal: from two metres, a person names who is driving in under a second; from the keyboard, they take it and give it back with one key.
- Out of scope: driving the agent, editing its commands, attaching to the everyday browser.

## Insight

A browser an agent drives has two possible hands on it, and they must never both be on it.
A television gallery solved the same problem for cameras: many feeds are watched at once, one is on the programme monitor, and a coloured tally light on each says which is live.
The director takes a camera with one key.
Here the agents are the feeds, and taking the wheel is the take.

## The rules

1. Every session is a feed with a tally: green while an agent works, amber when one needs you (it asks, or it was refused a host), red while you drive, dark at rest.
   The programme monitor's edge is its tally, and so is the label under it.
2. Above the label is the page's; below it, on the desk, is the console's: the agent's request, the page's dialogs, your comment and your note.
   Nothing the console says is drawn over the picture, because a page can paint anything inside its own frame.
   A comment's target is marked on the picture's edges, level with the part.
3. One key moves control, in the same place in every state: TAKE, amber when the agent asks, and HAND BACK, red, while you drive. H presses it.
4. A page's words are set quieter than the agent's, inset and in quotes, so a page cannot speak in the agent's voice. Text a page may have written is never set in capitals.
5. The command history is the as-run log: each line at the time it ran, the request in amber, your turn in red.
6. A countdown says how long the agent will still wait, and what happens then.

## Composition

- 1440 px: the programme monitor and its desk on the left, the other feeds and the as-run log on the right (372 px), a key line along the bottom.
- The monitor is as large as the column allows and keeps the page's own proportions; its label hangs under it.
- A phone: the feeds become a strip at the top, then the monitor, the desk and the log, one under the other, with 44 px targets.
- The console is dark, like a gallery, whatever the system's theme: the pages are the light in it.

## Type and colour

- System fonts only, so there is nothing to ship or license: DIN Condensed for tally labels, the key and the pills, as on a gallery's monitor labels; the system sans for sentences; the system mono for commands, hosts and times.
- Colour is spent only on the three tally states. White text on the red fill measures 5.1:1; the faintest grey on the panel 4.9:1.

## Words

- "Take" and "Hand back" on the key; "checkout asks you", "When you are done", "checkout was refused a host" over the desk.
- "When the clock runs out, the agent is told you did not answer."
- A page's question is introduced by "The page at example.com asks".

## How it was chosen

On 2026-12-15 the owner rejected two passes as generic.
Three directions were drawn at full fidelity: agents as collaborators with cursors, this gallery, and a terminal-style console.
A blind review ranked the gallery first for originality and for clarity of who controls the browser, and asked for five changes, all made:

- One key, not a pair of buttons, a key and a fader that all said the same thing.
- "On air" and red mean only you.
- The browser's own back, forward, reload and tabs sit inside the frame while you drive.
- No placeholder feed and no letterbox bars.
- Condensed capitals only for labels, never for sentences.

Rendered from a real host in every state, the build then fixed: a red too light for white text, a grey too faint for times, a refused host that did not light its feed, a comment label that set the page's words in capitals, and log lines broken mid-word.

A critique by a second model on 2026-12-15 found the tally had no range: an idle agent was as loud as an alarm, and nothing moved.
It changed:

- Green lights only while an agent is working, and flashes its feed with each command; an agent at rest leaves its feed dark.
- The countdown is the gallery's clock, in large figures on the monitor's label, with the time left draining along its top edge; in the last minute the edge pulses, or holds still for reduced motion.
- Feeds keep their slot in the order they opened, numbered 1 to 9, and those keys cut to them; J still jumps to the next that needs you.
- The key latches down while you drive. When a host is refused, the key itself is ALLOW (A), and taking the wheel moves to the small row.
- The address bar is always in place, so the picture keeps its size when you take the wheel; a 12 px bezel on the left carries a comment's mark.
- A comment names its target in words ("the group “Pizza Toppings”"), and the end question takes the place of its own button.
- Before any session the gallery keeps a dark monitor with the words on it.

A still is never taken with a clip or a scale: either makes the browser resize the page for the shot, which the page would see and the live picture carried as a quarter-size frame.

## Known limits

- The live page is a picture, so a screen reader cannot read it through the console.
- Two people with the console open share one wheel, and either can take it.
- DIN Condensed ships with macOS; elsewhere the labels fall back to Arial Narrow or Roboto Condensed.
