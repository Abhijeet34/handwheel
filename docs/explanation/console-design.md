# Console design plan

## Brief

- Audience: one person running several coding agents on one Mac, glancing over from other work.
- The one job: say who is driving each browser, and let the person take over or decide in one step.
- Constraints: static files on loopback, no build, no dependency, a `default-src 'self'` policy, the Halderworks design system.
- Content is hostile: titles, URLs, log text and requests come from web pages, so each is shown as plain text and attributed.
- Success signal: from two metres, a person names who is driving in under a second; from the keyboard, they take it and give it back without a mouse.
- Out of scope: driving the agent, editing its commands, attaching to the everyday browser.

## Insight

A browser an agent drives has two possible hands on it, and they must never both be on it.
Powered valves and machine tools solved this with a handwheel: engaging it disconnects the motor, so one look at the machine says whether a person or the motor is turning it.
Other tools show a video of the agent's browser and leave the question of control to a small badge.
Here control is the subject and the video is the evidence.

## Territories

### 1. The interlock (recommended, taken)

The screen states who is driving in one sentence, and the whole band changes hands with it: paper while the agent drives, solid ink while you do.

- From the handwheel itself: engaging one drive disengages the other, and the machine shows which.
- From [Teenage Engineering](https://teenage.engineering): a mode you read from the object's surface, not from an indicator lamp.
- From the house toast: ink as the surface that means "now", in both themes.
- Risk: a large sentence takes height from the page view; it must shrink on a phone.
- No wheel is drawn: the interlock is borrowed, not the object.

### 2. The transcript

The log is the page: each command a line, the screenshot it produced beside it.

- From [The Pudding](https://pudding.cool): the record gives the layout.
- From a court transcript: numbered lines, nothing paraphrased.
- From [Are.na](https://www.are.na): content structure as the design.
- Risk: excellent afterwards, slow during; the live question is answered last.

### 3. The wall

Every session's live page at once, like a security desk.

- From a broadcast gallery: many feeds, one of them live.
- From [Bloomberg Graphics](https://www.bloomberg.com/graphics): density without loss of precision.
- From [Raycast](https://www.raycast.com): the product itself as the picture.
- Risk: one frame stream a session, and no thumbnail is large enough to act on.

Recommendation: the interlock, because it answers the one job before anything is read.
The owner told us to proceed on 2026-12-14, so it is taken without a separate choice.

## Narrative

1. Band: who is driving, the agent's request if it has one, and the one action. Sparse, wide.
2. Page: tabs, address and the live view. The evidence, as large as the window allows.
3. Log: hosts waiting for a decision, then the commands exactly as typed. Dense, narrow.
4. Rail: every session with its holder in a word. Dense, intimate.

On a phone the order is rail (one line), band, page, log.

## Art direction

- Type voice: Archivo for the sentence at the house `3xl` step, 2.4 to 3.6 times the body; IBM Plex Mono only for commands, hosts and addresses. The move to remember is the sentence itself.
- Colour: ink and paper. Yellow marks only the words the agent addresses to you. Amber marks a blocked host, red a failure. No accent field.
- Composition: rail, stage, log at `--hw-rail`, the rest, `--hw-panel-w`. The focal point is the sentence, then the page.
- Imagery: only the real page.
- Motion: hand over, 200 ms of background colour on the band. Nothing else moves; frames are a live signal.
- Signature: the band and the page's edge turning to ink when you take the wheel.

## System

House tokens only, through `ui/hw/`.
The product's own names are compositions: `--wheel-edge` is `--hw-space-8`.
Components used: button, badge, callout, text field, code, empty state, inline confirm, keycap, navigation item.

## Pre-code proof

- 375 px: one line of sessions, the sentence on one or two lines, the button full width, then the page at full width, then the log.
- 1440 px: rail 248, page about 800, log 352; sentence and button on one line above the page.
- 2560 px: the same three columns; the page takes the gain and stops at the height of the window.
- Trace: the band states control, the page shows it, the log proves it, the rail repeats the first word for every session.
- Swap: another tool's name on this screen would promise a handover its product does not have.
- Defaults: the dark theme is the house's; mono is used for commands and hosts only; no pulsing dot, kicker, card grid or glow.

## Words

- "Agent is driving", "Agent is waiting for you", "You are driving".
- "Take the wheel", "Hand it back".
- A request is introduced by "The agent asks", and a page's question by "The page at example.com asks", so a page's words cannot pass for the console's or for another site's.

## What the critique changed

Rendered at 375, 1440 and 2560 px in both themes on 2026-12-14, by its maker, then by an independent design review that saw only the concept, this plan and the screenshots.

- A hidden tab strip moved the page view into the wrong row; each row is now placed explicitly.
- "Hand it back" was an outline on ink; it is the solid action now.
- The page edge disappeared around a white page in the dark theme; a hairline gap separates them.
- The keyboard hint grew when the page took focus and moved the page under the pointer; it keeps one height.
- With the host gone the band still said who was driving; it says "Connection lost" and who was.
- A blocked host left the screen when 500 later lines pushed it out of the log; decisions are kept apart.
- The sentence said "Agent is driving" while the agent was stuck waiting for you; it now says "Agent is waiting for you".
  It does not also follow working and idle, because that would change the headline on every command; the line under it does.
- On a phone the rail hid the selected session; the sessions have their own line now.
- A request in another session was small bold text; it carries the yellow mark.
- The sentence stopped growing at 1440 px and the button drifted 1,270 px away from it at 2560 px; both are fixed from 1920 px up.
- "End session" gained an outline next to "Hand it back"; it stays quiet, and further away.
- When the host stopped, the page said "No sessions open" and retried an address that could never answer; it now says the console has closed and how to open the next.

A second test, by someone using the console with a keyboard, at seven window sizes and with 13 sessions, found 14 more faults; all are fixed.
The ones that changed the design:

- A tab opened behind another was never drawn, so its picture never came; the tab in use is now the one its window shows.
- Columns kept to the window even when it was too short, and the picture shrank to nothing; they do so only from 80 em wide and 45 em tall, and the picture has a floor.
- Widths were in pixels, so large text broke the columns; they are in em.
- A host blocked in another session was silent; the rail says so now. It is not counted as "waiting for you", because most blocked hosts are trackers.
- Ending a session showed the next one without a word; the page names both, and the question names the session it would end.

A third look on 2026-12-14, at every state in both themes, changed three things:

- A blocked host said "Blocked 1 time" however often it was tried, because the host reports each once.
  It now gives the reason, which is what decides: a private network address is another matter than a name left off the list.
- The console is often a tab behind others, and its icon was blank.
  A yellow disc now asks for you, a full one is you driving, and a ring is the agent.
- A page's question did not say which site asked, and it can come from a tab that is not in view.

## Known limits

- The live page is a picture, so a screen reader cannot read it through the console.
- Two people with the console open share one wheel, and either can take it.
