package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
)

// rawRoot is the decode target for the schema-1 document. Scalars are pointers
// so an absent key keeps its compiled default while an explicit zero is still
// seen and range-checked: `connect_timeout_seconds = 0` must be rejected, not
// silently replaced by the default.
//
// [tools] and [project.requirements] decode into `any` because both accept a
// string shorthand and a table form. Their fields are therefore validated by
// hand below rather than by the decoder, including their unknown-key rejection.
type rawRoot struct {
	Schema *int `toml:"schema"`

	Remote *struct {
		Host *string `toml:"host"`
	} `toml:"remote"`

	SSH *struct {
		BatchMode                  *bool `toml:"batch_mode"`
		ConnectTimeoutSeconds      *int  `toml:"connect_timeout_seconds"`
		ServerAliveIntervalSeconds *int  `toml:"server_alive_interval_seconds"`
		ServerAliveCountMax        *int  `toml:"server_alive_count_max"`
	} `toml:"ssh"`

	Tools map[string]any `toml:"tools"`

	Provision *struct {
		Debian *struct {
			Packages           []string `toml:"packages"`
			AdditionalPackages []string `toml:"additional_packages"`
		} `toml:"debian"`
	} `toml:"provision"`

	// [project] carries both the requirements table and the executables list,
	// so only the `requirements` subtree is exempted from undecoded-key
	// rejection (see rejectUndecoded).
	Project *struct {
		Requirements map[string]any `toml:"requirements"`
		Executables  []string       `toml:"executables"`
	} `toml:"project"`

	// [[routing.remote]] and [[routing.local]] decode into typed rules on
	// purpose: an unknown field inside a rule is then reported by the decoder
	// and rejected by rejectUndecoded, so the routing table needs no
	// unknown-key handling of its own.
	Routing *struct {
		Remote []rawRoutingRule `toml:"remote"`
		Local  []rawRoutingRule `toml:"local"`
	} `toml:"routing"`

	Env map[string]string `toml:"env"`

	Sync *struct {
		Exclude    []string `toml:"exclude"`
		Preserve   []string `toml:"preserve"`
		MaxPasses  *int     `toml:"max_passes"`
		LockWait   *bool    `toml:"lock_wait"`
		GitContext *bool    `toml:"git_context"`
	} `toml:"sync"`

	Logging *struct {
		Enabled         *bool  `toml:"enabled"`
		HistoryMaxBytes *int64 `toml:"history_max_bytes"`
	} `toml:"logging"`

	Execution *struct {
		Jobs         *int  `toml:"jobs"`
		AutoParallel *bool `toml:"auto_parallel"`
	} `toml:"execution"`
}

// rawRoutingRule is one [[routing.remote]] or [[routing.local]] entry. Both
// fields stay pointers so "absent" and "declared empty" reach validation as
// distinct cases and each gets its own diagnostic.
type rawRoutingRule struct {
	Command *string `toml:"command"`
	Reason  *string `toml:"reason"`
}

// legacyKeys maps a v0.1 declaration to the guidance its rejection carries.
// Migration guidance is part of the contract, not a courtesy: a hard cut with
// silent rejections would leave an adopting repository guessing which of its
// values disappeared and whether the replacement changed behavior (FR-003).
var legacyKeys = map[string]string{ // #nosec G101 -- migration guidance text keyed by configuration key names; no credential material.
	"remote_state_root": "worker paths are reported by the worker in v0.2 and can no longer be chosen by a repository (SPEC-8T82 IR-004); remove the key",
	"remote_cache_root": "worker paths are reported by the worker in v0.2 and can no longer be chosen by a repository (SPEC-8T82 IR-004); remove the key",
	"fallback_to_local": "automatic local fallback is removed; every invocation is remote-only, so remove the key",
	"max_sync_passes":   "moved to [sync].max_passes",
	"lock_wait":         "moved to [sync].lock_wait",
	"default":           "the [default] table is removed; declare the SSH alias as [remote].host",
	"provision.fedora":  "only the Debian worker baseline is supported; declare packages in [provision.debian].packages",
	"provision.tools":   "probe-only tool requirements are removed; declare exact versions in [tools]",
	"provision.enabled": "setup mutation is explicit in v0.2; remove the key and run `rexec setup`",
}

// legacyLeafKeys are legacy names that may appear under any table (for example
// `[remote].remote_state_root`), so they are matched on the final segment.
var legacyLeafKeys = map[string]bool{
	"remote_state_root": true,
	"remote_cache_root": true,
	"fallback_to_local": true,
	"max_sync_passes":   true,
	"lock_wait":         true,
	"probe":             true,
}

// LoadRoot reads and fully validates the schema-1 root configuration at
// gitRoot.
//
// It is the only configuration authority in the target release: no user file,
// parent directory, environment override, or .rexecignore contributes a value,
// and every rejection happens here, before any SSH, rsync, setup, or command
// process exists (FR-002, FR-003, DR-001).
func LoadRoot(gitRoot string) (Root, error) {
	if strings.TrimSpace(gitRoot) == "" {
		return Root{}, errorf(ReasonNoWorktree, "", "no Git worktree was discovered, so there is no root configuration to load")
	}
	configPath := filepath.Join(gitRoot, RootFileName)

	// Lstat, never Stat: a symlink must be rejected as itself rather than
	// followed to bytes outside the repository under review (FR-002).
	info, err := os.Lstat(configPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return Root{}, errorf(ReasonMissing, RootFileName,
			"no %s at the Git root %s; every rexec invocation requires one (run `rexec config init`)", RootFileName, gitRoot)
	case err != nil:
		return Root{}, errorf(ReasonUnreadable, RootFileName, "%v", err)
	case !info.Mode().IsRegular():
		return Root{}, errorf(ReasonNotRegularFile, RootFileName,
			"%s must be a regular file at the Git root (found %s)", RootFileName, describeMode(info.Mode()))
	}

	if _, err := os.Lstat(filepath.Join(gitRoot, IgnoreFileName)); err == nil {
		return Root{}, errorf(ReasonIgnoreFilePresent, IgnoreFileName,
			"%s is not read in schema 1; move every pattern it contains into [sync].exclude in %s, in the same order, and delete the file",
			IgnoreFileName, RootFileName)
	}

	data, err := os.ReadFile(configPath) // #nosec G304 -- the path is the discovered Git root's own configuration file.
	if err != nil {
		return Root{}, errorf(ReasonUnreadable, RootFileName, "%v", err)
	}

	var raw rawRoot
	md, err := toml.Decode(string(data), &raw)
	if err != nil {
		return Root{}, errorf(ReasonParse, RootFileName, "%v", err)
	}
	if err := rejectUndecoded(md); err != nil {
		return Root{}, err
	}

	cfg := RootDefaults()
	cfg.setKeys = definedKeys(md)

	if err := applySchema(&cfg, raw); err != nil {
		return Root{}, err
	}
	if err := applyRemote(&cfg, raw); err != nil {
		return Root{}, err
	}
	if err := applySSH(&cfg, raw); err != nil {
		return Root{}, err
	}
	if err := applyOperational(&cfg, raw); err != nil {
		return Root{}, err
	}
	if err := applyRouting(&cfg, raw); err != nil {
		return Root{}, err
	}
	if err := applyProject(&cfg, raw); err != nil {
		return Root{}, err
	}
	if err := applyTools(&cfg, raw); err != nil {
		return Root{}, err
	}
	return cfg, nil
}

func describeMode(mode os.FileMode) string {
	switch {
	case mode&os.ModeSymlink != 0:
		return "a symbolic link"
	case mode.IsDir():
		return "a directory"
	default:
		return "an irregular file"
	}
}

// rejectUndecoded turns every key schema 1 does not define into a rejection,
// preferring the legacy classification so a v0.1 document is told how to
// migrate instead of being called misspelled.
func rejectUndecoded(md toml.MetaData) error {
	undecoded := md.Undecoded()
	if len(undecoded) == 0 {
		return nil
	}
	keys := make([]string, 0, len(undecoded))
	for _, k := range undecoded {
		// [tools] and [project.requirements] decode through `any`, so the
		// decoder reports their fields as undecoded even when they are valid.
		// Their unknown-field rejection lives in parseTool and
		// requirementRemedy, which know each form's legal fields.
		if len(k) > 0 && k[0] == "tools" {
			continue
		}
		if len(k) > 1 && k[0] == "project" && k[1] == "requirements" {
			continue
		}
		keys = append(keys, k.String())
	}
	if len(keys) == 0 {
		return nil
	}
	sort.Strings(keys)

	for _, key := range keys {
		if legacy, guidance := classifyLegacy(key); legacy != "" {
			return errorf(ReasonLegacyKey, key, "%q is a v0.1 declaration: %s", legacy, guidance)
		}
	}
	return errorf(ReasonUnknownKey, keys[0],
		"unknown schema-1 configuration key(s): %s", strings.Join(keys, ", "))
}

// classifyLegacy reports the legacy declaration a dotted key belongs to, if
// any, together with its migration guidance.
func classifyLegacy(key string) (string, string) {
	for candidate := key; candidate != ""; candidate = parentKey(candidate) {
		if guidance, ok := legacyKeys[candidate]; ok {
			return candidate, guidance
		}
	}
	leaf := key
	if _, after, ok := strings.CutLast(key, "."); ok {
		leaf = after
	}
	if legacyLeafKeys[leaf] {
		if guidance, ok := legacyKeys[leaf]; ok {
			return key, guidance
		}
		return key, "the declaration is not part of schema 1; see `rexec help config`"
	}
	return "", ""
}

func parentKey(key string) string {
	before, _, ok := strings.CutLast(key, ".")
	if !ok {
		return ""
	}
	return before
}

// definedKeys records which effective settings the document declared, so
// Effective can label the rest as compiled defaults.
func definedKeys(md toml.MetaData) map[string]bool {
	tracked := []string{
		"schema",
		"remote.host",
		"ssh.batch_mode",
		"ssh.connect_timeout_seconds",
		"ssh.server_alive_interval_seconds",
		"ssh.server_alive_count_max",
		"execution.jobs",
		"execution.auto_parallel",
		"sync.max_passes",
		"sync.lock_wait",
		"sync.exclude",
		"sync.preserve",
		"sync.git_context",
		"logging.enabled",
		"logging.history_max_bytes",
		"provision.debian.packages",
		"provision.debian.additional_packages",
		"routing.remote",
		"routing.local",
		"project.executables",
	}
	out := make(map[string]bool, len(tracked))
	for _, key := range tracked {
		if md.IsDefined(strings.Split(key, ".")...) {
			out[key] = true
		}
	}
	return out
}

func applySchema(cfg *Root, raw rawRoot) error {
	if raw.Schema == nil {
		return errorf(ReasonSchemaMissing, "schema",
			"schema is required; declare `schema = %d` as the first line", SchemaVersion)
	}
	if *raw.Schema != SchemaVersion {
		return errorf(ReasonSchemaUnsupported, "schema",
			"schema %d is not supported; this release accepts schema %d only", *raw.Schema, SchemaVersion)
	}
	cfg.Schema = *raw.Schema
	return nil
}

func applyRemote(cfg *Root, raw rawRoot) error {
	if raw.Remote == nil || raw.Remote.Host == nil {
		// Absent means the compiled default alias, already in cfg. An empty or
		// blank string below is a different case: it is a declaration the
		// author made and then failed to fill in, and defaulting it would send
		// the invocation to a worker the file never named.
		return nil
	}
	host := *raw.Remote.Host
	if strings.TrimSpace(host) == "" {
		return errorf(ReasonHostMissing, "remote.host",
			"remote.host is declared empty; name the OpenSSH alias of the worker or remove the key to use the compiled default %q", DefaultRemoteHost)
	}
	// An alias reaches ssh as one destination argv element. A leading "-" would
	// be read as an option (a "-oProxyCommand=..." alias is remote code
	// execution), and whitespace or control characters would split or corrupt
	// that element.
	if strings.HasPrefix(host, "-") {
		return errorf(ReasonHostUnsafe, "remote.host",
			"%q begins with '-' and OpenSSH would read it as an option, not a destination", host)
	}
	if strings.IndexFunc(host, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return errorf(ReasonHostUnsafe, "remote.host",
			"%q contains whitespace or control characters; an alias must be one argv element", host)
	}
	cfg.Remote.Host = host
	return nil
}

func applySSH(cfg *Root, raw rawRoot) error {
	if raw.SSH == nil {
		return nil
	}
	if raw.SSH.BatchMode != nil {
		if !*raw.SSH.BatchMode {
			return errorf(ReasonSSHBatchModeDisabled, "ssh.batch_mode",
				"batch_mode must be true: with interactive authentication enabled an unattended invocation blocks on a password prompt instead of failing")
		}
		cfg.SSH.BatchMode = true
	}
	bounded := []struct {
		key      string
		value    *int
		min, max int
		target   *int
	}{
		{"ssh.connect_timeout_seconds", raw.SSH.ConnectTimeoutSeconds, MinConnectTimeoutSeconds, MaxConnectTimeoutSeconds, &cfg.SSH.ConnectTimeoutSeconds},
		{"ssh.server_alive_interval_seconds", raw.SSH.ServerAliveIntervalSeconds, MinServerAliveIntervalSeconds, MaxServerAliveIntervalSeconds, &cfg.SSH.ServerAliveIntervalSeconds},
		{"ssh.server_alive_count_max", raw.SSH.ServerAliveCountMax, MinServerAliveCountMax, MaxServerAliveCountMax, &cfg.SSH.ServerAliveCountMax},
	}
	for _, b := range bounded {
		if b.value == nil {
			continue
		}
		if *b.value < b.min || *b.value > b.max {
			return errorf(ReasonSSHOutOfRange, b.key,
				"%d is outside the schema-1 range %d..%d; zero and negative values disable the control entirely", *b.value, b.min, b.max)
		}
		*b.target = *b.value
	}
	return nil
}

func applyOperational(cfg *Root, raw rawRoot) error {
	if raw.Execution != nil {
		if raw.Execution.AutoParallel != nil {
			cfg.Execution.AutoParallel = *raw.Execution.AutoParallel
		}
		if raw.Execution.Jobs != nil {
			if *raw.Execution.Jobs < 0 {
				return errorf(ReasonValueOutOfRange, "execution.jobs",
					"%d is negative; use 0 to detect the worker's logical CPUs", *raw.Execution.Jobs)
			}
			cfg.Execution.Jobs = *raw.Execution.Jobs
		}
	}

	if raw.Sync != nil {
		if raw.Sync.MaxPasses != nil {
			if *raw.Sync.MaxPasses < 1 {
				return errorf(ReasonValueOutOfRange, "sync.max_passes",
					"%d is not a usable pass count; at least one synchronization pass must run", *raw.Sync.MaxPasses)
			}
			cfg.Sync.MaxPasses = *raw.Sync.MaxPasses
		}
		if raw.Sync.LockWait != nil {
			cfg.Sync.LockWait = *raw.Sync.LockWait
		}
		if raw.Sync.GitContext != nil {
			cfg.Sync.GitContext = *raw.Sync.GitContext
		}
		for _, pattern := range raw.Sync.Exclude {
			if strings.TrimSpace(pattern) == "" {
				return errorf(ReasonSyncPathUnsafe, "sync.exclude",
					"an empty exclusion would match nothing and hide the intent of the entry")
			}
			if strings.ContainsAny(pattern, "\n\r\x00") {
				return errorf(ReasonSyncPathUnsafe, "sync.exclude",
					"%q contains a newline or NUL; an exclusion must survive as one rsync argument", pattern)
			}
		}
		cfg.Sync.Exclude = append([]string(nil), raw.Sync.Exclude...)
		seenPreserve := make(map[string]struct{}, len(raw.Sync.Preserve))
		for _, rel := range raw.Sync.Preserve {
			if err := validatePreservePath(rel); err != nil {
				return errorf(ReasonSyncPathUnsafe, "sync.preserve", "%q is not an exact repository-root-relative path: %v", rel, err)
			}
			if _, duplicate := seenPreserve[rel]; duplicate {
				return errorf(ReasonSyncPathUnsafe, "sync.preserve", "%q is declared more than once", rel)
			}
			seenPreserve[rel] = struct{}{}
		}
		for i, left := range raw.Sync.Preserve {
			for _, right := range raw.Sync.Preserve[i+1:] {
				if preserveAncestor(left, right) || preserveAncestor(right, left) {
					return errorf(ReasonSyncPathUnsafe, "sync.preserve", "%q and %q overlap; declare only the ancestor path", left, right)
				}
			}
		}
		cfg.Sync.Preserve = append([]string(nil), raw.Sync.Preserve...)
	}

	if raw.Logging != nil {
		if raw.Logging.Enabled != nil {
			cfg.Logging.Enabled = *raw.Logging.Enabled
		}
		if raw.Logging.HistoryMaxBytes != nil {
			if *raw.Logging.HistoryMaxBytes < 1 {
				return errorf(ReasonValueOutOfRange, "logging.history_max_bytes",
					"%d would rotate the history on every write; declare a positive byte bound", *raw.Logging.HistoryMaxBytes)
			}
			cfg.Logging.HistoryMaxBytes = *raw.Logging.HistoryMaxBytes
		}
	}

	// A nil base list leaves the compiled baseline in cfg. A declared list,
	// including an empty one, replaces it before additions are applied.
	if raw.Provision != nil && raw.Provision.Debian != nil {
		debian := raw.Provision.Debian
		if err := validatePackageList("provision.debian.packages", debian.Packages); err != nil {
			return err
		}
		if err := validatePackageList("provision.debian.additional_packages", debian.AdditionalPackages); err != nil {
			return err
		}
		if debian.Packages != nil {
			cfg.Debian.Packages = append([]string(nil), debian.Packages...)
		}
		// Explicit lists cannot repeat an entry across keys. Overlap with the
		// compiled baseline is harmless: its future growth must not invalidate
		// a repository that named a package before it entered the baseline.
		baseDeclared := make(map[string]bool, len(debian.Packages))
		for _, pkg := range debian.Packages {
			baseDeclared[pkg] = true
		}
		seen := make(map[string]bool, len(cfg.Debian.Packages))
		for _, pkg := range cfg.Debian.Packages {
			seen[pkg] = true
		}
		for _, pkg := range debian.AdditionalPackages {
			if baseDeclared[pkg] {
				return errorf(ReasonValueOutOfRange, "provision.debian.additional_packages", "%q is also declared in provision.debian.packages", pkg)
			}
			if !seen[pkg] {
				cfg.Debian.Packages = append(cfg.Debian.Packages, pkg)
				seen[pkg] = true
			}
		}
		cfg.Debian.AdditionalPackages = append([]string(nil), debian.AdditionalPackages...)
	}

	for name := range raw.Env {
		if !isShellVariableName(name) {
			return errorf(ReasonEnvNameInvalid, "env."+name,
				"%q is not a POSIX environment variable name", name)
		}
	}
	if len(raw.Env) > 0 {
		cfg.Env = make(map[string]string, len(raw.Env))
		maps.Copy(cfg.Env, raw.Env)
	}
	return nil
}

func validatePackageList(key string, packages []string) error {
	seen := make(map[string]bool, len(packages))
	for _, pkg := range packages {
		// Debian package names need two or more bytes, start with a lower-case
		// letter or digit, and use only lower-case letters, digits, '+', '.',
		// and '-' thereafter. Checking here keeps invalid names out of every
		// consumer of the effective list, including read-only reports.
		if len(pkg) < 2 || !isDebianPackageInitial(pkg[0]) {
			return errorf(ReasonValueOutOfRange, key, "%q is not a Debian package name: use at least two characters, starting with a lower-case letter or digit", pkg)
		}
		for i := 1; i < len(pkg); i++ {
			c := pkg[i]
			if !isDebianPackageInitial(c) && c != '.' && c != '+' && c != '-' {
				return errorf(ReasonValueOutOfRange, key, "%q is not a Debian package name: use only lower-case letters, digits, '+', '.', or '-'", pkg)
			}
		}
		if seen[pkg] {
			return errorf(ReasonValueOutOfRange, key, "%q is declared more than once", pkg)
		}
		seen[pkg] = true
	}
	return nil
}

func isDebianPackageInitial(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

func validatePreservePath(rel string) error {
	switch {
	case rel == "", strings.TrimSpace(rel) != rel:
		return errors.New("the path is empty or has leading or trailing whitespace")
	case strings.ContainsAny(rel, "\\\n\r\x00"):
		return errors.New("backslashes, newlines, and NUL bytes are not allowed")
	case path.IsAbs(rel), filepath.IsAbs(rel):
		return errors.New("absolute paths are not allowed")
	case path.Clean(rel) != rel, rel == ".":
		return errors.New("the path must already be canonical, without '.', '..', empty, or trailing-slash components")
	case strings.ContainsAny(rel, "*?["):
		return errors.New("rsync glob metacharacters are not allowed")
	}
	for part := range strings.SplitSeq(rel, "/") {
		if part == ".." {
			return errors.New("parent-directory components are not allowed")
		}
		if part == ".git" || part == ".rexec" {
			return errors.New("the path overlaps mandatory local-only metadata")
		}
	}
	return nil
}

func preserveAncestor(parent, child string) bool {
	return strings.HasPrefix(child, parent+"/")
}

func isShellVariableName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

// applyRouting validates the descriptive [routing] table.
//
// A bare `[routing]` with no arrays is accepted: an author who has declared the
// header but not yet the rules has said nothing wrong. Declaration order is
// preserved, because a routing table reads as a list a human wrote.
func applyRouting(cfg *Root, raw rawRoot) error {
	if raw.Routing == nil {
		return nil
	}
	remote, err := routingRules("routing.remote", raw.Routing.Remote)
	if err != nil {
		return err
	}
	local, err := routingRules("routing.local", raw.Routing.Local)
	if err != nil {
		return err
	}
	cfg.Routing = Routing{Remote: remote, Local: local}
	return nil
}

func routingRules(key string, raw []rawRoutingRule) ([]RoutingRule, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	rules := make([]RoutingRule, 0, len(raw))
	for i, entry := range raw {
		// The index is part of the diagnostic because routing rules have no
		// key of their own: without it, a file with a dozen rules gives the
		// author nothing to search for.
		at := fmt.Sprintf("%s[%d]", key, i)
		if entry.Command == nil || strings.TrimSpace(*entry.Command) == "" {
			return nil, errorf(ReasonRoutingIncomplete, at,
				"a routing rule must declare the command it describes, for example command = \"make go-check\"")
		}
		if entry.Reason == nil || strings.TrimSpace(*entry.Reason) == "" {
			return nil, errorf(ReasonRoutingIncomplete, at,
				"%q declares no reason; the justification is the whole point of recording the rule", *entry.Command)
		}
		rules = append(rules, RoutingRule{Command: *entry.Command, Reason: *entry.Reason})
	}
	return rules, nil
}

func applyProject(cfg *Root, raw rawRoot) error {
	if raw.Project == nil {
		return nil
	}
	if err := applyExecutables(cfg, raw.Project.Executables); err != nil {
		return err
	}
	if len(raw.Project.Requirements) == 0 {
		return nil
	}
	paths := make([]string, 0, len(raw.Project.Requirements))
	for p := range raw.Project.Requirements {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	for _, p := range paths {
		key := "project.requirements." + p
		root, rel, err := parseRequirementPath(key, p)
		if err != nil {
			return err
		}
		remedy, err := requirementRemedy(key, raw.Project.Requirements[p])
		if err != nil {
			return err
		}
		cfg.Project = append(cfg.Project, Requirement{Path: p, Remedy: remedy, Root: root, Rel: rel})
	}
	return nil
}

// applyExecutables validates [project].executables as bare command names.
//
// Each entry is a name looked up on the worker's PATH, so anything that could
// stop being one name is refused rather than normalized: a path separator would
// name a file instead of a PATH entry, a leading "-" would reach a probe as an
// option, and whitespace would split one entry into two. Duplicates are refused
// too, because a repeated name is a merge artifact and reporting the same
// missing executable twice reads as two distinct failures.
//
// Declaration order is preserved: readiness output follows the file, which is
// the order the author reasoned about.
func applyExecutables(cfg *Root, declared []string) error {
	if len(declared) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(declared))
	out := make([]string, 0, len(declared))
	for _, name := range declared {
		const key = "project.executables"
		switch {
		case strings.TrimSpace(name) == "":
			return errorf(ReasonProjectExecutableInvalid, key,
				"an entry is empty; declare the bare command name a readiness check should look for")
		case strings.ContainsAny(name, "/"):
			return errorf(ReasonProjectExecutableInvalid, key,
				"%q contains a path separator; declare the bare command name resolved on the worker's PATH, not a path to it", name)
		case strings.HasPrefix(name, "-"):
			return errorf(ReasonProjectExecutableInvalid, key,
				"%q begins with '-' and would reach a readiness probe as an option, not a command name", name)
		case strings.IndexFunc(name, unicode.IsSpace) >= 0:
			return errorf(ReasonProjectExecutableInvalid, key,
				"%q contains whitespace; each entry names exactly one executable", name)
		case seen[name]:
			return errorf(ReasonProjectExecutableInvalid, key,
				"%q is declared twice; a duplicate would be reported as two separate missing executables", name)
		}
		seen[name] = true
		out = append(out, name)
	}
	cfg.Executables = out
	return nil
}

// requirementRemedy accepts either a remedy string or a { remedy = "..." }
// table. The remedy is display text: it is never parsed, expanded, or executed,
// so no validation beyond "it is a string" applies (FR-014, NG-002).
func requirementRemedy(key string, value any) (string, error) {
	switch v := value.(type) {
	case string:
		return v, nil
	case map[string]any:
		remedy := ""
		for field, fieldValue := range v {
			if field != "remedy" {
				return "", errorf(ReasonUnknownKey, key, "unknown requirement field %q (expected: remedy)", field)
			}
			s, ok := fieldValue.(string)
			if !ok {
				return "", errorf(ReasonUnknownKey, key, "remedy must be display text")
			}
			remedy = s
		}
		return remedy, nil
	default:
		return "", errorf(ReasonUnknownKey, key, "a requirement is a remedy string or a { remedy = \"...\" } table")
	}
}

// requirementRoots maps the placeholder a requirement path may lead with onto
// the worker root it resolves against. It is keyed by the same constants [env]
// expansion uses, so a placeholder rexec accepts in one table can never be
// unknown in the other (issue #7).
var requirementRoots = map[string]RequirementRoot{
	PlaceholderRemoteState: RootRemoteState,
	PlaceholderRemoteCache: RootRemoteCache,
}

// parseRequirementPath splits a declared requirement path into the worker root
// it names and the relative path below that root.
//
// A leading "{remote_state}/" or "{remote_cache}/" declares a dependency root
// outside the mirror — the layout the starter config's own [env] example
// recommends. Everything else is a mirror-relative path and keeps exactly the
// meaning it had before. Placement is deliberately rigid: a placeholder
// anywhere but the leading component is rejected rather than left as literal
// braces, because a path that looks expanded but is not would be probed at a
// directory nobody meant and reported as permanently missing.
func parseRequirementPath(key, declared string) (RequirementRoot, string, error) {
	if strings.TrimSpace(declared) == "" {
		return "", "", errorf(ReasonProjectPathUnsafe, key, "a requirement path must not be empty")
	}
	if strings.ContainsAny(declared, "\n\r\x00") {
		return "", "", errorf(ReasonProjectPathUnsafe, key, "%q contains a newline or NUL", declared)
	}

	root := RootWorktree
	rel := declared
	if strings.HasPrefix(declared, "{") {
		name, rest, split := strings.Cut(declared, "/")
		known, ok := requirementRoots[name]
		if !ok {
			return "", "", errorf(ReasonProjectPathUnsafe, key,
				"%q begins with an unknown placeholder; a requirement path is relative to the mirror or begins with %s/ or %s/",
				declared, PlaceholderRemoteState, PlaceholderRemoteCache)
		}
		if !split {
			return "", "", errorf(ReasonProjectPathUnsafe, key,
				"%q names a worker root with no path below it; declare the dependency root itself, for example %q",
				declared, name+"/python-env")
		}
		root, rel = known, rest
	}
	if strings.ContainsAny(rel, "{}") {
		return "", "", errorf(ReasonProjectPathUnsafe, key,
			"%q carries a placeholder outside its leading path component; only a leading %s/ or %s/ is expanded",
			declared, PlaceholderRemoteState, PlaceholderRemoteCache)
	}
	if err := validateRelativePath(key, declared, rel); err != nil {
		return "", "", err
	}
	return root, rel, nil
}

// validateRelativePath refuses anything that would resolve outside the root the
// requirement named. It refuses by name rather than normalizing an escape away,
// so a configuration that meant to reach outside fails visibly. Diagnostics
// quote the declared path, not the remainder, so the rejection names bytes the
// author can find in the file.
func validateRelativePath(key, declared, rel string) error {
	switch {
	case strings.TrimSpace(rel) == "":
		return errorf(ReasonProjectPathUnsafe, key, "a requirement path must not be empty")
	case path.IsAbs(rel), filepath.IsAbs(rel):
		return errorf(ReasonProjectPathUnsafe, key, "%q is absolute; requirement paths are relative to the mirror or to a declared worker root", declared)
	}
	clean := path.Clean(strings.ReplaceAll(rel, `\`, "/"))
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return errorf(ReasonProjectPathUnsafe, key, "%q escapes the root it is relative to", declared)
	}
	return nil
}

func applyTools(cfg *Root, raw rawRoot) error {
	if len(raw.Tools) == 0 {
		return nil
	}
	keys := make([]string, 0, len(raw.Tools))
	for k := range raw.Tools {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	declaredCore := map[string]bool{}
	var uvRefs []string
	pythonRef := ""
	tools := make([]Tool, 0, len(keys))
	for _, key := range keys {
		tool, err := parseTool(key, raw.Tools[key])
		if err != nil {
			return err
		}
		if tool.Backend == BackendCore {
			declaredCore[tool.Name] = true
			if tool.Name == "python" {
				pythonRef = tool.Canonical()
			}
		}
		if (tool.Backend == BackendGitHub || tool.Backend == BackendAqua) && tool.Name == "astral-sh/uv" {
			uvRefs = append(uvRefs, tool.Canonical())
		}
		tools = append(tools, tool)
	}

	// The runtime check runs after the whole table is parsed: declaration order
	// in TOML is not significant, so `npm:typescript` before `node` is valid.
	for i := range tools {
		tool := &tools[i]
		runtime, needs := runtimeDependency[tool.Backend]
		if !needs || declaredCore[runtime] {
			continue
		}
		return errorf(ReasonToolRuntimeMissing, "tools."+tool.Key,
			"the %s backend runs under %s, which this configuration does not declare; add %s = \"<exact version>\" to [tools]",
			tool.Backend, runtime, runtime)
	}
	for i := range tools {
		if !tools[i].IsGitPipx() {
			continue
		}
		if pythonRef == "" || len(uvRefs) != 1 {
			return errorf(ReasonToolRuntimeMissing, "tools."+tools[i].Key,
				"pipx Git requires one exact python declaration and one exact aqua:astral-sh/uv or github:astral-sh/uv declaration")
		}
		tools[i].PythonRef = pythonRef
		tools[i].UVRef = uvRefs[0]
	}

	sort.Slice(tools, func(i, j int) bool { return tools[i].Canonical() < tools[j].Canonical() })
	cfg.Tools = tools
	return nil
}

// parseTool resolves one [tools] entry from its string or table form.
func parseTool(key string, value any) (Tool, error) {
	qualifiedKey := "tools." + key
	backend, name, err := splitToolKey(key)
	if err != nil {
		return Tool{}, requalify(err, qualifiedKey)
	}
	tool := Tool{Key: key, Backend: backend, Name: name}

	switch v := value.(type) {
	case string:
		tool.Version = v
	case map[string]any:
		for field, fieldValue := range v {
			s, ok := fieldValue.(string)
			if !ok {
				return Tool{}, errorf(ReasonUnknownKey, qualifiedKey, "field %q must be a string", field)
			}
			switch field {
			case "version":
				tool.Version = s
			case "url":
				tool.URL = s
			case "verify":
				tool.Verify = s
			case "checksum":
				tool.Checksum = s
			case "package":
				tool.Package = s
			case "package_version":
				tool.PackageVersion = s
			case "executable":
				tool.Executable = s
			default:
				return Tool{}, errorf(ReasonUnknownKey, qualifiedKey,
					"unknown declaration field %q (expected: version, url, verify, checksum, package, package_version, executable)", field)
			}
		}
	default:
		return Tool{}, errorf(ReasonToolIncomplete, qualifiedKey,
			"a declaration is an exact version string or a table declaring one")
	}

	if !tool.IsGitPipx() {
		if err := validateVersion(qualifiedKey, tool.Version); err != nil {
			return Tool{}, err
		}
	}
	if tool.Backend == BackendHTTP && strings.TrimSpace(tool.URL) == "" {
		return Tool{}, errorf(ReasonToolIncomplete, qualifiedKey, "the http backend requires an artifact url")
	}
	if tool.Backend != BackendHTTP && tool.URL != "" {
		return Tool{}, errorf(ReasonUnknownKey, qualifiedKey, "url is only valid for the http backend")
	}
	if tool.IsGitPipx() {
		if err := ValidateGitPipx(tool); err != nil {
			return Tool{}, requalify(err, qualifiedKey)
		}
	} else if tool.Package != "" || tool.PackageVersion != "" || tool.Executable != "" {
		return Tool{}, errorf(ReasonUnknownKey, qualifiedKey, "package, package_version, and executable are only valid for pipx Git sources")
	}
	tool.Key = key
	if err := resolveVerification(&tool); err != nil {
		return Tool{}, requalify(err, qualifiedKey)
	}
	return tool, nil
}

// requalify rewrites a tool error's Key to its dotted configuration path, so
// every rejection points at the same coordinate space regardless of which
// helper produced it.
func requalify(err error, key string) error {
	if ce, ok := errors.AsType[*Error](err); ok {
		return &Error{Reason: ce.Reason, Key: key, Message: ce.Message}
	}
	return fmt.Errorf("%s: %w", key, err)
}
