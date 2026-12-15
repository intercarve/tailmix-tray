//go:build ((linux || freebsd || openbsd || netbsd) && !android) || (darwin && !ios) || windows

package tray

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os/user"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/intercarve/tailmix-tray/internal/daemon"
	"github.com/intercarve/tailmix-tray/internal/desktop"
)

func TestOfferGrant(t *testing.T) {
	defer func(wait, most time.Duration, tries int) {
		opsRetryWait, opsRetryMax, opsRetryTries = wait, most, tries
	}(opsRetryWait, opsRetryMax, opsRetryTries)
	opsRetryWait, opsRetryMax, opsRetryTries = 20*time.Millisecond, 40*time.Millisecond, 2
	var flaky atomic.Bool
	flaky.Store(true)

	var lookups atomic.Int32
	a := New(Options{
		Account: &daemon.Account{Name: "alex", UID: 1000, GIDs: []uint32{1000}},
		// Only UserID is set: GroupID must fall back, not be nil.
		Resolver: &daemon.Resolver{UserID: func(name string) (string, error) {
			lookups.Add(1)
			switch name {
			case "alex":
				return "1000", nil
			case "flaky":
				if flaky.Load() {
					return "", errors.New("directory server timed out")
				}
				return "1000", nil // The directory is back: it is alex.
			}
			return "", user.UnknownUserError(name)
		}},
	})
	if a.resolve.GroupID == nil {
		t.Fatal("unset GroupID was not filled in")
	}
	// settle answers offerGrant once the background check it starts, and
	// any retries, have finished.
	settle := func(ops []string) bool {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			a.ops.mu.Lock()
			known := a.ops.known && a.ops.key == joinOps(ops)
			a.ops.mu.Unlock()
			offer := a.offerGrant(ops)
			if known {
				return offer
			}
			if offer {
				t.Fatal("offered before knowing")
			}
			select {
			case <-a.refresh:
			case <-deadline:
				t.Fatalf("no answer for %q", ops)
			}
		}
	}

	if !settle([]string{"sam"}) {
		t.Fatal("not offered to a non-operator")
	}
	before := lookups.Load()
	for range 3 {
		a.offerGrant([]string{"sam"})
	}
	if lookups.Load() != before {
		t.Fatal("unchanged list looked up again")
	}
	if settle([]string{"sam", "alex"}) {
		t.Fatal("offered to an operator")
	}

	// An unsure answer is retried, then shown after opsRetryTries, and
	// checks go on until one is sure.
	before = lookups.Load()
	if !settle([]string{"flaky"}) {
		t.Fatal("not offered after retries ran out")
	}
	if n := lookups.Load() - before; n < int32(opsRetryTries) {
		t.Fatalf("%d lookups for an unsure list, want at least %d", n, opsRetryTries)
	}
	flaky.Store(false)
	deadline := time.Now().Add(5 * time.Second)
	for a.offerGrant([]string{"flaky"}) {
		if time.Now().After(deadline) {
			t.Fatal("still offered after the directory recovered")
		}
		time.Sleep(10 * time.Millisecond)
	}
	settled := lookups.Load()
	time.Sleep(200 * time.Millisecond)
	if lookups.Load() != settled {
		t.Fatal("still checking after a sure answer")
	}

	// Starting over, as after a grant, checks again even for the same list.
	settled = lookups.Load()
	a.forgetOperators(false)
	a.offerGrant([]string{"flaky"})
	for deadline := time.Now().Add(5 * time.Second); ; {
		a.ops.mu.Lock()
		idle := !a.ops.running
		a.ops.mu.Unlock()
		if idle && lookups.Load() > settled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("recheck did not look again")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.offerGrant([]string{"flaky"}) {
		t.Fatal("offered to an operator after a recheck")
	}

	// A check running when a grant is tried is discarded: its answer is
	// from before. Only one more check follows.
	gate := make(chan struct{})
	var granted atomic.Bool
	var bobLookups atomic.Int32
	b := New(Options{
		Account: &daemon.Account{Name: "alex", UID: 1000, GIDs: []uint32{1000}},
		Resolver: &daemon.Resolver{UserID: func(name string) (string, error) {
			if name != "bob" {
				return "", user.UnknownUserError(name)
			}
			now := granted.Load()
			if bobLookups.Add(1) == 1 {
				<-gate // The first check is still running at the grant.
			}
			if now {
				return "1000", nil // Now bob is another name for alex.
			}
			return "", user.UnknownUserError(name)
		}},
	})
	ops := []string{"bob"}
	b.offerGrant(ops)
	waitFor(t, "the first check", func() bool { return bobLookups.Load() > 0 })
	granted.Store(true)
	b.forgetOperators(false)
	close(gate)
	// Let the old check finish before the next update, as when the grant's
	// own refresh comes later.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		b.ops.mu.Lock()
		running := b.ops.running
		b.ops.mu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the old check did not finish")
		}
	}
	for deadline := time.Now().Add(5 * time.Second); ; {
		if b.offerGrant(ops) {
			t.Fatal("offered on the answer from before the grant")
		}
		b.ops.mu.Lock()
		done := b.ops.known && !b.ops.running && !b.ops.stale
		b.ops.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no answer after the grant")
		}
		time.Sleep(time.Millisecond)
	}
	if n := bobLookups.Load(); n != 2 {
		t.Errorf("%d checks around a grant, want 2", n)
	}

	// The other ordering: the next update comes while the old check is
	// still running, so the old check must start the new one when it ends.
	gate2 := make(chan struct{})
	var granted2 atomic.Bool
	var carolLookups atomic.Int32
	d := New(Options{
		Account: &daemon.Account{Name: "alex", UID: 1000, GIDs: []uint32{1000}},
		Resolver: &daemon.Resolver{UserID: func(name string) (string, error) {
			now := granted2.Load()
			if carolLookups.Add(1) == 1 {
				<-gate2
			}
			if now {
				return "1000", nil
			}
			return "", user.UnknownUserError(name)
		}},
	})
	ops2 := []string{"carol"}
	d.offerGrant(ops2)
	waitFor(t, "the first check", func() bool { return carolLookups.Load() > 0 })
	granted2.Store(true)
	d.forgetOperators(false)
	if d.offerGrant(ops2) {
		t.Fatal("offered while the old check was running")
	}
	close(gate2)
	waitFor(t, "an answer after the grant", func() bool {
		d.ops.mu.Lock()
		defer d.ops.mu.Unlock()
		return d.ops.known && !d.ops.running && !d.ops.stale
	})
	if d.offerGrant(ops2) {
		t.Fatal("offered on the answer from before the grant")
	}
	if n := carolLookups.Load(); n != 2 {
		t.Errorf("%d checks around a grant, want 2", n)
	}

	root := New(Options{Account: &daemon.Account{Name: "root", UID: 0}})
	if root.settleForTest(t) {
		t.Fatal("offered to root")
	}
}

// waitFor fails the test if cond is not true within 5 seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// settleForTest answers offerGrant for an empty list once known.
func (a *App) settleForTest(t *testing.T) bool {
	t.Helper()
	a.offerGrant(nil)
	select {
	case <-a.refresh:
	case <-time.After(5 * time.Second):
		t.Fatal("no answer")
	}
	return a.offerGrant(nil)
}

func TestGrantControl(t *testing.T) {
	defer func(wait, most time.Duration, tries int, settleFor, hideFor time.Duration, fold bool) {
		opsRetryWait, opsRetryMax, opsRetryTries, grantSettle, grantHide, namesFold = wait, most, tries, settleFor, hideFor, fold
	}(opsRetryWait, opsRetryMax, opsRetryTries, grantSettle, grantHide, namesFold)
	opsRetryWait, opsRetryMax, opsRetryTries = 10*time.Millisecond, 20*time.Millisecond, 2
	grantSettle, grantHide = time.Hour, time.Hour // The test ends the waits itself.
	namesFold = false

	var mu sync.Mutex
	operators := []string{"sam"}
	setOps := func(ops ...string) { mu.Lock(); operators = ops; mu.Unlock() }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		json.NewEncoder(w).Encode(map[string][]string{"operators": operators})
	}))
	defer srv.Close()
	client := daemon.New(func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
	})

	var grantErr error
	var alexDown atomic.Bool
	a := New(Options{
		Client:  client,
		Account: &daemon.Account{Name: "alex", UID: 1000, GIDs: []uint32{1000}},
		Resolver: &daemon.Resolver{UserID: func(name string) (string, error) {
			switch name {
			case "alex":
				if alexDown.Load() {
					return "", errors.New("directory server timed out")
				}
				return "1000", nil
			case "flaky":
				return "", errors.New("directory server timed out")
			}
			return "", user.UnknownUserError(name)
		}},
		GrantControl: func(context.Context) error { return grantErr },
	})
	a.ctx = context.Background()
	settle := func(ops ...string) bool {
		t.Helper()
		a.offerGrant(ops)
		waitFor(t, "an answer", func() bool {
			a.ops.mu.Lock()
			defer a.ops.mu.Unlock()
			// An unsure answer keeps a retry timer, so don't wait for it.
			return a.ops.known && !a.ops.running && !a.ops.stale && (a.ops.timer == nil || !a.ops.sure)
		})
		return a.offerGrant(ops)
	}

	// A grant that failed but left the account an operator counts as done.
	grantErr = errors.New("connection reset")
	setOps("sam", "alex")
	if err := a.grantControl(context.Background()); err != nil {
		t.Errorf("grant that took effect reported %v", err)
	}
	setOps("sam")
	if err := a.grantControl(context.Background()); err == nil {
		t.Error("grant that did not take effect reported success")
	}
	a.hideOffer(0) // End the wait the grant that took effect started.

	// After a prompt timed out, the offer stays hidden for a while.
	if !settle("sam") {
		t.Fatal("not offered to a non-operator")
	}
	grantErr = desktop.ErrTimedOut
	for len(a.refresh) > 0 {
		<-a.refresh
	}
	if err := a.grantControl(context.Background()); !errors.Is(err, desktop.ErrTimedOut) {
		t.Fatalf("timed-out grant reported %v", err)
	}
	if settle("sam") {
		t.Error("offered again right after a timed-out prompt")
	}
	for len(a.refresh) > 0 {
		<-a.refresh
	}
	a.hideOffer(10 * time.Millisecond) // End the wait soon.
	select {
	case <-a.refresh:
	case <-time.After(5 * time.Second):
		t.Fatal("no refresh when the offer came back")
	}
	if !a.offerGrant([]string{"sam"}) {
		t.Error("offer did not come back after the timed-out prompt settled")
	}

	// An unsure answer for a list that names the account itself, as a
	// grant leaves it, hides the offer; for other lists it is shown.
	if !settle("flaky") {
		t.Fatal("unsure answer not shown after its tries")
	}
	alexDown.Store(true)
	for _, ops := range [][]string{{"flaky", "alex"}, {"sam", "user:alex"}} {
		if settle(ops...) {
			t.Errorf("offered on an unsure answer for %q, which names the account", ops)
		}
	}
	// Names differ by case only where user names ignore it, as on macOS.
	if !settle("flaky", "Alex") {
		t.Error("an unsure answer for another user's name was hidden")
	}
	namesFold = true
	if settle("flaky", "user:ALEX") {
		t.Error("offered on an unsure answer for a list that names the account in other case, on macOS")
	}
	namesFold = false
	alexDown.Store(false)

	// After a grant that worked, the answer from before it is dropped,
	// even for a list an update fetched before the grant, and the list
	// the grant left surely admits the account.
	if !settle("sam") {
		t.Fatal("not offered to a non-operator")
	}
	grantErr = nil
	setOps("sam", "alex")
	if err := a.grantControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.ops.mu.Lock()
	known := a.ops.known
	a.ops.mu.Unlock()
	if known {
		t.Error("the answer from before a grant that worked is still on show")
	}
	if settle("sam") {
		t.Error("offered on a list from before a grant that worked")
	}
	// The wait ends as soon as a list admits the account, so losing its
	// standing later brings the offer back at once.
	if settle("sam", "alex") {
		t.Error("offered after a grant that worked")
	}
	if !settle("sam") {
		t.Error("not offered after the account was removed, once a list had admitted it")
	}
}
