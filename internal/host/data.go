package host

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"strings"

	"github.com/Abhijeet34/handwheel/internal/api"
)

const tables = "table, [role=grid], [role=treegrid], [role=table]"

// gridOf is a table as rows of words. A cell that spans several columns or rows is
// repeated in each, so that every row has its values under the right heading. Rows a page
// keeps folded away are read too, and counted, as nobody looking at the page sees them.
// A grid made of plain elements with roles says by number which row and column a cell is:
// it may draw its fixed columns apart from the rest, and only the rows in view.
const gridOf = `function (head) {
  const t = this.closest(` + "'" + tables + "'" + `)
  if (!t) return null
  if (t.localName !== 'table') {
    const all = new Map(), of = (e) => e.closest('[role=grid], [role=treegrid], [role=table]') === t
    let n = 0, cells = 0
    for (const r of t.querySelectorAll('[role=row]')) {
      if (!of(r)) continue
      const at = +r.ariaRowIndex || 'n' + n++, row = all.get(at) || []
      let x = 0
      for (const c of r.querySelectorAll('[role=cell], [role=gridcell], [role=columnheader], [role=rowheader]')) {
        if (c.closest('[role=row]') !== r) continue
        const y = +c.ariaColIndex ? +c.ariaColIndex - 1 : x
        row[Math.min(y, 1000)] = (c.checkVisibility() ? c.innerText : c.textContent).trim().replace(/\s+/g, ' '); x = y + 1
      }
      if (row.length) all.set(at, row)
      if ((cells += row.length) > 200000) throw new Error('too big')
    }
    const rows = [...all].sort((a, b) => (+a[0] || 0) - (+b[0] || 0)).map((r) => Array.from(r[1], (c) => c ?? ''))
    return { hidden: 0, count: Math.max(+t.ariaRowCount || 0, rows.length), drawn: rows.length, rows: head ? rows.slice(0, 1) : rows }
  }
  const out = []
  let hidden = 0, cells = 0
  // A span ends with its section, as the browser draws it.
  for (const part of [t.tHead, ...t.tBodies, t.tFoot].filter(Boolean).concat(t.querySelectorAll(':scope > tr').length ? [t] : [])) {
    const rows = [...part.rows].filter((r) => r.parentElement === part || part === t && r.parentElement === t), top = out.length
    rows.forEach((r, y) => {
      if (head && out.length > top + y) return
      const row = out[top + y] ||= []
      let x = 0
      for (const c of r.cells) {
        while (row[x] !== undefined) x++
        const seen = c.checkVisibility({ visibilityProperty: true })
        const words = (seen ? c.innerText : c.textContent).trim().replace(/\s+/g, ' ')
        if (!seen && words) hidden++
        const down = Math.max(1, Math.min(c.rowSpan || rows.length - y, rows.length - y)), across = Math.max(1, Math.min(c.colSpan, 100))
        for (let i = 0; i < down; i++) for (let j = 0; j < across; j++) (out[top + y + i] ||= [])[x + j] = words
        x += across
        if ((cells += down * across) > 200000) throw new Error('too big')
      }
    })
    if (head && out.length) break
  }
  return { hidden, count: t.rows.length, rows: out.slice(0, head ? 1 : out.length).map((r) => Array.from(r, (c) => c ?? '')) }
}`

type grid struct {
	Rows          [][]string
	Hidden, Count int
	Drawn         int // rows of a grid that are on the page now
}

// published is what a page says about itself for other programs to read.
const published = `(() => {
  const out = []
  for (const s of document.querySelectorAll('script[type="application/ld+json"]')) {
    try { out.push(JSON.stringify(JSON.parse(s.textContent))) } catch {}
  }
  for (const m of document.querySelectorAll('meta[content]')) {
    const name = m.getAttribute('property') || m.name
    if (/^(og:|article:|product:|twitter:|description$|author$|keywords$)/.test(name)) out.push(name + ': ' + m.content)
  }
  for (const l of document.querySelectorAll('link[rel=alternate][type*=rss], link[rel=alternate][type*=atom], link[rel=alternate][type*=json]')) out.push('feed: ' + l.href)
  return out
})()`

func doData(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	if len(o.Pos) == 1 {
		n, err := t.one(ctx, o.Pos[0])
		if err != nil {
			return err
		}
		var g *grid
		if err := t.on(ctx, n, gridOf, &g, false); err != nil {
			if errors.As(err, new(*jsError)) {
				return api.Failf(api.ExitUsage, "that table has over 200000 cells once its spans are counted; read a part with `handwheel text`")
			}
			return err
		}
		if g == nil {
			return api.Failf(api.ExitUsage, "%s is not in a table; `handwheel data` with no target lists the tables", o.Pos[0])
		}
		if g.Hidden > 0 {
			t.note("%d cells of it are hidden on the page", g.Hidden)
		}
		if g.Drawn > 0 && g.Count > g.Drawn {
			t.note("the table says it has %d rows and holds %d of them now; `handwheel scroll down %s` brings the next", g.Count, g.Drawn, o.Pos[0])
		}
		r.Page, err = written(g.Rows)
		return err
	}
	var said []string
	if err := t.apart(ctx, published, &said); err != nil {
		return err
	}
	var doc struct{ Root struct{ BackendNodeID int64 } }
	if err := t.call(ctx, "DOM.getDocument", map[string]any{"depth": 0}, &doc); err != nil {
		return err
	}
	root := node{t.sid, doc.Root.BackendNodeID}
	var count int
	if err := t.on(ctx, root, `function () { return this.querySelectorAll('`+tables+`').length }`, &count); err != nil {
		return err
	}
	var out []string
	for i := range min(count, 50) {
		n, err := t.via(ctx, root, fmt.Sprintf(`function () { return this.querySelectorAll('%s')[%d] }`, tables, i))
		if err != nil {
			break // the page is changing; what was found still stands
		}
		var g grid
		if err := t.on(ctx, n, gridOf, &g, true); err != nil {
			break
		}
		head := ""
		if len(g.Rows) > 0 {
			head = api.Clip(strings.Join(g.Rows[0], " | "), 120)
		}
		out = append(out, fmt.Sprintf("table, %d rows [%s]: %s", g.Count, t.ref(n), head))
	}
	if r.Page = strings.Join(append(out, said...), "\n"); r.Page == "" {
		r.Text = "no tables, and nothing the page publishes about itself"
	}
	return nil
}

func written(rows [][]string) (string, error) {
	var b bytes.Buffer
	err := csv.NewWriter(&b).WriteAll(rows)
	return strings.TrimRight(b.String(), "\n"), err
}
