package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Abhijeet34/handwheel/internal/api"
)

type axValue struct{ Value any }

type axNode struct {
	NodeID     string
	Ignored    bool
	Role, Name axValue
	Value      axValue
	Properties []struct {
		Name  string
		Value axValue
	}
	ChildIDs         []string
	BackendDOMNodeID int64
	IgnoredReasons   []struct{ Name string }
}

// hidden says whether it is out of everyone's reach, as what lies behind an open dialog is,
// and not merely without meaning of its own.
func (n *axNode) hidden() bool {
	for _, r := range n.IgnoredReasons {
		if !slices.Contains([]string{"uninteresting", "emptyAlt", "presentationalRole", "labelFor", "labelContainer", "staticTextUsedAsNameFor", "probablyPresentational"}, r.Name) {
			return true
		}
	}
	return false
}

func (v axValue) raw() string {
	if v.Value == nil {
		return ""
	}
	return fmt.Sprint(v.Value)
}

func (v axValue) str() string { return fields(v.raw()) }

// fields is a text with each run of space as one, and without the pictures an icon font
// draws with characters that mean nothing outside it.
func fields(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Co, r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func (n *axNode) prop(name string) string {
	for _, p := range n.Properties {
		if p.Name == name {
			return p.Value.str()
		}
	}
	return ""
}

// Roles an agent acts on. Only these get a ref: a ref on every paragraph costs
// tokens and names nothing worth clicking.
var actable = words("button link clickable textbox searchbox combobox checkbox radio switch slider spinbutton menuitem menuitemcheckbox menuitemradio option tab treeitem listbox DisclosureTriangle ColorWell Date DateTime InputTime PopUpButton")

// Roles that carry no meaning of their own; their children take their place.
var plain = words("generic none presentation InlineTextBox LineBreak paragraph RootWebArea WebArea LayoutTable LayoutTableRow LayoutTableCell StaticText Legend LabelText Section Abbr strong emphasis superscript subscript time mark code MenuListPopup")

// named are the roles a target may use though they take no ref, as it spells them.
var named = func() map[string]string {
	m := map[string]string{"StaticText": "text", "image": "img"}
	for r := range words("heading region group article navigation main complementary form dialog alertdialog alert status table list figure banner contentinfo search tabpanel toolbar menu grid treegrid") {
		m[r] = r
	}
	return m
}()

// targetable says whether role:name may be written with this role.
func targetable(role string) bool {
	return actable[role] || role == "text" || role == "img" || role != "image" && named[role] == role
}

func words(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

type found struct {
	n          node
	role, name string
}

type snapper struct {
	t     *tab
	press map[node]string // how the page calls what a click does something to, though its role does not say so
	asked map[string]bool // the processes press has been filled from
	holds map[*axNode]bool
	ctx   context.Context
	lines []line
	only  bool // actable elements alone
	urls  bool
	found []found
	depth int
}

// snapshot renders the accessibility tree as indented text. With a root it
// renders that element's subtree alone.
func (t *tab) snapshot(ctx context.Context, root *node, only, urls bool) (string, []found, error) {
	return t.draw(&snapper{t: t, ctx: ctx, only: only, urls: urls, press: map[node]string{}, asked: map[string]bool{}}, root)
}

// roles is the part of a snapshot that names things, for finding one.
func (t *tab) roles(ctx context.Context) ([]found, error) {
	_, all, err := t.draw(&snapper{t: t, ctx: ctx, only: true}, nil)
	return all, err
}

func (t *tab) draw(s *snapper, root *node) (string, []found, error) {
	sid := t.sid
	if root != nil {
		sid = root.sid
	}
	if err := s.frame(sid, "", root, 0); err != nil {
		return "", nil, err
	}
	return s.text(), s.found, nil
}

func (s *snapper) frame(sid, frameID string, root *node, depth int) error {
	if s.depth > 8 {
		return nil // frames nested deeper than this are a trap, not a page
	}
	s.depth++
	defer func() { s.depth-- }()
	params := map[string]any{}
	if frameID != "" {
		params["frameId"] = frameID
	}
	var r struct{ Nodes []*axNode }
	if err := s.t.b.Call(s.ctx, sid, "Accessibility.getFullAXTree", params, &r); err != nil {
		return err
	}
	if len(r.Nodes) == 0 {
		return nil
	}
	s.clickable(sid)
	s.holds = map[*axNode]bool{}
	byID := make(map[string]*axNode, len(r.Nodes))
	start := r.Nodes[0]
	for _, n := range r.Nodes {
		byID[n.NodeID] = n
		if root != nil && n.BackendDOMNodeID == root.backend {
			start = n
		}
	}
	if root != nil && start.BackendDOMNodeID != root.backend {
		return errGone
	}
	// A sentence may be several pieces of text, as "3" and " items" are when a script
	// fills in the number. It is printed as one, so it is named as one.
	piece := map[*axNode]bool{}
	for _, n := range r.Nodes {
		var run []*axNode
		for i := 0; i <= len(n.ChildIDs); i++ {
			if i < len(n.ChildIDs) {
				if c := byID[n.ChildIDs[i]]; c != nil && !c.Ignored && c.Role.str() == "StaticText" {
					run = append(run, c)
					continue
				}
			}
			if len(run) > 1 {
				s.found = append(s.found, found{node{sid, run[0].BackendDOMNodeID}, "text", joined(run)})
				for _, c := range run {
					piece[c] = true
				}
			}
			run = nil
		}
	}
	for _, n := range r.Nodes { // what has no ref can still be named as a target
		if piece[n] {
			continue
		}
		if as := named[n.Role.str()]; as != "" && !n.Ignored && n.BackendDOMNodeID != 0 {
			s.found = append(s.found, found{node{sid, n.BackendDOMNodeID}, as, n.Name.str()})
		}
	}
	s.walk(sid, byID, start, depth, "")
	return nil
}

// clickable notes the elements of a process that a script listens to for clicks, or that
// show a hand under the mouse, which is how a page says so of an element with no role.
func (s *snapper) clickable(sid string) {
	if s.asked == nil || s.asked[sid] {
		return
	}
	s.asked[sid] = true
	var r struct {
		Documents []struct {
			Nodes struct {
				ParentIndex, NodeType, NodeName []int
				BackendNodeID                   []int64
				Attributes                      [][]int
				IsClickable                     struct{ Index []int }
			}
			Layout struct {
				NodeIndex []int
				Styles    [][]int
				Bounds    [][]float64
			}
		}
		Strings []string
	}
	if s.t.b.Call(s.ctx, sid, "DOMSnapshot.captureSnapshot", map[string]any{"computedStyles": []string{"cursor"}}, &r) != nil {
		return // the roles still say most of it
	}
	for _, d := range r.Documents {
		n := d.Nodes
		hand, size := map[int]bool{}, map[int][]float64{}
		for i, at := range d.Layout.NodeIndex {
			size[at] = d.Layout.Bounds[i]
			if st := d.Layout.Styles[i]; len(st) > 0 && st[0] >= 0 && r.Strings[st[0]] == "pointer" {
				hand[at] = true
			}
		}
		maybe := map[int]bool{}
		for _, i := range n.IsClickable.Index {
			maybe[i] = true
		}
		for i := range hand {
			if !hand[n.ParentIndex[i]] { // its children have the hand from it
				maybe[i] = true
			}
		}
		for i := range maybe {
			b, drawn := size[i]
			if !drawn || len(b) < 4 || b[2] < 2 || b[3] < 2 || n.NodeType[i] != 1 || slices.Contains([]string{"HTML", "BODY", "LABEL"}, r.Strings[n.NodeName[i]]) {
				continue
			}
			labels := false // a click there is the field's, which has a line of its own
			for p := n.ParentIndex[i]; p >= 0 && !labels; p = n.ParentIndex[p] {
				labels = r.Strings[n.NodeName[p]] == "LABEL"
			}
			if labels {
				continue
			}
			// What has no words is worth a line if it is the size of an icon and the page has
			// some name for it.
			name := ""
			if a := n.Attributes[i]; max(b[2], b[3]) <= 64 {
				best := len(callings)
				for j := 0; j+1 < len(a); j += 2 {
					k := slices.Index(callings, r.Strings[a[j]])
					if k < 0 || k >= best || a[j+1] < 0 {
						continue
					}
					v := fields(r.Strings[a[j+1]])
					if callings[k] == "class" { // most are made by a machine, and one in words is worth having
						best := ""
						for _, c := range strings.Fields(v) {
							if readable.MatchString(c) && len(c) > len(best) {
								best = c
							}
						}
						v = best
					}
					if v != "" {
						best, name = k, fmt.Sprintf("%s=%q", callings[k], api.Clip(v, 40))
					}
				}
			}
			s.press[node{sid, n.BackendNodeID[i]}] = name
		}
	}
}

// callings are the attributes that may say what an element with no words is, best first.
var callings = []string{"title", "data-testid", "id", "class"}

var readable = regexp.MustCompile(`^[a-zA-Z]{3,}([-_]+[a-zA-Z]+)*$`)

// inside says whether something an agent can act on, or may click, is under n.
func (s *snapper) inside(sid string, byID map[string]*axNode, n *axNode) bool {
	if v, ok := s.holds[n]; ok {
		return v
	}
	v := false
	for _, id := range n.ChildIDs {
		c := byID[id]
		if c == nil {
			continue
		}
		_, press := s.press[node{sid, c.BackendDOMNodeID}]
		if press || !c.Ignored && (actable[c.Role.str()] || c.prop("focusable") == "true" || c.Role.str() == "Iframe") || s.inside(sid, byID, c) {
			v = true
			break
		}
	}
	s.holds[n] = v
	return v
}

// blocks weighs what is under n: a card may have a heading and some lines.
func blocks(byID map[string]*axNode, n *axNode) int {
	sum := 0
	for _, id := range n.ChildIDs {
		c := byID[id]
		if c == nil {
			continue
		}
		if !c.Ignored {
			switch c.Role.str() {
			case "heading":
				sum += 2
			case "paragraph":
				sum++
			case "table", "grid", "list", "form", "article", "main", "navigation":
				return 9
			}
		}
		sum += blocks(byID, c)
	}
	return sum
}

// saying is all the text under n.
func saying(byID map[string]*axNode, n *axNode) string {
	var b strings.Builder
	var add func(n *axNode)
	add = func(n *axNode) {
		if !n.Ignored && (n.Role.str() == "StaticText" || n.Role.str() == "image") {
			b.WriteString(n.Name.raw() + " ")
			return
		}
		for _, id := range n.ChildIDs {
			if c := byID[id]; c != nil {
				add(c)
			}
		}
	}
	add(n)
	return fields(b.String())
}

func joined(run []*axNode) string {
	var b strings.Builder
	for _, n := range run {
		b.WriteString(n.Name.raw())
	}
	return fields(b.String())
}

// line is one printed line. said is the name of the control it shows, if any.
type line struct {
	depth      int
	text, said string
	plain      bool // the page's text, not a role
}

func (s *snapper) line(depth int, text string) {
	s.lines = append(s.lines, line{depth: depth, text: text})
}

// Wrappers that say nothing by themselves: always dropped, or dropped when they
// hold one thing.
var (
	hollow = words("list form rowgroup table grid")
	thin   = words("listitem row cell gridcell group region article figure banner contentinfo navigation complementary main search sectionheader sectionfooter columnheader rowheader")
)

// fold removes the wrapper printed at line i when its contents make it needless.
func (s *snapper) fold(i int, role string, named bool) {
	inside := s.lines[i+1:]
	top := 0
	for _, l := range inside {
		if l.depth == s.lines[i].depth+1 {
			top++
		}
	}
	if (thin[role] || hollow[role]) && len(inside) == 0 || !named && (hollow[role] || thin[role] && top == 1) {
		for j := range inside {
			inside[j].depth--
		}
		s.lines = append(s.lines[:i], inside...)
		return
	}
	// An item's own words name it, so they go beside it and not under it.
	if role == "listitem" && len(inside) > 1 && inside[0].plain && inside[1].said != inside[0].text {
		s.lines[i].text += ": " + inside[0].text
		s.lines = append(s.lines[:i+1], inside[1:]...)
	}
}

// text joins the lines, leaving out a label printed right beside the control
// that already carries it as a name.
func (s *snapper) text() string {
	var b strings.Builder
	for i, l := range s.lines {
		if i > 0 && s.lines[i-1].said == l.text || i+1 < len(s.lines) && s.lines[i+1].said == l.text {
			continue
		}
		b.WriteString(strings.Repeat(" ", min(l.depth, 20)))
		b.WriteString(l.text)
		b.WriteByte('\n')
	}
	return b.String()
}

// walk prints n and its children. said is the nearest printed name above: text
// that only repeats it is dropped.
func (s *snapper) walk(sid string, byID map[string]*axNode, n *axNode, depth int, said string) {
	role, name := n.Role.str(), n.Name.str()
	kids := func(d int, said string) {
		var run []*axNode
		flush := func() {
			if text := joined(run); text != "" && !s.only && !strings.Contains(said, text) {
				s.line(d, text)
				s.lines[len(s.lines)-1].plain = true
			}
			run = nil
		}
		for _, id := range n.ChildIDs {
			c := byID[id]
			if c == nil {
				continue
			}
			if !c.Ignored && c.Role.str() == "StaticText" {
				run = append(run, c)
				continue
			}
			flush()
			s.walk(sid, byID, c, d, said)
		}
		flush()
	}
	if role == "ListMarker" {
		return
	}
	at := node{sid, n.BackendDOMNodeID}
	called, press := s.press[at]
	lone := plain[role] && n.prop("focusable") == "true" && n.prop("editable") == "" && role != "RootWebArea" && n.Name.str() == "" // a suggestion in a list, say
	if press && blocks(byID, n) > 3 {
		press = false // a part of the page with its own headings and paragraphs, and not a control
	}
	press = (press && n.prop("focusable") != "true" || lone) && !n.hidden() && !actable[role] && !s.inside(sid, byID, n)
	if press && role != "row" {
		words := saying(byID, n)
		if len(words) > 300 || words == "" && called == "" || words != "" && strings.Contains(said, words) { // a region that listens, or a part of the control around it
			press = false
		} else {
			if n.Ignored || plain[role] || role == "listitem" || role == "SvgRoot" || role == "" {
				role = "clickable"
			}
			if words != "" {
				role += " " + strconv.Quote(words)
			}
			ref := " [" + s.t.ref(at) + "]"
			if words == "" {
				ref += " " + called
			}
			s.line(depth, role+ref)
			s.found = append(s.found, found{at, "clickable", words})
			s.lines[len(s.lines)-1].said = words
			return
		}
	}
	if n.Ignored || (plain[role] && n.prop("focusable") != "true") {
		kids(depth, said)
		return
	}
	act := actable[role] || (n.prop("focusable") == "true" && role != "RootWebArea" && role != "Iframe") || n.prop("editable") != "" && role != "StaticText"
	if plain[role] && !act {
		kids(depth, said)
		return
	}
	if role == "image" && !act && (name == "" || strings.Contains(said, name)) {
		return // decoration, or the picture inside a link that already has its name
	}
	var b strings.Builder
	b.WriteString(role)
	if role == "row" || role == "cell" || role == "gridcell" || role == "list" || role == "listitem" || role == "rowgroup" {
		// Their names are their contents, which follow.
		if cells, ok := s.flatRow(byID, n, role); ok {
			if press {
				cells += " [" + s.t.ref(at) + "]"
			}
			if !s.only || press {
				s.line(depth, cells)
			}
			return
		}
		name = ""
	}
	if name != "" {
		fmt.Fprintf(&b, " %q", api.Clip(name, 300))
	}
	if act && n.BackendDOMNodeID != 0 {
		nd := node{sid, n.BackendDOMNodeID}
		fmt.Fprintf(&b, " [%s]", s.t.ref(nd))
		s.found = append(s.found, found{nd, role, name})
	}
	if v := n.Value.str(); v != "" && v != name {
		fmt.Fprintf(&b, " = %q", api.Clip(v, 300))
	}
	for _, p := range []string{"checked", "pressed", "selected", "expanded", "disabled", "required", "invalid", "focused"} {
		switch v := n.prop(p); {
		case v == "true":
			b.WriteString(" " + p)
		case v == "mixed" || (p == "checked" || p == "expanded") && v == "false":
			b.WriteString(" " + p + "=" + v)
		}
	}
	if l := n.prop("level"); l != "" && role == "heading" {
		b.WriteString(" h" + l) // a bare number reads as a count
	}
	// A link with no name at all still says where it leads.
	if u := n.prop("url"); u != "" && role == "link" && (s.urls || n.Name.str() == "") {
		b.WriteString(" -> " + api.Clip(u, 200))
	}
	if h := map[string]string{"Date": "yyyy-mm-dd", "InputTime": "hh:mm", "DateTime": "yyyy-mm-ddThh:mm"}[role]; h != "" {
		if role == "DateTime" && len(n.ChildIDs) > 0 && parts(byID, n) < 4 { // the browser gives a month and a week this role too
			h = "yyyy-mm, or yyyy-Www if it takes a week"
		}
		b.WriteString(" fill as " + h)
	}
	if !s.only || act {
		i := len(s.lines)
		s.line(depth, b.String())
		if act {
			s.lines[i].said = name
		} else {
			defer func() { s.fold(i, role, name != "") }()
		}
		depth++
	}
	if role == "Iframe" {
		s.child(sid, n, depth, len(s.lines)-1)
		return
	}
	if role == "Date" || role == "InputTime" || role == "DateTime" {
		return // its day, month and year are parts of one value
	}
	if name != "" {
		said = name
	}
	kids(depth, said)
}

// parts counts the pieces a date is typed in.
func parts(byID map[string]*axNode, n *axNode) int {
	sum := 0
	for _, id := range n.ChildIDs {
		if c := byID[id]; c != nil {
			if c.Role.str() == "spinbutton" {
				sum++
			}
			sum += parts(byID, c)
		}
	}
	return sum
}

// flatRow puts a table row of plain text on one line.
func (s *snapper) flatRow(byID map[string]*axNode, n *axNode, role string) (string, bool) {
	if role != "row" {
		return "", false
	}
	var cells []string
	for _, id := range n.ChildIDs {
		c := byID[id]
		if c == nil || c.Ignored || !textOnly(byID, c) {
			return "", false
		}
		cells = append(cells, c.Name.str())
	}
	return "row " + strings.Join(cells, " | "), len(cells) > 0
}

func textOnly(byID map[string]*axNode, n *axNode) bool {
	r := n.Role.str()
	if actable[r] || r == "Iframe" || r == "image" || n.prop("focusable") == "true" {
		return false
	}
	for _, id := range n.ChildIDs {
		if c := byID[id]; c != nil && !textOnly(byID, c) {
			return false
		}
	}
	return true
}

func (s *snapper) child(sid string, n *axNode, depth, at int) {
	var d struct {
		Node struct {
			FrameID    string
			Attributes []string
		}
	}
	if s.t.b.Call(s.ctx, sid, "DOM.describeNode", map[string]any{"backendNodeId": n.BackendDOMNodeID}, &d) != nil || d.Node.FrameID == "" {
		return
	}
	for i := 0; i+1 < len(d.Node.Attributes) && !s.only; i += 2 {
		if d.Node.Attributes[i] == "src" {
			s.lines[at].text += " -> " + api.Clip(d.Node.Attributes[i+1], 200)
		}
	}
	s.t.mu.Lock()
	own, oop := s.t.frames[d.Node.FrameID]
	s.t.mu.Unlock()
	var err error
	if oop {
		err = s.frame(own, "", nil, depth)
	} else {
		err = s.frame(sid, d.Node.FrameID, nil, depth)
	}
	if err != nil && !s.only {
		s.line(depth, "(this frame could not be read)")
	}
}

// around is the element that holds a piece of text.
func (t *tab) around(ctx context.Context, n node) (node, error) {
	return t.via(ctx, n, "function () { return this.parentElement || this.getRootNode().host }")
}

// via is the element a function of this one returns.
func (t *tab) via(ctx context.Context, n node, fn string) (node, error) {
	var obj struct{ Object remote }
	var up evalReply
	var d struct{ Node struct{ BackendNodeID int64 } }
	if t.b.Call(ctx, n.sid, "DOM.resolveNode", map[string]any{"backendNodeId": n.backend, "objectGroup": "hw"}, &obj) != nil ||
		t.b.Call(ctx, n.sid, "Runtime.callFunctionOn", map[string]any{"functionDeclaration": fn, "objectId": obj.Object.ObjectID, "objectGroup": "hw"}, &up) != nil ||
		t.b.Call(ctx, n.sid, "DOM.describeNode", map[string]any{"objectId": up.Result.ObjectID}, &d) != nil {
		if ctx.Err() != nil {
			return node{}, ctx.Err()
		}
		return node{}, errGone
	}
	return node{n.sid, d.Node.BackendNodeID}, nil
}

func (t *tab) ref(n node) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if r, ok := t.byNode[n]; ok {
		return r
	}
	r := fmt.Sprintf("e%d", t.s.nextRef.Add(1))
	t.refs[r], t.byNode[n] = n, r
	return r
}

var (
	refForm = regexp.MustCompile(`^e\d+$`)
	// The help writes this form as role:name, and an agent has typed the first word as it stands: role:button:Save.
	roleForm = regexp.MustCompile(`^(?:role:)?([A-Za-z]+):([^:].*)$`)
)

// locate finds the one element a target names: a ref from a snapshot, role:name,
// or a CSS selector. More than one match is refused, because a guess that clicks
// the wrong button reports success.
func (t *tab) locate(ctx context.Context, target string) (node, error) {
	if refForm.MatchString(target) {
		t.mu.Lock()
		n, ok := t.refs[target]
		t.mu.Unlock()
		if !ok {
			return node{}, api.Failf(api.ExitUsage, "%s is not on this page; run `handwheel snap` for current refs", target)
		}
		return n, nil
	}
	if m := roleForm.FindStringSubmatch(target); m != nil && targetable(m[1]) {
		find := t.roles
		if m[1] == "clickable" { // which is this tool's own word, and no role the page gave
			find = func(ctx context.Context) ([]found, error) {
				_, all, err := t.snapshot(ctx, nil, true, false)
				return all, err
			}
		}
		all, err := find(ctx)
		if err != nil {
			return node{}, err
		}
		var exact, part []found
		had := map[node]bool{}
		for _, f := range all {
			if f.role != m[1] || had[f.n] {
				continue
			}
			if strings.EqualFold(f.name, m[2]) {
				exact, had[f.n] = append(exact, f), true
			} else if strings.Contains(strings.ToLower(f.name), strings.ToLower(m[2])) {
				part, had[f.n] = append(part, f), true
			}
		}
		if len(exact) == 0 {
			exact = part
		}
		named := m[1] == "text" && len(exact) == 0
		if named { // words that are a control's own name are printed as that and not as text
			for _, f := range all {
				if f.role != "text" && actable[f.role] && strings.Contains(strings.ToLower(f.name), strings.ToLower(m[2])) && !slices.ContainsFunc(exact, func(o found) bool { return o.n == f.n }) {
					exact = append(exact, f)
				}
			}
		}
		switch len(exact) {
		case 0:
			return node{}, errNone
		case 1:
			if m[1] == "text" && !named {
				return t.around(ctx, exact[0].n)
			}
			return exact[0].n, nil
		}
		var refs []string
		for _, f := range exact[:min(len(exact), 8)] {
			refs = append(refs, fmt.Sprintf("%s %q", t.ref(f.n), api.Clip(f.name, 60)))
		}
		return node{}, ambiguous(target, len(exact), refs)
	}
	at, count, _, err := t.matching(ctx, target, t.rested())
	if err != nil {
		if errors.As(err, new(*jsError)) {
			if m := roleForm.FindStringSubmatch(target); m != nil {
				return node{}, api.Failf(api.ExitUsage, "%s is not a role a target may use, and %q is no CSS selector; use a ref, text:<words>, or a role such as button, link, textbox, checkbox, combobox or heading: button:Save", m[1], target)
			}
			return node{}, api.Failf(api.ExitUsage, "%q is not a ref, role:name or CSS selector", target)
		}
		return node{}, err
	}
	if count == 0 {
		return node{}, errNone
	}
	if count > 1 {
		var refs []string
		for _, w := range at {
			for i := 0; i < w.hits && len(refs) < 8; i++ {
				n, err := t.pick(ctx, w, target, i)
				if err != nil {
					break
				}
				var said string
				t.on(ctx, n, "function () { return (this.innerText || (this.type === 'password' ? '' : this.value) || '').trim().slice(0, 60) }", &said) //nolint:errcheck // a ref without its words still serves
				refs = append(refs, fmt.Sprintf("%s %q", t.ref(n), api.Clip(said, 60)))
			}
		}
		return node{}, ambiguous(target, count, refs)
	}
	return t.pick(ctx, at[0], target, 0)
}

// count is how many elements a target names, as locate would find them.
func (t *tab) count(ctx context.Context, target string) (int, error) {
	if refForm.MatchString(target) {
		_, err := t.locate(ctx, target)
		if err != nil {
			return 0, err
		}
		return 1, nil
	}
	_, err := t.locate(ctx, target)
	var f *api.Fail
	switch {
	case err == nil:
		return 1, nil
	case errors.Is(err, errNone):
		return 0, nil
	case errors.As(err, &f) && f.Many:
		return f.N, nil
	}
	return 0, err
}

func ambiguous(target string, n int, refs []string) error {
	return &api.Fail{Many: true, N: n, Code: api.ExitUsage, Msg: fmt.Sprintf("%s matches %d elements: %s", target, n, strings.Join(refs, ", "))}
}

// matches is what a selector finds in one document: in the page itself or, when that has
// none, in the shadow trees its components draw.
const matches = `((q) => {
  const all = [...document.querySelectorAll(q)]
  const look = (root) => { for (const e of root.querySelectorAll('*')) if (e.shadowRoot) { all.push(...e.shadowRoot.querySelectorAll(q)); look(e.shadowRoot) } }
  if (!all.length) look(document)
  return all
})`

// place is a document a selector was looked for in. world is 0 for the page's own.
type place struct {
	sid         string
	world, hits int
}

// matching finds where a selector matches, and how often: in the page or, when that has
// none, in its frames if they are asked about. The page comes first, so that what an advert
// holds never makes a selector of the page ambiguous. whole is false when a frame could not
// be asked: then nothing found is not nothing there.
func (t *tab) matching(ctx context.Context, selector string, inFrames bool) (at []place, count int, whole bool, err error) {
	top := place{sid: t.sid}
	if err := t.in(ctx, top, matches+"("+quoted(selector)+").length", &top.hits); err != nil || top.hits > 0 {
		return []place{top}, top.hits, true, err
	}
	if !inFrames {
		return nil, 0, true, nil
	}
	frames, whole, err := t.documents(ctx)
	if err != nil {
		return nil, 0, false, err
	}
	for _, f := range frames {
		if f.top {
			continue
		}
		w := place{sid: f.sid}
		c, cancel := context.WithTimeout(ctx, frameLimit)
		defer cancel()
		w.world, err = t.world(c, f)
		if err == nil {
			err = t.in(c, w, matches+"("+quoted(selector)+").length", &w.hits)
		}
		if err != nil { // it left, or is stuck: the others are still worth a look
			whole = whole && vanished(err)
			continue
		}
		if w.hits > 0 {
			at, count = append(at, w), count+w.hits
		}
	}
	if count > 0 {
		t.mu.Lock()
		if len(t.within) < 1000 {
			t.within[selector] = true
		}
		t.mu.Unlock()
	}
	return at, count, whole, ctx.Err()
}

// framed says whether a selector has named something in a frame of this page before.
func (t *tab) framed(selector string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.within[selector]
}

// rested says whether the page has had its time to put up what a selector asks for, so that
// a frame's element of the same name may be meant. It has when nothing has happened on it
// for 2 seconds, or the command has waited that long.
func (t *tab) rested() bool {
	const enough = 2 * time.Second
	t.s.mu.Lock()
	began := t.s.last
	t.s.mu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.usable() {
		return false
	}
	return time.Since(began) > enough || time.Since(t.stirred) > enough && time.Since(t.dom) > enough && time.Since(t.acted) > enough
}

// in runs JavaScript in one document.
func (t *tab) in(ctx context.Context, w place, expr string, out any) error {
	p := map[string]any{"expression": expr, "returnByValue": true}
	if w.world != 0 {
		p["contextId"] = w.world
	}
	var r evalReply
	err := t.b.Call(ctx, w.sid, "Runtime.evaluate", p, &r)
	if err == nil {
		err = r.err()
	}
	if err != nil || r.Result.Value == nil {
		return err
	}
	return json.Unmarshal(r.Result.Value, out)
}

// pick is the i-th element a selector matches in a document.
func (t *tab) pick(ctx context.Context, w place, selector string, i int) (node, error) {
	p := map[string]any{"expression": fmt.Sprintf("%s(%s)[%d]", matches, quoted(selector), i), "objectGroup": "hw"}
	if w.world != 0 {
		p["contextId"] = w.world
	}
	var r evalReply
	if err := t.b.Call(ctx, w.sid, "Runtime.evaluate", p, &r); err != nil {
		return node{}, err
	}
	var d struct{ Node struct{ BackendNodeID int64 } }
	if r.Result.ObjectID == "" {
		return node{}, errNone
	}
	if err := t.b.Call(ctx, w.sid, "DOM.describeNode", map[string]any{"objectId": r.Result.ObjectID}, &d); err != nil {
		return node{}, errNone
	}
	return node{w.sid, d.Node.BackendNodeID}, nil
}

// isRole says whether a target is a role and a name.
func isRole(target string) bool {
	m := roleForm.FindStringSubmatch(target)
	return m != nil && targetable(m[1])
}
