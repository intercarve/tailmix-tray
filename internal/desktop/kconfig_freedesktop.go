//go:build (linux || freebsd || openbsd || netbsd) && !android

package desktop

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unicode"
)

// kconfigValue reads one key from a cascade of KDE config files the way
// KConfig does, for when KDE's own reader is missing or slow (see
// kdeReader.read). It follows KConfig (KConfigIniBackend::parseConfig, KEntryMap::setEntry and
// KConfigPrivate::expandString in KF6). paths are listed highest priority
// first, as XDG directories are; paths[0] is the user's own file and the
// rest are defaults.
//
// Files are read from the lowest priority up, so a later-read file
// overrides an earlier one, except that:
//   - an entry marked immutable, by [$i] on the key, on its group's header
//     or by a [$i] line earlier in its file, cannot be changed afterwards;
//   - after a file with a [$i] header for the group, later files cannot add
//     the key to it, and the user's own file is skipped for the group;
//   - a file with a [$i] line ends the cascade.
//
// [$e] expands environment variables (see kconfigExpand) and [$d] deletes
// the key. Localized entries, such as key[de]=, are ignored: KConfig picks
// them by Qt's locale, which only Qt can work out exactly, and a theme name
// is not localized. As in KConfig, a file stops being read after 100 malformed
// lines, and a line longer than 1.5 MiB is read as several.
func kconfigValue(paths []string, group, key string) (string, bool) {
	s := kconfigState{group: group, key: key, locked: map[string]bool{}}
	for i := len(paths) - 1; i >= 0; i-- {
		if s.parse(paths[i], i == 0) {
			break
		}
	}
	if !s.exists || s.deleted {
		return "", false
	}
	if s.expand {
		return kconfigExpand(s.value), true
	}
	return s.value, true
}

const (
	kconfigMaxErrors = 100
	kconfigMaxLine   = 3 << 19 // 1.5 MiB
)

// kconfigState is what KConfig's entry map holds for one key, and which
// groups a finished file locked.
type kconfigState struct {
	group, key string
	locked     map[string]bool

	exists, deleted, immutable, expand bool
	value                              string
}

// parse reads one file and reports whether it locked itself with a [$i]
// line, which ends the cascade. A file that cannot be opened, or that is not
// a regular file, is skipped.
func (s *kconfigState) parse(path string, user bool) bool {
	f, ok := openRegular(path)
	if !ok {
		return false
	}
	defer f.Close()
	r := bufio.NewReader(f)
	var (
		fileImm, groupImm, skip bool
		group                   = "<default>"
		errs                    int
		lockGroups              []string // locked once the file is read
	)
	for errs < kconfigMaxErrors {
		raw, err := kconfigLine(r)
		if err != nil && err != io.EOF {
			return false // As KConfig: what was read stays, without the locks.
		}
		if len(raw) == 0 && err == io.EOF {
			break
		}
		line := trimASCII(raw)
		switch {
		case len(line) == 0 || line[0] == '#':
		case line[0] == '[':
			groupImm = fileImm
			name, fileLock, groupLock, ok := kconfigHeader(line)
			if fileLock {
				fileImm = true
			}
			if groupLock {
				groupImm = true
			}
			if !ok {
				break // A malformed header leaves the group as it was.
			}
			group = name
			skip = s.locked[group]
			if skip && user {
				break
			}
			if groupImm {
				lockGroups = append(lockGroups, group)
			}
		default:
			if skip && user {
				break
			}
			errs += s.entry(line, group, groupImm)
		}
		if err == io.EOF {
			break
		}
	}
	for _, g := range lockGroups {
		s.locked[g] = true
	}
	return fileImm
}

// openRegular opens a file without blocking, as on a FIFO, and only if it
// is a regular file.
func openRegular(path string) (*os.File, bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, false
	}
	return f, true
}

// kconfigLine reads a line, or the first kconfigMaxLine bytes of a longer
// one, with its newline.
func kconfigLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for len(line) < kconfigMaxLine {
		c, err := r.ReadByte()
		if err != nil {
			return line, err
		}
		line = append(line, c)
		if c == '\n' {
			break
		}
	}
	return line, nil
}

func trimASCII(b []byte) []byte { return bytes.Trim(b, " \t\n\v\f\r") }

// kconfigHeader parses a group header, such as [Theme], [a][b] for a nested
// group or [Theme][$i]. A [$i] after a group's name locks the group, and a
// [$i] line alone locks the file. ok is false for a malformed header, which
// KConfig ignores, though any lock it parsed first still counts.
func kconfigHeader(line []byte) (name string, fileLock, groupLock, ok bool) {
	var buf []byte
	for start := 1; ; {
		end := start
		for end < len(line) && line[end] != ']' {
			end++
		}
		if end == len(line) {
			return "", fileLock, groupLock, false
		}
		if end+1 == len(line) && start+2 == end && line[start] == '$' && line[start+1] == 'i' {
			if len(buf) == 0 {
				fileLock = true
			} else {
				groupLock = true
			}
		} else {
			if len(buf) > 0 {
				buf = append(buf, 0x1d)
			}
			part, _ := kconfigUnescape(line[start:end])
			buf = append(buf, part...)
		}
		start = end + 2
		if start > len(line) || line[end+1] != '[' {
			break
		}
	}
	return string(buf), fileLock, groupLock, true
}

// entry parses an entry line in group and records it if it is the key
// sought. It returns how many errors KConfig would count for the line.
func (s *kconfigState) entry(line []byte, group string, groupImm bool) int {
	key, val := line, []byte(nil)
	eq := bytes.IndexByte(line, '=')
	if eq >= 0 {
		key, val = trimASCII(line[:eq]), trimASCII(line[eq+1:])
	}
	if len(key) == 0 {
		return 0
	}
	imm, expand, localized := groupImm, false, false
	for {
		open := bytes.LastIndexByte(key, '[')
		if open < 0 {
			break
		}
		end := bytes.IndexByte(key[open:], ']')
		if end < 0 {
			return 1
		}
		end += open
		if end > open+1 && key[open+1] == '$' {
			for _, c := range key[open+2 : end] {
				switch c {
				case 'i':
					imm = true
				case 'e':
					expand = true
				case 'd':
					name, _ := kconfigUnescape(key[:open])
					s.set(group, string(name), "", imm, false, true)
					return 0
				}
			}
		} else {
			if localized {
				return 1 // A second locale.
			}
			localized = true
		}
		key = key[:open]
	}
	if eq < 0 {
		return 1
	}
	name, _ := kconfigUnescape(key)
	if localized {
		return 0
	}
	value, ok := kconfigUnescape(val)
	s.set(group, string(name), string(value), imm, expand, false)
	if !ok {
		return 1
	}
	return 0
}

// set stores an entry as KEntryMap::setEntry would: an immutable entry
// cannot change, and a locked group takes no new keys.
func (s *kconfigState) set(group, key, value string, imm, expand, deleted bool) {
	if group != s.group || key != s.key {
		return
	}
	if s.immutable || !s.exists && s.locked[group] {
		return
	}
	s.exists, s.deleted, s.expand, s.value = true, deleted, expand, value
	s.immutable = s.immutable || imm
}

// kconfigUnescape undoes KConfig's escapes as printableToString does,
// quirks included: a value with a backslash is trimmed, \; and \, stay as
// they are, \x takes the next two characters even if they are not hex
// digits, a final lone backslash is dropped, and an unknown escape stops
// the work, leaving the text as far as it got and reporting false.
func kconfigUnescape(in []byte) ([]byte, bool) {
	if len(in) == 0 || bytes.IndexByte(in, '\\') < 0 {
		return in, true
	}
	str := append([]byte(nil), trimASCII(in)...)
	l, r := len(str), 0
	for i := 0; i < l; i, r = i+1, r+1 {
		if str[i] != '\\' {
			str[r] = str[i]
			continue
		}
		i++
		if i >= l {
			str[r] = '\\'
			break // r stays on the backslash, which is cut off.
		}
		switch str[i] {
		case 's':
			str[r] = ' '
		case 't':
			str[r] = '\t'
		case 'n':
			str[r] = '\n'
		case 'r':
			str[r] = '\r'
		case '\\':
			str[r] = '\\'
		case ';', ',':
			str[r] = '\\'
			r++
			str[r] = str[i]
		case 'x':
			if i+2 < l {
				str[r] = kconfigHex(str[i+1], str[i+2])
				i += 2
			} else {
				str[r] = 'x'
				i = l - 1
			}
		default:
			str[r] = '\\'
			return str, false
		}
	}
	return str[:r], true
}

// kconfigHex reads two hex digits, or gives 'x' if either is not one.
func kconfigHex(a, b byte) byte {
	n, err := strconv.ParseUint(string([]byte{a, b}), 16, 8)
	if err != nil {
		return 'x'
	}
	return byte(n)
}

// kconfigExpand expands $VAR and ${VAR}, with $$ for a literal $, as
// KConfig does. A name runs over letters, digits and _, in any script. A $
// that starts no name is dropped, as with $(command), and an unclosed ${
// takes the rest of the value as the name. A variable that is unset or
// empty expands to nothing, except QT_DATA_HOME, QT_CONFIG_HOME and
// QT_CACHE_HOME, which fall back to the XDG folders.
func kconfigExpand(v string) string {
	s := []rune(v)
	pos := runeIndex(s, '$', 0)
	for pos >= 0 && pos+1 < len(s) {
		if s[pos+1] == '$' {
			s = append(s[:pos], s[pos+1:]...)
			pos = runeIndex(s, '$', pos+1)
			continue
		}
		end := pos + 1
		var name []rune
		if s[end] == '{' {
			for end < len(s) && s[end] != '}' {
				end++
			}
			end++
			name = s[pos+2 : min(end-1, len(s))]
		} else {
			for end < len(s) && kconfigNameRune(s[end]) {
				end++
			}
			name = s[pos+1 : end]
		}
		var env []rune
		if len(name) > 0 {
			env = []rune(kconfigEnv(name))
		}
		rest := s[min(end, len(s)):]
		s = append(append(append([]rune(nil), s[:pos]...), env...), rest...)
		pos = runeIndex(s, '$', pos+len(env))
	}
	return string(s)
}

// kconfigNameRune reports whether r can be part of a $NAME. Qt tests UTF-16
// units, so a character outside the Basic Multilingual Plane ends a name.
func kconfigNameRune(r rune) bool {
	return r == '_' || r <= 0xffff && (unicode.IsLetter(r) || unicode.IsNumber(r))
}

// kconfigEnv looks a variable up as qgetenv(name.toLatin1()) does: a
// character outside Latin-1 becomes ?, one per UTF-16 unit.
func kconfigEnv(name []rune) string {
	b := make([]byte, 0, len(name))
	for _, r := range name {
		switch {
		case r > 0xffff:
			b = append(b, '?', '?')
		case r > 0xff:
			b = append(b, '?')
		default:
			b = append(b, byte(r))
		}
	}
	if v := os.Getenv(string(b)); v != "" {
		return v
	}
	switch string(name) {
	case "QT_DATA_HOME":
		return qtWritable("XDG_DATA_HOME", ".local/share")
	case "QT_CONFIG_HOME":
		return qtWritable("XDG_CONFIG_HOME", ".config")
	case "QT_CACHE_HOME":
		return qtWritable("XDG_CACHE_HOME", ".cache")
	}
	return ""
}

// qtWritable is QStandardPaths::writableLocation for an XDG folder: the
// variable if it holds an absolute path, else the folder under $HOME.
func qtWritable(envVar, rel string) string {
	if d := os.Getenv(envVar); strings.HasPrefix(d, "/") {
		return d
	}
	home := os.Getenv("HOME")
	if home == "" {
		home = "/"
	}
	return strings.TrimSuffix(home, "/") + "/" + rel
}

func runeIndex(s []rune, r rune, from int) int {
	for i := from; i < len(s); i++ {
		if s[i] == r {
			return i
		}
	}
	return -1
}

// parseKColor reads a color as KConfig writes it: "r,g,b" or "r,g,b,a", or
// "#rgb", "#rrggbb" or "#aarrggbb".
func parseKColor(v string) (r, g, b int, ok bool) {
	v = strings.TrimSpace(v)
	if hex, isHex := strings.CutPrefix(v, "#"); isHex {
		n, err := strconv.ParseUint(hex, 16, 32)
		if err != nil {
			return 0, 0, 0, false
		}
		switch len(hex) {
		case 3:
			r, g, b = int(n>>8&0xf)*17, int(n>>4&0xf)*17, int(n&0xf)*17
		case 6, 8: // #aarrggbb keeps the color in the low 24 bits
			r, g, b = int(n>>16&0xff), int(n>>8&0xff), int(n&0xff)
		default:
			return 0, 0, 0, false
		}
		return r, g, b, true
	}
	parts := strings.Split(v, ",")
	if len(parts) != 3 && len(parts) != 4 {
		return 0, 0, 0, false
	}
	var c [4]int
	for i, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || n < 0 || n > 255 {
			return 0, 0, 0, false
		}
		c[i] = n
	}
	return c[0], c[1], c[2], true
}
