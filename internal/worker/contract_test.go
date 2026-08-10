package worker

import (
	"path"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/config"
)

func validLayout() Layout {
	return Layout{
		Workspaces: "/srv/rexec/workspaces",
		Tools:      "/srv/rexec/" + StoreSchema + "/tools",
		Receipts:   "/srv/rexec/" + StoreSchema + "/receipts",
		Cache:      "/srv/rexec/cache",
		Temp:       "/srv/rexec/" + StoreSchema + "/tmp",
		LockPath:   "/srv/rexec/locks/cold-install.lock",
	}
}

func validRecord() map[string]string {
	l := validLayout()
	return map[string]string{
		"record":          CompatibilityRecord,
		"baseline_schema": BaselineSchema,
		"protocol_schema": ProtocolSchema,
		"store_schema":    StoreSchema,
		"receipt_schema":  ReceiptSchema,
		"layout_schema":   LayoutSchema,
		"mise_version":    config.MiseVersion,
		"platform":        "linux-x86_64",
		"backends":        "aqua,cargo,core,gem,github,go,http,npm,pipx",
		"root_workspaces": l.Workspaces,
		"root_tools":      l.Tools,
		"root_receipts":   l.Receipts,
		"root_cache":      l.Cache,
		"root_temp":       l.Temp,
		"lock_path":       l.LockPath,
		"cpu_online":      "40",
		"cpu_affinity":    "40",
		"cpu_quota":       "0",
		"free_bytes":      "107374182400",
	}
}

func renderRecord(fields map[string]string) []byte {
	var b strings.Builder
	for key, value := range fields {
		b.WriteString(key)
		b.WriteString("=")
		b.WriteString(value)
		b.WriteString("\n")
	}
	return []byte(b.String())
}

func TestParseCompatibilityAcceptsCompleteRecord(t *testing.T) {
	c, err := ParseCompatibility(renderRecord(validRecord()))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := c.Validate([]string{"core", "aqua"}); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if c.CPUOnline != 40 || c.FreeBytes != 107374182400 {
		t.Fatalf("live facts lost: %+v", c)
	}
	if c.Layout != validLayout() {
		t.Fatalf("layout mismatch: %+v", c.Layout)
	}
}

func TestParseCompatibilityRejectsMalformedRecords(t *testing.T) {
	cases := map[string]func(map[string]string) []byte{
		"missing key": func(f map[string]string) []byte {
			delete(f, "store_schema")
			return renderRecord(f)
		},
		"unknown key": func(f map[string]string) []byte {
			f["unexpected_field"] = "1"
			return renderRecord(f)
		},
		"duplicate key": func(f map[string]string) []byte {
			return append(renderRecord(f), []byte("store_schema=store-v2\n")...)
		},
		"not key=value": func(f map[string]string) []byte {
			return append(renderRecord(f), []byte("garbage line\n")...)
		},
		"non-numeric cpu": func(f map[string]string) []byte {
			f["cpu_online"] = "many"
			return renderRecord(f)
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseCompatibility(mutate(validRecord()))
			if got := ReasonOf(err); got != ReasonCompatibilityMalformed {
				t.Fatalf("reason = %q, want %q (err=%v)", got, ReasonCompatibilityMalformed, err)
			}
		})
	}
}

// Exact equality is the compatibility contract: this table asserts that a
// single differing character in any compared field blocks mutation, including
// the case where the worker is *newer* than the client.
func TestCompatibilityRequiresExactEquality(t *testing.T) {
	cases := map[string]string{
		"record":          "worker-compatibility-v2",
		"baseline_schema": BaselineSchema + "x",
		"protocol_schema": "client-protocol-v2",
		"store_schema":    "store-v2",
		"receipt_schema":  "receipt-v2",
		"layout_schema":   "worker-layout-v0",
		"mise_version":    "2026.8.4",
	}
	for field, value := range cases {
		t.Run(field, func(t *testing.T) {
			fields := validRecord()
			fields[field] = value
			c, err := ParseCompatibility(renderRecord(fields))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			err = c.Validate(nil)
			if got := ReasonOf(err); got != ReasonCompatibilityMismatch {
				t.Fatalf("reason = %q, want %q (err=%v)", got, ReasonCompatibilityMismatch, err)
			}
			if !strings.Contains(err.Error(), field) {
				t.Fatalf("diagnostic does not name the field: %v", err)
			}
		})
	}
}

func TestCompatibilityRejectsUnsupportedPlatformAndBackend(t *testing.T) {
	fields := validRecord()
	fields["platform"] = "plan9-386"
	c, _ := ParseCompatibility(renderRecord(fields))
	if got := ReasonOf(c.Validate(nil)); got != ReasonCompatibilityMismatch {
		t.Fatalf("platform reason = %q", got)
	}

	fields = validRecord()
	fields["backends"] = "core,npm"
	c, _ = ParseCompatibility(renderRecord(fields))
	err := c.Validate([]string{"core", "http"})
	if got := ReasonOf(err); got != ReasonBackendUnsupported {
		t.Fatalf("backend reason = %q (err=%v)", got, err)
	}
}

// A worker whose store roots belong to another schema generation must be
// refused outright: reinterpreting those bytes is what FR-016 forbids, and it
// is also how a rollback would be corrupted.
func TestLayoutRejectsForeignStoreSchemaRoots(t *testing.T) {
	l := validLayout()
	l.Receipts = "/srv/rexec/store-v0/receipts"
	if got := ReasonOf(l.Validate()); got != ReasonStoreSchemaMismatch {
		t.Fatalf("reason = %q", got)
	}
}

func TestLayoutRejectsUnsafeRoots(t *testing.T) {
	cases := map[string]func(*Layout){
		"relative":  func(l *Layout) { l.Tools = "relative/" + StoreSchema + "/tools" },
		"unclean":   func(l *Layout) { l.Cache = "/srv/rexec/../rexec/cache" },
		"newline":   func(l *Layout) { l.Workspaces = "/srv/rexec/work\nspaces" },
		"empty":     func(l *Layout) { l.LockPath = "" },
		"root only": func(l *Layout) { l.Cache = "/" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			l := validLayout()
			mutate(&l)
			err := l.Validate()
			if r := ReasonOf(err); r != ReasonLayoutInvalid && r != ReasonStoreSchemaMismatch {
				t.Fatalf("reason = %q (err=%v)", r, err)
			}
		})
	}
}

// The workspace identity is the only path component a client contributes, so
// every escape shape must fail before it can be joined onto a worker root.
func TestWorkspacePathContainment(t *testing.T) {
	l := validLayout()
	good, err := l.WorkspacePath("repo-a1b2c3.host")
	if err != nil {
		t.Fatalf("valid identity rejected: %v", err)
	}
	if want := path.Join(l.Workspaces, "repo-a1b2c3.host"); good != want {
		t.Fatalf("path = %q, want %q", good, want)
	}
	for _, bad := range []string{"", "..", ".", "../escape", "a/b", "/abs", "with space", "nul\x00", "new\nline", strings.Repeat("x", 200)} {
		if _, err := l.WorkspacePath(bad); ReasonOf(err) != ReasonWorkspaceUnsafe {
			t.Fatalf("identity %q was accepted or misclassified: %v", bad, err)
		}
	}
}

func TestToolAndReceiptPathsRejectMalformedDigest(t *testing.T) {
	l := validLayout()
	for _, bad := range []string{"", "../etc", strings.Repeat("g", 64), strings.Repeat("a", 63)} {
		if _, err := l.ToolPath(bad); ReasonOf(err) != ReasonProtocolMalformed {
			t.Fatalf("tool digest %q accepted", bad)
		}
		if _, err := l.ReceiptPath(bad); ReasonOf(err) != ReasonProtocolMalformed {
			t.Fatalf("receipt digest %q accepted", bad)
		}
	}
}
