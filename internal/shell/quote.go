// Package shell encodes argument values for safe inclusion in a remote POSIX
// shell command string.
//
// Every argv element that reaches an SSH command line must pass through this
// package: the remote side is a shell, so any unquoted byte is a potential
// command injection. The encoding targets POSIX sh (spec §11.4, §24) and is
// deliberately conservative — anything not provably inert is single-quoted.
package shell

import "strings"

// Quote returns arg encoded so that a POSIX shell parses it back as exactly one
// word with the original byte sequence.
//
// The empty string encodes to a pair of single quotes rather than to nothing,
// which would otherwise silently drop an argument and shift the remaining ones.
func Quote(arg string) string {
	if isShellSafe(arg) {
		return arg
	}

	// Single quotes suppress every shell expansion, so the only byte needing
	// treatment is the single quote itself: close the literal, emit an escaped
	// quote, reopen. Backslash escapes do not work inside single quotes.
	var b strings.Builder
	b.Grow(len(arg) + 2)
	b.WriteByte('\'')
	for i := range len(arg) {
		if arg[i] == '\'' {
			b.WriteString(`'\''`)
			continue
		}
		b.WriteByte(arg[i])
	}
	b.WriteByte('\'')
	return b.String()
}

// QuoteCommand returns argv encoded as a single space-separated POSIX shell
// command string, with every element quoted by [Quote].
//
// A nil or empty argv yields the empty string; callers must treat that as a
// programming error rather than executing it.
func QuoteCommand(argv []string) string {
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = Quote(arg)
	}
	return strings.Join(quoted, " ")
}

// isShellSafe reports whether s can be emitted verbatim.
//
// The allow-list is intentionally narrower than the set of bytes that happen to
// be inert in POSIX sh: it excludes '~', '=', '+', '%', '@' and '-' in leading
// position, because those carry meaning to some shells (tilde expansion, zsh
// equals expansion) or to the invoked program's own flag parsing. Any byte
// outside ASCII (including all multi-byte UTF-8) falls through to quoting.
func isShellSafe(s string) bool {
	if s == "" {
		return false
	}
	// Reserved words are recognized by position, not by their bytes. Emitting
	// one verbatim can therefore turn an intended executable or argument into
	// shell grammar even though every character is otherwise inert.
	if isReservedWord(s) {
		return false
	}
	if !isSafeLeadingByte(s[0]) {
		return false
	}
	for i := range len(s) {
		if !isSafeByte(s[i]) {
			return false
		}
	}
	return true
}

func isReservedWord(s string) bool {
	switch s {
	case "case", "do", "done", "elif", "else", "esac", "fi", "for", "if", "in", "then", "until", "while":
		return true
	default:
		return false
	}
}

func isSafeByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("_-./:,", c) >= 0
}

func isSafeLeadingByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return c == '_' || c == '.' || c == '/'
}
