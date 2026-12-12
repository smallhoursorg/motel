package tui

import (
	"context"
	"slices"
	"testing"

	"github.com/gdamore/tcell/v2"

	"github.com/smallhoursorg/motel/client/internal/tui/model"
)

// TestBoxWideWordsTakeEachOthersPlace: a box-wide : word (me, box,
// backups, alerts, rules and metrics alone) takes the place of the
// box-wide views on top, so esc goes back to the screen the first was
// typed over: the apps list, or an app's screen. Typed on its own view
// it changes nothing.
func TestBoxWideWordsTakeEachOthersPlace(t *testing.T) {
	apps := model.View{Screen: model.ScreenApps}
	for _, under := range [][]model.View{{apps}, {apps, app("blog")}} {
		h := start(t, 100, 30, nil)
		if len(under) > 1 {
			h.open(under[1])
		}
		for _, c := range []struct {
			typed string
			want  []model.View
		}{
			{"box", []model.View{{Screen: model.ScreenBox}}},
			{"alerts", []model.View{{Screen: model.ScreenAlerts}}},
			{"me", []model.View{{Screen: model.ScreenMe}}},
			{"backups", []model.View{{Screen: model.ScreenBackups}}},
			{"rules", []model.View{{Screen: model.ScreenRules}}},
			{"metrics", []model.View{{Screen: model.ScreenBox}, {Screen: model.ScreenBoxMetrics, Range: "1h"}}},
			{"metrics", []model.View{{Screen: model.ScreenBox}, {Screen: model.ScreenBoxMetrics, Range: "1h"}}},
			{"whoami", []model.View{{Screen: model.ScreenMe}}},
			{"me", []model.View{{Screen: model.ScreenMe}}},
		} {
			h.press(":", c.typed, tcell.KeyEnter)
			if st, want := h.stack(), append(slices.Clone(under), c.want...); !slices.Equal(st, want) {
				t.Fatalf("over %+v, :%s: stack %+v, want %+v", under, c.typed, st, want)
			}
		}
		h.press(tcell.KeyEscape)
		if st := h.stack(); !slices.Equal(st, under) {
			t.Errorf("over %+v, esc after the box's views: stack %+v", under, st)
		}
	}
}

// TestAppsIsHome: :apps goes back to the apps list at the bottom of the
// stack, from any depth, rather than pushing a second list; a record
// left so is left as esc leaves it, its read in flight cancelled.
func TestAppsIsHome(t *testing.T) {
	h := start(t, 100, 30, nil)
	h.open(app("shop"))
	h.press(":", "box", tcell.KeyEnter, ":", "rules shop", tcell.KeyEnter)
	left := model.Job{Kind: model.KDeploy, App: "shop", Version: "e9a0b3f2c118"}
	h.on(func() { h.u.open(model.View{Screen: model.ScreenRecord, App: "shop", Version: left.Version}) })
	j, took, _ := h.s.Engine.Take(h.now)
	if !took || j != left {
		t.Fatalf("took %v %v, want the record's read", j, took)
	}
	cancelled := false
	h.s.Engine.Started(func() { cancelled = true })
	h.press(":", "apps", tcell.KeyEnter)
	if st := h.stack(); !slices.Equal(st, []model.View{{Screen: model.ScreenApps}}) {
		t.Errorf(":apps: stack %+v", st)
	}
	if !cancelled {
		t.Error(":apps left a record whose read was in flight, and did not cancel it")
	}
	h.s.Engine.Done(left, h.now, context.Canceled)
	h.press(":", "apps", tcell.KeyEnter)
	if st := h.stack(); !slices.Equal(st, []model.View{{Screen: model.ScreenApps}}) {
		t.Errorf(":apps on the list: stack %+v", st)
	}
}

// TestRulesFromTheApp: r on an app's screen opens its rules over it,
// and esc goes back to it.
func TestRulesFromTheApp(t *testing.T) {
	h := start(t, 100, 30, nil)
	h.open(app("shop"))
	h.press("r")
	want := []model.View{{Screen: model.ScreenApps}, app("shop"), {Screen: model.ScreenAppRules, App: "shop"}}
	if st := h.stack(); !slices.Equal(st, want) {
		t.Fatalf("r: stack %+v, want %+v", st, want)
	}
	h.press(tcell.KeyEscape)
	if v := h.top(); v != app("shop") {
		t.Errorf("esc went to %+v", v)
	}
}

// TestPagesKeepTheirScroll: a page screen scrolled down stays where it
// was across c, y, ?, the : line, and a return to it from a view opened
// over it; the frame drawn is the same. Opened afresh, it starts at the
// top.
func TestPagesKeepTheirScroll(t *testing.T) {
	h := start(t, 60, 16, nil)
	h.press(":", "rules", tcell.KeyEnter)
	h.press(tcell.KeyDown, tcell.KeyDown, tcell.KeyDown)
	offset := func() int {
		var off int
		h.on(func() { off, _ = h.u.page.GetScrollOffset() })
		return off
	}
	if offset() != 3 {
		t.Fatalf("↓ three times on the box's rules: offset %d; the fixture's page is too short to scroll", offset())
	}
	scrolled := h.screen()
	for _, keys := range [][]any{
		{"c", tcell.KeyEscape},
		{"y", tcell.KeyEscape},
		{"?", tcell.KeyEscape},
		{":", tcell.KeyEscape},
		{":", "rules", tcell.KeyEnter},
		{":", "status blog", tcell.KeyEnter, tcell.KeyEscape},
	} {
		h.press(keys...)
		if v := h.top(); v.Screen != model.ScreenRules {
			t.Fatalf("after %q: on %+v", keys, v)
		}
		if off := offset(); off != 3 {
			t.Errorf("after %q: offset %d, want 3", keys, off)
		}
		if s := h.screen(); s != scrolled {
			t.Errorf("after %q the frame is:\n%s\nwant:\n%s", keys, s, scrolled)
		}
	}
	h.press(tcell.KeyEscape, ":", "rules", tcell.KeyEnter)
	if off := offset(); off != 0 {
		t.Errorf("the box's rules opened afresh: offset %d, want 0", off)
	}
	h.press(tcell.KeyDown, tcell.KeyDown)
	h.press(":", "alerts", tcell.KeyEnter)
	if off := offset(); off != 0 {
		t.Errorf(":alerts in the rules' place: offset %d, want 0", off)
	}
}
