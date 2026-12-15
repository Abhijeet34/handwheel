# Console and mark

## Brief

- Audience: one person running several coding agents on one machine, glancing over from other work.
- The one job: say who is driving each browser, and let the person take over or decide in one step.
- Constraints: static files on loopback, no build, no dependency, a `default-src 'self'` policy, no outside design system, no shipped font.
- Content is hostile: titles, URLs, log text and requests come from web pages, so each is shown as plain text and attributed.
- Success signal: from two metres, a person names who is driving in under a second; from the keyboard, they take it and give it back with one key.
- Out of scope: driving the agent, editing its commands, attaching to the everyday browser.

## The idea

The name is the design: one **wheel**, one **hand**.
An agent turns the wheel; a person's hand comes in from outside and closes on it; there is never more than one hand.

The mark draws that, in the manner of the pictograms Gerd Arntz cut for Isotype in the 1930s, which were made to be read by anyone without words.
It is not a robot, a spark or a terminal, because the part of this tool that others lack is the person.

The mark is also the console's state:

| Wheel | Ground | Meaning |
|---|---|---|
| Alone, still | Green | The agent has it, and is at rest |
| Alone, turning | Green | The agent is working |
| A hand above it | Yellow | An agent asks for you, or was refused a host |
| A hand on it | Orange | You are driving |

## The rules

1. The ground of the whole window is the state of the session in view, so it is read without looking for it.
   A session that is not in view carries its own ground on its tile.
2. There are two surfaces: the coloured ground, and white paper for what is read or filled in (a page, the log, a field). No panel sits in a panel, and nothing glows.
3. One key moves control, in the same place in every state, and it is the only solid thing on the ground: Take the wheel, Hand it back, Allow it.
   With nothing to decide it is an outline.
4. Nothing the console says is drawn over the picture, because a page can paint anything inside its own frame.
   A comment's target is marked on the picture's edges, level with the part, and named in words.
5. A page's words are set on paper and in quotes, so a page cannot speak in the console's voice.
6. Each fact is said once. Who drives is the largest line while you drive; what is asked is the largest line while an agent waits.
7. A finger does what it does on any page: one scrolls, two enlarge. It is not a mouse with its button held.
8. When the host does not answer, the colour goes: the console does not claim to know who drives.

## Type and colour

- Headlines: Futura, which ships with macOS, then Jost, Century Gothic, URW Gothic or the system's sans. Sentences: the system's sans. Commands: the system's mono.
- Green `#bfd8c6` follows the pale greens long painted on machine tools; yellow `#ffc800`, orange `#ff6a3d`, ink `#12251c`, paper `#ffffff`.
- Ink measures 10.6:1 on green, 10.3:1 on yellow, 5.7:1 on orange and 16:1 on paper.
- At rest the ground follows the system's dark theme. Yellow and orange do not: they are meant to be seen.
- State is never colour alone: the mark, the headline and the key change with it.

## The mark

- `.github/brand/mark.svg` is one ink on any ground. Under 32 px the hand has three fingers, as four run together.
- The wordmark is Jost Medium, an open typeface after Futura, as outlines.
- The social card crops the wheel, so the hand reaches in from outside the card.

## How it was chosen

On 2026-12-15 three looks were rejected as generic, and a fourth, a television gallery, was built.
Judged again the same day it had three faults: the tool is named for a machine, its mark was a crank and its console was a studio; near-black with glowing amber is what every monitoring tool looks like; and the one thing to be read from two metres was a 4 px edge.

A reviewer who was not told which was new compared the two from pictures, and scored this one 8 against 4 for originality, 7 against 5 for craft, and the same, 8, for clarity of control.
Its defects were then fixed, except one: it asked for an outline on the part a comment is about, which rule 4 forbids.

## Known limits

- The live page is a picture, so a screen reader cannot read it through the console.
- Two people with the console open share one wheel, and either can take it.
- Without Futura or a face like it the headlines fall back to the system's sans.
- No person other than the owner has been watched using it.
