package model

import (
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/intercarve/tailmix-tray/internal/daemon"
)

func running(name string) daemon.Profile {
	return daemon.Profile{ID: "p_" + name, Name: name, Enabled: true, RuntimeState: "running"}
}

func TestUnreachable(t *testing.T) {
	err := fmt.Errorf("%w: dial unix: no such file", daemon.ErrUnreachable)
	v := Build(daemon.Status{State: "up", Profiles: []daemon.Profile{running("work")}}, nil, err)
	if v.Reachable || v.Up || v.Icon != (Icon{Glyph: Offline}) || len(v.Profiles) != 0 ||
		v.Headline != "tailmixd is not running" {
		t.Fatalf("view = %+v", v)
	}

	// Any other failure is not "not running", and needs attention.
	v = Build(daemon.Status{}, nil, errors.New("decode tailmixd response: bad JSON"))
	if v.Reachable || v.Icon != (Icon{Glyph: Offline, Alert: true}) || v.Headline != "Cannot read tailmix status" {
		t.Fatalf("view for a bad response = %+v", v)
	}
}

func TestHeadlineAndGlyph(t *testing.T) {
	needsLogin := daemon.Profile{Name: "lab", Enabled: true, RuntimeState: "needs-login", AuthURL: "https://login.example/a"}
	tests := []struct {
		name     string
		st       daemon.Status
		headline string
		icon     Icon
	}{
		{"down", daemon.Status{State: "down", Profiles: []daemon.Profile{{Name: "work", Enabled: true}}},
			"tailmix is down", Icon{Glyph: Offline}},
		{"none running", daemon.Status{State: "up", Profiles: []daemon.Profile{{Name: "work", RuntimeState: "disabled"}}},
			"No tailnets connected", Icon{Glyph: Offline}},
		{"one", daemon.Status{State: "up", Profiles: []daemon.Profile{running("work")}},
			"Connected to 1 tailnet", Icon{Glyph: Online}},
		{"two", daemon.Status{State: "up", Profiles: []daemon.Profile{running("work"), running("home")}},
			"Connected to 2 tailnets", Icon{Glyph: Online}},
		{"needs login alerts", daemon.Status{State: "up", Profiles: []daemon.Profile{running("work"), needsLogin}},
			"Connected to 1 tailnet", Icon{Glyph: Online, Alert: true}},
		{"warning alerts", daemon.Status{State: "up", Warnings: []string{"DNS is not configured"}, Profiles: []daemon.Profile{running("work")}},
			"Connected to 1 tailnet", Icon{Glyph: Online, Alert: true}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			v := Build(test.st, nil, nil)
			if v.Headline != test.headline || v.Icon != test.icon {
				t.Fatalf("headline %q, icon %+v; want %q, %+v", v.Headline, v.Icon, test.headline, test.icon)
			}
			if !strings.HasPrefix(v.Tooltip, "tailmix: "+test.headline) {
				t.Fatalf("tooltip %q", v.Tooltip)
			}
		})
	}
}

func TestSelectedExitNode(t *testing.T) {
	sel := &daemon.SelectedExitNode{ProfileName: "home", NodeID: "n1", DNSName: "gateway.home.ts.net.", Online: true, State: "installed"}
	st := daemon.Status{State: "up", Profiles: []daemon.Profile{running("home")}, ExitNodes: daemon.ExitNodes{Selected: sel}}

	v := Build(st, nil, nil)
	if v.Icon != (Icon{Glyph: ExitNode}) || v.ExitLine != "Exit node: gateway (home)" || v.Exit.NoneChecked {
		t.Fatalf("installed: icon %+v, exit line %q, none checked %v", v.Icon, v.ExitLine, v.Exit.NoneChecked)
	}
	if v.Tooltip != "tailmix: Connected to 1 tailnet\nExit node: gateway (home)" {
		t.Fatalf("tooltip %q", v.Tooltip)
	}

	waiting := *sel
	waiting.State, waiting.Reason = "waiting", "exit_node_not_applied"
	st.ExitNodes.Selected = &waiting
	v = Build(st, nil, nil)
	if v.Icon != (Icon{Glyph: Online, Alert: true}) || v.ExitLine != "Exit node: gateway (home), not active (exit node not applied)" {
		t.Fatalf("waiting: icon %+v, exit line %q", v.Icon, v.ExitLine)
	}

	offline := *sel
	offline.Online = false
	st.ExitNodes.Selected = &offline
	v = Build(st, nil, nil)
	if v.Icon != (Icon{Glyph: ExitNode, Alert: true}) || !strings.HasSuffix(v.ExitLine, ", offline") {
		t.Fatalf("offline: icon %+v, exit line %q", v.Icon, v.ExitLine)
	}
}

func TestProfileView(t *testing.T) {
	p := daemon.Profile{
		Name: "lab", Enabled: true, RuntimeState: "needs-login", AuthURL: "https://login.example/a",
		SelfDNSName: "laptop.lab.ts.net.",
		SelfIPs:     []netip.Addr{netip.MustParseAddr("fd7a:115c:a1e0::1"), netip.MustParseAddr("100.64.0.1")},
		LastError:   "control:\n  " + strings.Repeat("x", 100),
	}
	v := Build(daemon.Status{State: "up", Profiles: []daemon.Profile{p, {Name: "aaa", RuntimeState: "disabled"}}}, nil, nil)
	if len(v.Profiles) != 2 || v.Profiles[0].Label != "aaa (disabled)" || v.Profiles[0].Enabled {
		t.Fatalf("profiles not sorted, or disabled profile wrong: %+v", v.Profiles)
	}
	got := v.Profiles[1]
	if got.Label != "lab (needs login)" || got.LoginURL != "https://login.example/a" {
		t.Fatalf("label %q, login URL %q", got.Label, got.LoginURL)
	}
	if want := []string{"laptop.lab.ts.net", "100.64.0.1", "fd7a:115c:a1e0::1"}; !reflect.DeepEqual(got.Details, want) {
		t.Fatalf("details %q, want %q", got.Details, want)
	}
	if r := []rune(got.Error); len(r) != 80 || r[79] != '…' || strings.Contains(got.Error, "\n") {
		t.Fatalf("error not shortened to one 80-rune line: %q", got.Error)
	}

	running := running("work")
	running.AuthURL = "https://stale.example"
	if v := Build(daemon.Status{State: "up", Profiles: []daemon.Profile{running}}, nil, nil); v.Profiles[0].LoginURL != "" || v.Profiles[0].Label != "work" {
		t.Fatalf("running profile view = %+v", v.Profiles[0])
	}
}

func TestExitMenu(t *testing.T) {
	sel := &daemon.SelectedExitNode{ProfileName: "home", NodeID: "n2", State: "installed", Online: true}
	exits := &daemon.ExitNodes{
		Selected: sel,
		Available: []daemon.AvailableExitNode{
			{ProfileName: "work", NodeID: "w1", DNSName: "office.work.ts.net", Online: true},
			{ProfileName: "home", NodeID: "n2", DNSName: "media.home.ts.net", Online: true},
			{ProfileName: "home", NodeID: "n1", DNSName: "attic.home.ts.net", Online: false},
			{ProfileName: "home", NodeID: "m2", DNSName: "se-sto.mullvad.ts.net", Online: true,
				Location: &daemon.Location{Country: "Sweden", City: "Stockholm"}},
			{ProfileName: "home", NodeID: "m1", DNSName: "ch-zrh.mullvad.ts.net", Online: true,
				Location: &daemon.Location{Country: "Switzerland", City: "Zurich"}},
			{ProfileName: "home", NodeID: "m3", DNSName: "se-got.mullvad.ts.net", Online: false,
				Location: &daemon.Location{Country: "Sweden", City: "Gothenburg"}},
		},
	}
	v := Build(daemon.Status{State: "up", Profiles: []daemon.Profile{running("home"), running("work")}}, exits, nil)
	want := ExitMenu{Groups: []ExitGroup{
		{
			Profile: "home",
			Nodes: []ExitChoice{
				{Profile: "home", NodeID: "n1", Label: "attic, offline"},
				{Profile: "home", NodeID: "n2", Label: "media", Online: true, Checked: true},
			},
			Countries: []Country{
				{Name: "Sweden", Nodes: []ExitChoice{
					{Profile: "home", NodeID: "m3", Label: "Gothenburg (se-got), offline"},
					{Profile: "home", NodeID: "m2", Label: "Stockholm (se-sto)", Online: true},
				}},
				{Name: "Switzerland", Nodes: []ExitChoice{
					{Profile: "home", NodeID: "m1", Label: "Zurich (ch-zrh)", Online: true},
				}},
			},
		},
		{
			Profile: "work",
			Nodes:   []ExitChoice{{Profile: "work", NodeID: "w1", Label: "office", Online: true}},
		},
	}}
	if !reflect.DeepEqual(v.Exit, want) {
		t.Fatalf("exit menu\n%+v\nwant\n%+v", v.Exit, want)
	}

	// A node with the same ID in another profile is not the selected one.
	exits.Available = []daemon.AvailableExitNode{{ProfileName: "work", NodeID: "n2", DNSName: "x.work.ts.net", Online: true}}
	if v := Build(daemon.Status{State: "up"}, exits, nil); v.Exit.Groups[0].Nodes[0].Checked {
		t.Fatal("node in another profile shown as selected")
	}
	if v := Build(daemon.Status{State: "up"}, &daemon.ExitNodes{}, nil); !v.Exit.NoneChecked || v.Exit.Unavailable {
		t.Fatalf("no exit nodes: %+v", v.Exit)
	}
	if v := Build(daemon.Status{State: "up"}, nil, nil); !v.Exit.Unavailable {
		t.Fatal("exit node list that could not be read shown as empty")
	}
}

func TestBuildIsStable(t *testing.T) {
	// The tray redraws only when the view changes, so the same input must
	// give an equal view, whatever order tailmixd lists things in.
	exits := &daemon.ExitNodes{Available: []daemon.AvailableExitNode{
		{ProfileName: "b", NodeID: "1", DNSName: "x.b"}, {ProfileName: "a", NodeID: "2", DNSName: "y.a"},
		{ProfileName: "a", NodeID: "3", Location: &daemon.Location{Country: "C1", City: "c"}},
		{ProfileName: "a", NodeID: "4", Location: &daemon.Location{Country: "C2", City: "d"}},
	}}
	st := daemon.Status{State: "up", Profiles: []daemon.Profile{running("b"), running("a")}}
	first := Build(st, exits, nil)
	for range 20 {
		if v := Build(st, exits, nil); !reflect.DeepEqual(v, first) {
			t.Fatalf("view changed between identical builds:\n%+v\n%+v", first, v)
		}
	}
}
