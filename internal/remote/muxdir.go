package remote

// Control directory (spec FR-039, D-023; plan contract control-dir-v1): the
// private per-invocation directory that holds one SSH multiplexing master's
// control socket.
//
// Contract for callers (the master lifecycle and session binding):
//
//	CreateControlDir -- selects the base, sweeps stale residue under it,
//	    creates {base}/rexec-mux-{pid}-{random} exclusively with mode 0700 and
//	    verifies it. A returned error (ErrNoControlBase, a creation failure, or
//	    ErrControlDirUnverified) must fail the invocation closed before any
//	    worker session (ERR-014, exit 21 client_config). ControlDir.Diagnostics
//	    carries candidate rejections and sweep failures; they never change the
//	    outcome.
//	ControlDir.SocketPath -- the ControlPath, always {Path}/s, at most
//	    ControlSocketMaxBytes and made only of A-Za-z0-9._/-, so it survives
//	    remoteShellArg's whitespace rule in internal/sync and needs no
//	    ssh_config(5) token escaping.
//	ControlDir.Remove -- teardown: unlinks the socket and any OpenSSH
//	    temporary bind name, then the directory. Idempotent; refuses anything
//	    else it finds, so it can never delete content it did not create.
//
// Requirements: a Unix kernel with AF_UNIX sockets and openat/fstatat/unlinkat
// with O_NOFOLLOW and O_DIRECTORY (golang.org/x/sys/unix). Linux is the target;
// Darwin builds and shares the same rules.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// ControlSocketMaxBytes is the longest control socket path FR-039 permits.
//
// Linux's sockaddr_un.sun_path is 108 bytes including the terminating NUL, so
// 107 are usable. OpenSSH does not bind ControlPath directly: it binds a
// temporary name -- ControlPath plus "." plus a random suffix, at most 17
// bytes longer (spec A-007, read from OpenSSH 10.6 and proven by the loopback
// boundary test) -- and
// renames it into place. A ControlPath that fits sun_path but not that
// temporary name fails only when the master starts, so the budget is 107 - 17.
// Darwin's sun_path is shorter (104); Darwin is build-only (NFR-005), so this
// budget is not tightened for it.
const ControlSocketMaxBytes = 107 - 17

const (
	controlDirPrefix = "rexec-mux-"
	controlSocket    = "s"

	// controlRandomMaxWidth is the widest {random} os.MkdirTemp can produce:
	// it renders a uint32 in decimal, so 1 to 10 digits. The budget is checked
	// against this worst case before creation, because the actual width is
	// only known afterwards; measuring the created path instead would make the
	// same base pass or fail at random.
	controlRandomMaxWidth = 10

	// controlFallbackBase is the second and last candidate.
	controlFallbackBase = "/tmp"
)

// controlDirPattern is the exact name grammar the sweep accepts: a positive
// decimal pid without leading zeros, and the decimal random component
// os.MkdirTemp generates. Anything else under the base is never touched.
var controlDirPattern = regexp.MustCompile(`^rexec-mux-([1-9][0-9]{0,9})-([0-9]{1,10})$`)

// controlPathCharset is FR-039's character set. It excludes whitespace, '%'
// (ssh_config(5) expands %-tokens in ControlPath) and every shell or
// ssh-option metacharacter.
var controlPathCharset = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// ErrNoControlBase reports that neither $XDG_RUNTIME_DIR nor /tmp is a usable
// control-directory base.
var ErrNoControlBase = errors.New("no usable control directory base")

// ErrControlDirUnverified reports that a control directory is not a
// non-symlink directory owned by the invoking user with mode exactly 0700.
var ErrControlDirUnverified = errors.New("control directory failed verification")

// errNotResidue marks an entry the sweep must leave alone because it does not
// meet every removal rule. It is a skip, not a removal failure, so it never
// becomes a diagnostic.
var errNotResidue = errors.New("unexpected owner, mode, type, or child")

// ControlDirOptions carries every input the control directory depends on, so
// tests can supply a fixture base, a claimed uid, and a liveness oracle.
// Production code uses DefaultControlDirOptions.
type ControlDirOptions struct {
	// RuntimeDir is the value of $XDG_RUNTIME_DIR; empty means unset.
	RuntimeDir string
	// FallbackBase is the second candidate, /tmp in production.
	FallbackBase string
	// UID is the invoking user; ownership checks compare against it.
	UID int
	// PID is embedded in the directory name for later sweeps.
	PID int
	// PIDAlive reports whether a process with the given pid exists.
	PIDAlive func(pid int) bool
}

// DefaultControlDirOptions returns the production inputs: $XDG_RUNTIME_DIR,
// /tmp, the real uid, this process's pid, and a kill(pid, 0) liveness probe.
//
// $TMPDIR is deliberately never read (D-023): its length is caller-controlled,
// so the 90-byte socket budget would depend on the environment, the same
// reason NG-008 keeps worker scratch off it. The user cache directory and
// ~/.ssh are not candidates either: home-directory paths are unbounded and may
// sit on a filesystem without socket support, and ~/.ssh is the user's own
// connection-sharing namespace.
func DefaultControlDirOptions() ControlDirOptions {
	return ControlDirOptions{
		RuntimeDir:   os.Getenv("XDG_RUNTIME_DIR"),
		FallbackBase: controlFallbackBase,
		UID:          os.Getuid(),
		PID:          os.Getpid(),
		PIDAlive:     processAlive,
	}
}

// ControlDir is one invocation's verified control directory.
type ControlDir struct {
	// Base is the selected candidate the directory was created under.
	Base string
	// Path is {Base}/rexec-mux-{pid}-{random}.
	Path string
	// SocketPath is {Path}/s, the master's ControlPath.
	SocketPath string
	// Diagnostics records rejected candidates and sweep removal failures.
	Diagnostics []string

	uid int
}

// CreateControlDir selects a base, sweeps stale residue under it, and creates
// and verifies a fresh private control directory. Every returned error means
// the invocation must not start a master; a verification failure removes the
// just-created directory before returning.
func CreateControlDir(opts ControlDirOptions) (*ControlDir, error) {
	base, rejected, err := selectControlBase(opts)
	if err != nil {
		return nil, err
	}
	diags := append(rejected, sweepControlResidue(base, opts)...)

	// base is never empty here (selection requires an absolute path), which
	// matters: os.MkdirTemp("") would silently use $TMPDIR. MkdirTemp creates
	// with O_EXCL semantics (mkdir fails on any existing entry, symlinks
	// included) and retries on collision, so the name is ours alone.
	path, err := os.MkdirTemp(base, controlDirPrefix+strconv.Itoa(opts.PID)+"-*")
	if err != nil {
		return nil, fmt.Errorf("create control directory under %s: %w", base, err)
	}
	if err := verifyControlDir(path, opts.UID); err != nil {
		// syscall.Rmdir, not os.Remove: it removes only an empty directory and
		// never unlinks a file or symlink that might have replaced the entry.
		if rmErr := syscall.Rmdir(path); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			return nil, errors.Join(err, fmt.Errorf("remove unverified control directory %s: %w", path, rmErr))
		}
		return nil, err
	}
	return &ControlDir{
		Base:        base,
		Path:        path,
		SocketPath:  path + "/" + controlSocket,
		Diagnostics: diags,
		uid:         opts.UID,
	}, nil
}

// Remove unlinks the control socket and any OpenSSH temporary bind name, then
// the directory. A directory that is already gone is not an error. Anything
// else inside it -- or a changed owner, mode, or type -- makes Remove fail and
// leaves everything in place; callers report the error as a diagnostic.
func (d *ControlDir) Remove() error {
	err := removeSocketDir(d.Path, d.uid)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("remove control directory %s: %w", d.Path, err)
	}
	return nil
}

// selectControlBase returns the first usable candidate, in the fixed order
// $XDG_RUNTIME_DIR then FallbackBase, and one diagnostic line per rejected
// candidate. With none usable it returns ErrNoControlBase carrying every
// rejection reason.
func selectControlBase(opts ControlDirOptions) (string, []string, error) {
	candidates := []struct {
		label   string
		path    string
		private bool
	}{
		{label: "$XDG_RUNTIME_DIR", path: opts.RuntimeDir, private: true},
		{label: opts.FallbackBase, path: opts.FallbackBase},
	}
	var rejected []string
	for _, c := range candidates {
		reason := controlBaseUnusable(c.path, c.private, opts)
		if reason == "" {
			return c.path, rejected, nil
		}
		rejected = append(rejected, fmt.Sprintf("control directory candidate %s rejected: %s", c.label, reason))
	}
	return "", rejected, fmt.Errorf("%w: %s", ErrNoControlBase, strings.Join(rejected, "; "))
}

// controlBaseUnusable returns why base cannot hold a control directory, or ""
// when it can. private applies $XDG_RUNTIME_DIR's extra rule: owned by the
// invoking user with no group or other permission bits.
func controlBaseUnusable(base string, private bool, opts ControlDirOptions) string {
	if base == "" {
		return "unset"
	}
	if !strings.HasPrefix(base, "/") {
		return fmt.Sprintf("%q is not absolute", base)
	}
	if !controlPathCharset.MatchString(base) {
		return fmt.Sprintf("%q contains a character outside A-Za-z0-9._/-", base)
	}
	if n := worstCaseSocketLen(base, opts.PID); n > ControlSocketMaxBytes {
		return fmt.Sprintf("%q renders a socket path of up to %d bytes, over the %d-byte limit", base, n, ControlSocketMaxBytes)
	}
	// Lstat, so a symlinked base is rejected rather than followed: its target
	// is not what the name promises and could be repointed by its owner.
	info, err := os.Lstat(base)
	if err != nil {
		return err.Error()
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Sprintf("%q is a symlink", base)
	}
	if !info.IsDir() {
		return fmt.Sprintf("%q is not a directory", base)
	}
	perm := info.Mode().Perm()
	if private {
		if !ownedBy(info, opts.UID) {
			return fmt.Sprintf("%q is not owned by uid %d", base, opts.UID)
		}
		if perm&0o077 != 0 {
			return fmt.Sprintf("%q has mode %04o, want no group or other bits", base, perm)
		}
	}
	// In an other-writable directory without the sticky bit any local account
	// could rename or delete our control directory and plant its own.
	if perm&0o002 != 0 && info.Mode()&fs.ModeSticky == 0 {
		return fmt.Sprintf("%q is other-writable without the sticky bit", base)
	}
	return ""
}

// worstCaseSocketLen is the length of {base}/rexec-mux-{pid}-{random}/s with
// the widest possible random component.
func worstCaseSocketLen(base string, pid int) int {
	return len(strings.TrimRight(base, "/")) + len("/"+controlDirPrefix) +
		len(strconv.Itoa(pid)) + len("-") + controlRandomMaxWidth + len("/"+controlSocket)
}

// verifyControlDir checks, without following a symlink, that path is a
// directory owned by uid with mode exactly 0700 and no setuid, setgid, or
// sticky bit.
func verifyControlDir(path string, uid int) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrControlDirUnverified, err)
	}
	if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is not a directory", ErrControlDirUnverified, path)
	}
	if !ownedBy(info, uid) {
		return fmt.Errorf("%w: %s is not owned by uid %d", ErrControlDirUnverified, path, uid)
	}
	if mode := info.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky); mode != 0o700 {
		return fmt.Errorf("%w: %s has mode %v, want 0700", ErrControlDirUnverified, path, mode)
	}
	return nil
}

func ownedBy(info fs.FileInfo, uid int) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int64(st.Uid) == int64(uid)
}

// sweepControlResidue removes control directories that killed invocations
// left under base. It is hygiene, never correctness: every invocation creates
// a fresh exclusive name, so a stale socket can never be adopted, and a
// residue the sweep skips is merely left for a later sweep (EC-035).
//
// SCOPE: an entry is removed only when its name matches controlDirPattern
// exactly, it is a non-symlink directory owned by the invoking user with mode
// exactly 0700, its embedded pid names no live process, and its only children
// are sockets named "s" or "s.*" (the socket and OpenSSH's temporary bind
// name). Symlinks are never followed and subdirectories are never entered;
// every other entry is left untouched.
//
// Liveness comes from the pid embedded in the name, not from a pid file or
// the socket: the name was chosen by the creating invocation and cannot be
// changed by anyone but its owner, whereas reading content inside the entry
// would trust a file a hostile party could plant. A pid since reused by an
// unrelated process only defers removal.
//
// A removal failure is returned as a diagnostic line and never as an error,
// so a stuck residue cannot fail the invocation that noticed it.
func sweepControlResidue(base string, opts ControlDirOptions) []string {
	entries, err := os.ReadDir(base)
	if err != nil {
		return []string{fmt.Sprintf("control directory sweep: read %s: %v", base, err)}
	}
	var diags []string
	for _, e := range entries {
		m := controlDirPattern.FindStringSubmatch(e.Name())
		// ReadDir reports the entry's own type (lstat semantics), so a
		// symlink to a directory is skipped here and never followed.
		if m == nil || !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(m[1])
		if err != nil || opts.PIDAlive == nil || opts.PIDAlive(pid) {
			continue
		}
		path := strings.TrimRight(base, "/") + "/" + e.Name()
		err = removeSocketDir(path, opts.UID)
		if err == nil || errors.Is(err, errNotResidue) || errors.Is(err, fs.ErrNotExist) {
			continue
		}
		diags = append(diags, fmt.Sprintf("control directory sweep: remove %s: %v", path, err))
	}
	return diags
}

// removeSocketDir removes path when it is a directory owned by uid with mode
// exactly 0700 whose only children are sockets named "s" or "s.*", unlinking
// the sockets and then the directory. Any other shape returns errNotResidue
// with nothing removed: every child is checked before the first unlink, so an
// entry is either removed whole or left whole.
//
// Every check and unlink goes through one O_NOFOLLOW directory descriptor
// (fstat, fstatat, unlinkat), so a directory swapped for a symlink after the
// caller looked at it is refused rather than followed, and a child is always
// removed from the directory that was verified.
func removeSocketDir(path string, uid int) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return errNotResidue
		}
		return &fs.PathError{Op: "open", Path: path, Err: err}
	}
	dir := os.NewFile(uintptr(fd), path)
	defer func() { _ = dir.Close() }()

	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return &fs.PathError{Op: "fstat", Path: path, Err: err}
	}
	// uint32 conversion: Stat_t.Mode is uint32 on Linux but uint16 on Darwin.
	if int64(st.Uid) != int64(uid) || uint32(st.Mode)&0o7777 != 0o700 {
		return errNotResidue
	}

	names, err := dir.Readdirnames(-1)
	if err != nil {
		return &fs.PathError{Op: "readdir", Path: path, Err: err}
	}
	for _, name := range names {
		if name != controlSocket && !strings.HasPrefix(name, controlSocket+".") {
			return errNotResidue
		}
		var child unix.Stat_t
		if err := unix.Fstatat(fd, name, &child, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return &fs.PathError{Op: "fstatat", Path: path + "/" + name, Err: err}
		}
		if uint32(child.Mode)&unix.S_IFMT != unix.S_IFSOCK {
			return errNotResidue
		}
	}
	for _, name := range names {
		if err := unix.Unlinkat(fd, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return &fs.PathError{Op: "unlink", Path: path + "/" + name, Err: err}
		}
	}
	// Rmdir by path, never os.Remove: rmdir cannot delete a file or symlink,
	// so the worst a racing swap of this entry could cause is a failure.
	if err := syscall.Rmdir(path); err != nil {
		return &fs.PathError{Op: "rmdir", Path: path, Err: err}
	}
	return nil
}

// processAlive reports whether pid names an existing process. EPERM means the
// process exists under another account, and any error other than ESRCH is
// treated as alive, so an uncertain probe defers removal instead of deleting a
// directory that might still be in use.
func processAlive(pid int) bool {
	err := unix.Kill(pid, 0)
	return err == nil || !errors.Is(err, unix.ESRCH)
}
