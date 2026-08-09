package shell

import (
	"os/exec"
	"strings"
	"testing"
)

func TestQuote(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		arg  string
		want string
	}{
		{name: "empty", arg: "", want: "''"},
		{name: "plain word", arg: "pytest", want: "pytest"},
		{name: "reserved if", arg: "if", want: "'if'"},
		{name: "reserved then", arg: "then", want: "'then'"},
		{name: "reserved while", arg: "while", want: "'while'"},
		{name: "safe punctuation", arg: "a-b_c.d/e:f,g", want: "a-b_c.d/e:f,g"},
		{name: "absolute path", arg: "/srv/rexec/state", want: "/srv/rexec/state"},
		{name: "dot relative path", arg: "./build", want: "./build"},
		{name: "leading dash", arg: "-rf", want: `'-rf'`},
		{name: "long flag", arg: "--jobs=4", want: `'--jobs=4'`},
		{name: "leading tilde", arg: "~/secrets", want: `'~/secrets'`},
		{name: "leading equals", arg: "=cmd", want: `'=cmd'`},
		{name: "space", arg: "a b", want: `'a b'`},
		{name: "tab", arg: "a\tb", want: "'a\tb'"},
		{name: "newline", arg: "a\nb", want: "'a\nb'"},
		{name: "carriage return", arg: "a\rb", want: "'a\rb'"},
		{name: "only whitespace", arg: "   ", want: `'   '`},
		{name: "single quote", arg: "it's", want: `'it'\''s'`},
		{name: "only single quote", arg: "'", want: `''\'''`},
		{name: "repeated single quotes", arg: "''", want: `''\'''\'''`},
		{name: "quoted injection attempt", arg: "'; rm -rf /; '", want: `''\''; rm -rf /; '\'''`},
		{name: "double quote", arg: `say "hi"`, want: `'say "hi"'`},
		{name: "backslash", arg: `a\b`, want: `'a\b'`},
		{name: "dollar variable", arg: "$HOME", want: `'$HOME'`},
		{name: "dollar brace", arg: "${HOME}", want: `'${HOME}'`},
		{name: "command substitution dollar", arg: "$(id)", want: `'$(id)'`},
		{name: "command substitution backtick", arg: "`id`", want: "'`id`'"},
		{name: "semicolon", arg: "a;b", want: `'a;b'`},
		{name: "pipe", arg: "a|b", want: `'a|b'`},
		{name: "ampersand", arg: "a&b", want: `'a&b'`},
		{name: "redirects", arg: "a<b>c", want: `'a<b>c'`},
		{name: "glob star", arg: "*.py", want: `'*.py'`},
		{name: "glob question", arg: "a?b", want: `'a?b'`},
		{name: "bracket glob", arg: "[abc]", want: `'[abc]'`},
		{name: "brace expansion", arg: "{a,b}", want: `'{a,b}'`},
		{name: "comment hash", arg: "#comment", want: `'#comment'`},
		{name: "history bang", arg: "!!", want: `'!!'`},
		{name: "parentheses", arg: "(a)", want: `'(a)'`},
		{name: "percent", arg: "100%", want: `'100%'`},
		{name: "at sign", arg: "user@host", want: `'user@host'`},
		{name: "plus", arg: "a+b", want: `'a+b'`},
		{name: "utf8", arg: "café-日本語", want: `'café-日本語'`},
		{name: "utf8 with quote", arg: "naïve's", want: `'naïve'\''s'`},
		{name: "combined metacharacters", arg: "$(`x`) ;|&<>*?~#()!{}[]'", want: "'$(`x`) ;|&<>*?~#()!{}[]'\\'''"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := Quote(tc.arg); got != tc.want {
				t.Errorf("Quote(%q) = %q, want %q", tc.arg, got, tc.want)
			}
		})
	}
}

func TestQuoteCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		argv []string
		want string
	}{
		{name: "nil argv", argv: nil, want: ""},
		{name: "empty argv", argv: []string{}, want: ""},
		{name: "single word", argv: []string{"ls"}, want: "ls"},
		{name: "empty element preserved", argv: []string{"echo", "", "x"}, want: "echo '' x"},
		{name: "flags quoted", argv: []string{"rm", "-rf", "build"}, want: `rm '-rf' build`},
		{
			name: "injection attempt",
			argv: []string{"echo", "hi; rm -rf /"},
			want: `echo 'hi; rm -rf /'`,
		},
		{
			name: "nested quotes",
			argv: []string{"python", "-c", "print('hi')"},
			want: `python '-c' 'print('\''hi'\'')'`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := QuoteCommand(tc.argv); got != tc.want {
				t.Errorf("QuoteCommand(%q) = %q, want %q", tc.argv, got, tc.want)
			}
		})
	}
}

// TestQuoteRoundTripThroughShell is the behavioral check that matters: a real
// POSIX shell must recover the original argv byte-for-byte from the encoded
// command string.
func TestQuoteRoundTripThroughShell(t *testing.T) {
	t.Parallel()

	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell available")
	}

	argvs := [][]string{
		{""},
		{"plain"},
		{"if", "then", "while", "pytest"},
		{"-rf", "--jobs=4"},
		{"a b", "a\tb", "a\nb"},
		{"it's", "'", "''", `'; rm -rf /; '`},
		{"$HOME", "${X}", "$(id)", "`id`"},
		{"*.py", "a?b", "[abc]", "{a,b}", "~/x", "#c", "!!", "(a)"},
		{`say "hi"`, `a\b`, "a;b", "a|b", "a&b", "a<b>c"},
		{"café-日本語", "naïve's"},
		{"", "", "x", ""},
	}

	for _, argv := range argvs {
		// A NUL-free separator that cannot appear in a shell word boundary
		// mix-up: printf with %s\0 would be cleaner, but sh's printf is not
		// guaranteed to emit NUL, so compare a length-prefixed rendering.
		script := "for a in " + QuoteCommand(argv) + `; do printf '%s|' "${#a}"; printf '%s' "$a"; printf '\n<END>\n'; done`
		out, err := exec.Command(sh, "-c", script).Output() // #nosec G204 -- round-trip test executes the quoted output through sh by design.
		if err != nil {
			t.Fatalf("shell failed for %q: %v", argv, err)
		}

		records := strings.Split(string(out), "\n<END>\n")
		records = records[:len(records)-1] // trailing empty element after final separator
		if len(records) != len(argv) {
			t.Fatalf("argv %q: shell produced %d words, want %d (raw %q)", argv, len(records), len(argv), out)
		}
		for i, record := range records {
			_, value, ok := strings.Cut(record, "|")
			if !ok {
				t.Fatalf("argv %q: malformed record %q", argv, record)
			}
			if value != argv[i] {
				t.Errorf("argv %q element %d: shell saw %q, want %q", argv, i, value, argv[i])
			}
		}
	}
}
