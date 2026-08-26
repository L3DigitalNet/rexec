package config

import (
	"errors"
	"fmt"
)

// Reason is the stable machine classification of a root-configuration
// rejection. Callers (diagnostics, records, tests, and the worker protocol)
// branch on Reason and never on message text, so prose stays free to improve
// while the contract does not (SPEC-IUFN ERR-001).
type Reason string

// Rejection reasons. Every one of these is raised before SSH, rsync, setup, or
// command execution: FR-003 makes configuration validation a pre-transport
// phase, so no reason here can ever describe a partially mutated worker.
const (
	// ReasonNoWorktree means the invocation did not start inside a Git
	// worktree, so no root and no configuration authority exist (FR-001).
	ReasonNoWorktree Reason = "config_no_worktree"

	// ReasonMissing means the Git root has no .rexec.toml. There is no user,
	// parent, or implicit fallback to try (FR-002, DR-001).
	ReasonMissing Reason = "config_missing"

	// ReasonNotRegularFile means .rexec.toml exists but is a symlink,
	// directory, or other non-regular file. A symlink is rejected rather than
	// followed because the authority boundary is the repository: a link can
	// point at bytes no reviewer of this checkout ever sees (FR-002).
	ReasonNotRegularFile Reason = "config_not_regular_file"

	// ReasonUnreadable means the file exists and is regular but could not be
	// read.
	ReasonUnreadable Reason = "config_unreadable"

	// ReasonParse means the document is not valid TOML.
	ReasonParse Reason = "config_parse"

	// ReasonSchemaMissing and ReasonSchemaUnsupported cover the required
	// `schema` declaration and exact-version rejection.
	ReasonSchemaMissing     Reason = "config_schema_missing"
	ReasonSchemaUnsupported Reason = "config_schema_unsupported"

	// ReasonUnknownKey means the document declares a key schema 1 does not
	// define. Unknown keys fail closed because the common cause is a
	// misspelling of a key that changes behavior when it silently does nothing.
	ReasonUnknownKey Reason = "config_unknown_key"

	// ReasonLegacyKey means a v0.1 key was found. Its message names the
	// offending key and its schema-1 migration target (FR-003, IR-004).
	ReasonLegacyKey Reason = "config_legacy_key"

	// ReasonIgnoreFilePresent means a root .rexecignore exists. It is a
	// migration failure and not a silent no-op: leaving it unread would drop
	// every pattern it holds from the effective exclusion set and could
	// synchronize files the repository has always withheld (FR-008, DR-001).
	ReasonIgnoreFilePresent Reason = "config_rexecignore_present"

	// ReasonHostMissing and ReasonHostUnsafe cover [remote].host. Missing now
	// means only "declared and left blank": an absent key takes the compiled
	// DefaultRemoteHost, while a blank declaration is a half-finished edit that
	// would otherwise route the invocation to a worker the file never named.
	ReasonHostMissing Reason = "config_host_missing"
	ReasonHostUnsafe  Reason = "config_host_unsafe"

	// ReasonSSHBatchModeDisabled and ReasonSSHOutOfRange cover the bounded
	// [ssh] policy. Disabled batch mode is separate from an out-of-range value
	// because it has a distinct consequence: an unattended invocation blocks on
	// an interactive authentication prompt instead of failing.
	ReasonSSHBatchModeDisabled Reason = "config_ssh_batch_mode_disabled"
	ReasonSSHOutOfRange        Reason = "config_ssh_out_of_range"

	// ReasonToolKeyShorthand means a non-core tool was declared without an
	// explicit backend, which mise would resolve through its floating registry
	// (FR-004, IR-003).
	ReasonToolKeyShorthand Reason = "config_tool_shorthand"

	// ReasonToolKeyQualifiedCore means a core tool carried a backend prefix,
	// including "core:". Core keys are unqualified in the pinned grammar, so a
	// prefixed key is rejected rather than normalized.
	ReasonToolKeyQualifiedCore Reason = "config_tool_qualified_core"

	// ReasonToolBackendUnsupported means the backend prefix is not one of the
	// backends this release validates.
	ReasonToolBackendUnsupported Reason = "config_tool_backend_unsupported"

	// ReasonToolVersionFloating means the version is a channel, range, or
	// otherwise non-exact selector, so two invocations could install different
	// artifacts.
	ReasonToolVersionFloating Reason = "config_tool_version_floating"

	// ReasonToolIncomplete means a required declaration field is absent or
	// empty (version, backend identifier, or a required source field).
	ReasonToolIncomplete Reason = "config_tool_incomplete"

	// ReasonToolRuntimeMissing means a backend whose artifacts run under an
	// ecosystem runtime was declared without also declaring that runtime, so
	// the converged environment could not execute the tool (FR-004).
	ReasonToolRuntimeMissing Reason = "config_tool_runtime_missing"

	// ReasonToolVerificationUnobservable and ReasonToolChecksumUnsupported are
	// the two fail-closed halves of verification-evidence-policy-v1; see the
	// policy commentary in tools.go.
	ReasonToolVerificationUnobservable Reason = "config_tool_verification_unobservable"
	ReasonToolChecksumUnsupported      Reason = "config_tool_checksum_unsupported"

	// ReasonToolVerificationInvalid means the declared verification mechanism
	// or checksum is malformed.
	ReasonToolVerificationInvalid Reason = "config_tool_verification_invalid"

	// ReasonProjectPathUnsafe means a [project.requirements] key is absolute or
	// escapes the workspace.
	ReasonProjectPathUnsafe Reason = "config_project_path_unsafe"

	// ReasonProjectExecutableInvalid means a [project].executables entry is not
	// a bare command name (empty, path-separated, option-shaped, or containing
	// whitespace) or repeats an earlier entry.
	ReasonProjectExecutableInvalid Reason = "config_project_executable_invalid"

	// ReasonRoutingIncomplete means a [[routing.remote]] or [[routing.local]]
	// rule omitted its command or its reason. The reason is required as
	// strictly as the command: a rule that records only "run this remotely"
	// preserves none of the knowledge the table exists to keep.
	ReasonRoutingIncomplete Reason = "config_routing_incomplete"

	// ReasonSyncPathUnsafe means a [sync].exclude entry is empty, absolute, or
	// carries characters that would not survive as one rsync argument.
	ReasonSyncPathUnsafe Reason = "config_sync_path_unsafe"

	// ReasonValueOutOfRange covers bounded operational values outside [ssh].
	ReasonValueOutOfRange Reason = "config_value_out_of_range"

	// ReasonEnvNameInvalid means an [env] key is not a POSIX environment
	// variable name.
	ReasonEnvNameInvalid Reason = "config_env_name_invalid"
)

// Error is a classified configuration rejection. Key names the offending
// declaration (dotted key, tool key, or path) when one exists, so a caller can
// point at the line without parsing the message.
type Error struct {
	Reason  Reason
	Key     string
	Message string
}

func (e *Error) Error() string {
	if e.Key == "" {
		return "config: " + e.Message
	}
	return fmt.Sprintf("config: %s: %s", e.Key, e.Message)
}

// ReasonOf reports the Reason carried by err, or an empty Reason when err is
// not a configuration rejection.
func ReasonOf(err error) Reason {
	var ce *Error
	if errors.As(err, &ce) {
		return ce.Reason
	}
	return ""
}

func errorf(reason Reason, key, format string, a ...any) *Error {
	return &Error{Reason: reason, Key: key, Message: fmt.Sprintf(format, a...)}
}
