//go:build ((linux || freebsd || openbsd || netbsd) && !android) || (darwin && !ios) || windows

package tray

import (
	"context"

	"fyne.io/systray"

	"github.com/intercarve/tailmix-tray/internal/desktop"
	"github.com/intercarve/tailmix-tray/internal/model"
)

// renderMenu replaces the whole menu with one for v. Click handlers of the
// previous menu stop with its context.
func (a *App) renderMenu(v model.View) {
	if a.menuCancel != nil {
		a.menuCancel()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.menuCancel = cancel
	systray.ResetMenu()

	// Text from tailmixd or the system goes through desktop.MenuLabel
	// (as label), which escapes the platform's mnemonic marker.
	info := func(title string) { systray.AddMenuItem(label(title), "").Disable() }
	info(v.Headline)
	if v.ExitLine != "" {
		info(v.ExitLine)
	}
	for _, w := range v.Warnings {
		info("⚠ " + w)
	}

	if v.Reachable {
		if len(v.Profiles) > 0 {
			systray.AddSeparator()
		}
		for _, p := range v.Profiles {
			a.profileMenu(ctx, systray.AddMenuItem(label(p.Label), ""), p)
		}
		if v.Up {
			systray.AddSeparator()
			a.exitMenu(ctx, systray.AddMenuItem("Exit node", ""), v.Exit)
		}
		systray.AddSeparator()
		if v.Up {
			a.onClick(ctx, systray.AddMenuItem("Disconnect all", "Stop every profile; tailmix up reconnects"), func() {
				a.act("disconnect", func(ctx context.Context) error { return a.client.SetUp(ctx, false) })
			})
		} else {
			a.onClick(ctx, systray.AddMenuItem("Connect", "Start every enabled profile"), func() {
				a.act("connect", func(ctx context.Context) error { return a.client.SetUp(ctx, true) })
			})
		}
	}

	if v.GrantControl != "" {
		systray.AddSeparator()
		a.onClick(ctx, systray.AddMenuItem(label("Allow "+v.GrantControl+" to control tailmix…"),
			"Make this user a tailmix operator; needs an administrator password once"), func() {
			// One password prompt at a time, however often it is clicked.
			if !a.granting.CompareAndSwap(false, true) {
				return
			}
			a.actFor("make "+v.GrantControl+" a tailmix operator", grantTimeout, func(ctx context.Context) error {
				defer a.granting.Store(false)
				return a.grantControl(ctx)
			})
		})
	}

	systray.AddSeparator()
	a.onClick(ctx, systray.AddMenuItem("Quit", "Remove the tray icon; tailmix keeps running"), a.Quit)
}

func (a *App) profileMenu(ctx context.Context, item *systray.MenuItem, p model.ProfileView) {
	for _, d := range p.Details {
		item.AddSubMenuItem(label(d), "").Disable()
	}
	if p.Error != "" {
		item.AddSubMenuItem(label("Error: "+p.Error), "").Disable()
	}
	if p.LoginURL != "" {
		url := p.LoginURL
		a.onClick(ctx, item.AddSubMenuItem("Log in…", "Open the login page in a browser"), func() {
			if err := a.openURL(url); err != nil {
				a.logf("open login URL: %v", err)
			}
		})
	}
	if len(p.Details) > 0 || p.Error != "" || p.LoginURL != "" {
		item.AddSeparator()
	}
	name := p.Name
	if p.Enabled {
		a.onClick(ctx, item.AddSubMenuItem("Restart", ""), func() {
			a.act("restart "+name, func(ctx context.Context) error { return a.client.ProfileAction(ctx, name, "restart") })
		})
		a.onClick(ctx, item.AddSubMenuItem("Disable", "Stop this profile and keep it stopped"), func() {
			a.act("disable "+name, func(ctx context.Context) error { return a.client.ProfileAction(ctx, name, "disable") })
		})
	} else {
		a.onClick(ctx, item.AddSubMenuItem("Enable", ""), func() {
			a.act("enable "+name, func(ctx context.Context) error { return a.client.ProfileAction(ctx, name, "enable") })
		})
	}
}

func (a *App) exitMenu(ctx context.Context, item *systray.MenuItem, m model.ExitMenu) {
	a.onClick(ctx, item.AddSubMenuItemCheckbox("None", "", m.NoneChecked), func() {
		a.act("stop using the exit node", redrawAfter(a, a.client.ClearExitNode))
	})
	if m.Unavailable {
		item.AddSubMenuItem("Could not list exit nodes", "").Disable()
		return
	}
	if len(m.Groups) == 0 {
		item.AddSubMenuItem("No exit nodes available", "").Disable()
		return
	}
	for _, g := range m.Groups {
		parent := item
		if len(m.Groups) > 1 {
			parent = item.AddSubMenuItem(label(g.Profile), "")
		} else {
			item.AddSeparator()
		}
		for _, n := range g.Nodes {
			a.exitChoice(ctx, parent, n)
		}
		for _, c := range g.Countries {
			country := parent.AddSubMenuItem(label(c.Name), "")
			for _, n := range c.Nodes {
				a.exitChoice(ctx, country, n)
			}
		}
	}
}

func (a *App) exitChoice(ctx context.Context, parent *systray.MenuItem, n model.ExitChoice) {
	item := parent.AddSubMenuItemCheckbox(label(n.Label), "", n.Checked)
	if !n.Online && !n.Checked {
		item.Disable()
		return
	}
	a.onClick(ctx, item, func() {
		a.act("use exit node "+n.Label, redrawAfter(a, func(ctx context.Context) error {
			return a.client.SetExitNode(ctx, n.Profile, n.NodeID)
		}))
	})
}

func label(text string) string { return desktop.MenuLabel(text) }

// redrawAfter wraps a checkbox's action so that the menu is redrawn after it
// even if nothing changed: some hosts toggle a checkbox themselves when it
// is clicked, and the redraw puts back tailmixd's state.
func redrawAfter(a *App, fn func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		defer a.dirty.Store(true)
		return fn(ctx)
	}
}

// onClick runs fn for each click on item until ctx, the menu's, is done.
func (a *App) onClick(ctx context.Context, item *systray.MenuItem, fn func()) {
	go func() {
		for {
			select {
			case <-item.ClickedCh:
				fn()
			case <-ctx.Done():
				return
			}
		}
	}()
}
