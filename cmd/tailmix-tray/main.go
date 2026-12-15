// Command tailmix-tray shows tailmixd's state in the desktop's tray and lets
// the user switch the exit node and manage profiles from its menu.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"os/user"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/intercarve/tailmix-tray/internal/daemon"
	"github.com/intercarve/tailmix-tray/internal/desktop"
	"github.com/intercarve/tailmix-tray/internal/icon"
	"github.com/intercarve/tailmix-tray/internal/instance"
	"github.com/intercarve/tailmix-tray/internal/tray"
)

func main() {
	log.SetFlags(0)
	log.SetPrefix("tailmix-tray: ")
	socket := flag.String("socket", daemon.DefaultSocketPath(), "path of tailmixd's control socket")
	panel := flag.String("panel", "auto", "color of the panel behind the icon: auto, dark or light")
	showVersion := flag.Bool("version", false, "print the version and exit")
	addOperator := flag.String("add-operator", "", "as root, make `user` a tailmix operator and exit (the tray's menu runs this through pkexec)")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Usage: tailmix-tray [flags]\n\nShow tailmix in the desktop's system tray.\n\nFlags:\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	if *showVersion {
		fmt.Println("tailmix-tray", version())
		return
	}
	if *addOperator != "" {
		if err := runAddOperator(*socket, *addOperator); err != nil {
			log.Fatal(err)
		}
		return
	}
	if !tray.Supported {
		log.Fatalf("no tray support on %s", runtime.GOOS)
	}
	style, err := panelStyle(*panel)
	if err != nil {
		log.Print(err)
		flag.Usage()
		os.Exit(2)
	}

	release, err := instance.Lock()
	if errors.Is(err, instance.ErrRunning) {
		log.Print(err)
		return
	}
	if err != nil {
		log.Fatal(err)
	}
	defer release()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	opts := tray.Options{
		Client: daemon.New(daemon.Dialer(*socket)),
		Style:  style,
		Logf:   log.Printf,
	}
	if account, err := currentAccount(); err != nil {
		log.Printf("look up the current user: %v", err)
	} else if exe, err := os.Executable(); err != nil {
		log.Printf("find this program: %v", err)
	} else {
		opts.Account = account
		opts.GrantControl = func(ctx context.Context) error {
			// pkexec does not pass on the environment, so pass the socket.
			return desktop.RunAsAdmin(ctx, exe, "-socket", *socket, "-add-operator", account.Name)
		}
	}
	err = tray.New(opts).Run(ctx)
	if err != nil {
		log.Fatal(err)
	}
}

// runAddOperator makes user a tailmix operator. tailmixd allows it only
// from root, so the tray runs this mode through pkexec.
func runAddOperator(socket, user string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := daemon.New(daemon.Dialer(socket)).AddOperator(ctx, user); err != nil {
		return fmt.Errorf("make %s a tailmix operator: %w", user, err)
	}
	log.Printf("%s is now a tailmix operator", user)
	return nil
}

// currentAccount describes the user running the tray, with the groups that
// tailmixd matches operators against. The primary group is always among
// them, as the kernel always reports it to tailmixd; if the other groups
// cannot be listed, it is the only one.
func currentAccount() (*daemon.Account, error) {
	u, err := user.Current()
	if err != nil {
		return nil, err
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("user ID %q: %w", u.Uid, err)
	}
	gids := []string{u.Gid}
	if all, err := u.GroupIds(); err != nil {
		log.Printf("list the current user's groups: %v", err)
	} else {
		gids = append(gids, all...)
	}
	account := &daemon.Account{Name: u.Username, UID: uint32(uid)}
	for _, gid := range gids {
		if n, err := strconv.ParseUint(gid, 10, 32); err == nil && !slices.Contains(account.GIDs, uint32(n)) {
			account.GIDs = append(account.GIDs, uint32(n))
		}
	}
	return account, nil
}

func panelStyle(panel string) (icon.Style, error) {
	switch panel {
	case "dark":
		return icon.ForDarkPanel, nil
	case "light":
		return icon.ForLightPanel, nil
	case "auto":
		if desktop.PanelTheme() == desktop.Light {
			return icon.ForLightPanel, nil
		}
		// Most panels are dark, and GNOME's always is.
		return icon.ForDarkPanel, nil
	}
	return 0, fmt.Errorf("unknown -panel %q: want auto, dark or light", panel)
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}
