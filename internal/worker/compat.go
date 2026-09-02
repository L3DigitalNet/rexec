package worker

import (
	"sort"
	"strconv"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/config"
)

// Compatibility is the machine-readable worker record required before any
// mutation or command start (SPEC-8T82 IR-002, FR-002).
//
// The wire form is a line-oriented "key=value" record, not JSON. That is a
// deliberate consequence of the no-helper rule: the record is produced by a
// fixed client-owned shell probe, and asking a POSIX shell to emit JSON would
// mean interpolating values into a JSON document — exactly the construction
// IR-003 forbids. A flat record with no quoting rules cannot be malformed by a
// value, and this client owns the only parser.
type Compatibility struct {
	Record         string
	BaselineSchema string
	ProtocolSchema string
	StoreSchema    string
	ReceiptSchema  string
	LayoutSchema   string
	MiseVersion    string
	Platform       string

	// Backends are the acquisition backends the worker reports as usable. A
	// declaration needing anything outside this set fails before mutation.
	Backends []string

	Layout Layout

	// CPUOnline, CPUAffinity and CPUQuota are the three effective-concurrency
	// inputs (NFR-005). This package reports them; the lifecycle owner decides
	// policy. A zero means "not constrained by this source".
	CPUOnline   int
	CPUAffinity int
	CPUQuota    int

	// FreeBytes is free space on the store volume at probe time, used for the
	// pre-mutation capacity precondition (FR-013).
	FreeBytes int64
}

// compatibilityFields maps every accepted record key to its setter. The map is
// closed in both directions: a missing key and an unknown key are equally
// fatal, because a baseline that reports a field this client does not know is
// not the baseline this client was released with (ERR-001).
func compatibilityFields(c *Compatibility) map[string]func(string) error {
	str := func(dst *string) func(string) error {
		return func(v string) error { *dst = v; return nil }
	}
	num := func(dst *int) func(string) error {
		return func(v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return failf(ReasonCompatibilityMalformed, "compatibility", "", "value is not a non-negative integer")
			}
			*dst = n
			return nil
		}
	}
	return map[string]func(string) error{
		"record":          str(&c.Record),
		"baseline_schema": str(&c.BaselineSchema),
		"protocol_schema": str(&c.ProtocolSchema),
		"store_schema":    str(&c.StoreSchema),
		"receipt_schema":  str(&c.ReceiptSchema),
		"layout_schema":   str(&c.LayoutSchema),
		"mise_version":    str(&c.MiseVersion),
		"platform":        str(&c.Platform),
		"backends": func(v string) error {
			c.Backends = splitList(v)
			return nil
		},
		"root_workspaces": str(&c.Layout.Workspaces),
		"root_scratch":    str(&c.Layout.Scratch),
		"root_tools":      str(&c.Layout.Tools),
		"root_receipts":   str(&c.Layout.Receipts),
		"root_cache":      str(&c.Layout.Cache),
		"root_temp":       str(&c.Layout.Temp),
		"lock_path":       str(&c.Layout.LockPath),
		"cpu_online":      num(&c.CPUOnline),
		"cpu_affinity":    num(&c.CPUAffinity),
		"cpu_quota":       num(&c.CPUQuota),
		"free_bytes": func(v string) error {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 {
				return failf(ReasonCompatibilityMalformed, "compatibility", "", "free_bytes is not a non-negative integer")
			}
			c.FreeBytes = n
			return nil
		},
	}
}

func splitList(v string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// ParseCompatibility decodes the record emitted by the compatibility probe.
//
// Parsing is strict on purpose. This record is the gate in front of every
// mutation, so anything it cannot account for — a duplicate key, an unknown
// key, a missing key, a control character — is a failure rather than a value to
// interpret optimistically.
func ParseCompatibility(out []byte) (Compatibility, error) {
	var c Compatibility
	setters := compatibilityFields(&c)
	seen := make(map[string]bool, len(setters))

	for raw := range strings.SplitSeq(string(out), "\n") {
		line := strings.TrimRight(raw, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return c, failf(ReasonCompatibilityMalformed, "compatibility", "", "record line is not key=value")
		}
		set, known := setters[key]
		if !known {
			return c, failf(ReasonCompatibilityMalformed, "compatibility", "", "unknown record key %q", key)
		}
		if seen[key] {
			return c, failf(ReasonCompatibilityMalformed, "compatibility", "", "duplicate record key %q", key)
		}
		if hasControlBytes(value) {
			return c, failf(ReasonCompatibilityMalformed, "compatibility", "", "value of %q contains a control character", key)
		}
		if err := set(value); err != nil {
			return c, failf(ReasonCompatibilityMalformed, "compatibility", "", "invalid value for %q", key)
		}
		seen[key] = true
	}

	missing := make([]string, 0)
	for key := range setters {
		if !seen[key] {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return c, failf(ReasonCompatibilityMalformed, "compatibility", "",
			"record is missing required key(s): %s", strings.Join(missing, ", "))
	}
	return c, nil
}

// exactExpectations pairs each exactly compared field with the value this
// binary was built against. Equality here is the whole compatibility contract:
// there is no compatibility window and no "newer is fine" rule, because a hard
// cut makes any difference a coupled-release defect (FR-002, D-005).
func (c Compatibility) exactExpectations() []struct{ field, want, got string } {
	return []struct{ field, want, got string }{
		{"record", CompatibilityRecord, c.Record},
		{"baseline_schema", BaselineSchema, c.BaselineSchema},
		{"protocol_schema", ProtocolSchema, c.ProtocolSchema},
		{"store_schema", StoreSchema, c.StoreSchema},
		{"receipt_schema", ReceiptSchema, c.ReceiptSchema},
		{"layout_schema", LayoutSchema, c.LayoutSchema},
		{"mise_version", config.MiseVersion, c.MiseVersion},
	}
}

// Validate rejects any worker this client is not released against, and any
// worker that cannot serve the requested backends.
//
// Order matters: exact schema equality is checked before the layout, because a
// layout from a foreign schema generation should be reported as the schema
// mismatch it is rather than as a path defect.
func (c Compatibility) Validate(backends []string) error {
	for _, e := range c.exactExpectations() {
		if e.got != e.want {
			return failf(ReasonCompatibilityMismatch, "compatibility", "",
				"%s mismatch: expected %q, worker reported %q", e.field, e.want, e.got)
		}
	}
	if !SupportedPlatforms[c.Platform] {
		return failf(ReasonCompatibilityMismatch, "compatibility", "",
			"unsupported worker platform %q", c.Platform)
	}
	if err := c.Layout.Validate(); err != nil {
		return err
	}
	supported := make(map[string]bool, len(c.Backends))
	for _, b := range c.Backends {
		supported[b] = true
	}
	for _, want := range backends {
		if !supported[want] {
			return failf(ReasonBackendUnsupported, "compatibility", "",
				"the worker does not report backend %q (reported: %s)", want, strings.Join(c.Backends, ", "))
		}
	}
	return nil
}

// RequiredBackends returns the distinct backends a tool set needs, in sorted
// order, for the capability check in [Compatibility.Validate].
func RequiredBackends(tools []config.Tool) []string {
	seen := make(map[string]bool, len(tools))
	out := make([]string, 0, len(tools))
	for _, t := range tools {
		if !seen[t.Backend] {
			seen[t.Backend] = true
			out = append(out, t.Backend)
		}
	}
	sort.Strings(out)
	return out
}
