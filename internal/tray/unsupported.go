//go:build !(((linux || freebsd || openbsd || netbsd) && !android) || (darwin && !ios) || windows)

// Package tray runs the tray icon and menu for tailmixd.
package tray

import (
	"context"

	"github.com/intercarve/tailmix-tray/internal/daemon"
	"github.com/intercarve/tailmix-tray/internal/icon"
)

// Supported reports whether this platform has a tray.
const Supported = false

type Options struct {
	Client       *daemon.Client
	Style        icon.Style
	Logf         func(format string, args ...any)
	Account      *daemon.Account
	Resolver     *daemon.Resolver
	GrantControl func(ctx context.Context) error
	Notify       func(title, body string) error
	OpenURL      func(url string) error
}

type App struct{}

func New(Options) *App                 { return &App{} }
func (*App) Run(context.Context) error { return nil }
func (*App) Quit()                     {}
