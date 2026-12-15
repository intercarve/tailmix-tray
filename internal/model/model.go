// Package model turns tailmixd's state into what the tray shows. It knows
// nothing about any desktop, so the tray's content can be tested on its own.
package model

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/intercarve/tailmix-tray/internal/daemon"
)

// Glyph is the tray icon's base state.
type Glyph int

const (
	// Offline: tailmixd is unreachable or down, or no profile is running.
	Offline Glyph = iota
	// Online: at least one profile is running.
	Online
	// ExitNode: traffic leaves through an exit node.
	ExitNode
)

// Icon is everything the tray icon shows.
type Icon struct {
	Glyph Glyph
	// Alert marks something that needs the user: a profile needing login or
	// in error, a daemon warning, or an exit node that is not working.
	Alert bool
}

// View is the tray's whole content.
type View struct {
	// Reachable is false when tailmixd could not be reached.
	Reachable bool
	// Up is tailmixd's daemon state; false when unreachable.
	Up      bool
	Icon    Icon
	Tooltip string
	// Headline and ExitLine are the menu's first, informational lines.
	// ExitLine is empty without an exit node.
	Headline string
	ExitLine string
	Warnings []string
	Profiles []ProfileView
	Exit     ExitMenu
	// GrantControl is set, by the tray rather than Build, when the user is
	// neither root nor a tailmix operator: the menu then offers to make
	// them one.
	GrantControl string
}

// ProfileView is one profile's submenu.
type ProfileView struct {
	Name string
	// Label is the submenu title: the name, plus the state unless running.
	Label   string
	Enabled bool
	// Details are informational lines: DNS name and addresses.
	Details []string
	// Error is the profile's last error, if any, shortened for a menu.
	Error string
	// LoginURL is set when the profile needs login.
	LoginURL string
}

// ExitMenu is the exit node submenu.
type ExitMenu struct {
	// NoneChecked is true when no exit node is selected.
	NoneChecked bool
	// Unavailable is true when the exit node list could not be read, as
	// opposed to there being none.
	Unavailable bool
	// Groups has one entry per profile with exit nodes, sorted by profile.
	Groups []ExitGroup
}

// ExitGroup is one profile's exit nodes.
type ExitGroup struct {
	Profile   string
	Nodes     []ExitChoice
	Countries []Country
}

// Country groups location-based exit nodes, such as Mullvad's.
type Country struct {
	Name  string
	Nodes []ExitChoice
}

// ExitChoice is one selectable exit node.
type ExitChoice struct {
	Profile string
	NodeID  string
	Label   string
	Online  bool
	Checked bool
}

// Build returns the view for a status snapshot, the exit node list and the
// error from fetching the status. With a non-nil err, st and exits are
// ignored. exits is nil when the list was not fetched, as while tailmixd is
// down, or could not be.
func Build(st daemon.Status, exits *daemon.ExitNodes, err error) View {
	if err != nil {
		headline := "Cannot read tailmix status"
		glyph := Icon{Glyph: Offline, Alert: true}
		if errors.Is(err, daemon.ErrUnreachable) {
			// Not running is a normal state, not an alert.
			headline, glyph = "tailmixd is not running", Icon{Glyph: Offline}
		}
		return View{Icon: glyph, Tooltip: "tailmix: " + headline, Headline: headline}
	}
	v := View{Reachable: true, Up: st.State == "up", Warnings: st.Warnings}

	running := 0
	alert := len(st.Warnings) > 0
	profiles := slices.Clone(st.Profiles)
	slices.SortFunc(profiles, func(a, b daemon.Profile) int { return cmp.Compare(a.Name, b.Name) })
	for _, p := range profiles {
		if p.RuntimeState == "running" {
			running++
		}
		if p.RuntimeState == "needs-login" || p.RuntimeState == "error" {
			alert = true
		}
		v.Profiles = append(v.Profiles, profileView(p))
	}

	switch {
	case !v.Up:
		v.Headline = "tailmix is down"
	case running == 0:
		v.Headline = "No tailnets connected"
	case running == 1:
		v.Headline = "Connected to 1 tailnet"
	default:
		v.Headline = fmt.Sprintf("Connected to %d tailnets", running)
	}

	glyph := Offline
	if v.Up && running > 0 {
		glyph = Online
	}
	selected := st.ExitNodes.Selected
	if exits != nil && exits.Selected != nil {
		selected = exits.Selected
	}
	if selected != nil {
		v.ExitLine = "Exit node: " + exitNodeName(selected.DNSName, selected.Location, selected.NodeID) + " (" + selected.ProfileName + ")"
		switch {
		case selected.State == "installed" && v.Up:
			if glyph == Online {
				glyph = ExitNode
			}
			if !selected.Online {
				v.ExitLine += ", offline"
				alert = true
			}
		case v.Up:
			v.ExitLine += ", not active"
			if selected.Reason != "" {
				v.ExitLine += " (" + strings.ReplaceAll(selected.Reason, "_", " ") + ")"
			}
			alert = true
		}
	}
	if st.ExitNodes.ReconcileError != "" || exits != nil && exits.ReconcileError != "" {
		alert = true
	}
	v.Icon = Icon{Glyph: glyph, Alert: alert}

	v.Tooltip = "tailmix: " + v.Headline
	if v.ExitLine != "" {
		v.Tooltip += "\n" + v.ExitLine
	}

	v.Exit = exitMenu(exits, selected)
	return v
}

var stateLabels = map[string]string{
	"disabled":    "disabled",
	"starting":    "starting",
	"needs-login": "needs login",
	"stopping":    "stopping",
	"error":       "error",
}

func profileView(p daemon.Profile) ProfileView {
	pv := ProfileView{Name: p.Name, Label: p.Name, Enabled: p.Enabled}
	if p.RuntimeState != "running" && p.RuntimeState != "" {
		state, ok := stateLabels[p.RuntimeState]
		if !ok {
			state = p.RuntimeState
		}
		pv.Label += " (" + state + ")"
	}
	if name := strings.TrimSuffix(p.SelfDNSName, "."); name != "" {
		pv.Details = append(pv.Details, name)
	}
	ips := slices.Clone(p.SelfIPs)
	// IPv4 first: it is the address people usually want.
	slices.SortStableFunc(ips, func(a, b netip.Addr) int {
		return cmp.Compare(boolInt(!a.Is4()), boolInt(!b.Is4()))
	})
	for _, ip := range ips {
		pv.Details = append(pv.Details, ip.String())
	}
	if p.LastError != "" {
		pv.Error = shorten(p.LastError, 80)
	}
	if p.RuntimeState == "needs-login" {
		pv.LoginURL = p.AuthURL
	}
	return pv
}

func exitMenu(exits *daemon.ExitNodes, selected *daemon.SelectedExitNode) ExitMenu {
	menu := ExitMenu{NoneChecked: selected == nil}
	if exits == nil {
		menu.Unavailable = true
		return menu
	}
	groups := map[string]*ExitGroup{}
	countries := map[string]map[string]*Country{}
	for _, n := range exits.Available {
		g := groups[n.ProfileName]
		if g == nil {
			g = &ExitGroup{Profile: n.ProfileName}
			groups[n.ProfileName] = g
			countries[n.ProfileName] = map[string]*Country{}
		}
		choice := ExitChoice{
			Profile: n.ProfileName,
			NodeID:  n.NodeID,
			Label:   exitNodeName(n.DNSName, nil, n.NodeID),
			Online:  n.Online,
			Checked: selected != nil && selected.ProfileName == n.ProfileName && selected.NodeID == n.NodeID,
		}
		if n.Location != nil && n.Location.Country != "" {
			if n.Location.City != "" {
				choice.Label = n.Location.City + " (" + choice.Label + ")"
			}
			if !n.Online {
				choice.Label += ", offline"
			}
			c := countries[n.ProfileName][n.Location.Country]
			if c == nil {
				c = &Country{Name: n.Location.Country}
				countries[n.ProfileName][n.Location.Country] = c
			}
			c.Nodes = append(c.Nodes, choice)
			continue
		}
		if !n.Online {
			choice.Label += ", offline"
		}
		g.Nodes = append(g.Nodes, choice)
	}
	byLabel := func(a, b ExitChoice) int { return cmp.Compare(a.Label, b.Label) }
	for name, g := range groups {
		slices.SortFunc(g.Nodes, byLabel)
		for _, c := range countries[name] {
			slices.SortFunc(c.Nodes, byLabel)
			g.Countries = append(g.Countries, *c)
		}
		slices.SortFunc(g.Countries, func(a, b Country) int { return cmp.Compare(a.Name, b.Name) })
		menu.Groups = append(menu.Groups, *g)
	}
	slices.SortFunc(menu.Groups, func(a, b ExitGroup) int { return cmp.Compare(a.Profile, b.Profile) })
	return menu
}

// exitNodeName is a node's short host name, or for a location-based node
// without one, its city, falling back to the node ID.
func exitNodeName(dnsName string, loc *daemon.Location, nodeID string) string {
	if host, _, _ := strings.Cut(strings.TrimSuffix(dnsName, "."), "."); host != "" {
		return host
	}
	if loc != nil && loc.City != "" {
		return loc.City
	}
	return nodeID
}

func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
