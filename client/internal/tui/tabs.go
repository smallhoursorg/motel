package tui

import (
	"slices"
	"strconv"
	"time"

	"github.com/smallhoursorg/motel/client/internal/termtext"
	"github.com/smallhoursorg/motel/client/internal/tui/door"
	"github.com/smallhoursorg/motel/client/internal/tui/model"
)

// tabs are the tab row's tabs, in its order: each its first screen and
// its word. The box's metrics open over the box screen, in its tab; an
// app's screens open in the apps tab.
var tabs = []tabEntry{
	{model.ScreenBox, "box"},
	{model.ScreenApps, "apps"},
	{model.ScreenAlerts, "alerts"},
	{model.ScreenBackups, "backups"},
	{model.ScreenRules, "rules"},
	{model.ScreenMe, "me"},
}

type tabEntry struct {
	screen model.Screen
	word   string
}

// place is what a tab keeps while another is in front: its stack of
// views, the first its tab's own screen, and where each page view on it
// was left scrolled, by its place in the stack.
type place struct {
	stack   []model.View
	scrolls map[int]scrolled
}

type scrolled struct {
	v   model.View
	row int
}

// tabAt is the index in tabs of the tab whose first screen is s; -1 for
// none.
func tabAt(s model.Screen) int {
	return slices.IndexFunc(tabs, func(t tabEntry) bool { return t.screen == s })
}

// newPlaces is every tab on its first screen alone.
func newPlaces() map[model.Screen]*place {
	ps := map[model.Screen]*place{}
	for _, t := range tabs {
		ps[t.screen] = &place{stack: []model.View{{Screen: t.screen}}, scrolls: map[int]scrolled{}}
	}
	return ps
}

// here is the tab in front's place.
func (u *UI) here() *place { return u.places[u.tab] }

// stack is the tab in front's stack.
func (u *UI) stack() []model.View { return u.here().stack }

// atFirst says the view in front is its tab's first screen, which the
// tab row already names.
func (u *UI) atFirst() bool {
	st := u.stack()
	return len(st) == 1 && st[0].Screen == u.tab
}

// mayView says the person may view tab: apps and me anyone, the rest a
// viewer of the box.
func (u *UI) mayView(tab model.Screen) bool {
	return tab == model.ScreenApps || tab == model.ScreenMe || u.S.BoxViewer()
}

// toTab is a digit, Tab or Shift-Tab: tab as it was left. One the
// person may not view opens nothing, and the : line's row says why.
func (u *UI) toTab(tab model.Screen) {
	if !u.mayView(tab) {
		says := tabName(tab) + " is for a viewer of the box; " + tabName(model.ScreenMe) + " lists your roles"
		if !u.S.Trusted() {
			says = "not known yet whether you view the box: whoami has not said"
		}
		u.notice = model.Line{{T: termtext.From(says), C: model.Warn}}
		return
	}
	if tab == u.tab {
		return
	}
	u.tab = tab
	u.overlay = 0
	u.show()
}

// tabName is tab's digit and word, as the tab row has them.
func tabName(tab model.Screen) string {
	return strconv.Itoa(tabAt(tab)+1) + " " + tabs[tabAt(tab)].word
}

// stepTab is Tab (1) and Shift-Tab (-1): the next tab the person may view,
// round the row.
func (u *UI) stepTab(by int) {
	n := len(tabs)
	at := tabAt(u.tab)
	for k := 1; k < n; k++ {
		if t := tabs[((at+by*k)%n+n)%n].screen; u.mayView(t) {
			u.toTab(t)
			return
		}
	}
}

// goTo is a : word: tab afresh, on vs, its views left as esc leaves
// them; typed where it would change nothing, the tab in front on vs as
// it stands, it changes nothing.
func (u *UI) goTo(tab model.Screen, vs ...model.View) {
	p := u.places[tab]
	if tab == u.tab && slices.Equal(p.stack, vs) {
		return
	}
	u.cut(p, 0)
	p.stack = vs
	u.tab = tab
	u.overlay = 0
	u.show()
}

// tabLine is the tab row at w cells: each tab's digit and word, the one
// in front (front, an index in tabs) in [ ] and reversed, so it reads
// without colour or reverse video, one the person may not view (shut)
// dim, and the alerts tab's count after its word (mark, nil for none).
// On a stop screen (inert) every tab is dim. Under 80 columns the tabs
// are one space apart, two from 80; narrower than the words allow, the
// tabs not in front lose their words and keep their digits.
func tabLine(front int, shut func(int) bool, inert bool, mark model.Line, w int) model.Line {
	full, short := make([]model.Line, len(tabs)), make([]model.Line, len(tabs))
	for i, t := range tabs {
		c := model.Plain
		switch {
		case inert || shut(i):
			c = model.Dim
		case i == front:
			c = model.Chosen
		}
		d := strconv.Itoa(i + 1)
		word := d + " " + t.word
		if i == front {
			word = "[" + word + "]"
		}
		full[i] = model.Line{{T: termtext.From(word), C: c}}
		short[i] = model.Line{{T: termtext.From(d), C: c}}
		if i == front {
			short[i] = full[i]
		}
		if t.screen == model.ScreenAlerts && mark != nil && c != model.Dim {
			full[i] = append(append(full[i], model.Seg{T: termtext.From(" ")}), mark...)
			short[i] = append(append(short[i], model.Seg{T: termtext.From(" ")}), mark...)
		}
	}
	join := func(ls []model.Line, sep string) model.Line {
		var out model.Line
		for i, l := range ls {
			if i > 0 {
				out = append(out, model.Seg{T: termtext.From(sep)})
			}
			out = append(out, l...)
		}
		return out
	}
	tries := []model.Line{join(full, " "), join(short, " ")}
	if w >= 80 {
		tries = append([]model.Line{join(full, "  ")}, tries...)
	}
	for _, l := range tries {
		if l.Width(door.Width) <= w {
			return l
		}
	}
	return tries[len(tries)-1].Cut(w, door.Width)
}

// tabRow is the tab row as this frame draws it. The alerts tab's count
// is the title bar's, from the reads already made, and only where the
// person may view the box's alerts: for anyone else it counts their
// apps' alerts.
func (u *UI) tabRow(now time.Time) model.Line {
	top := u.top().Screen
	inert := top == model.ScreenRefused || top == model.ScreenStopHelp
	var mark model.Line
	if u.S.BoxViewer() {
		mark = u.S.Mark(now).Tiny
	}
	shut := func(i int) bool { return !u.mayView(tabs[i].screen) }
	return tabLine(tabAt(u.tab), shut, inert, mark, u.w)
}
