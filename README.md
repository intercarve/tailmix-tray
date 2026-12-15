# tailmix-tray

A system tray icon and menu for [tailmix](https://github.com/maisem/tailmix),
which connects one machine to several Tailscale tailnets at once.

tailmix runs headless: a daemon, `tailmixd`, and a CLI. This adds one tray
icon for the whole daemon. It does not use one Tailscale tray per profile, so
its menu matches how tailmix works: a set of profiles and one exit node for
the machine.

It is not part of tailmix and is not affiliated with Tailscale.

## What it shows

The icon is drawn from a 3×3 grid of dots:

| Icon | Meaning |
| --- | --- |
| An X of hollow rings | tailmixd is not running or is down, or no profile is connected |
| A solid X: the corners and centre | At least one profile is connected |
| All nine dots | Traffic leaves through an exit node |
| Bottom-right dot replaced by an amber triangle | Something needs you: a profile needs login or failed, tailmixd reported a warning, or the exit node is not working |

The menu has:

- How many tailnets are connected, and the exit node in use.
- One submenu per profile, showing its DNS name and addresses, its last
  error, and **Log in…** when it needs login. **Restart**, **Disable** and
  **Enable** act on it.
- **Exit node**: **None**, then the available exit nodes, grouped by profile
  when more than one profile offers them. Location-based exit nodes, such as
  Mullvad's, are grouped by country.
- **Disconnect all** or **Connect**: `tailmix down` or `tailmix up`.
- **Allow *you* to control tailmix…**, when you are not a tailmix operator
  yet (see below).

It follows tailmixd's change notifications, so the menu updates as soon as
anything changes. If tailmixd stops, it waits and reconnects.

## Requirements

- tailmix v0.1.23 or later. Earlier versions lack the change notifications,
  so the tray only refreshes about every 15 seconds.
- A tray that supports StatusNotifierItem (see below).
- Changing anything from the menu needs root or a tailmix operator. Showing
  state does not. Until you are an operator, the menu has **Allow *you* to
  control tailmix…**. It asks for an administrator's password once, through
  polkit (`pkexec`), and then adds you. It does this by running
  `tailmix-tray -add-operator <user>` as root. To do it by hand instead:

  ```sh
  sudo curl --unix-socket /var/run/tailmix/tailmixd.sock \
    -X PATCH -H 'Content-Type: application/json' \
    -d "{\"add\":[\"$USER\"]}" http://tailmixd/v1/operators
  ```

  If you are not an operator, a change from the menu fails with a desktop
  notification that says so.

## Install

```sh
CGO_ENABLED=0 go install github.com/intercarve/tailmix-tray/cmd/tailmix-tray@latest
```

`CGO_ENABLED=0` makes the tray look up users and groups the way tailmix's
release builds do, from `/etc/passwd` and `/etc/group` only. A cgo build would
also consult NSS sources such as LDAP or SSSD, and could then disagree with
tailmixd about whether you are an operator. (On macOS the tray needs cgo for
the menu bar, so leave it out there.)

To start it when you log in, copy `packaging/tailmix-tray.desktop` to
`~/.config/autostart/`. If `tailmix-tray` is not on your session's `PATH`, as
`~/go/bin` often is not, change its `Exec=` line to the full path.

On desktops without XDG autostart, such as sway or i3, start `tailmix-tray` from
the window manager's config instead.

Only one tray runs per user session: a second copy exits at once.

### Options

```text
-panel auto|dark|light   color of the panel behind the icon (default auto)
-socket PATH             tailmixd's control socket (default
                         $TAILMIX_SOCKET_DIR/tailmixd.sock, or
                         /var/run/tailmix/tailmixd.sock)
-version                 print the version
```

With `-panel auto`, GNOME-based desktops get the light glyph, because GNOME's
top bar is always dark. On KDE Plasma, the Plasma theme decides: the panel
takes its color from the theme, which can differ from the color scheme apps
use (openSUSE ships a dark panel with light apps). Themes with no colors of
their own, such as Breeze's default, follow the color scheme. Elsewhere the
desktop's color scheme decides, read from the XDG desktop portal, with the
light glyph as the fallback. Use `-panel` if the result is still wrong for
your panel. The theme is read when the tray starts, so restart it after
changing themes.

## Desktop support

The tray is a freedesktop.org StatusNotifierItem, with its menu over
`com.canonical.dbusmenu`. Most current panels host those:

| Desktop or bar | Notes |
| --- | --- |
| KDE Plasma | Works; this is where it is tested |
| GNOME | Needs the AppIndicator extension, which Ubuntu ships enabled |
| XFCE, Cinnamon, MATE, LXQt, Budgie | Use the panel's status notifier or tray applet |
| sway, Hyprland and others with waybar | Enable waybar's `tray` module |
| i3bar and other XEmbed-only trays | Run [snixembed](https://git.sr.ht/~steef/snixembed) to bridge |

Starting the tray before the panel is fine: it registers once the panel's
tray host appears. Only the tray library's first registration, at startup,
lets D-Bus start a tray host that is installed but not running; the tray's
own registrations after that never do. It also registers again when the panel restarts, as after
suspend and resume with some bars. (The tray library alone can lose the icon
then: [fyne-io/systray#131](https://github.com/fyne-io/systray/issues/131).
The tray works around it until the library's fix,
[#132](https://github.com/fyne-io/systray/pull/132), is released.)

Notifications go through `org.freedesktop.Notifications`, which every major
desktop and most notification daemons provide. Login pages open with
`xdg-open`.

## Platforms

tailmix runs on Linux and macOS.

- **Linux**: the main target, tested.
- **FreeBSD, OpenBSD, NetBSD**: the tray builds, but there is no tailmixd to
  connect to.
- **macOS**: builds with cgo, using a menu bar template icon and Notification
  Center, but it has not been tested. For a Mac, the native Swift menu bar
  app from [tailmix#20](https://github.com/maisem/tailmix/issues/20)
  ([jovobe/tailmix, `menu-bar-app`](https://github.com/jovobe/tailmix/tree/menu-bar-app))
  is the better fit. [tailmix#21](https://github.com/maisem/tailmix/issues/21)
  describes a fork of it with a redesigned menu. Both use the same control
  API as this tray.
- **Windows**: the tray builds, but tailmix does not run on Windows.

Everything platform-specific is in a few small files, so supporting another
platform means adding to them:

- `internal/daemon/dial_*.go`: how to reach tailmixd. This is the one piece
  a Windows port would need, for whatever transport tailmixd uses there.
- `internal/desktop/desktop_*.go`: notifications, opening URLs, the panel
  theme and running a command as an administrator.
- `internal/tray/platform_*.go`: running the tray loop and setting the icon.
- `internal/instance/instance_*.go`: the one-tray-per-session lock.

## Development

```sh
make check
```

The tests do not run on each push, so run `make check` on Linux and on a Mac
before each release. It checks formatting and `go.mod`, runs the tests with
and without the race detector, and builds for the other platforms. The CI
workflow runs the same checks on GitHub, but only when started by hand.

`internal/tray` has an end-to-end test that runs the tray on a private D-Bus
session against a fake tailmixd and clicks its menu items. It needs
`dbus-daemon` and is skipped under `-race`, because the tray library
(`fyne.io/systray` v1.12.2) has a harmless data race on its menu version,
fixed by [fyne-io/systray#141](https://github.com/fyne-io/systray/pull/141),
which is not merged yet.

The code is laid out as:

- `internal/daemon`: a client for tailmixd's control API, with only the
  fields the tray reads. It does not import tailmix, whose module pulls in
  all of Tailscale.
- `internal/model`: turns tailmixd's state into what the menu shows. It is
  platform-neutral, and most of the logic and tests live here.
- `internal/icon`: draws the icon in code.
- `internal/tray`: the tray app and its menu.

## License

BSD 3-Clause, the same as tailmix. See [LICENSE](LICENSE).
