# Console contract

What the host serves the console, and what the console may ask of it.
The console is served under a path only its own page knows; the addresses below are relative to it.
Every request carries the console's cookie; every POST also carries the header `X-Handwheel: 1`.

## `GET ui/events` (server-sent events)

On connect: one `state`, then the last log lines, then changes as they happen.

- `state`: `{"sessions":[{"id","name","holder":"agent|human","ask":"","mode":"headless|headed","busy":false,"allow":["*.example.com"],"open":true,"tabs":[{"id","url","title","active","crashed"}],"last":1797202768000}],"kept":[{"host","kept":1797202768000}]}`.
  `open` is true when the session may reach any public host; `allow` is the list of hosts it was given or a person allowed.
  `dialog` is there while a page asks the person driving something: `{"kind":"alert|confirm|prompt","text","hint","tab"}`.
  `ask` is the agent's request to the person, or empty; `asked` is when it began to wait, and `askBy` when it stops waiting, both in Unix milliseconds.
- `log`: `{"session","n","t","kind":"verb|blocked|note|human","text","ok","ms","host"}`.
  `text` of a `verb` is the command as the agent typed it. `host` is set on `blocked`, and on the `human` line that allows it.

- `beat`: sent every 5 seconds. A page that hears nothing for 12 says the host is not answering.
- `bye`: the host is stopping. It will not come back at this address, so the page closes its tab.

## `GET ui/frames?session=<id>` (server-sent events)

- `frame`: `{"jpg":"<base64>","w":1280,"h":720}`; `w` and `h` are the page's CSS pixels, the space input coordinates use.

## `GET ui/thumb?session=<id>`

A JPEG still of the session's page, for the list of sessions, or 204 when it has none yet.
A still is taken at most every two seconds; while someone watches the session it is the last live frame.
Taking one never resizes the page.

## `POST ui/do`

JSON body, answered `{"ok":true}` or `{"ok":false,"error":"..."}`.

- `{"session","do":"take"}`, `"handback"`, `"end"`; a `handback` may carry `"text"`, which the agent reads with its next result, as a comment
- `{"session","do":"allow","host":"api.example.com:443","why"}`; `why` is the reason shown, and a host since refused for another reason is not allowed
- `{"session","do":"point","x","y"}` answers `{"ok":true,"ref":"e3","name":"<button> \"Go\""}`: the part of the page there
- `{"session","do":"comment","ref","name","text"}` gives the agent the person's words with its next result; an empty `ref` is the page as a whole
- `{"session","do":"keep"}` seals the sign-in of the page on screen; `{"session","do":"forget","host"}` deletes one
- `{"session","do":"dialog","tab":"<tab id>","yes":true,"text":"what a prompt is answered"}`
- `{"session","do":"tab","tab":"<tab id>"}` shows another tab, and is refused unless the person drives: the agent acts on the tab in front
- `{"session","do":"mouse","phase":"down|up|move","x","y","button":"left|right|middle|none","clicks":1,"mods":0}`
- `{"session","do":"wheel","x","y","dx","dy","mods"}`
- `{"session","do":"key","phase":"down|up","key","code","keyCode","text","mods"}`
- `{"session","do":"text","text":"pasted text"}`
- `{"session","do":"nav","to":"back|forward|reload|https://..."}`

`mods` is the sum of Alt 1, Control 2, Meta 4, Shift 8.
Input, `nav` and `keep` are refused unless the person is driving.

On a touch screen a tap is a click, one finger drawn over the page is the wheel, and one held still for 450 ms and then moved is a drag.
Two fingers enlarge the picture up to five times and move it; that stays in the console, and the page is not told.
