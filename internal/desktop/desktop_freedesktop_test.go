//go:build (linux || freebsd || openbsd || netbsd) && !android

package desktop

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMenuLabel(t *testing.T) {
	// dbusmenu reads "_" as a mnemonic marker and "__" as an underscore.
	if got := MenuLabel("Allow john_doe to control tailmix…"); got != "Allow john__doe to control tailmix…" {
		t.Fatalf("MenuLabel = %q", got)
	}
}

func TestPlasmaPanel(t *testing.T) {
	noKDEReader(t)
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	user, sysConf := filepath.Join(root, "config"), filepath.Join(root, "etc-xdg")
	userData, sysData := filepath.Join(root, "data"), filepath.Join(root, "usr-share")
	theme := func(dir, name, bg string) {
		write(filepath.Join(dir, "plasma", "desktoptheme", name, "colors"),
			"[Colors:View]\nBackgroundNormal=255,255,255\n\n[Colors:Window]\nBackgroundNormal="+bg+"\n")
	}
	theme(sysData, "openSUSEdark", "49,54,59")
	theme(sysData, "breeze-light", "239, 240, 241")
	write(filepath.Join(sysData, "plasma", "desktoptheme", "default", "metadata.json"), "{}")
	configs, datas := []string{user, sysConf}, []string{userData, sysData}

	cases := []struct {
		name     string
		userRC   string
		systemRC string
		want     Theme
	}{
		{"dark theme from the user's plasmarc", "[Theme]\nname=openSUSEdark\n", "", Dark},
		{"light theme, spaces in the color", "[Theme]\nname=breeze-light\n", "", Light},
		{"system default when the user sets none", "", "[Theme]\nname=openSUSEdark\n", Dark},
		{"user setting wins", "[Theme]\nname=breeze-light\n", "[Theme]\nname=openSUSEdark\n", Light},
		{"theme without colors follows the color scheme", "[Theme]\nname=default\n", "", Unknown},
		{"no plasmarc: default theme", "", "", Unknown},
		{"name from another section is ignored", "[Other]\nname=openSUSEdark\n", "", Unknown},
		{"path in the name is refused", "[Theme]\nname=../../usr-share/plasma/desktoptheme/openSUSEdark\n", "", Unknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			os.Remove(filepath.Join(user, "plasmarc"))
			os.Remove(filepath.Join(sysConf, "plasmarc"))
			if c.userRC != "" {
				write(filepath.Join(user, "plasmarc"), c.userRC)
			}
			if c.systemRC != "" {
				write(filepath.Join(sysConf, "plasmarc"), c.systemRC)
			}
			if got := plasmaPanel(configs, datas); got != c.want {
				t.Errorf("plasmaPanel = %v, want %v", got, c.want)
			}
		})
	}

	// Plasma uses only the first colors file it finds: a user copy of a
	// theme overrides the system one, even when the copy has no window
	// background of its own.
	write(filepath.Join(user, "plasmarc"), "[Theme]\nname=openSUSEdark\n")
	theme(userData, "openSUSEdark", "250,250,250")
	if got := plasmaPanel(configs, datas); got != Light {
		t.Errorf("user theme copy: plasmaPanel = %v, want Light", got)
	}
	write(filepath.Join(userData, "plasma", "desktoptheme", "openSUSEdark", "colors"), "[Colors:View]\nBackgroundNormal=0,0,0\n")
	if got := plasmaPanel(configs, datas); got != Unknown {
		t.Errorf("user theme copy without a window color: plasmaPanel = %v, want Unknown", got)
	}
	// A colors path that is not a regular file is skipped, as Plasma does.
	userColors := filepath.Join(userData, "plasma", "desktoptheme", "openSUSEdark", "colors")
	if err := os.Remove(userColors); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(userColors, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := plasmaPanel(configs, datas); got != Dark {
		t.Errorf("colors directory in the user copy: plasmaPanel = %v, want Dark from the system copy", got)
	}
	if err := os.Remove(userColors); err != nil {
		t.Fatal(err)
	}
	// A FIFO is skipped too, instead of blocking the read.
	if err := syscall.Mkfifo(userColors, 0o644); err != nil {
		t.Fatal(err)
	}
	within(t, "plasmaPanel with a FIFO", func() {
		if got := plasmaPanel(configs, datas); got != Dark {
			t.Errorf("colors FIFO in the user copy: plasmaPanel = %v, want Dark from the system copy", got)
		}
	})
	if err := syscall.Mkfifo(filepath.Join(user, "plasmarc.fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	within(t, "kconfigValue on a FIFO", func() {
		if _, ok := kconfigValue([]string{filepath.Join(user, "plasmarc.fifo")}, "Theme", "name"); ok {
			t.Error("read a value from a FIFO")
		}
	})
	if err := os.Remove(userColors); err != nil {
		t.Fatal(err)
	}
	theme(userData, "openSUSEdark", "#31363b")
	if got := plasmaPanel(configs, datas); got != Dark {
		t.Errorf("hex color: plasmaPanel = %v, want Dark", got)
	}
}

// within fails the test if f takes too long, as a read that blocks would.
func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not return", what)
	}
}

type kconfigCase struct {
	name           string
	user, mid, sys string // the user's file, then defaults by priority
	want           string
	wantOK         bool
}

// kconfigCases are Theme/name lookups in plasmarc files.
func kconfigCases() []kconfigCase {
	lockedSys := "[Theme][$i]\nx=1\n[Theme]\nname=s\n"
	return []kconfigCase{
		{"user overrides system", "[Theme]\nname=u\n", "", "[Theme]\nname=s\n", "u", true},
		{"system when the user has none", "[Other]\nname=u\n", "", "[Theme]\nname=s\n", "s", true},
		{"defaults cascade", "", "[Theme]\nname=m\n", "[Theme]\nname=s\n", "m", true},
		{"last entry in a file wins", "[Theme]\nname=a\nname=b\n", "", "", "b", true},
		{"group can repeat", "[Theme]\nname=a\n[Other]\nx=1\n[Theme]\nname=b\n", "", "", "b", true},
		{"immutable group", "[Theme]\nname=u\n", "[Theme]\nname=m\n", "[Theme][$i]\nname=s\n", "s", true},
		{"immutable key", "[Theme]\nname=u\n", "", "[Theme]\nname[$i]=s\n", "s", true},
		{"immutable file", "[Theme]\nname=u\n", "", "[$i]\n[Theme]\nname=s\n", "s", true},
		{"immutable file after a default-group entry", "[Theme]\nname=u\n", "", "x=1\n[$i]\n[Theme]\nname=s\n", "s", true},
		{"immutable file after a group", "[Theme]\nname=u\n", "", "[Other]\na=1\n[$i]\n[Theme]\nname=s\n", "s", true},
		{"lock ends at the next header of the group", "", "", "[Theme][$i]\nother=1\n[Theme]\nname=a\nname=b\n", "b", true},
		{"lock ends at the next header in the user's file", "[Theme][$i]\nother=1\n[Theme]\nname=u\n", "", "[Theme]\nname=s\n", "u", true},
		{"immutable key holds in its own file", "", "", "[Theme]\nname[$i]=s\nname=t\n", "s", true},
		{"immutable group holds in its own file", "", "", "[Theme][$i]\nname=s\nname=t\n", "s", true},
		{"immutable group without the key", "[Theme]\nname=u\n", "", "[Theme][$i]\nother=1\n", "", false},
		{"locked group takes no new key from defaults", "", "[Theme]\nname=m\n", "[Theme][$i]\nother=1\n", "", false},
		{"locked group skips the user's file", "[Theme]\nname=u\n", "", lockedSys, "s", true},
		{"locked group's plain key changes in defaults", "[Theme]\nname=u\n", "[Theme]\nname=m\n", lockedSys, "m", true},
		{"malformed header keeps the group", "[Theme]\n[Broken\nname=u\n", "", "", "u", true},
		{"text after a header", "[Theme]junk\nname=u\n", "", "", "u", true},
		{"escaped header", "[Th\\x65me]\nname=u\n", "", "", "u", true},
		{"space before the options is part of the key", "[Theme]\nname [$i]=u\n", "", "[Theme]\nname=s\n", "s", true},
		{"expansion", "[Theme]\nname[$e]=${TRAY_TEST_THEME}\n", "", "", "fromenv", true},
		{"no expansion without the flag", "[Theme]\nname=$TRAY_TEST_THEME\n", "", "", "$TRAY_TEST_THEME", true},
		{"hex escape", "[Theme]\nname=my\\x2dtheme\n", "", "", "my-theme", true},
		{"short hex escape", "[Theme]\nname=a\\x4\n", "", "", "ax", true},
		{"bad hex escape", "[Theme]\nname=a\\xzzb\n", "", "", "axb", true},
		{"escapes", "[Theme]\nname=\\sa\\\\b\n", "", "", " a\\b", true},
		{"list escapes kept", "[Theme]\nname=a\\;b\\,c\n", "", "", "a\\;b\\,c", true},
		{"unknown escape", "[Theme]\nname=\\sa\\qb\n", "", "", " a\\\\qb", true},
		{"final backslash dropped", "[Theme]\nname=ab\\\n", "", "", "ab", true},
		{"localized key ignored", "[Theme]\nname[de]=x\nname[de][$i]=y\n", "", "[Theme]\nname=s\n", "s", true},
		{"deleted key", "[Theme]\nname[$d]=\n", "", "[Theme]\nname=s\n", "", false},
		{"deleted key, then set", "[Theme]\nname[$d]\nname=u\n", "", "[Theme]\nname=s\n", "u", true},
		{"comments and spaces", "# c\n[Theme]\n  name = u \n", "", "", "u", true},
		{"99 malformed lines", strings.Repeat("bad\n", 99) + "[Theme]\nname=u\n", "", "[Theme]\nname=s\n", "u", true},
		{"100 malformed lines end the file", strings.Repeat("bad\n", 100) + "[Theme]\nname=u\n", "", "[Theme]\nname=s\n", "s", true},
		{"large file", strings.Repeat("# padding padding padding padding\n", 64<<10) + "[Theme]\nname=u\n", "", "", "u", true},
	}
}

// noKDEReader makes plasmaPanel use the Go port, for the test.
func noKDEReader(t *testing.T) {
	old := kdeReaders
	kdeReaders = nil
	t.Cleanup(func() { kdeReaders = old })
}

func TestKConfigValue(t *testing.T) {
	dir := t.TempDir()
	file := func(name, body string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Setenv("TRAY_TEST_THEME", "fromenv")
	for _, c := range kconfigCases() {
		t.Run(c.name, func(t *testing.T) {
			paths := []string{file("user", c.user), file("mid", c.mid), file("sys", c.sys), filepath.Join(dir, "missing")}
			got, ok := kconfigValue(paths, "Theme", "name")
			if got != c.want || ok != c.wantOK {
				t.Errorf("kconfigValue = %q, %v; want %q, %v", got, ok, c.want, c.wantOK)
			}
		})
	}
}

// TestKDERead runs the same lookups through KDE's own reader, where it is
// installed, which checks the Go port against KConfig itself.
func TestKDERead(t *testing.T) {
	needKReadConfig6(t)
	old := kdeReaders
	kdeReaders = []string{"kreadconfig6"}
	t.Cleanup(func() { kdeReaders = old })
	t.Setenv("TRAY_TEST_THEME", "fromenv")
	// Localized entries in the cases are for de, which this locale skips.
	t.Setenv("LC_ALL", "fr_FR.UTF-8")
	t.Setenv("LANGUAGE", "")
	base := t.TempDir()
	dirs := []string{filepath.Join(base, "user"), filepath.Join(base, "mid"), filepath.Join(base, "sys"), filepath.Join(base, "missing")}
	for _, d := range dirs[:3] {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range kconfigCases() {
		t.Run(c.name, func(t *testing.T) {
			for i, body := range []string{c.user, c.mid, c.sys} {
				if err := os.WriteFile(filepath.Join(dirs[i], "plasmarc"), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got, ok, read := (&kdeReader{}).read(dirs, "plasmarc", "Theme", "name")
			if !read {
				t.Fatal("kreadconfig6 did not run")
			}
			if got != c.want || ok != c.wantOK {
				t.Errorf("kreadconfig6 = %q, %v; want %q, %v", got, ok, c.want, c.wantOK)
			}
		})
	}
	// A localized entry for the user's locale wins, as Plasma reads it.
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	if err := os.WriteFile(filepath.Join(dirs[0], "plasmarc"), []byte("[Theme]\nname[de]=x\nname=u\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := (&kdeReader{}).read(dirs, "plasmarc", "Theme", "name"); got != "x" {
		t.Errorf("localized entry: got %q, want x", got)
	}
}

// needKReadConfig6 skips the test unless a kreadconfig6 that knows
// --include-globals is installed.
func needKReadConfig6(t *testing.T) {
	t.Helper()
	out, _ := exec.Command("kreadconfig6", "--help").CombinedOutput()
	if !strings.Contains(string(out), "--include-globals") {
		t.Skip("no kreadconfig6 with --include-globals")
	}
}

// plasmaFiles writes a plasmarc naming theme and the colors files of two
// themes, dark and light, and returns the config and data directories.
func plasmaFiles(t *testing.T, theme string) (configs, datas []string) {
	t.Helper()
	base := t.TempDir()
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	configs = []string{filepath.Join(base, "config"), filepath.Join(base, "xdg")}
	datas = []string{filepath.Join(base, "data")}
	write(filepath.Join(configs[0], "plasmarc"), "[Theme]\nname="+theme+"\n")
	write(filepath.Join(datas[0], "plasma", "desktoptheme", "dark", "colors"), "[Colors:Window]\nBackgroundNormal=20,20,20\n")
	write(filepath.Join(datas[0], "plasma", "desktoptheme", "light", "colors"), "[Colors:Window]\nBackgroundNormal=250,250,250\n")
	write(filepath.Join(datas[0], "plasma", "desktoptheme", "nocolor", "colors"), "[Colors:Window]\nForegroundNormal=0,0,0\n")
	return configs, datas
}

// fakeReader installs a shell script as the only KDE reader, named name.
func fakeReader(t *testing.T, name, script string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := kdeReaders
	kdeReaders = []string{p}
	t.Cleanup(func() { kdeReaders = old })
}

func TestPlasmaPanelKDEReader(t *testing.T) {
	// The reader's answer wins over the Go port's.
	configs, datas := plasmaFiles(t, "light")
	fakeReader(t, "kreadconfig-fake", `case "$*" in *BackgroundNormal*) echo 20,20,20;; *) echo dark;; esac`)
	if got := plasmaPanel(configs, datas); got != Dark {
		t.Errorf("with the reader: plasmaPanel = %v, want Dark", got)
	}

	// A reader that doesn't answer in time leaves the Go port to answer,
	// after one wait only.
	defer func(first, d time.Duration) { kdeFirstReadTimeout, kdeReadTimeout = first, d }(kdeFirstReadTimeout, kdeReadTimeout)
	kdeFirstReadTimeout, kdeReadTimeout = 100*time.Millisecond, 50*time.Millisecond
	fakeReader(t, "kreadconfig-fake", "exec sleep 10")
	start := time.Now()
	within(t, "plasmaPanel with a slow reader", func() {
		if got := plasmaPanel(configs, datas); got != Light {
			t.Errorf("slow reader: plasmaPanel = %v, want Light from the Go port", got)
		}
	})
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Errorf("slow reader held plasmaPanel up for %v", took)
	}
}

func TestKDEReadFirstWait(t *testing.T) {
	// The first read may take longer than the rest, as at login.
	defer func(first, d time.Duration) { kdeFirstReadTimeout, kdeReadTimeout = first, d }(kdeFirstReadTimeout, kdeReadTimeout)
	kdeFirstReadTimeout, kdeReadTimeout = 2*time.Second, 50*time.Millisecond
	fakeReader(t, "kreadconfig-fake", "sleep 0.3; echo dark")
	k := &kdeReader{}
	if v, ok, read := k.read(nil, "plasmarc", "Theme", "name"); v != "dark" || !ok || !read {
		t.Errorf("slow first read = %q, %v, %v; want dark", v, ok, read)
	}
	if _, _, read := k.read(nil, "plasmarc", "Theme", "name"); read {
		t.Error("a later read as slow as the first was not cut short")
	}
}

func TestKDEReadWithoutGlobalsFlag(t *testing.T) {
	// A kreadconfig6 that doesn't know --include-globals still answers.
	fakeReader(t, "kreadconfig6", `case "$1" in --include-globals) echo "kreadconfig6: Unknown option 'include-globals'." >&2; exit 1;; esac; echo dark`)
	if v, ok, read := (&kdeReader{}).read(nil, "plasmarc", "Theme", "name"); v != "dark" || !ok || !read {
		t.Errorf("read = %q, %v, %v; want dark", v, ok, read)
	}
}

func TestKDEEnv(t *testing.T) {
	defer func(f func() string) { utf8Locale = f }(utf8Locale)
	get := func(env []string, name string) (string, bool) {
		for _, kv := range env {
			if k, v, _ := strings.Cut(kv, "="); k == name {
				return v, true
			}
		}
		return "", false
	}
	for _, name := range []string{"LC_ALL", "LC_CTYPE", "LANG", "LC_MESSAGES"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}

	// A UTF-8 locale is left alone.
	utf8Locale = func() string { return "C.UTF-8" }
	t.Setenv("LANG", "de_DE.UTF-8")
	env, ok := kdeEnv([]string{"/home"})
	if _, set := get(env, "LC_CTYPE"); set || !ok {
		t.Errorf("UTF-8 LANG: LC_CTYPE set %v, utf8OK %v", set, ok)
	}
	if v, _ := get(env, "XDG_CONFIG_DIRS"); v != "/nonexistent/tailmix-tray" {
		t.Errorf("no system dirs: XDG_CONFIG_DIRS = %q", v)
	}

	// A non-UTF-8 LANG gets a UTF-8 LC_CTYPE.
	t.Setenv("LANG", "de_DE.ISO-8859-1")
	env, ok = kdeEnv(nil)
	if v, _ := get(env, "LC_CTYPE"); v != "C.UTF-8" || !ok {
		t.Errorf("ISO LANG: LC_CTYPE = %q, utf8OK %v", v, ok)
	}

	// A non-UTF-8 LC_ALL moves to the other categories.
	t.Setenv("LC_ALL", "C")
	t.Setenv("LC_MESSAGES", "fr_FR.UTF-8")
	env, ok = kdeEnv(nil)
	if _, set := get(env, "LC_ALL"); set || !ok {
		t.Errorf("LC_ALL=C: LC_ALL still set %v, utf8OK %v", set, ok)
	}
	for name, want := range map[string]string{"LC_CTYPE": "C.UTF-8", "LC_MESSAGES": "C", "LC_NUMERIC": "C"} {
		if v, _ := get(env, name); v != want {
			t.Errorf("LC_ALL=C: %s = %q, want %q", name, v, want)
		}
	}
	if n := strings.Count(strings.Join(env, "\n"), "LC_MESSAGES="); n != 1 {
		t.Errorf("LC_MESSAGES set %d times", n)
	}

	// With no UTF-8 locale, a reader answer with '?' goes to the port.
	utf8Locale = func() string { return "" }
	if _, ok = kdeEnv(nil); ok {
		t.Error("utf8OK with no UTF-8 locale")
	}
	fakeReader(t, "kreadconfig-fake", "echo 'Th?me'")
	if _, _, read := (&kdeReader{}).read(nil, "plasmarc", "Theme", "name"); read {
		t.Error("took a value with '?' from a reader that could not print UTF-8")
	}
	t.Setenv("LC_ALL", "")
	t.Setenv("LANG", "en_US.UTF-8")
	if v, _, read := (&kdeReader{}).read(nil, "plasmarc", "Theme", "name"); v != "Th?me" || !read {
		t.Errorf("UTF-8 locale: read = %q, %v; want the '?' kept", v, read)
	}
}

func TestIsUTF8Locale(t *testing.T) {
	for name, want := range map[string]bool{
		"en_US.UTF-8": true, "C.utf8": true, "sr_RS.UTF-8@latin": true,
		"C": false, "POSIX": false, "de_DE.ISO-8859-1": false, "": false, "de_DE@euro": false,
	} {
		if got := isUTF8Locale(name); got != want {
			t.Errorf("isUTF8Locale(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestPlasmaPanelKDEGlobals(t *testing.T) {
	needKReadConfig6(t)
	old := kdeReaders
	kdeReaders = []string{"kreadconfig6"}
	t.Cleanup(func() { kdeReaders = old })
	// A colors file without the window background takes it from the color
	// scheme in kdeglobals, as Plasma does.
	configs, datas := plasmaFiles(t, "nocolor")
	if err := os.WriteFile(filepath.Join(configs[0], "kdeglobals"), []byte("[Colors:Window]\nBackgroundNormal=30,30,30\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := plasmaPanel(configs, datas); got != Dark {
		t.Errorf("plasmaPanel = %v, want Dark from kdeglobals", got)
	}
	// The real reader agrees with the port on a plain theme.
	configs, datas = plasmaFiles(t, "light")
	if got := plasmaPanel(configs, datas); got != Light {
		t.Errorf("plasmaPanel = %v, want Light", got)
	}
}

func TestKConfigExpand(t *testing.T) {
	t.Setenv("TRAY_TEST_THEME", "fromenv")
	t.Setenv("TRAY_T\xc9ST", "latin")
	t.Setenv("TRAY_?", "greek")
	t.Setenv("TRAY_EMPTY", "")
	t.Setenv("HOME", "/home/u")
	t.Setenv("XDG_CONFIG_HOME", "/cfg")
	t.Setenv("XDG_DATA_HOME", "relative")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("QT_CACHE_HOME", "")
	t.Setenv("QT_CONFIG_HOME", "")
	t.Setenv("QT_DATA_HOME", "")
	for _, c := range []struct{ in, want string }{
		{"${TRAY_TEST_THEME}", "fromenv"},
		{"x$TRAY_TEST_THEME.y", "xfromenv.y"},
		{"a$$b", "a$b"},
		{"a$$$TRAY_TEST_THEME", "a$fromenv"},
		{"a$-b", "a-b"},
		{"$(cmd)", "(cmd)"},
		{"a${}b", "ab"},
		{"x${TRAY_TEST_THEME", "xfromenv"},
		{"x${", "x"},
		{"end$", "end$"},
		{"$TRAY_T\u00c9ST!", "latin!"},
		{"$TRAY_\u03a9!", "greek!"},
		{"$TRAY_EMPTY|$TRAY_UNSET|", "||"},
		{"$QT_CONFIG_HOME/a", "/cfg/a"},
		{"$QT_DATA_HOME/a", "/home/u/.local/share/a"},
		{"$QT_CACHE_HOME/a", "/home/u/.cache/a"},
	} {
		if got := kconfigExpand(c.in); got != c.want {
			t.Errorf("kconfigExpand(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	t.Setenv("QT_CONFIG_HOME", "/qt")
	if got := kconfigExpand("$QT_CONFIG_HOME"); got != "/qt" {
		t.Errorf("set QT_CONFIG_HOME: got %q", got)
	}
}

func TestParseKColor(t *testing.T) {
	cases := []struct {
		in      string
		r, g, b int
		ok      bool
	}{
		{"49,54,59", 49, 54, 59, true},
		{" 239, 240, 241 ", 239, 240, 241, true},
		{"1,2,3,128", 1, 2, 3, true},
		{"#31363b", 0x31, 0x36, 0x3b, true},
		{"#ff31363b", 0x31, 0x36, 0x3b, true},
		{"#fff", 255, 255, 255, true},
		{"256,0,0", 0, 0, 0, false},
		{"1,2", 0, 0, 0, false},
		{"49,54,59,abc", 0, 0, 0, false},
		{"#12345", 0, 0, 0, false},
		{"black", 0, 0, 0, false},
	}
	for _, c := range cases {
		r, g, b, ok := parseKColor(c.in)
		if ok != c.ok || ok && (r != c.r || g != c.g || b != c.b) {
			t.Errorf("parseKColor(%q) = %d,%d,%d,%v; want %d,%d,%d,%v", c.in, r, g, b, ok, c.r, c.g, c.b, c.ok)
		}
	}
}

func TestConfigDirsKDEDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("XDG_CONFIG_DIRS", "/etc/xdg")
	if got := configDirs(); !slices.Equal(got, []string{home, "/etc/xdg"}) {
		t.Errorf("without kdedefaults: %v", got)
	}
	kd := filepath.Join(home, "kdedefaults")
	if err := os.Mkdir(kd, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := configDirs(); !slices.Equal(got, []string{home, kd, "/etc/xdg"}) {
		t.Errorf("kdedefaults not added after the user's directory: %v", got)
	}
	t.Setenv("XDG_CONFIG_DIRS", "/etc/xdg:"+kd+"/")
	if got := configDirs(); !slices.Equal(got, []string{home, "/etc/xdg", kd + "/"}) {
		t.Errorf("kdedefaults already listed should be left in place: %v", got)
	}
}
