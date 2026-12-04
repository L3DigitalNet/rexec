package remote

import (
	"errors"
	"fmt"
)

// FailureKind classifies how a remote invocation ended, per the taxonomy in
// spec §27.12. The distinction callers must never lose is between
// TransportAfterStart (the remote command may have run, and may have had side
// effects) and every other kind, where local retry or local fallback is safe.
type FailureKind int

// Failure kinds. The zero value is FailureNone so that an unset Error field is
// never mistaken for a real classification.
const (
	// FailureNone means no failure was classified.
	FailureNone FailureKind = iota

	// RemoteUnavailable means the host failed the availability preflight, so
	// nothing was started remotely (spec §18.1).
	RemoteUnavailable

	// ClientFailure means a local client or configuration fault, such as the
	// ssh binary being missing or an invalid remote command request.
	ClientFailure

	// SyncFailure means file synchronization failed. It is defined here so the
	// exit-code table stays in one place; internal/sync produces it.
	SyncFailure

	// TransportAfterStart means the ssh transport failed at a point where the
	// remote command may already have started. Completion is unknown; callers
	// SHALL NOT fall back to local execution (spec §18.6).
	TransportAfterStart

	// ControlFailure means a management operation (remote directory creation,
	// cleanup, or a capability probe) failed. These run before any user command
	// exists, so the requested command's completion is not in doubt even though
	// the control operation itself may have started: spec §27.12 cases 1-2,
	// never §18.6. It shares the client-failure exit status because the reserved
	// range names one client-side failure code.
	ControlFailure

	// RemoteExit means the remote command ran and exited. This is a command
	// result rather than a transport failure, even when the code is non-zero.
	RemoteExit

	// ArtifactFailure means the command completed but artifact retrieval
	// failed; it is reported separately from execution (spec §18.7).
	ArtifactFailure

	// LocalFallbackExit means the command ran locally after remote execution
	// was declined, and this is the local program's exit.
	LocalFallbackExit
)

// Reserved client exit codes. rexec propagates the remote command's own exit
// status unchanged (spec §11.7), so client-side conditions need codes that do
// not masquerade as a remote result (spec §27.12). The 20-24 range is used
// because it is outside the conventional ranges for program exits (0-2),
// shell "command not found"/"not executable" (126-127) and signal deaths
// (128+N).
//
// RemoteExit and LocalFallbackExit have no reserved code: they carry the
// executed program's own status.
const (
	ExitRemoteUnavailable   = 20
	ExitClientFailure       = 21
	ExitSyncFailure         = 22
	ExitTransportAfterStart = 23
	ExitArtifactFailure     = 24
)

func (k FailureKind) String() string {
	switch k {
	case FailureNone:
		return "none"
	case RemoteUnavailable:
		return "remote-unavailable"
	case ClientFailure:
		return "client-failure"
	case SyncFailure:
		return "sync-failure"
	case ControlFailure:
		return "control-failure"
	case TransportAfterStart:
		return "transport-after-start"
	case RemoteExit:
		return "remote-exit"
	case ArtifactFailure:
		return "artifact-failure"
	case LocalFallbackExit:
		return "local-fallback-exit"
	default:
		return "unknown(" + fmt.Sprint(int(k)) + ")"
	}
}

// ExitCode returns the reserved rexec exit code for a client-side failure kind.
// Kinds that carry an executed program's own status (RemoteExit,
// LocalFallbackExit) and FailureNone return 0, since their code comes from the
// process rather than from this table.
func (k FailureKind) ExitCode() int {
	switch k {
	case RemoteUnavailable:
		return ExitRemoteUnavailable
	case ClientFailure, ControlFailure:
		return ExitClientFailure
	case SyncFailure:
		return ExitSyncFailure
	case TransportAfterStart:
		return ExitTransportAfterStart
	case ArtifactFailure:
		return ExitArtifactFailure
	default:
		return 0
	}
}

// Error is a classified remote failure. Callers decide policy from Kind, never
// from the message text.
type Error struct {
	// Kind is the classification used to decide fallback policy and exit code.
	Kind FailureKind

	// Op names the operation that failed ("preflight", "run", "mkdir", ...).
	Op string

	// Host is the SSH alias involved.
	Host string

	// Err is the underlying cause, if any.
	Err error
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("remote: %s on %s: %s", e.Op, e.Host, e.Kind)
	if e.Kind == TransportAfterStart {
		msg += " (remote command completion is unknown)"
	}
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

func (e *Error) Unwrap() error { return e.Err }

// ExitCode reports the rexec exit code for this failure.
func (e *Error) ExitCode() int { return e.Kind.ExitCode() }

// KindOf reports the FailureKind carried by err, or FailureNone if err is nil
// or carries no classification.
func KindOf(err error) FailureKind {
	if re, ok := errors.AsType[*Error](err); ok {
		return re.Kind
	}
	return FailureNone
}

// IsUnavailable reports whether err means the host failed preflight and nothing
// was started remotely.
func IsUnavailable(err error) bool { return KindOf(err) == RemoteUnavailable }

// IsTransportFailure reports whether err means the ssh transport failed at a
// point where the remote command may already have started. Local fallback is
// forbidden in that case (spec §18.6).
func IsTransportFailure(err error) bool { return KindOf(err) == TransportAfterStart }
