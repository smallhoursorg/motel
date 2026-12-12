package tui

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"github.com/smallhoursorg/motel/client/internal/tui/model"
)

// TestBoxWideWordsTakeEachOthersPlace: a box-wide : word (me, box,
// backups, alerts, rules and metrics alone) takes the place of the
// box-wide views and help on top, so esc goes back to the screen the
// first was typed over: the apps list, or an app's screen. Typed on its
// own view it changes nothing, an overlay open on it too.
func TestBoxWideWordsTakeEachOthersPlace(t *testing.T) {
	apps := model.View{Screen: model.ScreenApps}
	for _, under := range [][]model.View{{apps}, {apps, app("blog")}} {
		h := start(t, 100, 30, nil)
		if len(under) > 1 {
			h.open(under[1])
		}
		for _, c := range []struct {
			before, typed string
			want          []model.View
		}{
			{"?", "box", []model.View{{Screen: model.ScreenBox}}},
			{"", "alerts", []model.View{{Screen: model.ScreenAlerts}}},
			{"?", "me", []model.View{{Screen: model.ScreenMe}}},
			{"", "backups", []model.View{{Screen: model.ScreenBackups}}},
			{"", "rules", []model.View{{Screen: model.ScreenRules}}},
			{"?", "metrics", []model.View{{Screen: model.ScreenBox}, {Screen: model.ScreenBoxMetrics, Range: "1h"}}},
			{"", "metrics", []model.View{{Screen: model.ScreenBox}, {Screen: model.ScreenBoxMetrics, Range: "1h"}}},
			{"?", "alerts", []model.View{{Screen: model.ScreenAlerts}}},
			{"y", "alerts", []model.View{{Screen: model.ScreenAlerts}}},
			{"", "whoami", []model.View{{Screen: model.ScreenMe}}},
			{"", "me", []model.View{{Screen: model.ScreenMe}}},
		} {
			h.press(c.before, ":", c.typed, tcell.KeyEnter)
			if st, want := h.stack(), append(slices.Clone(under), c.want...); !slices.Equal(st, want) {
				t.Fatalf("over %+v, %s:%s: stack %+v, want %+v", under, c.before, c.typed, st, want)
			}
			if c.before == "y" && h.u.overlay != 2 {
				t.Errorf("over %+v, y then :%s on its own view closed the overlay", under, c.typed)
			}
		}
		h.press(tcell.KeyEscape)
		if st := h.stack(); !slices.Equal(st, under) {
			t.Errorf("over %+v, esc after the box's views: stack %+v", under, st)
		}
	}
}

// TestAppsIsHome: :apps goes back to the apps list at the bottom of the
// stack, from any depth, an overlay closed; a record left so is left as
// esc leaves it, its read in flight cancelled.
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
	// y with no read made after it: one would take the record's place in flight.
	h.on(func() { h.u.key(tcell.NewEventKey(tcell.KeyRune, 'y', tcell.ModNone)) })
	h.press(":", "apps", tcell.KeyEnter)
	if st := h.stack(); !slices.Equal(st, []model.View{{Screen: model.ScreenApps}}) {
		t.Errorf(":apps: stack %+v", st)
	}
	if !cancelled {
		t.Error(":apps left a record whose read was in flight, and did not cancel it")
	}
	if h.u.overlay != 0 {
		t.Errorf(":apps left overlay %d open over the list", h.u.overlay)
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
	h.press("?", ":", "rules", tcell.KeyEnter)
	if off := offset(); off != 0 {
		t.Errorf(":rules over help over the rules scrolled: offset %d, want 0", off)
	}
	h.press(tcell.KeyDown, tcell.KeyDown)
	h.press(":", "alerts", tcell.KeyEnter)
	if off := offset(); off != 0 {
		t.Errorf(":alerts in the rules' place: offset %d, want 0", off)
	}
}

// TestBoxScreensKeepTheirScroll: t starts the box's metrics at the top;
// the box screen under them keeps its scroll across :metrics typed on
// the metrics, and across :metrics typed on the box screen, which puts
// it back under them.
func TestBoxScreensKeepTheirScroll(t *testing.T) {
	h := start(t, 60, 16, nil)
	offset := func() int {
		var off int
		h.on(func() { off, _ = h.u.page.GetScrollOffset() })
		return off
	}
	h.press(":", "metrics", tcell.KeyEnter)
	h.press(tcell.KeyDown, tcell.KeyDown)
	if offset() != 2 {
		t.Fatalf("↓ twice on the box's metrics: offset %d; the fixture's page is too short to scroll", offset())
	}
	h.press("t")
	if v, off := h.top(), offset(); v.Range != "24h" || off != 0 {
		t.Errorf("t: %+v at offset %d, want 24h at 0", v, off)
	}
	h.press(tcell.KeyEscape)
	// The box's page is too short to scroll at 60x16 until a read of it
	// fails, and says why under what it read before.
	h.fake.Set("box", &model.Failure{Kind: model.FailNoAnswer, Message: "deploy.example.com " + strings.Repeat("did not answer in time ", 12)})
	h.now = h.now.Add(6 * time.Second)
	h.on(func() { h.s.Engine.Again(h.now, model.Job{Kind: model.KBox}) })
	h.pump()
	h.press(tcell.KeyDown, tcell.KeyDown)
	if v, off := h.top(), offset(); v.Screen != model.ScreenBox || off != 2 {
		t.Fatalf("↓ twice on the box screen: %+v at offset %d", v, off)
	}
	for _, keys := range [][]any{
		{"g", ":", "metrics", tcell.KeyEnter, tcell.KeyEscape},
		{":", "metrics", tcell.KeyEnter, tcell.KeyEscape},
	} {
		h.press(keys...)
		if v, off := h.top(), offset(); v.Screen != model.ScreenBox || off != 2 {
			t.Errorf("after %q: %+v at offset %d, want the box screen at 2", keys, v, off)
		}
	}
}
