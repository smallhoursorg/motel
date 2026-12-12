package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"github.com/smallhoursorg/motel/client/internal/tui/demo"
	"github.com/smallhoursorg/motel/client/internal/tui/model"
)

// appsOnly makes the person a viewer of one app, not of the box.
func appsOnly(f *demo.Fake) {
	f.Body("whoami.json", `{"name":"bob@example.com","key":"SHA256:SAMPLE0000000000000000000000000000000000000","roles":[{"role":"viewer","scope":"app:blog"}],"box":"deploy.example.com","version":"v0.7.0","protocol":1,"token_expires_at":"@9m"}`)
}

// tab is the tab in front.
func (h *harness) tab() model.Screen {
	var t model.Screen
	h.on(func() { t = h.u.tab })
	return t
}

// tabCell is one cell of the tab row as drawn: its text, and whether it
// is dim or reversed.
type tabCell struct {
	s        string
	dim, rev bool
}

// tabRowCells is the tab row read from the screen's cells, where the
// frame laid it out.
func tabRowCells(h *harness) (text string, cells []tabCell) {
	done := make(chan struct{})
	h.u.App.QueueUpdate(func() {
		defer close(done)
		w, _ := h.scr.Size()
		_, y, _, _ := h.u.tabs.GetRect()
		for x := 0; x < w; {
			s, st, cw := h.scr.Get(x, y)
			_, _, a := st.Decompose()
			cells = append(cells, tabCell{s, a&tcell.AttrDim != 0, a&tcell.AttrReverse != 0})
			x += max(cw, 1)
		}
		text = cellRow(h.scr, y, 0, w).text
	})
	<-done
	return text, cells
}

// tabStyle is how the tab row draws label's first cell: dim, reversed,
// or neither; ok is false when the row has no such label.
func tabStyle(text string, cells []tabCell, label string) (dim, rev bool, ok bool) {
	i := strings.Index(text, label)
	if i < 0 {
		return false, false, false
	}
	at := len([]rune(text[:i]))
	return cells[at].dim, cells[at].rev, true
}

// TestTabOrderAndKeys: the tab row is the six tabs in their order under
// the title, apps in front at a start; each digit opens its tab, Tab and
// Shift-Tab step round the row; no other key changes the tab.
func TestTabOrderAndKeys(t *testing.T) {
	h := start(t, 100, 30, nil)
	if row, _ := tabRowCells(h); row != "1 box  [2 apps]  3 alerts ✖2  4 backups  5 rules  6 me" {
		t.Errorf("the tab row is drawn %q", row)
	}
	if rows := screenRows(h); !strings.HasPrefix(rows[1].text, "1 box") {
		t.Errorf("the row under the title is %q", rows[1].text)
	}
	if tb := h.tab(); tb != model.ScreenApps {
		t.Fatalf("a run opens on tab %d, not apps", tb)
	}
	order := []model.Screen{model.ScreenBox, model.ScreenApps, model.ScreenAlerts, model.ScreenBackups, model.ScreenRules, model.ScreenMe}
	for i, s := range order {
		h.press(string(rune('1' + i)))
		if tb, v := h.tab(), h.top(); tb != s || v.Screen != s {
			t.Errorf("%d opened tab %d on %+v, want %d", i+1, tb, v, s)
		}
	}
	h.press("2")
	for _, want := range []model.Screen{model.ScreenAlerts, model.ScreenBackups, model.ScreenRules, model.ScreenMe, model.ScreenBox, model.ScreenApps} {
		h.press(tcell.KeyTab)
		if tb := h.tab(); tb != want {
			t.Errorf("Tab went to %d, want %d", tb, want)
		}
	}
	for _, want := range []model.Screen{model.ScreenBox, model.ScreenMe, model.ScreenRules} {
		h.press(tcell.KeyBacktab)
		if tb := h.tab(); tb != want {
			t.Errorf("Shift-Tab went to %d, want %d", tb, want)
		}
	}
	h.press("2")
	for _, k := range []any{tcell.KeyLeft, tcell.KeyRight, tcell.KeyUp, tcell.KeyDown, "!", "@", "#", "7", "0"} {
		h.press(k)
		if tb := h.tab(); tb != model.ScreenApps {
			t.Errorf("%v moved to tab %d", k, tb)
		}
	}
	h.on(func() {
		h.u.key(tcell.NewEventKey(tcell.KeyRune, '3', tcell.ModShift))
		h.u.key(tcell.NewEventKey(tcell.KeyRight, 0, tcell.ModShift))
	})
	if tb := h.tab(); tb != model.ScreenAlerts {
		t.Errorf("a digit with Shift is that digit: tab %d", tb)
	}
}

// TestTabAsLeftAndWordAfresh: a digit opens a tab as it was left, its
// screens and its scroll, and help open over it; a : word opens its tab
// afresh, on the word's screen, and an app's word opens the apps tab
// whichever tab it is typed in, the tab it was typed in left as it was.
func TestTabAsLeftAndWordAfresh(t *testing.T) {
	h := start(t, 60, 16, nil)
	offset := func() int {
		var off int
		h.on(func() { off, _ = h.u.page.GetScrollOffset() })
		return off
	}
	h.press(tcell.KeyEnter) // the first row's app
	opened := h.stack()
	if len(opened) != 2 || opened[1].Screen != model.ScreenApp {
		t.Fatalf("enter on the list: %+v", opened)
	}
	h.press("1", "2")
	if st := h.stack(); !slices.Equal(st, opened) {
		t.Errorf("1 then 2: the apps tab is %+v, want %+v as it was left", st, opened)
	}
	h.press("3", tcell.KeyDown, tcell.KeyDown, "?")
	h.press("2", "3")
	if v := h.top(); v.Screen != model.ScreenHelp {
		t.Errorf("help opened over the alerts tab is not there on a return: %+v", v)
	}
	h.press(tcell.KeyEscape)
	if v, off := h.top(), offset(); v.Screen != model.ScreenAlerts || off != 2 {
		t.Errorf("esc from help: %+v at offset %d, want the alerts at 2", v, off)
	}
	h.press(":", "status shop", tcell.KeyEnter)
	if tb, st := h.tab(), h.stack(); tb != model.ScreenApps || !slices.Equal(st, []model.View{{Screen: model.ScreenApps}, app("shop")}) {
		t.Errorf(":status shop on the alerts tab: tab %d, %+v", tb, st)
	}
	h.press("3")
	if v, off := h.top(), offset(); v.Screen != model.ScreenAlerts || off != 2 {
		t.Errorf("the alerts tab after :status shop: %+v at offset %d, want as it was left", v, off)
	}
	h.press("2", ":", "alerts", tcell.KeyEnter)
	if tb, off := h.tab(), offset(); tb != model.ScreenAlerts || off != 0 {
		t.Errorf(":alerts: tab %d at offset %d, want the alerts tab afresh", tb, off)
	}
	h.press(":", "deploys blog e9a0b3f2c118", tcell.KeyEnter)
	want := []model.View{{Screen: model.ScreenApps}, app("blog"), record("blog", "e9a0b3f2c118")}
	if tb, st := h.tab(), h.stack(); tb != model.ScreenApps || !slices.Equal(st, want) {
		t.Errorf(":deploys: tab %d, %+v", tb, st)
	}
	h.press("5", ":", "rules shop", tcell.KeyEnter)
	want = []model.View{{Screen: model.ScreenApps}, app("shop"), {Screen: model.ScreenAppRules, App: "shop"}}
	if tb, st := h.tab(), h.stack(); tb != model.ScreenApps || !slices.Equal(st, want) {
		t.Errorf(":rules shop: tab %d, %+v", tb, st)
	}
	h.press("4", ":", "apps", tcell.KeyEnter)
	if tb, st := h.tab(), h.stack(); tb != model.ScreenApps || !slices.Equal(st, []model.View{{Screen: model.ScreenApps}}) {
		t.Errorf(":apps: tab %d, %+v", tb, st)
	}
}

// TestEscInsideTheTab: esc goes back inside the tab in front only: on a
// tab's first screen it does nothing, and it never changes the tab.
func TestEscInsideTheTab(t *testing.T) {
	h := start(t, 100, 30, nil)
	for i := range tabs {
		h.press(string(rune('1'+i)), tcell.KeyEscape, tcell.KeyEscape)
		if tb, st := h.tab(), h.stack(); tb != tabs[i].screen || !slices.Equal(st, []model.View{{Screen: tabs[i].screen}}) {
			t.Errorf("esc on tab %d's first screen: tab %d, %+v", i+1, tb, st)
		}
	}
	h.press("1", "g", tcell.KeyEscape)
	if tb, st := h.tab(), h.stack(); tb != model.ScreenBox || !slices.Equal(st, []model.View{{Screen: model.ScreenBox}}) {
		t.Errorf("g then esc on the box screen: tab %d, %+v", tb, st)
	}
	h.press(":", "deploys blog e9a0b3f2c118", tcell.KeyEnter, tcell.KeyEscape)
	if tb, v := h.tab(), h.top(); tb != model.ScreenApps || v != app("blog") {
		t.Errorf("esc on a record: tab %d, %+v", tb, v)
	}
	h.press(tcell.KeyEscape, tcell.KeyEscape, tcell.KeyEscape)
	if tb, v := h.tab(), h.top(); tb != model.ScreenApps || v.Screen != model.ScreenApps {
		t.Errorf("esc past the apps list: tab %d, %+v", tb, v)
	}
}

// TestDimTabs: for a person who is not a viewer of the box, the tabs
// but apps and me are dim and the alerts tab has no count; a digit for
// one opens nothing, asks nothing, and says why on the : line's row,
// whole at 60 columns; Tab and Shift-Tab skip them.
func TestDimTabs(t *testing.T) {
	h := start(t, 60, 16, appsOnly)
	text, cells := tabRowCells(h)
	if text != "1 box [2 apps] 3 alerts 4 backups 5 rules 6 me" {
		t.Errorf("the tab row is drawn %q", text)
	}
	for _, c := range []struct {
		label string
		dim   bool
	}{{"1 box", true}, {"[2 apps]", false}, {"3 alerts", true}, {"4 backups", true}, {"5 rules", true}, {"6 me", false}} {
		if dim, _, ok := tabStyle(text, cells, c.label); !ok || dim != c.dim {
			t.Errorf("%s: dim %v, want %v", c.label, dim, c.dim)
		}
	}
	for _, d := range []string{"1", "3", "4", "5"} {
		before := len(h.fake.Calls)
		h.press(d)
		if tb, v := h.tab(), h.top(); tb != model.ScreenApps || v.Screen != model.ScreenApps {
			t.Errorf("%s opened tab %d, %+v", d, tb, v)
		}
		if n := len(h.fake.Calls) - before; n != 0 {
			t.Errorf("%s made %d reads", d, n)
		}
		i := int(d[0] - '1')
		says := d + " " + tabs[i].word + " is for a viewer of the box; 6 me lists your roles"
		if got := frameRows(h).crumb.text; got != says {
			t.Errorf("%s: the : line's row says %q, want %q", d, got, says)
		}
	}
	h.press(tcell.KeyTab)
	if tb := h.tab(); tb != model.ScreenMe {
		t.Errorf("Tab from apps went to %d, want me", tb)
	}
	h.press(tcell.KeyTab)
	if tb := h.tab(); tb != model.ScreenApps {
		t.Errorf("Tab from me went to %d, want apps", tb)
	}
	h.press(tcell.KeyBacktab)
	if tb := h.tab(); tb != model.ScreenMe {
		t.Errorf("Shift-Tab from apps went to %d, want me", tb)
	}
}

// TestAlertsTabCount: the alerts tab carries the count the title bar
// shows, from the reads already made: drawing it reads nothing.
func TestAlertsTabCount(t *testing.T) {
	h := start(t, 80, 24, nil)
	text, _ := tabRowCells(h)
	title := screenRows(h)[0].text
	if !strings.Contains(text, "3 alerts ✖2") || !strings.HasPrefix(title, "✖ 2 firing") {
		t.Errorf("the tab row is %q under the title %q", text, title)
	}
	before := len(h.fake.Calls)
	for _, k := range []string{"3", "2", "6", "2"} {
		h.press(k)
		h.sync()
	}
	for _, c := range h.fake.Calls[before:] {
		t.Errorf("drawing the tabs read %+v", c.Job)
	}
}

// TestCrumbAtTheFirstScreen: on a tab's first screen the crumb's left
// side is empty, its right side the screen's summary or age; deeper in a
// tab it is the path.
func TestCrumbAtTheFirstScreen(t *testing.T) {
	h := start(t, 80, 24, nil)
	for i := range tabs {
		h.press(string(rune('1' + i)))
		crumb := frameRows(h).crumb.text
		if !strings.HasPrefix(crumb, " ") || strings.HasPrefix(strings.TrimSpace(crumb), tabs[i].word) {
			t.Errorf("tab %d's first screen: the crumb is %q", i+1, crumb)
		}
	}
	for _, c := range []struct {
		keys []any
		path string
	}{
		{[]any{"2", ":", "status blog", tcell.KeyEnter}, "apps › blog "},
		{[]any{"r"}, "apps › blog › rules "},
		{[]any{"1", "g"}, "box › metrics 1h "},
		{[]any{"?"}, "help "},
	} {
		h.press(c.keys...)
		if crumb := frameRows(h).crumb.text; !strings.HasPrefix(crumb, c.path) {
			t.Errorf("after %q the crumb is %q, want %q first", c.keys, crumb, c.path)
		}
	}
}

// TestStopScreenTabs: on a stop screen the tab row is drawn dim, the tab
// in front still in [ ], and no digit or Tab opens anything, from it or
// from help over it.
func TestStopScreenTabs(t *testing.T) {
	h := start(t, 60, 16, nil)
	h.press("3")
	h.fake.Set("whoami", &model.Failure{Kind: model.FailSignedOut, Message: "no"})
	h.now = h.now.Add(model.MeAlways)
	h.pump()
	if h.top().Screen != model.ScreenRefused {
		t.Fatalf("not stopped: %+v", h.top())
	}
	text, cells := tabRowCells(h)
	if !strings.Contains(text, "[3 alerts]") {
		t.Errorf("the tab row on the stop is %q", text)
	}
	for i, c := range cells {
		if c.s != " " && c.s != "" && (!c.dim || c.rev) {
			t.Errorf("the tab row on the stop: cell %d %q is dim %v, reversed %v", i, c.s, c.dim, c.rev)
		}
	}
	below := h.stack()
	for _, keys := range [][]any{{"1", "2", tcell.KeyTab, tcell.KeyBacktab}, {"?", "1", "2", tcell.KeyTab, tcell.KeyBacktab, tcell.KeyEscape}} {
		h.press(keys...)
		if tb, st := h.tab(), h.stack(); tb != model.ScreenAlerts || !slices.Equal(st, below) {
			t.Errorf("after %q on the stop: tab %d, %+v", keys, tb, st)
		}
	}
}

// TestTabRowWidths: the tab row whole at 60 columns, the tabs one space
// apart below 80 and two from 80; narrower than the words allow, the
// tabs not in front keep their digits alone.
func TestTabRowWidths(t *testing.T) {
	mark := ownLine("✖2")
	open := func(int) bool { return false }
	for _, c := range []struct {
		w     int
		front int
		want  string
	}{
		{60, 1, "1 box [2 apps] 3 alerts ✖2 4 backups 5 rules 6 me"},
		{79, 3, "1 box 2 apps 3 alerts ✖2 [4 backups] 5 rules 6 me"},
		{80, 1, "1 box  [2 apps]  3 alerts ✖2  4 backups  5 rules  6 me"},
		{100, 5, "1 box  2 apps  3 alerts ✖2  4 backups  5 rules  [6 me]"},
		{48, 1, "1 [2 apps] 3 ✖2 4 5 6"},
		{30, 3, "1 2 3 ✖2 [4 backups] 5 6"},
	} {
		if got := tabLine(c.front, open, false, mark, c.w).Text(); got != c.want {
			t.Errorf("%d columns: %q, want %q", c.w, got, c.want)
		}
	}
	for _, w := range []int{60, 70} {
		h := start(t, w, 16, nil)
		if row, _ := tabRowCells(h); row != "1 box [2 apps] 3 alerts ✖2 4 backups 5 rules 6 me" {
			t.Errorf("%d columns: the tab row is drawn %q", w, row)
		}
	}
}
