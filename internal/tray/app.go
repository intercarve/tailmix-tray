//go:build ((linux || freebsd || openbsd || netbsd) && !android) || (darwin && !ios) || windows

// Package tray runs the tray icon and menu for tailmixd.
package tray

import (
	"context"
	"errors"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/systray"

	"github.com/intercarve/tailmix-tray/internal/daemon"
	"github.com/intercarve/tailmix-tray/internal/desktop"
	"github.com/intercarve/tailmix-tray/internal/icon"
	"github.com/intercarve/tailmix-tray/internal/model"
)

// Supported reports whether this platform has a tray.
const Supported = true

const (
	fetchTimeout  = 10 * time.Second
	actionTimeout = 30 * time.Second
	// grantTimeout is long because it includes typing a password.
	grantTimeout = 5 * time.Minute
	maxBackoff   = 15 * time.Second
)

// Options configures an App.
type Options struct {
	Client *daemon.Client
	// Style picks icon colors for the panel. macOS ignores it and uses a
	// template icon.
	Style icon.Style
	Logf  func(format string, args ...any)

	// Account is the user running the tray, to check against tailmixd's
	// operators. Without it the tray never offers to make the user one.
	Account *daemon.Account
	// Resolver resolves names in the operator list; it defaults to
	// daemon.SystemResolver.
	Resolver *daemon.Resolver
	// GrantControl makes the user a tailmix operator, typically by running
	// this program as root with -add-operator.
	GrantControl func(ctx context.Context) error

	// Notify and OpenURL default to the desktop package's.
	Notify  func(title, body string) error
	OpenURL func(url string) error
}

// App is the tray. Its state is only touched by the goroutine running loop,
// except where noted.
type App struct {
	client  *daemon.Client
	style   icon.Style
	logf    func(string, ...any)
	notify  func(string, string) error
	openURL func(string) error
	account *daemon.Account
	resolve daemon.Resolver
	grant   func(context.Context) error

	ctx      context.Context
	refresh  chan struct{}
	stop     chan struct{}
	stopOnce sync.Once
	// dirty forces the next update to redraw the menu: set after a failed
	// action and after any checkbox action, since some tray hosts toggle a
	// clicked checkbox themselves.
	dirty atomic.Bool
	// granting is set while a password prompt from GrantControl is open.
	granting atomic.Bool

	ops        operatorCheck
	shown      bool
	view       model.View
	menuCancel context.CancelFunc
}

func New(opts Options) *App {
	a := &App{
		client:  opts.Client,
		style:   opts.Style,
		logf:    opts.Logf,
		notify:  opts.Notify,
		openURL: opts.OpenURL,
		account: opts.Account,
		grant:   opts.GrantControl,
		refresh: make(chan struct{}, 1),
		stop:    make(chan struct{}),
	}
	if a.logf == nil {
		a.logf = func(string, ...any) {}
	}
	if a.notify == nil {
		a.notify = desktop.Notify
	}
	if a.openURL == nil {
		a.openURL = desktop.OpenURL
	}
	a.resolve = daemon.SystemResolver
	if r := opts.Resolver; r != nil {
		if r.UserID != nil {
			a.resolve.UserID = r.UserID
		}
		if r.GroupID != nil {
			a.resolve.GroupID = r.GroupID
		}
	}
	return a
}

// Run shows the tray until Quit is called or ctx is done. Call it from the
// main goroutine: macOS requires its event loop there. It returns an error
// if there is no tray to show.
func (a *App) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.ctx = ctx
	go func() {
		select {
		case <-ctx.Done():
			a.Quit()
		case <-a.stop:
		}
	}()

	setIdentity()
	setIcon(model.Icon{Glyph: model.Offline}, a.style)
	systray.SetTooltip("tailmix")
	return runPlatform(func() {
		go a.watch(ctx)
		go a.loop(ctx)
	}, a.stop)
}

// Quit removes the tray and makes Run return. It is safe to call from any
// goroutine, more than once.
func (a *App) Quit() {
	a.stopOnce.Do(func() { close(a.stop) })
}

// stopped reports whether Quit was called.
func (a *App) stopped() bool {
	select {
	case <-a.stop:
		return true
	default:
		return false
	}
}

// poke asks loop to refresh. It never blocks; refreshes coalesce.
func (a *App) poke() {
	select {
	case a.refresh <- struct{}{}:
	default:
	}
}

// watch follows tailmixd's change notifications, reconnecting with backoff
// whenever the stream ends, as it does when tailmixd restarts.
func (a *App) watch(ctx context.Context) {
	backoff := time.Second
	lastErr := ""
	for {
		connected := false
		err := a.client.Watch(ctx, func() {
			connected = true
			a.poke()
		})
		if ctx.Err() != nil {
			return
		}
		if msg := err.Error(); msg != lastErr {
			a.logf("%s", msg)
			lastErr = msg
		}
		if connected {
			backoff = time.Second
			lastErr = ""
		}
		a.poke()
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, maxBackoff)
	}
}

func (a *App) loop(ctx context.Context) {
	a.update(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.refresh:
			a.update(ctx)
		}
	}
}

// Re-checking an unsure operator answer: the first wait, doubling up to
// the longest; and how many tries before an unsure answer is shown anyway.
// Four waits come before the fifth try, about 7.5 minutes; checks then go
// on at the longest wait until an answer is sure.
var (
	opsRetryWait  = 30 * time.Second
	opsRetryMax   = 5 * time.Minute
	opsRetryTries = 5
	// grantSettle is how long the offer stays hidden after a prompt that
	// timed out, as the root program may still be adding the operator.
	grantSettle = 30 * time.Second
	// grantHide is the longest the offer stays hidden after a grant that
	// worked, while tailmixd may still serve the list from before it. It
	// ends sooner, as soon as a list admits the account.
	grantHide = 5 * time.Minute
)

// namesFold is whether user names compare without regard to case, as
// macOS's directory does.
var namesFold = runtime.GOOS == "darwin"

// operatorCheck is the answer to whether the account is an operator, for
// one operator list. Resolving names can mean slow directory lookups, so it
// runs in the background, when the list changes and while the answer is
// unsure.
type operatorCheck struct {
	mu      sync.Mutex
	key     string // the list it is for
	ops     []string
	gen     int  // counts restarts, so a check started earlier is not taken
	stale   bool // check again even if the list is the same
	known   bool // is holds an answer to show
	is      bool
	sure    bool // the answer on show did not depend on a failed lookup
	running bool
	tries   int
	timer   *time.Timer

	hideUntil time.Time
}

func joinOps(ops []string) string { return strings.Join(ops, "\x00") }

// offerGrant reports whether to offer to make the account an operator,
// given tailmixd's operator list. Until it has an answer, it does not
// offer: asking for a password needlessly is worse than offering late. It
// starts a check when the list changes; a finished check pokes loop.
func (a *App) offerGrant(ops []string) bool {
	c := &a.ops
	c.mu.Lock()
	defer c.mu.Unlock()
	// gen is 0 until the first check, whose list may well be empty, the
	// zero key.
	if key := joinOps(ops); c.key != key || c.gen == 0 || c.stale {
		a.recheckLocked(key, ops)
	}
	if time.Now().Before(c.hideUntil) {
		return false
	}
	// An unsure answer for a list that names the account itself, as every
	// grant leaves it, is taken as yes: the name failed to resolve, and
	// another click would only ask for the password again.
	if c.known && !c.sure && a.listsAccount(c.ops) {
		return false
	}
	return c.known && !c.is
}

// listsAccount reports whether ops names the account itself, as
// -add-operator adds it: "name" or "user:name", ignoring case where user
// names do. ("uid:N" needs no lookup, so its answer is never unsure.)
// Another name for the same user, such as an alias, cannot count: telling
// would take the lookup that failed.
func (a *App) listsAccount(ops []string) bool {
	return slices.ContainsFunc(ops, func(op string) bool {
		name := strings.TrimPrefix(op, "user:")
		if namesFold {
			return strings.EqualFold(name, a.account.Name)
		}
		return name == a.account.Name
	})
}

// forgetOperators makes the next update check tailmixd's operator list
// from the start, even if it has not changed, as after a grant attempt.
// Any check already running is discarded. The answer on show stays until
// the new one comes, except after a grant that worked (granted): that
// answer no longer holds, even for a list fetched before the grant.
func (a *App) forgetOperators(granted bool) {
	c := &a.ops
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stale = true
	if granted {
		c.known = false
	}
	c.gen++
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
}

// recheckLocked starts over for the given list. It keeps any answer for the
// same list on show until the new one comes. Call it with a.ops.mu held.
func (a *App) recheckLocked(key string, ops []string) {
	c := &a.ops
	if c.key != key {
		c.known = false
	}
	c.key, c.ops, c.tries, c.stale = key, ops, 0, false
	c.gen++
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	a.startCheckLocked()
}

// startCheckLocked checks c.ops in the background. If a check is already
// running, it starts the next one when it finishes. Call it with a.ops.mu
// held.
func (a *App) startCheckLocked() {
	c := &a.ops
	if c.running {
		return
	}
	c.running = true
	go a.checkOperator(c.gen, c.ops)
}

func (a *App) checkOperator(gen int, ops []string) {
	var is, sure bool
	if !a.stopped() {
		is, sure = daemon.CheckOperator(ops, *a.account, a.resolve)
	}
	c := &a.ops
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running = false
	if a.stopped() {
		return
	}
	defer a.poke()
	if c.gen != gen {
		// Started over meanwhile. After forgetOperators, the next
		// offerGrant starts the check, with the list it then has.
		if !c.stale {
			a.startCheckLocked()
		}
		return
	}
	c.tries++
	if sure || c.tries >= opsRetryTries {
		c.known, c.is, c.sure = true, is, sure
		if is {
			// The grant, if any, has taken: should the account lose its
			// standing later, offer again at once.
			c.hideUntil = time.Time{}
		}
	}
	if sure {
		return
	}
	wait := min(opsRetryWait<<min(c.tries-1, 16), opsRetryMax)
	var t *time.Timer
	t = time.AfterFunc(wait, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.timer == t {
			c.timer = nil
		}
		if c.gen == gen && !a.stopped() {
			a.startCheckLocked()
		}
	})
	c.timer = t
}

// hideOffer keeps the offer hidden for d, then refreshes.
func (a *App) hideOffer(d time.Duration) {
	c := &a.ops
	c.mu.Lock()
	c.hideUntil = time.Now().Add(d)
	c.mu.Unlock()
	time.AfterFunc(d, a.poke)
}

// grantControl runs a.grant and settles the operator check around it. A
// grant that failed but left the account an operator, as when the root
// program's reply was lost, counts as done.
func (a *App) grantControl(ctx context.Context) error {
	err := a.grant(ctx)
	switch {
	case errors.Is(err, desktop.ErrCanceled):
		return err
	case errors.Is(err, desktop.ErrTimedOut):
		// The prompt may have been answered just as it timed out, with
		// the root program still at work: don't offer again meanwhile.
		a.hideOffer(grantSettle)
	}
	if err != nil && !errors.Is(err, desktop.ErrTimedOut) {
		if ops := a.fetchOperators(); ops != nil && a.admits(ops) {
			a.logf("make %s a tailmix operator: %v; it is one now", a.account.Name, err)
			err = nil
		}
	}
	if err == nil {
		// tailmixd may still serve lists from before the grant: don't
		// offer again on those.
		a.hideOffer(grantHide)
	}
	// Whatever happened, the account's standing may have changed, even
	// with the list unchanged: check again.
	a.forgetOperators(err == nil)
	return err
}

// fetchOperators fetches tailmixd's operator list, or nil if it cannot.
func (a *App) fetchOperators() []string {
	ctx, cancel := context.WithTimeout(a.ctx, fetchTimeout)
	defer cancel()
	ops, err := a.client.Operators(ctx)
	if err != nil {
		return nil
	}
	if ops == nil {
		ops = []string{}
	}
	return ops
}

// admits reports whether ops surely admits the account, giving name
// lookups the same time limit as a fetch.
func (a *App) admits(ops []string) bool {
	ctx, cancel := context.WithTimeout(a.ctx, fetchTimeout)
	defer cancel()
	var is bool
	done := make(chan bool, 1)
	go func() {
		is, sure := daemon.CheckOperator(ops, *a.account, a.resolve)
		done <- is && sure
	}()
	select {
	case is = <-done:
	case <-ctx.Done():
	}
	return is
}

// update fetches tailmixd's state and shows it.
func (a *App) update(ctx context.Context) {
	fctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	st, err := a.client.Status(fctx)
	var exits *daemon.ExitNodes
	if err == nil && st.State == "up" {
		if e, eerr := a.client.ExitNodes(fctx); eerr == nil {
			exits = &e
		} else if ctx.Err() == nil {
			a.logf("list exit nodes: %v", eerr)
		}
	}
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		a.logf("read status: %v", err)
	}
	v := model.Build(st, exits, err)
	if err == nil && a.account != nil && a.grant != nil {
		// On failure, assume control: offering it again would only nag.
		if ops, oerr := a.client.Operators(fctx); oerr == nil && a.offerGrant(ops) {
			v.GrantControl = a.account.Name
		}
	}
	a.show(v)
}

func (a *App) show(v model.View) {
	force := a.dirty.Swap(false)
	if a.shown && !force && reflect.DeepEqual(v, a.view) {
		return
	}
	if !a.shown || v.Icon != a.view.Icon {
		setIcon(v.Icon, a.style)
	}
	if !a.shown || v.Tooltip != a.view.Tooltip {
		systray.SetTooltip(v.Tooltip)
	}
	menuOf := func(v model.View) model.View { v.Icon, v.Tooltip = model.Icon{}, ""; return v }
	if !a.shown || force || !reflect.DeepEqual(menuOf(v), menuOf(a.view)) {
		a.renderMenu(v)
	}
	a.view, a.shown = v, true
}

// act runs an action from the menu in the background, reports a failure as
// a notification, and refreshes either way. tailmixd's change notification
// usually refreshes the menu first.
func (a *App) act(what string, fn func(ctx context.Context) error) {
	a.actFor(what, actionTimeout, fn)
}

// actFor is act with a given time limit.
func (a *App) actFor(what string, timeout time.Duration, fn func(ctx context.Context) error) {
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, timeout)
		defer cancel()
		err := fn(ctx)
		if errors.Is(err, desktop.ErrCanceled) {
			err = nil // The user changed their mind; nothing to report.
		}
		if err != nil && a.ctx.Err() == nil {
			a.logf("%s: %v", what, err)
			a.dirty.Store(true)
			msg := err.Error()
			if daemon.PermissionDenied(err) && !strings.Contains(msg, "operator") {
				msg = "Changing tailmix needs root or a tailmix operator."
			}
			if nerr := a.notify("tailmix: could not "+what, msg); nerr != nil {
				a.logf("notify: %v", nerr)
			}
		}
		a.poke()
	}()
}
