package api

import (
	"strings"
	"time"
)

// Options is a command line, read: its words and its flags.
type Options struct {
	Pos  []string
	Flag map[string]string
	// Script marks an action that is the agent's own JavaScript.
	Script bool
}

// Has says whether a flag was given.
func (o Options) Has(n string) bool { _, ok := o.Flag[n]; return ok }

// Command describes one command: its flags (true when the flag takes a value), how
// many words it takes, and its default time limit.
type Command struct {
	Flags    map[string]bool
	Min, Max int
	Limit    time.Duration
	Use      string
}

func flags(pairs ...any) map[string]bool {
	m := map[string]bool{"timeout": true, "max": true}
	for i := 0; i < len(pairs); i += 2 {
		m[pairs[i].(string)] = pairs[i+1].(bool)
	}
	return m
}

// More explains what a usage line cannot.
var More = map[string]string{
	"click":   "--accept agrees to a confirm or prompt the click opens, and --answer also fills the prompt in.\nWithout them such a dialog is dismissed, which the result says.\n--changed prints what the action changed, so no snap is needed after it; every action takes it.\n--with holds keys down, as to pick several rows; --hold keeps the button down that long.",
	"script":  "The commands of this session that worked and changed something, to repeat with `handwheel run <file>`.\nRefs become role:name or a selector that names the same element on the same page; one that cannot is marked.\nA password is written as {{password}}, which run fills from password=<value>. A person's turn is marked, not repeated.\nThe wait commands in it are its checks: a replay stops at the first that fails, and nothing is changed to make it pass.",
	"html":    "The HTML of the target, or of the whole page. It is what the page wrote, so it is printed between the page marks.",
	"data":    "With no target it lists the tables and grids, each with a ref, and what the page publishes for programs: JSON-LD, its description and its feeds.\nWith a table it prints the rows as CSV. A cell that spans others is repeated in each.\nA grid may hold only the rows in view: the note says so, and how to bring the next.",
	"css":     "Each property the page sets, the rule that decides it with its file and line, and under it the rules that lost.\nWith a property, the browser's own defaults count too.",
	"wait":    "--value waits until a field holds the text, or an element shows it. --count waits until the target names that many elements.\n--text is found in any case. --idle does not wait for requests open for over 5 seconds, and says so.\nIn a script, a wait is a check: if it times out, run stops there.",
	"press":   "Keys join with +, as in Control+a. Control or Meta with c, x and v copy, cut and paste within this session: the person's own clipboard is never touched.\n--accept agrees to a dialog the key opens.\n--hold keeps the key down that long, repeating as a keyboard does.",
	"fill":    "It replaces what a field holds, picks an option of a select by label or value,\nand sets a date as yyyy-mm-dd, a time as hh:mm, or both as yyyy-mm-ddThh:mm.\nA list that takes several options gets them as 'a, b', in place of those it had.\nGive a target and a text for each field to fill a whole form at once.",
	"scroll":  "down and up move by most of a window, and left and right sideways. In an application that fills the window it is the largest part that scrolls which moves.\nWith a target as well, the part of the page that holds it scrolls: scroll down e12. A target alone is brought into view.",
	"upload":  "The target is the file field, or the button that asks for files; the files are read with your own rights.",
	"save":    "Click what starts the download first. Downloads are numbered from 1 in each session, in the order\nthey began, and the note that names one gives its file name. The folder must exist.\npage keeps the page itself, as a PDF or a picture opened by its address; net:12 keeps the body of request 12.",
	"open":    "--allow limits the session for good: a later open can narrow the list, and only a person widens it. --local names ports of this machine its pages may call.\n--deny keeps hosts out; the word ads stands for well-known hosts of adverts, trackers and coin miners.\n--signed-in uses a sign-in a person chose to keep for that site.\nSome sites send an empty page or a robot check to a browser with no window: try --headed.",
	"ask":     "It opens the console, unless one is open, and waits until the person hands the page back.\nWhat the pages logged and loaded while they drove is left out of log and net; reload to see it afresh.\nWith no words it waits for a person who is already driving.",
	"snap":    "-i keeps only what can be acted on. clickable is an element the page gives no role, that answers to a click. --find keeps the lines holding the words.\n--changed prints only the lines that came (+), went (-) or moved (~) since the last whole snap of this page.",
	"text":    "It includes the text of every visible frame, and of a PDF. With a target it is that part's alone. --find keeps the lines holding the words.\nWhat a picture says (its alt text) is in snap.",
	"net":     "With a number it prints that response's body, and how it was encrypted; for a socket or a stream, its messages (> sent, < received).\n--full adds the headers of both sides and what was sent. Headers that sign someone in are kept back.",
	"drag":    "It presses on the first target and lets go on the last, passing over those between: points draw a line, as in drag 100,100 150,60 200,100.\nAll must be in the same frame's site. Elements with no ref can be named text:words.",
	"emulate": "It lasts until --reset, in this tab.",
	"mock":    "It answers this tab's requests whose address holds the words, the latest mock first.\nA --body reaches only what the page itself fetches, not documents or scripts.",
	"cookies": "It lists names, sites and lifetimes, never values. --clear removes them all, which signs the session out.",
	"perf":    "Timings of the page as it was loaded here. For a slower device, emulate first and reload.",
	"audit":   "Controls and pictures with no name, faint text, and gaps in the document's structure. A clean result is not proof of access.",
	"shot":    "--against counts the pixels that differ from an earlier .png and says where. --refs draws each ref on the picture. A target may also be a point, such as 300,200, read off a picture.",
}

const std = 10 * time.Second

// Commands is every command that concerns a page.
var Commands = map[string]Command{
	"open":    {flags("allow", true, "local", true, "headed", false, "headless", false, "new", false, "signed-in", false, "deny", true), 1, 1, 30 * time.Second, "open <url> [--new] [--signed-in] [--headed|--headless] [--allow host,*.host] [--deny host,*.host] [--local port,port]"},
	"snap":    {flags("changed", false, "i", false, "urls", false, "find", true), 0, 1, std, "snap [target] [-i] [--changed] [--urls] [--find words]"},
	"text":    {flags("find", true), 0, 1, std, "text [target] [--find words]"},
	"click":   {flags("double", false, "right", false, "with", true, "hold", true, "accept", false, "answer", true, "changed", false), 1, 1, std, "click <target> [--double|--right] [--with Shift+Meta] [--hold 800ms] [--changed] [--accept] [--answer text]"},
	"fill":    {flags("changed", false), 2, 200, std, "fill <target> <text> [<target> <text>]... [--changed]"},
	"type":    {flags("changed", false), 1, 1, std, "type <text> [--changed]"},
	"press":   {flags("hold", true, "accept", false, "changed", false), 1, 1, std, "press <key> [--hold 2s] [--changed] [--accept]"},
	"drag":    {flags("changed", false), 2, 200, std, "drag <target> <target>... [--changed]"},
	"hover":   {flags("changed", false), 1, 1, std, "hover <target> [--changed]"},
	"check":   {flags("changed", false), 1, 1, std, "check <target> [--changed]"},
	"uncheck": {flags("changed", false), 1, 1, std, "uncheck <target> [--changed]"},
	"scroll":  {flags(), 1, 2, std, "scroll up|down|left|right|top|bottom [target] | <target>"},
	"wait":    {flags("gone", false, "text", true, "idle", false, "url", true, "value", true, "count", true), 0, 1, std, "wait <target> [--gone | --value <text> | --count n] | --text <words> | --url <part> | --idle"},
	"eval":    {flags("accept", false), 1, 1, std, "eval <javascript>"},
	"shot":    {flags("refs", false, "full", false, "target", true, "against", true), 1, 1, 20 * time.Second, "shot <file.png|.jpg|.webp|.pdf> [--full] [--target t] [--refs] [--against earlier.png]"},
	"upload":  {flags("changed", false), 1, 99, std, "upload <target> <file>... [--changed]"},
	"save":    {flags(), 2, 2, 60 * time.Second, "save <download number>|page|net:<request number> <file>"},
	"log":     {flags("errors", false, "find", true), 0, 0, std, "log [--errors] [--find words]"},
	"net":     {flags("failed", false, "full", false, "find", true), 0, 1, std, "net [--failed] [--find words] | net <number> [--full]"},
	"emulate": {flags("size", true, "dpr", true, "dark", false, "light", false, "mobile", false, "reduced-motion", false, "print", false, "contrast", true, "forced-colors", false, "cpu", true, "offline", false, "net", true, "geo", true, "locale", true, "timezone", true, "agent", true, "reset", false), 0, 0, std, "emulate [--size WxH] [--dpr n] [--dark|--light] [--mobile] [--reduced-motion] [--contrast more|less] [--forced-colors] [--print] [--cpu n] [--offline] [--net 3g|4g] [--geo lat,lon] [--locale de-DE] [--timezone Europe/Berlin] [--agent words] [--reset]"},
	"mock":    {flags("status", true, "body", true, "block", false, "clear", false), 0, 1, std, "mock <part of address> [--status n] [--body text] | --block | --clear"},
	"cookies": {flags("clear", false, "find", true), 0, 0, std, "cookies [--find words] | --clear"},
	"script":  {flags("clear", false), 0, 1, std, "script [file] | --clear"},
	"html":    {flags("find", true), 0, 1, std, "html [target] [--find words]"},
	"data":    {flags("find", true), 0, 1, std, "data [table] [--find words]"},
	"css":     {flags("find", true), 1, 2, std, "css <target> [property] [--find words]"},
	"perf":    {flags(), 0, 0, std, "perf"},
	"audit":   {flags("find", true), 0, 0, std, "audit [--find words]"},
	"tabs":    {flags(), 0, 0, std, "tabs"},
	"tab":     {flags(), 1, 1, std, "tab <number>"},
	"close":   {flags(), 0, 0, std, "close"},
	"back":    {flags(), 0, 0, 30 * time.Second, "back"},
	"forward": {flags(), 0, 0, 30 * time.Second, "forward"},
	"reload":  {flags(), 0, 0, 30 * time.Second, "reload"},
	"ask":     {flags(), 0, 1, 10 * time.Minute, "ask [what the person should do]"},
}

// Parse reads a command's words by its flags.
func Parse(args []string, spec map[string]bool) (Options, error) {
	o := Options{Flag: map[string]string{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		name := strings.TrimLeft(a, "-")
		if a == "--" {
			o.Pos = append(o.Pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || name == "" || a == "-" {
			o.Pos = append(o.Pos, a)
			continue
		}
		name, val, inline := strings.Cut(name, "=")
		takes, ok := spec[name]
		if !ok {
			if len(a) > 1 && a[1] != '-' && len(name) > 1 {
				o.Pos = append(o.Pos, a) // "-5 degrees" is text, not a flag
				continue
			}
			return o, Failf(ExitUsage, "there is no option %s", a)
		}
		if takes && !inline {
			i++
			if i == len(args) {
				return o, Failf(ExitUsage, "%s needs a value", a)
			}
			val = args[i]
		}
		if _, twice := o.Flag[name]; twice && takes { // the first would be dropped without a word
			return o, Failf(ExitUsage, "--%s is given twice; it takes one value", name)
		}
		o.Flag[name] = val
	}
	return o, nil
}
