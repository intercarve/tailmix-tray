//go:build linux

package tray

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/intercarve/tailmix-tray/internal/daemon"
	"github.com/intercarve/tailmix-tray/internal/desktop"
	"github.com/intercarve/tailmix-tray/internal/icon"
)

// fakeDaemon serves enough of tailmixd's control API for the tray.
type fakeDaemon struct {
	mu        sync.Mutex
	selected  *daemon.SelectedExitNode
	operators []string
	calls     []string
	denyDown  bool
	events    chan struct{}
}

func (f *fakeDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	if r.URL.Path != "/v1/events" && r.Method != http.MethodGet {
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	}
	f.mu.Unlock()
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/events":
		w.Header().Set("Content-Type", "text/event-stream")
		for rev := 1; ; rev++ {
			fmt.Fprintf(w, "event: invalidate\ndata: {\"revision\":%d}\n\n", rev)
			w.(http.Flusher).Flush()
			select {
			case <-f.events:
			case <-r.Context().Done():
				return
			}
		}
	case "GET /v1/status":
		f.mu.Lock()
		st := daemon.Status{State: "up", Profiles: []daemon.Profile{{
			ID: "p_home", Name: "home", Enabled: true, RuntimeState: "running",
		}}, ExitNodes: daemon.ExitNodes{Selected: f.selected}}
		f.mu.Unlock()
		json.NewEncoder(w).Encode(st)
	case "GET /v1/operators":
		f.mu.Lock()
		defer f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string][]string{"operators": f.operators})
	case "GET /v1/exit-node":
		f.mu.Lock()
		defer f.mu.Unlock()
		json.NewEncoder(w).Encode(daemon.ExitNodes{Selected: f.selected, Available: []daemon.AvailableExitNode{
			{ProfileName: "home", NodeID: "n1", DNSName: "gateway.home.ts.net", Online: true},
		}})
	case "PUT /v1/exit-node":
		var req struct{ ProfileName, Peer string }
		json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.selected = &daemon.SelectedExitNode{ProfileName: req.ProfileName, NodeID: req.Peer,
			DNSName: "gateway.home.ts.net", Online: true, State: "installed"}
		f.mu.Unlock()
		fmt.Fprint(w, "{}")
		f.changed()
	case "DELETE /v1/exit-node":
		f.mu.Lock()
		f.selected = nil
		f.mu.Unlock()
		fmt.Fprint(w, "{}")
		f.changed()
	case "POST /v1/down":
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"code":"permission_denied","message":"tailmix management commands require root or an operator"}`)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeDaemon) changed() {
	select {
	case f.events <- struct{}{}:
	default:
	}
}

// sessionBus starts a private D-Bus session bus for the test.
func sessionBus(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		t.Skip("dbus-daemon not installed")
	}
	cmd := exec.Command("dbus-daemon", "--session", "--nofork", "--print-address")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	addr, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", strings.TrimSpace(addr))
}

type menuNode struct {
	ID       int32
	Props    map[string]dbus.Variant
	Children []menuNode
}

func (n menuNode) find(label string) (menuNode, bool) {
	if v, ok := n.Props["label"]; ok && v.Value() == label {
		return n, true
	}
	for _, c := range n.Children {
		if found, ok := c.find(label); ok {
			return found, true
		}
	}
	return menuNode{}, false
}

func decodeMenu(v []any) menuNode {
	n := menuNode{ID: v[0].(int32), Props: v[1].(map[string]dbus.Variant)}
	for _, c := range v[2].([]dbus.Variant) {
		n.Children = append(n.Children, decodeMenu(c.Value().([]any)))
	}
	return n
}

// trayRan is set once the tray has run: the library runs once per process,
// and closes the shared session bus connection when it ends.
var trayRan bool

func TestTrayAgainstFakeDaemon(t *testing.T) {
	if trayRan {
		t.Skip("the tray library runs only once per process")
	}
	if raceDetector {
		// fyne.io/systray v1.12.2 reads its menu version in GetLayout under
		// one lock and writes it in refresh under another, so a tray host
		// reading the menu while it changes is a data race inside the
		// library. It is harmless (a counter hosts re-read) but makes this
		// test fail at random under -race.
		t.Skip("fyne.io/systray has a data race on its menu version")
	}
	sessionBus(t)
	fake := &fakeDaemon{events: make(chan struct{}, 1)}
	sock := filepath.Join(t.TempDir(), "tailmixd.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: fake}
	go srv.Serve(ln)
	defer srv.Close()

	// Every notification is kept, so none can go unchecked.
	var notesMu sync.Mutex
	var notes []string
	takeNotes := func() []string {
		notesMu.Lock()
		defer notesMu.Unlock()
		taken := notes
		notes = nil
		return taken
	}
	var grants atomic.Int32
	app := New(Options{
		Client: daemon.New(daemon.Dialer(sock)),
		Style:  icon.ForDarkPanel,
		Logf:   t.Logf,
		Notify: func(title, body string) error {
			notesMu.Lock()
			defer notesMu.Unlock()
			notes = append(notes, title+": "+body)
			return nil
		},
		Account: &daemon.Account{Name: "alex", UID: 1000, GIDs: []uint32{1000}},
		Resolver: &daemon.Resolver{
			UserID: func(name string) (string, error) {
				if name == "alex" {
					return "1000", nil
				}
				return "", user.UnknownUserError(name)
			},
			GroupID: func(name string) (string, error) { return "", user.UnknownGroupError(name) },
		},
		GrantControl: func(context.Context) error {
			if grants.Add(1) == 1 {
				return desktop.ErrCanceled // The first time, the user cancels.
			}
			fake.mu.Lock()
			fake.operators = []string{"alex"}
			fake.mu.Unlock()
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	trayRan = true
	go func() { app.Run(ctx); close(done) }()

	conn, err := dbus.SessionBus()
	if err != nil {
		t.Fatal(err)
	}
	item := conn.Object(fmt.Sprintf("org.kde.StatusNotifierItem-%d-1", os.Getpid()), "/StatusNotifierItem")
	menu := conn.Object(fmt.Sprintf("org.kde.StatusNotifierItem-%d-1", os.Getpid()), "/StatusNotifierItem/menu")

	prop := func(name string) (any, error) {
		v, err := item.GetProperty("org.kde.StatusNotifierItem." + name)
		return v.Value(), err
	}
	tooltip := func() string {
		v, err := prop("ToolTip")
		if err != nil {
			return ""
		}
		parts, _ := v.([]any)
		if len(parts) < 3 {
			return ""
		}
		s, _ := parts[2].(string)
		return s
	}
	waitTooltip := func(want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for tooltip() != want {
			if time.Now().After(deadline) {
				t.Fatalf("tooltip = %q, want %q", tooltip(), want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	pixmap := func() string {
		v, err := prop("IconPixmap")
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(v)
	}
	// tryClick clicks the item labeled label, if the menu has one now. The
	// menu is redrawn after actions, so an item's ID can go stale between
	// reading the layout and clicking: callers use clickUntil.
	tryClick := func(label string) bool {
		var rev uint32
		var layout []any
		if menu.Call("com.canonical.dbusmenu.GetLayout", 0, int32(0), int32(-1), []string{}).Store(&rev, &layout) != nil {
			return false
		}
		n, ok := decodeMenu(layout).find(label)
		if ok {
			menu.Call("com.canonical.dbusmenu.Event", 0, n.ID, "clicked", dbus.MakeVariant(int32(0)), uint32(0))
		}
		return ok
	}
	// reached counts what clicks set off: daemon calls and grant prompts.
	reached := func() int {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return len(fake.calls) + int(grants.Load())
	}
	// clickUntil clicks label until done reports its effect. It clicks
	// again only if a click reached nothing for 3 seconds: a click on an
	// item a redraw made stale is dropped without an error, so waiting is
	// the only way to tell it from a slow one.
	clickUntil := func(label string, done func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			before := reached()
			clicked := tryClick(label)
			for i := 0; ; i++ {
				if done() {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("clicking %q had no effect", label)
				}
				// No item yet: look again soon.
				if !clicked && i >= 1 || i >= 150 && reached() == before {
					break // Lost; click again.
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
	}
	hasItem := func(label string) bool {
		var rev uint32
		var layout []any
		if menu.Call("com.canonical.dbusmenu.GetLayout", 0, int32(0), int32(-1), []string{}).Store(&rev, &layout) != nil {
			return false
		}
		_, found := decodeMenu(layout).find(label)
		return found
	}

	waitTooltip("tailmix: Connected to 1 tailnet")
	if id, err := prop("Id"); err != nil || id != "tailmix" {
		t.Fatalf("Id = %v, %v; want tailmix", id, err)
	}
	connected := pixmap()

	const withExit = "tailmix: Connected to 1 tailnet\nExit node: gateway (home)"
	clickUntil("gateway", func() bool { return tooltip() == withExit })
	if pixmap() == connected {
		t.Error("icon did not change when the exit node was selected")
	}
	clickUntil("None", func() bool { return tooltip() == "tailmix: Connected to 1 tailnet" })
	if pixmap() != connected {
		t.Error("icon did not change back when the exit node was cleared")
	}

	var got []string
	clickUntil("Disconnect all", func() bool {
		got = append(got, takeNotes()...)
		return len(got) > 0
	})
	if len(got) != 1 || !strings.Contains(got[0], "require root or an operator") {
		t.Errorf("notifications = %q, want one explaining the failure", got)
	}
	noMoreNotes := func() {
		t.Helper()
		if extra := takeNotes(); len(extra) > 0 {
			t.Errorf("unexpected notifications %q", extra)
		}
	}

	// Not an operator: the menu offers to make the user one. Canceling the
	// password prompt is silent; once granted, the offer goes away.
	const grant = "Allow alex to control tailmix…"
	clickUntil(grant, func() bool { return grants.Load() >= 1 })
	clickUntil(grant, func() bool { return !hasItem(grant) })
	fake.mu.Lock()
	calls := strings.Join(fake.calls, ", ")
	fake.mu.Unlock()
	if want := "PUT /v1/exit-node, DELETE /v1/exit-node, POST /v1/down"; calls != want {
		t.Errorf("daemon calls = %s, want %s", calls, want)
	}

	// The refused action redraws the menu, which can land between reading
	// the layout and clicking, so click until the tray goes.
	deadline := time.After(10 * time.Second)
	for {
		// Not click: once the tray exits it closes the session bus
		// connection, which in this test is shared with it.
		var rev uint32
		var layout []any
		if err := menu.Call("com.canonical.dbusmenu.GetLayout", 0, int32(0), int32(-1), []string{}).Store(&rev, &layout); err == nil {
			if n, ok := decodeMenu(layout).find("Quit"); ok {
				menu.Call("com.canonical.dbusmenu.Event", 0, n.ID, "clicked", dbus.MakeVariant(int32(0)), uint32(0))
			}
		}
		select {
		case <-done:
			// Canceling the prompt, or anything else, must not have
			// notified, even late.
			noMoreNotes()
			return
		case <-deadline:
			t.Fatal("Run did not return after Quit")
		case <-time.After(500 * time.Millisecond):
		}
	}
}
