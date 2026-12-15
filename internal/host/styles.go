package host

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Abhijeet34/handwheel/internal/api"
)

type cssProperty struct {
	Name, Value, Text   string
	Important, Disabled bool
	ParsedOk            *bool
}

type cssStyle struct {
	CSSProperties []cssProperty
	StyleSheetID  string
	Range         *struct{ StartLine int }
}

type cssRules []struct {
	Rule struct {
		SelectorList struct{ Text string }
		Origin       string
		Style        cssStyle
		Media        []struct{ Text string }
	}
}

// claim is one declaration of a property: what it says, and who says it.
type claim struct {
	value, by string
	important bool
	ua        bool // the browser's own default
}

// handed down to an element from the ones around it, when nothing of its own says otherwise.
var inherited = words("color cursor direction font font-family font-size font-style font-variant font-weight letter-spacing line-height list-style list-style-type text-align text-indent text-transform visibility white-space word-break word-spacing overflow-wrap")

// claims adds what a style declares, in the order the browser gives: the later one wins,
// unless an earlier one is important and it is not.
func claims(all map[string][]claim, order *[]string, st cssStyle, by, only string, keep func(string) bool, ua bool) {
	for _, p := range st.CSSProperties {
		if p.Disabled || p.ParsedOk != nil && !*p.ParsedOk || !keep(p.Name) {
			continue
		}
		if only == "" && p.Text == "" || only != "" && p.Name != only && !strings.HasPrefix(p.Name, only+"-") {
			continue // without a question, what was written and not what it expands to
		}
		if all[p.Name] == nil {
			*order = append(*order, p.Name)
		}
		c := claim{strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(p.Value), "!important")), by, p.Important, ua}
		at := len(all[p.Name])
		for at > 0 && all[p.Name][at-1].important && !c.important {
			at--
		}
		all[p.Name] = slices.Insert(all[p.Name], at, c)
	}
}

// doCSS says which rule decides each property of an element, and which ones lost. The
// value alone, which a script can read, does not say where to change it.
func doCSS(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	n, err := t.one(ctx, o.Pos[0])
	if err != nil {
		return err
	}
	only := ""
	if len(o.Pos) == 2 {
		only = strings.ToLower(o.Pos[1])
	}
	t.mu.Lock()
	t.sheets = map[string]sheet{}
	t.mu.Unlock()
	for _, m := range []string{"DOM.enable", "CSS.enable"} {
		if err := t.b.Call(ctx, n.sid, m, nil, nil); err != nil {
			return err
		}
	}
	defer func() { // they report every change of the page for as long as they are on
		t.b.Send(n.sid, "CSS.disable", nil)
		t.b.Send(n.sid, "DOM.disable", nil)
	}()
	var ids struct{ NodeIDs []int64 }
	if err := t.b.Call(ctx, n.sid, "DOM.getDocument", map[string]any{"depth": 0}, nil); err != nil {
		return err
	}
	if err := t.b.Call(ctx, n.sid, "DOM.pushNodesByBackendIdsToFrontend", map[string]any{"backendNodeIds": []int64{n.backend}}, &ids); err != nil || len(ids.NodeIDs) == 0 {
		return api.Failf(api.ExitUsage, "%s is no longer on the page", o.Pos[0])
	}
	var got struct {
		InlineStyle, AttributesStyle cssStyle
		MatchedCSSRules              cssRules
		Inherited                    []struct {
			InlineStyle     cssStyle
			MatchedCSSRules cssRules
		}
	}
	if err := t.b.Call(ctx, n.sid, "CSS.getMatchedStylesForNode", map[string]any{"nodeId": ids.NodeIDs[0]}, &got); err != nil {
		return err
	}
	var now struct {
		ComputedStyle []struct{ Name, Value string }
	}
	if err := t.b.Call(ctx, n.sid, "CSS.getComputedStyleForNode", map[string]any{"nodeId": ids.NodeIDs[0]}, &now); err != nil {
		return err
	}
	computed := map[string]string{}
	for _, c := range now.ComputedStyle {
		computed[c.Name] = c.Value
	}
	rules := func(all map[string][]claim, order *[]string, list cssRules, from string, keep func(string) bool) {
		for _, m := range list {
			by := m.Rule.SelectorList.Text
			for _, q := range m.Rule.Media {
				by += " @media " + q.Text
			}
			claims(all, order, m.Rule.Style, api.Clip(by, 160)+t.sheetLine(m.Rule.Style, m.Rule.Origin)+from, only, keep, m.Rule.Origin == "user-agent")
		}
	}
	all, order := map[string][]claim{}, []string{}
	any := func(string) bool { return true }
	claims(all, &order, got.AttributesStyle, "an attribute", only, any, false)
	rules(all, &order, got.MatchedCSSRules, "", any)
	claims(all, &order, got.InlineStyle, "its style attribute", only, any, false)
	for _, up := range got.Inherited { // the nearest ancestor that says something decides
		mine, names := map[string][]claim{}, []string{}
		free := func(p string) bool { return all[p] == nil && (inherited[p] || strings.HasPrefix(p, "--")) }
		rules(mine, &names, up.MatchedCSSRules, ", inherited", free)
		claims(mine, &names, up.InlineStyle, "a style attribute, inherited", only, free, false)
		for _, p := range names {
			all[p] = mine[p]
			order = append(order, p)
		}
	}
	slices.Sort(order)
	var out []string
	for _, p := range order {
		list := all[p]
		if only == "" && !slices.ContainsFunc(list, func(c claim) bool { return !c.ua }) {
			continue // the browser's own defaults alone, unless one is asked about
		}
		win := list[len(list)-1]
		line := p + ": " + api.Clip(win.value, 200)
		if win.important {
			line += " !important"
		}
		if c := computed[p]; c != "" && c != win.value {
			line += " = " + api.Clip(c, 200)
		}
		out = append(out, line+"  <- "+win.by)
		for i := len(list) - 2; i >= 0; i-- {
			out = append(out, fmt.Sprintf("  not %s  <- %s", api.Clip(list[i].value, 200), list[i].by))
		}
	}
	if len(out) == 0 {
		r.Text = "no rule of the page says anything here"
		if only != "" && computed[only] != "" {
			r.Text = fmt.Sprintf("no rule sets %s; it is %q", only, computed[only])
		}
	}
	r.Page = strings.Join(out, "\n")
	return nil
}

type sheet struct {
	url  string
	line int
}

// sheetLine is where a rule stands, as file.css:12.
func (t *tab) sheetLine(st cssStyle, origin string) string {
	if origin == "user-agent" {
		return " (the browser's default)"
	}
	t.mu.Lock()
	sh := t.sheets[st.StyleSheetID]
	t.mu.Unlock()
	if st.Range == nil {
		return ""
	}
	name := sh.url[strings.LastIndexByte(sh.url, '/')+1:]
	if i := strings.IndexAny(name, "?#"); i >= 0 {
		name = name[:i]
	}
	return fmt.Sprintf("  %s:%d", api.FirstOf(api.Clip(name, 80), "the page"), sh.line+st.Range.StartLine+1)
}
