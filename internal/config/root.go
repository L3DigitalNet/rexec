package config

import (
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
)

// Schema-1 root configuration (SPEC-IUFN IR-002, DR-001).
//
// This file, rootload.go, tools.go and errors.go are the v0.2 target authority
// that replaces the layered Config/Load surface in config.go and load.go. Both
// surfaces exist at once only until the lifecycle and management cutover
// consumes Root; the legacy layered surface has no target consumer and carries
// no authority. Nothing here reads a user-level file, a parent directory, an
// environment override or `.rexecignore`: DR-001 makes the single regular root
// file plus these compiled defaults the whole of effective configuration.

// SchemaVersion is the only root-configuration schema this release accepts.
// It is compared for exact equality: a hard cut has no compatibility window,
// so an older or newer document must fail rather than be interpreted
// optimistically (SPEC-IUFN D-006).
const SchemaVersion = 1

// RootFileName and IgnoreFileName are the two paths root discovery inspects at
// the Git root. The ignore file is named here because its *presence* is a
// migration failure under FR-003, not because rexec ever reads its contents.
const (
	RootFileName   = ".rexec.toml"
	IgnoreFileName = ".rexecignore"
)

// Root is the effective schema-1 configuration: the parsed root file overlaid
// on RootDefaults. Every field is concrete, so consumers never distinguish
// "absent" from "zero" after LoadRoot returns.
type Root struct {
	Schema    int
	Remote    RemoteSection
	SSH       SSHPolicy
	Execution ExecutionPolicy
	Sync      SyncPolicy
	Logging   LoggingPolicy
	Debian    DebianPackages

	// Tools is the complete exact environment every invocation converges,
	// normalized and sorted by canonical identity so that request building and
	// golden fixtures are order-independent.
	Tools []Tool

	// Project lists readiness paths sorted by path. Remedies are display text
	// and are never parsed or executed (FR-014, NG-002).
	Project []Requirement

	// Executables lists [project].executables in declared order: the bare
	// command names this repository expects to find on the worker's PATH, so
	// readiness checks can report a missing one before a command fails with an
	// opaque "not found". Entries are validated as bare names — no path
	// separator, no leading "-", no whitespace — because a readiness probe
	// names one command and must never be able to carry an option or a path of
	// its own. Nothing here is executed at load time.
	Executables []string

	// Routing is the repository's declared division of labour between worker
	// and workstation. It is descriptive only (see the Routing type).
	Routing Routing

	// Env holds [env] entries with "{remote_cache}"/"{remote_state}"
	// placeholders left intact; expansion needs the worker-reported roots and
	// therefore happens at activation time, not here.
	Env map[string]string

	// setKeys records the dotted keys the root file defined, so Effective can
	// report whether a value came from the file or from a compiled default
	// without re-reading the document.
	setKeys map[string]bool
}

// DefaultRemoteHost is the compiled default OpenSSH alias. Every adopting
// repository so far declares this exact alias, so requiring it bought no safety
// and cost every new repository a mandatory line; an alias that differs is
// still declared explicitly and validated identically.
const DefaultRemoteHost = "rexec"

// DefaultDebianPackages is the worker baseline: the packages `rexec setup`
// converges when a repository declares no list of its own, in this order.
//
// A declared [provision.debian].packages list replaces this default outright,
// including when empty. additional_packages extends whichever base applies.
var DefaultDebianPackages = []string{
	"rsync",
	"git",
	"git-lfs",
	"make",
	"build-essential",
	"pkg-config",
	"cmake",
	"ninja-build",
	"curl",
	"ca-certificates",
	"jq",
	"sqlite3",
	"unzip",
	"zip",
	"xz-utils",
	"shellcheck",
	"shfmt",
	"ripgrep",
	"python3-dev",
	"python3-venv",
	"libffi-dev",
	"libssl-dev",
	"zlib1g-dev",
	"libbz2-dev",
	"liblzma-dev",
	"libsqlite3-dev",
	"libreadline-dev",
	"libyaml-dev",
	"libjpeg-dev",
	"libfreetype-dev",
	"libpng-dev",
	"libxml2-dev",
	"libxslt1-dev",
	"libpq-dev",
	"default-libmysqlclient-dev",
	"libopenblas-dev",
	"liblapack-dev",
	"gfortran",
}

// RemoteSection carries the only rexec-owned destination field. Endpoint
// details (hostname, user, port, key) stay in OpenSSH configuration: rexec
// passes the alias through as one argv element and parses none of it (IR-004).
type RemoteSection struct {
	Host string
}

// Routing records which commands a repository intends to run on the worker and
// which must stay on the workstation.
//
// It is descriptive, never enforced: rexec matches nothing against Command and
// refuses nothing because of a rule. The table exists so the decision and its
// justification live with the repository instead of in an agent's memory, and
// so `config show`, `doctor` and the routing report can echo them back. Making
// it prescriptive was rejected for this schema — a matcher that silently
// re-routes or blocks a command would be a behavior change hidden inside a
// documentation table.
type Routing struct {
	Remote []RoutingRule
	Local  []RoutingRule
}

// RoutingRule is one declared command and the justification for its side of the
// split. Both fields are required: a rule with no reason is exactly the
// institutional memory this table exists to preserve.
type RoutingRule struct {
	Command string
	Reason  string
}

// SSHPolicy is the bounded schema-1 connection policy. The bounds are part of
// the schema rather than advice: an unbounded or disabled value reaches SSH as
// a transport that can hang forever or prompt for a password in an unattended
// invocation, which FR-003 requires to fail before any transport starts.
type SSHPolicy struct {
	BatchMode                  bool
	ConnectTimeoutSeconds      int
	ServerAliveIntervalSeconds int
	ServerAliveCountMax        int
}

// Bounds for SSHPolicy, inclusive on both ends (IR-002).
const (
	MinConnectTimeoutSeconds      = 1
	MaxConnectTimeoutSeconds      = 600
	MinServerAliveIntervalSeconds = 1
	MaxServerAliveIntervalSeconds = 3600
	MinServerAliveCountMax        = 1
	MaxServerAliveCountMax        = 255
)

// ExecutionPolicy declares the configured job count and whether conservative
// argv rewriting is permitted. Jobs is the middle precedence tier under
// FR-018: `--jobs` outranks it and worker CPU detection is the fallback.
type ExecutionPolicy struct {
	AutoParallel bool
	Jobs         int
}

// SyncPolicy owns synchronization bounds and configured path policy.
// [sync].exclude is the sole configured pattern-based exclusion authority in
// schema 1; Preserve is a separate exact-path persistence boundary. A
// `.rexecignore` file is rejected rather than merged, so an exclusion can never
// be silently dropped during migration (FR-008, DR-001).
type SyncPolicy struct {
	Exclude   []string
	Preserve  []string
	MaxPasses int
	LockWait  bool

	// GitContext opts the repository into materializing a read-only Git
	// context beside the mirror, so remote commands can read history, refs and
	// the index (issue #6). It defaults to false and must stay that way: with
	// it absent, rexec's behaviour is the one every v0.2.0 repository already
	// relies on, and enabling it costs a one-time object-store transfer.
	//
	// Fail-closed by construction: schema 1 rejects unknown keys, so a
	// repository that declares `[sync].git_context` is refused outright by an
	// older rexec rather than running with the context silently absent.
	GitContext bool
}

// LoggingPolicy controls the repository-local record directory. HistoryMaxBytes
// is the rotation bound for history.jsonl; diagnostics are append-only and have
// no automatic bound in this release (DR-003).
type LoggingPolicy struct {
	Enabled         bool
	HistoryMaxBytes int64
}

// DebianPackages declares system packages that only explicit setup operations
// may install. Names stay separate argv values all the way to apt (IR-005).
type DebianPackages struct {
	Packages           []string
	AdditionalPackages []string
}

// Placeholders a repository may write in place of a worker-owned root. They are
// the single definition of that vocabulary: [env] expansion (see
// worker.Activation.ExpandEnv) and [project.requirements] path validation both
// name these constants, so the two surfaces cannot drift into accepting
// different spellings.
const (
	PlaceholderRemoteState = "{remote_state}"
	PlaceholderRemoteCache = "{remote_cache}"
)

// RequirementRoot names the worker directory a requirement path is relative to.
// The zero value is the mirror, which is what a plain path has always meant.
type RequirementRoot string

const (
	// RootWorktree is the synchronized mirror: the project itself.
	RootWorktree RequirementRoot = ""
	// RootRemoteState is this workspace's directory, the mirror's parent — the
	// dependency root an [env] value such as "{remote_state}/python-env"
	// creates, which survives a plain `rexec clean` (issue #7).
	RootRemoteState RequirementRoot = "remote_state"
	// RootRemoteCache is the worker's shared download cache root, which no
	// clean variant removes.
	RootRemoteCache RequirementRoot = "remote_cache"
)

// Requirement is one project readiness path and its display-only remedy.
//
// Path is retained exactly as declared, placeholder included, because the
// configuration surface (`config show`, doctor and clean reports) must echo what
// the file says rather than a worker path the file never mentioned. Root and Rel
// are the resolved form: everything that has to touch the worker goes through
// [Requirement.Resolve] instead of re-parsing Path.
type Requirement struct {
	Path   string
	Remedy string
	Root   RequirementRoot
	Rel    string
}

// RemoteRoots are the worker-reported directories a requirement path resolves
// against. They are worker-owned values (IR-004), which is why resolution
// happens at probe time rather than at load time.
type RemoteRoots struct {
	Worktree  string
	Workspace string
	Cache     string
}

// Resolve returns the absolute worker path this requirement names.
//
// An unknown or zero Root resolves against the mirror, so a Requirement built
// without going through LoadRoot keeps the pre-placeholder meaning instead of
// silently probing a worker root it never declared.
func (r Requirement) Resolve(roots RemoteRoots) string {
	rel := r.Rel
	if rel == "" {
		rel = r.Path
	}
	switch r.Root {
	case RootRemoteState:
		return path.Join(roots.Workspace, rel)
	case RootRemoteCache:
		return path.Join(roots.Cache, rel)
	default:
		return path.Join(roots.Worktree, rel)
	}
}

// RootDefaults returns the compiled schema-1 defaults published by SPEC-IUFN
// §18.2. Only schema has no default: it is the one required declaration, so a
// document can never be interpreted without stating which schema it is.
//
// The Debian list is copied, not aliased: a caller that appends to the returned
// Root's slice must not be able to grow the package-level baseline every other
// load then inherits.
func RootDefaults() Root {
	return Root{
		Schema: 0,
		Remote: RemoteSection{Host: DefaultRemoteHost},
		Debian: DebianPackages{Packages: append([]string(nil), DefaultDebianPackages...)},
		SSH: SSHPolicy{
			BatchMode:                  true,
			ConnectTimeoutSeconds:      5,
			ServerAliveIntervalSeconds: 15,
			ServerAliveCountMax:        3,
		},
		Execution: ExecutionPolicy{
			AutoParallel: true,
			Jobs:         0,
		},
		Sync: SyncPolicy{
			MaxPasses: 3,
			LockWait:  true,
		},
		Logging: LoggingPolicy{
			Enabled:         true,
			HistoryMaxBytes: DefaultHistoryMaxBytes,
		},
	}
}

// Setting is one line of effective configuration. Source distinguishes a value
// the root file declared from a compiled default, which is what makes
// `config show` usable as a migration oracle rather than just a dump.
type Setting struct {
	Key    string
	Value  string
	Source string
}

// Effective sources.
const (
	SourceFile    = "file"
	SourceDefault = "default"
	SourceMixed   = "default+file"
)

// Effective renders the whole effective configuration in a stable order.
//
// Tool entries render their canonical identity and resolved verification
// mechanism, because those — not the literal TOML key — are what the worker
// converges and what a migration review has to compare.
func (r Root) Effective() []Setting {
	out := []Setting{
		r.setting("schema", strconv.Itoa(r.Schema)),
		r.setting("remote.host", r.Remote.Host),
		r.setting("ssh.batch_mode", strconv.FormatBool(r.SSH.BatchMode)),
		r.setting("ssh.connect_timeout_seconds", strconv.Itoa(r.SSH.ConnectTimeoutSeconds)),
		r.setting("ssh.server_alive_interval_seconds", strconv.Itoa(r.SSH.ServerAliveIntervalSeconds)),
		r.setting("ssh.server_alive_count_max", strconv.Itoa(r.SSH.ServerAliveCountMax)),
		r.setting("execution.jobs", strconv.Itoa(r.Execution.Jobs)),
		r.setting("execution.auto_parallel", strconv.FormatBool(r.Execution.AutoParallel)),
		r.setting("sync.max_passes", strconv.Itoa(r.Sync.MaxPasses)),
		r.setting("sync.lock_wait", strconv.FormatBool(r.Sync.LockWait)),
		r.setting("sync.exclude", strings.Join(r.Sync.Exclude, ",")),
		r.setting("sync.preserve", strings.Join(r.Sync.Preserve, ",")),
		r.setting("sync.git_context", strconv.FormatBool(r.Sync.GitContext)),
		r.setting("logging.enabled", strconv.FormatBool(r.Logging.Enabled)),
		r.setting("logging.history_max_bytes", strconv.FormatInt(r.Logging.HistoryMaxBytes, 10)),
		r.debianPackagesSetting(),
		r.setting("provision.debian.additional_packages", strings.Join(r.Debian.AdditionalPackages, ",")),
		r.setting("routing.remote", joinRoutingCommands(r.Routing.Remote)),
		r.setting("routing.local", joinRoutingCommands(r.Routing.Local)),
		r.setting("project.executables", strings.Join(r.Executables, ",")),
	}

	for _, t := range r.Tools {
		value := fmt.Sprintf("%s verification=%s", t.Version, t.Mechanism)
		if t.IsGitPipx() {
			value += fmt.Sprintf(" package=%s package_version=%s executable=%s python=%s uv=%s",
				t.Package, t.PackageVersion, t.Executable, t.PythonRef, t.UVRef)
		}
		out = append(out, Setting{
			Key:    "tools." + t.Canonical(),
			Value:  value,
			Source: SourceFile,
		})
	}
	for _, req := range r.Project {
		out = append(out, Setting{
			Key:    "project.requirements." + req.Path,
			Value:  req.Remedy,
			Source: SourceFile,
		})
	}
	names := make([]string, 0, len(r.Env))
	for name := range r.Env {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		out = append(out, Setting{Key: "env." + name, Value: r.Env[name], Source: SourceFile})
	}
	return out
}

// debianPackagesSetting distinguishes a compiled baseline extended by file
// declarations from both an unchanged baseline and an explicit replacement.
func (r Root) debianPackagesSetting() Setting {
	setting := r.setting("provision.debian.packages", strings.Join(r.Debian.Packages, ","))
	if !r.Declared("provision.debian.packages") && len(r.Debian.AdditionalPackages) > 0 {
		setting.Source = SourceMixed
	}
	return setting
}

// joinRoutingCommands renders one routing side as a single line, matching how
// sync.exclude renders a list. Reasons are deliberately omitted: they are
// sentences, and one per line would turn `config show` into a document. The
// routing report is where a reader sees them.
func joinRoutingCommands(rules []RoutingRule) string {
	commands := make([]string, 0, len(rules))
	for _, rule := range rules {
		commands = append(commands, rule.Command)
	}
	return strings.Join(commands, ",")
}

func (r Root) setting(key, value string) Setting {
	source := SourceDefault
	if r.setKeys[key] {
		source = SourceFile
	}
	return Setting{Key: key, Value: value, Source: source}
}

// Declared reports whether the root file itself defined key, as opposed to the
// effective value coming from a compiled default. The key is the dotted form
// [Effective] uses, e.g. "provision.debian.packages".
//
// The distinction is behavioral, not cosmetic. A defaulted value is an
// expectation rexec holds about a worker; a declared one is a contract the
// repository states. `doctor` uses this to decide whether the compiled Debian
// baseline being inapplicable to a non-Debian worker is a skip (rexec assumed
// Debian and was wrong) or a failure (the repository declared packages that
// worker cannot provide).
//
// An unknown or untracked key reports false, which is the safe answer: a caller
// that misspells a key degrades to treating the value as a default rather than
// asserting a declaration that was never made. The tracked set is definedKeys
// in rootload.go — a new effective setting must be added there or Declared will
// silently report it as defaulted.
func (r Root) Declared(key string) bool {
	return r.setKeys[key]
}
